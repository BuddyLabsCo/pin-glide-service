//go:build integration

package casdoor_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"io"
	"net/http"
	"os"
	"sync/atomic"
	"testing"

	"github.com/BuddyLabsCo/pin-glide-service/internal/api"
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
	if fault := c.connector.fault.Swap(nil); fault != nil {
		tx = &faultyCommitTx{Tx: tx, fault: *fault, probeError: &c.connector.probeError}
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
