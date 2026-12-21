-- The first Caddy release defaulted the new permission off. Enable it on
-- upgrade; the existing IP and explicit log-source scope still gate access.
ALTER TABLE ai_call_permissions ALTER COLUMN caddy_read_enabled SET DEFAULT true;
UPDATE ai_call_permissions SET caddy_read_enabled=true WHERE NOT caddy_read_enabled;
ALTER TABLE ai_call_permissions ADD COLUMN IF NOT EXISTS caddy_source_config TEXT NOT NULL DEFAULT '';
