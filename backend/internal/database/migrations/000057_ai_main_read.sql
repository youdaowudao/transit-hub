ALTER TABLE ai_call_permissions ADD COLUMN IF NOT EXISTS main_read_enabled BOOLEAN NOT NULL DEFAULT false;
ALTER TABLE ai_call_permissions ADD COLUMN IF NOT EXISTS main_read_details_enabled BOOLEAN NOT NULL DEFAULT false;
ALTER TABLE ai_call_permissions ADD COLUMN IF NOT EXISTS main_read_details_origin TEXT NOT NULL DEFAULT '';
