//go:build integration

package casdoor_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/BuddyLabsCo/pin-glide-service/internal/api"
	httpidentity "github.com/BuddyLabsCo/pin-glide-service/internal/api/httpapi/identity"
	"github.com/BuddyLabsCo/pin-glide-service/internal/db"
	"github.com/BuddyLabsCo/pin-glide-service/internal/protocol"
	fakecasdoor "github.com/BuddyLabsCo/pin-glide-service/test/fakes/casdoor"
	"github.com/BuddyLabsCo/pin-glide-service/test/integration/harness"
)

func TestLoginCompleteConsumesOneProofAndIsolatesSubjects(t *testing.T) {
	postgres := harness.StartPostgres(t)
	postgres.ApplySchema(t, "pin_glide")
	fake := fakecasdoor.New(t)
	var deps api.Dependencies
	fake.Configure(t, &deps)
	service := harness.StartServiceWithDependencies(t, postgres.DSN, deps)
	pool, err := db.Open(t.Context(), postgres.DSN)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = pool.Close() }()

	init := func() protocol.LoginChallenge {
		var challenge protocol.LoginChallenge
		decode(t, postLoginInit(t, service, http.StatusOK), &challenge)
		return challenge
	}

	challenge := init()
	request := httpidentity.LoginCompleteRequest{
		ContextID: challenge.ContextID, IDToken: testSenderCodeExchange(t, fake.Server.Client(), challenge, false),
		DeviceName: "  Test 装置  ",
	}
	begin := time.Now()
	success := make(chan httpidentity.CredentialBundle, 2)
	var race sync.WaitGroup
	for range 2 {
		race.Go(func() {
			status, response := completeLogin(t, service, request)
			switch status {
			case http.StatusOK:
				var issued httpidentity.CredentialBundle
				decode(t, response, &issued)
				success <- issued
			case http.StatusUnauthorized:
			default:
				t.Errorf("concurrent completion status = %d", status)
			}
		})
	}
	race.Wait()
	close(success)
	if len(success) != 1 {
		t.Fatalf("same proof issued %d credential bundles, want 1", len(success))
	}
	first := <-success
	assertAccountsAndAuthority := func(accounts, senders int) {
		t.Helper()
		var accountCount, senderCount, activeCount int
		err := pool.QueryRowContext(t.Context(), `
SELECT (SELECT count(*) FROM pin_glide.identity_accounts),
       (SELECT count(*) FROM pin_glide.identity_sender_registrations),
       (SELECT count(*) FROM pin_glide.identity_credentials WHERE revoked_at IS NULL)`).Scan(&accountCount, &senderCount, &activeCount)
		if err != nil {
			t.Fatal(err)
		}
		if accountCount != accounts || senderCount != senders || activeCount != 3*senders {
			t.Fatalf("persisted %d Accounts, %d Senders and %d active credentials, want %d, %d and %d",
				accountCount, senderCount, activeCount, accounts, senders, 3*senders)
		}
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, service.BaseURL+"/v2/self/senders", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+first.UserSession.Token)
		resp, err := service.Client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		var inventory struct {
			Items []struct{ SenderID string }
		}
		if err := json.NewDecoder(resp.Body).Decode(&inventory); err != nil {
			t.Fatal(err)
		}
		wantSenders := min(senders, 2)
		if resp.StatusCode != http.StatusOK || len(inventory.Items) != wantSenders {
			t.Fatalf("original Sender inventory returned %d with %d items, want 200 with %d", resp.StatusCode, len(inventory.Items), wantSenders)
		}
	}
	assertAccountsAndAuthority(1, 1)

	if first.AccountID == "" || first.SenderID == "" {
		t.Fatal("login omitted Account or Sender ID")
	}
	for _, credential := range []struct {
		issued  httpidentity.IssuedCredential
		expires time.Duration
	}{{first.UserSession, 3 * time.Hour}, {first.Uploader, 3 * time.Hour}, {first.Refresh, 7 * 24 * time.Hour}} {
		if credential.issued.Token == "" || credential.issued.ExpiresAt.Before(begin.Add(credential.expires)) ||
			credential.issued.ExpiresAt.After(time.Now().Add(credential.expires)) {
			t.Fatal("incomplete or incorrectly expiring credential")
		}
	}

	challenge = init()
	request.ContextID = challenge.ContextID
	request.IDToken = fake.IDToken(t, fakecasdoor.Subject, challenge.Nonce, nil)
	for _, test := range []struct {
		path, method string
	}{
		{"/v1/self/account", http.MethodGet},
		{"/v2/model/credentials", http.MethodPost},
	} {
		req, err := http.NewRequestWithContext(t.Context(), test.method, service.BaseURL+test.path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+first.Uploader.Token)
		resp, err := service.Client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("%s accepted U with status %d", test.path, resp.StatusCode)
		}
	}

	for _, fault := range []string{"unavailable", "unauthorized", "wrong-organization", "ambiguous", "timeout"} {
		fake.StatusFault.Store(fault)
		if status, _ := completeLogin(t, service, request); status != http.StatusServiceUnavailable {
			t.Fatalf("%s lookup returned %d", fault, status)
		}
		assertAccountsAndAuthority(1, 1)
	}
	fake.StatusFault.Store("")
	status, response := completeLogin(t, service, request)
	var second httpidentity.CredentialBundle
	decode(t, response, &second)
	if status != 200 || second.AccountID != first.AccountID || second.SenderID == first.SenderID {
		t.Fatal("retry after inconclusive lookup did not create a distinct installation under the same Account")
	}

	assertAccountsAndAuthority(1, 2)
	challenge = init()
	subject := "78dbc734-8955-4ab2-88fe-0de7ed9491b8"
	request.ContextID = challenge.ContextID
	for _, claims := range []map[string]any{
		{"nonce": "other"}, {"iss": "https://other.example.test"}, {"aud": "another-client"},
		{"exp": time.Now().Add(-time.Minute).Unix()}, {"sub": "reused-name"}, {"tokenType": "access-token"},
	} {
		request.IDToken = fake.IDToken(t, subject, challenge.Nonce, claims)
		if status, _ := completeLogin(t, service, request); status != 401 {
			t.Fatalf("mismatched proof status = %d, want 401", status)
		}
		assertAccountsAndAuthority(1, 2)
	}
	untrusted := fakecasdoor.New(t)
	request.IDToken = untrusted.IDToken(t, subject, challenge.Nonce, map[string]any{"iss": fake.Server.URL})
	if status, _ := completeLogin(t, service, request); status != 401 {
		t.Fatalf("token signed by a different key returned %d", status)
	}
	assertAccountsAndAuthority(1, 2)
	expired := init()
	if _, err := pool.ExecContext(t.Context(), `
UPDATE pin_glide.identity_auth_contexts SET expires_at = now() - interval '1 second' WHERE id = $1`, expired.ContextID); err != nil {
		t.Fatal(err)
	}
	expiredRequest := request
	expiredRequest.ContextID = expired.ContextID
	expiredRequest.IDToken = fake.IDToken(t, subject, expired.Nonce, nil)
	if status, _ := completeLogin(t, service, expiredRequest); status != 401 {
		t.Fatalf("valid token for an expired context returned %d", status)
	}
	assertAccountsAndAuthority(1, 2)

	request.IDToken = fake.IDToken(t, subject, challenge.Nonce, nil)
	request.SenderID = &first.SenderID
	if status, _ := completeLogin(t, service, request); status != 404 {
		t.Fatalf("same name with a foreign Sender ID returned %d", status)
	}
	assertAccountsAndAuthority(1, 2)
	request.SenderID = nil
	for _, fault := range []string{"disabled", "deleted", "absent"} {
		fake.StatusFault.Store(fault)
		if status, _ := completeLogin(t, service, request); status != 401 {
			t.Fatalf("inactive subject (%s) returned %d", fault, status)
		}
		assertAccountsAndAuthority(1, 2)
	}
	fake.StatusFault.Store("")
	status, response = completeLogin(t, service, request)
	var replacement httpidentity.CredentialBundle
	decode(t, response, &replacement)
	if status != 200 || replacement.AccountID == "" || replacement.AccountID == first.AccountID ||
		replacement.SenderID == "" || replacement.SenderID == first.SenderID {
		t.Fatal("different subject inherited the old Account or its Sender")
	}
	assertAccountsAndAuthority(2, 3)
}

func completeLogin(t *testing.T, service *harness.Service, input httpidentity.LoginCompleteRequest) (int, []byte) {
	t.Helper()
	payload, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, service.BaseURL+"/v2/auth/login/complete", bytes.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	response, err := service.Client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	if response.Header.Get("Cache-Control") != "no-store" || strings.Contains(string(body), input.IDToken) {
		t.Error("login response was cacheable or echoed its proof")
	}
	return response.StatusCode, body
}
