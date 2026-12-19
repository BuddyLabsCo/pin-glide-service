package identity

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// ErrWebhookUnidentifiable marks an authenticated event missing a usable identity.
var ErrWebhookUnidentifiable = errors.New("casdoor webhook has no usable subject or record identifier")

// ReconcileWebhook records completion atomically with any change to Account
// authority. Login and owner authorization share the subject lock.
func (s *Service) ReconcileWebhook(ctx context.Context, issuer, organization, subject, record string, verifier LoginVerifier, disable DisableAccount) (err error) {
	if verifier == nil || disable == nil {
		return ErrLoginIntegrationUnavailable
	}
	defer func() {
		if err != nil && !isOutcome(err) {
			err = fmt.Errorf("%w: %w", ErrStorageUnavailable, err)
		}
	}()

	unlock := s.lockAccountStatus(subject)
	defer unlock()
	key := digest(issuer + "\x00" + organization + "\x00" + record)
	if completed, err := webhookCompleted(ctx, s.pool, key); err != nil || completed {
		return err
	}
	active, err := verifier.LookupActive(ctx, subject)
	if err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	tx, err := s.pool.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	now := time.Now().UTC()
	if inserted, err := insertWebhookReceipt(ctx, tx, key, now); err != nil || !inserted {
		return err
	}
	var notify func()
	if active {
		err = markAccountActive(ctx, tx, issuer, subject)
	} else {
		notify, err = disableAccountTx(ctx, tx, issuer, subject, now, disable)
	}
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
