ALTER TABLE ai_call_permissions ADD COLUMN IF NOT EXISTS upstream_read_enabled BOOLEAN NOT NULL DEFAULT false;
