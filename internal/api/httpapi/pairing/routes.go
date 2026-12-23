package pairing

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"time"

	"github.com/BuddyLabsCo/pin-glide-service/internal/identity"
	"github.com/BuddyLabsCo/pin-glide-service/internal/observability"
	domain "github.com/BuddyLabsCo/pin-glide-service/internal/pairing"
	"github.com/BuddyLabsCo/pin-glide-service/internal/protocol"
	"github.com/danielgtaylor/huma/v2"
)

// Handlers are the HTTP operations of the pairing domain.
type Handlers struct {
	Sessions      *domain.Service
	Owner         *identity.Service
	LoginVerifier identity.LoginVerifier
	// Senders resolves a Sender management credential, so /authorize can fix
	// the claiming Sender before the domain decides capacity.
	Senders SenderCredentials
	// Presence reports each Receiver's current published liveness, which the
	// Sender's own Receiver list states.
	Presence ReceiverPresence
}

// SenderCredentials resolves one Sender management credential.
type SenderCredentials interface {
	SenderOf(ctx context.Context, token string) (string, error)
}

// Register installs the Pairing Session and association operations.
func Register(api huma.API, handlers Handlers) {
	registerCreate(api, handlers)
	registerAuthorize(api, handlers)
	registerComplete(api, handlers)
	registerRedeem(api, handlers)
	registerCancel(api, handlers)
	registerAssociations(api, handlers)
	registerReceiverPairings(api, handlers)
}

// registerCreate installs POST /v2/pairing-sessions. The Receiver side creates
// the context and holds the restricted token; a new or recovering Receiver is
// anonymous, while attaching one more Sender to a credentialed Receiver is
// authorized by the credential that Receiver already holds.
func registerCreate(api huma.API, handlers Handlers) {
	huma.Register(api, huma.Operation{
		OperationID:   "PostPairingSessions",
		Tags:          []string{TagPairing},
		Method:        http.MethodPost,
		Path:          "/v2/pairing-sessions",
		DefaultStatus: http.StatusCreated,
		Summary:       "Create a restricted Pairing Session",
		Description: "Creates one mode-fixed session that lives five minutes and hands its restricted credential only to the Receiver-side peer. " +
			"new_receiver allocates a Receiver. add_sender attaches one more Sender to the Receiver named by receiverId and authenticates with that Receiver's own current credential in the Authorization header; presenting it proves possession and consumes any issuance grant still outstanding, and it authorizes no other Receiver. recover_receiver acts on an existing Receiver and takes no credential at creation. " +
			"The Sender that approves the session supplies its own authority when it claims the session. " +
			"Failures report 401 credential_missing or credential_invalid for add_sender, 404 resource_not_found for an unavailable Receiver, 422 validation_failed for a mode and target that do not match, or 503 service_unavailable.",
		Errors: []int{
			http.StatusUnauthorized,
			http.StatusNotFound,
			http.StatusUnprocessableEntity,
			http.StatusServiceUnavailable,
		},
		// One operation serves two entry authorities: new_receiver and
		// recover_receiver are anonymous, add_sender requires the Receiver's
		// own credential. The empty requirement publishes the anonymous
		// alternative, and the description states what each mode accepts.
		Security: []map[string][]string{{}, {"bearerAuth": {}}},
	}, func(ctx context.Context, input *createInput) (*createOutput, error) {
		session, token, err := handlers.Sessions.Create(ctx, domain.CreateRequest{
			Mode:       domain.Mode(input.Body.Mode),
			ReceiverID: input.Body.ReceiverID,
			Token:      bearerCredential(ctx),
		}, time.Now().UTC())
		if err != nil {
			return nil, err
		}

		output := &createOutput{}
		output.Body = CreatedSession{
			Session:               wireView(session, time.Now().UTC()),
			PairingToken:          token,
			PairingTokenExpiresAt: session.ExpiresAt,
		}
		return output, nil
	})
}

// registerAuthorize installs POST /v2/pairing-sessions/{id}/authorize. The
// first successful claim fixes the Sender. Recovery consumes a fresh owner proof.
func registerAuthorize(api huma.API, handlers Handlers) {
	huma.Register(api, huma.Operation{
		OperationID: "PostPairingSessionAuthorize",
		Tags:        []string{TagPairing},
		Method:      http.MethodPost,
		Path:        "/v2/pairing-sessions/{id}/authorize",
		Summary:     "Claim a Pairing Session for one Sender",
		Description: "Fixes the claiming Sender for a session and reserves binding capacity for a new distinct Receiver. " +
			"A repeated association claim by the same Sender returns the session. Another Sender receives 409 pairing_session_claimed. " +
			"For recover_receiver, first confirm that replacement interrupts this shared Receiver's delivery connection. Obtain an owner challenge bound to the Receiver and this Pairing Session, and submit its contextId and signed Casdoor idToken with fresh auth_time. The Service checks current Account status and consumes the proof and supersedes older grants atomically with the claim. Current Receiver access continues until redemption. HTTP 200 returns the Pairing Session without renewing Sender credentials or returning R. " +
			"Failures report 401 for unusable M or an invalid, expired, missing or reused recovery proof, 404 resource_not_found, 409 device_registration_revoked, receiver_limit_reached or pairing_session_claimed, 410 pairing_session_expired or pairing_session_closed, or 503 service_unavailable.",
		Errors: []int{
			http.StatusBadRequest,
			http.StatusUnauthorized,
			http.StatusNotFound,
			http.StatusConflict,
			http.StatusGone,
			http.StatusUnprocessableEntity,
			http.StatusServiceUnavailable,
		},
		Security: []map[string][]string{{"bearerAuth": {}}},
	}, func(ctx context.Context, input *authorizeInput) (*sessionOutput, error) {
		senderID, err := senderOf(ctx, handlers)
		if err != nil {
			return nil, err
		}
		request := domain.AuthorizeRequest{
			SessionID:            input.ID,
			SenderID:             senderID,
			ManagementCredential: bearerCredential(ctx),
			Alias:                input.Body.Alias,
		}
		var session domain.Session
		if input.Body.ContextID == "" && input.Body.IDToken == "" {
			session, err = handlers.Sessions.Authorize(ctx, request, time.Now().UTC())
		} else {
			session, err = authorizeRecovery(ctx, handlers, request, input.Body)
		}
		if err != nil {
			return nil, err
		}

		output := &sessionOutput{}
		output.Body = wireView(session, time.Now().UTC())
		return output, nil
	})
}

func authorizeRecovery(ctx context.Context, handlers Handlers, request domain.AuthorizeRequest, proof AuthorizeRequest) (domain.Session, error) {
	if proof.ContextID == "" || proof.IDToken == "" {
		return domain.Session{}, identity.ErrCredentialInvalid
	}
	session, err := handlers.Sessions.SessionByID(ctx, request.SessionID)
	if err != nil {
		return domain.Session{}, err
	}
	if session.Mode != domain.ModeRecoverReceiver {
		return domain.Session{}, identity.ErrCredentialInvalid
	}

	target := identity.OwnerTarget{DeviceID: session.ReceiverID, SessionID: session.ID}
	var authorized domain.Session
	err = handlers.Owner.CompleteOwner(ctx, request.ManagementCredential, target, proof.ContextID, proof.IDToken,
		handlers.LoginVerifier, handlers.Sessions.DisableAccountTx,
		func(ctx context.Context, _, _ string, consume func(*sql.Tx) error) error {
			var err error
			authorized, err = handlers.Sessions.AuthorizeRecovery(ctx, request, target.DeviceID, consume)
			return err
		})
	return authorized, err
}

// registerComplete installs POST /v2/pairing-sessions/{id}/complete. Each
// participant reports with its own credential, and the service derives the
// reporting side from authentication rather than from a caller-supplied label.
func registerComplete(api huma.API, handlers Handlers) {
	huma.Register(api, huma.Operation{
		OperationID: "PostPairingSessionComplete",
		Tags:        []string{TagPairing},
		Method:      http.MethodPost,
		Path:        "/v2/pairing-sessions/{id}/complete",
		Summary:     "Report key confirmation for one Pairing Session side",
		Description: "Records one participant's authenticated, mode-specific report. The claiming Sender reports with its management credential; the Receiver side reports with the session's restricted credential. A report states what its own holder did with the derived key; the service never sees or verifies that client key material, so the report is the side's own statement rather than proof, and a reported credential effect follows only the server-side checks below. Both reports atomically activate the session's reservation: a new_receiver session then becomes credential_ready, while an add_sender session completes without issuing a Receiver credential. Repeating a successful side's report is idempotent. " +
			"A re-pairing commits its own Pairing ID and retires only the confirming Sender's association that this session replaced, and only while that association is still current; any other outcome fails with 409 operation_superseded and preserves the association that is current. " +
			"A recover_receiver session instead reconciles the Pairing keys that survived. The approving Sender confirms the key of its own association or reports not_available for the one it lost; the Receiver side reports the retainedPairingIds whose local keys it still holds. An association survives only if the Receiver reports its Pairing ID as retained and its Sender did not report not_available; a Sender reporting not_available also loses its unfinished work with that Receiver, and the Receiver's unfinished reservations for Pairing IDs it no longer holds a key for are canceled. A lost key therefore needs a separate pairing and a reinstalled Receiver needs a new registration. The session reaches credential_ready once both sides have reported, creates no Pairing and reserves no binding capacity. Only this mode accepts not_available and retainedPairingIds, and only its Receiver side reports the retained set. " +
			"Failures report 401 for an unusable credential, 404 resource_not_found, 409 device_registration_revoked, pairing_not_ready or operation_superseded, 410 pairing_session_expired or pairing_session_closed, 422 validation_failed for a report that does not match the session's mode or the reporting side, or 503 service_unavailable.",
		Errors: []int{
			http.StatusUnauthorized,
			http.StatusNotFound,
			http.StatusConflict,
			http.StatusGone,
			http.StatusUnprocessableEntity,
			http.StatusServiceUnavailable,
		},
		Security: []map[string][]string{{"bearerAuth": {}}},
	}, func(ctx context.Context, input *completeInput) (*sessionOutput, error) {
		senderID, token, err := participantOf(ctx, handlers)
		if err != nil {
			return nil, err
		}
		session, err := handlers.Sessions.Complete(ctx, domain.CompleteRequest{
			SessionID:          input.ID,
			SenderID:           senderID,
			Token:              token,
			KeyConfirmation:    domain.KeyConfirmation(input.Body.KeyConfirmation),
			RetainedPairingIDs: input.Body.RetainedPairingIDs,
		})
		if err != nil {
			return nil, err
		}

		output := &sessionOutput{}
		output.Body = wireView(session, time.Now().UTC())
		return output, nil
	})
}

// registerRedeem installs POST /v2/pairing-sessions/{id}/receiver-token. Only
// the Receiver-side restricted credential may redeem, and only a session whose
// mode issues credentials.
func registerRedeem(api huma.API, handlers Handlers) {
	huma.Register(api, huma.Operation{
		OperationID: "PostPairingSessionReceiverToken",
		Tags:        []string{TagPairing},
		Method:      http.MethodPost,
		Path:        "/v2/pairing-sessions/{id}/receiver-token",
		Summary:     "Redeem the Pairing Session's Receiver credential",
		Description: "Redeems one session's credential grant for the Receiver side and returns the long-lived Receiver credential to that holder only, as a no-store response. The session's one issuance operation orders the request by operationId and attempt: an equal or lower attempt and any competing operation are superseded, while the one higher attempt may replace a credential no one has proved possession of yet, so a lost response costs at most one retransmission. Once the credential proves possession, redemption can no longer rotate it. An add_sender session returns mode_forbids_credential_issue without touching credentials. The credential is stored as a digest only and never reaches the Sender, the QR or a session view. " +
			"Redeeming a recover_receiver session replaces the credential of that shared Receiver for every Sender: it revokes the credential it replaces and ends that generation's reserved and active delivery connections before the replacement is handed out, so a delayed older issuance, an old redemption or a handshake already committing cannot revive the superseded access. " +
			"Failures report 401 for an unusable restricted credential, 409 operation_superseded, pairing_not_ready or mode_forbids_credential_issue, 410 pairing_session_closed, 422 validation_failed, or 503 service_unavailable.",
		Errors: []int{
			http.StatusUnauthorized,
			http.StatusConflict,
			http.StatusGone,
			http.StatusUnprocessableEntity,
			http.StatusServiceUnavailable,
		},
		Security: []map[string][]string{{"bearerAuth": {}}},
	}, func(ctx context.Context, input *redeemInput) (*redeemOutput, error) {
		token := bearerCredential(ctx)
		if token == "" {
			return nil, domain.ErrCredentialMissing
		}
		issued, err := handlers.Sessions.Redeem(ctx, domain.RedeemRequest{
			SessionID:   input.ID,
			Token:       token,
			OperationID: input.Body.OperationID,
			Attempt:     input.Body.Attempt,
		}, time.Now().UTC())
		if err != nil {
			return nil, err
		}

		output := &redeemOutput{}
		output.Body = IssuedReceiverToken{ReceiverID: issued.ReceiverID, ReceiverToken: issued.Token}
		return output, nil
	})
}

// registerCancel installs DELETE /v2/pairing-sessions/{id}. Cancellation
// releases the reservation only while the session may still continue.
func registerCancel(api huma.API, handlers Handlers) {
	huma.Register(api, huma.Operation{
		OperationID: "DeletePairingSession",
		Tags:        []string{TagPairing},
		Method:      http.MethodDelete,
		Path:        "/v2/pairing-sessions/{id}",
		Summary:     "Cancel an unfinished Pairing Session",
		Description: "Cancels a session before activation and releases its reservation. " +
			"Both participants are told the session closed, and the restricted channel stops relaying: its next frame closes the connection. " +
			"An already activated association is not undone: the call reports 410 pairing_session_closed and ordinary Pairing removal applies. " +
			"Failures report 401 for an unusable credential, 404 resource_not_found, 409 device_registration_revoked for a permanently closed Sender registration, 410 pairing_session_expired or pairing_session_closed, or 503 service_unavailable.",
		Errors: []int{
			http.StatusUnauthorized,
			http.StatusNotFound,
			http.StatusConflict,
			http.StatusGone,
			http.StatusServiceUnavailable,
		},
		Security: []map[string][]string{{"bearerAuth": {}}},
	}, func(ctx context.Context, input *cancelInput) (*struct{}, error) {
		senderID, token, err := participantOf(ctx, handlers)
		if err != nil {
			return nil, err
		}
		if err := handlers.Sessions.Cancel(ctx, input.ID, senderID, token, time.Now().UTC()); err != nil {
			return nil, err
		}
		return nil, nil
	})
}

// senderOf resolves the claiming Sender's management credential from the
// Authorization header of one claim.
func senderOf(ctx context.Context, handlers Handlers) (string, error) {
	token := bearerCredential(ctx)
	if token == "" {
		return "", domain.ErrCredentialMissing
	}
	return handlers.Senders.SenderOf(ctx, token)
}

// participantOf reports the participant one session operation authenticates.
// The owning Sender uses management authority; the Receiver side uses the
// session's restricted credential. A caller that presents neither usable
// source receives the credential outcome of the one it tried.
func participantOf(ctx context.Context, handlers Handlers) (string, string, error) {
	token := bearerCredential(ctx)
	if token == "" {
		return "", "", domain.ErrCredentialMissing
	}
	if senderID, err := handlers.Senders.SenderOf(ctx, token); err == nil {
		return senderID, "", nil
	} else if !credentialOutcome(err) {
		return "", "", err
	}
	if _, err := handlers.Sessions.Resolve(ctx, token, time.Now().UTC()); err != nil {
		return "", "", err
	}
	return "", token, nil
}

// credentialOutcome reports whether an authentication failure is one of the
// credential outcomes that a different credential source may still resolve.
func credentialOutcome(err error) bool {
	for _, outcome := range []error{
		domain.ErrCredentialMissing,
		domain.ErrCredentialInvalid,
		domain.ErrCredentialExpired,
	} {
		if errors.Is(err, outcome) {
			return true
		}
	}
	return false
}

// bearerCredential returns the bearer credential of the current request.
func bearerCredential(ctx context.Context) string {
	return observability.CredentialFrom(ctx)
}

// wireView maps the domain view to the shared wire shape.
func wireView(session domain.Session, now time.Time) protocol.PairingSessionView {
	view := session.View(now)
	return protocol.PairingSessionView{
		SessionID:         view.SessionID,
		Mode:              string(view.Mode),
		ReceiverID:        view.ReceiverID,
		State:             string(view.State),
		ExpiresAt:         view.ExpiresAt,
		SenderConfirmed:   view.SenderConfirmed,
		ReceiverConfirmed: view.ReceiverConfirmed,
		SenderID:          view.SenderID,
		PairingID:         view.PairingID,
	}
}
