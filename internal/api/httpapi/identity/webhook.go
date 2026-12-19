package identity

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"reflect"

	"github.com/BuddyLabsCo/pin-glide-service/internal/adapters/casdoor"
	domain "github.com/BuddyLabsCo/pin-glide-service/internal/identity"
	"github.com/BuddyLabsCo/pin-glide-service/internal/observability"
	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
)

const webhookHeader = "X-Casdoor-Webhook-Secret"

type casdoorWebhookRecord struct {
	Name         string `json:"name,omitempty" doc:"Opaque Casdoor audit record identifier preserved across delivery retries"`
	Organization string `json:"organization" doc:"Organization of the Casdoor audit record"`
	Action       string `json:"action" enum:"forbid-user,unforbid-user,update-user,delete-user" doc:"Account lifecycle action"`
	Object       string `json:"object,omitempty" doc:"JSON-encoded user object carrying the stable UUID in id and the Organization in owner"`
	ambiguous    bool
}

func (record *casdoorWebhookRecord) UnmarshalJSON(data []byte) error {
	if casdoor.AmbiguousWebhookFields(data, "organization", "object", "name") {
		*record = casdoorWebhookRecord{ambiguous: true}
		return nil
	}
	type wireRecord casdoorWebhookRecord
	return json.Unmarshal(data, (*wireRecord)(record))
}

type casdoorWebhookInput struct {
	Body casdoorWebhookRecord
}

// RegisterCasdoorWebhook installs the authenticated lifecycle notification endpoint.
func RegisterCasdoorWebhook(api huma.API, service *domain.Service, source *casdoor.WebhookSource,
	verifier domain.LoginVerifier, disable domain.DisableAccount, logger *slog.Logger) {
	components := api.OpenAPI().Components
	components.SecuritySchemes["casdoorWebhookSecret"] = &huma.SecurityScheme{
		Type: "apiKey", In: "header", Name: webhookHeader,
		Description: "Independent shared secret configured for the Casdoor Webhook.",
	}
	ref := components.Schemas.Schema(reflect.TypeFor[casdoorWebhookRecord](), true, "")
	components.Schemas.SchemaFromRef(ref.Ref).AdditionalProperties = true
	huma.Register(api, huma.Operation{
		OperationID:   "PostCasdoorWebhook",
		Tags:          []string{TagIdentity},
		Method:        http.MethodPost,
		Path:          "/v2/webhooks/casdoor",
		Summary:       "Reconcile a Casdoor Account lifecycle notification",
		DefaultStatus: http.StatusOK,
		Description: "Authenticates the Casdoor source and Organization, then checks current status by stable UUID. " +
			"Confirmed inactivity revokes Account credentials, cancels unfinished Pairing work and closes affected WebSocket connections with 1008 policy_violation. " +
			"Returns an empty 200 after completing reconciliation or recognizing a completed delivery. " +
			"Invalid source credentials or Organization return 401 credential_invalid. " +
			"An unidentifiable new record returns 422 validation_failed for operator review. " +
			"An inconclusive lookup preserves local authority and returns 503 service_unavailable for automatic retry.",
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusRequestEntityTooLarge,
			http.StatusUnsupportedMediaType,
			http.StatusUnprocessableEntity, http.StatusServiceUnavailable},
		Security: []map[string][]string{{"casdoorWebhookSecret": {}}},
		Middlewares: huma.Middlewares{func(ctx huma.Context, next func(huma.Context)) {
			request, _ := humago.Unwrap(ctx)
			values := request.Header.Values(webhookHeader)
			if len(values) != 1 {
				_ = huma.WriteErr(api, ctx, http.StatusUnauthorized, "", domain.ErrCredentialInvalid)
				return
			}
			if err := source.Authenticate(values[0]); err != nil {
				_ = huma.WriteErr(api, ctx, http.StatusUnauthorized, "", err)
				return
			}
			next(ctx)
		}},
	}, func(ctx context.Context, input *casdoorWebhookInput) (*struct{}, error) {
		record := input.Body
		err := domain.ErrWebhookUnidentifiable
		if !record.ambiguous {
			var issuer, subject string
			issuer, subject, err = source.Identify(record.Organization, record.Object)
			if err == nil {
				err = service.ReconcileWebhook(ctx, issuer, record.Organization, subject, record.Name, verifier, disable)
			}
		}
		if err != nil {
			switch {
			case errors.Is(err, domain.ErrWebhookUnidentifiable):
				logger.WarnContext(ctx, "casdoor webhook has no usable subject or record identifier",
					slog.String("request_id", observability.RequestIDFrom(ctx)))
			case errors.Is(err, domain.ErrStorageUnavailable), errors.Is(err, domain.ErrLoginIntegrationUnavailable):
				logger.WarnContext(ctx, "casdoor webhook reconciliation unavailable",
					slog.String("request_id", observability.RequestIDFrom(ctx)))
			}
			return nil, err
		}
		return &struct{}{}, nil
	})
}
