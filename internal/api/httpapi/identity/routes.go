package identity

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"time"

	domain "github.com/BuddyLabsCo/pin-glide-service/internal/identity"
	"github.com/BuddyLabsCo/pin-glide-service/internal/observability"
	"github.com/danielgtaylor/huma/v2"
)

// TagIdentity groups the published identity operations.
const TagIdentity = "identity"

// Register installs the Sender authentication operations. A failed operation
// returns the domain's typed outcome; the shared HTTP error model maps it to
// the stable business code the published contract defines.
func Register(api huma.API, service *domain.Service, devices DeviceRevocation) {
	registerOwnAccount(api, service)
	registerRefresh(api, service)
	registerLogout(api, service, devices)
	registerListSenders(api, service)
}

// DeviceRevocation is the two identity operations that change a device
// registration rather than only its credentials: an Account switch, which the
// logout operation requests, and the Account owner's security revocation of one
// Sender or Receiver registration.
type DeviceRevocation interface {
	SwitchAccount(ctx context.Context, managementCredential string, now time.Time) error
	DeviceRevocation(ctx context.Context, senderID, accountID, deviceID string, consume func(*sql.Tx) error) error
}

// registerRefresh serves ordered renewal of one Sender's credential family.
// Its description states the client's adopted renewal contract, because that
// contract is what the published operation is built around, and states the
// retransmission window from its domain constant so the published contract
// cannot advertise a window the service does not enforce.
func registerRefresh(api huma.API, service *domain.Service) {
	huma.Register(api, huma.Operation{
		OperationID: "PostAuthRefresh",
		Tags:        []string{TagIdentity},
		Method:      http.MethodPost,
		Path:        "/v2/auth/refresh",
		Summary:     "Rotate the Sender credential bundle",
		Description: fmt.Sprintf("Rotates the Sender's userSession, uploader and refresh credentials through one operation ID and its attempt number. "+
			"Renewal uses local Service credentials and does not contact Casdoor. Each successful rotation extends F to seven days from issuance. "+
			"The client persists that operation ID with the current bundle before it sends it, keeps one single-flight renewal at a time, stores a returned bundle atomically in secure storage, and discards a response that belongs to an inactive local login or logout generation. "+
			"Attempt 0 is the original request and attempt 1 its one permitted retransmission of an uncertain outcome; either can commit first, and the service never replays a lost response. "+
			"A recorded attempt equal to or higher than the submitted one reports 409 operation_superseded without issuing or revoking anything. "+
			"A higher attempt can recover a lost response within %g seconds and before the predecessor expires. Recovery requires that operation's predecessor and a successor that is still the family's current F. Recovery issues a fresh bundle and retires the first successor F. "+
			"A higher attempt that presents a credential no operation has consumed is not that operation's retransmission and reports 409 operation_mismatch without issuing or revoking anything. "+
			"Other unexpired reuses of a consumed predecessor report 401 refresh_reuse_detected and revoke only that Sender's family. A retired successor reports 401 credential_revoked. Unknown or expired tokens never revoke anything. "+
			"A retained credential identifying a permanently closed Sender registration reports 409 device_registration_revoked before credential expiry, scope or revocation; a revoked credential of an active registration still reports 401 credential_revoked. Existing userSession and uploader tokens keep their original expiry during ordinary rotation. Raw credentials appear only in this response, which is never cacheable.", domain.RefreshOverlap.Seconds()),
		Errors: []int{
			http.StatusBadRequest,
			http.StatusUnauthorized,
			http.StatusConflict,
			http.StatusUnprocessableEntity,
			http.StatusServiceUnavailable,
		},
		// The renewal credential is the authority of this operation, and it
		// travels in the body rather than in a header or URL.
		Security: []map[string][]string{},
	}, func(ctx context.Context, input *refreshInput) (*refreshOutput, error) {
		rotated, err := service.Refresh(ctx, domain.RefreshRequest{
			RefreshToken: input.Body.RefreshToken,
			OperationID:  input.Body.OperationID,
			Attempt:      input.Body.Attempt,
		})
		if err != nil {
			return nil, err
		}

		output := &refreshOutput{}
		output.Body = RefreshBundle{
			CredentialBundle: credentialBundle(rotated),
			OperationID:      input.Body.OperationID,
			Attempt:          input.Body.Attempt,
		}
		return output, nil
	})
}

// registerLogout serves the two ways one Sender ends its own service access:
// ordinary logout, which revokes its credential family and preserves its
// Pairings, and the Account switch, which also removes its own associations so
// the next Account cannot inherit them. Its description states what each mode
// leaves behind and the client's obligation not to claim a sign-out the service
// never confirmed.
func registerLogout(api huma.API, service *domain.Service, devices DeviceRevocation) {
	huma.Register(api, huma.Operation{
		OperationID: "PostAuthLogout",
		Tags:        []string{TagIdentity},
		Method:      http.MethodPost,
		Path:        "/v2/auth/logout",
		Summary:     "Revoke the Sender's service access",
		Description: "Revokes the current Sender's credential family, which is both access scopes and the renewal credential, without permanently closing its Device Registration; other installations and a family a fresh login replaced keep working. " +
			"Ordinary logout preserves the Sender's Pairings and the Casdoor browser session. With switch_account, the Service removes only this Sender's Pairings and cancels its unfinished Pairing Sessions and temporary credential grants in the same commit as credential revocation. Switching requires M. After a confirmed 204, clear the old identity and Pairing keys and start sign-in without the old senderId. " +
			"The Sender's own authority for this operation is exactly one source: its management or upload credential in the Authorization header, or its renewal credential in the refreshToken body field. " +
			"A current renewal credential authorizes logout after the access credentials expire. A consumed refresh credential returns 401 credential_revoked and leaves the family active. " +
			"A retained credential identifying a permanently closed Sender registration reports 409 device_registration_revoked in either mode, before credential expiry, scope or revocation. Ordinary logout rejects two sources with 422 validation_failed. An absent credential reports 401 credential_missing, an unknown or wrongly scoped one 401 credential_invalid, an expired one 401 credential_expired, and a credential revoked by an earlier logout or fresh login 401 credential_revoked. For switch_account, only the Authorization header supplies authority. An absent credential reports 401 credential_missing, an unknown, wrongly scoped or already replaced one 401 credential_invalid, and an expired one 401 credential_expired. " +
			"Ending this Sender's access never reaches back into work already admitted: a live delivery connection and a Delivery the service already accepted keep the authorization they were admitted with until they end, while every new request validates the current credentials again. " +
			"A request that never reached the service revokes nothing, and the client stops forwarding locally at once without claiming remote sign-out it did not receive. " +
			"This response carries no credential and is never cacheable.",
		Errors: []int{
			http.StatusBadRequest,
			http.StatusUnauthorized,
			http.StatusConflict,
			http.StatusUnprocessableEntity,
			http.StatusServiceUnavailable,
		},
		// This operation's credential travels in the Authorization header or in
		// the body, so the published operation states no bearer requirement.
		Security: []map[string][]string{},
	}, func(ctx context.Context, input *logoutInput) (*struct{}, error) {
		accessToken := observability.CredentialFrom(ctx)
		mode := ""
		if input.Body != nil {
			mode = input.Body.Mode
		}
		// Switching Accounts removes this Sender's own associations together
		// with its family, so it is not an ordinary logout that happens to
		// touch more: the two are separate operations behind one route.
		if mode == "switch_account" {
			if err := devices.SwitchAccount(ctx, accessToken, time.Now().UTC()); err != nil {
				return nil, err
			}
			return nil, nil
		}

		request := domain.LogoutRequest{AccessToken: accessToken}
		if input.Body != nil {
			request.RefreshToken = input.Body.RefreshToken
		}
		if err := service.Logout(ctx, request); err != nil {
			return nil, err
		}
		return nil, nil
	})
}
