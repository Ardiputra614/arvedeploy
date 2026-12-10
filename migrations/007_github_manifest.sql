-- ARVEDEPLOY 007: single-use state for creating the GitHub App from the
-- dashboard (GitHub App manifest flow). Idempotent: the installer re-runs
-- every migration.
ALTER TABLE auth_flows DROP CONSTRAINT IF EXISTS auth_flows_kind_check;
ALTER TABLE auth_flows ADD CONSTRAINT auth_flows_kind_check CHECK (kind IN (
    'web_login', 'device_login', 'app_install', 'app_manifest'
));

INSERT INTO schema_migrations (version) VALUES (7) ON CONFLICT DO NOTHING;
