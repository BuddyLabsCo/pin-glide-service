package identity

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

type deviceRevocationContext struct {
	accountID   string
	issuer      string
	subject     string
	nonceDigest string
	expiresAt   time.Time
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

func insertDeviceRevocationContext(ctx context.Context, tx *sql.Tx, challenge LoginChallenge, accountID, senderID, deviceID string) error {
	_, err := tx.ExecContext(ctx, `
INSERT INTO pin_glide.identity_auth_contexts (id, nonce_digest, purpose, expires_at, account_id, sender_id, device_id)
VALUES ($1, $2, 'revoke_device', $3, $4, $5, $6)`,
		challenge.ContextID, digest(challenge.Nonce), challenge.ExpiresAt, accountID, senderID, deviceID)
	return err
}

func readDeviceRevocationContext(ctx context.Context, db *sql.DB, contextID, senderID, deviceID string) (deviceRevocationContext, error) {
	var binding deviceRevocationContext
	err := db.QueryRowContext(ctx, `
SELECT c.account_id, a.issuer, a.subject, c.nonce_digest, c.expires_at
FROM pin_glide.identity_auth_contexts c
JOIN pin_glide.identity_accounts a ON a.id = c.account_id
JOIN pin_glide.identity_sender_registrations s ON s.id = c.sender_id AND s.account_id = a.id
WHERE c.id = $1 AND c.sender_id = $2 AND c.device_id = $3 AND c.purpose = 'revoke_device'
  AND c.consumed_at IS NULL AND c.expires_at > clock_timestamp()
  AND a.disabled_at IS NULL AND a.issuer IS NOT NULL AND a.subject IS NOT NULL`,
		contextID, senderID, deviceID).Scan(&binding.accountID, &binding.issuer, &binding.subject, &binding.nonceDigest, &binding.expiresAt)
	if errors.Is(err, sql.ErrNoRows) {
		return binding, ErrCredentialInvalid
	}
	return binding, err
}

func consumeDeviceRevocationContext(ctx context.Context, tx *sql.Tx, contextID string, binding deviceRevocationContext, senderID, deviceID string) error {
	result, err := tx.ExecContext(ctx, `
UPDATE pin_glide.identity_auth_contexts SET consumed_at = clock_timestamp()
WHERE id = $1 AND account_id = $2 AND sender_id = $3 AND device_id = $4 AND nonce_digest = $5
  AND purpose = 'revoke_device' AND consumed_at IS NULL AND expires_at > clock_timestamp()`,
		contextID, binding.accountID, senderID, deviceID, binding.nonceDigest)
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
