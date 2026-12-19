//go:build integration

package casdoor_test

import (
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/BuddyLabsCo/pin-glide-service/internal/api"
	httpidentity "github.com/BuddyLabsCo/pin-glide-service/internal/api/httpapi/identity"
	"github.com/BuddyLabsCo/pin-glide-service/internal/protocol"
	fakecasdoor "github.com/BuddyLabsCo/pin-glide-service/test/fakes/casdoor"
	"github.com/BuddyLabsCo/pin-glide-service/test/integration/harness"
)

func TestWebhookRetriesAndReconcilesCurrentStatus(t *testing.T) {
	postgres := harness.StartPostgres(t)
	postgres.ApplySchema(t, "pin_glide")
	fake := fakecasdoor.New(t)
	var deps api.Dependencies
	fake.Configure(t, &deps)
	service := harness.StartServiceWithDependencies(t, postgres.DSN, deps)
	fixture, err := os.ReadFile("../../fixtures/contract/http/casdoor_webhook_v2.json")
	if err != nil {
		t.Fatal(err)
	}
	var event map[string]string
	if err := json.Unmarshal(fixture, &event); err != nil {
		t.Fatal(err)
	}

	login := func(senderID *string) httpidentity.CredentialBundle {
		t.Helper()
		var challenge protocol.LoginChallenge
		decode(t, postLoginInit(t, service, http.StatusOK), &challenge)
		status, body := completeLogin(t, service, httpidentity.LoginCompleteRequest{
			ContextID: challenge.ContextID, IDToken: fake.IDToken(t, fakecasdoor.Subject, challenge.Nonce, nil),
			DeviceName: "Webhook test Sender", SenderID: senderID,
		})
		if status != http.StatusOK {
			t.Fatalf("login returned %d", status)
		}
		var bundle httpidentity.CredentialBundle
		decode(t, body, &bundle)
		return bundle
	}
	original := login(nil)
	assertAccess := func(token string, want int) {
		t.Helper()
		request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, service.BaseURL+"/v2/self/senders", nil)
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Authorization", "Bearer "+token)
		assertHTTPStatus(t, service, request, want)
	}
	deliver := func(secret string, want int) {
		t.Helper()
		payload, err := json.Marshal(event)
		if err != nil {
			t.Fatal(err)
		}
		request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, service.BaseURL+"/v2/webhooks/casdoor", strings.NewReader(string(payload)))
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("X-Casdoor-Webhook-Secret", secret)
		assertHTTPStatus(t, service, request, want)
	}

	fake.StatusFault.Store("timeout")
	deliver(fakecasdoor.HookSecret, http.StatusServiceUnavailable)
	assertAccess(original.UserSession.Token, http.StatusOK)

	fake.StatusFault.Store("disabled")
	deliver(fakecasdoor.HookSecret, http.StatusOK)
	assertAccess(original.UserSession.Token, http.StatusUnauthorized)
	if err := service.Stop(); err != nil {
		t.Fatal(err)
	}
	service = harness.StartServiceWithDependencies(t, postgres.DSN, deps)
	fake.StatusFault.Store("unavailable")
	deliver(fakecasdoor.HookSecret, http.StatusOK)

	fake.StatusFault.Store("")
	event["name"] = "5fca9744-724b-47fc-a3c7-e14ae11464d7"
	event["action"] = "unforbid-user"
	event["object"] = strings.Replace(event["object"], "true", "false", 1)
	deliver(fakecasdoor.HookSecret, http.StatusOK)
	assertAccess(original.UserSession.Token, http.StatusUnauthorized)
	restored := login(&original.SenderID)
	if restored.SenderID != original.SenderID || restored.AccountID != original.AccountID {
		t.Fatal("reactivation did not preserve the original Sender")
	}

	event["name"] = "ca37b03d-6601-4148-a385-9692cf204221"
	event["action"] = "forbid-user"
	event["object"] = strings.Replace(event["object"], "false", "true", 1)
	deliver(fakecasdoor.HookSecret, http.StatusOK)
	assertAccess(restored.UserSession.Token, http.StatusOK)

	fake.StatusFault.Store("disabled")
	event["name"] = "9a34de46-67f2-4c3c-8f87-544d1f896007"
	deliver("incorrect-secret", http.StatusUnauthorized)
	event["organization"] = "other"
	deliver(fakecasdoor.HookSecret, http.StatusUnauthorized)
	event["organization"] = "buddylabs"
	event["object"] = `{"owner":"other","id":"` + fakecasdoor.Subject + `"}`
	deliver(fakecasdoor.HookSecret, http.StatusUnauthorized)
	event["object"] = `{"owner":"buddylabs","name":"reused-name","isForbidden":true}`
	deliver(fakecasdoor.HookSecret, http.StatusUnprocessableEntity)
	assertAccess(restored.UserSession.Token, http.StatusOK)
}

func assertHTTPStatus(t *testing.T, service *harness.Service, request *http.Request, want int) {
	t.Helper()
	response, err := service.Client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != want {
		t.Fatalf("%s %s returned %d, want %d", request.Method, request.URL.Path, response.StatusCode, want)
	}
}
