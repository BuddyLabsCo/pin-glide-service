package identity

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/BuddyLabsCo/pin-glide-service/internal/db/jetgen/pin_glide/enum"
	"github.com/BuddyLabsCo/pin-glide-service/internal/db/jetgen/pin_glide/model"
	"github.com/BuddyLabsCo/pin-glide-service/internal/db/jetgen/pin_glide/table"
	"github.com/go-jet/jet/v2/postgres"
	"github.com/go-jet/jet/v2/qrm"
)

func accountForSender(ctx context.Context, db qrm.Queryable, senderID string) (AccountProfile, error) {
	a, s := table.IdentityAccounts, table.IdentitySenderRegistrations
	return scanAccountProfile(ctx, db, a.SELECT(a.ID, a.Nickname, a.AvatarURL).
		FROM(a.INNER_JOIN(s, s.AccountID.EQ(a.ID))).
		WHERE(s.ID.EQ(postgres.String(senderID))))
}

func accountForReceiverCredential(ctx context.Context, db qrm.Queryable, tokenDigest string) (AccountProfile, error) {
	a, r, c := table.IdentityAccounts, table.IdentityReceiverRegistrations, table.IdentityReceiverCredentials
	newer := c.AS("newer")
	return scanAccountProfile(ctx, db, a.SELECT(a.ID, a.Nickname, a.AvatarURL).
		FROM(a.INNER_JOIN(r, r.AccountID.EQ(a.ID)).INNER_JOIN(c, c.ReceiverID.EQ(r.ID))).
		WHERE(c.TokenDigest.EQ(postgres.String(tokenDigest)).
			AND(c.RevokedAt.IS_NULL()).
			AND(r.State.EQ(enum.IdentityReceiverRegistrationState.Active)).
			AND(postgres.NOT(postgres.EXISTS(postgres.SELECT(newer.ID).FROM(newer).
				WHERE(newer.ReceiverID.EQ(c.ReceiverID).AND(newer.Generation.GT(c.Generation))))))))
}

func scanAccountProfile(ctx context.Context, db qrm.Queryable, statement postgres.SelectStatement) (AccountProfile, error) {
	var row model.IdentityAccounts
	err := statement.QueryContext(ctx, db, &row)
	if errors.Is(err, qrm.ErrNoRows) {
		return AccountProfile{}, ErrCredentialInvalid
	}
	return AccountProfile{AccountID: row.ID, Nickname: row.Nickname, AvatarURL: row.AvatarURL}, err
}

func markAccountDisabled(ctx context.Context, tx *sql.Tx, issuer, subject string, now time.Time) (string, error) {
	var accountID string
	err := tx.QueryRowContext(ctx, `
UPDATE pin_glide.identity_accounts SET disabled_at = COALESCE(disabled_at, $3)
WHERE issuer = $1 AND subject = $2
RETURNING id`, issuer, subject, now).Scan(&accountID)
	return accountID, err
}

func revokeAccountSenderCredentials(ctx context.Context, tx *sql.Tx, accountID string, now time.Time) error {
	// Lock before reading credentials so a refresh that commits while we wait is also revoked.
	if _, err := tx.ExecContext(ctx, `
SELECT id FROM pin_glide.identity_sender_registrations
WHERE account_id = $1 ORDER BY id FOR UPDATE`, accountID); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `
UPDATE pin_glide.identity_credentials SET revoked_at = $2
WHERE sender_id IN (SELECT id FROM pin_glide.identity_sender_registrations WHERE account_id = $1)
  AND revoked_at IS NULL`, accountID, now)
	return err
}

func markAccountActive(ctx context.Context, tx *sql.Tx, issuer, subject string) error {
	_, err := tx.ExecContext(ctx, `
UPDATE pin_glide.identity_accounts SET disabled_at = NULL
WHERE issuer = $1 AND subject = $2 AND disabled_at IS NOT NULL`, issuer, subject)
	return err
}
