ALTER TABLE connection_health_target_action_states ADD COLUMN IF NOT EXISTS accepted_main_status text NOT NULL DEFAULT '' CHECK (accepted_main_status IN ('','active','inactive'));
