//go:build integration

package pairing_test

import (
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/coder/websocket"
)

const receiverPairingsPath = "/v2/receiver/pairings"

func TestReceiverPairingsReconcileAfterDisconnectAndRecovery(t *testing.T) {
	e := start(t)
	const owner = "openid-pairing-snapshot"
	first := e.sender(t, "code-snapshot-first", owner)
	second := e.sender(t, "code-snapshot-second", owner)
	held, issued := e.paired(t, first, "Phone")
	attached := e.attach(t, second, held.ReceiverID, issued.ReceiverToken)

	delivery := receiverConnected(t, e, issued.ReceiverToken)
	online := receiverPresence(t, e.service, held.ReceiverID, true, 5*time.Second)
	assertReceiverPairings(t, e, receiverPairingsPath, issued.ReceiverToken, map[string]string{
		held.PairingID: first.SenderID, attached.PairingID: second.SenderID,
	})
	if after := receiverPresence(t, e.service, held.ReceiverID, true, 5*time.Second); after != online {
		t.Errorf("listing changed online Presence from %+v to %+v", online, after)
	}
	if err := delivery.Close(websocket.StatusNormalClosure, ""); err != nil {
		t.Fatalf("close Delivery: %v", err)
	}
	offline := receiverPresence(t, e.service, held.ReceiverID, false, 5*time.Second)
	if status, payload := e.removeOwnPairing(t, held.PairingID, first.UserSession.Token); status != http.StatusNoContent {
		t.Fatalf("remove Pairing = %d, want 204: %s", status, payload)
	}
	assertReceiverPairings(t, e, receiverPairingsPath, issued.ReceiverToken, map[string]string{attached.PairingID: second.SenderID})
	if after := receiverPresence(t, e.service, held.ReceiverID, false, 5*time.Second); after != offline {
		t.Errorf("listing changed offline Presence from %+v to %+v", offline, after)
	}

	recovery, restricted := e.createRecovery(t, held.ReceiverID)
	e.claimRecovery(t, recovery, owner, second)
	if status, _, payload := e.reportRecovery(t, recovery.SessionID, second.UserSession.Token,
		`{"keyConfirmation":"not_available"}`); status != http.StatusOK {
		t.Fatalf("Sender report = %d, want 200: %s", status, payload)
	}
	status, reported, payload := e.reportRecovery(t, recovery.SessionID, restricted, retainedReport(attached.PairingID))
	if status != http.StatusOK || reported.State != "credential_ready" {
		t.Fatalf("Receiver report = %d %+v, want credential_ready: %s", status, reported, payload)
	}
	status, replacement, payload := e.redeem(t, recovery.SessionID, restricted, "op-snapshot-recovery", 0)
	if status != http.StatusOK {
		t.Fatalf("recovery redemption = %d, want 200: %s", status, payload)
	}
	assertReceiverPairingsError(t, e, issued.ReceiverToken, http.StatusUnauthorized, "credential_invalid")
	assertReceiverPairings(t, e, receiverPairingsPath, replacement.ReceiverToken, nil)
	if status, _, payload := e.redeem(t, recovery.SessionID, restricted, "op-snapshot-recovery", 1); status != http.StatusGone {
		t.Errorf("retry after listing proved possession = %d, want 410: %s", status, payload)
	}
}

func TestReceiverPairingsScopeIsolationAndReplacement(t *testing.T) {
	e := start(t)
	const owner = "openid-snapshot-scope"
	sender := e.sender(t, "code-snapshot-owner", owner)
	foreign := e.sender(t, "code-snapshot-foreign", "openid-snapshot-foreign")
	held, issued := e.paired(t, sender, "Laptop")
	other, otherR := e.paired(t, sender, "Desktop")
	foreignPairing, foreignR := e.paired(t, foreign, "Tablet")

	created, restricted := e.addSender(t, held.ReceiverID, issued.ReceiverToken)
	status, replacing, payload := e.authorize(t, created.SessionID, "New alias", sender.UserSession.Token)
	if status != http.StatusOK {
		t.Fatalf("claim replacement = %d, want 200: %s", status, payload)
	}
	for _, rejected := range []struct {
		name  string
		token string
		code  string
	}{
		{name: "missing", code: "credential_missing"},
		{name: "unknown", token: "unknown-receiver-token", code: "credential_invalid"},
		{name: "M", token: sender.UserSession.Token, code: "credential_invalid"},
		{name: "U", token: sender.Uploader.Token, code: "credential_invalid"},
		{name: "F", token: sender.Refresh.Token, code: "credential_invalid"},
		{name: "B", token: restricted, code: "credential_invalid"},
	} {
		t.Run(rejected.name, func(t *testing.T) {
			assertReceiverPairingsError(t, e, rejected.token, http.StatusUnauthorized, rejected.code)
		})
	}
	selectors := url.Values{"receiverId": {other.ReceiverID}, "accountId": {foreign.AccountID}}
	assertReceiverPairings(t, e, receiverPairingsPath+"?"+selectors.Encode(), issued.ReceiverToken,
		map[string]string{held.PairingID: sender.SenderID})
	assertReceiverPairings(t, e, receiverPairingsPath, otherR.ReceiverToken, map[string]string{other.PairingID: sender.SenderID})
	assertReceiverPairings(t, e, receiverPairingsPath, foreignR.ReceiverToken, map[string]string{foreignPairing.PairingID: foreign.SenderID})

	if status, _, payload := e.complete(t, replacing.SessionID, sender.UserSession.Token); status != http.StatusOK {
		t.Fatalf("Sender confirmation = %d, want 200: %s", status, payload)
	}
	assertReceiverPairings(t, e, receiverPairingsPath, issued.ReceiverToken, map[string]string{held.PairingID: sender.SenderID})
	if status, _, payload := e.complete(t, replacing.SessionID, restricted); status != http.StatusOK {
		t.Fatalf("Receiver confirmation = %d, want 200: %s", status, payload)
	}
	assertReceiverPairings(t, e, receiverPairingsPath, issued.ReceiverToken, map[string]string{replacing.PairingID: sender.SenderID})

	if status, payload := e.removeOwnPairing(t, replacing.PairingID, sender.UserSession.Token); status != http.StatusNoContent {
		t.Fatalf("remove last Pairing = %d, want 204: %s", status, payload)
	}
	assertReceiverPairings(t, e, receiverPairingsPath, issued.ReceiverToken, nil)
	e.revokeDeviceOK(t, held.ReceiverID, sender.UserSession.Token, owner)
	assertReceiverPairingsError(t, e, issued.ReceiverToken, http.StatusUnauthorized, "credential_invalid")
}

func TestReceiverPairingsStorageFailureLeavesIssuanceRetryable(t *testing.T) {
	e := start(t)
	sender := e.sender(t, "code-snapshot-storage", "openid-snapshot-storage")
	claimed, restricted := e.claimNewReceiver(t, sender, "Laptop")
	e.activate(t, claimed.SessionID, sender.UserSession.Token, restricted)
	const operation = "op-snapshot-storage"
	status, issued, payload := e.redeem(t, claimed.SessionID, restricted, operation, 0)
	if status != http.StatusOK {
		t.Fatalf("initial redemption = %d, want 200: %s", status, payload)
	}

	// Break the Pairing query while leaving credential admission and possession available.
	e.exec(t, "ALTER TABLE pin_glide.pairing_pairings RENAME TO unavailable_pairings")
	assertReceiverPairingsError(t, e, issued.ReceiverToken, http.StatusServiceUnavailable, "service_unavailable")
	e.exec(t, "ALTER TABLE pin_glide.unavailable_pairings RENAME TO pairing_pairings")

	status, retry, payload := e.redeem(t, claimed.SessionID, restricted, operation, 1)
	if status != http.StatusOK {
		t.Fatalf("redemption retry after failed list = %d, want 200: %s", status, payload)
	}
	assertReceiverPairingsError(t, e, issued.ReceiverToken, http.StatusUnauthorized, "credential_invalid")
	assertReceiverPairings(t, e, receiverPairingsPath, retry.ReceiverToken, map[string]string{claimed.PairingID: sender.SenderID})
}

func receiverPairingsResponse(t *testing.T, e *environment, path, token string) (int, http.Header, []byte) {
	t.Helper()
	response, payload := e.requestResponse(t, http.MethodGet, path, "", token)
	if got := response.Header.Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}
	return response.StatusCode, response.Header, payload
}

func assertReceiverPairings(t *testing.T, e *environment, path, token string, want map[string]string) {
	t.Helper()
	status, _, payload := receiverPairingsResponse(t, e, path, token)
	if status != http.StatusOK {
		t.Fatalf("Receiver Pairings = %d, want 200: %s", status, payload)
	}
	var snapshot struct {
		Items []map[string]string `json:"items"`
	}
	if err := json.Unmarshal(payload, &snapshot); err != nil {
		t.Fatalf("decode Pairings: %v: %s", err, payload)
	}
	if snapshot.Items == nil || len(snapshot.Items) != len(want) {
		t.Fatalf("Pairings = %s, want an array containing %v", payload, want)
	}
	seen := make(map[string]bool, len(want))
	for _, item := range snapshot.Items {
		id := item["pairingId"]
		sender, exists := want[id]
		if len(item) != 2 || !exists || item["senderId"] != sender || seen[id] {
			t.Errorf("unexpected or duplicate Pairing %v in %s, want %v", item, payload, want)
		}
		seen[id] = true
	}
}

func assertReceiverPairingsError(t *testing.T, e *environment, token string, wantStatus int, wantCode string) {
	t.Helper()
	status, header, payload := receiverPairingsResponse(t, e, receiverPairingsPath, token)
	if status != wantStatus || header.Get("Content-Type") != "application/problem+json" {
		t.Fatalf("Receiver Pairings = %d %s %s, want %d problem", status, header.Get("Content-Type"), payload, wantStatus)
	}
	problem := decodeProblem(t, payload)
	if problem.Status != wantStatus || problem.Code != wantCode || problem.RequestID == "" {
		t.Errorf("problem = %+v, want status %d, code %q and a request ID", problem, wantStatus, wantCode)
	}
	raw, err := os.ReadFile("../../fixtures/contract/http/receiver_pairings_v2.json")
	if err != nil {
		t.Fatalf("read Receiver Pairings fixture: %v", err)
	}
	var fixture struct {
		Errors map[string][]string `json:"errors"`
	}
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatalf("decode Receiver Pairings fixture: %v", err)
	}
	if codes := fixture.Errors[strconv.Itoa(status)]; !slices.Contains(codes, problem.Code) {
		t.Errorf("HTTP %d problem code %q is missing from the fixture's accepted codes %v", status, problem.Code, codes)
	}
}
