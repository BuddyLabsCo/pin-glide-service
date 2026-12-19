//go:build integration

package pairing_test

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	httpidentity "github.com/BuddyLabsCo/pin-glide-service/internal/api/httpapi/identity"
	"github.com/BuddyLabsCo/pin-glide-service/test/integration/harness"
)

func TestAccountDisablementRacesRenewalRedemptionAndUpgrade(t *testing.T) {
	e := start(t)
	const openID = "account-status-race"
	owner := e.sender(t, "", openID)
	second := e.sender(t, "", openID)
	foreign := e.sender(t, "", "another-account")
	_, issued := e.paired(t, owner, "Retained Receiver")
	ready, grant := e.readySession(t, owner)
	subject := harness.FixtureSubject("wechat", "wx-app", openID)
	proof := harness.LoginBody(t, e.service, e.casdoor, subject, "Sender", &owner.SenderID)
	e.casdoor.StatusFault.Store("disabled")

	// Stop disablement after it revokes R and locks the Receivers, while it
	// is still waiting to cancel the grant. Renewal can still commit here.
	tx := e.lockPairingWork(t, `SELECT id FROM pin_glide.pairing_sessions WHERE id = $1 FOR UPDATE`, ready.SessionID)
	disabled := e.postWhileLocked(t, tx, harness.LoginPath, proof, "")
	var blocker, disabling int
	if err := tx.QueryRowContext(t.Context(), `SELECT pg_backend_pid()`).Scan(&blocker); err != nil {
		t.Fatal(err)
	}
	if err := e.pool.QueryRowContext(t.Context(), `
SELECT pid FROM pg_stat_activity WHERE $1 = ANY(pg_blocking_pids(pid))`, blocker).Scan(&disabling); err != nil {
		t.Fatal(err)
	}

	redeemed := make(chan blockedResponse, 1)
	go func() {
		status, body := e.post(t, "/v2/pairing-sessions/"+ready.SessionID+"/receiver-token",
			`{"operationId":"racing-redemption","attempt":0}`, grant)
		redeemed <- blockedResponse{status, body}
	}()
	upgraded := make(chan struct{})
	go func() {
		defer close(upgraded)
		receiverRejected(t, e, issued.ReceiverToken, http.StatusUnauthorized, "credential_invalid")
	}()
	deadline := time.Now().Add(3 * time.Second)
	for e.count(t, `SELECT count(*) FROM pg_stat_activity WHERE $1 = ANY(pg_blocking_pids(pid))`, disabling) < 2 {
		if time.Now().After(deadline) {
			t.Fatal("redemption and upgrade did not wait for the disablement transaction")
		}
		time.Sleep(10 * time.Millisecond)
	}

	refresh := func(credential string) (int, []byte) {
		t.Helper()
		body, err := json.Marshal(httpidentity.RefreshRequest{RefreshToken: credential, OperationID: "racing-renewal"})
		if err != nil {
			t.Fatal(err)
		}
		return e.post(t, "/v2/auth/refresh", string(body), "")
	}
	status, payload := refresh(second.Refresh.Token)
	if status != http.StatusOK {
		t.Fatalf("renewal during revocation returned %d, want 200", status)
	}
	var renewed bundle
	if err := json.Unmarshal(payload, &renewed); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if result := <-disabled; result.status != http.StatusUnauthorized || result.code() != "credential_invalid" {
		t.Fatalf("inactive login returned %d %q", result.status, result.code())
	}
	if result := <-redeemed; result.status != http.StatusGone || result.code() != "pairing_session_closed" {
		t.Fatalf("racing redemption returned %d %q", result.status, result.code())
	}
	<-upgraded
	for _, credential := range []string{owner.UserSession.Token, second.UserSession.Token, renewed.UserSession.Token} {
		assertAccountRejected(t, e, credential)
	}
	if status, payload := refresh(renewed.Refresh.Token); status != http.StatusUnauthorized || decodeProblem(t, payload).Code != "credential_revoked" {
		t.Fatalf("refresh with the racing renewal's F returned %d", status)
	}
	if status, payload := e.post(t, "/v1/messages", `{"messageId":"disabled","items":[]}`, renewed.Uploader.Token); status != http.StatusUnauthorized || decodeProblem(t, payload).Code != "credential_invalid" {
		t.Fatal("the racing renewal's U still authorizes uploads")
	}
	assertAccount(t, e, foreign.UserSession.Token, foreign.AccountID, nil, nil)
}
