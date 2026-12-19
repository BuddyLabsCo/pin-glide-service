package pairing

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/BuddyLabsCo/pin-glide-service/internal/identity"
)

// NewAuthenticator adapts the identity service's credential resolution to the
// Sender management credential the pairing channel authenticates.
func NewAuthenticator(accounts *identity.Service) Authenticator {
	return senderAuthenticator{accounts: accounts}
}

// NewSenderMutations adapts the identity service's transaction-scoped
// credential changes to the seam a Sender revocation and an Account switch use,
// so the credential change and the Pairing cleanup it requires commit together
// without either domain restating the other's rules.
func NewSenderMutations(accounts *identity.Service) SenderMutations {
	return senderMutations{accounts: accounts}
}

// senderMutations restates the identity service's credential changes in the
// pairing domain's own vocabulary, so its transports map one set of causes
// rather than two.
type senderMutations struct {
	accounts *identity.Service
}

func (m senderMutations) OwnedDeviceIsSender(ctx context.Context, accountID, deviceID string) (bool, error) {
	sender, err := m.accounts.OwnedDeviceIsSender(ctx, accountID, deviceID)
	return sender, senderOutcome(err)
}

// SwitchAccount revokes one Sender's credential family inside the caller's
// transaction against the presented management credential.
func (m senderMutations) SwitchAccount(ctx context.Context, tx *sql.Tx, senderID, managementCredential string, now time.Time) error {
	return credentialOutcome(m.accounts.SwitchAccountTx(ctx, tx, senderID, managementCredential, now))
}

// RevokeSender closes one Sender registration and revokes every credential it
// holds inside the caller's transaction.
func (m senderMutations) RevokeSender(ctx context.Context, tx *sql.Tx, senderID, ownerAccount string, now time.Time) error {
	return senderOutcome(m.accounts.RevokeSenderTx(ctx, tx, senderID, ownerAccount, now))
}

// senderAuthenticator resolves one Sender management credential.
type senderAuthenticator struct {
	accounts *identity.Service
}

// Authenticate returns the Sender the credential authorizes for management.
func (a senderAuthenticator) Authenticate(ctx context.Context, rawCredential, scope string) (string, error) {
	senderID, err := a.accounts.Authenticate(ctx, rawCredential, identity.Scope(scope))
	if err != nil {
		return "", credentialOutcome(err)
	}
	return senderID, nil
}

func (a senderAuthenticator) AuthenticateTx(ctx context.Context, tx *sql.Tx, rawCredential, scope string) (string, error) {
	senderID, err := a.accounts.AuthenticateTx(ctx, tx, rawCredential, identity.Scope(scope))
	if err != nil {
		return "", credentialOutcome(err)
	}
	return senderID, nil
}

func (a senderAuthenticator) LockSenderTx(ctx context.Context, tx *sql.Tx, senderID string) error {
	return credentialOutcome(a.accounts.LockSenderTx(ctx, tx, senderID))
}

// credentialOutcome restates the identity service's credential results in the
// pairing domain's own vocabulary, so its transports map one set of causes
// rather than two.
func credentialOutcome(err error) error {
	switch {
	case errors.Is(err, identity.ErrSenderRevoked):
		return ErrSenderRevoked
	case errors.Is(err, identity.ErrCredentialMissing):
		return ErrCredentialMissing
	case errors.Is(err, identity.ErrCredentialInvalid):
		return ErrCredentialInvalid
	case errors.Is(err, identity.ErrCredentialExpired):
		return ErrCredentialExpired
	case errors.Is(err, identity.ErrCredentialRevoked):
		return ErrCredentialRevoked
	case errors.Is(err, identity.ErrStorageUnavailable):
		return ErrStorageUnavailable
	default:
		return err
	}
}
