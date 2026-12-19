package identity

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

// ErrWebhookUnidentifiable marks an authenticated event missing a usable identity.
var ErrWebhookUnidentifiable = errors.New("casdoor webhook has no usable subject or record identifier")

// ReconcileWebhook records completion atomically with any change to Account
// authority. Login and owner authorization share the subject lock.
func (s *Service) ReconcileWebhook(ctx context.Context, issuer, organization, subject, record string, verifier LoginVerifier, disable DisableAccount) (err error) {
	if strings.TrimSpace(record) == "" || len(record) > 100 || strings.ContainsRune(record, '\x00') {
		return ErrWebhookUnidentifiable
	}
	defer func() {
		if err != nil && !isOutcome(err) && !errors.Is(err, ErrWebhookUnidentifiable) {
			err = fmt.Errorf("%w: %w", ErrStorageUnavailable, err)
		}
	}()

	if subject != "" {
		unlock := s.lockAccountStatus(subject)
		defer unlock()
	}
	key := digest(issuer + "\x00" + organization + "\x00" + record)
	completed, err := webhookCompleted(ctx, s.pool, key)
	if err != nil {
		return err
	}
	if completed {
		s.notifyCompletedWebhook(key)
		return nil
	}
	if subject == "" {
		return ErrWebhookUnidentifiable
	}
	if verifier == nil || disable == nil {
		return ErrLoginIntegrationUnavailable
	}
	if err := s.resolveStatusNotification(ctx, issuer, subject); err != nil {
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
	inserted, err := insertWebhookReceipt(ctx, tx, key, now)
	if err != nil {
		return err
	}
	if !inserted {
		s.notifyCompletedWebhook(key)
		return nil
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
	return s.commitAccountStatus(ctx, tx, issuer, subject, key, notify)
}

func (s *Service) notifyCompletedWebhook(key string) {
	s.statusNotifications.Range(func(subject, value any) bool {
		pending := value.(*statusNotification)
		if pending.key != key {
			return true
		}
		pending.notify()
		s.statusNotifications.CompareAndDelete(subject, pending)
		return false
	})
}
