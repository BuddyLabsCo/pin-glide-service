package casdoor

import (
	"bytes"
	"crypto/subtle"
	"encoding/json"
	"os"
	"strings"

	"github.com/BuddyLabsCo/pin-glide-service/internal/identity"
)

const WebhookSecretPath = "/run/secrets/casdoor_webhook_secret"

type WebhookSource struct {
	discovery  *Discovery
	secretPath string
}

func NewWebhookSource(discovery *Discovery, secretPath string) *WebhookSource {
	return &WebhookSource{discovery: discovery, secretPath: secretPath}
}

func (s *WebhookSource) Authenticate(header string) error {
	if s == nil || s.discovery.organization == "" {
		return identity.ErrLoginIntegrationUnavailable
	}
	if _, err := httpsURL(s.discovery.issuer); err != nil {
		return identity.ErrLoginIntegrationUnavailable
	}
	contents, err := os.ReadFile(s.secretPath)
	secret := strings.TrimSpace(string(contents))
	if err != nil || secret == "" {
		return identity.ErrLoginIntegrationUnavailable
	}
	if subtle.ConstantTimeCompare([]byte(header), []byte(secret)) != 1 {
		return identity.ErrCredentialInvalid
	}
	return nil
}

// Identify checks the audit record's Organization and the affected user's
// owner when present. An empty subject leaves the event unidentifiable.
func (s *WebhookSource) Identify(organization, object string) (issuer, subject string, err error) {
	if organization != s.discovery.organization {
		return "", "", identity.ErrCredentialInvalid
	}
	issuer = s.discovery.issuer
	if object == "" {
		return issuer, "", nil
	}
	var user struct {
		ID    json.RawMessage `json:"id"`
		Owner json.RawMessage `json:"owner"`
	}
	if json.Unmarshal([]byte(object), &user) != nil {
		return "", "", identity.ErrWebhookUnidentifiable
	}
	if AmbiguousWebhookFields([]byte(object), "owner") {
		return "", "", identity.ErrCredentialInvalid
	}
	if user.Owner != nil {
		var owner string
		if json.Unmarshal(user.Owner, &owner) != nil || owner != organization {
			return "", "", identity.ErrCredentialInvalid
		}
	}
	if AmbiguousWebhookFields([]byte(object), "id") {
		return issuer, "", nil
	}
	if json.Unmarshal(user.ID, &subject) != nil || !subjectUUID.MatchString(subject) {
		return issuer, "", nil
	}
	return issuer, strings.ToLower(subject), nil
}

// AmbiguousWebhookFields identifies repeated top-level fields in a JSON object
// that would otherwise be matched case-insensitively and overwritten.
func AmbiguousWebhookFields(data []byte, fields ...string) bool {
	decoder := json.NewDecoder(bytes.NewReader(data))
	if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
		return false
	}
	seen := make(map[string]bool, len(fields))
	for decoder.More() {
		key, err := decoder.Token()
		if err != nil {
			return false
		}
		for _, field := range fields {
			if name, ok := key.(string); ok && strings.EqualFold(name, field) {
				if seen[field] {
					return true
				}
				seen[field] = true
				break
			}
		}
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return false
		}
	}
	return false
}
