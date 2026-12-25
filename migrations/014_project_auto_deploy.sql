-- ARVEDEPLOY 014: per-project auto deploy. While true, a push to the project's
-- branch deploys it; while false, only a manual deploy does. Existing projects
-- stay on. Idempotent: the installer re-runs every migration.
ALTER TABLE projects ADD COLUMN IF NOT EXISTS auto_deploy BOOLEAN NOT NULL DEFAULT TRUE;

INSERT INTO schema_migrations (version) VALUES (14) ON CONFLICT DO NOTHING;
