//go:build integration

package pairing_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"testing"
	"time"

	httpidentity "github.com/BuddyLabsCo/pin-glide-service/internal/api/httpapi/identity"
	"github.com/BuddyLabsCo/pin-glide-service/test/integration/harness"
	"github.com/coder/websocket"
)

func TestAccountDisablementRacesRenewalRedemptionAndUpgrade(t *testing.T) {
	e := start(t)
	const openID = "account-status-race"
	owner := e.sender(t, "", openID)
	second := e.sender(t, "", openID)
	foreign := e.sender(t, "", "another-account")
	active, issued := e.paired(t, owner, "Retained Receiver")
	ready, grant := e.readySession(t, owner)
	subject := harness.FixtureSubject(openID)
	proof := harness.LoginBody(t, e.service, e.casdoor, subject, "Sender", &owner.SenderID)
	e.casdoor.StatusFault.Store("disabled")

	// Hold the possession grant so the upgrade authenticates and takes the
	// Receiver lock before it can reserve a slot. Queue disablement behind it.
	const lockSession = `SELECT id FROM pin_glide.pairing_sessions WHERE id = $1 FOR UPDATE`
	possession := e.lockPairingWork(t, lockSession, active.SessionID)
	grantLock := e.lockPairingWork(t, lockSession, ready.SessionID)
	possessionPID, grantPID := backendPID(t, possession), backendPID(t, grantLock)

	upgraded := make(chan blockedResponse, 1)
	ctx := t.Context()
	go func() {
		socket, response, err := dialDelivery(ctx, e.service, issued.ReceiverToken)
		if socket != nil {
			_ = socket.CloseNow()
		}
		if response == nil {
			upgraded <- blockedResponse{err: err}
			return
		}
		if response.Body == nil {
			upgraded <- blockedResponse{status: response.StatusCode, err: err}
			return
		}
		body, err := io.ReadAll(response.Body)
		_ = response.Body.Close()
		upgraded <- blockedResponse{response.StatusCode, body, err}
	}()
	admitting := e.waitForBlocked(t, possessionPID, 1)
	disabled := e.postAsync(t.Context(), harness.LoginPath, proof, "")
	disabling := e.waitForBlocked(t, admitting, 1)
	if err := possession.Commit(); err != nil {
		t.Fatal(err)
	}
	// Admission has now finished. While disablement waits to cancel the other
	// grant, the upgrade can reserve its slot but cannot confirm its credential.
	if pid := e.waitForBlocked(t, grantPID, 1); pid != disabling {
		t.Fatalf("grant cancellation waited in backend %d, want disablement backend %d", pid, disabling)
	}
	e.waitForBlocked(t, disabling, 1)
	if e.service.Presence.State(active.ReceiverID).Online {
		t.Fatal("reserved upgrade published presence before confirmation")
	}
	redeemed := e.postAsync(t.Context(), "/v2/pairing-sessions/"+ready.SessionID+"/receiver-token",
		`{"operationId":"racing-redemption","attempt":0}`, grant)
	recovery := e.postAsync(t.Context(), "/v2/pairing-sessions",
		`{"mode":"recover_receiver","receiverId":"`+active.ReceiverID+`"}`, "")
	e.waitForBlocked(t, disabling, 3)

	status, payload := renewStatusRaceSender(t, e, second.Refresh.Token)
	if status != http.StatusOK {
		t.Fatalf("renewal during revocation returned %d, want 200", status)
	}
	var renewed bundle
	if err := json.Unmarshal(payload, &renewed); err != nil {
		t.Fatal(err)
	}
	if err := grantLock.Commit(); err != nil {
		t.Fatal(err)
	}
	requireResponse(t, "inactive login", <-disabled, http.StatusUnauthorized, "credential_invalid")
	requireResponse(t, "racing redemption", <-redeemed, http.StatusGone, "pairing_session_closed")
	requireResponse(t, "reserved upgrade", <-upgraded, http.StatusUnauthorized, "credential_invalid")
	requireResponse(t, "racing recovery creation", <-recovery, http.StatusNotFound, "resource_not_found")
	if e.service.Presence.State(active.ReceiverID).Online {
		t.Fatal("refused upgrade left the Receiver online")
	}
	if count := e.count(t, `SELECT count(*) FROM pin_glide.pairing_sessions WHERE receiver_id = $1 AND mode = 'recover_receiver'`, active.ReceiverID); count != 0 {
		t.Fatalf("racing recovery left %d sessions", count)
	}
	for _, credential := range []string{owner.UserSession.Token, second.UserSession.Token} {
		assertSenderInventoryRejected(t, e, credential)
	}
	assertSenderBundleRevoked(t, e, renewed)
	e.casdoor.StatusFault.Store("")
	assertAccount(t, e, foreign.UserSession.Token, harness.FixtureSubject("another-account"))
}

func TestConfirmedDisablementSurvivesLoginDisconnect(t *testing.T) {
	e := start(t)
	const openID = "account-status-disconnect"
	owner := e.sender(t, "", openID)
	_, issued := e.paired(t, owner, "Receiver")
	connection := receiverConnected(t, e, issued.ReceiverToken)
	ready, _ := e.readySession(t, owner)
	subject := harness.FixtureSubject(openID)
	proof := harness.LoginBody(t, e.service, e.casdoor, subject, "Sender", &owner.SenderID)
	e.casdoor.StatusFault.Store("disabled")

	grant := e.lockPairingWork(t, `SELECT id FROM pin_glide.pairing_sessions WHERE id = $1 FOR UPDATE`, ready.SessionID)
	blocker := backendPID(t, grant)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	disabled := e.postAsync(ctx, harness.LoginPath, proof, "")
	e.waitForBlocked(t, blocker, 1)
	cancel()
	if result := <-disabled; !errors.Is(result.err, context.Canceled) {
		t.Fatalf("expected a canceled login request, got %d, %v", result.status, result.err)
	}
	// Keep the transaction blocked while cancellation propagates to the server.
	deadline := time.Now().Add(200 * time.Millisecond)
	for time.Now().Before(deadline) && e.count(t, `SELECT count(*) FROM pg_stat_activity WHERE $1 = ANY(pg_blocking_pids(pid))`, blocker) != 0 {
		time.Sleep(10 * time.Millisecond)
	}
	if err := grant.Commit(); err != nil {
		t.Fatal(err)
	}
	readCtx, stop := context.WithTimeout(t.Context(), 3*time.Second)
	defer stop()
	if _, _, err := connection.Read(readCtx); websocket.CloseStatus(err) != websocket.StatusPolicyViolation {
		t.Fatalf("confirmed disablement did not close the Receiver after disconnect: %v", err)
	}
	assertSenderInventoryRejected(t, e, owner.UserSession.Token)
}

func TestOlderActiveLookupCannotReverseNewerDisablement(t *testing.T) {
	e := start(t)
	const openID = "account-status-order"
	owner := e.sender(t, "", openID)
	subject := harness.FixtureSubject(openID)
	olderProof := harness.LoginBody(t, e.service, e.casdoor, subject, "Sender", &owner.SenderID)
	newerProof := harness.LoginBody(t, e.service, e.casdoor, subject, "Sender", &owner.SenderID)
	observed, release := e.casdoor.PauseNextStatusLookup()
	defer release()
	older := e.postAsync(t.Context(), harness.LoginPath, olderProof, "")
	select {
	case <-observed:
	case <-time.After(2 * time.Second):
		t.Fatal("older login never reached the status lookup")
	}

	e.casdoor.StatusFault.Store("disabled")
	newer := e.postAsync(t.Context(), harness.LoginPath, newerProof, "")
	var inactive blockedResponse
	select {
	case inactive = <-newer:
		newer = nil
	case <-time.After(500 * time.Millisecond):
	}
	release()
	active := <-older
	requireResponse(t, "older login", active, http.StatusOK, "")
	if newer != nil {
		inactive = <-newer
	}
	requireResponse(t, "newer login", inactive, http.StatusUnauthorized, "credential_invalid")
	var issued bundle
	if err := json.Unmarshal(active.body, &issued); err != nil || issued.UserSession.Token == "" {
		t.Fatalf("older login did not issue a Sender credential: %v", err)
	}
	assertSenderBundleRevoked(t, e, issued)
	if newer == nil {
		t.Fatal("newer disablement completed before the older lookup was released")
	}
}

func TestDelayedInactiveProfilePreservesReactivatedAccount(t *testing.T) {
	e := start(t)
	const openID = "reactivated-during-profile"
	subject := harness.FixtureSubject(openID)
	owner := e.sender(t, "", openID)
	pairing, issued := e.paired(t, owner, "Retained Receiver")
	original := receiverConnected(t, e, issued.ReceiverToken)
	inactiveProof := harness.LoginBody(t, e.service, e.casdoor, subject, "Sender", &owner.SenderID)

	e.casdoor.StatusFault.Store("disabled")
	observed, release := e.casdoor.PauseNextStatusLookup()
	defer release()
	delayed := e.requestAsync(t.Context(), http.MethodGet, "/v2/self/account", "", owner.UserSession.Token)
	select {
	case <-observed:
	case <-time.After(2 * time.Second):
		t.Fatal("profile request did not reach Casdoor")
	}

	status, body := e.post(t, harness.LoginPath, inactiveProof, "")
	requireResponse(t, "login while inactive", blockedResponse{status: status, body: body}, http.StatusUnauthorized, "credential_invalid")
	requireClose(t, original, websocket.StatusPolicyViolation)
	e.casdoor.StatusFault.Store("")
	restored := restoreSenderWithPairing(t, e, subject, owner, pairing)
	recovery, restricted := e.approvedRecovery(t, restored, pairing.ReceiverID, openID, pairing.PairingID)
	status, successor, body := e.redeem(t, recovery.SessionID, restricted, "reactivated-receiver", 0)
	if status != http.StatusOK || successor.ReceiverID != pairing.ReceiverID {
		t.Fatalf("recovery did not restore the saved Receiver: %d %s", status, body)
	}
	receiverConnected(t, e, successor.ReceiverToken)
	receiverPresence(t, e.service, pairing.ReceiverID, true, 2*time.Second)

	const latestName = "Reactivated profile"
	e.casdoor.Profile.Store(map[string]any{"displayName": latestName})
	release()
	result := <-delayed
	requireResponse(t, "profile after Account reactivation", result, http.StatusOK, "")
	var profile httpidentity.AccountProfile
	if err := json.Unmarshal(result.body, &profile); err != nil || profile.Subject != subject ||
		profile.Name == nil || *profile.Name != latestName {
		t.Fatalf("reactivated profile = %s, error %v", result.body, err)
	}
	assertAccount(t, e, restored.UserSession.Token, subject)
	assertAccount(t, e, successor.ReceiverToken, subject)
	assertAccountRejected(t, e, owner.UserSession.Token)
	assertAccountRejected(t, e, issued.ReceiverToken)
	if !e.service.Presence.State(pairing.ReceiverID).Online {
		t.Fatal("delayed inactivity disconnected the replacement Receiver")
	}
}

func renewStatusRaceSender(t *testing.T, e *environment, credential string) (int, []byte) {
	t.Helper()
	body, err := json.Marshal(httpidentity.RefreshRequest{RefreshToken: credential, OperationID: "racing-renewal"})
	if err != nil {
		t.Fatal(err)
	}
	return e.post(t, "/v2/auth/refresh", string(body), "")
}

func assertSenderInventoryRejected(t *testing.T, e *environment, credential string) {
	t.Helper()
	status, payload := e.request(t, http.MethodGet, "/v2/self/senders", "", credential)
	if status != http.StatusUnauthorized || decodeProblem(t, payload).Code != "credential_invalid" {
		t.Fatalf("Sender inventory accepted revoked M: %d %s", status, payload)
	}
}

func assertSenderBundleRevoked(t *testing.T, e *environment, issued bundle) {
	t.Helper()
	assertSenderInventoryRejected(t, e, issued.UserSession.Token)
	if status, payload := renewStatusRaceSender(t, e, issued.Refresh.Token); status != http.StatusUnauthorized || decodeProblem(t, payload).Code != "credential_revoked" {
		t.Fatalf("refresh with revoked F returned %d", status)
	}
	if status, payload := e.post(t, "/v2/messages", `{"messageId":"disabled","items":[]}`, issued.Uploader.Token); status != http.StatusUnauthorized || decodeProblem(t, payload).Code != "credential_invalid" {
		t.Fatalf("upload with revoked U returned %d", status)
	}
}
