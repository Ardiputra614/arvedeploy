-- ARVEDEPLOY 013: optional authenticator code (TOTP) for password logins.
-- totp_secret is AES-256-GCM ciphertext under the master key. It is set while
-- the owner is still confirming the first code; only totp_enabled makes the
-- login ask for one. totp_last_step stops a code from being used twice.
-- Idempotent: the installer re-runs every migration.
ALTER TABLE users ADD COLUMN IF NOT EXISTS totp_secret BYTEA;
ALTER TABLE users ADD COLUMN IF NOT EXISTS totp_enabled BOOLEAN NOT NULL DEFAULT FALSE;
ALTER TABLE users ADD COLUMN IF NOT EXISTS totp_last_step BIGINT NOT NULL DEFAULT 0;

INSERT INTO schema_migrations (version) VALUES (13) ON CONFLICT DO NOTHING;
