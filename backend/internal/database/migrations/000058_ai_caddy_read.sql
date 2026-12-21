-- rollback-safe: additive
ALTER TABLE ai_call_permissions ADD COLUMN IF NOT EXISTS caddy_read_enabled BOOLEAN NOT NULL DEFAULT false;
