package pairing

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/BuddyLabsCo/pin-glide-service/internal/identity"
)

// SenderMutations is the credential half of a Sender credential change. Which
// Sender a credential authorizes and which credential rules a revocation
// replays belong to the identity domain, so the pairing domain asks for those
// two facts through this seam instead of restating them: the transaction that
// also removes the Sender's Pairings owns one commit across both.
type SenderMutations interface {
	OwnedDeviceIsSender(ctx context.Context, accountID, deviceID string) (bool, error)
	// SwitchAccount revokes one Sender's credential family inside this
	// transaction.
	SwitchAccount(ctx context.Context, tx *sql.Tx, senderID, managementCredential string, now time.Time) error
	// RevokeSender closes one Sender registration and revokes every credential
	// it holds inside this transaction.
	RevokeSender(ctx context.Context, tx *sql.Tx, senderID, ownerAccount string, now time.Time) error
}

// senderCleanUp is what one Sender credential change changed about that Sender's
// Pairings: the associations it removed and the live sessions it closed. The
// committing transaction publishes both once they are durable.
type senderCleanUp struct {
	Removed  []Association
	Sessions []string
}

// DeviceRevocation applies target-specific cleanup in the same transaction
// that rechecks the acting Sender and consumes the owner authorization.
func (s *Service) DeviceRevocation(ctx context.Context, senderID, accountID, deviceID string, consume func(*sql.Tx) error) error {
	if s.revocations == nil {
		return ErrStorageUnavailable
	}
	sender, err := s.revocations.OwnedDeviceIsSender(ctx, accountID, deviceID)
	if err != nil {
		return storageError(err)
	}
	now := time.Now().UTC()
	if sender {
		return s.senderTransaction(ctx, deviceID, now, func(ctx context.Context, tx *sql.Tx) error {
			if err := consume(tx); err != nil {
				return credentialOutcome(err)
			}
			return s.revocations.RevokeSender(ctx, tx, deviceID, accountID, now)
		})
	}
	return s.receiverDeviceRevocation(ctx, senderID, deviceID, accountID, now, consume)
}

// SwitchAccount ends one Sender's service access and removes that Sender's own
// associations in one commit, which is what an Account switch on an
// installation requires. Switching removes associations, so only management
// authority may do it. The registration stays active and every other Sender,
// Receiver credential and delivery connection survives; whatever local
// identity, keys and storage the switch also clears belongs to the client.
func (s *Service) SwitchAccount(ctx context.Context, managementCredential string, now time.Time) error {
	if managementCredential == "" {
		return ErrCredentialMissing
	}
	// The credential is read once to name the Sender whose transaction this is;
	// the transaction then re-reads it under its locks and decides with that.
	senderID, err := s.authenticator.Authenticate(ctx, managementCredential, string(identity.ScopeUserSession))
	if err != nil {
		return managementOutcome(err)
	}
	err = s.senderTransaction(ctx, senderID, now, func(ctx context.Context, tx *sql.Tx) error {
		return s.revocations.SwitchAccount(ctx, tx, senderID, managementCredential, now)
	})
	return err
}

// managementOutcome restates one management credential result. Switching an
// Account without presenting any credential reports the missing source rather
// than an invalid one; every other unusable value stays the credential outcome
// the identity domain reported.
func managementOutcome(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, identity.ErrCredentialMissing):
		return ErrCredentialMissing
	default:
		return credentialOutcome(err)
	}
}

// senderOutcome restates one identity outcome a Sender revocation reports. The
// registration this caller owns is already permanently closed, which the
// published contract reports as its own outcome rather than as an internal
// failure.
func senderOutcome(err error) error {
	if err == nil {
		return nil
	}
	switch {
	case errors.Is(err, identity.ErrSenderRevoked):
		return ErrSenderRevoked
	case errors.Is(err, identity.ErrSenderNotFound):
		return ErrSenderNotOwned
	case errors.Is(err, identity.ErrStorageUnavailable):
		return ErrStorageUnavailable
	default:
		return err
	}
}

// senderTransaction runs one Sender credential change together with the Pairing
// cleanup that belongs to it, and publishes what that one commit changed to
// each Receiver and session participant. A failure after the credential change
// rolls the whole change back; a process composed without a delivery notifier
// still commits the same change and only stops reporting it to Receivers.
func (s *Service) senderTransaction(ctx context.Context, senderID string, now time.Time, change func(ctx context.Context, tx *sql.Tx) error) error {
	cleanUp := senderCleanUp{}
	err := s.inTransaction(ctx, func(tx *sql.Tx) error {
		// Claims hold a shared Account lock. Wait for those claims before
		// collecting the Sender's grants.
		if err := lockSenderAccountForCleanup(ctx, tx, senderID); err != nil {
			return err
		}
		// Redemption and Receiver revocation lock the Receiver before its grants.
		receivers, err := senderGrantReceiverIDs(ctx, tx, senderID, now)
		if err != nil {
			return err
		}
		for _, receiver := range receivers {
			if err := lockReceiver(ctx, tx, receiver); err != nil {
				return err
			}
		}
		grants, err := lockSenderGrants(ctx, tx, senderID, now)
		if err != nil {
			return err
		}
		if err := lockSender(ctx, tx, senderID); err != nil {
			return err
		}
		if err := change(ctx, tx); err != nil {
			return err
		}
		cleanUp.Sessions, err = cancelReservations(ctx, tx, grants, now)
		if err != nil {
			return err
		}
		cleanUp.Removed, err = removeSenderAssociations(ctx, tx, senderID, now)
		return err
	})
	if err != nil {
		return err
	}

	// Only the committed change is published: a Receiver learns that a Pairing
	// was removed only once that removal is durable.
	if s.deliveryNotifier != nil {
		for _, removed := range cleanUp.Removed {
			s.deliveryNotifier.PairingRemoved(senderID, removed.ReceiverID, removed.PairingID)
		}
	}
	s.sessionsChanged(context.WithoutCancel(ctx), cleanUp.Sessions, now)
	return nil
}
