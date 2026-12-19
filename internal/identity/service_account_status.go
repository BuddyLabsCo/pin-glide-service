package identity

import (
	"context"
	"database/sql"
	"errors"
	"sync"
	"time"
)

type statusNotification struct {
	key    string
	notify func()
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
	return s.commitAccountStatus(ctx, tx, issuer, subject, "", notify)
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

func (s *Service) commitAccountStatus(ctx context.Context, tx *sql.Tx, issuer, subject, key string, notify func()) error {
	var pending *statusNotification
	if notify != nil {
		// A later status operation can resolve this callback before reactivation.
		pending = &statusNotification{key: key, notify: sync.OnceFunc(notify)}
		s.statusNotifications.Store(subject, pending)
	}
	if err := tx.Commit(); err != nil {
		if pending == nil && key == "" {
			return err
		}
		committed, checkErr := s.resolveStatusCommit(ctx, issuer, subject, key, pending)
		if checkErr != nil {
			return errors.Join(err, checkErr)
		}
		if !committed {
			return err
		}
		return nil
	}
	if pending != nil {
		pending.notify()
		s.statusNotifications.CompareAndDelete(subject, pending)
	}
	return nil
}

// Resolve an outstanding close under the subject lock before any later
// status change can make a replacement credential available.
func (s *Service) resolveStatusNotification(ctx context.Context, issuer, subject string) error {
	value, ok := s.statusNotifications.Load(subject)
	if !ok {
		return nil
	}
	pending := value.(*statusNotification)
	_, err := s.resolveStatusCommit(ctx, issuer, subject, pending.key, pending)
	return err
}

func (s *Service) resolveStatusCommit(ctx context.Context, issuer, subject, key string, pending *statusNotification) (bool, error) {
	completed, disabled, err := s.confirmStatusCommit(ctx, key, issuer, subject)
	if err != nil {
		return false, err
	}
	if pending != nil {
		if completed || disabled {
			pending.notify()
		}
		s.statusNotifications.CompareAndDelete(subject, pending)
	}
	return completed || (key == "" && disabled), nil
}
