package identity

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// OwnerTarget identifies a device revocation or, when SessionID is present,
// the Receiver and Pairing Session of a recovery.
type OwnerTarget struct {
	DeviceID  string
	SessionID string
}

// InitOwner binds a fresh challenge to M and the exact owner operation.
func (s *Service) InitOwner(ctx context.Context, credential string, target OwnerTarget, discovery LoginDiscovery,
	recoveryDeadline func(context.Context, *sql.Tx, string, OwnerTarget) (time.Time, error),
) (LoginChallenge, error) {
	senderID, err := s.Authenticate(ctx, credential, ScopeUserSession)
	if err != nil {
		return LoginChallenge{}, err
	}
	if strings.ContainsRune(target.DeviceID, '\x00') || strings.ContainsRune(target.SessionID, '\x00') {
		return LoginChallenge{}, ErrSenderNotFound
	}
	challenge, err := newLoginChallenge(ctx, discovery)
	if err != nil {
		return LoginChallenge{}, err
	}

	tx, err := s.pool.BeginTx(ctx, nil)
	if err != nil {
		return LoginChallenge{}, ownerStorageError(err)
	}
	defer func() { _ = tx.Rollback() }()
	accountID, err := lockOwnerAccount(ctx, tx, senderID)
	if err != nil {
		return LoginChallenge{}, ownerStorageError(err)
	}
	if _, err := s.AuthenticateTx(ctx, tx, credential, ScopeUserSession); err != nil {
		return LoginChallenge{}, err
	}
	issuedAt := challenge.ExpiresAt.Add(-loginContextLifetime)
	if target.SessionID != "" {
		deadline, err := recoveryDeadline(ctx, tx, senderID, target)
		if err != nil {
			// The Pairing domain supplies the public outcome for a rejected target.
			return LoginChallenge{}, err
		}
		if deadline.Before(challenge.ExpiresAt) {
			challenge.ExpiresAt = deadline
		}
	}
	if err := insertOwnerContext(ctx, tx, challenge, issuedAt, accountID, senderID, target); err != nil {
		return LoginChallenge{}, ownerStorageError(err)
	}
	return challenge, ownerStorageError(tx.Commit())
}

// CompleteOwner verifies the proof before the action starts its transaction.
// The action consumes the context inside that transaction before committing.
func (s *Service) CompleteOwner(ctx context.Context, credential string, target OwnerTarget, contextID, idToken string,
	verifier LoginVerifier, disable DisableAccount,
	act func(ctx context.Context, senderID, accountID string, consume func(*sql.Tx) error) error,
) error {
	senderID, err := s.Authenticate(ctx, credential, ScopeUserSession)
	if err != nil {
		return err
	}
	if strings.ContainsRune(contextID, '\x00') || strings.ContainsRune(target.DeviceID, '\x00') || strings.ContainsRune(target.SessionID, '\x00') {
		return ErrCredentialInvalid
	}
	if verifier == nil || disable == nil {
		return ErrLoginIntegrationUnavailable
	}
	binding, err := readOwnerContext(ctx, s.pool, contextID, senderID, target)
	if err != nil {
		return ownerStorageError(err)
	}
	proof, err := verifier.VerifyLogin(ctx, idToken, binding.nonceDigest)
	if err != nil {
		return err
	}
	// A whole-second auth_time must establish that authentication followed challenge creation.
	if proof.Issuer != binding.issuer || proof.Subject != binding.subject ||
		!proof.AuthenticatedAt.After(binding.issuedAt) || proof.AuthenticatedAt.After(time.Now()) {
		return ErrCredentialInvalid
	}

	unlock := s.lockAccountStatus(proof.Subject)
	defer unlock()
	if !proof.ExpiresAt.After(time.Now()) {
		return ErrCredentialInvalid
	}
	if _, err := readOwnerContext(ctx, s.pool, contextID, senderID, target); err != nil {
		return ownerStorageError(err)
	}
	if err := s.requireActiveAccount(ctx, verifier, proof, disable); err != nil {
		return ownerStorageError(err)
	}

	return act(ctx, senderID, binding.accountID, func(tx *sql.Tx) error {
		if _, err := lockSender(ctx, tx, senderID); err != nil {
			return ownerStorageError(err)
		}
		if _, err := s.AuthenticateTx(ctx, tx, credential, ScopeUserSession); err != nil {
			return err
		}
		if !proof.ExpiresAt.After(time.Now()) {
			return ErrCredentialInvalid
		}
		return ownerStorageError(consumeOwnerContext(ctx, tx, contextID, binding, senderID, target))
	})
}

func ownerStorageError(err error) error {
	if err == nil || isOutcome(err) || errors.Is(err, ErrStorageUnavailable) {
		return err
	}
	return fmt.Errorf("%w: %w", ErrStorageUnavailable, err)
}
