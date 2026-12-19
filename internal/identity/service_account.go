package identity

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// OwnAccount reads the current profile using M or current R authority.
func (s *Service) OwnAccount(ctx context.Context, credential string, verifier LoginVerifier, disable DisableAccount) (_ AccountProfile, err error) {
	defer func() {
		if err != nil && !isOutcome(err) && !errors.Is(err, ErrStorageUnavailable) {
			err = fmt.Errorf("%w: %w", ErrStorageUnavailable, err)
		}
	}()

	if err := s.resolveStatusForCredential(ctx, credential); err != nil {
		return AccountProfile{}, err
	}
	account, err := s.authorizeAccountRead(ctx, credential)
	if err != nil {
		return AccountProfile{}, err
	}
	if verifier == nil || disable == nil {
		return AccountProfile{}, ErrLoginIntegrationUnavailable
	}

	unlock := s.lockAccountStatus(account.subject)
	defer unlock()
	if err := s.resolveStatusNotification(ctx, account.issuer, account.subject); err != nil {
		return AccountProfile{}, err
	}
	// Authority can change while this request waits behind another status lookup.
	current, err := s.authorizeAccountRead(ctx, credential)
	if err != nil {
		return AccountProfile{}, err
	}
	if current != account {
		return AccountProfile{}, ErrCredentialInvalid
	}

	live, err := verifier.LookupProfile(ctx, account.issuer, account.subject)
	if err != nil {
		return AccountProfile{}, err
	}
	if live == nil {
		if err := s.disableAccount(ctx, account.issuer, account.subject, disable); err != nil {
			return AccountProfile{}, err
		}
		return AccountProfile{}, ErrCredentialInvalid
	}

	current, err = s.authorizeAccountRead(ctx, credential)
	if err != nil {
		return AccountProfile{}, err
	}
	if current != account {
		return AccountProfile{}, ErrCredentialInvalid
	}
	return *live, nil
}

func (s *Service) resolveStatusForCredential(ctx context.Context, credential string) error {
	if credential == "" {
		return nil
	}
	account, err := accountForCredential(ctx, s.pool, digest(credential))
	if errors.Is(err, ErrCredentialInvalid) {
		return nil
	}
	if err != nil {
		return err
	}
	unlock := s.lockAccountStatus(account.subject)
	defer unlock()
	return s.resolveStatusNotification(ctx, account.issuer, account.subject)
}

func (s *Service) authorizeAccountRead(ctx context.Context, credential string) (accountSubject, error) {
	if credential == "" {
		return accountSubject{}, ErrCredentialMissing
	}
	// Resolve Sender authority and its Account from one snapshot.
	tx, err := s.pool.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return accountSubject{}, err
	}
	defer func() { _ = tx.Rollback() }()
	senderID, err := s.AuthenticateTx(ctx, tx, credential, ScopeUserSession)
	switch {
	case err == nil:
		return accountForSender(ctx, tx, senderID)
	case errors.Is(err, ErrCredentialInvalid):
		return accountForReceiverCredential(ctx, tx, digest(credential))
	default:
		return accountSubject{}, err
	}
}
