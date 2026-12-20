-- Select the source IP according to the deployment's connection method.
ALTER TABLE ai_call_permissions ADD COLUMN IF NOT EXISTS ip_source TEXT NOT NULL DEFAULT 'direct';
