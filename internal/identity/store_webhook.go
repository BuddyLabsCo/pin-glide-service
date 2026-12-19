package identity

import (
	"context"
	"database/sql"
	"time"

	"github.com/BuddyLabsCo/pin-glide-service/internal/db/jetgen/pin_glide/table"
	"github.com/go-jet/jet/v2/postgres"
)

func webhookCompleted(ctx context.Context, pool *sql.DB, digest string) (bool, error) {
	receipts := table.IdentityCasdoorWebhookReceipts
	var result struct{ Completed bool }
	err := postgres.SELECT(postgres.EXISTS(receipts.SELECT(receipts.RecordDigest).
		WHERE(receipts.RecordDigest.EQ(postgres.String(digest)))).AS("completed")).QueryContext(ctx, pool, &result)
	return result.Completed, err
}

func insertWebhookReceipt(ctx context.Context, tx *sql.Tx, digest string, now time.Time) (bool, error) {
	receipts := table.IdentityCasdoorWebhookReceipts
	result, err := receipts.INSERT(receipts.RecordDigest, receipts.CompletedAt).VALUES(digest, now).
		ON_CONFLICT(receipts.RecordDigest).DO_NOTHING().ExecContext(ctx, tx)
	if err != nil {
		return false, err
	}
	count, err := result.RowsAffected()
	return count == 1, err
}

// A conflicting insert waits for the original transaction to finish. A plain
// SELECT could miss a receipt while PostgreSQL is still processing COMMIT.
func (s *Service) confirmWebhookCommit(ctx context.Context, key, issuer, subject string) (completed, disabled bool, err error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	tx, err := s.pool.BeginTx(ctx, nil)
	if err != nil {
		return false, false, err
	}
	defer func() { _ = tx.Rollback() }()
	inserted, err := insertWebhookReceipt(ctx, tx, key, time.Now().UTC())
	if err != nil || !inserted {
		return !inserted, false, err
	}
	// Receipt retention can expire before reactivation takes the subject lock.
	err = tx.QueryRowContext(ctx, `
SELECT EXISTS (
    SELECT 1 FROM pin_glide.identity_accounts
    WHERE issuer = $1 AND subject = $2 AND disabled_at IS NOT NULL
)`, issuer, subject).Scan(&disabled)
	return false, disabled, err
}
