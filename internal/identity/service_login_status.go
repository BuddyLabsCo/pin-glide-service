package identity

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"hash/maphash"
	"strings"
	"time"
	"unicode/utf8"
)

var statusLockSeed = maphash.MakeSeed()

// LoginVerifier validates a signed proof and checks the current Organization status.
type LoginVerifier interface {
	VerifyLogin(ctx context.Context, idToken, nonceDigest string) (VerifiedLogin, error)
	LookupActive(ctx context.Context, subject string) (bool, error)
}

type VerifiedLogin struct {
	Issuer    string
	Subject   string
	ExpiresAt time.Time
}

// DisableAccount cancels Pairing grants and revokes Receiver access in the
// caller's transaction. The returned function notifies connections after commit.
type DisableAccount func(context.Context, *sql.Tx, string, time.Time) (func(), error)

// CompleteLogin verifies the proof before consuming its context and issuing credentials.
func (s *Service) CompleteLogin(ctx context.Context, request LoginRequest, verifier LoginVerifier, disable DisableAccount) (bundle Bundle, err error) {
	request.DeviceName = strings.TrimSpace(request.DeviceName)
	if request.DeviceName == "" || strings.ContainsRune(request.DeviceName, '\x00') ||
		!utf8.ValidString(request.DeviceName) || utf8.RuneCountInString(request.DeviceName) > 64 {
		return Bundle{}, ErrDeviceNameInvalid
	}

	// A failure that is not an explicit outcome is storage unavailability:
	// login cannot complete without PostgreSQL.
	defer func() {
		if err != nil && !isOutcome(err) {
			err = fmt.Errorf("%w: %w", ErrStorageUnavailable, err)
		}
	}()

	if strings.ContainsRune(request.ContextID, '\x00') {
		return Bundle{}, ErrCredentialInvalid
	}
	if request.SenderID != nil && strings.ContainsRune(*request.SenderID, '\x00') {
		return Bundle{}, ErrSenderNotFound
	}
	if verifier == nil || disable == nil {
		return Bundle{}, ErrLoginIntegrationUnavailable
	}
	nonceDigest, err := loginNonceDigest(ctx, s.pool, request.ContextID)
	if err != nil {
		return Bundle{}, err
	}
	verified, err := verifier.VerifyLogin(ctx, request.IDToken, nonceDigest)
	if err != nil {
		return Bundle{}, err
	}
	// Serialize status lookups and commits for the same identity without
	// holding a database transaction open during the lookup.
	lock := &s.loginStatusLocks[maphash.String(statusLockSeed, verified.Subject)%uint64(len(s.loginStatusLocks))]
	lock.Lock()
	defer lock.Unlock()
	if _, err := loginNonceDigest(ctx, s.pool, request.ContextID); err != nil {
		return Bundle{}, err
	}
	active, err := verifier.LookupActive(ctx, verified.Subject)
	if err != nil {
		return Bundle{}, err
	}
	if !verified.ExpiresAt.After(time.Now()) {
		return Bundle{}, ErrCredentialInvalid
	}
	if !active {
		if err := s.disableAccount(ctx, verified, disable); err != nil {
			return Bundle{}, err
		}
		return Bundle{}, ErrCredentialInvalid
	}

	tx, err := s.pool.BeginTx(ctx, nil)
	if err != nil {
		return Bundle{}, err
	}
	defer func() { _ = tx.Rollback() }()

	if err := consumeLoginContext(ctx, tx, request.ContextID, nonceDigest); err != nil {
		return Bundle{}, err
	}
	issuedAt := time.Now().UTC()
	if !verified.ExpiresAt.After(issuedAt) {
		return Bundle{}, ErrCredentialInvalid
	}
	accountID, err := upsertAccount(ctx, tx, verified)
	if err != nil {
		return Bundle{}, err
	}

	senderID := newValue()
	if request.SenderID == nil {
		if err := insertSender(ctx, tx, senderID, accountID, request.DeviceName); err != nil {
			return Bundle{}, err
		}
	} else {
		senderID = *request.SenderID
		if err := restoreSender(ctx, tx, senderID, accountID, request.DeviceName); err != nil {
			return Bundle{}, err
		}
	}

	// The Sender is locked for the rest of this transaction, and every family
	// mutation path takes the same lock first, so a concurrent login, refresh
	// or revocation cannot interleave with this replacement.
	if err := revokeSenderCredentials(ctx, tx, senderID, issuedAt); err != nil {
		return Bundle{}, err
	}

	bundle = newBundle(accountID, senderID, issuedAt)
	if err := insertCredentials(ctx, tx, newValue(), bundle, issuedAt); err != nil {
		return Bundle{}, err
	}
	if err := tx.Commit(); err != nil {
		return Bundle{}, err
	}
	return bundle, nil
}

func (s *Service) disableAccount(ctx context.Context, proof VerifiedLogin, disable DisableAccount) error {
	tx, err := s.pool.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	now := time.Now().UTC()
	var accountID string
	err = tx.QueryRowContext(ctx, `
UPDATE pin_glide.identity_accounts SET disabled_at = COALESCE(disabled_at, $3)
WHERE issuer = $1 AND subject = $2
RETURNING id`, proof.Issuer, proof.Subject, now).Scan(&accountID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}

	notify, err := disable(ctx, tx, accountID, now)
	if err != nil {
		return err
	}
	// Take the Sender locks before reading credentials so a refresh that
	// committed while we waited is included in the revocation.
	if _, err := tx.ExecContext(ctx, `
SELECT id FROM pin_glide.identity_sender_registrations
WHERE account_id = $1 ORDER BY id FOR UPDATE`, accountID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
UPDATE pin_glide.identity_credentials SET revoked_at = $2
WHERE sender_id IN (SELECT id FROM pin_glide.identity_sender_registrations WHERE account_id = $1)
  AND revoked_at IS NULL`, accountID, now); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	notify()
	return nil
}
