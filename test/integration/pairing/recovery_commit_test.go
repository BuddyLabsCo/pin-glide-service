//go:build integration

package pairing_test

import (
	"context"
	"database/sql/driver"
	"errors"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/BuddyLabsCo/pin-glide-service/internal/protocol"
	"github.com/BuddyLabsCo/pin-glide-service/test/integration/harness"
	"github.com/coder/websocket"
)

func TestRecoveryApprovalClosesIssuedGrantAfterSenderDisconnect(t *testing.T) {
	connector := &recoveryCommitConnector{committed: make(chan struct{})}
	e := startWithConnector(t, databases.New(t), nil, func(base driver.Connector) driver.Connector {
		connector.Connector = base
		return connector
	})
	const subject = "recovery-disconnect"
	owner := e.sender(t, "owner", subject)
	association, _ := e.paired(t, owner, "Phone")
	older, oldB := e.approvedRecovery(t, owner, association.ReceiverID, subject, association.PairingID)
	const operation = "original-redemption"
	status, issued, payload := e.redeem(t, older.SessionID, oldB, operation, 0)
	if status != http.StatusOK {
		t.Fatalf("original redemption = %d (%d response bytes)", status, len(payload))
	}
	pairingSocket := e.dial(t, older.SessionID, oldB)
	var snapshot protocol.PairingState
	readFrame(t, pairingSocket, &snapshot)
	if snapshot.Session.State != "credential_issued" {
		t.Fatalf("original session = %q, want an unclaimed R", snapshot.Session.State)
	}

	newer, newB := e.createRecovery(t, association.ReceiverID)
	m := owner.UserSession.Token
	challenge := harness.RecoveryChallenge(t, e.service, m, newer.ReceiverID, newer.SessionID)
	proof := recoveryProof(t, e, challenge, subject, nil)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	connector.armed.Store(true)
	approval := e.postAsync(ctx, "/v2/pairing-sessions/"+newer.SessionID+"/authorize", proof, m)
	select {
	case <-connector.committed:
		cancel()
	case <-time.After(5 * time.Second):
		t.Fatal("recovery approval did not commit")
	}
	if result := <-approval; !errors.Is(result.err, context.Canceled) {
		t.Fatalf("approval completed without request cancellation: %d, %v", result.status, result.err)
	}

	readFrame(t, pairingSocket, &snapshot)
	if snapshot.Session.State != "superseded" {
		t.Fatalf("original session notification = %q, want superseded", snapshot.Session.State)
	}
	requireClose(t, pairingSocket, websocket.StatusPolicyViolation)
	if status, _, payload := e.redeem(t, older.SessionID, oldB, operation, 1); status != http.StatusGone ||
		decodeProblem(t, payload).Code != "pairing_session_closed" {
		t.Fatalf("original retransmission after supersession = %d, want pairing_session_closed", status)
	}
	live := receiverConnected(t, e, issued.ReceiverToken)
	if status, _, payload := e.reportRecovery(t, newer.SessionID, m, `{"keyConfirmation":"confirmed"}`); status != http.StatusOK {
		t.Fatalf("Sender report = %d: %s", status, payload)
	}
	if status, _, payload := e.reportRecovery(t, newer.SessionID, newB, retainedReport(association.PairingID)); status != http.StatusOK {
		t.Fatalf("Receiver report = %d: %s", status, payload)
	}
	if status, _, payload := e.redeem(t, newer.SessionID, newB, "replacement", 0); status != http.StatusOK {
		t.Fatalf("replacement redemption = %d (%d response bytes)", status, len(payload))
	}
	requireClose(t, live, websocket.StatusPolicyViolation)
	receiverRejected(t, e, issued.ReceiverToken, http.StatusUnauthorized, "credential_invalid")
}

type recoveryCommitConnector struct {
	driver.Connector
	armed     atomic.Bool
	committed chan struct{}
}

func (c *recoveryCommitConnector) Connect(ctx context.Context) (driver.Conn, error) {
	conn, err := c.Connector.Connect(ctx)
	if err != nil {
		return nil, err
	}
	return &recoveryCommitConn{Conn: conn, NamedValueChecker: conn.(driver.NamedValueChecker), connector: c}, nil
}

type recoveryCommitConn struct {
	driver.Conn
	driver.NamedValueChecker
	connector *recoveryCommitConnector
}

func (c *recoveryCommitConn) BeginTx(ctx context.Context, options driver.TxOptions) (driver.Tx, error) {
	tx, err := c.Conn.(driver.ConnBeginTx).BeginTx(ctx, options)
	if err != nil || !c.connector.armed.Swap(false) {
		return tx, err
	}
	return &recoveryCommitTx{Tx: tx, ctx: ctx, committed: c.connector.committed}, nil
}

type recoveryCommitTx struct {
	driver.Tx
	ctx       context.Context
	committed chan struct{}
}

func (tx *recoveryCommitTx) Commit() error {
	if err := tx.Tx.Commit(); err != nil {
		return err
	}
	// Delay the driver's reply until the HTTP cancellation reaches the Service.
	close(tx.committed)
	select {
	case <-tx.ctx.Done():
		return nil
	case <-time.After(5 * time.Second):
		return errors.New("approval request was not canceled")
	}
}
