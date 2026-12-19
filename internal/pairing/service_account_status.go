package pairing

import (
	"context"
	"database/sql"
	"time"
)

// DisableAccountTx withdraws Receiver access and temporary Pairing grants
// while preserving Device Registrations and established Pairings.
func (s *Service) DisableAccountTx(ctx context.Context, tx *sql.Tx, accountID string, now time.Time) (func(), error) {
	rows, err := tx.QueryContext(ctx, `
SELECT id FROM pin_glide.identity_receiver_registrations WHERE account_id = $1 ORDER BY id`, accountID)
	if err != nil {
		return nil, err
	}
	var receivers []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return nil, err
		}
		receivers = append(receivers, id)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for _, id := range receivers {
		if err := lockReceiver(ctx, tx, id); err != nil {
			return nil, err
		}
		if _, err := tx.ExecContext(ctx, revokeReceiverCredentialsSQL, id, now); err != nil {
			return nil, err
		}
	}

	rows, err = tx.QueryContext(ctx, `
SELECT id, COALESCE(pending_pairing_id, '') FROM pin_glide.pairing_sessions
WHERE (receiver_id IN (SELECT id FROM pin_glide.identity_receiver_registrations WHERE account_id = $1)
   OR authorized_sender_id IN (SELECT id FROM pin_glide.identity_sender_registrations WHERE account_id = $1))
  AND state IN ('awaiting_authorization', 'awaiting_confirmation', 'credential_ready', 'credential_issued')
ORDER BY id FOR UPDATE`, accountID)
	if err != nil {
		return nil, err
	}
	var grants []lockedReservation
	for rows.Next() {
		var grant lockedReservation
		if err := rows.Scan(&grant.sessionID, &grant.pairingID); err != nil {
			_ = rows.Close()
			return nil, err
		}
		grants = append(grants, grant)
	}
	if err := rows.Err(); err != nil {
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
