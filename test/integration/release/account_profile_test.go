//go:build integration

package release_test

import (
	"os"
	"path/filepath"
	"testing"
)

// Removing the cached profile columns preserves Account identity and access records.
func TestAccountProfileSchemaUpgradePreservesIdentity(t *testing.T) {
	root, work, bin, pool, dsn := releaseDatabase(t)
	process := releaseProcess{work: work, bin: bin, dsn: dsn, version: "1.0.1", initial: "true", retry: "false"}
	writeWorkFile(t, work, "db/migrations/order.txt", "")
	process.migrate(t, true, "complete")
	exec := func(query string) { t.Helper(); _, err := pool.Exec(query); must(t, err) }
	exec(`ALTER TABLE pin_glide.identity_accounts ADD COLUMN nickname text, ADD COLUMN avatar_url text`)
	exec(`INSERT INTO pin_glide.identity_accounts (id, provider, app_id, open_id, nickname, avatar_url)
		VALUES ('legacy-account', 'qq', 'app', 'openid', 'Cached name', 'https://profile.example.test/avatar')`)
	exec(`INSERT INTO pin_glide.identity_sender_registrations (id, account_id, device_name)
		VALUES ('legacy-sender', 'legacy-account', 'Legacy Sender')`)
	exec(`INSERT INTO pin_glide.identity_receiver_registrations (id, account_id, state)
		VALUES ('legacy-receiver', 'legacy-account', 'active')`)
	exec(`INSERT INTO pin_glide.identity_credentials (sender_id, family_id, scope, token_digest, expires_at)
		VALUES ('legacy-sender', 'legacy-family', 'uploader', 'legacy-U', now() + interval '1 hour')`)
	exec(`INSERT INTO pin_glide.identity_receiver_credentials (receiver_id, generation, token_digest)
		VALUES ('legacy-receiver', 1, 'legacy-R')`)
	exec(`INSERT INTO pin_glide.pairing_pairings (id, sender_id, receiver_id, state, activated_at)
		VALUES ('legacy-pairing', 'legacy-sender', 'legacy-receiver', 'active', now())`)
	const migration = "db/migrations/pin_glide/issue_133_1_drop_cached_profiles.sql"
	sql, err := os.ReadFile(filepath.Join(root, migration))
	must(t, err)
	writeWorkFile(t, work, migration, string(sql))
	writeWorkFile(t, work, "db/migrations/order.txt", migration+"\n")
	process.initial, process.version = "false", "1.0.2"
	process.migrate(t, true, "complete")
	var count int
	must(t, pool.QueryRow(`SELECT count(*) FROM information_schema.columns
		WHERE table_schema = 'pin_glide' AND table_name = 'identity_accounts'
		AND column_name IN ('nickname', 'avatar_url')`).Scan(&count))
	if count != 0 {
		t.Fatal("upgrade retained cached profile columns")
	}
	must(t, pool.QueryRow(`SELECT count(*) FROM pin_glide.pairing_pairings p
		JOIN pin_glide.identity_sender_registrations s ON s.id = p.sender_id
		JOIN pin_glide.identity_accounts a ON a.id = s.account_id
		JOIN pin_glide.identity_receiver_registrations r ON r.id = p.receiver_id
		JOIN pin_glide.identity_credentials u ON u.sender_id = s.id
		JOIN pin_glide.identity_receiver_credentials c ON c.receiver_id = r.id
		WHERE p.id = 'legacy-pairing' AND p.state = 'active' AND s.state = 'active' AND r.state = 'active'
		AND r.account_id = a.id AND a.id = 'legacy-account'
		AND a.provider = 'qq' AND a.app_id = 'app' AND a.open_id = 'openid'
		AND u.token_digest = 'legacy-U' AND u.revoked_at IS NULL AND u.expires_at > now()
		AND c.token_digest = 'legacy-R' AND c.revoked_at IS NULL AND c.generation = 1`).Scan(&count))
	if count != 1 {
		t.Fatal("upgrade changed existing identities, Pairing or credentials")
	}
}
