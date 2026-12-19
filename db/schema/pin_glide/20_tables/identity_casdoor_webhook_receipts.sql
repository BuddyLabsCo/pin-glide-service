CREATE TABLE IF NOT EXISTS pin_glide.identity_casdoor_webhook_receipts (
    record_digest text NOT NULL,
    completed_at timestamptz NOT NULL,
    CONSTRAINT pk_identity_casdoor_webhook_receipts PRIMARY KEY (record_digest)
);

CREATE INDEX IF NOT EXISTS idx_identity_casdoor_webhook_receipts_completed_at
ON pin_glide.identity_casdoor_webhook_receipts (completed_at);

COMMENT ON TABLE pin_glide.identity_casdoor_webhook_receipts
IS 'Transaction Data: Casdoor Webhook receipts, clock on completed_at.';
COMMENT ON COLUMN pin_glide.identity_casdoor_webhook_receipts.record_digest
IS 'Digest of the Casdoor issuer, Organization and audit record ID.';
COMMENT ON COLUMN pin_glide.identity_casdoor_webhook_receipts.completed_at
IS 'Time the delivery was reconciled.';
