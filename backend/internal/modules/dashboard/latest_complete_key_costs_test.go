package dashboard

import (
	"context"
	"reflect"
	"testing"
	"time"

	"transithub/backend/internal/modules/upstream"
	"transithub/backend/internal/shared/businesstime"
)

func keyCostRunFixture(id, date, siteID string, complete bool, observed time.Time, items ...UpstreamKeyDailyCost) UpstreamKeyCostRun {
	run := UpstreamKeyCostRun{
		ID: id, SnapshotRunID: id + "-snapshot", UserID: "user-1", AdminAccountID: "workspace-1", BusinessDate: date, SiteID: siteID,
		Complete: complete, Quality: KeyCostQualityComplete, ObservedAt: observed, UsageTimezone: businesstime.Timezone,
	}
	for _, item := range items {
		item.RunID, item.UserID, item.AdminAccountID, item.BusinessDate, item.SiteID, item.ObservedAt = id, "user-1", "workspace-1", date, siteID, observed
		run.Items = append(run.Items, item)
		run.KeyTotalCents += item.AdjustedCostCents
	}
	run.SiteTotalCents = run.KeyTotalCents
	return run
}

func TestLatestCompleteKeyCostsBySiteReturnsNewestCompleteRunPerSite(t *testing.T) {
	pool := accountAssetTestPool(t)
	ctx := context.Background()
	repo := NewMetricsRepository(pool)
	if err := repo.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	base := time.Date(2031, 2, 3, 4, 0, 0, 0, time.UTC)
	runs := []UpstreamKeyCostRun{
		// site-a：11-30 与 12-02 都完整，应取最新业务日 12-02。
		keyCostRunFixture("a-1130", "2031-01-30", "site-a", true, base, UpstreamKeyDailyCost{KeyID: "k1", KeyName: "旧", AdjustedCostCents: 100, Status: "ok"}),
		keyCostRunFixture("a-0202", "2031-02-02", "site-a", true, base,
			UpstreamKeyDailyCost{KeyID: "k1", KeyName: "甲", AdjustedCostCents: 300, Status: "ok"},
			UpstreamKeyDailyCost{KeyID: "k2", KeyName: "乙", AdjustedCostCents: 700, Status: "merged"}),
		// 同一天不完整的更新记录必须被忽略。
		keyCostRunFixture("a-0202-incomplete", "2031-02-02", "site-a", false, base.Add(time.Hour), UpstreamKeyDailyCost{KeyID: "k1", KeyName: "甲", AdjustedCostCents: 1, Status: "ok"}),
		// site-b：同一天两份完整记录，取观测时间更晚的一份。
		keyCostRunFixture("b-early", "2031-02-01", "site-b", true, base, UpstreamKeyDailyCost{KeyID: "k9", KeyName: "早", AdjustedCostCents: 50, Status: "ok"}),
		keyCostRunFixture("b-late", "2031-02-01", "site-b", true, base.Add(time.Hour), UpstreamKeyDailyCost{KeyID: "k9", KeyName: "晚", AdjustedCostCents: 80, Status: "ok"}),
		// site-c：只有范围之外的记录。
		keyCostRunFixture("c-old", "2031-01-01", "site-c", true, base, UpstreamKeyDailyCost{KeyID: "k5", AdjustedCostCents: 10, Status: "ok"}),
		// site-d：没有被请求。
		keyCostRunFixture("d-1", "2031-02-02", "site-d", true, base, UpstreamKeyDailyCost{KeyID: "k7", AdjustedCostCents: 10, Status: "ok"}),
	}
	if err := repo.SaveUpstreamKeyCostRuns(ctx, runs); err != nil {
		t.Fatal(err)
	}
	items, err := repo.LatestCompleteKeyCostsBySite(ctx, "user-1", "workspace-1", "2031-01-27", "2031-02-02", []string{"site-a", "site-b", "site-c"})
	if err != nil {
		t.Fatal(err)
	}
	type row struct {
		date, key, name string
		cents           int64
		status          string
	}
	got := map[string][]row{}
	for _, item := range items {
		got[item.SiteID] = append(got[item.SiteID], row{item.BusinessDate, item.KeyID, item.KeyName, item.Cents, item.Status})
	}
	if len(got["site-a"]) != 2 || got["site-a"][0] != (row{"2031-02-02", "k1", "甲", 300, "ok"}) || got["site-a"][1] != (row{"2031-02-02", "k2", "乙", 700, "merged"}) {
		t.Fatalf("site-a=%+v", got["site-a"])
	}
	if len(got["site-b"]) != 1 || got["site-b"][0].name != "晚" || got["site-b"][0].cents != 80 {
		t.Fatalf("site-b=%+v", got["site-b"])
	}
	if len(got["site-c"]) != 0 || len(got["site-d"]) != 0 {
		t.Fatalf("范围外和未请求的站点不应返回：%+v", got)
	}
	other, err := repo.LatestCompleteKeyCostsBySite(ctx, "user-1", "workspace-2", "2031-01-27", "2031-02-02", []string{"site-a"})
	if err != nil || len(other) != 0 {
		t.Fatalf("其他工作区不应读到记录：%+v err=%v", other, err)
	}
	empty, err := repo.LatestCompleteKeyCostsBySite(ctx, "user-1", "workspace-1", "2031-01-27", "2031-02-02", nil)
	if err != nil || len(empty) != 0 {
		t.Fatalf("没有站点时返回空：%+v err=%v", empty, err)
	}
}

func TestPartialDailySettlementPreservesAccountSnapshotAndUpdatesCompleteSiteCosts(t *testing.T) {
	pool := accountAssetTestPool(t)
	ctx := t.Context()
	repo := NewMetricsRepository(pool)
	if err := repo.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `CREATE TABLE admin_accounts(id text PRIMARY KEY,user_id text NOT NULL); INSERT INTO admin_accounts VALUES('workspace-1','user-1')`); err != nil {
		t.Fatal(err)
	}
	businessDay := time.Date(2031, 2, 2, 0, 0, 0, 0, time.UTC)
	date := businessDay.Format("2006-01-02")
	before := businessDay.Add(12 * time.Hour)
	after := businessDay.Add(24 * time.Hour)
	snapshot := DailySnapshot{ID: "expense-snapshot", UserID: "user-1", AdminAccountID: "workspace-1",
		Date: businessDay, CreatedAt: before, TodayProfit: ptrF64(100), SnapshotSource: SnapshotSourceLiveCache}
	if err := repo.Upsert(ctx, snapshot); err != nil {
		t.Fatal(err)
	}
	batch := repositoryTestBatch("account-batch", "fee-cutoff", before)
	batch.PurchaseDate, batch.RecognitionStartDate, batch.StatsMode = date, date, StatsModeAutomatic
	batch.RecognitionMode = RecognitionModeQuota
	asset := repositoryTestAsset("account", batch.ID, "已保存账号", 1000, before)
	asset.RecognitionStartDate, asset.StatsMode, asset.RecognitionMode = date, StatsModeAutomatic, RecognitionModeQuota
	asset.QuotaTotalMicros = int64Pointer(100_000_000)
	if _, err := repo.CreateAccountBatch(ctx, batch, []AccountAsset{asset}, nil, nil); err != nil {
		t.Fatal(err)
	}
	earlier := []UpstreamKeyCostRun{
		keyCostRunFixture("a-manual", date, "site-a", true, before, UpstreamKeyDailyCost{KeyID: "one", AdjustedCostCents: 3000, Status: "ok"}),
		keyCostRunFixture("b-manual", date, "site-b", true, before, UpstreamKeyDailyCost{KeyID: "two", AdjustedCostCents: 1000, Status: "ok"}),
	}
	for index := range earlier {
		earlier[index].SnapshotRunID = "manual-snapshot"
	}
	accountStat := buildAutomaticAccountDailyStat(AutomaticAccountTarget{Asset: asset}, earlier[0], UpstreamKeyDailyCost{
		RawAmountMicros: 30_000_000, AdjustedCostCents: 3000,
	}, date, 5000, before)
	accountStat.UserID, accountStat.AdminAccountID = "user-1", "workspace-1"
	if err := repo.PublishAccountStatsRefresh(ctx, earlier, []AccountDailyStat{accountStat}); err != nil {
		t.Fatal(err)
	}
	nextDate := after.Format("2006-01-02")
	beforeStats, err := repo.listAccountDailyStats(ctx, "user-1", "workspace-1", asset.ID, nextDate)
	if err != nil || len(beforeStats) != 1 || beforeStats[0].RecognizedCostCents != 300 ||
		beforeStats[0].ReplacementDeductionCents == nil || *beforeStats[0].ReplacementDeductionCents != 3000 {
		t.Fatalf("initial account record=%+v err=%v", beforeStats, err)
	}
	attempts := []SiteDailyCost{
		{ID: "cost-a", UserID: "user-1", AdminAccountID: "workspace-1", Date: businessDay, SiteID: "site-a", SiteName: "站点甲",
			Platform: "newapi", RechargeRate: 1, RawCost: ptrF64(45), AdjustedCost: ptrF64(45), Status: "ok", Source: "dated_query",
			ObservedAt: &after, LastAttemptStatus: "ok", LastAttemptAt: &after, LastAttemptRunID: "daily"},
		{ID: "cost-b", UserID: "user-1", AdminAccountID: "workspace-1", Date: businessDay, SiteID: "site-b", SiteName: "站点乙",
			Platform: "newapi", RechargeRate: 1, Status: "missing", Source: "none",
			LastAttemptStatus: "failed", LastAttemptAt: &after, LastAttemptRunID: "daily"},
	}
	for _, site := range attempts {
		if err := repo.upsertDailyCostTarget(ctx, pool, site); err != nil {
			t.Fatal(err)
		}
	}
	daily := []UpstreamKeyCostRun{
		keyCostRunFixture("a-daily", date, "site-a", true, after, UpstreamKeyDailyCost{KeyID: "one", AdjustedCostCents: 4500, Status: "ok"}),
		keyCostRunFixture("b-daily", date, "site-b", false, after),
	}
	for index := range daily {
		daily[index].SnapshotRunID = "daily"
	}
	daily[1].Quality = KeyCostQualityMissing
	snapshot.SnapshotSource = "dated_query"
	finalized, err := repo.FinalizeDailySnapshotWithKeyRuns(ctx, snapshot, attempts, daily)
	if err != nil || finalized.SettlementStatus != SettlementStatusPartial {
		t.Fatalf("daily settlement=%+v err=%v", finalized, err)
	}
	service := &MetricsService{metricsRepo: repo, platform: &fakePlatformClient{}, now: func() time.Time { return after }}
	accountResults, quality := service.buildAutomaticAccountStatsForTargets(ctx, "user-1", "workspace-1", date, daily, upstream.Session{},
		[]AutomaticAccountTarget{{Asset: asset, Link: AccountLink{UpstreamSiteID: "site-a", UpstreamKeyID: "one"}}})
	if len(accountResults) != 0 || quality != KeyCostQualityMissing {
		t.Fatalf("partial daily completion must not refresh the account's amounts: %+v quality=%s", accountResults, quality)
	}
	if err := repo.SaveAutomaticAccountDailyStats(ctx, accountResults); err != nil {
		t.Fatal(err)
	}
	afterStats, err := repo.listAccountDailyStats(ctx, "user-1", "workspace-1", asset.ID, nextDate)
	if err != nil || !reflect.DeepEqual(beforeStats, afterStats) {
		t.Fatalf("partial daily completion replaced the saved account record: prior=%+v after=%+v err=%v", beforeStats, afterStats, err)
	}
	recorded, err := repo.UpstreamKeyRecordedTotals(ctx, "user-1", "workspace-1")
	if err != nil || len(recorded) != 2 || recorded[0].SiteID != "site-a" || recorded[0].TotalAmount != 45 ||
		recorded[1].SiteID != "site-b" || recorded[1].TotalAmount != 10 {
		t.Fatalf("recorded per-site amounts=%+v err=%v", recorded, err)
	}
	history, err := service.loadKeyShareHistory(ctx, "user-1", "workspace-1", nextDate, []string{"site-a", "site-b"})
	if err != nil || len(history["site-a"]) != 1 || history["site-a"][0].Cents != 4500 ||
		len(history["site-b"]) != 1 || history["site-b"][0].Cents != 1000 {
		t.Fatalf("next-day fallback history=%+v err=%v", history, err)
	}
}
