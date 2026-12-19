package identity

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// InitDeviceRevocation binds a five-minute owner challenge to M and one device.
func (s *Service) InitDeviceRevocation(ctx context.Context, credential, deviceID string, discovery LoginDiscovery) (challenge LoginChallenge, err error) {
	defer func() { err = ownerStorageError(err) }()
	senderID, err := s.Authenticate(ctx, credential, ScopeUserSession)
	if err != nil {
		return LoginChallenge{}, err
	}
	if strings.ContainsRune(deviceID, '\x00') {
		return LoginChallenge{}, ErrSenderNotFound
	}
	challenge, err = newLoginChallenge(ctx, discovery)
	if err != nil {
		return LoginChallenge{}, err
	}

	tx, err := s.pool.BeginTx(ctx, nil)
	if err != nil {
		return LoginChallenge{}, err
	}
	defer func() { _ = tx.Rollback() }()
	accountID, err := lockOwnerAccount(ctx, tx, senderID)
	if err != nil {
		return LoginChallenge{}, err
	}
	if _, err := s.AuthenticateTx(ctx, tx, credential, ScopeUserSession); err != nil {
		return LoginChallenge{}, err
	}
	if err := insertDeviceRevocationContext(ctx, tx, challenge, accountID, senderID, deviceID); err != nil {
		return LoginChallenge{}, err
	}
	return challenge, tx.Commit()
}

// CompleteDeviceRevocation verifies owner proof before entering the cleanup
// transaction. Revoke calls consume inside that transaction after taking its
// cleanup locks and before committing.
func (s *Service) CompleteDeviceRevocation(ctx context.Context, credential, deviceID, contextID, idToken string,
	verifier LoginVerifier, disable DisableAccount,
	revoke func(ctx context.Context, senderID, accountID, deviceID string, consume func(*sql.Tx) error) error,
) error {
	senderID, err := s.Authenticate(ctx, credential, ScopeUserSession)
	if err != nil {
		return err
	}
	if strings.ContainsRune(contextID, '\x00') || strings.ContainsRune(deviceID, '\x00') {
		return ErrCredentialInvalid
	}
	if verifier == nil || disable == nil {
		return ErrLoginIntegrationUnavailable
	}
	binding, err := readDeviceRevocationContext(ctx, s.pool, contextID, senderID, deviceID)
	if err != nil {
		return ownerStorageError(err)
	}
	proof, err := verifier.VerifyLogin(ctx, idToken, binding.nonceDigest)
	if err != nil {
		return err
	}
	// A whole-second auth_time must establish that authentication followed challenge creation.
	issuedAt := binding.expiresAt.Add(-loginContextLifetime)
	if proof.Issuer != binding.issuer || proof.Subject != binding.subject ||
		!proof.AuthenticatedAt.After(issuedAt) || proof.AuthenticatedAt.After(time.Now()) {
		return ErrCredentialInvalid
	}

	unlock := s.lockAccountStatus(proof.Subject)
	defer unlock()
	if !proof.ExpiresAt.After(time.Now()) {
		return ErrCredentialInvalid
	}
	if _, err := readDeviceRevocationContext(ctx, s.pool, contextID, senderID, deviceID); err != nil {
		return ownerStorageError(err)
	}
	if err := s.requireActiveAccount(ctx, verifier, proof, disable); err != nil {
		return ownerStorageError(err)
	}

	return revoke(ctx, senderID, binding.accountID, deviceID, func(tx *sql.Tx) error {
		if _, err := lockSender(ctx, tx, senderID); err != nil {
			return ownerStorageError(err)
		}
		if _, err := s.AuthenticateTx(ctx, tx, credential, ScopeUserSession); err != nil {
			return err
		}
		if !proof.ExpiresAt.After(time.Now()) {
			return ErrCredentialInvalid
		}
		return ownerStorageError(consumeDeviceRevocationContext(ctx, tx, contextID, binding, senderID, deviceID))
	})
}

func ownerStorageError(err error) error {
	if err == nil || isOutcome(err) || errors.Is(err, ErrStorageUnavailable) {
		return err
	}
	return fmt.Errorf("%w: %w", ErrStorageUnavailable, err)
}
