package harness

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	httpidentity "github.com/BuddyLabsCo/pin-glide-service/internal/api/httpapi/identity"
	"github.com/BuddyLabsCo/pin-glide-service/internal/protocol"
	fakecasdoor "github.com/BuddyLabsCo/pin-glide-service/test/fakes/casdoor"
)

const LoginPath = "/v2/auth/login/complete"

func LoginChallenge(ctx context.Context, service *Service) (protocol.LoginChallenge, error) {
	var challenge protocol.LoginChallenge
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, service.BaseURL+"/v2/auth/login/init", nil)
	if err != nil {
		return challenge, err
	}
	resp, err := service.Client.Do(req)
	if err != nil {
		return challenge, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return challenge, fmt.Errorf("login init returned %d", resp.StatusCode)
	}
	err = json.NewDecoder(resp.Body).Decode(&challenge)
	return challenge, err
}

// FixtureSubject maps synthetic identities to stable, distinct UUIDs.
func FixtureSubject(label string) string {
	sum := sha256.Sum256([]byte(label))
	sum[6] = (sum[6] & 0x0f) | 0x40
	sum[8] = (sum[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", sum[:4], sum[4:6], sum[6:8], sum[8:10], sum[10:16])
}

func LoginBody(t *testing.T, service *Service, fake *fakecasdoor.Fake, subject, name string, senderID *string) string {
	t.Helper()
	challenge, err := LoginChallenge(t.Context(), service)
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(httpidentity.LoginCompleteRequest{
		ContextID: challenge.ContextID, IDToken: fake.IDToken(t, subject, challenge.Nonce, nil),
		DeviceName: name, SenderID: senderID,
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

func SignIn(t *testing.T, service *Service, fake *fakecasdoor.Fake, label string, senderID *string, target any) {
	t.Helper()
	subject := FixtureSubject(label)
	body := LoginBody(t, service, fake, subject, "Test Sender", senderID)
	resp, err := service.Client.Post(service.BaseURL+LoginPath, "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("sign-in returned %d", resp.StatusCode)
	}
	payload, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(payload, target); err != nil {
		t.Fatal(err)
	}
}
