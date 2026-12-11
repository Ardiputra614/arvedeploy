-- ARVEDEPLOY 009: server settings changed from the dashboard, such as the
-- Let's Encrypt contact email. A value in /etc/arvedeploy/arvedeploy.env
-- still wins over the one stored here. Idempotent: the installer re-runs
-- every migration.
CREATE TABLE IF NOT EXISTS settings (
    key TEXT PRIMARY KEY,
    value TEXT NOT NULL,
    updated_by TEXT NOT NULL DEFAULT '',
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

INSERT INTO schema_migrations (version) VALUES (9) ON CONFLICT DO NOTHING;
