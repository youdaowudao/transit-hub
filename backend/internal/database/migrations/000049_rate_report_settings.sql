ALTER TABLE site_notification_preferences
 ADD COLUMN IF NOT EXISTS rate_enabled boolean NOT NULL DEFAULT true,
 ADD COLUMN IF NOT EXISTS rate_start_minute smallint NOT NULL DEFAULT 540,
 ADD COLUMN IF NOT EXISTS rate_end_minute smallint NOT NULL DEFAULT 1440,
 ADD COLUMN IF NOT EXISTS rate_interval_hours smallint NOT NULL DEFAULT 4,
 ADD COLUMN IF NOT EXISTS rate_shown_through timestamptz;
DO $$ BEGIN
 IF NOT EXISTS (SELECT 1 FROM pg_constraint WHERE conrelid='site_notification_preferences'::regclass AND conname='rate_report_schedule_check') THEN
  ALTER TABLE site_notification_preferences ADD CONSTRAINT rate_report_schedule_check CHECK (
   rate_start_minute >= 0 AND rate_start_minute < rate_end_minute AND rate_end_minute <= 1440
   AND rate_interval_hours BETWEEN 1 AND 24
  );
 END IF;
END $$;
