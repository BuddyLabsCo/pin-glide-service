package identity

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

type ownerContext struct {
	accountID   string
	issuer      string
	subject     string
	nonceDigest string
	issuedAt    time.Time
}

func lockOwnerAccount(ctx context.Context, tx *sql.Tx, senderID string) (string, error) {
	var accountID string
	err := tx.QueryRowContext(ctx, `
SELECT a.id FROM pin_glide.identity_accounts a
JOIN pin_glide.identity_sender_registrations s ON s.account_id = a.id
WHERE s.id = $1 AND a.disabled_at IS NULL FOR NO KEY UPDATE OF a`, senderID).Scan(&accountID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrCredentialInvalid
	}
	return accountID, err
}

func insertOwnerContext(ctx context.Context, tx *sql.Tx, challenge LoginChallenge, issuedAt time.Time, accountID, senderID string, target OwnerTarget) error {
	_, err := tx.ExecContext(ctx, `
INSERT INTO pin_glide.identity_auth_contexts
    (id, nonce_digest, purpose, expires_at, account_id, sender_id, device_id, pairing_session_id, issued_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, NULLIF($8, ''), CASE WHEN $8 <> '' THEN $9::timestamptz END)`,
		challenge.ContextID, digest(challenge.Nonce), target.purpose(), challenge.ExpiresAt, accountID, senderID,
		target.DeviceID, target.SessionID, issuedAt)
	return err
}

func (target OwnerTarget) purpose() string {
	if target.SessionID != "" {
		return "recover_receiver"
	}
	return "revoke_device"
}

func readOwnerContext(ctx context.Context, db *sql.DB, contextID, senderID string, target OwnerTarget) (ownerContext, error) {
	var binding ownerContext
	var issuedAt sql.NullTime
	var expiresAt time.Time
	err := db.QueryRowContext(ctx, `
SELECT c.account_id, a.issuer, a.subject, c.nonce_digest, c.issued_at, c.expires_at
FROM pin_glide.identity_auth_contexts c
JOIN pin_glide.identity_accounts a ON a.id = c.account_id
JOIN pin_glide.identity_sender_registrations s ON s.id = c.sender_id AND s.account_id = a.id
WHERE c.id = $1 AND c.sender_id = $2 AND c.device_id = $3 AND c.purpose = $4
  AND c.pairing_session_id IS NOT DISTINCT FROM NULLIF($5, '')
  AND c.consumed_at IS NULL AND c.expires_at > clock_timestamp()
  AND a.disabled_at IS NULL AND a.issuer IS NOT NULL AND a.subject IS NOT NULL`,
		contextID, senderID, target.DeviceID, target.purpose(), target.SessionID).
		Scan(&binding.accountID, &binding.issuer, &binding.subject, &binding.nonceDigest, &issuedAt, &expiresAt)
	if errors.Is(err, sql.ErrNoRows) {
		return binding, ErrCredentialInvalid
	}
	if err == nil {
		binding.issuedAt = issuedAt.Time
		if !issuedAt.Valid {
			binding.issuedAt = expiresAt.Add(-loginContextLifetime)
		}
	}
	return binding, err
}

func consumeOwnerContext(ctx context.Context, tx *sql.Tx, contextID string, binding ownerContext, senderID string, target OwnerTarget) error {
	result, err := tx.ExecContext(ctx, `
UPDATE pin_glide.identity_auth_contexts SET consumed_at = clock_timestamp()
WHERE id = $1 AND account_id = $2 AND sender_id = $3 AND device_id = $4 AND nonce_digest = $5
  AND purpose = $6 AND pairing_session_id IS NOT DISTINCT FROM NULLIF($7, '')
  AND consumed_at IS NULL AND expires_at > clock_timestamp()`,
		contextID, binding.accountID, senderID, target.DeviceID, binding.nonceDigest, target.purpose(), target.SessionID)
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err == nil && count != 1 {
		return ErrCredentialInvalid
	}
	return err
}

func invalidateOwnerContexts(ctx context.Context, tx *sql.Tx, accountID string) error {
	_, err := tx.ExecContext(ctx, `
DELETE FROM pin_glide.identity_auth_contexts WHERE account_id = $1 AND consumed_at IS NULL`, accountID)
	return err
}

func invalidateSenderRecoveryContexts(ctx context.Context, tx *sql.Tx, senderID string) error {
	_, err := tx.ExecContext(ctx, `
DELETE FROM pin_glide.identity_auth_contexts
WHERE sender_id = $1 AND purpose = 'recover_receiver' AND consumed_at IS NULL`, senderID)
	return err
}
