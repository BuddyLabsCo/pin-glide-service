//go:build integration

// Owner security revocation of a Receiver is exercised the way an Account
// owner experiences it: HTTP requests and real WSS delivery connections against
// the composed service, a disposable real PostgreSQL holding the shipped
// schema, and a signed Casdoor fixture.
package pairing_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/BuddyLabsCo/pin-glide-service/internal/identity"
	"github.com/BuddyLabsCo/pin-glide-service/internal/protocol"
	"github.com/BuddyLabsCo/pin-glide-service/test/integration/harness"
	"github.com/coder/websocket"
)

// revokeDevice posts one owner security revocation with the Sender management
// credential and a fresh Casdoor proof for its Account.
func (e *environment) revokeDevice(t *testing.T, deviceID, credential, openID string) (int, []byte) {
	t.Helper()

	subject := harness.FixtureSubject(string(identity.ProviderWeChat), "wx-app", openID)
	body := harness.OwnerProof(t, e.service, e.casdoor, credential, deviceID, subject, nil)
	return e.post(t, "/v2/devices/"+deviceID+"/revoke", body, credential)
}

// revokeDeviceOK requires one accepted owner revocation: an empty 204 that
// hands no credential to the caller.
func (e *environment) revokeDeviceOK(t *testing.T, deviceID, credential, openID string) {
	t.Helper()

	status, payload := e.revokeDevice(t, deviceID, credential, openID)
	if status != http.StatusNoContent {
		t.Fatalf("revocation of %s = %d, want 204: %s", deviceID, status, payload)
	}
	if len(payload) != 0 {
		t.Fatalf("revocation of %s returned a body: %s", deviceID, payload)
	}
}

// An Account owner revokes one Receiver for every Sender that shares it: the
// registration, its credential, its grants and all of its Pairings go with one
// commit, its committed connection reads device_revoked and then closes with
// the policy meaning, and an unrelated Receiver of the same Account keeps its
// credential, its Pairings and its live connection.
func TestOwnerRevocationClosesOneReceiverForEverySender(t *testing.T) {
	environment := start(t)
	// Two installations of one Account, so one Receiver serves both of them.
	first := environment.sender(t, "code-revoke-first", "openid-revoke-owner")
	second := environment.sender(t, "code-revoke-second", "openid-revoke-owner")

	revoked, issued := environment.paired(t, first, "Phone")
	shared := environment.attach(t, second, revoked.ReceiverID, issued.ReceiverToken)
	kept, keptIssued := environment.paired(t, first, "Tablet")
	environment.attach(t, second, kept.ReceiverID, keptIssued.ReceiverToken)

	// Both Receivers hold their committed delivery connection.
	held := receiverConnected(t, environment, issued.ReceiverToken)
	keptConnection := receiverConnected(t, environment, keptIssued.ReceiverToken)
	receiverPresence(t, environment.service, revoked.ReceiverID, true, 5*time.Second)
	receiverPresence(t, environment.service, kept.ReceiverID, true, 5*time.Second)

	// Closing a Sender removes its Pairing without closing the Receiver shared
	// by the two remaining Senders.
	third := environment.sender(t, "third", "openid-revoke-owner")
	thirdPairing := environment.attach(t, third, revoked.ReceiverID, issued.ReceiverToken)
	pending, grant := environment.readySession(t, third)
	environment.revokeDeviceOK(t, third.SenderID, second.UserSession.Token, "openid-revoke-owner")
	var removed protocol.PairingRemoved
	readFrame(t, held, &removed)
	if removed.Type != "pairing_removed" || removed.PairingID != thirdPairing.PairingID ||
		removed.SenderID != third.SenderID {
		t.Fatalf("Sender revocation emitted unexpected control: %+v", removed)
	}
	if status, _, payload := environment.redeem(t, pending.SessionID, grant, "canceled-sender-grant", 0); status != http.StatusGone {
		t.Fatalf("Sender grant redemption after revocation = %d, want 410: %s", status, payload)
	}
	receiverPresence(t, environment.service, revoked.ReceiverID, true, time.Second)

	foreign := environment.sender(t, "foreign", "openid-revoke-foreign")
	for _, target := range []string{revoked.ReceiverID, "unknown-receiver"} {
		status, payload := environment.revokeDevice(t, target, foreign.UserSession.Token, "openid-revoke-foreign")
		if status != http.StatusNotFound || decodeProblem(t, payload).Code != "resource_not_found" {
			t.Fatalf("Receiver revocation for %q = %d, want 404 resource_not_found: %s", target, status, payload)
		}
	}
	receiverRejected(t, environment, issued.ReceiverToken, http.StatusConflict, "receiver_already_connected")
	for _, expected := range []struct {
		actor     bundle
		pairingID string
	}{
		{first, revoked.PairingID},
		{second, shared.PairingID},
	} {
		status, pairings, payload := environment.listOwnReceivers(t, expected.actor.UserSession.Token)
		if status != http.StatusOK || !slices.ContainsFunc(pairings, func(pairing associationView) bool {
			return pairing.PairingID == expected.pairingID && pairing.ReceiverID == revoked.ReceiverID && pairing.Presence == "online"
		}) {
			t.Fatalf("refused revocation affected Receiver Pairing %s: %d %s", expected.pairingID, status, payload)
		}
	}

	// The second installation's management credential together with fresh proof
	// of the Account that owns both is what makes this an owner action.
	environment.revokeDeviceOK(t, revoked.ReceiverID, second.UserSession.Token,
		"openid-revoke-owner")

	// The committed connection reads the adopted control, and the policy Close
	// the revocation committed follows it.
	var control protocol.DeviceRevoked
	readFrame(t, held, &control)
	if control.Version != protocol.WSSVersion || control.Type != "device_revoked" || control.ReceiverID != revoked.ReceiverID {
		t.Errorf("revocation control = %+v, want version 2 device_revoked of %s", control, revoked.ReceiverID)
	}
	closing, cancelClosing := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelClosing()
	if _, _, err := held.Read(closing); websocket.CloseStatus(err) != websocket.StatusPolicyViolation {
		t.Errorf("the revoked connection closed with %v, want %v",
			websocket.CloseStatus(err), websocket.StatusPolicyViolation)
	}
	receiverPresence(t, environment.service, revoked.ReceiverID, false, 5*time.Second)

	// Every Pairing that forwarded to the revoked Receiver is gone, whichever
	// Sender owned it, and its registration and credential authorize nothing.
	if state := environment.associationOf(t, revoked.PairingID).state; state != "removed" {
		t.Errorf("the revoked Receiver's association state = %q, want removed", state)
	}
	if state := environment.associationOf(t, shared.PairingID).state; state != "removed" {
		t.Errorf("the sharing Sender's association state = %q, want removed", state)
	}
	if closed := environment.count(t, `SELECT count(*) FROM pin_glide.identity_receiver_registrations
		WHERE id = $1 AND state = 'revoked' AND revoked_at IS NOT NULL`, revoked.ReceiverID); closed != 1 {
		t.Errorf("the revoked registration is not stored as permanently closed: %d rows", closed)
	}
	if authorized := environment.count(t, `SELECT count(*) FROM pin_glide.identity_receiver_credentials
		WHERE receiver_id = $1 AND revoked_at IS NULL`, revoked.ReceiverID); authorized != 0 {
		t.Errorf("the revoked Receiver still holds %d authorizing credentials", authorized)
	}
	receiverRejected(t, environment, issued.ReceiverToken, http.StatusUnauthorized, "credential_invalid")

	// Repeating the revocation reports the permanent closure instead of closing
	// the registration a second time.
	status, payload := environment.revokeDevice(t, revoked.ReceiverID, first.UserSession.Token,
		"openid-revoke-owner")
	if status != http.StatusConflict {
		t.Fatalf("repeated revocation = %d, want 409: %s", status, payload)
	}
	if code := decodeProblem(t, payload).Code; code != "device_registration_revoked" {
		t.Errorf("repeated revocation code = %q, want device_registration_revoked", code)
	}

	// The Account's Senders keep their own authority and see only the Receiver
	// that survived.
	status, payload = environment.request(t, http.MethodGet, "/v2/self/receivers", "", first.UserSession.Token)
	if status != http.StatusOK {
		t.Fatalf("own Receiver list = %d, want 200: %s", status, payload)
	}
	var listed struct {
		Items []struct {
			PairingID string `json:"pairingId"`
		} `json:"items"`
	}
	if err := json.Unmarshal(payload, &listed); err != nil {
		t.Fatalf("decode own Receiver list: %v: %s", err, payload)
	}
	if len(listed.Items) != 1 || listed.Items[0].PairingID != kept.PairingID {
		t.Errorf("own Receiver list = %+v, want only the surviving association %s", listed.Items, kept.PairingID)
	}

	// The unrelated Receiver keeps its Pairing, its credential and its live
	// connection, and the closed connection's own cleanup leaves that alone.
	if state := environment.associationOf(t, kept.PairingID).state; state != "active" {
		t.Errorf("the unrelated Receiver's association state = %q, want active", state)
	}
	if authorized, _ := environment.currentCredential(t, kept.ReceiverID); authorized != 1 {
		t.Errorf("the unrelated Receiver holds %d current credentials, want 1", authorized)
	}
	if state := receiverPresence(t, environment.service, revoked.ReceiverID, false, time.Second); state.Online {
		t.Errorf("the closed connection published %+v, want the Receiver offline", state)
	}
	receiverPresence(t, environment.service, kept.ReceiverID, true, time.Second)
	readTimeout, cancelRead := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancelRead()
	if _, _, err := keptConnection.Read(readTimeout); err == nil {
		t.Error("the revocation sent the unrelated Receiver's connection traffic")
	} else if websocket.CloseStatus(err) != -1 {
		t.Errorf("the revocation closed the unrelated Receiver's connection: %v", err)
	}
}

// Revocation invalidates every grant one Receiver could still redeem: a grant
// whose credential was already handed out, one still waiting for its first
// redemption, and an owner-approved recovery. Each closes with the registration
// in one commit, so no late redemption, retransmission or key report can hand
// out access to a Receiver that is gone.
func TestReceiverRevocationInvalidatesEveryOutstandingGrant(t *testing.T) {
	environment := start(t)
	owner := environment.sender(t, "code-revoke-grants", "openid-revoke-grants")

	// A grant that handed out its credential without it ever proving possession.
	issued, issuedToken := environment.claimNewReceiver(t, owner, "Issued")
	environment.activate(t, issued.SessionID, owner.UserSession.Token, issuedToken)
	status, redeemed, payload := environment.redeem(t, issued.SessionID, issuedToken, "op-revoke-issued", 0)
	if status != http.StatusOK {
		t.Fatalf("redemption status = %d: %s", status, payload)
	}
	if state := environment.sessionState(t, issued.SessionID); state != "credential_issued" {
		t.Fatalf("session state after redemption = %q, want credential_issued", state)
	}

	// A grant that was never redeemed, and the recovery one owner approved.
	pending, pendingToken := environment.readySession(t, owner)
	recovered, recoveredToken := environment.paired(t, owner, "Recovered")
	recovery, restricted := environment.createRecovery(t, recovered.ReceiverID)
	environment.claimRecovery(t, recovery.SessionID, "code-revoke-grants-approval", "openid-revoke-grants", owner)

	environment.revokeDeviceOK(t, issued.ReceiverID, owner.UserSession.Token,
		"openid-revoke-grants")
	environment.revokeDeviceOK(t, pending.ReceiverID, owner.UserSession.Token,
		"openid-revoke-grants")
	environment.revokeDeviceOK(t, recovered.ReceiverID, owner.UserSession.Token,
		"openid-revoke-grants")

	// The credential the closed Receiver had already handed out is revoked with
	// the generation it belonged to, and the retransmission of its issuance
	// cannot mint another one.
	if status, _, payload := environment.redeem(t, issued.SessionID, issuedToken, "op-revoke-issued", 1); status != http.StatusGone {
		t.Errorf("retransmission after revocation = %d, want 410: %s", status, payload)
	}
	receiverRejected(t, environment, redeemed.ReceiverToken, http.StatusUnauthorized, "credential_invalid")
	if state := environment.sessionState(t, issued.SessionID); state != "canceled" {
		t.Errorf("the issued grant's session state = %q, want canceled", state)
	}
	if authorized, _ := environment.currentCredential(t, issued.ReceiverID); authorized != 0 {
		t.Errorf("the revoked Receiver holds %d current credentials, want none", authorized)
	}

	// The grant that was never redeemed cannot be redeemed after the closure.
	if status, _, payload := environment.redeem(t, pending.SessionID, pendingToken, "op-revoke-pending", 0); status != http.StatusGone {
		t.Errorf("redemption of a revoked Receiver's grant = %d, want 410: %s", status, payload)
	}
	if state := environment.sessionState(t, pending.SessionID); state != "canceled" {
		t.Errorf("the pending grant's session state = %q, want canceled", state)
	}

	// The approved recovery of the revoked Receiver cannot report, so the
	// credential it would have replaced is never replaced.
	if status, _, payload := environment.reportRecovery(t, recovery.SessionID, restricted, retainedReport()); status != http.StatusGone {
		t.Errorf("Receiver report of a revoked recovery = %d, want 410: %s", status, payload)
	}
	if status, _, payload := environment.reportRecovery(t, recovery.SessionID, owner.UserSession.Token,
		`{"keyConfirmation":"confirmed"}`); status != http.StatusGone {
		t.Errorf("Sender report of a revoked recovery = %d, want 410: %s", status, payload)
	}
	if state := environment.sessionState(t, recovery.SessionID); state != "canceled" {
		t.Errorf("the recovery grant's session state = %q, want canceled", state)
	}
	if state := environment.associationOf(t, recovered.PairingID).state; state != "removed" {
		t.Errorf("the recovered Receiver's association state = %q, want removed", state)
	}
	// The credential the Receiver held when the owner revoked it is revoked with
	// the registration it belonged to.
	receiverRejected(t, environment, recoveredToken.ReceiverToken, http.StatusUnauthorized, "credential_invalid")
}

func TestReceiverRevocationSerializesWithRedemptionAndUpgrade(t *testing.T) {
	e := start(t)
	const openID = "openid-revoke-race"
	owner := e.sender(t, "", openID)
	credential := owner.UserSession.Token
	subject := harness.FixtureSubject(string(identity.ProviderWeChat), "wx-app", openID)

	raceRedemption := func(t *testing.T, session sessionView, grant string, redeemFirst bool) {
		t.Helper()
		receiverID := session.ReceiverID
		proof := harness.OwnerProof(t, e.service, e.casdoor, credential, receiverID, subject, nil)
		revokePath := "/v2/devices/" + receiverID + "/revoke"
		redeemPath := "/v2/pairing-sessions/" + session.SessionID + "/receiver-token"
		const redeemBody = `{"operationId":"racing-revocation","attempt":0}`

		// Queue both requests on the Receiver lock in the chosen commit order.
		tx := e.lockPairingWork(t, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, receiverID)
		var revoked, redeemed <-chan blockedResponse
		if redeemFirst {
			redeemed = e.postWhileLocked(t, tx, redeemPath, redeemBody, grant)
			revoked = e.postAsync(t.Context(), revokePath, proof, credential)
		} else {
			revoked = e.postWhileLocked(t, tx, revokePath, proof, credential)
			redeemed = e.postAsync(t.Context(), redeemPath, redeemBody, grant)
		}
		e.waitForBlocked(t, backendPID(t, tx), 2)
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
		requireResponse(t, "racing revocation", <-revoked, http.StatusNoContent, "")
		result := <-redeemed
		if redeemFirst {
			requireResponse(t, "racing redemption", result, http.StatusOK, "")
			var issued issuedCredential
			if err := json.Unmarshal(result.body, &issued); err != nil || issued.ReceiverToken == "" {
				t.Fatalf("redemption did not return a credential: %v", err)
			}
			receiverRejected(t, e, issued.ReceiverToken, http.StatusUnauthorized, "credential_invalid")
		} else {
			requireResponse(t, "racing recovery redemption", result, http.StatusGone, "pairing_session_closed")
		}
		if state := e.sessionState(t, session.SessionID); state != "canceled" {
			t.Errorf("raced grant state = %q, want canceled", state)
		}
		if authorized, _ := e.currentCredential(t, receiverID); authorized != 0 {
			t.Errorf("raced Receiver has %d current credentials, want none", authorized)
		}
	}

	t.Run("redemption commits first", func(t *testing.T) {
		session, grant := e.readySession(t, owner)
		raceRedemption(t, session, grant, true)
	})

	t.Run("revocation precedes recovery redemption", func(t *testing.T) {
		recovered, issued := e.paired(t, owner, "Recovered")
		recovery, grant := e.approvedRecovery(t, owner, recovered.ReceiverID,
			"code-revoke-race-approval", openID, recovered.PairingID)
		raceRedemption(t, recovery, grant, false)
		receiverRejected(t, e, issued.ReceiverToken, http.StatusUnauthorized, "credential_invalid")
	})

	t.Run("revocation precedes upgrade confirmation", func(t *testing.T) {
		association, issued := e.paired(t, owner, "Phone")
		receiverID := association.ReceiverID
		proof := harness.OwnerProof(t, e.service, e.casdoor, credential, receiverID, subject, nil)

		// Pause admission while it holds the Receiver lock, then pause revocation
		// on its last Pairing write while the admitted upgrade tries to confirm.
		possession := e.lockPairingWork(t, `SELECT id FROM pin_glide.pairing_sessions WHERE id = $1 FOR UPDATE`, association.SessionID)
		pairing := e.lockPairingWork(t, `SELECT id FROM pin_glide.pairing_pairings WHERE id = $1 FOR UPDATE`, association.PairingID)
		upgraded := make(chan blockedResponse, 1)
		ctx := t.Context()
		go func() {
			socket, response, err := dialDelivery(ctx, e.service, issued.ReceiverToken)
			if socket != nil {
				_ = socket.CloseNow()
			}
			result := blockedResponse{err: err}
			if response != nil {
				result.status = response.StatusCode
				if response.Body != nil {
					result.body, result.err = io.ReadAll(response.Body)
					_ = response.Body.Close()
				}
			}
			upgraded <- result
		}()
		admitting := e.waitForBlocked(t, backendPID(t, possession), 1)
		revoked := e.postAsync(ctx, "/v2/devices/"+receiverID+"/revoke", proof, credential)
		revoking := e.waitForBlocked(t, admitting, 1)
		if err := possession.Commit(); err != nil {
			t.Fatal(err)
		}
		if pid := e.waitForBlocked(t, backendPID(t, pairing), 1); pid != revoking {
			t.Fatalf("Pairing removal waited in backend %d, want revocation backend %d", pid, revoking)
		}
		e.waitForBlocked(t, revoking, 1)
		if e.service.Presence.State(receiverID).Online {
			t.Fatal("pending upgrade published Receiver presence")
		}
		if err := pairing.Commit(); err != nil {
			t.Fatal(err)
		}
		requireResponse(t, "racing revocation", <-revoked, http.StatusNoContent, "")
		requireResponse(t, "pending upgrade", <-upgraded, http.StatusUnauthorized, "credential_invalid")
		receiverRejected(t, e, issued.ReceiverToken, http.StatusUnauthorized, "credential_invalid")
		if e.service.Presence.State(receiverID).Online {
			t.Error("refused upgrade left the Receiver online")
		}
		if state := e.associationOf(t, association.PairingID).state; state != "removed" {
			t.Errorf("raced Pairing state = %q, want removed", state)
		}
	})
}
