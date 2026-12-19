CREATE TABLE IF NOT EXISTS pin_glide.identity_auth_contexts (
    id text NOT NULL,
    nonce_digest text NOT NULL,
    purpose text NOT NULL,
    expires_at timestamptz NOT NULL,
    consumed_at timestamptz,
    account_id text,
    sender_id text,
    device_id text,
    pairing_session_id text,
    issued_at timestamptz,
    CONSTRAINT pk_identity_auth_contexts PRIMARY KEY (id),
    CONSTRAINT chk_identity_auth_contexts_purpose CHECK (
        (
            purpose = 'login'
            AND account_id IS NULL
            AND sender_id IS NULL
            AND device_id IS NULL
            AND pairing_session_id IS NULL
            AND issued_at IS NULL
        )
        OR (
            purpose = 'revoke_device'
            AND account_id IS NOT NULL
            AND sender_id IS NOT NULL
            AND device_id IS NOT NULL
            AND pairing_session_id IS NULL
            AND issued_at IS NULL
        )
        OR (
            purpose = 'recover_receiver'
            AND account_id IS NOT NULL
            AND sender_id IS NOT NULL
            AND device_id IS NOT NULL
            AND pairing_session_id IS NOT NULL
            AND issued_at IS NOT NULL
        )
    )
);

CREATE INDEX IF NOT EXISTS idx_identity_auth_contexts_expires_at
ON pin_glide.identity_auth_contexts (expires_at);

CREATE INDEX IF NOT EXISTS idx_identity_auth_contexts_account_id
ON pin_glide.identity_auth_contexts (account_id)
WHERE account_id IS NOT NULL AND consumed_at IS NULL;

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
COMMENT ON COLUMN pin_glide.identity_auth_contexts.account_id
IS 'Account bound to an owner action.';
COMMENT ON COLUMN pin_glide.identity_auth_contexts.sender_id
IS 'Acting Sender bound to an owner action.';
COMMENT ON COLUMN pin_glide.identity_auth_contexts.device_id
IS 'Exact Device Registration targeted by the owner action.';
COMMENT ON COLUMN pin_glide.identity_auth_contexts.pairing_session_id
IS 'Exact Pairing Session authorized by a Receiver recovery.';
COMMENT ON COLUMN pin_glide.identity_auth_contexts.issued_at
IS 'Creation time of a recovery challenge.';
