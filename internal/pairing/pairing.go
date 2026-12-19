// Package pairing owns Sender-to-Receiver associations and the restricted
// Pairing Sessions that authorize them.
package pairing

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/BuddyLabsCo/pin-glide-service/internal/identity"
)

// ReceiverLimit is how many distinct Receivers one Sender may associate with.
// Active associations and confirmed pending reservations share the limit.
const ReceiverLimit = 5

// SessionLifetime is the absolute lifetime of a Pairing Session and of the
// restricted B credential it returns. Nothing extends it.
const SessionLifetime = 5 * time.Minute

// Mode is the fixed purpose one Pairing Session was created for. A later
// request cannot switch it, so the mode also fixes which credentials may
// complete the session.
type Mode string

const (
	// ModeNewReceiver pairs a Windows Receiver that has no registration yet.
	ModeNewReceiver Mode = "new_receiver"
	// ModeAddSender attaches an existing Receiver to one more Sender.
	ModeAddSender Mode = "add_sender"
	// ModeRecoverReceiver replaces a lost Receiver credential.
	ModeRecoverReceiver Mode = "recover_receiver"
)

// SessionState is the adopted Pairing Session lifecycle. Expiry is a fact of
// the stored expiry time rather than a state a request has to write.
type SessionState string

const (
	// StateAwaitingAuthorization marks a session no Sender has claimed.
	StateAwaitingAuthorization SessionState = "awaiting_authorization"
	// StateAwaitingConfirmation marks a claimed session before both reports.
	StateAwaitingConfirmation SessionState = "awaiting_confirmation"
	// StateCredentialReady marks a session whose Receiver may redeem R.
	StateCredentialReady SessionState = "credential_ready"
	// StateCredentialIssued marks a session whose R was consumed once.
	StateCredentialIssued SessionState = "credential_issued"
	// StateCompleted marks a session that produced its credential.
	StateCompleted SessionState = "completed"
	// StateCanceled marks a session its participant canceled.
	StateCanceled SessionState = "canceled"
	// StateExpired marks a session past its absolute five-minute lifetime.
	StateExpired SessionState = "expired"
	// StateSuperseded marks a session a newer recovery replaced.
	StateSuperseded SessionState = "superseded"
)

// AssociationState is the lifecycle of one Sender-to-Receiver association. A
// pending row holds binding capacity until it activates; a canceled or expired
// reservation releases the slot instead.
type AssociationState string

const (
	// AssociationPending marks a reserved association awaiting confirmation.
	AssociationPending AssociationState = "pending"
	// AssociationActive marks an activated association; it counts against the
	// Sender's Receiver capacity.
	AssociationActive AssociationState = "active"
	// AssociationRemoved marks an association its owning Sender removed.
	AssociationRemoved AssociationState = "removed"
)

// RegistrationState is the lifecycle of one Receiver registration.
type RegistrationState string

const (
	// RegistrationPending marks a Receiver context no Sender has claimed yet.
	RegistrationPending RegistrationState = "pending"
	// RegistrationActive marks a Receiver owned by an Account.
	RegistrationActive RegistrationState = "active"
	// RegistrationRevoked marks a Receiver revocation permanently closed it.
	RegistrationRevoked RegistrationState = "revoked"
)

// Session is the durable state of one Pairing Session. It never carries a raw
// credential, client key or handshake byte.
type Session struct {
	ID                  string
	Mode                Mode
	ReceiverID          string
	AuthorizedSenderID  string
	PendingPairingID    string
	State               SessionState
	TokenDigest         string
	IssuanceOperationID string
	IssuanceAttempt     int
	IssuedGeneration    int64
	SenderConfirmedAt   *time.Time
	ReceiverConfirmedAt *time.Time
	CreatedAt           time.Time
	ExpiresAt           time.Time
}

// View is the published PairingSessionView. SenderID and PairingID are empty
// until a claim or an allocation gives them a value; a client must tolerate
// their absence.
type View struct {
	SessionID         string
	Mode              Mode
	ReceiverID        string
	State             SessionState
	ExpiresAt         time.Time
	SenderConfirmed   bool
	ReceiverConfirmed bool
	SenderID          string
	PairingID         string
}

// Association is one of a Sender's own active associations as the domain
// holds it: which Receiver the Pairing forwards to and the Sender's own alias.
// A pending reservation is not an association yet and appears only as its
// Pairing Session; the Receiver's presence is transport state and joins this
// shape at the HTTP boundary.
type Association struct {
	ReceiverID string
	PairingID  string
	Alias      string
}

// Expired reports whether the session is past its absolute lifetime. The
// stored state of an unclaimed session is not rewritten when it lapses.
func (s Session) Expired(now time.Time) bool {
	return !s.ExpiresAt.After(now)
}

// CreateRequest is one request for a restricted session. A recovery session is
// created anonymously, like a new-receiver one: the fresh owner approval and
// its identity-provider proof belong to the claim, which is the operation that
// acts on the target Receiver. Attaching one more Sender to an already
// credentialed Receiver is authorized by that Receiver's own current
// credential, which creation presents and which proves possession of it.
type CreateRequest struct {
	Mode       Mode
	ReceiverID string
	Token      string
}

// AuthorizeRequest is one Sender's claim of a session. Alias replaces the
// owning Sender's own label when it is non-empty; a recovery claim also
// carries fresh owner verification from one identity provider.
type AuthorizeRequest struct {
	SessionID            string
	SenderID             string
	ManagementCredential string
	Alias                string
	Proof                identity.Proof
}

// KeyConfirmation is one client's authenticated report that it saved the
// derived Pairing key and checked its peer's key confirmation. Receiver
// credential recovery instead reports which existing Pairing keys survived.
type KeyConfirmation string

const (
	// KeyConfirmed reports that the client saved the key and verified its peer.
	KeyConfirmed KeyConfirmation = "confirmed"
	// KeyNotAvailable reports that a client of a recovery no longer holds an
	// existing Pairing key. Only a recovery report may state it.
	KeyNotAvailable KeyConfirmation = "not_available"
)

// CompleteRequest is one participant's key-confirmation report. Exactly one
// credential source identifies the side: SenderID for the claiming Sender's
// management credential, Token for the Receiver side's restricted credential.
// A recovery report states which existing Pairing keys the reporting side still
// holds, and the Receiver side alone lists the Pairing IDs whose local keys
// survived; every other mode reports KeyConfirmed.
type CompleteRequest struct {
	SessionID          string
	SenderID           string
	Token              string
	KeyConfirmation    KeyConfirmation
	RetainedPairingIDs []string
}

// RedeemRequest is one Receiver-side redemption of the session's credential
// grant, ordered by the client's operation ID and attempt like the renewal
// protocol: attempt 0 is the original request and attempt 1 its one permitted
// retransmission.
type RedeemRequest struct {
	SessionID   string
	Token       string
	OperationID string
	Attempt     int
}

// IssuedCredential is one issued Receiver credential and the Receiver it
// belongs to. The raw value leaves the service only through the response that
// hands it to its holder.
type IssuedCredential struct {
	ReceiverID string
	Token      string
}

// ReceiverCredential is the Receiver that a presented credential authenticated,
// together with the issuance generation the credential still presented. The
// generation is what a live delivery connection belongs to: a later recovery
// supersedes it, and only the current generation authorizes presence.
type ReceiverCredential struct {
	ReceiverID string
	Generation int64
}

// Resolved is the result of presenting one restricted Pairing Session
// credential: the session it belongs to and the side that credential
// authorizes.
type Resolved struct {
	Session Session
	Side    Side
}

// Side is the participant a credential authenticates on a Pairing Session.
type Side string

const (
	// SideSender is the Sender that claimed the session, authenticated by M.
	SideSender Side = "sender"
	// SideReceiver is the Receiver side, authenticated by the restricted B.
	SideReceiver Side = "receiver"
)

// Other returns the participant a relayed frame is addressed to.
func (s Side) Other() Side {
	if s == SideSender {
		return SideReceiver
	}
	return SideSender
}

// Errors the pairing operations report. Callers distinguish outcomes by these
// typed causes; the HTTP surface maps them to stable business codes.
var (
	// ErrSessionNotFound marks an unknown session or one this caller is not a
	// participant of; the two are deliberately indistinguishable.
	ErrSessionNotFound = errors.New("pairing session not found")
	// ErrSessionExpired marks an authorized caller's session past its absolute
	// five-minute lifetime.
	ErrSessionExpired = errors.New("pairing session expired")
	// ErrSessionClosed marks a session that was canceled or superseded.
	ErrSessionClosed = errors.New("pairing session closed")
	// ErrSessionClaimed marks a session another Sender already claimed.
	ErrSessionClaimed = errors.New("pairing session claimed")
	// ErrReceiverLimitReached marks a Sender that is already associated with
	// the adopted number of distinct Receivers.
	ErrReceiverLimitReached = errors.New("receiver limit reached")
	// ErrInvalidMode marks a mode or target combination the request may not use.
	ErrInvalidMode = errors.New("pairing session mode is not usable for this request")
	// ErrReceiverNotOwned marks a Receiver that is not visible to this Sender.
	ErrReceiverNotOwned = errors.New("receiver not owned by this sender")
	// ErrSenderNotOwned marks a Sender registration that does not exist or that
	// the verifying Account does not own; the two are deliberately
	// indistinguishable, so a caller cannot confirm another Account's
	// registrations.
	ErrSenderNotOwned = errors.New("sender registration not owned by this account")
	// ErrSenderRevoked marks an owned registration that security revocation
	// permanently closed and that must never be restored.
	ErrSenderRevoked = errors.New("sender registration revoked")
	// ErrReceiverRevoked marks an owned Receiver registration that security
	// revocation permanently closed, for every Sender that shared it.
	ErrReceiverRevoked = errors.New("receiver registration revoked")
	// ErrAssociationNotFound marks a Pairing that is not this Sender's own
	// active association. An unknown, foreign, pending or already removed
	// Pairing is deliberately indistinguishable, so a caller cannot confirm
	// another Sender's or another Account's association.
	ErrAssociationNotFound = errors.New("pairing association not found")
	// ErrPairingNotReady marks a session that cannot perform the requested step
	// yet, for example because a participant has not reported key confirmation.
	ErrPairingNotReady = errors.New("pairing session not ready")
	// ErrModeForbidsCredentialIssue marks a restricted credential that may not
	// enter the Receiver credential issuance path.
	ErrModeForbidsCredentialIssue = errors.New("pairing session mode forbids credential issue")
	// ErrOperationSuperseded marks an issuance attempt equal to or lower than
	// the one already committed, or a competing operation. It neither issues a
	// credential nor changes issued state.
	ErrOperationSuperseded = errors.New("issuance operation superseded")
	// ErrAttemptUnsupported marks an issuance attempt outside the adopted 0/1
	// protocol.
	ErrAttemptUnsupported = errors.New("issuance attempt unsupported")
	// ErrIssuanceInvalid marks an issuance request without the operation
	// identifier the ordering guard needs.
	ErrIssuanceInvalid = errors.New("credential issuance request invalid")
	// ErrRetainedPairingsInvalid marks a retained-key report that is not the
	// Receiver side's own key inventory of the session's Receiver: reported by
	// the wrong side, outside recovery, in disagreement with its own key
	// report, or naming a Pairing that is not that Receiver's.
	ErrRetainedPairingsInvalid = errors.New("retained pairing keys invalid")
	// ErrFreshIdentityRequired marks a recovery request without fresh owner
	// verification.
	ErrFreshIdentityRequired = errors.New("fresh identity verification required")
	// ErrWeChatAuthorizationInvalid marks a recovery code the provider rejected.
	ErrWeChatAuthorizationInvalid = errors.New("wechat authorization invalid")
	// ErrQQAuthorizationInvalid marks a QQ recovery code the provider rejected.
	ErrQQAuthorizationInvalid = errors.New("qq authorization invalid")
	// ErrIdentityProvider marks a provider that could not answer.
	ErrIdentityProvider = errors.New("identity provider failed")
	// ErrCredentialMissing marks a subscription without a credential.
	ErrCredentialMissing = errors.New("pairing credential missing")
	// ErrCredentialInvalid marks a restricted credential that authorizes
	// nothing here.
	ErrCredentialInvalid = errors.New("pairing credential invalid")
	// ErrCredentialExpired marks a restricted credential past its lifetime,
	// which ends with its session.
	ErrCredentialExpired = errors.New("pairing credential expired")
	// ErrCredentialRevoked marks a management credential whose family or
	// registration a previous operation already revoked.
	ErrCredentialRevoked = errors.New("pairing credential revoked")
	// ErrStorageUnavailable marks a required database operation that failed.
	ErrStorageUnavailable = errors.New("storage unavailable")
)

// Provider verifies the fresh owner proof a recovery session requires through
// the shared identity service.
type Provider interface {
	VerifyIdentity(ctx context.Context, proof identity.Proof) (IdentityProof, error)
}

// Authenticator resolves one Sender credential. The identity service
// implements it, so the pairing domain reuses the credential rules of the
// family it authorizes instead of restating them.
type Authenticator interface {
	Authenticate(ctx context.Context, rawCredential string, scope string) (string, error)
	AuthenticateTx(ctx context.Context, tx *sql.Tx, rawCredential string, scope string) (string, error)
}

// DeliveryNotifier reports the committed effects the Receiver's live delivery
// connection has to follow: a removed association, so an online Receiver learns
// that a Sender withdrew forwarding authority without polling, and the end of
// the access a superseded credential generation held. The transport owns the
// message shape, and a Receiver that is not connected simply receives nothing.
type DeliveryNotifier interface {
	PairingRemoved(senderID, receiverID, pairingID string)
	// EndReceiverAccess ends the reserved and active delivery connections of
	// one Receiver after the domain committed the generation change or closure
	// they belonged to, which is what keeps a superseded credential from
	// sharing the connection its replacement now owns.
	EndReceiverAccess(receiverID string)
	// DeviceRevoked ends the reserved and active delivery connections of one
	// Receiver whose registration owner security revocation closed after the
	// domain committed it, telling each committed connection with the
	// device_revoked control before it closes with the policy meaning. The
	// control is best effort: a connection that can no longer carry it must
	// neither delay nor prevent the closure.
	DeviceRevoked(receiverID string)
}

// IdentityProof is one verified provider identity and the Account it belongs
// to.
type IdentityProof struct {
	AccountID string
}

// Live reports whether a session may still accept relay traffic or
// cancellation; both end when an activation commits the association.
func (s Session) Live(now time.Time) bool {
	if s.Expired(now) {
		return false
	}
	switch s.State {
	case StateAwaitingAuthorization, StateAwaitingConfirmation:
		return true
	default:
		return false
	}
}

// ClosesChannel reports whether the session's restricted channel must refuse
// an authenticated subscription. A canceled, superseded or completed session
// is closed for everyone; a session whose Pairing activated but whose
// credential grant is still outstanding keeps offering its channel, so either
// participant can reconnect for the current view.
func (s Session) ClosesChannel(now time.Time) bool {
	if s.Expired(now) {
		return true
	}
	switch s.State {
	case StateCompleted, StateCanceled, StateSuperseded:
		return true
	default:
		return false
	}
}

// TerminalError maps a session that cannot continue to the business outcome
// its caller must report, or nil while the session may still proceed.
func (s Session) TerminalError(now time.Time) error {
	if s.Expired(now) {
		return ErrSessionExpired
	}
	switch s.State {
	case StateCanceled, StateSuperseded, StateCompleted, StateCredentialIssued, StateCredentialReady:
		return ErrSessionClosed
	default:
		return nil
	}
}

// View reduces a session to the published PairingSessionView. The reported
// state is expired once the absolute lifetime has passed, whatever progress
// the stored state still records.
func (s Session) View(now time.Time) View {
	state := s.State
	if s.Expired(now) {
		state = StateExpired
	}
	return View{
		SessionID:         s.ID,
		Mode:              s.Mode,
		ReceiverID:        s.ReceiverID,
		State:             state,
		ExpiresAt:         s.ExpiresAt,
		SenderConfirmed:   s.SenderConfirmedAt != nil,
		ReceiverConfirmed: s.ReceiverConfirmedAt != nil,
		SenderID:          s.AuthorizedSenderID,
		PairingID:         s.PendingPairingID,
	}
}
