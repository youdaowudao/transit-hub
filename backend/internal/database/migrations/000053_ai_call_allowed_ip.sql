-- Existing switches remain saved. Until an IP is configured, calls are denied.
ALTER TABLE ai_call_permissions ADD COLUMN IF NOT EXISTS allowed_ip TEXT NOT NULL DEFAULT '';
