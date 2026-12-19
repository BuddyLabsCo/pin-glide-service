//go:build integration

package pairing_test

import (
	"net/http"
	"testing"

	"github.com/BuddyLabsCo/pin-glide-service/internal/protocol"
	"github.com/BuddyLabsCo/pin-glide-service/test/integration/harness"
	"github.com/coder/websocket"
)

// A public Receiver ID authorizes nothing: recovery requires the management
// credential of a Sender that owns the Receiver together with fresh proof of
// that Sender's Account, and every other caller stays unable to confirm which
// Receivers exist.
func TestRecoveryRequiresTheOwningSendersFreshProof(t *testing.T) {
	environment := start(t)
	owner := environment.sender(t, "code-owner-proof", "openid-owner-proof")
	foreign := environment.sender(t, "code-foreign-proof", "openid-foreign-proof")

	association, _ := environment.paired(t, owner, "Phone")
	otherReceiver, _ := environment.paired(t, owner, "Second Receiver")

	recovery, restricted := environment.createRecovery(t, association.ReceiverID)
	if restricted == "" {
		t.Fatal("the anonymous recovery session returned no restricted credential")
	}
	for _, tc := range []struct {
		name, credential, receiverID, sessionID string
	}{
		{"foreign Sender", foreign.UserSession.Token, association.ReceiverID, recovery.SessionID},
		{"wrong Receiver", owner.UserSession.Token, otherReceiver.ReceiverID, recovery.SessionID},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status, payload := environment.post(t, "/v2/auth/owner/init",
				`{"operation":"recover_receiver","deviceId":"`+tc.receiverID+`","pairingSessionId":"`+tc.sessionID+`"}`, tc.credential)
			if status != http.StatusNotFound || decodeProblem(t, payload).Code != "resource_not_found" {
				t.Fatalf("owner challenge = %d, want resource_not_found: %s", status, payload)
			}
		})
	}
	challenge := harness.RecoveryChallenge(t, environment.service, owner.UserSession.Token, recovery.ReceiverID, recovery.SessionID)
	proof := recoveryProof(t, environment, challenge, "openid-foreign-proof", nil)
	status, _, payload := environment.claim(t, recovery.SessionID, proof, owner.UserSession.Token)
	if status != http.StatusUnauthorized || decodeProblem(t, payload).Code != "credential_invalid" {
		t.Errorf("foreign subject = %d, want credential_invalid: %s", status, payload)
	}
	proof = recoveryProof(t, environment, challenge, "openid-owner-proof", nil)
	status, _, payload = environment.claim(t, recovery.SessionID, proof, foreign.UserSession.Token)
	if status != http.StatusUnauthorized || decodeProblem(t, payload).Code != "credential_invalid" {
		t.Errorf("foreign Sender = %d, want credential_invalid: %s", status, payload)
	}

	// An unknown Receiver is invisible at creation as well.
	status, payload = environment.post(t, "/v2/pairing-sessions", `{"mode":"recover_receiver","receiverId":"unknown"}`, "")
	if status != http.StatusNotFound {
		t.Errorf("recovery of an unknown Receiver = %d, want 404: %s", status, payload)
	}
}

// The missing-key report and the retained-key set belong to recovery alone:
// recovery accepts them from the authenticated side that owns that fact, and
// every other combination is a validation failure.
func TestRecoveryReportsAreModeAndSideSpecific(t *testing.T) {
	environment := start(t)
	owner := environment.sender(t, "code-reports", "openid-reports")
	other := environment.sender(t, "code-reports-other", "openid-reports-other")

	association, _ := environment.paired(t, owner, "Phone")
	unrelated, _ := environment.paired(t, other, "Other")

	// A new_receiver session reports only a confirmation, from either side.
	claiming, _ := environment.claimNewReceiver(t, owner, "Two")
	if status, _, payload := environment.reportRecovery(t, claiming.SessionID, owner.UserSession.Token,
		`{"keyConfirmation":"not_available"}`); status != http.StatusUnprocessableEntity {
		t.Errorf("missing-key report outside recovery = %d, want 422: %s", status, payload)
	}
	if status, _, payload := environment.reportRecovery(t, claiming.SessionID, owner.UserSession.Token,
		retainedReport(claiming.PairingID)); status != http.StatusUnprocessableEntity {
		t.Errorf("retained keys outside recovery = %d, want 422: %s", status, payload)
	}

	recovery, restricted := environment.createRecovery(t, association.ReceiverID)
	environment.claimRecovery(t, recovery, "openid-reports", owner)

	// Only the Receiver side holds the local key store, and it must state a set
	// that agrees with its own report.
	if status, _, payload := environment.reportRecovery(t, recovery.SessionID, owner.UserSession.Token,
		retainedReport(association.PairingID)); status != http.StatusUnprocessableEntity {
		t.Errorf("Sender-side retained keys = %d, want 422: %s", status, payload)
	}
	if status, _, payload := environment.reportRecovery(t, recovery.SessionID, restricted,
		`{"keyConfirmation":"not_available","retainedPairingIds":["`+association.PairingID+`"]}`); status != http.StatusUnprocessableEntity {
		t.Errorf("a missing key next to retained Pairing IDs = %d, want 422: %s", status, payload)
	}
	// A Pairing that belongs to another Receiver is not this Receiver's key.
	if status, _, payload := environment.reportRecovery(t, recovery.SessionID, restricted,
		retainedReport(unrelated.PairingID)); status != http.StatusUnprocessableEntity {
		t.Errorf("another Receiver's Pairing ID = %d, want 422: %s", status, payload)
	}
	// A rejected report leaves the session where it was, so the approved
	// recovery still completes with its own key inventory.
	if status, view, payload := environment.reportRecovery(t, recovery.SessionID, restricted,
		retainedReport(association.PairingID)); status != http.StatusOK {
		t.Fatalf("valid Receiver report = %d, want 200: %s", status, payload)
	} else if view.State != "awaiting_confirmation" {
		t.Errorf("one-sided recovery = %+v, want awaiting_confirmation", view)
	}
	if status, view, payload := environment.reportRecovery(t, recovery.SessionID, owner.UserSession.Token,
		`{"keyConfirmation":"confirmed"}`); status != http.StatusOK {
		t.Fatalf("Sender report = %d, want 200: %s", status, payload)
	} else if view.State != "credential_ready" {
		t.Errorf("both-sided recovery = %+v, want credential_ready", view)
	}
}

// Recovery supersedes an older grant that was never redeemed, and a lost
// redemption response costs at most the one permitted retransmission.
func TestRecoverySupersedesAnOlderGrantAndRetransmitsOnce(t *testing.T) {
	environment := start(t)
	owner := environment.sender(t, "code-supersede", "openid-supersede")

	stale, staleToken := environment.readySession(t, owner)
	recovery, restricted := environment.approvedRecovery(t, owner, stale.ReceiverID,
		"openid-supersede", stale.PairingID)
	if state := environment.sessionState(t, stale.SessionID); state != "superseded" {
		t.Errorf("the grant the owner approval replaced = %q, want superseded", state)
	}
	status, _, payload := environment.redeem(t, stale.SessionID, staleToken, "op-stale-grant", 0)
	if status != http.StatusGone {
		t.Fatalf("delayed older issuance = %d, want 410 (%d response bytes)", status, len(payload))
	}
	if code := decodeProblem(t, payload).Code; code != "pairing_session_closed" {
		t.Errorf("delayed older issuance code = %q, want pairing_session_closed", code)
	}

	status, first, payload := environment.redeem(t, recovery.SessionID, restricted, "op-supersede", 0)
	if status != http.StatusOK {
		t.Fatalf("recovery redemption status = %d: %s", status, payload)
	}

	// The lost response is recovered by the one permitted retransmission, which
	// replaces the credential the client could not have saved.
	status, second, payload := environment.redeem(t, recovery.SessionID, restricted, "op-supersede", 1)
	if status != http.StatusOK {
		t.Fatalf("recovery retransmission = %d, want 200: %s", status, payload)
	}
	receiverRejected(t, environment, first.ReceiverToken, http.StatusUnauthorized, "credential_invalid")
	receiverConnected(t, environment, second.ReceiverToken)
	if state := environment.sessionState(t, recovery.SessionID); state != "completed" {
		t.Errorf("recovery session after possession = %q, want completed", state)
	}
}

func TestRecoveryApprovalSupersedesOlderGrantBeforeRedemption(t *testing.T) {
	e := start(t)
	const subject = "recovery-order"
	owner := e.sender(t, "owner", subject)
	association, original := e.paired(t, owner, "Phone")
	live := receiverConnected(t, e, original.ReceiverToken)
	older, olderToken := e.approvedRecovery(t, owner, association.ReceiverID, subject, association.PairingID)
	pairingSocket := e.dial(t, older.SessionID, olderToken)
	var snapshot protocol.PairingState
	readFrame(t, pairingSocket, &snapshot)

	newer, newerToken := e.createRecovery(t, association.ReceiverID)
	e.claimRecovery(t, newer, subject, owner)

	readFrame(t, pairingSocket, &snapshot)
	if snapshot.Session.State != "superseded" {
		t.Fatalf("older session notification = %q, want superseded", snapshot.Session.State)
	}
	requireClose(t, pairingSocket, websocket.StatusPolicyViolation)
	if status, _, payload := e.redeem(t, older.SessionID, olderToken, "older-recovery", 0); status != http.StatusGone {
		t.Fatalf("older redemption following owner approval = %d, want 410 (%d response bytes)", status, len(payload))
	}
	if status, items, payload := e.listOwnReceivers(t, owner.UserSession.Token); status != http.StatusOK ||
		len(items) != 1 || items[0].Presence != "online" {
		t.Fatalf("Receiver presence after older redemption = %d: %s", status, payload)
	}

	if status, _, payload := e.reportRecovery(t, newer.SessionID, owner.UserSession.Token,
		`{"keyConfirmation":"confirmed"}`); status != http.StatusOK {
		t.Fatalf("Sender report = %d: %s", status, payload)
	}
	if status, _, payload := e.reportRecovery(t, newer.SessionID, newerToken,
		retainedReport(association.PairingID)); status != http.StatusOK {
		t.Fatalf("Receiver report = %d: %s", status, payload)
	}
	status, replacement, payload := e.redeem(t, newer.SessionID, newerToken, "newer-recovery", 0)
	if status != http.StatusOK {
		t.Fatalf("newer redemption = %d: %s", status, payload)
	}
	requireClose(t, live, websocket.StatusPolicyViolation)
	receiverRejected(t, e, original.ReceiverToken, http.StatusUnauthorized, "credential_invalid")
	receiverConnected(t, e, replacement.ReceiverToken)
	if state := e.pairingState(t, association.PairingID); state != "active" {
		t.Errorf("preserved association state = %q, want active", state)
	}
}

// For sessions created in the same instant, a committed issuance takes
// precedence over a later approval, regardless of either session ID.
func TestRecoveryOfTheSameInstantKeepsTheIssuanceThatCommitted(t *testing.T) {
	environment := start(t)
	owner := environment.sender(t, "code-instant", "openid-instant")

	association, _ := environment.paired(t, owner, "Phone")
	first, firstToken := environment.createRecovery(t, association.ReceiverID)
	second, secondToken := environment.createRecovery(t, association.ReceiverID)
	// The service stamps each session when it creates it, so the equal instant
	// this test needs is forced below, with the losing session held back until
	// after the other one redeems.
	issuing, issuingToken, delayed, delayedToken := first, firstToken, second, secondToken
	if delayed.SessionID < issuing.SessionID {
		issuing, issuingToken, delayed, delayedToken = second, secondToken, first, firstToken
	}
	environment.exec(t, `UPDATE pin_glide.pairing_sessions
SET created_at = (SELECT created_at FROM pin_glide.pairing_sessions WHERE id = $1)
WHERE id = $2`, issuing.SessionID, delayed.SessionID)

	// The delayed session is still unclaimed when the other one issues.
	environment.claimRecovery(t, issuing, "openid-instant", owner)
	if status, _, payload := environment.reportRecovery(t, issuing.SessionID, owner.UserSession.Token,
		`{"keyConfirmation":"confirmed"}`); status != http.StatusOK {
		t.Fatalf("Sender recovery report = %d, want 200: %s", status, payload)
	}
	if status, _, payload := environment.reportRecovery(t, issuing.SessionID, issuingToken,
		retainedReport(association.PairingID)); status != http.StatusOK {
		t.Fatalf("Receiver recovery report = %d, want 200: %s", status, payload)
	}
	status, working, payload := environment.redeem(t, issuing.SessionID, issuingToken, "op-instant-issuing", 0)
	if status != http.StatusOK {
		t.Fatalf("redemption of the same-instant grant = %d, want 200: %s", status, payload)
	}

	delayedSocket := environment.dial(t, delayed.SessionID, delayedToken)
	var snapshot protocol.PairingState
	readFrame(t, delayedSocket, &snapshot)
	challenge := harness.RecoveryChallenge(t, environment.service, owner.UserSession.Token, delayed.ReceiverID, delayed.SessionID)
	proof := recoveryProof(t, environment, challenge, "openid-instant", nil)
	if status, _, payload := environment.claim(t, delayed.SessionID, proof, owner.UserSession.Token); status != http.StatusGone ||
		decodeProblem(t, payload).Code != "pairing_session_closed" {
		t.Fatalf("delayed same-instant approval = %d, want pairing_session_closed", status)
	}

	if state := environment.sessionState(t, delayed.SessionID); state != "superseded" {
		t.Fatalf("delayed same-instant session = %q, want superseded", state)
	}
	readFrame(t, delayedSocket, &snapshot)
	if snapshot.Session.State != "superseded" {
		t.Fatalf("delayed session notification = %q, want superseded", snapshot.Session.State)
	}
	requireClose(t, delayedSocket, websocket.StatusPolicyViolation)
	assertSubscriptionRejected(t, environment, delayed.SessionID, rejectedSubscription{
		name: "superseded Receiver", credential: delayedToken, wantStatus: http.StatusGone, wantCode: "pairing_session_closed",
	})
	if status, payload := environment.post(t, "/v2/auth/owner/init",
		`{"operation":"recover_receiver","deviceId":"`+delayed.ReceiverID+`","pairingSessionId":"`+delayed.SessionID+`"}`,
		owner.UserSession.Token); status != http.StatusGone || decodeProblem(t, payload).Code != "pairing_session_closed" {
		t.Fatalf("new challenge for superseded session = %d, want pairing_session_closed", status)
	}

	// The credential the first issuance handed out still authorizes the shared
	// delivery channel, and the preserved association still forwards.
	receiverConnected(t, environment, working.ReceiverToken)
	if state := environment.pairingState(t, association.PairingID); state != "active" {
		t.Errorf("preserved association state = %q, want active", state)
	}
}

// The restricted credential's five-minute lifetime bounds redemption only: a
// lapsed recovery session leaves the Pairings it preserved forwarding, and
// owner-approved recovery remains available afterwards.
func TestRecoveryExpiryKeepsPreservedAssociationsAndStaysAvailable(t *testing.T) {
	environment := start(t)
	owner := environment.sender(t, "code-expiry", "openid-expiry")

	association, issued := environment.paired(t, owner, "Phone")
	expired, expiredToken := environment.approvedRecovery(t, owner, association.ReceiverID,
		"openid-expiry", association.PairingID)
	environment.exec(t, `UPDATE pin_glide.pairing_sessions SET expires_at = now() - interval '1 second' WHERE id = $1`,
		expired.SessionID)

	status, _, payload := environment.redeem(t, expired.SessionID, expiredToken, "op-expired-recovery", 0)
	if status != http.StatusUnauthorized {
		t.Fatalf("redemption after B expiry = %d, want 401: %s", status, payload)
	}
	if code := decodeProblem(t, payload).Code; code != "credential_expired" {
		t.Errorf("expired recovery redemption code = %q, want credential_expired", code)
	}
	if state := environment.pairingState(t, association.PairingID); state != "active" {
		t.Errorf("association after a lapsed recovery = %q, want active", state)
	}
	receiverConnected(t, environment, issued.ReceiverToken)

	// The owner approves recovery again and replaces the credential it never
	// received.
	later, laterToken := environment.approvedRecovery(t, owner, association.ReceiverID,
		"openid-expiry", association.PairingID)
	status, replacement, payload := environment.redeem(t, later.SessionID, laterToken, "op-later-recovery", 0)
	if status != http.StatusOK {
		t.Fatalf("later recovery redemption = %d, want 200: %s", status, payload)
	}
	receiverRejected(t, environment, issued.ReceiverToken, http.StatusUnauthorized, "credential_invalid")
	receiverConnected(t, environment, replacement.ReceiverToken)
}

// A Sender that already holds the five admitted Receivers recovers one of them
// without a sixth slot: the recovery reserves no association, leaves the
// capacity unchanged, and preserves the Pairing.
func TestRecoveryAtTheReceiverLimitNeedsNoSixthSlot(t *testing.T) {
	environment := start(t)
	owner := environment.sender(t, "code-limit", "openid-limit")

	association, issued := environment.paired(t, owner, "Phone")
	receiverConnected(t, environment, issued.ReceiverToken)
	environment.reserveSlots(t, owner, 4)

	recovery, restricted := environment.approvedRecovery(t, owner, association.ReceiverID,
		"openid-limit", association.PairingID)
	status, replacement, payload := environment.redeem(t, recovery.SessionID, restricted, "op-limit", 0)
	if status != http.StatusOK {
		t.Fatalf("recovery at the Receiver limit = %d, want 200: %s", status, payload)
	}
	if held := environment.heldReceivers(t, owner.SenderID); held != 5 {
		t.Errorf("held Receivers after recovery = %d, want the unchanged 5", held)
	}
	if state := environment.pairingState(t, association.PairingID); state != "active" {
		t.Errorf("preserved association state = %q, want active", state)
	}
	receiverRejected(t, environment, issued.ReceiverToken, http.StatusUnauthorized, "credential_invalid")
	receiverConnected(t, environment, replacement.ReceiverToken)
}

// A replacement is handed out only after the superseded generation lost its
// shared delivery access, so a delivery upgrade that is still committing with
// the credential that generation held either never commits or ends with the
// policy close. Either way it holds no connection once the recovery answered,
// and only the replacement reaches the channel.
func TestRecoveryRedemptionAndOldUpgradeCommitOneGeneration(t *testing.T) {
	environment := start(t)
	owner := environment.sender(t, "code-upgrade-race", "openid-upgrade-race")

	association, issued := environment.paired(t, owner, "Phone")
	recovery, restricted := environment.approvedRecovery(t, owner, association.ReceiverID,
		"openid-upgrade-race", association.PairingID)

	// The superseded credential's handshake races the redemption replacing it.
	type upgrade struct {
		socket *websocket.Conn
		status int
	}
	upgraded := make(chan upgrade, 1)
	go func() {
		socket, response, err := dialReceiver(t, environment, issued.ReceiverToken)
		result := upgrade{socket: socket}
		if err != nil && response != nil {
			result.status = response.StatusCode
		}
		upgraded <- result
	}()

	status, replacement, payload := environment.redeem(t, recovery.SessionID, restricted, "op-upgrade-race", 0)
	if status != http.StatusOK {
		t.Fatalf("recovery redemption status = %d: %s", status, payload)
	}

	if race := <-upgraded; race.socket != nil {
		// The upgrade committed before the generation moved on, so the service
		// ends it instead of leaving it authoritative.
		requireClose(t, race.socket, websocket.StatusPolicyViolation)
	} else if race.status != http.StatusUnauthorized {
		t.Errorf("an upgrade with the superseded credential = %d, want 401", race.status)
	}
	receiverRejected(t, environment, issued.ReceiverToken, http.StatusUnauthorized, "credential_invalid")
	receiverConnected(t, environment, replacement.ReceiverToken)
}
