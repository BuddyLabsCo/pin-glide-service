package identity

import (
	"context"
	"log/slog"
	"net/http"
	"reflect"
	"strings"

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
		MaxBodyBytes:  64 << 10,
		Description: "Authenticates the Casdoor source and Organization, then checks current status by stable UUID. " +
			"Returns 200 after committing reconciliation or recognizing a completed delivery. " +
			"An unidentifiable notification returns 422 for operator review. Inconclusive lookups return 503 for automatic retry.",
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusRequestEntityTooLarge,
			http.StatusUnsupportedMediaType, http.StatusUnprocessableEntity, http.StatusServiceUnavailable},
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
		issuer, subject, err := source.Identify(record.Organization, record.Object)
		if err != nil {
			return nil, err
		}
		if subject == "" || strings.TrimSpace(record.Name) == "" || len(record.Name) > 100 || strings.ContainsRune(record.Name, '\x00') {
			logger.WarnContext(ctx, "casdoor webhook has no usable subject or record identifier",
				slog.String("request_id", observability.RequestIDFrom(ctx)))
			return nil, domain.ErrWebhookUnidentifiable
		}
		if err := service.ReconcileWebhook(ctx, issuer, record.Organization, subject, record.Name, verifier, disable); err != nil {
			logger.WarnContext(ctx, "casdoor webhook reconciliation unavailable",
				slog.String("request_id", observability.RequestIDFrom(ctx)))
			return nil, err
		}
		return &struct{}{}, nil
	})
}
