//go:build integration

package pairing_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	httpidentity "github.com/BuddyLabsCo/pin-glide-service/internal/api/httpapi/identity"
	"github.com/BuddyLabsCo/pin-glide-service/internal/observability"
	"github.com/BuddyLabsCo/pin-glide-service/internal/protocol"
	"github.com/BuddyLabsCo/pin-glide-service/test/integration/harness"
	"github.com/coder/websocket"
)

func TestOwnAccountReadsProceedIndependently(t *testing.T) {
	e := start(t)
	owner := e.sender(t, "", "concurrent-profile")
	first, release := e.pauseAccountLookup(t, owner.UserSession.Token)

	before := e.casdoor.StatusLookups.Load()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	status, body, err := e.doRequest(ctx, http.MethodGet, "/v2/self/account", "", owner.UserSession.Token)
	requireResponse(t, "second profile while first lookup is paused", blockedResponse{status, body, err}, http.StatusOK, "")
	if e.casdoor.StatusLookups.Load() != before+1 {
		t.Fatal("second profile read did not perform a live Casdoor lookup")
	}
	release()
	requireResponse(t, "first profile", <-first, http.StatusOK, "")
}

func (e *environment) pauseAccountLookup(t *testing.T, credential string) (<-chan blockedResponse, func()) {
	t.Helper()
	observed, release := e.casdoor.PauseNextStatusLookup()
	t.Cleanup(release)
	response := e.requestAsync(t.Context(), http.MethodGet, "/v2/self/account", "", credential)
	select {
	case <-observed:
	case <-time.After(2 * time.Second):
		t.Fatal("profile request did not reach Casdoor")
	}
	return response, release
}

// Account reads authorize current R before looking up the profile. A redemption
// retry must still work, and the replaced R must lose access to future reads.
func TestAccountLookupPreservesReceiverGrantAndPairings(t *testing.T) {
	var logs bytes.Buffer
	e := startWithConnector(t, databases.New(t), observability.NewLogger(&logs, "integration"), nil)
	owner := e.sender(t, "owner", "owner")
	ownerSubject := harness.FixtureSubject("owner")
	foreign := e.sender(t, "foreign", "foreign")
	foreignSubject := harness.FixtureSubject("foreign")
	ready, restricted := e.readySession(t, owner)
	status, issued, payload := e.redeem(t, ready.SessionID, restricted, "account-grant", 0)
	if status != http.StatusOK {
		t.Fatalf("redeem = %d: %s", status, payload)
	}
	assertAccount(t, e, issued.ReceiverToken, ownerSubject)
	assertAccount(t, e, owner.UserSession.Token, ownerSubject)
	assertAccount(t, e, foreign.UserSession.Token, foreignSubject)
	before := e.casdoor.StatusLookups.Load()
	assertAccountRejected(t, e, restricted)
	assertNoAccountLookup(t, e, before)

	marker := "delayed-profile-" + rand.Text()
	e.casdoor.Profile.Store(map[string]any{"displayName": marker})
	pending, release := e.pauseAccountLookup(t, issued.ReceiverToken)

	status, replacement, payload := e.redeem(t, ready.SessionID, restricted, "account-grant", 1)
	if status != http.StatusOK {
		t.Fatalf("lookup consumed issuance grant: %d: %s", status, payload)
	}
	release()
	delayed := <-pending
	requireResponse(t, "profile authorized before Receiver credential replacement", delayed, http.StatusOK, "")
	var profile httpidentity.AccountProfile
	if err := json.Unmarshal(delayed.body, &profile); err != nil || profile.Subject != ownerSubject ||
		profile.Name == nil || *profile.Name != marker {
		t.Fatalf("delayed Receiver profile = %s, error %v", delayed.body, err)
	}
	if e.count(t, `SELECT count(*) FROM pin_glide.identity_accounts a WHERE strpos(to_jsonb(a)::text, $1) > 0`, marker) != 0 {
		t.Error("Account storage retained the delayed profile")
	}
	e.casdoor.Profile.Store(map[string]any{})
	before = e.casdoor.StatusLookups.Load()
	response, rejected := e.requestResponse(t, http.MethodGet, "/v2/self/account", "", issued.ReceiverToken)
	requireResponse(t, "profile requested after Receiver credential replacement", blockedResponse{status: response.StatusCode, body: rejected}, http.StatusUnauthorized, "credential_invalid")
	assertNoAccountLookup(t, e, before)
	assertAccount(t, e, replacement.ReceiverToken, ownerSubject)
	status, payload = e.post(t, "/v2/messages", `{"messageId":"receiver-cannot-upload","items":[]}`, replacement.ReceiverToken)
	if status != http.StatusUnauthorized || decodeProblem(t, payload).Code != "credential_invalid" {
		t.Fatalf("R upload = %d: %s, want 401 credential_invalid", status, payload)
	}

	var restored bundle
	harness.SignIn(t, e.service, e.casdoor, "owner", &owner.SenderID, &restored)
	if restored.AccountID != owner.AccountID || restored.SenderID != owner.SenderID {
		t.Fatal("restore replaced device identity")
	}
	before = e.casdoor.StatusLookups.Load()
	assertAccountRejected(t, e, owner.UserSession.Token)
	assertNoAccountLookup(t, e, before)
	assertAccount(t, e, replacement.ReceiverToken, ownerSubject)
	assertAccount(t, e, restored.UserSession.Token, ownerSubject)
	status, associations, payload := e.listOwnReceivers(t, restored.UserSession.Token)
	if status != http.StatusOK || len(associations) != 1 || associations[0].PairingID != ready.PairingID || associations[0].Presence != "offline" {
		t.Fatalf("lookup/login changed Pairing or presence: %d %+v: %s", status, associations, payload)
	}
	subject := harness.FixtureSubject("owner")
	proof := harness.OwnerProof(t, e.service, e.casdoor, restored.UserSession.Token, ready.ReceiverID, subject, nil)
	status, payload = e.post(t, "/v2/devices/"+ready.ReceiverID+"/revoke", proof, restored.UserSession.Token)
	if status != http.StatusNoContent {
		t.Fatalf("revoke = %d: %s", status, payload)
	}
	before = e.casdoor.StatusLookups.Load()
	assertAccountRejected(t, e, replacement.ReceiverToken)
	assertNoAccountLookup(t, e, before)
	assertProfileAbsentFromDiagnostics(t, e, &logs, response.Header.Get(observability.RequestIDHeader), marker)
}

func assertNoAccountLookup(t *testing.T, e *environment, before int32) {
	t.Helper()
	if e.casdoor.StatusLookups.Load() != before {
		t.Fatal("rejected credential reached Casdoor")
	}
}

func assertProfileAbsentFromDiagnostics(t *testing.T, e *environment, logs *bytes.Buffer, requestID, marker string) {
	t.Helper()
	if err := e.service.Stop(); err != nil {
		t.Fatal(err)
	}
	if requestID == "" || !bytes.Contains(logs.Bytes(), []byte(requestID)) ||
		e.count(t, `SELECT count(*) FROM pin_glide.service_diagnostics WHERE request_id = $1 AND code = 401`, requestID) != 1 {
		t.Fatal("missing log or persisted diagnostic for the denied profile request")
	}
	if bytes.Contains(logs.Bytes(), []byte(marker)) {
		t.Error("service logs retained the delayed profile")
	}
	if e.count(t, `SELECT count(*) FROM pin_glide.service_diagnostics d WHERE strpos(to_jsonb(d)::text, $1) > 0`, marker) != 0 {
		t.Error("persisted diagnostics retained the delayed profile")
	}
}

func assertAccount(t *testing.T, e *environment, credential, subject string) {
	t.Helper()
	// Extra query parameters cannot select a foreign Account.
	status, payload := e.request(t, http.MethodGet, "/v2/self/account?accountId=foreign", "", credential)
	var body map[string]any
	if err := json.Unmarshal(payload, &body); err != nil {
		t.Fatal(err)
	}
	if status != http.StatusOK || len(body) != 6 || body["sub"] != subject {
		t.Fatalf("own Account = %d: %s, want subject %s", status, payload, subject)
	}
}

func assertAccountRejected(t *testing.T, e *environment, credential string) {
	t.Helper()
	status, payload := e.request(t, http.MethodGet, "/v2/self/account", "", credential)
	if status != http.StatusUnauthorized || decodeProblem(t, payload).Code != "credential_invalid" {
		t.Fatalf("rejected Account credential = %d: %s", status, payload)
	}
}

func TestOwnAccountPreservesAuthorityOnAmbiguousStatus(t *testing.T) {
	e := start(t)
	const openID = "conflicting-account-status"
	owner := e.sender(t, "", openID)
	_, issued := e.paired(t, owner, "Receiver")
	subject := harness.FixtureSubject(openID)
	user := fmt.Sprintf(`{"id":%q,"owner":"buddylabs","isForbidden":false,"isDeleted":false`, subject)
	prefix := `{"status":"ok","data":` + user
	for _, reply := range []string{
		prefix + `},"data":null}`,
		`{"status":"error","status":"ok","data":null}`,
		`{"status":"ok","data":{"id":"other",` + strings.TrimPrefix(user, "{") + `}}`,
		`{"status":"ok","data":{"owner":"other",` + strings.TrimPrefix(user, "{") + `}}`,
		prefix + `,"isForbidden":true}}`,
		prefix + `,"IsDeleted":true}}`,
		strings.Replace(prefix, `"isForbidden":false`, `"is_forbidden":true`, 1) + `}}`,
	} {
		e.casdoor.RawStatusReply.Store(&reply)
		status, body := e.request(t, http.MethodGet, "/v2/self/account", "", issued.ReceiverToken)
		if status != http.StatusServiceUnavailable || decodeProblem(t, body).Code != "service_unavailable" {
			t.Fatalf("ambiguous Casdoor status returned %d: %s", status, body)
		}
	}
	e.casdoor.RawStatusReply.Store(nil)
	if status, body := e.request(t, http.MethodGet, "/v2/self/senders", "", owner.UserSession.Token); status != http.StatusOK {
		t.Fatalf("Sender inventory after conflicting status = %d: %s", status, body)
	}
	assertAccount(t, e, issued.ReceiverToken, subject)
}

func TestOwnAccountPreservesAuthorityWhenInactivityCannotBeConfirmed(t *testing.T) {
	e := start(t)
	const openID = "inconclusive-inactivity"
	subject := harness.FixtureSubject(openID)
	owner := e.sender(t, "", openID)
	pairing, issued := e.paired(t, owner, "Receiver")
	receiverConnected(t, e, issued.ReceiverToken)
	online := receiverPresence(t, e.service, pairing.ReceiverID, true, 2*time.Second)

	before := e.casdoor.StatusLookups.Load()
	e.casdoor.StatusFault.Store("disabled")
	pending, release := e.pauseAccountLookup(t, issued.ReceiverToken)
	e.casdoor.StatusFault.Store("unavailable")
	release()
	requireResponse(t, "profile with an unavailable inactivity confirmation", <-pending, http.StatusServiceUnavailable, "service_unavailable")
	if lookups := e.casdoor.StatusLookups.Load() - before; lookups != 2 {
		t.Fatalf("profile request made %d Casdoor lookups, want 2", lookups)
	}

	e.casdoor.StatusFault.Store("")
	assertAccount(t, e, owner.UserSession.Token, subject)
	assertAccount(t, e, issued.ReceiverToken, subject)
	if state := e.service.Presence.State(pairing.ReceiverID); !state.Online || !state.StateChangedAt.Equal(online.StateChangedAt) {
		t.Fatalf("Receiver Presence changed from %+v to %+v", online, state)
	}
}

func TestOwnAccountAppliesConfirmedInactivity(t *testing.T) {
	e := start(t)
	for _, fault := range []string{"disabled", "deleted", "absent"} {
		t.Run(fault, func(t *testing.T) {
			owner := e.sender(t, "", fault)
			second := e.sender(t, "", fault)
			active, issued := e.paired(t, owner, "Receiver")
			connection := receiverConnected(t, e, issued.ReceiverToken)
			e.casdoor.StatusFault.Store(fault)
			assertAccountRejected(t, e, issued.ReceiverToken)
			requireClose(t, connection, websocket.StatusPolicyViolation)
			assertSenderBundleRevoked(t, e, owner)
			assertSenderBundleRevoked(t, e, second)

			e.casdoor.StatusFault.Store("")
			subject := harness.FixtureSubject(fault)
			restored := restoreSenderWithPairing(t, e, subject, owner, active)
			assertAccount(t, e, restored.UserSession.Token, subject)
			assertAccountRejected(t, e, issued.ReceiverToken)
		})
	}
}

func TestInactiveCasdoorAccountLosesAccessAndCanRestoreItsSender(t *testing.T) {
	e := start(t)
	const openID = "disabled-account"
	owner := e.sender(t, "owner", openID)
	second := e.sender(t, "second", openID)
	closed := e.sender(t, "closed", openID)
	e.revokeDeviceOK(t, closed.SenderID, owner.UserSession.Token, openID)
	active, issued := e.paired(t, owner, "Retained Receiver")
	secondPairing := e.attach(t, second, active.ReceiverID, issued.ReceiverToken)
	connection := receiverConnected(t, e, issued.ReceiverToken)
	type pendingPairing struct {
		id, grant string
		socket    *websocket.Conn
	}
	var pending []pendingPairing
	for _, sender := range []bundle{owner, second} {
		session, grant := e.readySession(t, sender)
		socket := e.dial(t, session.SessionID, grant)
		var initial protocol.PairingState
		readFrame(t, socket, &initial)
		pending = append(pending, pendingPairing{session.SessionID, grant, socket})
	}
	subject := harness.FixtureSubject(openID)
	challenge, err := harness.LoginChallenge(t.Context(), e.service)
	if err != nil {
		t.Fatal(err)
	}
	expiry := time.Now().Truncate(time.Second).Add(2 * time.Second)
	proof := e.casdoor.IDToken(t, subject, challenge.Nonce, map[string]any{"exp": expiry.Unix()})
	body, err := json.Marshal(httpidentity.LoginCompleteRequest{
		ContextID: challenge.ContextID, IDToken: proof, DeviceName: "Restored Sender", SenderID: &owner.SenderID,
	})
	if err != nil {
		t.Fatal(err)
	}
	e.casdoor.StatusFault.Store("disabled")
	e.casdoor.StatusReplyAfter.Store(expiry.Add(100 * time.Millisecond).UnixNano())
	if status, _ := e.post(t, harness.LoginPath, string(body), ""); status != http.StatusUnauthorized {
		t.Fatalf("inactive Account login returned %d", status)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if _, _, err := connection.Read(ctx); websocket.CloseStatus(err) != websocket.StatusPolicyViolation {
		t.Fatalf("inactive Account's Receiver did not get a policy close: %v", err)
	}
	for _, session := range pending {
		var canceled protocol.PairingState
		readFrame(t, session.socket, &canceled)
		if canceled.Session.SessionID != session.id || canceled.Session.State != "canceled" {
			t.Fatalf("Pairing socket got session %q in state %q, want %q canceled", canceled.Session.SessionID, canceled.Session.State, session.id)
		}
		requireClose(t, session.socket, websocket.StatusPolicyViolation)
	}
	receiverRejected(t, e, issued.ReceiverToken, http.StatusUnauthorized, "credential_invalid")
	assertSenderInventoryRejected(t, e, owner.UserSession.Token)
	assertSenderInventoryRejected(t, e, second.UserSession.Token)
	recoveryRequest := `{"mode":"recover_receiver","receiverId":"` + active.ReceiverID + `"}`
	if status, _ := e.post(t, "/v2/pairing-sessions", recoveryRequest, ""); status != http.StatusNotFound {
		t.Fatalf("creating recovery for the inactive Account returned %d, want 404", status)
	}
	for _, session := range pending {
		if status, _, _ := e.redeem(t, session.id, session.grant, "disabled-grant", 0); status != http.StatusGone {
			t.Fatalf("inactive Account's outstanding issuance grant returned %d", status)
		}
	}

	if owner.Refresh.Token == "" {
		t.Fatal("Sender login did not issue F")
	}
	refresh, err := json.Marshal(httpidentity.RefreshRequest{
		RefreshToken: owner.Refresh.Token, OperationID: "disabled-account-renewal",
	})
	if err != nil {
		t.Fatal(err)
	}
	refreshStatus, refreshBody := e.post(t, "/v2/auth/refresh", string(refresh), "")
	if refreshStatus != http.StatusUnauthorized {
		t.Fatalf("refresh with disabled Account's original F returned %d, want 401", refreshStatus)
	}
	if code := decodeProblem(t, refreshBody).Code; code != "credential_revoked" {
		t.Fatalf("refresh with disabled Account's original F returned %q, want credential_revoked", code)
	}
	var result bundle
	if err := json.Unmarshal(refreshBody, &result); err != nil {
		t.Fatal(err)
	}
	if result.Refresh.Token != "" || result.UserSession.Token != "" || result.Uploader.Token != "" {
		t.Fatal("refresh refusal contained a new credential bundle")
	}

	e.casdoor.StatusFault.Store("")
	restored := restoreSenderWithPairing(t, e, subject, owner, active)
	restoredSecond := restoreSenderWithPairing(t, e, subject, second, secondPairing)
	receiverRejected(t, e, issued.ReceiverToken, http.StatusUnauthorized, "credential_invalid")
	assertSenderInventoryRejected(t, e, owner.UserSession.Token)
	closedProof := harness.LoginBody(t, e.service, e.casdoor, subject, "Closed Sender", &closed.SenderID)
	if status, payload := e.post(t, harness.LoginPath, closedProof, ""); status != http.StatusConflict || decodeProblem(t, payload).Code != "device_registration_revoked" {
		t.Fatalf("restoring the individually closed Sender returned %d", status)
	}
	for _, fault := range []string{"deleted", "absent"} {
		recovery, restricted := e.approvedRecovery(t, restored, active.ReceiverID, openID, active.PairingID, secondPairing.PairingID)
		status, receiver, _ := e.redeem(t, recovery.SessionID, restricted, "redeem-"+fault, 0)
		if status != http.StatusOK || receiver.ReceiverID != active.ReceiverID {
			t.Fatalf("recovery before %s did not issue R for the original Receiver: %d", fault, status)
		}
		live := receiverConnected(t, e, receiver.ReceiverToken)

		proof := harness.LoginBody(t, e.service, e.casdoor, subject, "Restored Sender", &owner.SenderID)
		e.casdoor.StatusFault.Store(fault)
		if status, payload := e.post(t, harness.LoginPath, proof, ""); status != http.StatusUnauthorized || decodeProblem(t, payload).Code != "credential_invalid" {
			t.Fatalf("%s lookup returned %d", fault, status)
		}
		requireClose(t, live, websocket.StatusPolicyViolation)
		receiverRejected(t, e, receiver.ReceiverToken, http.StatusUnauthorized, "credential_invalid")
		assertSenderInventoryRejected(t, e, restored.UserSession.Token)
		assertSenderInventoryRejected(t, e, restoredSecond.UserSession.Token)
		e.casdoor.StatusFault.Store("")
		restored = restoreSenderWithPairing(t, e, subject, owner, active)
		restoredSecond = restoreSenderWithPairing(t, e, subject, second, secondPairing)
		receiverRejected(t, e, receiver.ReceiverToken, http.StatusUnauthorized, "credential_invalid")
	}
}

func TestOwnerRevocationAppliesConfirmedInactivity(t *testing.T) {
	e := start(t)
	const openID = "inactive-owner"
	actor := e.sender(t, "actor", openID)
	target := e.sender(t, "target", openID)
	targetPairing, issued := e.paired(t, target, "Retained Receiver")
	actorPairing := e.attach(t, actor, targetPairing.ReceiverID, issued.ReceiverToken)
	connection := receiverConnected(t, e, issued.ReceiverToken)

	subject := harness.FixtureSubject(openID)
	proof := harness.OwnerProof(t, e.service, e.casdoor, actor.UserSession.Token, target.SenderID, subject, nil)
	path := "/v2/devices/" + target.SenderID + "/revoke"
	e.casdoor.StatusFault.Store("absent")
	status, payload := e.post(t, path, proof, actor.UserSession.Token)
	if status != http.StatusUnauthorized || decodeProblem(t, payload).Code != "credential_invalid" {
		t.Fatalf("owner proof for inactive Account = %d, want 401 credential_invalid: %s", status, payload)
	}
	assertSenderInventoryRejected(t, e, actor.UserSession.Token)
	assertSenderInventoryRejected(t, e, target.UserSession.Token)
	requireClose(t, connection, websocket.StatusPolicyViolation)
	receiverRejected(t, e, issued.ReceiverToken, http.StatusUnauthorized, "credential_invalid")

	e.casdoor.StatusFault.Store("")
	restored := restoreSenderWithPairing(t, e, subject, actor, actorPairing)
	restoreSenderWithPairing(t, e, subject, target, targetPairing)
	status, payload = e.post(t, path, proof, restored.UserSession.Token)
	if status != http.StatusUnauthorized || decodeProblem(t, payload).Code != "credential_invalid" {
		t.Fatalf("outstanding owner proof remained usable after reactivation: %d %s", status, payload)
	}
}

func restoreSenderWithPairing(t *testing.T, e *environment, subject string, originally bundle, pairing sessionView) bundle {
	t.Helper()
	proof := harness.LoginBody(t, e.service, e.casdoor, subject, "Restored Sender", &originally.SenderID)
	status, response := e.post(t, harness.LoginPath, proof, "")
	var restored bundle
	if err := json.Unmarshal(response, &restored); err != nil || status != http.StatusOK ||
		restored.AccountID != originally.AccountID || restored.SenderID != originally.SenderID {
		t.Fatalf("reactivation did not restore the saved Sender: status %d, error %v", status, err)
	}
	status, associations, _ := e.listOwnReceivers(t, restored.UserSession.Token)
	if status != http.StatusOK || !slices.ContainsFunc(associations, func(item associationView) bool {
		return item.PairingID == pairing.PairingID && item.ReceiverID == pairing.ReceiverID
	}) {
		t.Fatal("restoration did not preserve the Sender's Pairing and Receiver")
	}
	return restored
}

func TestRestoredSenderRenewsDuringCasdoorOutage(t *testing.T) {
	e := start(t)
	const openID = "restored-sender"
	sender := e.sender(t, "owner", openID)
	pairing, _ := e.paired(t, sender, "Retained Receiver")

	refresh := func(token, operationID string, attempt int) (int, []byte) {
		t.Helper()
		body, err := json.Marshal(httpidentity.RefreshRequest{
			RefreshToken: token, OperationID: operationID, Attempt: attempt,
		})
		if err != nil {
			t.Fatal(err)
		}
		return e.post(t, "/v2/auth/refresh", string(body), "")
	}
	if status, _ := refresh(sender.Refresh.Token, "before-logout", 0); status != http.StatusOK {
		t.Fatalf("refresh before logout returned %d", status)
	}
	if status, _ := e.post(t, "/v2/auth/logout", "", sender.UserSession.Token); status != http.StatusNoContent {
		t.Fatalf("logout returned %d", status)
	}

	subject := harness.FixtureSubject(openID)
	proof := harness.LoginBody(t, e.service, e.casdoor, subject, "Restored Sender", &sender.SenderID)
	e.casdoor.StatusFault.Store("unavailable")
	if status, _ := e.post(t, harness.LoginPath, proof, ""); status != http.StatusServiceUnavailable {
		t.Fatalf("restoration during Casdoor outage returned %d, want 503", status)
	}
	e.casdoor.StatusFault.Store("")
	status, response := e.post(t, harness.LoginPath, proof, "")
	var restored bundle
	if err := json.Unmarshal(response, &restored); err != nil {
		t.Fatal(err)
	}
	if status != http.StatusOK || restored.AccountID != sender.AccountID || restored.SenderID != sender.SenderID {
		t.Fatal("sign-in did not restore the logged-out Sender")
	}

	e.casdoor.StatusFault.Store("unavailable")
	status, response = refresh(sender.Refresh.Token, "before-logout", 1)
	if status != http.StatusUnauthorized || decodeProblem(t, response).Code != "credential_revoked" {
		t.Fatalf("delayed refresh from the prior family returned %d, want 401 credential_revoked", status)
	}
	status, response = refresh(restored.Refresh.Token, "after-restore", 0)
	var renewed bundle
	if err := json.Unmarshal(response, &renewed); err != nil {
		t.Fatal(err)
	}
	if status != http.StatusOK || renewed.SenderID != sender.SenderID || renewed.Refresh.Token == restored.Refresh.Token {
		t.Fatalf("refresh during Casdoor outage returned %d without rotating the restored Sender's bundle", status)
	}
	status, associations, _ := e.listOwnReceivers(t, renewed.UserSession.Token)
	if status != http.StatusOK || len(associations) != 1 || associations[0].PairingID != pairing.PairingID {
		t.Fatal("the renewed Sender lost its Pairing")
	}
}
