//go:build integration

package casdoor_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"io"
	"net/http"
	"sync/atomic"
	"testing"

	"github.com/BuddyLabsCo/pin-glide-service/internal/api"
	fakecasdoor "github.com/BuddyLabsCo/pin-glide-service/test/fakes/casdoor"
	"github.com/BuddyLabsCo/pin-glide-service/test/integration/harness"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
)

func TestWebhookResolvesUncertainCommitBeforeAcknowledging(t *testing.T) {
	for _, test := range []struct {
		name         string
		fault        string
		firstStatus  int
		senderStatus int
		reactivate   bool
	}{
		{"lost commit reply", "commit", http.StatusOK, http.StatusUnauthorized, false},
		{"rollback", "rollback", http.StatusServiceUnavailable, http.StatusOK, false},
		{"retry after unavailable receipt check", "commit-and-probe", http.StatusServiceUnavailable, http.StatusUnauthorized, false},
		{"sign-in after unavailable receipt check", "commit-and-probe", http.StatusServiceUnavailable, http.StatusUnauthorized, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			postgres := harness.StartPostgres(t)
			postgres.ApplySchema(t, "pin_glide")
			fake := fakecasdoor.New(t)
			config, err := pgx.ParseConfig(postgres.DSN)
			if err != nil {
				t.Fatal(err)
			}
			connector := &faultyCommitConnector{Connector: stdlib.GetConnector(*config)}
			pool := sql.OpenDB(connector)
			deps := api.Dependencies{Database: pool}
			fake.Configure(t, &deps)
			service := harness.StartServiceWithDependencies(t, postgres.DSN, deps)
			sender := webhookLogin(t, service, fake, nil)
			socket := connectWebhookReceiver(t, service, pool, sender.AccountID)
			event := webhookFixture(t)
			fake.StatusFault.Store("disabled")
			connector.fault.Store(&test.fault)
			postWebhook(t, service, event, fakecasdoor.HookSecret, test.firstStatus)
			assertWebhookAccess(t, service, sender.UserSession.Token, test.senderStatus)
			if test.fault == "rollback" && !service.Presence.State("webhook-receiver").Online {
				t.Fatal("rolled-back revocation took the Receiver offline")
			}
			if test.reactivate {
				fake.StatusFault.Store("")
				webhookLogin(t, service, fake, &sender.SenderID)
				assertWebhookClose(t, socket)
				return
			}
			if test.fault != "rollback" {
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
	if tx.fault == "rollback" {
		finish = tx.Tx.Rollback
	}
	if err := finish(); err != nil {
		return err
	}
	if tx.fault == "commit-and-probe" {
		tx.probeError.Store(true)
	}
	return io.ErrUnexpectedEOF
}
