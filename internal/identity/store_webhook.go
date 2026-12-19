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
