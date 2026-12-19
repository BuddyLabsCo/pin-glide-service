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
	return func() {
		if s.deliveryNotifier != nil {
			for _, id := range receivers {
				s.deliveryNotifier.EndReceiverAccess(id)
			}
		}
		s.sessionsChanged(context.WithoutCancel(ctx), canceled, now)
	}, nil
}
