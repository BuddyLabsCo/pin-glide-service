package protocol

import "time"

// LoginChallenge starts a Sender's browser sign-in.
type LoginChallenge struct {
	ContextID    string    `json:"contextId" doc:"Opaque identifier of the login context"`
	Nonce        string    `json:"nonce" doc:"Nonce to send in the OIDC authorization request"`
	ExpiresAt    time.Time `json:"expiresAt" doc:"Five-minute deadline for the context"`
	Issuer       string    `json:"issuer" format:"uri" doc:"Expected OIDC issuer"`
	ClientID     string    `json:"clientId" doc:"Shared public client ID for the pin-glide Application"`
	DiscoveryURL string    `json:"discoveryUrl" format:"uri" doc:"Casdoor Application OIDC discovery URL"`
}
