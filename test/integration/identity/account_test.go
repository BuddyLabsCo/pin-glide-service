//go:build integration

package identity_test

import (
	"encoding/json"
	"io"
	"net/http"
	"testing"

	"github.com/BuddyLabsCo/pin-glide-service/internal/identity"
)

// Sender credentials keep their existing scope, expiry and permanent
// registration-revocation outcomes on the new read path.
func TestOwnAccountRejectsInvalidSenderAuthority(t *testing.T) {
	e := startLogin(t)
	e.provider.Accept("wechat", identity.Identity{AppID: "wx-app", OpenID: "owner"})
	issued := e.loginOK(t, `{"deviceName":"Test Sender","wechatCode":"wechat"}`)
	assertOwnAccount(t, e, issued.UserSession.Token, issued.AccountID, "", "")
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
}

func ownAccount(t *testing.T, e *loginEnvironment, token string) (int, map[string]any) {
	t.Helper()
	request, err := http.NewRequest(http.MethodGet, e.service.BaseURL+"/v1/self/account", nil)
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

func assertOwnAccount(t *testing.T, e *loginEnvironment, token, accountID, nickname, avatar string) {
	t.Helper()
	status, body := ownAccount(t, e, token)
	var wantName, wantAvatar any
	if nickname != "" {
		wantName = nickname
	}
	if avatar != "" {
		wantAvatar = avatar
	}
	if status != http.StatusOK || len(body) != 3 || body["accountId"] != accountID || body["nickname"] != wantName || body["avatarUrl"] != wantAvatar {
		t.Fatalf("Account = %d %v, want %s/%v/%v", status, body, accountID, wantName, wantAvatar)
	}
}
