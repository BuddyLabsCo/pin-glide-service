package protocol

import "time"

// ModelCredential combines one provider key with the configuration used to issue it.
type ModelCredential struct {
	Credential    ModelProviderKey   `json:"credential"`
	Configuration ModelConfiguration `json:"configuration"`
}

type ModelProviderKey struct {
	APIKey    string    `json:"apiKey"`
	ExpiresAt time.Time `json:"expiresAt"`
}

type ModelConfiguration struct {
	Provider string `json:"provider"`
	Region   string `json:"region"`
	BaseURL  string `json:"baseUrl"`
	Model    string `json:"model"`
}
