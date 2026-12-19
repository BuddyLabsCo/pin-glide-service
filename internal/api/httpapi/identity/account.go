package identity

import (
	"context"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	domain "github.com/BuddyLabsCo/pin-glide-service/internal/identity"
	"github.com/BuddyLabsCo/pin-glide-service/internal/observability"
)

// AccountProfile is the authenticated Account's live Casdoor profile.
type AccountProfile struct {
	Subject           string  `json:"sub" doc:"Verified Casdoor subject UUID"`
	Name              *string `json:"name" doc:"Display name"`
	PreferredUsername *string `json:"preferred_username" doc:"Casdoor username"`
	Picture           *string `json:"picture" doc:"Profile picture URL"`
	Email             *string `json:"email" doc:"Email address"`
	EmailVerified     *bool   `json:"email_verified" doc:"Whether Casdoor has verified the email address"`
}

type accountOutput struct {
	Body AccountProfile
}

// RegisterOwnAccount installs the authenticated live profile endpoint.
func RegisterOwnAccount(api huma.API, service *domain.Service, verifier domain.LoginVerifier, disable domain.DisableAccount) {
	huma.Register(api, huma.Operation{
		OperationID: "GetSelfAccount",
		Tags:        []string{TagIdentity},
		Method:      http.MethodGet,
		Path:        "/v2/self/account",
		Summary:     "Read the authenticated device's own Account",
		Description: "Accepts a Sender M credential or an active current-generation Receiver R credential. Rejects U, F and restricted Pairing credentials before lookup. " +
			"Derives the verified subject from the credential and checks it live in the configured Casdoor Organization. Rechecks authority before returning the profile. " +
			"Unavailable optional fields are null. An inconclusive lookup returns 503. Confirmed inactivity revokes Account access. " +
			"Responses are never cached. Successful reads do not consume Receiver issuance grants or change Receiver Presence.\n\n" +
			"- **401** `credential_missing` for an absent credential, `credential_invalid` for an unusable credential or confirmed Account inactivity, or `credential_expired` for an expired credential.\n" +
			"- **409** `device_registration_revoked` for a permanently revoked Sender registration.\n" +
			"- **500** `internal_error` for an unexpected Service failure.\n" +
			"- **503** `service_unavailable` when lookup or storage is unavailable or Casdoor status is inconclusive.",
		Security: []map[string][]string{{"bearerAuth": {}}},
		Errors:   []int{http.StatusUnauthorized, http.StatusConflict, http.StatusServiceUnavailable},
	}, func(ctx context.Context, _ *struct{}) (*accountOutput, error) {
		profile, err := service.OwnAccount(ctx, observability.CredentialFrom(ctx), verifier, disable)
		if err != nil {
			return nil, err
		}
		return &accountOutput{Body: AccountProfile(profile)}, nil
	})
}
