//go:build integration

package identity_test

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/BuddyLabsCo/pin-glide-service/internal/identity"
	fakecasdoor "github.com/BuddyLabsCo/pin-glide-service/test/fakes/casdoor"
	"github.com/BuddyLabsCo/pin-glide-service/test/integration/harness"
)

func TestOwnerProofBindsSenderAndTargetAndIsSingleUse(t *testing.T) {
	e := startLogin(t)
	owner := identity.Identity{Provider: identity.ProviderWeChat, AppID: "wx-app", OpenID: "owner"}
	var actor, target, other bundle
	for _, issued := range []*bundle{&actor, &target, &other} {
		harness.SignIn(t, e.service, e.casdoor, owner, nil, issued)
	}
	subject := harness.FixtureSubject(string(owner.Provider), owner.AppID, owner.OpenID)
	body := harness.OwnerProof(t, e.service, e.casdoor, actor.UserSession.Token, target.SenderID, subject,
		nil)
	revokeFails(t, e, other.SenderID, actor.UserSession.Token, body, http.StatusUnauthorized, "credential_invalid")
	revokeFails(t, e, target.SenderID, other.UserSession.Token, body, http.StatusUnauthorized, "credential_invalid")

	requests := make(chan revocationResult, 2)
	for range 2 {
		go e.sendRevocation(t.Context(), target.SenderID, actor.UserSession.Token, body, requests)
	}
	successes := 0
	for range 2 {
		result := <-requests
		if result.err != nil {
			t.Fatal(result.err)
		}
		if result.status == http.StatusNoContent {
			successes++
		} else {
			assertRevocationFailure(t, result.status, result.payload, http.StatusUnauthorized, "credential_invalid")
		}
	}
	if successes != 1 {
		t.Fatalf("successful concurrent revocations = %d, want 1", successes)
	}
	authorizes(t, e, actor.UserSession.Token, identity.ScopeUserSession)
	authorizes(t, e, other.UserSession.Token, identity.ScopeUserSession)
}

func TestOwnerRevocationRequiresFreshSignedAuthentication(t *testing.T) {
	e := startLogin(t)
	owner := identity.Identity{Provider: identity.ProviderWeChat, AppID: "wx-app", OpenID: "owner"}
	var actor, target bundle
	harness.SignIn(t, e.service, e.casdoor, owner, nil, &actor)
	harness.SignIn(t, e.service, e.casdoor, owner, nil, &target)
	subject := harness.FixtureSubject(string(owner.Provider), owner.AppID, owner.OpenID)

	for _, tc := range []struct {
		name    string
		subject string
		claims  map[string]any
	}{
		{"missing auth_time despite fresh iat", subject, map[string]any{"auth_time": nil}},
		{"stale auth_time", subject, map[string]any{"auth_time": time.Now().Add(-time.Minute).Unix()}},
		{"future auth_time", subject, map[string]any{"auth_time": time.Now().Add(time.Minute).Unix()}},
		{"wrong nonce", subject, map[string]any{"nonce": "unrelated-challenge"}},
		{"wrong subject", fakecasdoor.Subject, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := harness.OwnerProof(t, e.service, e.casdoor, actor.UserSession.Token, target.SenderID, tc.subject, tc.claims)
			revokeFails(t, e, target.SenderID, actor.UserSession.Token, body, http.StatusUnauthorized, "credential_invalid")
		})
	}
	login, err := harness.LoginChallenge(t.Context(), e.service)
	if err != nil {
		t.Fatal(err)
	}
	body := fmt.Sprintf(`{"contextId":%q,"idToken":%q}`, login.ContextID,
		e.casdoor.IDToken(t, subject, login.Nonce, map[string]any{"auth_time": time.Now().Unix()}))
	revokeFails(t, e, target.SenderID, actor.UserSession.Token, body, http.StatusUnauthorized, "credential_invalid")
	authorizes(t, e, target.UserSession.Token, identity.ScopeUserSession)

	challenge := harness.OwnerChallenge(t, e.service, actor.UserSession.Token, target.SenderID)
	sameSecond := harness.OwnerProofForChallenge(t, e.casdoor, challenge, subject,
		map[string]any{"auth_time": challenge.ExpiresAt.Add(-5 * time.Minute).Unix()})
	revokeFails(t, e, target.SenderID, actor.UserSession.Token, sameSecond, http.StatusUnauthorized, "credential_invalid")

	proof := harness.OwnerProofForChallenge(t, e.casdoor, challenge, subject, nil)
	revokeFails(t, e, target.SenderID, "", proof, http.StatusUnauthorized, "credential_missing")
	revokeFails(t, e, target.SenderID, actor.UserSession.Token, `{}`, http.StatusUnprocessableEntity, "validation_failed")
	revokeFails(t, e, target.SenderID, actor.Uploader.Token, proof, http.StatusUnauthorized, "credential_invalid")
	e.casdoor.StatusFault.Store("wrong-organization")
	revokeFails(t, e, target.SenderID, actor.UserSession.Token, proof, http.StatusServiceUnavailable, "service_unavailable")
	authorizes(t, e, target.UserSession.Token, identity.ScopeUserSession)
	e.casdoor.StatusFault.Store("")
	revokeOK(t, e, target.SenderID, actor.UserSession.Token, proof)
}

func TestOwnerRevocationRechecksManagementAfterLookup(t *testing.T) {
	e := startLogin(t)
	owner := identity.Identity{Provider: identity.ProviderWeChat, AppID: "wx-app", OpenID: "owner"}
	var actor, target bundle
	harness.SignIn(t, e.service, e.casdoor, owner, nil, &actor)
	harness.SignIn(t, e.service, e.casdoor, owner, nil, &target)
	proof := e.ownerProof(t, actor.UserSession.Token, target.SenderID, owner.OpenID)

	e.rejectRevocationDuringStatusLookup(t, target.SenderID, actor.UserSession.Token, proof, func() {
		logoutOK(t, e, actor.UserSession.Token, "")
	})
	authorizes(t, e, target.UserSession.Token, identity.ScopeUserSession)
}

func TestOwnerRevocationRechecksExpiryAfterLookup(t *testing.T) {
	e := startLogin(t)
	owner := identity.Identity{Provider: identity.ProviderWeChat, AppID: "wx-app", OpenID: "owner"}
	var actor, target bundle
	harness.SignIn(t, e.service, e.casdoor, owner, nil, &actor)
	harness.SignIn(t, e.service, e.casdoor, owner, nil, &target)
	subject := harness.FixtureSubject(string(owner.Provider), owner.AppID, owner.OpenID)

	t.Run("owner context expires", func(t *testing.T) {
		challenge := harness.OwnerChallenge(t, e.service, actor.UserSession.Token, target.SenderID)
		body := harness.OwnerProofForChallenge(t, e.casdoor, challenge, subject, nil)
		e.rejectRevocationDuringStatusLookup(t, target.SenderID, actor.UserSession.Token, body, func() {
			e.exec(t, `UPDATE pin_glide.identity_auth_contexts SET expires_at = now() WHERE id = $1`, challenge.ContextID)
		})
		authorizes(t, e, target.UserSession.Token, identity.ScopeUserSession)
	})

	t.Run("signed proof expires", func(t *testing.T) {
		challenge := harness.OwnerChallenge(t, e.service, actor.UserSession.Token, target.SenderID)
		expiry := harness.FirstOwnerAuthTime(challenge).Add(2 * time.Second)
		body := harness.OwnerProofForChallenge(t, e.casdoor, challenge, subject, map[string]any{"exp": expiry.Unix()})
		e.rejectRevocationDuringStatusLookup(t, target.SenderID, actor.UserSession.Token, body, func() {
			time.Sleep(time.Until(expiry))
		})
		authorizes(t, e, target.UserSession.Token, identity.ScopeUserSession)
	})
}

type revocationResult struct {
	status  int
	payload []byte
	err     error
}

func (e *loginEnvironment) sendRevocation(ctx context.Context, targetID, credential, proof string, results chan<- revocationResult) {
	status, payload, _, err := e.revokeDevice(ctx, targetID, credential, proof)
	results <- revocationResult{status, payload, err}
}

func (e *loginEnvironment) rejectRevocationDuringStatusLookup(t *testing.T, targetID, credential, proof string, change func()) {
	t.Helper()
	observed, release := e.casdoor.PauseNextStatusLookup()
	defer release()
	results := make(chan revocationResult, 1)
	go e.sendRevocation(t.Context(), targetID, credential, proof, results)
	select {
	case <-observed:
	case result := <-results:
		t.Fatalf("revocation ended before the Casdoor status lookup: status %d, error %v", result.status, result.err)
	case <-time.After(5 * time.Second):
		t.Fatal("owner revocation did not reach the Casdoor status lookup")
	}
	change()
	release()
	result := <-results
	if result.err != nil {
		t.Fatal(result.err)
	}
	assertRevocationFailure(t, result.status, result.payload, http.StatusUnauthorized, "credential_invalid")
}
