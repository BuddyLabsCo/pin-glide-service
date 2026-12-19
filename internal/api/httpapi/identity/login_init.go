package identity

import (
	"context"
	"errors"
	"log/slog"
	"net/http"

	domain "github.com/BuddyLabsCo/pin-glide-service/internal/identity"
	"github.com/BuddyLabsCo/pin-glide-service/internal/observability"
	"github.com/BuddyLabsCo/pin-glide-service/internal/protocol"
	"github.com/danielgtaylor/huma/v2"
)

type loginInitOutput struct {
	Body protocol.LoginChallenge
}

// RegisterLoginInit installs the public entry point for Sender browser sign-in.
func RegisterLoginInit(api huma.API, service *domain.Service, discovery domain.LoginDiscovery, logger *slog.Logger) {
	huma.Register(api, huma.Operation{
		OperationID: "PostAuthLoginInit",
		Tags:        []string{TagIdentity},
		Method:      http.MethodPost,
		Path:        "/v2/auth/login/init",
		Summary:     "Start Sender browser sign-in",
		Description: "Issues a single-use, five-minute login context and the public OIDC configuration. " +
			"Sender checks discovery, uses state and S256 PKCE in the browser, validates its callback and exchanges the code without a client secret. " +
			"The response is never cacheable. Unavailable Casdoor metadata, signing keys or storage report 503 service_unavailable.",
		Errors:   []int{http.StatusServiceUnavailable},
		Security: []map[string][]string{},
	}, func(ctx context.Context, _ *struct{}) (*loginInitOutput, error) {
		challenge, err := service.InitLogin(ctx, discovery)
		if err != nil {
			if errors.Is(err, domain.ErrLoginIntegrationUnavailable) {
				logger.WarnContext(ctx, "casdoor login integration failed",
					slog.String("request_id", observability.RequestIDFrom(ctx)),
					slog.String("cause", err.Error()),
				)
			}
			return nil, err
		}
		return loginChallengeOutput(challenge), nil
	})
}

func loginChallengeOutput(challenge domain.LoginChallenge) *loginInitOutput {
	return &loginInitOutput{Body: protocol.LoginChallenge{
		ContextID: challenge.ContextID, Nonce: challenge.Nonce, ExpiresAt: challenge.ExpiresAt,
		Issuer: challenge.Issuer, ClientID: challenge.ClientID, DiscoveryURL: challenge.DiscoveryURL,
	}}
}
