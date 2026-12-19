package identity

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

// ErrWebhookUnidentifiable marks an authenticated event missing a usable identity.
var ErrWebhookUnidentifiable = errors.New("casdoor webhook has no usable subject or record identifier")

type webhookNotification struct {
	key    string
	notify func()
}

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
	if err := s.resolveWebhookNotification(ctx, subject); err != nil {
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
	var pending *webhookNotification
	if notify != nil {
		// Publish the callback before COMMIT so even a retry without a UUID
		// can finish closing connections once it sees the receipt.
		pending = &webhookNotification{key: key, notify: sync.OnceFunc(notify)}
		s.webhookNotifications.Store(subject, pending)
	}
	if err := tx.Commit(); err != nil {
		committed, checkErr := s.confirmWebhookCommit(ctx, key)
		if checkErr != nil {
			return errors.Join(err, checkErr)
		}
		if !committed {
			s.webhookNotifications.CompareAndDelete(subject, pending)
			return err
		}
	}
	if pending != nil {
		pending.notify()
		s.webhookNotifications.CompareAndDelete(subject, pending)
	}
	return nil
}

func (s *Service) notifyCompletedWebhook(key string) {
	s.webhookNotifications.Range(func(subject, value any) bool {
		pending := value.(*webhookNotification)
		if pending.key != key {
			return true
		}
		pending.notify()
		s.webhookNotifications.CompareAndDelete(subject, pending)
		return false
	})
}

// Resolve an outstanding close under the subject lock before any later
// status change can make a replacement credential available.
func (s *Service) resolveWebhookNotification(ctx context.Context, subject string) error {
	value, ok := s.webhookNotifications.Load(subject)
	if !ok {
		return nil
	}
	pending := value.(*webhookNotification)
	committed, err := s.confirmWebhookCommit(ctx, pending.key)
	if err != nil {
		return err
	}
	if committed {
		pending.notify()
	}
	s.webhookNotifications.CompareAndDelete(subject, pending)
	return nil
}
