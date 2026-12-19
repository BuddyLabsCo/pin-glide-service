package identity

import (
	"context"
	"database/sql"
	"errors"

	"github.com/BuddyLabsCo/pin-glide-service/internal/db/jetgen/pin_glide/table"
)

func insertLoginContext(ctx context.Context, pool *sql.DB, challenge LoginChallenge) error {
	contexts := table.IdentityAuthContexts
	_, err := contexts.INSERT(contexts.ID, contexts.NonceDigest, contexts.Purpose, contexts.ExpiresAt).
		VALUES(challenge.ContextID, digest(challenge.Nonce), "login", challenge.ExpiresAt).
		ExecContext(ctx, pool)
	return err
}

func loginNonceDigest(ctx context.Context, db *sql.DB, id string) (string, error) {
	var nonceDigest string
	err := db.QueryRowContext(ctx, `
SELECT nonce_digest FROM pin_glide.identity_auth_contexts
WHERE id = $1 AND purpose = 'login' AND consumed_at IS NULL AND expires_at > clock_timestamp()`, id).Scan(&nonceDigest)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrCredentialInvalid
	}
	return nonceDigest, err
}

func consumeLoginContext(ctx context.Context, tx *sql.Tx, id, nonceDigest string) error {
	result, err := tx.ExecContext(ctx, `
UPDATE pin_glide.identity_auth_contexts SET consumed_at = clock_timestamp()
WHERE id = $1 AND nonce_digest = $2 AND purpose = 'login'
  AND consumed_at IS NULL AND expires_at > clock_timestamp()`, id, nonceDigest)
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err == nil && count != 1 {
		return ErrCredentialInvalid
	}
	return err
}
