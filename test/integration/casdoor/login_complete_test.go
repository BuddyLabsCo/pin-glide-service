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
	init := func() protocol.LoginChallenge {
		var challenge protocol.LoginChallenge
		decode(t, postLoginInit(t, service, http.StatusOK), &challenge)
		return challenge
	}

	challenge := init()
	request := httpidentity.LoginCompleteRequest{
		ContextID: challenge.ContextID, IDToken: testSenderCodeExchange(t, fake.Server.Client(), challenge),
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
		{"/v1/model/credentials", http.MethodPost},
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

	for _, test := range []struct {
		fault  string
		status int
	}{{"unavailable", 503}, {"wrong-organization", 503}} {
		fake.StatusFault.Store(test.fault)
		if status, _ := completeLogin(t, service, request); status != test.status {
			t.Fatalf("%s lookup returned %d", test.fault, status)
		}
	}
	fake.StatusFault.Store("")
	status, response := completeLogin(t, service, request)
	var second httpidentity.CredentialBundle
	decode(t, response, &second)
	if status != 200 || second.AccountID != first.AccountID || second.SenderID == first.SenderID {
		t.Fatal("retry after inconclusive lookup did not create a distinct installation under the same Account")
	}

	challenge = init()
	subject := "78dbc734-8955-4ab2-88fe-0de7ed9491b8"
	request.ContextID = challenge.ContextID
	request.SenderID = &first.SenderID
	for _, claims := range []map[string]any{
		{"nonce": "other"}, {"iss": "https://other.example.test"}, {"aud": "another-client"},
		{"exp": time.Now().Add(-time.Minute).Unix()}, {"sub": "reused-name"}, {"tokenType": "access-token"},
	} {
		request.IDToken = fake.IDToken(t, subject, challenge.Nonce, claims)
		if status, _ := completeLogin(t, service, request); status != 401 {
			t.Fatalf("mismatched proof status = %d, want 401", status)
		}
	}
	untrusted := fakecasdoor.New(t)
	request.IDToken = untrusted.IDToken(t, subject, challenge.Nonce, map[string]any{"iss": fake.Server.URL})
	if status, _ := completeLogin(t, service, request); status != 401 {
		t.Fatalf("token signed by a different key returned %d", status)
	}
	request.IDToken = fake.IDToken(t, subject, challenge.Nonce, nil)
	if status, _ := completeLogin(t, service, request); status != 404 {
		t.Fatalf("same name with a foreign Sender ID returned %d", status)
	}
	request.SenderID = nil
	for _, fault := range []string{"disabled", "deleted", "absent"} {
		fake.StatusFault.Store(fault)
		if status, _ := completeLogin(t, service, request); status != 401 {
			t.Fatalf("inactive subject (%s) returned %d", fault, status)
		}
	}
	fake.StatusFault.Store("")
	status, response = completeLogin(t, service, request)
	var replacement httpidentity.CredentialBundle
	decode(t, response, &replacement)
	if status != 200 || replacement.AccountID == "" || replacement.AccountID == first.AccountID ||
		replacement.SenderID == "" || replacement.SenderID == first.SenderID {
		t.Fatal("different subject inherited the old Account or its Sender")
	}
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
