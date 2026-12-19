//go:build integration

package pairing_test

import (
	"context"
	"database/sql"
	"encoding/json"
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

func TestClaimRollsBackWhenRegistrationWriteOutlastsSession(t *testing.T) {
	e := start(t)
	sender := e.sender(t, "", "openid-claim-expired-write")
	session, _ := e.createSession(t, "new_receiver", "", "")
	expiresAt := e.shortDeadline(t, session.SessionID)
	tx := e.lockPairingWork(t, `SELECT id FROM pin_glide.identity_receiver_registrations WHERE id = $1 FOR UPDATE`, session.ReceiverID)
	claimed := e.postWhileLocked(t, tx, "/v2/pairing-sessions/"+session.SessionID+"/authorize", `{}`, sender.UserSession.Token)
	commitAfterDeadline(t, tx, expiresAt)

	result := <-claimed
	if result.status != http.StatusGone || result.code() != "pairing_session_expired" {
		t.Fatalf("delayed claim = %d %q, want 410 pairing_session_expired", result.status, result.code())
	}
	if state := e.sessionState(t, session.SessionID); state != "awaiting_authorization" {
		t.Errorf("delayed claim left session %q, want awaiting_authorization", state)
	}
	if held := e.heldReceivers(t, sender.SenderID); held != 0 {
		t.Errorf("delayed claim left %d reservations, want none", held)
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

	expiresAt := e.shortDeadline(t, held.SessionID)
	reported := e.postWhileLocked(t, tx, "/v2/pairing-sessions/"+held.SessionID+"/complete",
		`{"keyConfirmation":"confirmed"}`, restricted)
	commitAfterDeadline(t, tx, expiresAt)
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

func TestExpiredReplacementKeepsTheWorkingPairing(t *testing.T) {
	e := start(t)
	sender := e.sender(t, "", "openid-expired-replacement")
	original, credential := e.paired(t, sender, "Current")
	offer, restricted := e.addSender(t, original.ReceiverID, credential.ReceiverToken)
	if status, _, _ := e.authorize(t, offer.SessionID, "Replacement", sender.UserSession.Token); status != http.StatusOK {
		t.Fatalf("claim replacement = %d, want 200", status)
	}
	if status, _, _ := e.complete(t, offer.SessionID, sender.UserSession.Token); status != http.StatusOK {
		t.Fatalf("Sender report = %d, want 200", status)
	}
	expiresAt := e.shortDeadline(t, offer.SessionID)
	tx := e.lockPairingWork(t, `SELECT id FROM pin_glide.pairing_pairings WHERE id = $1 FOR UPDATE`, original.PairingID)
	reported := e.postWhileLocked(t, tx, "/v2/pairing-sessions/"+offer.SessionID+"/complete",
		`{"keyConfirmation":"confirmed"}`, restricted)
	commitAfterDeadline(t, tx, expiresAt)

	result := <-reported
	if result.status != http.StatusUnauthorized || result.code() != "credential_expired" {
		t.Fatalf("delayed replacement = %d %q, want 401 credential_expired", result.status, result.code())
	}
	status, active, _ := e.listOwnReceivers(t, sender.UserSession.Token)
	if status != http.StatusOK || len(active) != 1 || active[0].PairingID != original.PairingID {
		t.Fatalf("Receiver list = %d %+v, want the original Pairing %s", status, active, original.PairingID)
	}
	if count := e.count(t, `SELECT count(*) FROM pin_glide.pairing_sessions
		WHERE id = $1 AND receiver_confirmed_at IS NOT NULL`, offer.SessionID); count != 0 {
		t.Fatal("the expired replacement recorded the Receiver report")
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
	if result.status != http.StatusUnauthorized || result.code() != "credential_expired" {
		t.Fatalf("delayed redemption = %d %q, want 401 credential_expired", result.status, result.code())
	}
	if credentials, _ := e.currentCredential(t, session.ReceiverID); credentials != 0 {
		t.Fatalf("delayed redemption issued %d Receiver credentials, want none", credentials)
	}
}

func TestExpiredRedemptionRetransmissionKeepsTheOriginalCredential(t *testing.T) {
	e := start(t)
	sender := e.sender(t, "", "openid-expired-retransmission")
	session, restricted := e.readySession(t, sender)
	status, original, _ := e.redeem(t, session.SessionID, restricted, "redemption", 0)
	if status != http.StatusOK {
		t.Fatalf("initial redemption = %d, want 200", status)
	}
	expiresAt := e.shortDeadline(t, session.SessionID)
	tx := e.lockPairingWork(t, `SELECT receiver_id FROM pin_glide.identity_receiver_credentials WHERE receiver_id = $1 AND revoked_at IS NULL FOR UPDATE`,
		session.ReceiverID)
	redeemed := e.postWhileLocked(t, tx, "/v2/pairing-sessions/"+session.SessionID+"/receiver-token",
		`{"operationId":"redemption","attempt":1}`, restricted)
	commitAfterDeadline(t, tx, expiresAt)

	result := <-redeemed
	if result.status != http.StatusUnauthorized || result.code() != "credential_expired" {
		t.Fatalf("delayed retransmission = %d %q, want 401 credential_expired", result.status, result.code())
	}
	if count, generation := e.currentCredential(t, session.ReceiverID); count != 1 || generation != 1 {
		t.Errorf("delayed retransmission left %d current credentials at generation %d, want generation 1 only", count, generation)
	}
	receiverConnected(t, e, original.ReceiverToken)
}

func TestIdlePairingSubscriptionClosesAtExpiry(t *testing.T) {
	e := start(t)
	session, credential := e.createSession(t, "new_receiver", "", "")
	expiresAt := e.shortDeadline(t, session.SessionID)
	socket := e.dial(t, session.SessionID, credential)
	var initial struct {
		Type string `json:"type"`
	}
	readFrame(t, socket, &initial)
	if initial.Type != "pairing_state" {
		t.Fatalf("initial frame = %q, want pairing_state", initial.Type)
	}
	const closeTolerance = time.Second
	ctx, cancel := context.WithDeadline(t.Context(), expiresAt.Add(closeTolerance))
	defer cancel()
	if _, _, err := socket.Read(ctx); websocket.CloseStatus(err) != websocket.StatusPolicyViolation {
		t.Fatalf("idle subscription ended with %v, want Close 1008", err)
	}
	if delta := time.Since(expiresAt); delta < -25*time.Millisecond || delta > closeTolerance {
		t.Errorf("idle subscription closed %s relative to its deadline", delta)
	}
}

type blockedResponse struct {
	status int
	body   []byte
	err    error
}

func (r blockedResponse) code() string {
	if r.status < http.StatusBadRequest {
		return ""
	}
	var p problem
	if err := json.Unmarshal(r.body, &p); err != nil {
		return ""
	}
	return p.Code
}

func (e *environment) shortDeadline(t *testing.T, sessionID string) time.Time {
	t.Helper()
	var expiresAt time.Time
	if err := e.pool.QueryRowContext(t.Context(), `
		UPDATE pin_glide.pairing_sessions SET expires_at = clock_timestamp() + interval '3 seconds'
		WHERE id = $1 RETURNING expires_at`, sessionID).Scan(&expiresAt); err != nil {
		t.Fatal(err)
	}
	return expiresAt
}

func commitAfterDeadline(t *testing.T, tx *sql.Tx, expiresAt time.Time) {
	t.Helper()
	time.Sleep(time.Until(expiresAt))
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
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
	blocker := backendPID(t, tx)
	response := e.postAsync(t.Context(), path, body, credential)
	e.waitForBlocked(t, blocker, 1)
	return response
}

func backendPID(t *testing.T, tx *sql.Tx) int {
	t.Helper()
	var blocker int
	if err := tx.QueryRowContext(t.Context(), `SELECT pg_backend_pid()`).Scan(&blocker); err != nil {
		t.Fatal(err)
	}
	return blocker
}

func (e *environment) postAsync(ctx context.Context, path, body, credential string) <-chan blockedResponse {
	response := make(chan blockedResponse, 1)
	go func() {
		status, payload, err := e.doRequest(ctx, http.MethodPost, path, body, credential)
		response <- blockedResponse{status, payload, err}
	}()
	return response
}

func (e *environment) waitForBlocked(t *testing.T, blocker, count int) int {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		var pid int
		err := e.pool.QueryRowContext(t.Context(), `
SELECT min(pid) FROM pg_stat_activity WHERE $1 = ANY(pg_blocking_pids(pid)) HAVING count(*) >= $2`, blocker, count).Scan(&pid)
		if err == nil {
			return pid
		}
		if err != sql.ErrNoRows {
			t.Fatal(err)
		}
		if time.Now().After(deadline) {
			t.Fatalf("fewer than %d requests waited for database backend %d", count, blocker)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func expireLockedSession(t *testing.T, tx *sql.Tx, sessionID string) {
	t.Helper()
	if _, err := tx.ExecContext(t.Context(), `
		UPDATE pin_glide.pairing_sessions SET expires_at = clock_timestamp() WHERE id = $1`, sessionID); err != nil {
		t.Fatal(err)
	}
}
