-- Expire login, device revocation and Receiver recovery challenges in development snapshots.
SECURITY LABEL FOR anon ON COLUMN pin_glide.identity_auth_contexts.nonce_digest
IS 'MASKED WITH VALUE $$masked$$';

SECURITY LABEL FOR anon ON COLUMN pin_glide.identity_auth_contexts.expires_at
IS 'MASKED WITH VALUE $$2000-01-01 00:00:00+00$$';

SECURITY LABEL FOR anon ON COLUMN pin_glide.identity_auth_contexts.issued_at
IS 'MASKED WITH FUNCTION anon.ternary(issued_at IS NULL, NULL::timestamptz, $$2000-01-01 00:00:00+00$$::timestamptz)';
