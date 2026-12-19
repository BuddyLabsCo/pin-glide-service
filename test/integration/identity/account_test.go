//go:build integration

package identity_test

import (
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"testing"

	"github.com/BuddyLabsCo/pin-glide-service/internal/identity"
	"github.com/BuddyLabsCo/pin-glide-service/test/integration/harness"
)

// Sender credentials keep their existing scope, expiry and permanent
// registration-revocation outcomes on the new read path.
func TestOwnAccountRejectsInvalidSenderAuthority(t *testing.T) {
	e := startLogin(t)
	e.provider.Accept("wechat", identity.Identity{AppID: "wx-app", OpenID: "owner"})
	issued := e.loginOK(t, `{"deviceName":"Test Sender","wechatCode":"wechat"}`)
	before := e.casdoor.StatusLookups.Load()
	for _, test := range []struct{ token, code string }{
		{"", "credential_missing"}, {"invented", "credential_invalid"},
		{issued.Uploader.Token, "credential_invalid"}, {issued.Refresh.Token, "credential_invalid"},
	} {
		status, body := ownAccount(t, e, test.token)
		if status != http.StatusUnauthorized || body["code"] != test.code {
			t.Fatalf("credential rejection = %d %v, want %s", status, body, test.code)
		}
	}
	e.exec(t, `UPDATE pin_glide.identity_credentials SET expires_at = now() - interval '1 second'
		WHERE sender_id = $1 AND scope = 'user_session'`, issued.SenderID)
	status, body := ownAccount(t, e, issued.UserSession.Token)
	if status != http.StatusUnauthorized || body["code"] != "credential_expired" {
		t.Fatalf("expired M = %d %v", status, body)
	}
	e.exec(t, `UPDATE pin_glide.identity_sender_registrations SET state = 'revoked', revoked_at = now() WHERE id = $1`, issued.SenderID)
	status, body = ownAccount(t, e, issued.UserSession.Token)
	if status != http.StatusConflict || body["code"] != "device_registration_revoked" {
		t.Fatalf("revoked Sender = %d %v", status, body)
	}
	if got := e.casdoor.StatusLookups.Load(); got != before {
		t.Fatalf("invalid credentials caused %d Casdoor lookups", got-before)
	}
}

func TestOwnAccountReadsFreshAllowlistedProfile(t *testing.T) {
	e := startLogin(t)
	e.provider.Accept("wechat", identity.Identity{AppID: "wx-app", OpenID: "owner"})
	issued := e.loginOK(t, `{"deviceName":"Test Sender","wechatCode":"wechat"}`)
	subject := harness.FixtureSubject("wechat", "wx-app", "owner")
	e.casdoor.Profile.Store(map[string]any{
		"displayName": "First", "name": "synthetic-user", "avatar": "https://profile.example.test/avatar",
		"email": "synthetic@example.test", "emailVerified": false, "password": "synthetic-private-field",
	})
	want := map[string]any{
		"sub": subject, "name": "First", "preferred_username": "synthetic-user",
		"picture": "https://profile.example.test/avatar", "email": "synthetic@example.test", "email_verified": false,
	}
	assertOwnAccount(t, e, issued.UserSession.Token, want)
	e.casdoor.Profile.Store(map[string]any{"displayName": "Changed", "name": "", "avatar": "", "email": "", "emailVerified": false})
	assertOwnAccount(t, e, issued.UserSession.Token, map[string]any{
		"sub": subject, "name": "Changed", "preferred_username": nil, "picture": nil, "email": nil, "email_verified": nil,
	})

	for _, fault := range []string{"unavailable", "unauthorized", "wrong-organization", "wrong-subject", "ambiguous", "timeout"} {
		e.casdoor.StatusFault.Store(fault)
		status, body := ownAccount(t, e, issued.UserSession.Token)
		if status != http.StatusServiceUnavailable || body["code"] != "service_unavailable" || body["sub"] != nil {
			t.Fatalf("%s lookup = %d %v", fault, status, body)
		}
	}
	e.casdoor.StatusFault.Store("")
	assertOwnAccount(t, e, issued.UserSession.Token, map[string]any{
		"sub": subject, "name": "Changed", "preferred_username": nil, "picture": nil, "email": nil, "email_verified": nil,
	})

	e.exec(t, `UPDATE pin_glide.identity_accounts SET issuer = 'https://different.example.test' WHERE id = $1`, issued.AccountID)
	before := e.casdoor.StatusLookups.Load()
	status, body := ownAccount(t, e, issued.UserSession.Token)
	if status != http.StatusUnauthorized || body["code"] != "credential_invalid" || e.casdoor.StatusLookups.Load() != before {
		t.Fatalf("profile read for a different issuer = %d %v", status, body)
	}
}

func ownAccount(t *testing.T, e *loginEnvironment, token string) (int, map[string]any) {
	t.Helper()
	request, err := http.NewRequest(http.MethodGet, e.service.BaseURL+"/v2/self/account", nil)
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	response, err := e.service.Client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	payload, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	if response.Header.Get("Cache-Control") != "no-store" {
		t.Error("Account response must not be cacheable")
	}
	var body map[string]any
	if err := json.Unmarshal(payload, &body); err != nil {
		t.Fatalf("Account response: %v: %s", err, payload)
	}
	return response.StatusCode, body
}

func assertOwnAccount(t *testing.T, e *loginEnvironment, token string, want map[string]any) {
	t.Helper()
	status, body := ownAccount(t, e, token)
	if status != http.StatusOK || !maps.Equal(body, want) {
		t.Fatalf("Account = %d %v, want %v", status, body, want)
	}
}
