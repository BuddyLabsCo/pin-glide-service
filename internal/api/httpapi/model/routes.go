package model

import (
	"context"
	"net/http"

	domain "github.com/BuddyLabsCo/pin-glide-service/internal/model"
	"github.com/BuddyLabsCo/pin-glide-service/internal/observability"
	"github.com/BuddyLabsCo/pin-glide-service/internal/protocol"
	"github.com/danielgtaylor/huma/v2"
)

type credentialsResponse struct {
	Body protocol.ModelCredential
}

// Register installs the Receiver-only model credential operation.
func Register(api huma.API, service *domain.Service) {
	huma.Register(api, huma.Operation{
		OperationID: "PostModelCredentials",
		Tags:        []string{"model"},
		Method:      http.MethodPost,
		Path:        "/v2/model/credentials",
		Summary:     "Issue a temporary model credential",
		Description: "Requires current Receiver credential R and an active authorized Pairing. " +
			"Sender credentials M, U and F and Pairing Session credential B carry no model authority. " +
			"Service requests a 600-second key and rechecks access after Bailian responds. " +
			"The response includes the provider's actual expiry and the configuration used for issuance. " +
			"Previously issued keys can remain valid until provider expiry. " +
			"Credential refusals return 401 credential_missing, credential_invalid or credential_expired, or 409 device_registration_revoked for a permanently closed Sender. " +
			"Failures return 502 model_provider_error or 503 model_configuration_unavailable or service_unavailable.",
		Errors: []int{
			http.StatusUnauthorized,
			http.StatusConflict,
			http.StatusBadGateway,
			http.StatusServiceUnavailable,
		},
		Security: []map[string][]string{{"bearerAuth": {}}},
	}, func(ctx context.Context, _ *struct{}) (*credentialsResponse, error) {
		issued, err := service.Credentials(ctx, observability.CredentialFrom(ctx))
		if err != nil {
			return nil, err
		}
		return &credentialsResponse{Body: protocol.ModelCredential{
			Credential: protocol.ModelProviderKey{
				APIKey:    issued.Credential.APIKey,
				ExpiresAt: issued.Credential.ExpiresAt,
			},
			Configuration: protocol.ModelConfiguration{
				Provider: domain.ProviderBailian,
				Region:   domain.RegionBeijing,
				BaseURL:  domain.Endpoint(issued.Configuration.WorkspaceID, "/compatible-mode/v1"),
				Model:    issued.Configuration.Model,
			},
		}}, nil
	})
}
