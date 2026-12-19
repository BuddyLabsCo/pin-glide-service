package identity

import (
	"context"
	"database/sql"

	"github.com/BuddyLabsCo/pin-glide-service/internal/db/jetgen/pin_glide/table"
)

func insertLoginContext(ctx context.Context, pool *sql.DB, challenge LoginChallenge) error {
	contexts := table.IdentityAuthContexts
	_, err := contexts.INSERT(contexts.ID, contexts.NonceDigest, contexts.Purpose, contexts.ExpiresAt).
		VALUES(challenge.ContextID, digest(challenge.Nonce), "login", challenge.ExpiresAt).
		ExecContext(ctx, pool)
	return err
}
