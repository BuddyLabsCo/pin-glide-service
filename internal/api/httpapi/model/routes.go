package model

import (
	"context"
	"net/http"

	"github.com/BuddyLabsCo/pin-glide-service/internal/identity"
	domain "github.com/BuddyLabsCo/pin-glide-service/internal/model"
	"github.com/BuddyLabsCo/pin-glide-service/internal/observability"
	"github.com/danielgtaylor/huma/v2"
)

// Register installs the model credential operation. A failed operation
// returns the domain's typed outcome; the shared HTTP error model maps it to
// the stable business code the published contract defines.
func Register(api huma.API, service *domain.Service) {
	huma.Register(api, huma.Operation{
		OperationID: "PostModelCredentials",
		Tags:        []string{"model"},
		Method:      http.MethodPost,
		Path:        "/v1/model/credentials",
		Summary:     "Check access to temporary model credentials",
		Description: "Model-key issuance is reserved for paired Receiver authorization. This release declines all requests before contacting Bailian. " +
			"Sender management, upload and refresh credentials carry no model authority. " +
			"An absent credential returns 401 credential_missing; a credential without model authority returns 401 credential_invalid. " +
			"An expired management credential returns 401 credential_expired and a permanently closed Sender registration returns 409 device_registration_revoked.",
		DefaultStatus: http.StatusUnauthorized,
		Errors: []int{
			http.StatusUnauthorized,
			http.StatusConflict,
			http.StatusServiceUnavailable,
		},
		Security: []map[string][]string{{"bearerAuth": {}}},
	}, func(ctx context.Context, _ *struct{}) (*struct{}, error) {
		if err := service.Authorize(ctx, observability.CredentialFrom(ctx)); err != nil {
			return nil, err
		}
		return nil, identity.ErrCredentialInvalid
	})
}
