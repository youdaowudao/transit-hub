package group_rates

import (
	"errors"
	"testing"
	"time"
)

func TestAIHistoryScopedTransitionAndConfirmationPostgres(t *testing.T) {
	pool := openPostgresTestPool(t)
	svc := NewService(prepareGroupRatesRepository(t, pool))
	ctx := t.Context()
	base := time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC)
	if _, err := pool.Exec(ctx, `INSERT INTO upstream_sites(id,user_id,admin_account_id,base_url,recharge_rate)
		VALUES('site-a','user-a','workspace-a','https://fixture.invalid',1)`); err != nil {
		t.Fatal(err)
	}
	insert := func(id, workspace, group, name string, multiplier float64, first time.Time, last *time.Time, deleted bool) {
		t.Helper()
		if _, err := pool.Exec(ctx, `INSERT INTO group_rate_snapshots
			(id,user_id,admin_account_id,site_id,site_name,group_id,group_name,platform,multiplier,created_at,last_seen_at,deleted)
			VALUES($1,'user-a',$2,'site-a','Flow-node',$3,$4,'sub2api',$5,$6,$7,$8)`,
			id, workspace, group, name, multiplier, first, last, deleted); err != nil {
			t.Fatal(err)
		}
	}
	previousConfirmed := base.Add(75*time.Minute + 22*time.Second)
	firstChange := base.Add(90*time.Minute + 23*time.Second)
	currentConfirmed := base.Add(3 * time.Hour)
	insert("older", "workspace-a", "125", "old-name", 0.1, base.Add(-3*time.Hour), nil, false)
	insert("old", "workspace-a", "125", "GPT UltraFast", 0.15, base.Add(-time.Hour), &previousConfirmed, false)
	insert("current", "workspace-a", "125", "GPT UltraFast", 0.20, firstChange, &currentConfirmed, false)
	insert("outside", "workspace-b", "125", "GPT UltraFast", 9, firstChange, &currentConfirmed, false)

	q := AIHistoryQuery{SiteID: "site-a", GroupID: "125", From: base.Add(89 * time.Minute), To: base.Add(4 * time.Hour), Page: 1, PageSize: 1}
	page, err := svc.AIHistory(ctx, "user-a", "workspace-a", q)
	if err != nil || len(page.Items) != 1 {
		t.Fatalf("history unavailable: page=%+v err=%v", page, err)
	}
	row := page.Items[0]
	if row.Multiplier != 0.20 || row.PreviousMultiplier == nil || *row.PreviousMultiplier != 0.15 ||
		row.PreviousLastConfirmedAt == nil || !row.PreviousLastConfirmedAt.Equal(previousConfirmed) ||
		!row.FirstRecordedAt.Equal(firstChange) || row.CurrentCostRateReference == nil ||
		*row.CurrentCostRateReference != 0.20 || page.HasMore {
		t.Fatalf("wrong transition outside the requested window: %+v", row)
	}
	q.From = base.Add(-4 * time.Hour)
	page, err = svc.AIHistory(ctx, "user-a", "workspace-a", q)
	if err != nil || !page.HasMore || page.NextPage == nil || *page.NextPage != 2 {
		t.Fatalf("history page boundary missing: %+v %v", page, err)
	}
	q.Page = 2
	page, err = svc.AIHistory(ctx, "user-a", "workspace-a", q)
	if err != nil || len(page.Items) != 1 || page.Items[0].Multiplier != 0.15 ||
		page.Items[0].PreviousLastConfirmedAt != nil || page.Items[0].PreviousMultiplier == nil ||
		*page.Items[0].PreviousMultiplier != 0.1 {
		t.Fatalf("legacy observation was filled in or preceding row lost: %+v %v", page, err)
	}

	deleteTime := base.Add(4 * time.Hour)
	insert("deleted", "workspace-a", "125", "GPT UltraFast", 0.25, base.Add(3*time.Hour+time.Minute), &deleteTime, true)
	q.Page, q.To = 1, base.Add(5*time.Hour)
	page, err = svc.AIHistory(ctx, "user-a", "workspace-a", q)
	if err != nil || len(page.Items) != 1 || !page.Items[0].Deleted || page.Items[0].LastConfirmedAt != nil ||
		page.Items[0].RecordedUpdatedAt == nil || !page.Items[0].RecordedUpdatedAt.Equal(deleteTime) {
		t.Fatalf("deletion was mistaken for a confirmation: %+v %v", page, err)
	}
	restoredTime := base.Add(4*time.Hour + 30*time.Minute)
	insert("restored", "workspace-a", "125", "GPT UltraFast", 0.30, restoredTime, &restoredTime, false)
	page, err = svc.AIHistory(ctx, "user-a", "workspace-a", q)
	if err != nil || len(page.Items) != 1 || page.Items[0].PreviousMultiplier == nil ||
		*page.Items[0].PreviousMultiplier != 0.25 || page.Items[0].PreviousLastConfirmedAt != nil {
		t.Fatalf("previous deleted row was mistaken for a confirmation: %+v %v", page, err)
	}
	q.GroupID, q.GroupName = "", "GPT UltraFast"
	page, err = svc.AIHistory(ctx, "user-a", "workspace-a", q)
	if err != nil || len(page.Items) != 1 || page.Items[0].GroupID != "125" {
		t.Fatalf("unique old group name failed: %+v %v", page, err)
	}
	insert("ambiguous", "workspace-a", "126", "GPT UltraFast", 1, firstChange, &currentConfirmed, false)
	if _, err := svc.AIHistory(ctx, "user-a", "workspace-a", q); !errors.Is(err, ErrAIHistoryAmbiguous) {
		t.Fatal("ambiguous name selected a group")
	}
	q.GroupID, q.GroupName = "125", ""
	if _, err := pool.Exec(ctx, `DELETE FROM upstream_sites WHERE id='site-a'`); err != nil {
		t.Fatal(err)
	}
	page, err = svc.AIHistory(ctx, "user-a", "workspace-a", q)
	if err != nil || len(page.Items) != 1 || page.Items[0].CurrentRechargeRate != nil || page.Items[0].CurrentCostRateReference != nil {
		t.Fatal("missing current recharge rate was fabricated")
	}
	page, err = svc.AIHistory(ctx, "user-a", "other-workspace", q)
	if err != nil || len(page.Items) != 0 {
		t.Fatal("cross-workspace history exposed")
	}
}
