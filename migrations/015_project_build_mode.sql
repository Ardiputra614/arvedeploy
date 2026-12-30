-- ARVEDEPLOY 015: where a project is built. 'server' builds on this server
-- (every existing project stays on it); 'github' waits for a GitHub Actions
-- workflow to send the finished build. Idempotent: the installer re-runs
-- every migration.
ALTER TABLE projects ADD COLUMN IF NOT EXISTS build_mode TEXT NOT NULL DEFAULT 'server';
ALTER TABLE projects DROP CONSTRAINT IF EXISTS projects_build_mode_check;
ALTER TABLE projects ADD CONSTRAINT projects_build_mode_check CHECK (build_mode IN ('server', 'github'));

INSERT INTO schema_migrations (version) VALUES (15) ON CONFLICT DO NOTHING;
