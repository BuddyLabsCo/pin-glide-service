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

type accountSubject struct {
	id, issuer, subject string
}

func accountForSender(ctx context.Context, db qrm.Queryable, senderID string) (accountSubject, error) {
	a, s := table.IdentityAccounts, table.IdentitySenderRegistrations
	return scanActiveAccount(ctx, db, a.SELECT(a.ID, a.Issuer, a.Subject).
		FROM(a.INNER_JOIN(s, s.AccountID.EQ(a.ID))).
		WHERE(s.ID.EQ(postgres.String(senderID)).AND(activeAccountSubject())))
}

func accountForReceiverCredential(ctx context.Context, db qrm.Queryable, tokenDigest string) (accountSubject, error) {
	a, r, c := table.IdentityAccounts, table.IdentityReceiverRegistrations, table.IdentityReceiverCredentials
	newer := c.AS("newer")
	return scanActiveAccount(ctx, db, a.SELECT(a.ID, a.Issuer, a.Subject).
		FROM(a.INNER_JOIN(r, r.AccountID.EQ(a.ID)).INNER_JOIN(c, c.ReceiverID.EQ(r.ID))).
		WHERE(c.TokenDigest.EQ(postgres.String(tokenDigest)).
			AND(c.RevokedAt.IS_NULL()).
			AND(r.State.EQ(enum.IdentityReceiverRegistrationState.Active)).
			AND(activeAccountSubject()).
			AND(postgres.NOT(postgres.EXISTS(postgres.SELECT(newer.ID).FROM(newer).
				WHERE(newer.ReceiverID.EQ(c.ReceiverID).AND(newer.Generation.GT(c.Generation))))))))
}

func activeAccountSubject() postgres.BoolExpression {
	a := table.IdentityAccounts
	return a.DisabledAt.IS_NULL().AND(a.Issuer.IS_NOT_NULL()).AND(a.Subject.IS_NOT_NULL())
}

func scanActiveAccount(ctx context.Context, db qrm.Queryable, statement postgres.SelectStatement) (accountSubject, error) {
	var row model.IdentityAccounts
	err := statement.QueryContext(ctx, db, &row)
	if errors.Is(err, qrm.ErrNoRows) {
		return accountSubject{}, ErrCredentialInvalid
	}
	if err != nil {
		return accountSubject{}, err
	}
	return accountSubject{id: row.ID, issuer: *row.Issuer, subject: row.Subject.String()}, nil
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

func accountForCredential(ctx context.Context, db *sql.DB, tokenDigest string) (accountSubject, error) {
	var account accountSubject
	err := db.QueryRowContext(ctx, `
SELECT a.id, a.issuer, a.subject
FROM pin_glide.identity_accounts a
JOIN pin_glide.identity_sender_registrations s ON s.account_id = a.id
JOIN pin_glide.identity_credentials c ON c.sender_id = s.id
WHERE c.token_digest = $1
UNION ALL
SELECT a.id, a.issuer, a.subject
FROM pin_glide.identity_accounts a
JOIN pin_glide.identity_receiver_registrations r ON r.account_id = a.id
JOIN pin_glide.identity_receiver_credentials c ON c.receiver_id = r.id
WHERE c.token_digest = $1
LIMIT 1`, tokenDigest).Scan(&account.id, &account.issuer, &account.subject)
	if errors.Is(err, sql.ErrNoRows) {
		return accountSubject{}, ErrCredentialInvalid
	}
	return account, err
}

func (s *Service) confirmStatusCommit(ctx context.Context, key, issuer, subject string) (completed, disabled bool, err error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	tx, err := s.pool.BeginTx(ctx, nil)
	if err != nil {
		return false, false, err
	}
	defer func() { _ = tx.Rollback() }()
	if key != "" {
		// The conflict waits for any still-running Webhook commit.
		inserted, err := insertWebhookReceipt(ctx, tx, key, time.Now().UTC())
		if err != nil || !inserted {
			return !inserted, false, err
		}
	}
	// The row lock waits for a non-Webhook commit to resolve. Account
	// status can also confirm a Webhook disablement after receipt retention.
	err = tx.QueryRowContext(ctx, `
SELECT disabled_at IS NOT NULL FROM pin_glide.identity_accounts
WHERE issuer = $1 AND subject = $2 FOR NO KEY UPDATE`, issuer, subject).Scan(&disabled)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	return false, disabled, err
}

// OwnedDeviceIsSender identifies the registration type of a device owned by the Account.
func (s *Service) OwnedDeviceIsSender(ctx context.Context, accountID, deviceID string) (bool, error) {
	var sender bool
	err := s.pool.QueryRowContext(ctx, `
SELECT true FROM pin_glide.identity_sender_registrations WHERE account_id = $1 AND id = $2
UNION ALL
SELECT false FROM pin_glide.identity_receiver_registrations WHERE account_id = $1 AND id = $2
ORDER BY 1 DESC LIMIT 1`,
		accountID, deviceID).Scan(&sender)
	if errors.Is(err, sql.ErrNoRows) {
		return false, ErrSenderNotFound
	}
	return sender, err
}
