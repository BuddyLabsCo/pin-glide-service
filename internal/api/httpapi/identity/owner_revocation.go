package identity

import (
	"context"
	"net/http"

	domain "github.com/BuddyLabsCo/pin-glide-service/internal/identity"
	"github.com/BuddyLabsCo/pin-glide-service/internal/observability"
	"github.com/danielgtaylor/huma/v2"
)

type OwnerInitRequest struct {
	Operation string `json:"operation" enum:"revoke_device" doc:"Confirmed owner operation"`
	DeviceID  string `json:"deviceId" minLength:"1" maxLength:"128" doc:"Exact Sender or Receiver registration to revoke"`
}

type ownerInitInput struct {
	Body OwnerInitRequest
}

type DeviceRevocationRequest struct {
	ContextID string `json:"contextId" minLength:"1" maxLength:"128" doc:"Bound owner context issued by owner initialization"`
	IDToken   string `json:"idToken" minLength:"1" maxLength:"65536" doc:"Signed Casdoor ID token with the owner nonce and fresh auth_time"`
}

type revokeDeviceInput struct {
	ID   string `path:"id" maxLength:"128" doc:"Sender or Receiver registration ID bound to the owner context"`
	Body DeviceRevocationRequest
}

// RegisterOwnerRevocation installs both phases of permanent device revocation.
func RegisterOwnerRevocation(api huma.API, service *domain.Service, devices DeviceRevocation,
	discovery domain.LoginDiscovery, verifier domain.LoginVerifier, disable domain.DisableAccount,
) {
	huma.Register(api, huma.Operation{
		OperationID: "PostAuthOwnerInit",
		Tags:        []string{TagIdentity},
		Method:      http.MethodPost,
		Path:        "/v2/auth/owner/init",
		Summary:     "Start fresh Account-owner authentication",
		Description: "Confirm the operation and device before calling this endpoint with M. The Service issues a single-use, five-minute challenge bound to the Account, acting Sender, operation and exact device. " +
			"Check discovery and use new state, the returned nonce and S256 PKCE. Send prompt=login and max_age=0 for local password reauthentication. Validate the callback URI and state before exchanging the code. The response is never cacheable.",
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusNotFound, http.StatusConflict,
			http.StatusUnprocessableEntity, http.StatusServiceUnavailable},
		Security: []map[string][]string{{"bearerAuth": {}}},
	}, func(ctx context.Context, input *ownerInitInput) (*loginInitOutput, error) {
		challenge, err := service.InitDeviceRevocation(ctx, observability.CredentialFrom(ctx), input.Body.DeviceID, discovery)
		if err != nil {
			return nil, err
		}
		return loginChallengeOutput(challenge), nil
	})

	huma.Register(api, huma.Operation{
		OperationID:   "PostDeviceRevoke",
		Tags:          []string{TagIdentity},
		Method:        http.MethodPost,
		Path:          "/v2/devices/{id}/revoke",
		Summary:       "Permanently revoke one owned Sender or Receiver registration",
		DefaultStatus: http.StatusNoContent,
		Description: "Requires M and a matching owner context. The signed Casdoor ID token must prove fresh authentication using auth_time. Ordinary login contexts, stale authentication, mismatched targets and replay are rejected. " +
			"The Service checks current Organization status and rechecks authority before committing proof consumption and revocation together. Confirmed Account inactivity revokes Account access and preserves registrations and established Pairings. Inconclusive status returns 503 and preserves local authority. " +
			"A Sender loses its credential family, unfinished Pairing work and its own Pairings. The shared Receiver connection and other Senders' Pairings survive. The closed Sender registration cannot be restored. " +
			"A Receiver loses its credential, pending grants and every Pairing that forwards to it. Pending upgrades are refused and the active connection receives a best-effort device_revoked event before policy close 1008. " +
			"A successful response is an empty 204 without credential renewal. The response is never cacheable.",
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusNotFound, http.StatusConflict,
			http.StatusUnprocessableEntity, http.StatusServiceUnavailable},
		Security: []map[string][]string{{"bearerAuth": {}}},
	}, func(ctx context.Context, input *revokeDeviceInput) (*struct{}, error) {
		return nil, service.CompleteDeviceRevocation(ctx, observability.CredentialFrom(ctx), input.ID,
			input.Body.ContextID, input.Body.IDToken, verifier, disable, devices.DeviceRevocation)
	})
}
