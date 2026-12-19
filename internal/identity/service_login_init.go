package identity

import (
	"context"
	"errors"
	"fmt"
	"time"
)

const loginContextLifetime = 5 * time.Minute

// ErrLoginIntegrationUnavailable marks a failure to establish the Casdoor handoff.
var ErrLoginIntegrationUnavailable = errors.New("login integration unavailable")

// LoginConfiguration is public metadata for the Sender's browser flow.
type LoginConfiguration struct {
	Issuer       string
	ClientID     string
	DiscoveryURL string
}

// LoginDiscovery checks the public metadata needed for login. Its errors are safe to log.
type LoginDiscovery interface {
	LoginConfiguration(context.Context) (LoginConfiguration, error)
}

// LoginChallenge is the temporary proof context and the public browser handoff.
type LoginChallenge struct {
	LoginConfiguration
	ContextID string
	Nonce     string
	ExpiresAt time.Time
}

// InitLogin creates a new context after checking that the browser handoff is usable.
func (s *Service) InitLogin(ctx context.Context, discovery LoginDiscovery) (LoginChallenge, error) {
	challenge, err := newLoginChallenge(ctx, discovery)
	if err != nil {
		return LoginChallenge{}, err
	}
	if err := insertLoginContext(ctx, s.pool, challenge); err != nil {
		return LoginChallenge{}, fmt.Errorf("%w: %w", ErrStorageUnavailable, err)
	}
	return challenge, nil
}

func newLoginChallenge(ctx context.Context, discovery LoginDiscovery) (LoginChallenge, error) {
	if discovery == nil {
		return LoginChallenge{}, ErrLoginIntegrationUnavailable
	}
	configuration, err := discovery.LoginConfiguration(ctx)
	if err != nil {
		return LoginChallenge{}, fmt.Errorf("%w: %w", ErrLoginIntegrationUnavailable, err)
	}
	return LoginChallenge{
		LoginConfiguration: configuration,
		ContextID:          newValue(),
		Nonce:              newValue(),
		ExpiresAt:          time.Now().UTC().Truncate(time.Microsecond).Add(loginContextLifetime),
	}, nil
}
