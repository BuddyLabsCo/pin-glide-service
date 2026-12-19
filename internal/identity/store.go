package identity

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"time"

	"github.com/BuddyLabsCo/pin-glide-service/internal/db/jetgen/pin_glide/enum"
	"github.com/BuddyLabsCo/pin-glide-service/internal/db/jetgen/pin_glide/model"
	"github.com/BuddyLabsCo/pin-glide-service/internal/db/jetgen/pin_glide/table"
	"github.com/go-jet/jet/v2/postgres"
	"github.com/go-jet/jet/v2/qrm"
)

// upsertAccount serializes login and status changes on the stable identity.
func upsertAccount(ctx context.Context, tx *sql.Tx, verified VerifiedLogin) (string, error) {
	var accountID string
	err := tx.QueryRowContext(ctx, `
INSERT INTO pin_glide.identity_accounts (id, issuer, subject)
VALUES ($1, $2, $3)
ON CONFLICT (issuer, subject) DO UPDATE SET disabled_at = NULL
RETURNING id`, newValue(), verified.Issuer, verified.Subject).Scan(&accountID)
	return accountID, err
}

// insertSender registers one new installation. The service assigns the ID; the
// caller's device is identified by it afterwards.
func insertSender(ctx context.Context, tx *sql.Tx, senderID, accountID, deviceName string) error {
	_, err := table.IdentitySenderRegistrations.
		INSERT(table.IdentitySenderRegistrations.ID, table.IdentitySenderRegistrations.AccountID, table.IdentitySenderRegistrations.DeviceName).
		VALUES(senderID, accountID, deviceName).
		ExecContext(ctx, tx)
	return err
}

// restoreSender locks the supplied registration for the rest of the
// transaction and requires it to belong to the verified Account and to be
// active. A foreign or unknown ID reports the same outcome as a missing one, so
// the response cannot confirm another Account's registrations.
func restoreSender(ctx context.Context, tx *sql.Tx, senderID, accountID, deviceName string) error {
	registration, err := lockSender(ctx, tx, senderID)
	if errors.Is(err, qrm.ErrNoRows) {
		return ErrSenderNotFound
	}
	if err != nil {
		return err
	}
	if registration.AccountID != accountID {
		return ErrSenderNotFound
	}
	if registration.State == model.IdentitySenderRegistrationState_Revoked {
		return ErrSenderRevoked
	}
	_, err = table.IdentitySenderRegistrations.
		UPDATE(table.IdentitySenderRegistrations.DeviceName).
		SET(deviceName).
		WHERE(table.IdentitySenderRegistrations.ID.EQ(postgres.String(senderID))).
		ExecContext(ctx, tx)
	return err
}

// closeSender permanently closes one registration and records when owner
// security revocation did it. The row stays, which is the minimal permanent
// revoked identity a later login has to be refused against; the closed state
// and its time are written together, which the table also enforces.
func closeSender(ctx context.Context, tx *sql.Tx, senderID string, revokedAt time.Time) error {
	_, err := table.IdentitySenderRegistrations.
		UPDATE(table.IdentitySenderRegistrations.State, table.IdentitySenderRegistrations.RevokedAt).
		SET(
			enum.IdentitySenderRegistrationState.Revoked,
			postgres.TimestampzT(revokedAt),
		).
		WHERE(table.IdentitySenderRegistrations.ID.EQ(postgres.String(senderID))).
		ExecContext(ctx, tx)
	return err
}

// lockSender locks one Sender registration for the rest of the transaction and
// returns it. Every path that reads or mutates that Sender's credential family
// — login, renewal and revocation — takes this lock first, so their outcomes
// cannot interleave.
func lockSender(ctx context.Context, tx *sql.Tx, senderID string) (model.IdentitySenderRegistrations, error) {
	var registration model.IdentitySenderRegistrations
	err := table.IdentitySenderRegistrations.
		SELECT(table.IdentitySenderRegistrations.AllColumns).
		FROM(table.IdentitySenderRegistrations).
		WHERE(table.IdentitySenderRegistrations.ID.EQ(postgres.String(senderID))).
		FOR(postgres.UPDATE()).
		QueryContext(ctx, tx, &registration)
	return registration, err
}

// registrationState reads one Sender registration's state without locking it.
// An unknown registration reports the invalid-credential outcome, because a
// credential whose Sender is not there authorizes nothing.
func registrationState(ctx context.Context, db qrm.Queryable, senderID string) (model.IdentitySenderRegistrationState, error) {
	var registration model.IdentitySenderRegistrations
	err := table.IdentitySenderRegistrations.
		SELECT(table.IdentitySenderRegistrations.State).
		FROM(table.IdentitySenderRegistrations).
		WHERE(table.IdentitySenderRegistrations.ID.EQ(postgres.String(senderID))).
		QueryContext(ctx, db, &registration)
	if errors.Is(err, qrm.ErrNoRows) {
		return "", ErrCredentialInvalid
	}
	if err != nil {
		return "", err
	}
	return registration.State, nil
}

// revokeCredentials revokes every still-usable credential that matches
// predicate. Revoked rows stay for their retention window, so replay detection
// can still name the family a spent token belonged to.
func revokeCredentials(ctx context.Context, tx *sql.Tx, predicate postgres.BoolExpression, revokedAt time.Time) error {
	_, err := table.IdentityCredentials.
		UPDATE(table.IdentityCredentials.RevokedAt).
		SET(table.IdentityCredentials.RevokedAt.SET(postgres.TimestampzT(revokedAt))).
		WHERE(predicate.AND(table.IdentityCredentials.RevokedAt.IS_NULL())).
		ExecContext(ctx, tx)
	return err
}

// revokeFamilyCredentials revokes one family and nothing outside it.
func revokeFamilyCredentials(ctx context.Context, tx *sql.Tx, familyID string, revokedAt time.Time) error {
	return revokeCredentials(ctx, tx, table.IdentityCredentials.FamilyID.EQ(postgres.String(familyID)), revokedAt)
}

// revokeSenderCredentials revokes every still-usable credential of the Sender,
// which is its current family. A delayed operation carrying an older family
// therefore cannot authorize, restore or revoke the freshly issued one.
func revokeSenderCredentials(ctx context.Context, tx *sql.Tx, senderID string, revokedAt time.Time) error {
	return revokeCredentials(ctx, tx, table.IdentityCredentials.SenderID.EQ(postgres.String(senderID)), revokedAt)
}

// insertCredentials persists one family as digests only. The raw tokens exist
// outside this function and leave the service only to their holder.
func insertCredentials(ctx context.Context, tx *sql.Tx, familyID string, bundle Bundle, issuedAt time.Time) error {
	statement := table.IdentityCredentials.
		INSERT(table.IdentityCredentials.SenderID,
			table.IdentityCredentials.FamilyID,
			table.IdentityCredentials.Scope,
			table.IdentityCredentials.TokenDigest,
			table.IdentityCredentials.IssuedAt,
			table.IdentityCredentials.ExpiresAt)
	for _, issued := range []struct {
		scope Scope
		token Token
	}{
		{scope: ScopeUserSession, token: bundle.UserSession},
		{scope: ScopeUploader, token: bundle.Uploader},
		{scope: ScopeRefresh, token: bundle.Refresh},
	} {
		statement = statement.VALUES(
			bundle.SenderID, familyID, string(issued.scope), digest(issued.token.Value),
			issuedAt, issued.token.ExpiresAt)
	}
	_, err := statement.ExecContext(ctx, tx)
	return err
}

// findAccount reads the Account one verified identity belongs to.
func findAccount(ctx context.Context, db qrm.Queryable, verified Identity) (string, error) {
	var account model.IdentityAccounts
	err := table.IdentityAccounts.
		SELECT(table.IdentityAccounts.ID).
		FROM(table.IdentityAccounts).
		WHERE(table.IdentityAccounts.Provider.EQ(postgres.String(string(verified.Provider))).
			AND(table.IdentityAccounts.AppID.EQ(postgres.String(verified.AppID))).
			AND(table.IdentityAccounts.OpenID.EQ(postgres.String(verified.OpenID)))).
		QueryContext(ctx, db, &account)
	if errors.Is(err, qrm.ErrNoRows) {
		return "", ErrSenderNotFound
	}
	return account.ID, err
}

// findCredential reads the credential record for a digest. The digest is the
// only credential value the database holds.
func findCredential(ctx context.Context, db qrm.Queryable, tokenDigest string) (model.IdentityCredentials, error) {
	return scanCredential(ctx, db, credentialByDigest(tokenDigest))
}

// lockCredential reads one credential record for the rest of the transaction.
// A caller holding that Sender's lock uses it to decide with state no other
// Sender path can change.
func lockCredential(ctx context.Context, tx *sql.Tx, tokenDigest string) (model.IdentityCredentials, error) {
	return scanCredential(ctx, tx, credentialByDigest(tokenDigest).FOR(postgres.UPDATE()))
}

// credentialByDigest selects one credential record by the digest a caller
// presented.
func credentialByDigest(tokenDigest string) postgres.SelectStatement {
	return table.IdentityCredentials.
		SELECT(table.IdentityCredentials.AllColumns).
		FROM(table.IdentityCredentials).
		WHERE(table.IdentityCredentials.TokenDigest.EQ(postgres.String(tokenDigest)))
}

// scanCredential reads one credential record with statement. An unknown digest
// is the same public outcome as one that authorizes nothing.
func scanCredential(ctx context.Context, db qrm.Queryable, statement postgres.SelectStatement) (model.IdentityCredentials, error) {
	var credential model.IdentityCredentials
	err := statement.QueryContext(ctx, db, &credential)
	if errors.Is(err, qrm.ErrNoRows) {
		return model.IdentityCredentials{}, ErrCredentialInvalid
	}
	return credential, err
}

// findRefreshOperation reads the recorded operation of one Sender. found=false
// means no attempt of that operation ever committed.
func findRefreshOperation(ctx context.Context, tx *sql.Tx, senderID, operationID string) (model.IdentityRefreshOperations, bool, error) {
	var operation model.IdentityRefreshOperations
	err := table.IdentityRefreshOperations.
		SELECT(table.IdentityRefreshOperations.AllColumns).
		FROM(table.IdentityRefreshOperations).
		WHERE(table.IdentityRefreshOperations.SenderID.EQ(postgres.String(senderID)).
			AND(table.IdentityRefreshOperations.OperationID.EQ(postgres.String(operationID)))).
		QueryContext(ctx, tx, &operation)
	if errors.Is(err, qrm.ErrNoRows) {
		return model.IdentityRefreshOperations{}, false, nil
	}
	if err != nil {
		return model.IdentityRefreshOperations{}, false, err
	}
	return operation, true, nil
}

// tokenConsumed reports whether any operation already consumed this renewal
// token as its parent, which makes it a spent token rather than the family's
// current one.
func tokenConsumed(ctx context.Context, tx *sql.Tx, parentDigest string) (bool, error) {
	var operation model.IdentityRefreshOperations
	err := table.IdentityRefreshOperations.
		SELECT(table.IdentityRefreshOperations.Attempt).
		FROM(table.IdentityRefreshOperations).
		WHERE(table.IdentityRefreshOperations.ParentDigest.EQ(postgres.String(parentDigest))).
		QueryContext(ctx, tx, &operation)
	if errors.Is(err, qrm.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

// Refresh credentials receive increasing IDs under the Sender lock. Include
// retired rows so a discarded successor cannot make an older token current.
func latestRefreshTokens(ctx context.Context, tx *sql.Tx, credential model.IdentityCredentials) ([]model.IdentityCredentials, error) {
	credentials := table.IdentityCredentials
	var tokens []model.IdentityCredentials
	err := credentials.SELECT(credentials.AllColumns).
		FROM(credentials).
		WHERE(credentials.SenderID.EQ(postgres.String(credential.SenderID)).
			AND(credentials.FamilyID.EQ(postgres.String(credential.FamilyID))).
			AND(credentials.Scope.EQ(postgres.NewEnumValue(string(ScopeRefresh))))).
		ORDER_BY(credentials.ID.DESC()).
		LIMIT(2).
		QueryContext(ctx, tx, &tokens)
	return tokens, err
}

func retireRefreshToken(ctx context.Context, tx *sql.Tx, id int64, now time.Time) error {
	return revokeCredentials(ctx, tx, table.IdentityCredentials.ID.EQ(postgres.Int(id)), now)
}

// The operation record is one row per operation holding its highest committed
// attempt. No Jet builder expresses the conflict update, and the row is written
// under the Sender's lock, so a recorded operation is updated rather than
// duplicated.
const recordRefreshAttemptSQL = `
INSERT INTO pin_glide.identity_refresh_operations AS operation
    (sender_id, operation_id, attempt, parent_digest, expires_at, committed_at)
VALUES ($1, $2, $3, $4, $5, $6)
ON CONFLICT (sender_id, operation_id) DO UPDATE
SET attempt = EXCLUDED.attempt, committed_at = EXCLUDED.committed_at`

// recordRefreshAttempt stores the highest committed attempt of one renewal
// operation with the token it consumed and that token's original expiry, so the
// ordering guard survives exactly as long as the token can be presented.
func recordRefreshAttempt(ctx context.Context, tx *sql.Tx, senderID, operationID string, attempt int, parent model.IdentityCredentials, committedAt time.Time) error {
	_, err := tx.ExecContext(ctx, recordRefreshAttemptSQL,
		senderID, operationID, attempt, parent.TokenDigest, parent.ExpiresAt, committedAt)
	return err
}

// digest returns the persisted form of a credential value.
func digest(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}

// activeSenders returns the complete unrevoked Account inventory in display order.
func activeSenders(ctx context.Context, db qrm.Queryable, accountID string) ([]Sender, error) {
	var rows []model.IdentitySenderRegistrations
	err := table.IdentitySenderRegistrations.
		SELECT(table.IdentitySenderRegistrations.ID, table.IdentitySenderRegistrations.DeviceName, table.IdentitySenderRegistrations.CreatedAt).
		FROM(table.IdentitySenderRegistrations).
		WHERE(table.IdentitySenderRegistrations.AccountID.EQ(postgres.String(accountID)).
			AND(table.IdentitySenderRegistrations.State.EQ(enum.IdentitySenderRegistrationState.Active))).
		ORDER_BY(table.IdentitySenderRegistrations.CreatedAt.DESC(), table.IdentitySenderRegistrations.ID.ASC()).
		QueryContext(ctx, db, &rows)
	if err != nil {
		return nil, err
	}
	senders := make([]Sender, 0, len(rows))
	for _, row := range rows {
		senders = append(senders, Sender{ID: row.ID, DeviceName: row.DeviceName, CreatedAt: row.CreatedAt.UTC()})
	}
	return senders, nil
}
