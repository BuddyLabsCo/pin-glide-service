package pairing

import (
	"context"
	"database/sql"
	"time"
)

// DisableAccountTx withdraws Receiver access and temporary Pairing grants
// while preserving Device Registrations and established Pairings.
func (s *Service) DisableAccountTx(ctx context.Context, tx *sql.Tx, accountID string, now time.Time) (func(), error) {
	receivers, err := accountReceiverIDs(ctx, tx, accountID)
	if err != nil {
		return nil, err
	}
	for _, id := range receivers {
		if err := lockReceiver(ctx, tx, id); err != nil {
			return nil, err
		}
		if err := revokeReceiverCredentials(ctx, tx, id, now); err != nil {
			return nil, err
		}
	}

	grants, err := lockAccountGrants(ctx, tx, accountID)
	if err != nil {
		return nil, err
	}
	canceled, err := cancelReservations(ctx, tx, grants, now)
	if err != nil {
		return nil, err
	}
	// Capture the terminal states before commit so closing the channels does
	// not depend on another database read after authority has been withdrawn.
	sessions := make([]Session, 0, len(canceled))
	for _, id := range canceled {
		session, err := sessionByID(ctx, tx, id)
		if err != nil {
			return nil, err
		}
		sessions = append(sessions, session)
	}
	return func() {
		if s.deliveryNotifier != nil {
			for _, id := range receivers {
				s.deliveryNotifier.EndReceiverAccess(id)
			}
		}
		for _, session := range sessions {
			s.sessionChanged(session, now)
		}
	}, nil
}
