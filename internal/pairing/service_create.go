package pairing

import (
	"context"
	"database/sql"
	"time"
)

// creation is one created Pairing Session together with the restricted
// credential that opens it and the issuance grant its creation consumed, if
// any.
type creation struct {
	session       Session
	token         string
	consumedGrant Session
}

// Create opens one restricted session in the requested mode and returns it
// together with the raw B credential, which leaves the service only through
// this result and only to the Receiver side.
func (s *Service) Create(ctx context.Context, request CreateRequest, now time.Time) (Session, string, error) {
	now = now.Truncate(time.Microsecond)
	created := creation{}
	err := s.inTransaction(ctx, func(tx *sql.Tx) error {
		var err error
		created, err = s.create(ctx, tx, request, now)
		return err
	})
	if err != nil {
		return Session{}, "", err
	}
	if created.consumedGrant.ID != "" {
		// Presenting the Receiver's credential proved possession of it, so the
		// grant whose credential this was is now consumed.
		s.sessionChanged(created.consumedGrant, now)
	}
	s.sessionChanged(created.session, now)
	return created.session, created.token, nil
}

// create builds one session and its Receiver context inside the caller's
// transaction. The mode is fixed here, and no later request can switch it.
func (s *Service) create(ctx context.Context, tx *sql.Tx, request CreateRequest, now time.Time) (creation, error) {
	receiverID := request.ReceiverID
	// consumedGrant is the issuance grant the created session's own credential
	// presentation proved possession of, if one was still outstanding.
	consumedGrant := Session{}
	switch request.Mode {
	case ModeNewReceiver:
		if request.ReceiverID != "" {
			return creation{}, ErrInvalidMode
		}
		receiverID = newValue()
		if err := insertReceiverRegistration(ctx, tx, receiverID); err != nil {
			return creation{}, err
		}
	case ModeAddSender:
		if request.ReceiverID == "" {
			return creation{}, ErrInvalidMode
		}
		// An already credentialed Receiver authorizes its own pairing channel
		// with the credential it holds, which is the one it presents here.
		admitted, grant, err := admitReceiver(ctx, tx, request.Token, now)
		if err != nil {
			return creation{}, err
		}
		if admitted.ReceiverID != request.ReceiverID {
			// The credential authenticates one Receiver, so every other target
			// stays invisible to the caller that holds it.
			return creation{}, ErrReceiverNotOwned
		}
		consumedGrant = grant
	case ModeRecoverReceiver:
		if request.ReceiverID == "" {
			return creation{}, ErrInvalidMode
		}
		// Take the same Receiver lock as Account disablement so a recovery
		// commits before grant cancellation or sees the Account as inactive.
		if err := lockReceiver(ctx, tx, receiverID); err != nil {
			return creation{}, err
		}
		if _, err := claimedReceiverAccount(ctx, tx, receiverID); err != nil {
			return creation{}, err
		}
	default:
		return creation{}, ErrInvalidMode
	}

	info := sessionInfo{
		id:         newValue(),
		mode:       request.Mode,
		receiverID: receiverID,
		state:      StateAwaitingAuthorization,
		createdAt:  now,
		expiresAt:  now.Add(SessionLifetime),
	}
	token := newValue()
	info.tokenDigest = digest(token)
	if err := insertSession(ctx, tx, info); err != nil {
		return creation{}, err
	}
	return creation{session: info.session(), token: token, consumedGrant: consumedGrant}, nil
}
