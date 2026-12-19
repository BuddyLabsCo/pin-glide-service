//go:build integration

package casdoor_test

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"io"
	"net/http"
	"os"
	"sync/atomic"
	"testing"

	"github.com/BuddyLabsCo/pin-glide-service/internal/api"
	httpidentity "github.com/BuddyLabsCo/pin-glide-service/internal/api/httpapi/identity"
	"github.com/BuddyLabsCo/pin-glide-service/internal/protocol"
	fakecasdoor "github.com/BuddyLabsCo/pin-glide-service/test/fakes/casdoor"
	"github.com/BuddyLabsCo/pin-glide-service/test/integration/harness"
)

func TestWebhookResolvesUncertainCommitBeforeAcknowledging(t *testing.T) {
	for _, test := range []struct {
		name          string
		fault         string
		firstStatus   int
		senderStatus  int
		reactivate    bool
		expireReceipt bool
	}{
		{"lost commit reply", "commit", http.StatusOK, http.StatusUnauthorized, false, false},
		{"rollback", "rollback", http.StatusServiceUnavailable, http.StatusOK, false, false},
		{"sign-in after unresolved rollback", "rollback-and-probe", http.StatusServiceUnavailable, http.StatusOK, true, false},
		{"retry after unavailable receipt check", "commit-and-probe", http.StatusServiceUnavailable, http.StatusUnauthorized, false, false},
		{"sign-in after unavailable receipt check", "commit-and-probe", http.StatusServiceUnavailable, http.StatusUnauthorized, true, false},
		{"sign-in after unresolved receipt expires", "commit-and-probe", http.StatusServiceUnavailable, http.StatusUnauthorized, true, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			postgres := harness.StartPostgres(t)
			postgres.ApplySchema(t, "pin_glide")
			fake := fakecasdoor.New(t)
			pool, err := sql.Open("pgx", postgres.DSN)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = pool.Close() }()
			var deps api.Dependencies
			fake.Configure(t, &deps)
			connector := &faultyCommitConnector{}
			service := harness.StartServiceWithDatabaseConnector(t, postgres.DSN, deps, func(base driver.Connector) driver.Connector {
				connector.Connector = base
				return connector
			})
			sender := webhookLogin(t, service, fake, nil)
			socket := connectWebhookReceiver(t, service, pool, sender.AccountID)
			event := webhookFixture(t)
			fake.StatusFault.Store("disabled")
			connector.fault.Store(&test.fault)
			postWebhook(t, service, event, fakecasdoor.HookSecret, test.firstStatus)
			assertWebhookAccess(t, service, sender.UserSession.Token, test.senderStatus)
			rolledBack := test.senderStatus == http.StatusOK
			if rolledBack && !service.Presence.State("webhook-receiver").Online {
				t.Fatal("rolled-back revocation took the Receiver offline")
			}
			if test.expireReceipt {
				expireWebhookReceipt(t, pool)
			}
			if test.reactivate {
				fake.StatusFault.Store("")
				webhookLogin(t, service, fake, &sender.SenderID)
				if online := service.Presence.State("webhook-receiver").Online; online != rolledBack {
					t.Fatalf("Receiver online after Sender restoration = %t, want %t", online, rolledBack)
				}
				if rolledBack {
					return
				}
				assertWebhookAccess(t, service, sender.UserSession.Token, http.StatusUnauthorized)
				assertWebhookClose(t, socket)
				return
			}
			if !rolledBack {
				fake.StatusFault.Store("unavailable")
				delete(event, "object")
			}
			if test.firstStatus != http.StatusOK {
				postWebhook(t, service, event, fakecasdoor.HookSecret, http.StatusOK)
			}
			assertWebhookClose(t, socket)
		})
	}
}

func expireWebhookReceipt(t *testing.T, pool *sql.DB) {
	t.Helper()
	policy, err := os.ReadFile("../../../db/scripts/issue_134_1_casdoor_webhook_retention.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.ExecContext(t.Context(), string(policy)); err != nil {
		t.Fatal(err)
	}
	var removed int
	err = pool.QueryRowContext(t.Context(),
		`SELECT pin_glide.pin_glide_fn_cleanup_expired_rows(now() + interval '8 days')`).Scan(&removed)
	if err != nil || removed != 1 {
		t.Fatalf("retention cleanup removed %d rows, want one receipt: %v", removed, err)
	}
}

func TestNonWebhookInactivityResolvesUncertainCommit(t *testing.T) {
	for _, test := range []struct {
		name, fault string
		login       bool
		status      int
	}{
		{"profile lost commit reply", "commit", false, http.StatusUnauthorized},
		{"profile retries unresolved commit", "commit-and-probe", false, http.StatusServiceUnavailable},
		{"profile rollback", "rollback", false, http.StatusServiceUnavailable},
		{"login lost commit reply", "commit", true, http.StatusUnauthorized},
		{"login unavailable probe", "commit-and-probe", true, http.StatusServiceUnavailable},
		{"login unresolved rollback", "rollback-and-probe", true, http.StatusServiceUnavailable},
	} {
		t.Run(test.name, func(t *testing.T) {
			postgres := harness.StartPostgres(t)
			postgres.ApplySchema(t, "pin_glide")
			fake := fakecasdoor.New(t)
			var deps api.Dependencies
			fake.Configure(t, &deps)
			connector := &faultyCommitConnector{}
			service := harness.StartServiceWithDatabaseConnector(t, postgres.DSN, deps, func(base driver.Connector) driver.Connector {
				connector.Connector = base
				return connector
			})
			pool, err := sql.Open("pgx", postgres.DSN)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = pool.Close() }()
			sender := webhookLogin(t, service, fake, nil)
			socket := connectWebhookReceiver(t, service, pool, sender.AccountID)
			if _, err := pool.ExecContext(t.Context(), `
INSERT INTO pin_glide.pairing_pairings (id, sender_id, receiver_id, state)
VALUES ('webhook-pairing', $1, 'webhook-receiver', 'active')`, sender.SenderID); err != nil {
				t.Fatal(err)
			}
			fake.StatusFault.Store("disabled")
			if test.login {
				var challenge protocol.LoginChallenge
				decode(t, postLoginInit(t, service, http.StatusOK), &challenge)
				connector.fault.Store(&test.fault)
				status, body := completeLogin(t, service, httpidentity.LoginCompleteRequest{
					ContextID: challenge.ContextID, IDToken: fake.IDToken(t, fakecasdoor.Subject, challenge.Nonce, nil),
					DeviceName: "Inactivity test Sender", SenderID: &sender.SenderID,
				})
				if status != test.status {
					t.Fatalf("login returned %d, want %d: %s", status, test.status, body)
				}
			} else {
				connector.fault.Store(&test.fault)
				request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, service.BaseURL+"/v2/self/account", nil)
				if err != nil {
					t.Fatal(err)
				}
				request.Header.Set("Authorization", "Bearer "+sender.UserSession.Token)
				assertHTTPStatus(t, service, request, test.status)
			}

			committed := test.fault == "commit" || test.fault == "commit-and-probe"
			if committed && !(!test.login && test.fault == "commit-and-probe") {
				assertWebhookAccess(t, service, sender.UserSession.Token, http.StatusUnauthorized)
			} else if !committed {
				assertWebhookAccess(t, service, sender.UserSession.Token, http.StatusOK)
			}
			if !test.login && test.fault == "commit-and-probe" {
				request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, service.BaseURL+"/v2/self/account", nil)
				if err != nil {
					t.Fatal(err)
				}
				request.Header.Set("Authorization", "Bearer "+sender.UserSession.Token)
				assertHTTPStatus(t, service, request, http.StatusUnauthorized)
				assertWebhookClose(t, socket)
			}
			if committed && test.status == http.StatusUnauthorized && !(!test.login && test.fault == "commit-and-probe") {
				assertWebhookClose(t, socket)
			}
			fake.StatusFault.Store("")
			restored := webhookLogin(t, service, fake, &sender.SenderID)
			if restored.SenderID != sender.SenderID {
				t.Fatal("inactivity lost the Sender registration")
			}
			var receiverState, pairingState string
			var revoked bool
			err = pool.QueryRowContext(t.Context(), `
SELECT r.state, p.state, c.revoked_at IS NOT NULL
FROM pin_glide.identity_receiver_registrations r
JOIN pin_glide.pairing_pairings p ON p.receiver_id = r.id
JOIN pin_glide.identity_receiver_credentials c ON c.receiver_id = r.id
WHERE p.id = 'webhook-pairing'`).Scan(&receiverState, &pairingState, &revoked)
			if err != nil || receiverState != "active" || pairingState != "active" || revoked != committed {
				t.Fatalf("Receiver state = %q, Pairing state = %q, credential revoked = %t, error = %v", receiverState, pairingState, revoked, err)
			}
			if committed && test.status == http.StatusServiceUnavailable && test.fault != "commit-and-probe" {
				assertWebhookClose(t, socket)
			}
			if online := service.Presence.State("webhook-receiver").Online; online == committed {
				t.Fatalf("Receiver online after Sender restoration = %t, want %t", online, !committed)
			}
			if test.fault == "commit-and-probe" {
				const successor = "synthetic-successor-receiver-credential"
				if _, err := pool.ExecContext(t.Context(), `
INSERT INTO pin_glide.identity_receiver_credentials (receiver_id, generation, token_digest)
VALUES ('webhook-receiver', 2, $1)`, fmt.Sprintf("%x", sha256.Sum256([]byte(successor)))); err != nil {
					t.Fatal(err)
				}
				dialWebhookReceiver(t, service, successor)
				postWebhook(t, service, webhookFixture(t), fakecasdoor.HookSecret, http.StatusOK)
				if !service.Presence.State("webhook-receiver").Online {
					t.Fatal("status reconciliation disconnected the successor")
				}
			}
		})
	}
}

// Inject errors at the database driver boundary after PostgreSQL commits or rolls back.
type faultyCommitConnector struct {
	driver.Connector
	fault      atomic.Pointer[string]
	probeError atomic.Bool
}

func (c *faultyCommitConnector) Connect(ctx context.Context) (driver.Conn, error) {
	conn, err := c.Connector.Connect(ctx)
	if err != nil {
		return nil, err
	}
	return &faultyCommitConn{Conn: conn, connector: c}, nil
}

type faultyCommitConn struct {
	driver.Conn
	connector *faultyCommitConnector
}

func (c *faultyCommitConn) BeginTx(ctx context.Context, options driver.TxOptions) (driver.Tx, error) {
	if c.connector.probeError.Swap(false) {
		return nil, io.ErrUnexpectedEOF
	}
	tx, err := c.Conn.(driver.ConnBeginTx).BeginTx(ctx, options)
	if err != nil {
		return nil, err
	}
	if !options.ReadOnly {
		if fault := c.connector.fault.Swap(nil); fault != nil {
			tx = &faultyCommitTx{Tx: tx, fault: *fault, probeError: &c.connector.probeError}
		}
	}
	return tx, nil
}

type faultyCommitTx struct {
	driver.Tx
	fault      string
	probeError *atomic.Bool
}

func (tx *faultyCommitTx) Commit() error {
	finish := tx.Tx.Commit
	if tx.fault == "rollback" || tx.fault == "rollback-and-probe" {
		finish = tx.Tx.Rollback
	}
	if err := finish(); err != nil {
		return err
	}
	if tx.fault == "commit-and-probe" || tx.fault == "rollback-and-probe" {
		tx.probeError.Store(true)
	}
	return io.ErrUnexpectedEOF
}
