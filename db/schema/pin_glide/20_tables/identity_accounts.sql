CREATE TABLE IF NOT EXISTS pin_glide.identity_accounts (
    id text NOT NULL,
    provider text,
    app_id text,
    open_id text,
    union_id text,
    nickname text,
    avatar_url text,
    created_at timestamptz NOT NULL DEFAULT now(),
    issuer text,
    subject uuid,
    disabled_at timestamptz,
    CONSTRAINT pk_identity_accounts PRIMARY KEY (id),
    CONSTRAINT chk_identity_accounts_provider CHECK (
        provider IN ('wechat', 'qq')
    ),
    CONSTRAINT chk_identity_accounts_identity CHECK (
        (issuer IS NOT NULL AND subject IS NOT NULL)
        OR (issuer IS NULL AND subject IS NULL AND provider IS NOT NULL)
    ),
    CONSTRAINT chk_identity_accounts_legacy_identity CHECK (
        (provider IS NULL AND app_id IS NULL AND open_id IS NULL)
        OR (provider IS NOT NULL AND app_id IS NOT NULL AND open_id IS NOT NULL)
    )
);

CREATE UNIQUE INDEX IF NOT EXISTS
uidx_identity_accounts_provider_app_id_open_id
ON pin_glide.identity_accounts (provider, app_id, open_id);

CREATE UNIQUE INDEX IF NOT EXISTS uidx_identity_accounts_issuer_subject
ON pin_glide.identity_accounts (issuer, subject);

COMMENT ON TABLE pin_glide.identity_accounts
IS 'Configuration Data: one Account per provider identity, no cleanup.';
COMMENT ON COLUMN pin_glide.identity_accounts.id
IS 'Internal opaque Account identifier issued by the service.';
COMMENT ON COLUMN pin_glide.identity_accounts.provider
IS 'Legacy identity provider namespace (wechat or qq).';
COMMENT ON COLUMN pin_glide.identity_accounts.app_id
IS 'Legacy provider application ID.';
COMMENT ON COLUMN pin_glide.identity_accounts.open_id
IS 'Legacy provider OpenID.';
COMMENT ON COLUMN pin_glide.identity_accounts.union_id
IS 'Optional provider UnionID, recorded only; it never merges Accounts.';
COMMENT ON COLUMN pin_glide.identity_accounts.nickname
IS 'Legacy QQ display nickname.';
COMMENT ON COLUMN pin_glide.identity_accounts.avatar_url
IS 'Legacy QQ avatar URL.';
COMMENT ON COLUMN pin_glide.identity_accounts.issuer
IS 'Issuer of the verified Casdoor identity.';
COMMENT ON COLUMN pin_glide.identity_accounts.subject
IS 'Stable UUID of the verified Casdoor identity.';
COMMENT ON COLUMN pin_glide.identity_accounts.disabled_at
IS 'When an authoritative lookup disabled access; NULL while active.';
COMMENT ON COLUMN pin_glide.identity_accounts.created_at
IS 'When the Account was first created.';
