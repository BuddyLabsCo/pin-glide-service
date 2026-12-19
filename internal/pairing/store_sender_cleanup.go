package pairing

import (
	"context"
	"database/sql"
	"time"
)

func lockSenderAccountForCleanup(ctx context.Context, tx *sql.Tx, senderID string) error {
	// A missing Sender is classified by the credential mutation.
	_, err := tx.ExecContext(ctx, `
SELECT a.id
FROM pin_glide.identity_accounts a
JOIN pin_glide.identity_sender_registrations s ON s.account_id = a.id
WHERE s.id = $1 FOR NO KEY UPDATE OF a`, senderID)
	return err
}

const unfinishedSenderGrantsSQL = `
FROM pin_glide.pairing_sessions
WHERE authorized_sender_id = $1
  AND state IN ('awaiting_confirmation', 'credential_ready', 'credential_issued')
  AND expires_at > $2`

// Lock recovery sessions before the reservations their reports can cancel.
const senderGrantsSQL = `
SELECT id, COALESCE(pending_pairing_id, '')` + unfinishedSenderGrantsSQL + `
ORDER BY (mode = 'recover_receiver') DESC, id
FOR UPDATE`

// removeSenderAssociationsSQL removes every association one Sender still owns,
// active or reserved. Matching only that Sender is what keeps another Sender's
// association with the same Receiver out of this change. Rows another request
// already removed are not matched, so a concurrent ordinary removal of the
// same Pairing is reported once.
const removeSenderAssociationsSQL = `
UPDATE pin_glide.pairing_pairings
SET state = 'removed', removed_at = $2
WHERE sender_id = $1 AND state IN ('active', 'pending')
RETURNING id, receiver_id, alias`

func lockSenderGrants(ctx context.Context, tx *sql.Tx, senderID string, now time.Time) ([]lockedReservation, error) {
	rows, err := tx.QueryContext(ctx, senderGrantsSQL, senderID, now)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var reservations []lockedReservation
	for rows.Next() {
		var reservation lockedReservation
		if err := rows.Scan(&reservation.sessionID, &reservation.pairingID); err != nil {
			return nil, err
		}
		reservations = append(reservations, reservation)
	}
	return reservations, rows.Err()
}

func senderGrantReceiverIDs(ctx context.Context, tx *sql.Tx, senderID string, now time.Time) ([]string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT DISTINCT receiver_id`+unfinishedSenderGrantsSQL+` ORDER BY receiver_id`, senderID, now)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// removeSenderAssociations marks every association one Sender still holds
// removed and reports them as they were, which is the identity each Receiver's
// notification states.
func removeSenderAssociations(ctx context.Context, tx *sql.Tx, senderID string, now time.Time) ([]Association, error) {
	rows, err := tx.QueryContext(ctx, removeSenderAssociationsSQL, senderID, now)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var removed []Association
	for rows.Next() {
		var association Association
		if err := rows.Scan(&association.PairingID, &association.ReceiverID, &association.Alias); err != nil {
			return nil, err
		}
		removed = append(removed, association)
	}
	return removed, rows.Err()
}
