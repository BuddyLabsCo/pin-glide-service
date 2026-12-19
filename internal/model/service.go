package model

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// Service implements the enabled model configuration read and the temporary
// provider credential issued from it over PostgreSQL.
type Service struct {
	pool          *sql.DB
	provider      Provider
	authenticator Authenticator
}

// NewService composes the model service. A nil provider is a process composed
// without provider credentials: issuance then reports a provider failure
// instead of calling anyone.
func NewService(pool *sql.DB, provider Provider, authenticator Authenticator) *Service {
	return &Service{pool: pool, provider: provider, authenticator: authenticator}
}

// Credentials issues a temporary provider credential from one enabled
// configuration snapshot and rechecks authority after the provider responds.
func (s *Service) Credentials(ctx context.Context, credential string) (Issued, error) {
	if err := s.authenticator.Authenticate(ctx, credential); err != nil {
		return Issued{}, err
	}

	configuration, err := enabledConfiguration(ctx, s.pool)
	if err != nil {
		if errors.Is(err, ErrConfigurationUnavailable) {
			return Issued{}, err
		}
		return Issued{}, fmt.Errorf("%w: %w", ErrStorageUnavailable, err)
	}

	if s.provider == nil {
		return Issued{}, ErrProvider
	}
	issued, err := s.provider.TemporaryKey(ctx, configuration.WorkspaceID)
	if err != nil {
		return Issued{}, err
	}
	if _, err := issued.ExpiresAt.MarshalJSON(); err != nil {
		return Issued{}, fmt.Errorf("%w: provider expiry is outside the supported date-time range", ErrProvider)
	}
	if err := s.authenticator.Authenticate(ctx, credential); err != nil {
		return Issued{}, err
	}
	return Issued{Credential: issued, Configuration: configuration}, nil
}
