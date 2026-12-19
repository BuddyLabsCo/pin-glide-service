//go:build integration

package model_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/BuddyLabsCo/pin-glide-service/internal/identity"
	"github.com/BuddyLabsCo/pin-glide-service/internal/model"
	"github.com/BuddyLabsCo/pin-glide-service/internal/protocol"
	"github.com/BuddyLabsCo/pin-glide-service/test/integration/harness"
	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

func TestModelCredentialsRequireCurrentPairedReceiver(t *testing.T) {
	e := start(t)
	e.configure(t, "llm-workspace", "qwen3.7-flash")
	expiry := time.Now().UTC().Add(5 * time.Minute).Truncate(time.Second)
	e.mint.Answer(model.Credential{APIKey: "synthetic-issued-key", ExpiresAt: expiry})

	sender := e.sender(t, "model-owner", "model-owner", "")
	receiver := e.pairReceiver(t, sender.UserSession.Token)

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	socket, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(e.baseURL, "http")+receiver.SessionPath+"/events",
		&websocket.DialOptions{
			HTTPHeader:   http.Header{"Authorization": {"Bearer " + receiver.PairingToken}},
			Subprotocols: []string{protocol.Subprotocol},
		})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = socket.CloseNow() }()
	var state protocol.PairingState
	if err := wsjson.Read(ctx, socket, &state); err != nil || state.Session.State != "credential_issued" {
		t.Fatalf("restricted Pairing channel initial state = %q, error = %v", state.Session.State, err)
	}

	response, payload, err := e.credentials(receiver.ReceiverToken)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusOK {
		t.Fatalf("paired Receiver returned HTTP %d, want 200", response.StatusCode)
	}
	if response.Header.Get("Cache-Control") != "no-store" {
		t.Error("credential response must not be cached")
	}
	var issued struct {
		Credential struct {
			APIKey    string    `json:"apiKey"`
			ExpiresAt time.Time `json:"expiresAt"`
		} `json:"credential"`
		Configuration struct {
			Provider string `json:"provider"`
			Region   string `json:"region"`
			BaseURL  string `json:"baseUrl"`
			Model    string `json:"model"`
		} `json:"configuration"`
	}
	if err := json.Unmarshal(payload, &issued); err != nil {
		t.Fatal("could not decode model credential response")
	}
	if issued.Credential.APIKey != "synthetic-issued-key" || !issued.Credential.ExpiresAt.Equal(expiry) {
		t.Error("response did not preserve the issued key and provider expiry")
	}
	config := issued.Configuration
	if config.Provider != "bailian" || config.Region != "cn-beijing" ||
		config.BaseURL != "https://llm-workspace.cn-beijing.maas.aliyuncs.com/compatible-mode/v1" ||
		config.Model != "qwen3.7-flash" {
		t.Errorf("unexpected configuration snapshot: %+v", config)
	}
	if requests := e.mint.Requests(); len(requests) != 1 || requests[0].WorkspaceID != "llm-workspace" {
		t.Fatalf("provider requests = %+v, want one for llm-workspace", requests)
	}

	if err := wsjson.Read(ctx, socket, &state); err != nil || state.Session.State != "completed" {
		t.Fatalf("restricted Pairing channel final state = %q, error = %v", state.Session.State, err)
	}
	if _, _, err := socket.Read(ctx); websocket.CloseStatus(err) != websocket.StatusPolicyViolation {
		t.Fatalf("restricted Pairing channel did not close with policy violation: %v", err)
	}

	payload = e.requestOK(t, http.MethodPost, receiver.SessionPath+"/receiver-token",
		fmt.Sprintf(`{"operationId":%q,"attempt":1}`, receiver.OperationID), receiver.PairingToken, http.StatusGone)
	var closed problem
	if err := json.Unmarshal(payload, &closed); err != nil || closed.Code != "pairing_session_closed" {
		t.Fatal("the used Receiver credential must close the Pairing Session")
	}
	e.requestOK(t, http.MethodPost, credentialsPath, "", receiver.ReceiverToken, http.StatusOK)

	e.requestOK(t, http.MethodDelete, "/v2/self/pairings/"+receiver.PairingID, "", sender.UserSession.Token, http.StatusNoContent)
	e.fails(t, receiver.ReceiverToken, http.StatusUnauthorized, "credential_invalid")
	if requests := e.mint.Requests(); len(requests) != 2 {
		t.Errorf("unpaired Receiver reached the provider: %d calls", len(requests))
	}
}

func TestModelCredentialsHTTPFailures(t *testing.T) {
	e := start(t)
	sender := e.sender(t, "model-owner", "model-owner", "")
	receiver := e.pairReceiver(t, sender.UserSession.Token)
	e.configure(t, "llm-workspace", "qwen3.7-flash")

	e.disable(t)
	e.fails(t, receiver.ReceiverToken, http.StatusServiceUnavailable, "model_configuration_unavailable")
	if len(e.mint.Requests()) != 0 {
		t.Fatal("disabled configuration reached the provider")
	}

	e.configure(t, "llm-workspace", "qwen3.7-flash")
	e.mint.Fail(fmt.Errorf("%w: upstream failure", model.ErrProvider))
	e.fails(t, receiver.ReceiverToken, http.StatusBadGateway, "model_provider_error")

	const rejectedKey = "synthetic-key-with-malformed-expiry"
	e.mint.Answer(model.Credential{
		APIKey: rejectedKey, ExpiresAt: time.Unix(time.Now().Add(time.Minute).UnixMilli(), 0).UTC(),
	})
	e.fails(t, receiver.ReceiverToken, http.StatusBadGateway, "model_provider_error", rejectedKey)
}

func TestModelCredentialsRetryAfterReceiverRegistrationLockTimeout(t *testing.T) {
	t.Setenv("PGOPTIONS", "-c lock_timeout=250ms")
	e := start(t)
	e.configure(t, "llm-workspace", "qwen3.7-flash")
	e.mint.Answer(model.Credential{APIKey: "synthetic-retry-key", ExpiresAt: time.Now().Add(5 * time.Minute)})
	sender := e.sender(t, "model-owner", "model-owner", "")
	receiver := e.pairReceiver(t, sender.UserSession.Token)

	tx, err := e.pool.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	var lockedID string
	if err := tx.QueryRowContext(t.Context(), `
SELECT id FROM pin_glide.identity_receiver_registrations WHERE id = $1 FOR UPDATE`, receiver.ReceiverID).Scan(&lockedID); err != nil {
		t.Fatal(err)
	}

	e.fails(t, receiver.ReceiverToken, http.StatusServiceUnavailable, "service_unavailable")
	if len(e.mint.Requests()) != 0 {
		t.Fatal("registration lock timeout reached the provider")
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}

	e.requestOK(t, http.MethodPost, credentialsPath, "", receiver.ReceiverToken, http.StatusOK)
	if len(e.mint.Requests()) != 1 {
		t.Fatal("retry with the same Receiver credential did not issue a key")
	}
}

func TestModelCredentialsWithholdKeyAfterReceiverRevocation(t *testing.T) {
	e := start(t)
	e.configure(t, "llm-workspace", "qwen3.7-flash")
	const withheldKey = "synthetic-withheld-model-key"
	e.mint.Answer(model.Credential{APIKey: withheldKey, ExpiresAt: time.Now().Add(5 * time.Minute)})
	sender := e.sender(t, "model-owner", "model-owner", "")
	receiver := e.pairReceiver(t, sender.UserSession.Token)

	var current pairedReceiver
	payload := e.requestOK(t, http.MethodPost, receiver.SessionPath+"/receiver-token",
		fmt.Sprintf(`{"operationId":%q,"attempt":1}`, receiver.OperationID), receiver.PairingToken, http.StatusOK)
	if err := json.Unmarshal(payload, &current); err != nil {
		t.Fatal(err)
	}
	e.fails(t, receiver.ReceiverToken, http.StatusUnauthorized, "credential_invalid")
	if len(e.mint.Requests()) != 0 {
		t.Fatal("superseded Receiver credential reached the provider")
	}

	arrived := e.mint.Hold()
	t.Cleanup(e.mint.Release)
	type result struct {
		response *http.Response
		payload  []byte
		err      error
	}
	outcome := make(chan result, 1)
	go func() {
		response, body, err := e.credentials(current.ReceiverToken)
		outcome <- result{response, body, err}
	}()
	select {
	case <-arrived:
	case <-time.After(10 * time.Second):
		t.Fatal("current Receiver credential did not reach the provider")
	}

	subject := harness.FixtureSubject(string(identity.ProviderWeChat), "wx-app", "model-owner")
	proof := harness.OwnerProof(t, e.service, e.casdoor, sender.UserSession.Token, receiver.ReceiverID, subject, nil)
	e.requestOK(t, http.MethodPost, "/v2/devices/"+receiver.ReceiverID+"/revoke",
		proof, sender.UserSession.Token, http.StatusNoContent)
	e.mint.Release()

	got := <-outcome
	if got.err != nil {
		t.Fatal(got.err)
	}
	var failure problem
	if got.response.StatusCode != http.StatusUnauthorized || json.Unmarshal(got.payload, &failure) != nil ||
		failure.Code != "credential_invalid" || strings.Contains(string(got.payload), withheldKey) {
		t.Fatalf("revoked request returned HTTP %d, want 401 credential_invalid without a key", got.response.StatusCode)
	}
	e.fails(t, current.ReceiverToken, http.StatusUnauthorized, "credential_invalid")
	if len(e.mint.Requests()) != 1 {
		t.Fatal("revoked Receiver credential reached the provider again")
	}
	if err := e.service.Stop(); err != nil {
		t.Fatal(err)
	}
	if e.count(t, `SELECT count(*) FROM pin_glide.service_diagnostics WHERE request_id = $1`, failure.RequestID) != 1 {
		t.Fatal("diagnostics did not record the revoked request")
	}
	for _, secret := range []string{withheldKey, current.ReceiverToken, receiver.ReceiverToken, sender.UserSession.Token} {
		if strings.Contains(e.logs.String(), secret) ||
			e.count(t, `SELECT count(*) FROM pin_glide.service_diagnostics AS event WHERE strpos(row_to_json(event)::text, $1) > 0`, secret) != 0 {
			t.Fatal("model response or authority leaked into diagnostics")
		}
	}
}

type pairedReceiver struct {
	ReceiverID    string `json:"receiverId"`
	ReceiverToken string `json:"receiverToken"`
	PairingID     string `json:"pairingId"`
	PairingToken  string
	SessionPath   string
	OperationID   string
}

func (e *environment) pairReceiver(t *testing.T, management string) pairedReceiver {
	t.Helper()
	const sessions = "/v2/pairing-sessions"
	var created struct {
		Session struct {
			SessionID string `json:"sessionId"`
		} `json:"session"`
		PairingToken string `json:"pairingToken"`
	}
	payload := e.requestOK(t, http.MethodPost, sessions, `{"mode":"new_receiver"}`, "", http.StatusCreated)
	if err := json.Unmarshal(payload, &created); err != nil {
		t.Fatal(err)
	}
	path := sessions + "/" + created.Session.SessionID
	e.fails(t, created.PairingToken, http.StatusUnauthorized, "credential_invalid")

	var claimed struct {
		PairingID string `json:"pairingId"`
	}
	payload = e.requestOK(t, http.MethodPost, path+"/authorize", `{}`, management, http.StatusOK)
	if err := json.Unmarshal(payload, &claimed); err != nil {
		t.Fatal(err)
	}
	e.requestOK(t, http.MethodPost, path+"/complete", `{"keyConfirmation":"confirmed"}`, management, http.StatusOK)
	e.requestOK(t, http.MethodPost, path+"/complete", `{"keyConfirmation":"confirmed"}`, created.PairingToken, http.StatusOK)

	receiver := pairedReceiver{
		PairingID: claimed.PairingID, PairingToken: created.PairingToken,
		SessionPath: path, OperationID: "issue-" + created.Session.SessionID,
	}
	payload = e.requestOK(t, http.MethodPost, path+"/receiver-token",
		fmt.Sprintf(`{"operationId":%q,"attempt":0}`, receiver.OperationID), created.PairingToken, http.StatusOK)
	if err := json.Unmarshal(payload, &receiver); err != nil {
		t.Fatal(err)
	}
	return receiver
}

func (e *environment) requestOK(t *testing.T, method, path, body, token string, status int) []byte {
	t.Helper()
	response, payload, err := e.request(method, path, body, token)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != status {
		t.Fatalf("%s %s returned HTTP %d, want %d", method, path, response.StatusCode, status)
	}
	return payload
}
