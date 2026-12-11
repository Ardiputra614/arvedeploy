-- ARVEDEPLOY 011: live deployment progress. phase is the step a running
-- deployment is on (prepare, checkout, build, start, health_check, switch,
-- verify) and stays on the step where it failed. commit_message is the first
-- line of the pushed commit's message when GitHub sent one. Idempotent: the
-- installer re-runs every migration.
ALTER TABLE deployments ADD COLUMN IF NOT EXISTS phase TEXT NOT NULL DEFAULT '';
ALTER TABLE deployments ADD COLUMN IF NOT EXISTS commit_message TEXT NOT NULL DEFAULT '';

INSERT INTO schema_migrations (version) VALUES (11) ON CONFLICT DO NOTHING;
