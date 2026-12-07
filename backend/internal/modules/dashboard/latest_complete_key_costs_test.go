package dashboard

import (
	"context"
	"testing"
	"time"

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
