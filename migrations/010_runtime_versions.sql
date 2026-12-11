-- ARVEDEPLOY 010: per-project runtime versions. Empty means automatic: Go
-- follows go.mod, Node.js follows .nvmrc, .node-version or package.json
-- engines, and the server's pinned version is used when the repository asks
-- for nothing newer. PHP (FrankenPHP) is only set by hand. Idempotent: the
-- installer re-runs every migration.
ALTER TABLE projects ADD COLUMN IF NOT EXISTS go_version TEXT NOT NULL DEFAULT '';
ALTER TABLE projects ADD COLUMN IF NOT EXISTS node_version TEXT NOT NULL DEFAULT '';
ALTER TABLE projects ADD COLUMN IF NOT EXISTS php_version TEXT NOT NULL DEFAULT '';

INSERT INTO schema_migrations (version) VALUES (10) ON CONFLICT DO NOTHING;
