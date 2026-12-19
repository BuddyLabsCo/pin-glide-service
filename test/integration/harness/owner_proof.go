package harness

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/BuddyLabsCo/pin-glide-service/internal/protocol"
	fakecasdoor "github.com/BuddyLabsCo/pin-glide-service/test/fakes/casdoor"
)

func OwnerChallenge(t *testing.T, service *Service, credential, deviceID string) protocol.LoginChallenge {
	t.Helper()
	return ownerChallenge(t, service, credential, map[string]string{"operation": "revoke_device", "deviceId": deviceID})
}

func RecoveryChallenge(t *testing.T, service *Service, credential, receiverID, sessionID string) protocol.LoginChallenge {
	t.Helper()
	return ownerChallenge(t, service, credential, map[string]string{
		"operation": "recover_receiver", "deviceId": receiverID, "pairingSessionId": sessionID,
	})
}

func ownerChallenge(t *testing.T, service *Service, credential string, fields map[string]string) protocol.LoginChallenge {
	t.Helper()
	body, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, service.BaseURL+"/v2/auth/owner/init", strings.NewReader(string(body)))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+credential)
	resp, err := service.Client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("owner challenge returned %d, cache control %q", resp.StatusCode, resp.Header.Get("Cache-Control"))
	}
	var challenge protocol.LoginChallenge
	if err := json.NewDecoder(resp.Body).Decode(&challenge); err != nil {
		t.Fatal(err)
	}
	return challenge
}

func OwnerProof(t *testing.T, service *Service, fake *fakecasdoor.Fake, credential, deviceID, subject string, overrides map[string]any) string {
	t.Helper()
	challenge := OwnerChallenge(t, service, credential, deviceID)
	return OwnerProofForChallenge(t, fake, challenge, subject, overrides)
}

func OwnerProofForChallenge(t *testing.T, fake *fakecasdoor.Fake, challenge protocol.LoginChallenge, subject string, overrides map[string]any) string {
	t.Helper()
	time.Sleep(time.Until(FirstOwnerAuthTime(challenge)))
	claims := map[string]any{"auth_time": time.Now().Unix()}
	for name, value := range overrides {
		claims[name] = value
	}
	body, err := json.Marshal(map[string]string{
		"contextId": challenge.ContextID,
		"idToken":   fake.IDToken(t, subject, challenge.Nonce, claims),
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

// FirstOwnerAuthTime is the first whole second after the challenge was issued.
func FirstOwnerAuthTime(challenge protocol.LoginChallenge) time.Time {
	return challenge.ExpiresAt.Add(-5 * time.Minute).Truncate(time.Second).Add(time.Second)
}
