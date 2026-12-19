SECURITY LABEL FOR anon ON COLUMN pin_glide.identity_accounts.issuer
IS 'MASKED WITH FUNCTION anon.ternary(issuer IS NULL, NULL::text, $$https://example.invalid$$::text)';

SECURITY LABEL FOR anon ON COLUMN pin_glide.identity_accounts.subject
IS 'MASKED WITH FUNCTION anon.ternary(subject IS NULL, NULL::uuid, anon.dummy_uuidv4()::uuid)';
