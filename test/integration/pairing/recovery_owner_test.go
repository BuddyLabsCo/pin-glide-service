//go:build integration

package pairing_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/BuddyLabsCo/pin-glide-service/internal/protocol"
	"github.com/BuddyLabsCo/pin-glide-service/test/integration/harness"
	"github.com/coder/websocket"
)

func TestRecoveryOwnerProofIsBoundAndSingleUse(t *testing.T) {
	e := start(t)
	owner := e.sender(t, "unused", "recovery-owner")
	paired, _ := e.paired(t, owner, "Receiver")
	first, restricted := e.createRecovery(t, paired.ReceiverID)
	second, _ := e.createRecovery(t, paired.ReceiverID)
	m := owner.UserSession.Token

	status, payload := e.post(t, "/v2/auth/owner/init",
		`{"operation":"recover_receiver","deviceId":"`+paired.ReceiverID+`","pairingSessionId":"`+first.SessionID+`"}`, m)
	if status != http.StatusOK {
		t.Fatalf("owner init = %d, want 200: %s", status, payload)
	}
	var challenge protocol.LoginChallenge
	if err := json.Unmarshal(payload, &challenge); err != nil {
		t.Fatal(err)
	}
	if !challenge.ExpiresAt.Equal(first.ExpiresAt) {
		t.Fatalf("challenge expires at %s, session ends at %s", challenge.ExpiresAt, first.ExpiresAt)
	}

	proof := recoveryProof(t, e, challenge, "recovery-owner", nil)
	if status, _, payload := e.claim(t, second.SessionID, proof, m); status != http.StatusUnauthorized {
		t.Fatalf("proof used on another session = %d, want 401: %s", status, payload)
	}
	type result struct {
		status  int
		payload []byte
		err     error
	}
	results := make(chan result, 2)
	for range 2 {
		go func() {
			status, payload, err := e.doRequest(t.Context(), http.MethodPost,
				"/v2/pairing-sessions/"+first.SessionID+"/authorize", proof, m)
			results <- result{status, payload, err}
		}()
	}
	successes := 0
	for range 2 {
		response := <-results
		if response.err != nil {
			t.Fatal(response.err)
		}
		if response.status == http.StatusUnauthorized {
			continue
		}
		var view sessionView
		if response.status != http.StatusOK || json.Unmarshal(response.payload, &view) != nil ||
			view.State != "awaiting_confirmation" || view.PairingID != "" {
			t.Fatalf("bound approval = %d: %s", response.status, response.payload)
		}
		for _, field := range []string{"userSession", "uploader", "refresh", "receiverToken", "pairingToken"} {
			if strings.Contains(string(response.payload), `"`+field+`"`) {
				t.Fatalf("approval included credential field %q", field)
			}
		}
		successes++
	}
	if successes != 1 {
		t.Fatalf("accepted %d concurrent approvals, want one", successes)
	}
	if status, _, payload := e.claim(t, first.SessionID, proof, m); status != http.StatusUnauthorized {
		t.Fatalf("proof replay = %d, want 401: %s", status, payload)
	}
	if status, _, payload := e.redeem(t, first.SessionID, restricted, "before-reports", 0); status != http.StatusConflict {
		t.Fatalf("redemption before completion = %d, want 409: %s", status, payload)
	}
}

func TestRecoveryAtReceiverLimitAfterReactivation(t *testing.T) {
	e := start(t)
	const label = "full-account"
	owner := e.sender(t, "unused", label)
	retained, old := e.paired(t, owner, "Recovery target")
	for range 4 {
		e.paired(t, owner, "Other Receiver")
	}
	live := receiverConnected(t, e, old.ReceiverToken)
	session, restricted := e.createRecovery(t, retained.ReceiverID)
	m := owner.UserSession.Token
	e.exec(t, `UPDATE pin_glide.pairing_sessions SET expires_at = expires_at - interval '30 seconds' WHERE id = $1`, session.SessionID)
	challenge := harness.RecoveryChallenge(t, e.service, m, session.ReceiverID, session.SessionID)
	stale := recoveryProof(t, e, challenge, label, map[string]any{"auth_time": time.Now().Add(-15 * time.Second).Unix()})
	if status, _, payload := e.claim(t, session.SessionID, stale, m); status != http.StatusUnauthorized {
		t.Fatalf("auth_time before the shortened challenge was issued = %d, want 401: %s", status, payload)
	}
	proof := recoveryProof(t, e, challenge, label, nil)

	e.casdoor.StatusFault.Store("unavailable")
	if status, _, payload := e.claim(t, session.SessionID, proof, m); status != http.StatusServiceUnavailable {
		t.Fatalf("inconclusive status = %d, want 503: %s", status, payload)
	}
	e.casdoor.StatusFault.Store("disabled")
	if status, _, payload := e.claim(t, session.SessionID, proof, m); status != http.StatusUnauthorized {
		t.Fatalf("confirmed inactivity = %d, want 401: %s", status, payload)
	}
	requireClose(t, live, websocket.StatusPolicyViolation)
	if status, _, payload := e.redeem(t, session.SessionID, restricted, "disabled", 0); status != http.StatusGone {
		t.Fatalf("disabled recovery = %d, want 410: %s", status, payload)
	}

	e.casdoor.StatusFault.Store("")
	var restored bundle
	harness.SignIn(t, e.service, e.casdoor, label, &owner.SenderID, &restored)
	expired, _ := e.createRecovery(t, retained.ReceiverID)
	challenge = harness.RecoveryChallenge(t, e.service, restored.UserSession.Token, expired.ReceiverID, expired.SessionID)
	proof = recoveryProof(t, e, challenge, label, nil)
	e.exec(t, `UPDATE pin_glide.pairing_sessions SET expires_at = clock_timestamp() WHERE id = $1`, expired.SessionID)
	if status, _, payload := e.claim(t, expired.SessionID, proof, restored.UserSession.Token); status != http.StatusGone {
		t.Fatalf("expired recovery session = %d, want 410: %s", status, payload)
	}

	recovery, b := e.approvedRecovery(t, restored, retained.ReceiverID, label, retained.PairingID)
	if status, _, payload := e.redeem(t, recovery.SessionID, restored.UserSession.Token, "sender", 0); status != http.StatusUnauthorized {
		t.Fatalf("Sender redemption = %d, want 401: %s", status, payload)
	}
	status, replacement, payload := e.redeem(t, recovery.SessionID, b, "recovered", 0)
	if status != http.StatusOK || replacement.ReceiverID != retained.ReceiverID {
		t.Fatalf("Receiver redemption = %d: %s", status, payload)
	}
	receiverRejected(t, e, old.ReceiverToken, http.StatusUnauthorized, "credential_invalid")
	receiverConnected(t, e, replacement.ReceiverToken)

	status, associations, payload := e.listOwnReceivers(t, restored.UserSession.Token)
	if status != http.StatusOK || len(associations) != 5 {
		t.Fatalf("Receiver list at capacity = %d, %d Pairings: %s", status, len(associations), payload)
	}
	for _, association := range associations {
		if association.PairingID == retained.PairingID {
			return
		}
	}
	t.Fatal("recovery removed the retained Pairing")
}

// The session deadline can shorten the challenge, so wait for a whole second
// after initialization instead of inferring issuance from the returned expiry.
func recoveryProof(t *testing.T, e *environment, challenge protocol.LoginChallenge, label string, claims map[string]any) string {
	t.Helper()
	time.Sleep(time.Until(time.Now().Truncate(time.Second).Add(time.Second)))
	return harness.OwnerProofForChallenge(t, e.casdoor, challenge, harness.FixtureSubject(label), claims)
}

func TestRecoveryAndAddSenderClaimsShareReceiverLock(t *testing.T) {
	e := start(t)
	const subject = "overlapping-claims"
	owner := e.sender(t, "owner", subject)
	paired, issued := e.paired(t, owner, "Phone")
	add, _ := e.addSender(t, paired.ReceiverID, issued.ReceiverToken)
	recovery, _ := e.createRecovery(t, paired.ReceiverID)
	credential := owner.UserSession.Token
	challenge := harness.RecoveryChallenge(t, e.service, credential, recovery.ReceiverID, recovery.SessionID)
	proof := recoveryProof(t, e, challenge, subject, nil)

	locked := e.lockPairingWork(t, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, paired.ReceiverID)
	blocker := backendPID(t, locked)
	approval := e.postAsync(t.Context(), "/v2/pairing-sessions/"+recovery.SessionID+"/authorize", proof, credential)
	addClaim := e.postAsync(t.Context(), "/v2/pairing-sessions/"+add.SessionID+"/authorize", `{}`, credential)
	e.waitForBlocked(t, blocker, 2)
	if err := locked.Commit(); err != nil {
		t.Fatal(err)
	}
	requireResponse(t, "recovery approval", <-approval, http.StatusOK, "")
	requireResponse(t, "add Sender claim", <-addClaim, http.StatusOK, "")
}
