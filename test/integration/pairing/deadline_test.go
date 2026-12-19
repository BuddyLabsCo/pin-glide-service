//go:build integration

package pairing_test

import (
	"context"
	"database/sql"
	"net/http"
	"testing"
	"time"

	"github.com/coder/websocket"
)

func TestClaimRejectsCancellationOrExpiryWhileWaiting(t *testing.T) {
	e := start(t)
	for _, test := range []struct {
		name string
		code string
	}{
		{"cancellation", "pairing_session_closed"},
		{"expiry", "pairing_session_expired"},
	} {
		t.Run(test.name, func(t *testing.T) {
			sender := e.sender(t, "", "openid-claim-"+test.name)
			session, token := e.createSession(t, "new_receiver", "", "")
			tx := e.lockPairingWork(t, `
				SELECT id FROM pin_glide.identity_accounts WHERE id = $1 FOR UPDATE`, sender.AccountID)
			path := "/v2/pairing-sessions/" + session.SessionID
			claimed := e.postWhileLocked(t, tx, path+"/authorize", `{}`, sender.UserSession.Token)
			if test.name == "cancellation" {
				if status, body := e.request(t, http.MethodDelete, path, "", token); status != http.StatusNoContent {
					t.Fatalf("Receiver cancellation = %d %s, want 204", status, body)
				}
			} else {
				expireLockedSession(t, tx, session.SessionID)
			}
			if err := tx.Commit(); err != nil {
				t.Fatal(err)
			}
			result := <-claimed
			if result.status != http.StatusGone || decodeProblem(t, result.body).Code != test.code {
				t.Fatalf("delayed claim = %d %s, want 410 %s", result.status, result.body, test.code)
			}
			if held := e.heldReceivers(t, sender.SenderID); held != 0 {
				t.Errorf("delayed claim left %d reservations, want none", held)
			}
		})
	}
}

func TestFinalReportRejectsExpiryWhileWaitingForSenderCapacity(t *testing.T) {
	e := start(t)
	sender := e.sender(t, "", "openid-final-report-expiry")
	for range 4 {
		e.readySession(t, sender)
	}
	held, restricted := e.claimNewReceiver(t, sender, "")
	if status, _, body := e.complete(t, held.SessionID, sender.UserSession.Token); status != http.StatusOK {
		t.Fatalf("Sender report = %d %s, want 200", status, body)
	}
	tx := e.lockPairingWork(t, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, sender.SenderID)

	var expiresAt time.Time
	if err := e.pool.QueryRowContext(t.Context(), `
		UPDATE pin_glide.pairing_sessions SET expires_at = clock_timestamp() + interval '3 seconds'
		WHERE id = $1 RETURNING expires_at`, held.SessionID).Scan(&expiresAt); err != nil {
		t.Fatal(err)
	}
	reported := e.postWhileLocked(t, tx, "/v2/pairing-sessions/"+held.SessionID+"/complete",
		`{"keyConfirmation":"confirmed"}`, restricted)
	time.Sleep(time.Until(expiresAt))
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	result := <-reported
	if result.status != http.StatusUnauthorized || decodeProblem(t, result.body).Code != "credential_expired" {
		t.Fatalf("delayed final report = %d %s, want 401 credential_expired", result.status, result.body)
	}
	if count := e.count(t, `SELECT count(*) FROM pin_glide.pairing_sessions
		WHERE id = $1 AND receiver_confirmed_at IS NOT NULL`, held.SessionID); count != 0 {
		t.Fatal("the late Receiver report was recorded")
	}

	replacement, _ := e.readySession(t, sender)
	status, active, body := e.listOwnReceivers(t, sender.UserSession.Token)
	if status != http.StatusOK || len(active) != 5 {
		t.Fatalf("Receiver list = %d %s, want five active associations", status, body)
	}
	for _, association := range active {
		if association.ReceiverID == held.ReceiverID {
			t.Fatalf("expired reservation activated alongside Receiver %s", replacement.ReceiverID)
		}
	}
}

func TestRedemptionRejectsExpiryWhileWaitingForSession(t *testing.T) {
	e := start(t)
	sender := e.sender(t, "", "openid-redeem-expiry")
	session, token := e.readySession(t, sender)
	tx := e.lockPairingWork(t, `SELECT id FROM pin_glide.pairing_sessions WHERE id = $1 FOR UPDATE`, session.SessionID)
	redeemed := e.postWhileLocked(t, tx, "/v2/pairing-sessions/"+session.SessionID+"/receiver-token",
		`{"operationId":"initial-redemption","attempt":0}`, token)
	expireLockedSession(t, tx, session.SessionID)
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	result := <-redeemed
	if result.status != http.StatusUnauthorized || decodeProblem(t, result.body).Code != "credential_expired" {
		t.Fatalf("delayed redemption = %d %s, want 401 credential_expired", result.status, result.body)
	}
	if credentials, _ := e.currentCredential(t, session.ReceiverID); credentials != 0 {
		t.Fatalf("delayed redemption issued %d Receiver credentials, want none", credentials)
	}
}

func TestIdlePairingSubscriptionClosesAtExpiry(t *testing.T) {
	e := start(t)
	session, credential := e.createSession(t, "new_receiver", "", "")
	e.exec(t, `UPDATE pin_glide.pairing_sessions SET expires_at = clock_timestamp() + interval '2 seconds' WHERE id = $1`,
		session.SessionID)
	socket := e.dial(t, session.SessionID, credential)
	var initial struct {
		Type string `json:"type"`
	}
	readFrame(t, socket, &initial)
	if initial.Type != "pairing_state" {
		t.Fatalf("initial frame = %q, want pairing_state", initial.Type)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if _, _, err := socket.Read(ctx); websocket.CloseStatus(err) != websocket.StatusPolicyViolation {
		t.Fatalf("idle subscription ended with %v, want Close 1008", err)
	}
}

type blockedResponse struct {
	status int
	body   []byte
}

func (e *environment) lockPairingWork(t *testing.T, statement, id string) *sql.Tx {
	t.Helper()
	tx, err := e.pool.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback() })
	if _, err := tx.ExecContext(t.Context(), statement, id); err != nil {
		t.Fatal(err)
	}
	return tx
}

func (e *environment) postWhileLocked(t *testing.T, tx *sql.Tx, path, body, credential string) <-chan blockedResponse {
	t.Helper()
	var blocker int
	if err := tx.QueryRowContext(t.Context(), `SELECT pg_backend_pid()`).Scan(&blocker); err != nil {
		t.Fatal(err)
	}
	response := make(chan blockedResponse, 1)
	go func() {
		defer close(response)
		status, body := e.post(t, path, body, credential)
		response <- blockedResponse{status, body}
	}()

	deadline := time.Now().Add(5 * time.Second)
	for e.count(t, `SELECT count(*) FROM pg_stat_activity WHERE $1 = ANY(pg_blocking_pids(pid))`, blocker) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("request never waited for the test transaction")
		}
		time.Sleep(10 * time.Millisecond)
	}
	return response
}

func expireLockedSession(t *testing.T, tx *sql.Tx, sessionID string) {
	t.Helper()
	if _, err := tx.ExecContext(t.Context(), `
		UPDATE pin_glide.pairing_sessions SET expires_at = clock_timestamp() WHERE id = $1`, sessionID); err != nil {
		t.Fatal(err)
	}
}
