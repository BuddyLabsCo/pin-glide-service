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
	// LookupProfile returns nil without an error for confirmed inactivity.
	LookupProfile(ctx context.Context, issuer, subject string) (*AccountProfile, error)
}

type VerifiedLogin struct {
	Issuer          string
	Subject         string
	ExpiresAt       time.Time
	AuthenticatedAt time.Time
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
	unlock := s.lockAccountStatus(verified.Subject)
	defer unlock()
	if _, err := loginNonceDigest(ctx, s.pool, request.ContextID); err != nil {
		return Bundle{}, err
	}
	if err := s.requireActiveAccount(ctx, verifier, verified, disable); err != nil {
		return Bundle{}, err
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

func (s *Service) lockAccountStatus(subject string) func() {
	lock := &s.accountStatusLocks[maphash.String(statusLockSeed, subject)%uint64(len(s.accountStatusLocks))]
	lock.Lock()
	return lock.Unlock
}

func (s *Service) requireActiveAccount(ctx context.Context, verifier LoginVerifier, proof VerifiedLogin, disable DisableAccount) error {
	if err := s.resolveWebhookNotification(ctx, proof.Issuer, proof.Subject); err != nil {
		return err
	}
	active, err := verifier.LookupActive(ctx, proof.Subject)
	if err != nil || active {
		return err
	}
	if err := s.disableAccount(ctx, proof.Issuer, proof.Subject, disable); err != nil {
		return err
	}
	return ErrCredentialInvalid
}

func (s *Service) disableAccount(ctx context.Context, issuer, subject string, disable DisableAccount) error {
	// A confirmed status applies even if the client stops waiting.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	tx, err := s.pool.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	notify, err := disableAccountTx(ctx, tx, issuer, subject, time.Now().UTC(), disable)
	if err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if notify != nil {
		notify()
	}
	return nil
}

func disableAccountTx(ctx context.Context, tx *sql.Tx, issuer, subject string, now time.Time, disable DisableAccount) (func(), error) {
	accountID, err := markAccountDisabled(ctx, tx, issuer, subject, now)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if err := invalidateOwnerContexts(ctx, tx, accountID); err != nil {
		return nil, err
	}
	notify, err := disable(ctx, tx, accountID, now)
	if err != nil {
		return nil, err
	}
	if err := revokeAccountSenderCredentials(ctx, tx, accountID, now); err != nil {
		return nil, err
	}
	return notify, nil
}
