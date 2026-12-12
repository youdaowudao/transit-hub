package migrations

import (
	"strings"
	"testing"

	"transithub/backend/internal/modules/notifications"
)

func TestRateInboxMigrationPreservesNotificationSettings(t *testing.T) {
	migration, err := migrationFiles.ReadFile("000049_rate_report_settings.sql")
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(migration)) != strings.TrimSpace(notifications.RateReportSchemaSQL) {
		t.Fatal("runtime schema differs from migration 49")
	}
	pool := openMigrationPostgresPool(t)
	ctx := t.Context()
	if _, err := pool.Exec(ctx, notifications.SchemaSQL); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO site_notification_preferences(user_id,admin_account_id,poll_interval_seconds,updated_at) VALUES('user','admin',540,'2025-01-01 00:00Z')`); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err := pool.Exec(ctx, string(migration)); err != nil {
			t.Fatal(err)
		}
	}
	var valid bool
	if err := pool.QueryRow(ctx, `SELECT poll_interval_seconds=540 AND updated_at='2025-01-01 00:00Z' AND rate_enabled AND rate_start_minute=540 AND rate_end_minute=1440 AND rate_interval_hours=4 AND rate_shown_through IS NULL FROM site_notification_preferences`).Scan(&valid); err != nil || !valid {
		t.Fatalf("missing defaults or old polling preference changed: %v", err)
	}
	for _, value := range []string{"rate_start_minute=-1", "rate_start_minute=1440", "rate_end_minute=540", "rate_end_minute=1441", "rate_interval_hours=0", "rate_interval_hours=25"} {
		if _, err := pool.Exec(ctx, `UPDATE site_notification_preferences SET `+value); err == nil {
			t.Fatalf("accepted invalid schedule %s", value)
		}
	}
	if _, err := pool.Exec(ctx, `UPDATE site_notification_preferences SET rate_enabled=false, rate_interval_hours=6`); err != nil {
		t.Fatal(err)
	}
	if err := notifications.NewRepository(pool).EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `SELECT NOT rate_enabled AND rate_interval_hours=6 FROM site_notification_preferences`).Scan(&valid); err != nil || !valid {
		t.Fatalf("startup reset saved settings: %v", err)
	}
}
