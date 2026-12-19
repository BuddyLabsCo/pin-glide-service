CREATE TABLE IF NOT EXISTS pin_glide.identity_auth_contexts (
    id text NOT NULL,
    nonce_digest text NOT NULL,
    purpose text NOT NULL,
    expires_at timestamptz NOT NULL,
    consumed_at timestamptz,
    CONSTRAINT pk_identity_auth_contexts PRIMARY KEY (id),
    CONSTRAINT chk_identity_auth_contexts_purpose CHECK (purpose = 'login')
);

CREATE INDEX IF NOT EXISTS idx_identity_auth_contexts_expires_at
ON pin_glide.identity_auth_contexts (expires_at);

COMMENT ON TABLE pin_glide.identity_auth_contexts
IS 'Transaction Data: short-lived OIDC proof contexts, clock on expires_at.';
COMMENT ON COLUMN pin_glide.identity_auth_contexts.id
IS 'Opaque Service-issued context identifier returned to the Sender.';
COMMENT ON COLUMN pin_glide.identity_auth_contexts.nonce_digest
IS 'Digest of the nonce expected in the verified identity proof.';
COMMENT ON COLUMN pin_glide.identity_auth_contexts.purpose
IS 'Operation that may consume this proof context.';
COMMENT ON COLUMN pin_glide.identity_auth_contexts.expires_at
IS 'Deadline for using this proof context.';
COMMENT ON COLUMN pin_glide.identity_auth_contexts.consumed_at
IS 'Time the proof was consumed, or null while it remains unused.';
