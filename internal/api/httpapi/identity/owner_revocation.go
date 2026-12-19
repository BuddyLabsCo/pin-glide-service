package identity

import (
	"context"
	"database/sql"
	"net/http"
	"time"

	domain "github.com/BuddyLabsCo/pin-glide-service/internal/identity"
	"github.com/BuddyLabsCo/pin-glide-service/internal/observability"
	"github.com/danielgtaylor/huma/v2"
)

type OwnerInitRequest struct {
	Operation        string `json:"operation" enum:"revoke_device,recover_receiver" doc:"Confirmed owner operation"`
	DeviceID         string `json:"deviceId" minLength:"1" maxLength:"128" doc:"Exact Sender or Receiver registration targeted by the operation"`
	PairingSessionID string `json:"pairingSessionId,omitempty" minLength:"1" maxLength:"128" doc:"Required for recover_receiver. The session must target deviceId."`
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

// RegisterOwner installs owner initialization and permanent device revocation.
func RegisterOwner(api huma.API, service *domain.Service, devices DeviceRevocation,
	discovery domain.LoginDiscovery, verifier domain.LoginVerifier, disable domain.DisableAccount,
	recoveryDeadline func(context.Context, *sql.Tx, string, domain.OwnerTarget) (time.Time, error),
) {
	huma.Register(api, huma.Operation{
		OperationID: "PostAuthOwnerInit",
		Tags:        []string{TagIdentity},
		Method:      http.MethodPost,
		Path:        "/v2/auth/owner/init",
		Summary:     "Start fresh Account-owner authentication",
		Description: "Confirm the operation and device before calling this endpoint with M. The Service issues a single-use, five-minute challenge bound to the Account, acting Sender, operation and exact device. For recover_receiver, also send pairingSessionId for the same Receiver. The context expires when that session ends if its deadline is earlier. " +
			"Check discovery and use new state, the returned nonce and S256 PKCE. Send prompt=login and max_age=0 for local password reauthentication. Validate the callback URI and state before exchanging the code. The response is never cacheable.\n\n" +
			"- **400** `invalid_request` for malformed JSON.\n" +
			"- **401** `credential_missing` for absent M, `credential_invalid` for an unknown, revoked or wrongly scoped credential, or `credential_expired` for expired M.\n" +
			"- **404** `resource_not_found` for an unavailable recovery target or a malformed identifier. Device revocation checks target ownership at completion.\n" +
			"- **409** `device_registration_revoked` if the acting Sender registration is permanently closed, or `pairing_session_claimed` if another Sender has claimed the recovery session.\n" +
			"- **410** `pairing_session_expired` if the recovery session has expired, or `pairing_session_closed` if it has closed.\n" +
			"- **422** `validation_failed` if the request does not match the schema.\n" +
			"- **500** `internal_error` for an unexpected Service failure.\n" +
			"- **503** `service_unavailable` if Casdoor configuration or storage is unavailable.\n\n" +
			"A failed request grants no owner authority.",
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusNotFound, http.StatusConflict,
			http.StatusGone, http.StatusUnprocessableEntity, http.StatusServiceUnavailable},
		Security: []map[string][]string{{"bearerAuth": {}}},
	}, func(ctx context.Context, input *ownerInitInput) (*loginInitOutput, error) {
		if (input.Body.Operation == "recover_receiver") != (input.Body.PairingSessionID != "") {
			return nil, huma.Error422UnprocessableEntity("pairingSessionId is required only for recover_receiver")
		}
		target := domain.OwnerTarget{DeviceID: input.Body.DeviceID, SessionID: input.Body.PairingSessionID}
		challenge, err := service.InitOwner(ctx, observability.CredentialFrom(ctx), target, discovery, recoveryDeadline)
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
		Description: "Requires M and a matching owner context. The signed Casdoor ID token must carry an auth_time strictly after challenge issuance. A whole-second timestamp in the issuance second cannot establish freshness. " +
			"The Service checks current Organization status and rechecks authority before committing proof consumption and revocation together. " +
			"A Sender loses its credential family, unfinished Pairing work and its own Pairings. The shared Receiver connection and other Senders' Pairings survive. The closed Sender registration cannot be restored. " +
			"A Receiver loses its credential, pending grants and every Pairing that forwards to it. Pending upgrades are refused and the active connection receives a best-effort device_revoked event before policy close 1008. " +
			"A successful response is an empty 204 without credential renewal. The response is never cacheable.\n\n" +
			"- **400** `invalid_request` for malformed JSON.\n" +
			"- **401** `credential_missing` for absent M, or `credential_expired` for expired M. `credential_invalid` covers unknown, revoked or wrongly scoped M and invalid proofs, including ordinary login contexts, mismatches, stale authentication, expired tokens or contexts, and replay. Confirmed Account inactivity also returns `credential_invalid`, revokes Account access and preserves registrations and established Pairings.\n" +
			"- **404** `resource_not_found` for an unknown or foreign target. Both cases have the same response.\n" +
			"- **409** `device_registration_revoked` if the acting Sender or the owned target is permanently closed.\n" +
			"- **422** `validation_failed` if the request does not match the schema.\n" +
			"- **500** `internal_error` for an unexpected Service failure.\n" +
			"- **503** `service_unavailable` if verification, the status lookup or storage is unavailable. Inconclusive status preserves local authority.\n\n" +
			"Rejections leave the target registration unchanged and do not consume the proof. Confirmed inactivity also invalidates outstanding owner contexts.",
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusNotFound, http.StatusConflict,
			http.StatusUnprocessableEntity, http.StatusServiceUnavailable},
		Security: []map[string][]string{{"bearerAuth": {}}},
	}, func(ctx context.Context, input *revokeDeviceInput) (*struct{}, error) {
		return nil, service.CompleteOwner(ctx, observability.CredentialFrom(ctx), domain.OwnerTarget{DeviceID: input.ID},
			input.Body.ContextID, input.Body.IDToken, verifier, disable,
			func(ctx context.Context, senderID, accountID string, consume func(*sql.Tx) error) error {
				return devices.DeviceRevocation(ctx, senderID, accountID, input.ID, consume)
			})
	})
}
