-- Keep the old group-derived protocol for already queued tasks (and old writers).
-- New tasks always insert their explicitly captured non-credential options.
ALTER TABLE ai_detection_tasks ADD COLUMN IF NOT EXISTS detection_options JSONB NOT NULL DEFAULT '{"protocol":"group"}';
-- Record the group context separately from the protocol actually used by a report.
ALTER TABLE chanshui_tasks ADD COLUMN IF NOT EXISTS context_protocol TEXT NOT NULL DEFAULT '';
