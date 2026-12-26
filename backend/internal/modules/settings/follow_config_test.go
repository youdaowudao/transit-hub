package settings

import (
	"encoding/json"
	"errors"
	"testing"
	"transithub/backend/internal/shared/workspacescope"
)

func TestConnectionFollowSettingsPostgres(t *testing.T) {
	db, scope, _ := absorbStrategyStore(t)
	ctx := t.Context()
	if _, err := db.Exec(ctx, "ALTER TABLE admin_accounts ADD COLUMN platform text NOT NULL DEFAULT 'sub2api'"); err != nil {
		t.Fatal(err)
	}
	s := absorbStrategyService(db)
	initial, err := s.AccountSyncWorkspace(ctx, scope, true)
	if err != nil || !initial.Enabled || initial.IntervalMinutes != 30 {
		t.Fatalf("existing workspace default: %+v err=%v", initial.MainAccountSyncConfig, err)
	}
	absorbSaveRoot(t, db, `{"mainAccountCheck":{"enabled":false},"retain":{"n":123}}`)
	cfg := MainAccountSyncConfig{Enabled: false, IntervalMinutes: 360}
	if err = s.saveInventoryScheduleConfig(ctx, scope, "mainAccountSync", cfg); err != nil {
		t.Fatal(err)
	}
	scheduled, err := s.ListAccountSyncWorkspaces(ctx)
	if err != nil || len(scheduled) != 1 || scheduled[0].MainAccountSyncConfig != cfg {
		t.Fatal("scheduler could not read saved schedule")
	}
	cfg.Enabled = true
	cfg.IntervalMinutes = 10
	if err = s.saveInventoryScheduleConfig(ctx, scope, "mainAccountSync", cfg); err != nil {
		t.Fatal(err)
	}
	var n int
	var checking bool
	if err = db.QueryRow(ctx, `SELECT (settings->'retain'->>'n')::int,(settings->'mainAccountCheck'->>'enabled')::bool FROM strategy_settings WHERE user_id=$1 AND admin_account_id=$2`, scope.UserID, scope.AdminAccountID).Scan(&n, &checking); err != nil || n != 123 || checking {
		t.Fatal("unrelated scheduler changed")
	}
	other := scope
	other.CreatedAt = "2025-01-01T01:00:00Z"
	if err = s.saveInventoryScheduleConfig(ctx, other, "mainAccountSync", cfg); !errors.Is(err, workspacescope.ErrChanged) {
		t.Fatal("stale save accepted")
	}
	for _, raw := range []string{`{"enabled":true,"intervalMinutes":9}`, `{"enabled":false,"intervalMinutes":361}`, `{"intervalMinutes":30}`, `{"enabled":true,"intervalMinutes":30.1}`} {
		if !json.Valid([]byte(raw)) {
			t.Fatal("invalid fixture")
		}
		if _, err = decodeAccountSync([]byte(raw)); err == nil {
			t.Error("bad sync config accepted")
		}
	}
}
