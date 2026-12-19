//go:build integration

package casdoor_test

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/BuddyLabsCo/pin-glide-service/internal/api"
	httpidentity "github.com/BuddyLabsCo/pin-glide-service/internal/api/httpapi/identity"
	"github.com/BuddyLabsCo/pin-glide-service/internal/protocol"
	fakecasdoor "github.com/BuddyLabsCo/pin-glide-service/test/fakes/casdoor"
	"github.com/BuddyLabsCo/pin-glide-service/test/integration/harness"
	"github.com/coder/websocket"
)

func TestWebhookRetriesAndReconcilesCurrentStatus(t *testing.T) {
	postgres := harness.StartPostgres(t)
	postgres.ApplySchema(t, "pin_glide")
	fake := fakecasdoor.New(t)
	var deps api.Dependencies
	fake.Configure(t, &deps)
	service := harness.StartServiceWithDependencies(t, postgres.DSN, deps)
	event := webhookFixture(t)
	original := webhookLogin(t, service, fake, nil)
	pool, err := sql.Open("pgx", postgres.DSN)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = pool.Close() }()
	socket := connectWebhookReceiver(t, service, pool, original.AccountID)
	deliver := func(secret string, want int) {
		t.Helper()
		postWebhook(t, service, event, secret, want)
	}

	event["response"] = strings.Repeat("x", 1<<20)
	deliver(fakecasdoor.HookSecret, http.StatusRequestEntityTooLarge)
	event["response"] = strings.Repeat("x", 64<<10)
	fake.StatusFault.Store("timeout")
	deliver(fakecasdoor.HookSecret, http.StatusServiceUnavailable)
	assertWebhookAccess(t, service, original.UserSession.Token, http.StatusOK)

	fake.StatusFault.Store("disabled")
	deliver(fakecasdoor.HookSecret, http.StatusOK)
	assertWebhookClose(t, socket)
	assertWebhookAccess(t, service, original.UserSession.Token, http.StatusUnauthorized)
	if err := service.Stop(); err != nil {
		t.Fatal(err)
	}
	service = harness.StartServiceWithDependencies(t, postgres.DSN, deps)
	fake.StatusFault.Store("unavailable")
	deliver(fakecasdoor.HookSecret, http.StatusOK)
	object := event["object"]
	for _, owner := range []string{`null`, `""`} {
		event["object"] = `{"owner":` + owner + `,"id":"` + fakecasdoor.Subject + `"}`
		deliver(fakecasdoor.HookSecret, http.StatusUnauthorized)
	}
	event["object"] = `{"owner":"other","id":123}`
	deliver(fakecasdoor.HookSecret, http.StatusUnauthorized)
	delete(event, "object")
	deliver(fakecasdoor.HookSecret, http.StatusOK)

	event["name"] = "5fca9744-724b-47fc-a3c7-e14ae11464d7"
	event["action"] = "unforbid-user"
	event["object"] = strings.Replace(object, "true", "false", 1)
	deliver(fakecasdoor.HookSecret, http.StatusServiceUnavailable)
	fake.StatusFault.Store("")
	deliver(fakecasdoor.HookSecret, http.StatusOK)
	var active bool
	if err := pool.QueryRowContext(t.Context(),
		"SELECT disabled_at IS NULL FROM pin_glide.identity_accounts WHERE id = $1", original.AccountID).Scan(&active); err != nil || !active {
		t.Fatalf("Account active before Sender login = %t, error = %v", active, err)
	}
	assertWebhookAccess(t, service, original.UserSession.Token, http.StatusUnauthorized)
	restored := webhookLogin(t, service, fake, &original.SenderID)
	if restored.SenderID != original.SenderID || restored.AccountID != original.AccountID {
		t.Fatal("reactivation did not preserve the original Sender")
	}

	event["name"] = "ca37b03d-6601-4148-a385-9692cf204221"
	event["action"] = "forbid-user"
	event["object"] = `{"id":"` + fakecasdoor.Subject + `","isForbidden":true}`
	deliver(fakecasdoor.HookSecret, http.StatusOK)
	assertWebhookAccess(t, service, restored.UserSession.Token, http.StatusOK)

	fake.StatusFault.Store("disabled")
	event["name"] = "9a34de46-67f2-4c3c-8f87-544d1f896007"
	deliver("incorrect-secret", http.StatusUnauthorized)
	event["organization"] = "other"
	deliver(fakecasdoor.HookSecret, http.StatusUnauthorized)
	event["organization"] = "buddylabs"
	event["object"] = `{"owner":"other","id":"` + fakecasdoor.Subject + `"}`
	deliver(fakecasdoor.HookSecret, http.StatusUnauthorized)
	for _, owner := range []string{`null`, `""`} {
		event["object"] = `{"owner":` + owner + `,"id":"` + fakecasdoor.Subject + `"}`
		deliver(fakecasdoor.HookSecret, http.StatusUnauthorized)
	}
	event["object"] = `{"owner":"buddylabs","name":"reused-name","isForbidden":true}`
	deliver(fakecasdoor.HookSecret, http.StatusUnprocessableEntity)
	assertWebhookAccess(t, service, restored.UserSession.Token, http.StatusOK)
}

func webhookFixture(t *testing.T) map[string]string {
	t.Helper()
	fixture, err := os.ReadFile("../../fixtures/contract/http/casdoor_webhook_v2.json")
	if err != nil {
		t.Fatal(err)
	}
	var event map[string]string
	if err := json.Unmarshal(fixture, &event); err != nil {
		t.Fatal(err)
	}

	return event
}

func TestWebhookRejectsAmbiguousIdentityAndAcceptsCorrection(t *testing.T) {
	postgres := harness.StartPostgres(t)
	postgres.ApplySchema(t, "pin_glide")
	fake := fakecasdoor.New(t)
	var deps api.Dependencies
	fake.Configure(t, &deps)
	service := harness.StartServiceWithDependencies(t, postgres.DSN, deps)
	sender := webhookLogin(t, service, fake, nil)
	event := webhookFixture(t)
	fake.StatusFault.Store("disabled")

	object := event["object"]
	for _, test := range []struct {
		fields string
		status int
	}{
		{`"id":"5fca9744-724b-47fc-a3c7-e14ae11464d7","id":"` + fakecasdoor.Subject + `","owner":"buddylabs"`, http.StatusUnprocessableEntity},
		{`"id":"` + fakecasdoor.Subject + `","owner":"other","OWNER":"buddylabs"`, http.StatusUnauthorized},
		{`"id":"` + fakecasdoor.Subject + `","id":"5fca9744-724b-47fc-a3c7-e14ae11464d7","owner":"other"`, http.StatusUnauthorized},
	} {
		event["object"] = "{" + test.fields + "}"
		postWebhook(t, service, event, fakecasdoor.HookSecret, test.status)
		assertWebhookAccess(t, service, sender.UserSession.Token, http.StatusOK)
	}
	event["object"] = object
	payload, err := json.Marshal(event)
	if err != nil {
		t.Fatal(err)
	}
	postWebhookJSON(t, service, `{"organization":"other",`+string(payload[1:]), fakecasdoor.HookSecret, http.StatusUnprocessableEntity)
	assertWebhookAccess(t, service, sender.UserSession.Token, http.StatusOK)

	postWebhook(t, service, event, fakecasdoor.HookSecret, http.StatusOK)
	assertWebhookAccess(t, service, sender.UserSession.Token, http.StatusUnauthorized)
	event["object"] = `{"id":"` + fakecasdoor.Subject + `","id":"5fca9744-724b-47fc-a3c7-e14ae11464d7","owner":"buddylabs"}`
	postWebhook(t, service, event, fakecasdoor.HookSecret, http.StatusOK)
	fake.StatusFault.Store("unavailable")
	postWebhook(t, service, event, fakecasdoor.HookSecret, http.StatusOK)
}

func webhookLogin(t *testing.T, service *harness.Service, fake *fakecasdoor.Fake, senderID *string) httpidentity.CredentialBundle {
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

func assertWebhookAccess(t *testing.T, service *harness.Service, token string, want int) {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, service.BaseURL+"/v2/self/senders", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+token)
	assertHTTPStatus(t, service, request, want)
}

func postWebhook(t *testing.T, service *harness.Service, event map[string]string, secret string, want int) {
	t.Helper()
	payload, err := json.Marshal(event)
	if err != nil {
		t.Fatal(err)
	}
	postWebhookJSON(t, service, string(payload), secret, want)
}

func postWebhookJSON(t *testing.T, service *harness.Service, payload, secret string, want int) {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, service.BaseURL+"/v2/webhooks/casdoor", strings.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Casdoor-Webhook-Secret", secret)
	assertHTTPStatus(t, service, request, want)
}

func connectWebhookReceiver(t *testing.T, service *harness.Service, pool *sql.DB, accountID string) *websocket.Conn {
	t.Helper()
	const id, token = "webhook-receiver", "synthetic-webhook-receiver-credential"
	if _, err := pool.ExecContext(t.Context(), `
WITH receiver AS (
    INSERT INTO pin_glide.identity_receiver_registrations (id, account_id, state)
    VALUES ($1, $2, 'active') RETURNING id
)
INSERT INTO pin_glide.identity_receiver_credentials (receiver_id, generation, token_digest)
SELECT id, 1, $3 FROM receiver`, id, accountID, fmt.Sprintf("%x", sha256.Sum256([]byte(token)))); err != nil {
		t.Fatal(err)
	}
	return dialWebhookReceiver(t, service, token)
}

func dialWebhookReceiver(t *testing.T, service *harness.Service, token string) *websocket.Conn {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	socket, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(service.BaseURL, "http")+"/v2/receiver/events", &websocket.DialOptions{
		HTTPHeader:   http.Header{"Authorization": {"Bearer " + token}},
		Subprotocols: []string{"pin-glide.v2"},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = socket.CloseNow() })
	deadline := time.Now().Add(3 * time.Second)
	for !service.Presence.State("webhook-receiver").Online && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if !service.Presence.State("webhook-receiver").Online {
		t.Fatal("Receiver presence did not become online after upgrade")
	}
	return socket
}

func assertWebhookClose(t *testing.T, socket *websocket.Conn) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	if _, _, err := socket.Read(ctx); websocket.CloseStatus(err) != websocket.StatusPolicyViolation {
		t.Fatalf("Receiver did not receive policy close 1008: %v", err)
	}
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
