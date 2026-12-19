package identity

import (
	"context"
	"errors"
	"log/slog"
	"net/http"

	domain "github.com/BuddyLabsCo/pin-glide-service/internal/identity"
	"github.com/BuddyLabsCo/pin-glide-service/internal/observability"
	"github.com/danielgtaylor/huma/v2"
)

type LoginCompleteRequest struct {
	ContextID  string  `json:"contextId" minLength:"1" maxLength:"128" doc:"Context ID issued by login initialization"`
	IDToken    string  `json:"idToken" minLength:"1" maxLength:"65536" doc:"Signed Casdoor ID token for the login context"`
	DeviceName string  `json:"deviceName" minLength:"1" doc:"Device name, trimmed and validated as 1 to 64 Unicode characters"`
	SenderID   *string `json:"senderId,omitempty" minLength:"1" maxLength:"128" doc:"Saved Sender ID. Omit to register a new installation."`
}

type loginCompleteInput struct {
	Body LoginCompleteRequest
}

// RegisterLoginComplete installs the public endpoint that exchanges a proof for M, U and F.
func RegisterLoginComplete(api huma.API, service *domain.Service, verifier domain.LoginVerifier, disable domain.DisableAccount, logger *slog.Logger) {
	huma.Register(api, huma.Operation{
		OperationID: "PostAuthLoginComplete",
		Tags:        []string{TagIdentity},
		Method:      http.MethodPost,
		Path:        "/v2/auth/login/complete",
		Summary:     "Complete Sender browser sign-in",
		Description: "Verifies a signed Casdoor ID token and confirms active status in the configured Organization. " +
			"Confirmed inactivity returns 401 credential_invalid and revokes all Account credentials and unfinished Pairing work. " +
			"Device Registrations and established Pairings are preserved. An inconclusive lookup returns 503 service_unavailable and preserves local authority. " +
			"Consumes the context and issues credentials atomically. Omit senderId to register a new Sender. " +
			"Restoring an owned active Sender saves the validated name, preserves Pairings and replaces the credential family. " +
			"An unknown or foreign Sender ID returns 404 resource_not_found. An owned, permanently closed Sender returns 409 device_registration_revoked. " +
			"Start a new login if the response is lost. The response is never cacheable.",
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusNotFound, http.StatusConflict,
			http.StatusUnprocessableEntity, http.StatusServiceUnavailable},
		Security: []map[string][]string{},
	}, func(ctx context.Context, input *loginCompleteInput) (*loginOutput, error) {
		request := input.Body
		bundle, err := service.CompleteLogin(ctx, domain.LoginRequest{
			ContextID: request.ContextID, IDToken: request.IDToken, DeviceName: request.DeviceName, SenderID: request.SenderID,
		}, verifier, disable)
		if err != nil {
			if errors.Is(err, domain.ErrLoginIntegrationUnavailable) {
				logger.WarnContext(ctx, "casdoor login verification or status lookup unavailable",
					slog.String("request_id", observability.RequestIDFrom(ctx)))
			}
			return nil, err
		}
		return &loginOutput{Body: credentialBundle(bundle)}, nil
	})
}
