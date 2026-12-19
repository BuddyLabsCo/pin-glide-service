-- Expire both login and owner challenges in development snapshots.
SECURITY LABEL FOR anon ON COLUMN pin_glide.identity_auth_contexts.nonce_digest
IS 'MASKED WITH VALUE $$masked$$';

SECURITY LABEL FOR anon ON COLUMN pin_glide.identity_auth_contexts.expires_at
IS 'MASKED WITH VALUE $$2000-01-01 00:00:00+00$$';
