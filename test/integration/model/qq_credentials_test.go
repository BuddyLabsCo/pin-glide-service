//go:build integration

package model_test

import (
	"encoding/json"
	"github.com/BuddyLabsCo/pin-glide-service/test/integration/harness"
	"net/http"
	"testing"
	"time"

	"github.com/BuddyLabsCo/pin-glide-service/internal/identity"
	"github.com/BuddyLabsCo/pin-glide-service/internal/model"
)

// qqSender logs in one installation through a QQ authorization code.
func (e *environment) qqSender(t *testing.T, _ string, openID string) senderBundle {
	t.Helper()
	var issued senderBundle
	harness.SignIn(t, e.service, e.casdoor, identity.Identity{Provider: identity.ProviderQQ, AppID: "qq-app", OpenID: openID}, nil, &issued)
	return issued
}

// A QQ uploader credential follows the same model-credential path as a WeChat
// uploader credential.
func TestManagementCredentialReceivesModelCredential(t *testing.T) {
	environment := start(t)
	environment.configure(t, "llm-qq", "qwen3.7-flash")
	sender := environment.qqSender(t, "code-model-qq", "openid-model-qq")

	expiry := time.Now().UTC().Add(20 * time.Minute).Truncate(time.Second)
	environment.mint.Answer(model.Credential{APIKey: "st-qq-key", ExpiresAt: expiry})
	response, payload, err := environment.credentials(sender.UserSession.Token)
	if err != nil {
		t.Fatalf("model credentials: %v", err)
	}
	if response.StatusCode != http.StatusOK {
		t.Fatalf("model credentials status = %d, want %d: %s", response.StatusCode, http.StatusOK, payload)
	}

	issued := modelCredential{}
	if err := json.Unmarshal(payload, &issued); err != nil {
		t.Fatalf("decode model credential: %v: %s", err, payload)
	}
	if issued.Credential.APIKey != "st-qq-key" || !issued.Credential.ExpiresAt.Equal(expiry) {
		t.Errorf("issued credential = %+v, want the provider key and expiry", issued.Credential)
	}
	if issued.Configuration.Inference.Model != "qwen3.7-flash" {
		t.Errorf("model = %q, want the enabled QQ account's configuration", issued.Configuration.Inference.Model)
	}
}
