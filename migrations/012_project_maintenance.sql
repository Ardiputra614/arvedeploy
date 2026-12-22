-- ARVEDEPLOY 012: per-project maintenance mode. While true, nginx answers the
-- project's domains with a 503 maintenance page. Idempotent: the installer
-- re-runs every migration.
ALTER TABLE projects ADD COLUMN IF NOT EXISTS maintenance BOOLEAN NOT NULL DEFAULT FALSE;

INSERT INTO schema_migrations (version) VALUES (12) ON CONFLICT DO NOTHING;
