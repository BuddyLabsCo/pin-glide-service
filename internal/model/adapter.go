package model

import (
	"context"

	"github.com/BuddyLabsCo/pin-glide-service/internal/identity"
)

// NewAuthenticator preserves credential error outcomes while model issuance
// awaits Receiver authorization in issue #131.
func NewAuthenticator(accounts *identity.Service) Authenticator {
	return senderRefusal{accounts: accounts}
}

type senderRefusal struct {
	accounts *identity.Service
}

func (a senderRefusal) Authenticate(ctx context.Context, rawCredential string) error {
	_, err := a.accounts.Authenticate(ctx, rawCredential, identity.ScopeUserSession)
	if err != nil {
		return err
	}
	return identity.ErrCredentialInvalid
}
