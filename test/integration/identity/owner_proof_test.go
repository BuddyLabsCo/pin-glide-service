//go:build integration

package identity_test

import (
	"errors"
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

	requests := make(chan int, 2)
	for range 2 {
		go func() {
			status, _, _ := e.revokeDevice(t, target.SenderID, actor.UserSession.Token, body)
			requests <- status
		}()
	}
	first, second := <-requests, <-requests
	if !((first == http.StatusNoContent && second == http.StatusUnauthorized) ||
		(first == http.StatusUnauthorized && second == http.StatusNoContent)) {
		t.Fatalf("concurrent revocations returned %d and %d, want one 204 and one 401", first, second)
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

	proof := harness.OwnerProof(t, e.service, e.casdoor, actor.UserSession.Token, target.SenderID, subject, nil)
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

	observed, release := e.casdoor.PauseNextStatusLookup()
	defer release()
	result := make(chan int, 1)
	go func() {
		status, _, _ := e.revokeDevice(t, target.SenderID, actor.UserSession.Token, proof)
		result <- status
	}()
	select {
	case <-observed:
	case <-time.After(5 * time.Second):
		t.Fatal("owner revocation did not reach the Casdoor status lookup")
	}
	logoutOK(t, e, actor.UserSession.Token, "")
	release()
	if status := <-result; status != http.StatusUnauthorized {
		t.Fatalf("revocation with concurrently revoked M returned %d, want 401", status)
	}
	authorizes(t, e, target.UserSession.Token, identity.ScopeUserSession)
}

func TestOwnerRevocationAppliesConfirmedInactivity(t *testing.T) {
	e := startLogin(t)
	owner := identity.Identity{Provider: identity.ProviderWeChat, AppID: "wx-app", OpenID: "owner"}
	var actor, target bundle
	harness.SignIn(t, e.service, e.casdoor, owner, nil, &actor)
	harness.SignIn(t, e.service, e.casdoor, owner, nil, &target)
	e.seedPairing(t, "receiver-owner", "pairing-owner", target.SenderID)
	proof := e.ownerProof(t, actor.UserSession.Token, target.SenderID, owner.OpenID)

	e.casdoor.StatusFault.Store("absent")
	revokeFails(t, e, target.SenderID, actor.UserSession.Token, proof, http.StatusUnauthorized, "credential_invalid")
	for _, token := range []string{actor.UserSession.Token, target.UserSession.Token} {
		if _, err := identity.NewService(e.pool).Authenticate(t.Context(), token, identity.ScopeUserSession); !errors.Is(err, identity.ErrCredentialInvalid) {
			t.Fatalf("credential survived account inactivity: %v", err)
		}
	}
	e.casdoor.StatusFault.Store("")
	harness.SignIn(t, e.service, e.casdoor, owner, &actor.SenderID, &actor)
	harness.SignIn(t, e.service, e.casdoor, owner, &target.SenderID, &target)
	revokeFails(t, e, target.SenderID, actor.UserSession.Token, proof, http.StatusUnauthorized, "credential_invalid")
	if state := e.associationState(t, "pairing-owner"); state != "pending" {
		t.Fatalf("account inactivity changed Pairing state to %s", state)
	}
}
