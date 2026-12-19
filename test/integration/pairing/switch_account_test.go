//go:build integration

// An Account switch is exercised the way a Receiver experiences it: one HTTP
// request over the composed service and the pairing_removed announcement on the
// delivery connection that Receiver already holds.
package pairing_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/BuddyLabsCo/pin-glide-service/internal/protocol"
	"github.com/BuddyLabsCo/pin-glide-service/test/integration/harness"
	"github.com/coder/websocket"
)

// switchAccountBody is the wire body of one Account switch.
const switchAccountBody = `{"mode":"switch_account"}`

// A Sender's Account switch withdraws exactly its own forwarding authority: the
// Receiver learns about the removed association on the delivery connection it
// already holds, and that connection, the Receiver's credential and every other
// Sender's association keep working.
func TestAccountSwitchAnnouncesItsRemovedAssociationToTheReceiver(t *testing.T) {
	environment := start(t)
	first := environment.sender(t, "code-switch-notify", "openid-switch-notify")
	held, issued := environment.paired(t, first, "Phone")
	// The second Sender is another installation of the same Account, which is
	// the only Sender that can hold an association with the same Receiver.
	second := environment.sender(t, "code-switch-bystander", "openid-switch-notify")
	attached, token := environment.addSender(t, held.ReceiverID, issued.ReceiverToken)
	status, claimed, payload := environment.authorize(t, attached.SessionID, "Tablet", second.UserSession.Token)
	if status != http.StatusOK || claimed.PairingID == "" {
		t.Fatalf("the other Sender's claim = %d %+v, want a live association: %s", status, claimed, payload)
	}
	// Its association is live, so the switch has to leave working authority
	// alone rather than only a reservation.
	environment.activate(t, claimed.SessionID, second.UserSession.Token, token)
	if state := environment.associationOf(t, claimed.PairingID); state.state != "active" {
		t.Fatalf("the other Sender's association = %q, want active", state.state)
	}
	delivery := receiverConnected(t, environment, issued.ReceiverToken)
	recovery, restricted := environment.approvedRecovery(t, first, held.ReceiverID,
		"openid-switch-notify", held.PairingID, claimed.PairingID)
	pairingSocket := environment.dial(t, recovery.SessionID, restricted)
	var snapshot protocol.PairingState
	readFrame(t, pairingSocket, &snapshot)

	if status, payload := environment.post(t, "/v2/auth/logout", switchAccountBody, first.UserSession.Token); status != http.StatusNoContent {
		t.Fatalf("switch status = %d, want %d: %s", status, http.StatusNoContent, payload)
	}

	if status, _, payload := environment.redeem(t, recovery.SessionID, restricted, "after-switch", 0); status != http.StatusGone {
		t.Fatalf("the switching Sender's recovery grant returned %d, want 410 (%d response bytes)", status, len(payload))
	}
	readFrame(t, pairingSocket, &snapshot)
	if snapshot.Session.State != "canceled" {
		t.Fatalf("recovery session state = %q, want canceled", snapshot.Session.State)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if _, _, err := pairingSocket.Read(ctx); websocket.CloseStatus(err) != websocket.StatusPolicyViolation {
		t.Fatalf("canceled recovery channel did not close with policy violation: %v", err)
	}
	assertPairingRemoved(t, delivery, first.SenderID, held.PairingID)
	if state := environment.associationOf(t, claimed.PairingID); state.state != "active" {
		t.Errorf("the other Sender's association = %q after the switch, want its untouched active one", state.state)
	}
	if status, kept, payload := environment.listOwnReceivers(t, second.UserSession.Token); status != http.StatusOK || len(kept) != 1 {
		t.Errorf("the other Sender's list = %d %+v, want its association kept: %s", status, kept, payload)
	}
	assertDeliveryStaysOpen(t, delivery)
}

func TestAccountSwitchSerializesWithRecoveryRedemption(t *testing.T) {
	e := start(t)
	const subject = "switch-and-redeem"
	sender := e.sender(t, "owner", subject)
	pairing, _ := e.paired(t, sender, "Phone")
	recovery, restricted := e.approvedRecovery(t, sender, pairing.ReceiverID, subject, pairing.PairingID)

	tx, err := e.pool.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(t.Context(), `
SELECT id FROM pin_glide.pairing_sessions WHERE id = $1 FOR UPDATE`, recovery.SessionID); err != nil {
		t.Fatal(err)
	}
	var blocker int
	if err := tx.QueryRowContext(t.Context(), "SELECT pg_backend_pid()").Scan(&blocker); err != nil {
		t.Fatal(err)
	}

	redeemed := make(chan int, 1)
	go func() {
		defer close(redeemed)
		status, _, _ := e.redeem(t, recovery.SessionID, restricted, "racing-redemption", 0)
		redeemed <- status
	}()
	redeemBackend := harness.WaitForBlockedBackend(t, e.pool, blocker)
	switched := make(chan int, 1)
	go func() {
		defer close(switched)
		status, _ := e.post(t, "/v2/auth/logout", switchAccountBody, sender.UserSession.Token)
		switched <- status
	}()
	harness.WaitForBlockedBackend(t, e.pool, redeemBackend)
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if status := <-redeemed; status != http.StatusOK {
		t.Errorf("redemption returned %d, want 200", status)
	}
	if status := <-switched; status != http.StatusNoContent {
		t.Errorf("switch returned %d, want 204", status)
	}
}

func TestAccountSwitchDiscardsUnusedRecoveryProofs(t *testing.T) {
	e := start(t)
	const subject = "switched-owner"
	sender := e.sender(t, "owner", subject)
	paired, _ := e.paired(t, sender, "Phone")
	recovery, _ := e.createRecovery(t, paired.ReceiverID)
	challenge := harness.RecoveryChallenge(t, e.service, sender.UserSession.Token, recovery.ReceiverID, recovery.SessionID)
	proof := recoveryProof(t, e, challenge, subject, nil)
	if status, payload := e.post(t, "/v2/auth/logout", switchAccountBody, sender.UserSession.Token); status != http.StatusNoContent {
		t.Fatalf("Account switch = %d: %s", status, payload)
	}
	var restored bundle
	harness.SignIn(t, e.service, e.casdoor, subject, &sender.SenderID, &restored)

	status, _, payload := e.claim(t, recovery.SessionID, proof, restored.UserSession.Token)
	if status != http.StatusUnauthorized || decodeProblem(t, payload).Code != "credential_invalid" {
		t.Fatalf("approval with a proof from before the switch = %d, want credential_invalid", status)
	}
	e.claimRecovery(t, recovery, subject, restored)
}
