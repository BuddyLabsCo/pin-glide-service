//go:build integration

package casdoor_test

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/BuddyLabsCo/pin-glide-service/internal/adapters/casdoor"
	"github.com/BuddyLabsCo/pin-glide-service/internal/api"
	httpidentity "github.com/BuddyLabsCo/pin-glide-service/internal/api/httpapi/identity"
	"github.com/BuddyLabsCo/pin-glide-service/internal/db"
	"github.com/BuddyLabsCo/pin-glide-service/internal/protocol"
	fakecasdoor "github.com/BuddyLabsCo/pin-glide-service/test/fakes/casdoor"
	"github.com/BuddyLabsCo/pin-glide-service/test/integration/harness"
	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
)

const initPath = "/v2/auth/login/init"

func TestSenderStartsCasdoorLogin(t *testing.T) {
	postgres := harness.StartPostgres(t)
	postgres.ApplySchema(t, "pin_glide")
	provider := fakecasdoor.New(t)
	var logs bytes.Buffer
	service := harness.StartServiceWithDependencies(t, postgres.DSN, api.Dependencies{
		LoginDiscovery: casdoor.NewDiscovery(provider.Server.URL, "buddylabs", fakecasdoor.ClientID, provider.Server.Client()),
		Logger:         slog.New(slog.NewJSONHandler(&logs, nil)),
	})
	pool, err := db.Open(t.Context(), postgres.DSN)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = pool.Close() }()

	var challenges []protocol.LoginChallenge
	for _, mode := range []string{"", "key-ops-verify"} {
		provider.Fault.Store(mode)
		earliest := time.Now().Add(5 * time.Minute).Truncate(time.Microsecond)
		body := postLoginInit(t, service, http.StatusOK)
		var fields map[string]json.RawMessage
		decode(t, body, &fields)
		var challenge protocol.LoginChallenge
		decode(t, body, &challenge)
		if len(fields) != 6 || challenge.ContextID == "" || challenge.Nonce == "" ||
			challenge.Issuer != provider.Server.URL || challenge.ClientID != fakecasdoor.ClientID ||
			challenge.DiscoveryURL != provider.Server.URL+"/.well-known/pin-glide/openid-configuration" {
			t.Fatal("unexpected login challenge fields")
		}
		if challenge.ExpiresAt.Before(earliest) || challenge.ExpiresAt.After(time.Now().Add(5*time.Minute)) {
			t.Fatalf("challenge deadline %v is outside the five-minute window", challenge.ExpiresAt)
		}
		var purpose, nonceDigest string
		var expiry time.Time
		var consumed bool
		err := pool.QueryRowContext(t.Context(), `
SELECT purpose, nonce_digest, expires_at, consumed_at IS NOT NULL
FROM pin_glide.identity_auth_contexts WHERE id = $1`, challenge.ContextID).Scan(&purpose, &nonceDigest, &expiry, &consumed)
		if err != nil {
			t.Fatal(err)
		}
		if purpose != "login" || nonceDigest != fmt.Sprintf("%x", sha256.Sum256([]byte(challenge.Nonce))) ||
			!expiry.Equal(challenge.ExpiresAt) || consumed {
			t.Fatal("stored login context differs from the issued challenge")
		}
		challenges = append(challenges, challenge)
	}
	if challenges[0].ContextID == challenges[1].ContextID || challenges[0].Nonce == challenges[1].Nonce {
		t.Fatal("login initialization reused a challenge")
	}

	testSenderCodeExchange(t, provider.Server.Client(), challenges[0], false)

	const (
		wrongDiscovery = "unexpected Casdoor discovery metadata"
		noSigningKey   = "no public signing key in Casdoor JWKS"
	)
	diagnostics := make(map[string]bool)
	for _, fault := range []struct {
		name, diagnostic string
	}{
		{"issuer", wrongDiscovery},
		{"source", wrongDiscovery},
		{"keys", noSigningKey},
		{"encryption", noSigningKey},
		{"mismatched-algorithm", noSigningKey},
		{"key-ops-encrypt", noSigningKey},
		{"key-ops-empty", noSigningKey},
		{"key-ops-null", noSigningKey},
		{"outage", "could not read Casdoor signing keys"},
	} {
		t.Run(fault.name, func(t *testing.T) {
			diagnostics["casdoor login integration failed"] = true
			diagnostics[fault.diagnostic] = true
			provider.Fault.Store(fault.name)
			body := postLoginInit(t, service, http.StatusServiceUnavailable)
			var problem struct{ Code string }
			decode(t, body, &problem)
			if problem.Code != "service_unavailable" {
				t.Errorf("Casdoor fault yielded problem code %q", problem.Code)
			}
			response := service.Get(t, "/health")
			_ = response.Body.Close()
			if response.StatusCode != http.StatusOK {
				t.Errorf("health status during Casdoor fault = %d", response.StatusCode)
			}
		})
	}
	if requests := provider.UnexpectedKeyRequests.Load(); requests != 0 {
		t.Errorf("Service requested the unexpected signing-key source %d times", requests)
	}
	var contexts int
	if err := pool.QueryRowContext(t.Context(), "SELECT count(*) FROM pin_glide.identity_auth_contexts").Scan(&contexts); err != nil || contexts != 2 {
		t.Fatalf("failed handoff wrote an additional context: count %d, query error %v", contexts, err)
	}
	if err := service.Stop(); err != nil {
		t.Fatal(err)
	}
	logged := logs.String()
	for message := range diagnostics {
		if !strings.Contains(logged, message) {
			t.Errorf("missing classified integration diagnostic %q", message)
		}
	}
	for _, value := range []string{fakecasdoor.ClientSecret, fakecasdoor.HookSecret, challenges[0].Nonce, challenges[1].Nonce} {
		if strings.Contains(logged, value) {
			t.Error("login diagnostics contain secret or proof material")
		}
	}
}

func TestOwnerBrowserReauthentication(t *testing.T) {
	postgres := harness.StartPostgres(t)
	postgres.ApplySchema(t, "pin_glide")
	provider := fakecasdoor.New(t)
	var deps api.Dependencies
	provider.Configure(t, &deps)
	service := harness.StartServiceWithDependencies(t, postgres.DSN, deps)

	login, err := harness.LoginChallenge(t.Context(), service)
	if err != nil {
		t.Fatal(err)
	}
	status, body := completeLogin(t, service, httpidentity.LoginCompleteRequest{
		ContextID: login.ContextID, IDToken: provider.IDToken(t, fakecasdoor.Subject, login.Nonce, nil), DeviceName: "Browser Sender",
	})
	if status != http.StatusOK {
		t.Fatalf("login completed with status %d", status)
	}
	var bundle httpidentity.CredentialBundle
	decode(t, body, &bundle)

	initBody := fmt.Sprintf(`{"operation":"revoke_device","deviceId":%q}`, bundle.SenderID)
	for _, credential := range []string{"", bundle.Uploader.Token} {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, service.BaseURL+"/v2/auth/owner/init", strings.NewReader(initBody))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		if credential != "" {
			req.Header.Set("Authorization", "Bearer "+credential)
		}
		resp, err := service.Client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("owner init without M = %d, want 401", resp.StatusCode)
		}
	}

	earliest := time.Now().Add(5 * time.Minute).Truncate(time.Microsecond)
	challenge := harness.OwnerChallenge(t, service, bundle.UserSession.Token, bundle.SenderID)
	if challenge.ContextID == login.ContextID || challenge.Nonce == login.Nonce ||
		challenge.Issuer != login.Issuer || challenge.ClientID != login.ClientID || challenge.DiscoveryURL != login.DiscoveryURL ||
		challenge.ExpiresAt.Before(earliest) || challenge.ExpiresAt.After(time.Now().Add(5*time.Minute)) {
		t.Fatal("unexpected owner challenge")
	}
	time.Sleep(time.Until(harness.FirstOwnerAuthTime(challenge)))
	idToken := testSenderCodeExchange(t, provider.Server.Client(), challenge, true)
	proof := fmt.Sprintf(`{"contextId":%q,"idToken":%q}`, challenge.ContextID, idToken)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, service.BaseURL+"/v2/devices/"+bundle.SenderID+"/revoke", strings.NewReader(proof))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+bundle.UserSession.Token)
	resp, err := service.Client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("revocation after browser reauthentication = %d, want 204", resp.StatusCode)
	}
}

func postLoginInit(t *testing.T, service *harness.Service, status int) []byte {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, service.BaseURL+initPath, nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := service.Client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != status || response.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("init status = %d (want %d), cache = %q", response.StatusCode, status, response.Header.Get("Cache-Control"))
	}
	for _, value := range []string{fakecasdoor.ClientSecret, fakecasdoor.HookSecret} {
		if bytes.Contains(body, []byte(value)) {
			t.Fatal("login response exposed a secret")
		}
	}
	return body
}

func testSenderCodeExchange(t *testing.T, client *http.Client, challenge protocol.LoginChallenge, reauthenticate bool) string {
	t.Helper()
	var discovery struct {
		Issuer string
		Auth   string `json:"authorization_endpoint"`
		Token  string `json:"token_endpoint"`
		Keys   string `json:"jwks_uri"`
	}
	readOIDC(t, client.Get, challenge.DiscoveryURL, &discovery)
	if discovery.Issuer != challenge.Issuer {
		t.Fatal("Sender discovery issuer differs from the trusted Service response")
	}
	var entropy [32]byte
	rand.Read(entropy[:])
	verifier := base64.RawURLEncoding.EncodeToString(entropy[:])
	state := rand.Text()
	sum := sha256.Sum256([]byte(verifier))
	query := url.Values{
		"client_id": {challenge.ClientID}, "redirect_uri": {fakecasdoor.Callback}, "response_type": {"code"},
		"scope": {"openid"}, "nonce": {challenge.Nonce}, "state": {state},
		"code_challenge": {base64.RawURLEncoding.EncodeToString(sum[:])}, "code_challenge_method": {"S256"},
	}
	if reauthenticate {
		query.Set("prompt", "login")
		query.Set("max_age", "0")
	}
	browser := *client
	browser.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	response, err := browser.Get(discovery.Auth + "?" + query.Encode())
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	callback, err := response.Location()
	if err != nil || response.StatusCode != http.StatusFound {
		t.Fatalf("browser callback unavailable: status %d, location error %v", response.StatusCode, err)
	}
	callbackQuery := callback.Query()
	callback.RawQuery = ""
	if callback.String() != fakecasdoor.Callback || callbackQuery.Get("state") != state || callbackQuery.Get("code") == "" {
		t.Fatal("Sender received an invalid callback")
	}

	form := url.Values{
		"grant_type": {"authorization_code"}, "code": {callbackQuery.Get("code")},
		"code_verifier": {verifier}, "client_id": {challenge.ClientID}, "redirect_uri": {fakecasdoor.Callback},
	}
	var tokens struct {
		IDToken string `json:"id_token"`
	}
	readOIDC(t, func(endpoint string) (*http.Response, error) { return client.PostForm(endpoint, form) }, discovery.Token, &tokens)
	var keys jose.JSONWebKeySet
	readOIDC(t, client.Get, discovery.Keys, &keys)
	token, err := jwt.ParseSigned(tokens.IDToken, []jose.SignatureAlgorithm{jose.RS256})
	if err != nil {
		t.Fatal(err)
	}
	var claims jwt.Claims
	var proof struct {
		Nonce string `json:"nonce"`
	}
	if err := token.Claims(keys, &claims, &proof); err != nil {
		t.Fatal(err)
	}
	if err := claims.Validate(jwt.Expected{
		Issuer: challenge.Issuer, AnyAudience: jwt.Audience{challenge.ClientID}, Subject: fakecasdoor.Subject,
	}); err != nil {
		t.Fatalf("mock ID token claims: %v", err)
	}
	if proof.Nonce != challenge.Nonce {
		t.Fatal("mock exchange did not issue a signed proof for the Service nonce")
	}
	return tokens.IDToken
}

func readOIDC(t *testing.T, request func(string) (*http.Response, error), endpoint string, target any) {
	t.Helper()
	response, err := request(endpoint)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("OIDC response had status %d", response.StatusCode)
	}
	if err := json.NewDecoder(response.Body).Decode(target); err != nil {
		t.Fatal(err)
	}
}

func decode(t *testing.T, body []byte, target any) {
	t.Helper()
	if err := json.Unmarshal(body, target); err != nil {
		t.Fatal(err)
	}
}
