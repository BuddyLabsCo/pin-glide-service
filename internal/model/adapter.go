package model

import (
	"context"
	"errors"

	"github.com/BuddyLabsCo/pin-glide-service/internal/identity"
	"github.com/BuddyLabsCo/pin-glide-service/internal/pairing"
)

// NewAuthenticator grants model authority through Pairing and preserves
// existing Sender credential error outcomes for refused requests.
func NewAuthenticator(receivers *pairing.Service, accounts *identity.Service) Authenticator {
	return receiverAuthority{receivers: receivers, accounts: accounts}
}

type receiverAuthority struct {
	receivers *pairing.Service
	accounts  *identity.Service
}

func (a receiverAuthority) Authenticate(ctx context.Context, rawCredential string) error {
	err := a.receivers.AuthorizePairedReceiver(ctx, rawCredential)
	if !errors.Is(err, pairing.ErrCredentialInvalid) {
		return err
	}
	if _, err := a.accounts.Authenticate(ctx, rawCredential, identity.ScopeUserSession); err != nil {
		return err
	}
	return identity.ErrCredentialInvalid
}
