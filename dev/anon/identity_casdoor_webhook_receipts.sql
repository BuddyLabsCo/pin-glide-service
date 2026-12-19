SECURITY LABEL FOR anon ON COLUMN pin_glide.identity_casdoor_webhook_receipts.record_digest
IS 'MASKED WITH FUNCTION anon.hash(record_digest)';
