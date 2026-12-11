-- Stop a queued or running deployment from the dashboard. The API records the
-- request here; the worker sees it, stops the build or candidate process and
-- marks the deployment CANCELLED. The active release is never touched.
ALTER TABLE deployments ADD COLUMN IF NOT EXISTS cancel_requested_at TIMESTAMPTZ;

INSERT INTO schema_migrations (version) VALUES (8) ON CONFLICT DO NOTHING;
