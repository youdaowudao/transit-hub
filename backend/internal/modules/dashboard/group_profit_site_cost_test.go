package dashboard

import (
	"context"
	"errors"
	"testing"
	"time"

	"transithub/backend/internal/modules/upstream"
	"transithub/backend/internal/shared/businesstime"
)

func siteCostFixture(id string, rate float64, value *float64, date string, at time.Time, mutate func(*upstream.Response)) upstream.Response {
	metrics := upstream.Metrics{TodayConsume: upstream.MetricValue{Value: value}, TodayConsumeDate: date, TodayConsumeTimezone: businesstime.Timezone, TodayConsumeAt: &at}
	site := upstream.Response{ID: id, Name: "站点" + id, Platform: upstream.PlatformSub2API, Status: upstream.StatusConnected, RechargeRate: rate, Metrics: metrics}
	if mutate != nil {
		mutate(&site)
	}
	return site
}

func TestSummarizeBySiteReportsEveryState(t *testing.T) {
	now := time.Date(2031, 2, 3, 4, 0, 0, 0, time.UTC)
	date := businesstime.DateAt(now)
	fresh := siteCostFixture("fresh", 2, ptrFloat64(10), date, now.Add(-time.Minute), nil)
	retained := siteCostFixture("retained", 3, ptrFloat64(5), date, now.Add(-time.Minute), func(r *upstream.Response) {
		r.Status = upstream.StatusError
	})
	missing := siteCostFixture("missing", 1, nil, date, now, nil)
	stale := siteCostFixture("stale", 1, ptrFloat64(9), date, now.Add(-5*time.Hour), nil)
	disabledFlag := false
	disabled := siteCostFixture("disabled", 1, ptrFloat64(7), date, now, func(r *upstream.Response) { r.Enabled = &disabledFlag })
	zeroRate := siteCostFixture("zero-rate", 0, ptrFloat64(7), date, now, nil)
	sites := []upstream.Response{fresh, retained, missing, stale, disabled, zeroRate}

	total, quality, perSite := summarizeCachedUpstreamCostsBySiteAt(sites, date, 2*time.Hour, nil, now)
	wantTotal := 10.0*2 + 5.0*3
	if total != wantTotal || quality.ConfirmedCost != wantTotal || quality.ExpectedSites != 4 || quality.MissingSites != 2 || quality.Mode != "partial" {
		t.Fatalf("total=%v quality=%+v", total, quality)
	}
	want := map[string]struct {
		state  string
		amount *float64
	}{
		"fresh": {siteCostFresh, ptrFloat64(20)}, "retained": {siteCostRetained, ptrFloat64(15)},
		"missing": {siteCostMissing, nil}, "stale": {siteCostMissing, nil},
		"disabled": {siteCostSkipped, nil}, "zero-rate": {siteCostSkipped, nil},
	}
	if len(perSite) != len(want) {
		t.Fatalf("perSite=%+v", perSite)
	}
	var sum float64
	for _, item := range perSite {
		expected := want[item.SiteID]
		if item.State != expected.state || (item.Amount == nil) != (expected.amount == nil) || (item.Amount != nil && *item.Amount != *expected.amount) {
			t.Fatalf("site %s got %+v want %+v", item.SiteID, item, expected)
		}
		if item.Amount != nil {
			sum += *item.Amount
		}
	}
	if sum != total {
		t.Fatalf("每站金额之和 %v 必须等于首页合计 %v", sum, total)
	}
}

func TestSummarizeBySiteHistoryFallbackMatchesWrapper(t *testing.T) {
	now := time.Date(2031, 2, 4, 0, 30, 0, 0, businesstime.Location())
	yesterday := now.AddDate(0, 0, -1)
	date := businesstime.DateAt(yesterday)
	missing := siteCostFixture("site-a", 2, nil, date, yesterday, nil)
	history := map[string]SiteDailyCost{"site-a": {SiteID: "site-a", AdjustedCost: ptrFloat64(33), ObservedAt: &yesterday}}
	total, quality, perSite := summarizeCachedUpstreamCostsBySiteAt([]upstream.Response{missing}, date, 0, history, now)
	wrapTotal, wrapQuality := summarizeCachedUpstreamCostsWithHistoryAt([]upstream.Response{missing}, date, 0, history, now)
	if total != wrapTotal || total != 33 || quality.Mode != wrapQuality.Mode || quality.RetainedSites != wrapQuality.RetainedSites {
		t.Fatalf("包装函数与新函数必须一致 total=%v/%v quality=%+v/%+v", total, wrapTotal, quality, wrapQuality)
	}
	if len(perSite) != 1 || perSite[0].State != siteCostFallback || perSite[0].Amount == nil || *perSite[0].Amount != 33 {
		t.Fatalf("perSite=%+v", perSite)
	}
}

// A2b：首页读取站点列表失败时，成本必须标为“不可用”，不能当成 0 个站点、成本 0、完整。
func TestLiveMetricsSiteListFailureMarksCostUnavailable(t *testing.T) {
	repo := &fakeMetricsRepository{}
	lister := &fakeUpstreamLister{listSitesErr: errors.New("cache down")}
	service := newLiveMetricsTestService(&fakePlatformClient{usageStats: 50}, lister, repo)
	result, err := service.LiveMetrics(context.Background(), "user-1")
	if err != nil {
		t.Fatal(err)
	}
	if result.CostQuality == nil || result.CostQuality.Mode != "unavailable" || result.CostQuality.Complete || result.CostQuality.ExpectedSites != 0 {
		t.Fatalf("costQuality=%+v", result.CostQuality)
	}
	if result.TodayPurchase != nil || result.ConfirmedCost != nil || result.NetProfit != nil {
		t.Fatalf("读不到站点列表时成本和净利润必须为空：purchase=%v confirmed=%v net=%v", result.TodayPurchase, result.ConfirmedCost, result.NetProfit)
	}
	if result.AdjustedProfitMarginQuality != "unavailable" {
		t.Fatalf("margin quality=%s", result.AdjustedProfitMarginQuality)
	}
	if len(repo.snapshots) == 0 {
		t.Fatal("营收可用时仍应保存实时行")
	}
	saved := repo.snapshots[len(repo.snapshots)-1]
	if saved.CostQualityMode != "unavailable" || saved.CostExpectedCount != nil || saved.CostCollectedCount != nil || saved.CostMissingCount != nil {
		t.Fatalf("站点列表没读到时，保存的站点计数必须为空而不是 0/0：%+v", saved)
	}
	if saved.TodayPurchase != nil || saved.OperatingCost != nil || saved.AdjustedNetProfit != nil {
		t.Fatalf("保存的成本相关金额必须为空：%+v", saved)
	}
}

// 成功读到空列表（工作区里确实没有站点）仍是 exact、金额 0、计数 0/0。
func TestLiveMetricsEmptySiteListStaysExactZero(t *testing.T) {
	repo := &fakeMetricsRepository{}
	lister := &fakeUpstreamLister{}
	service := newLiveMetricsTestService(&fakePlatformClient{usageStats: 50}, lister, repo)
	result, err := service.LiveMetrics(context.Background(), "user-1")
	if err != nil {
		t.Fatal(err)
	}
	if result.CostQuality == nil || result.CostQuality.Mode != "exact" || !result.CostQuality.Complete || result.TodayPurchase == nil || *result.TodayPurchase != 0 {
		t.Fatalf("costQuality=%+v purchase=%v", result.CostQuality, result.TodayPurchase)
	}
	saved := repo.snapshots[len(repo.snapshots)-1]
	if saved.CostExpectedCount == nil || *saved.CostExpectedCount != 0 || saved.CostCollectedCount == nil || *saved.CostCollectedCount != 0 {
		t.Fatalf("空列表应保存 0/0：%+v", saved)
	}
}

// 读取期间切换了当前工作区：首页必须仍按开始时解析好的工作区读取站点。
type workspaceRecordingLister struct {
	*fakeUpstreamLister
	workspaces []string
}

func (l *workspaceRecordingLister) ListSitesForWorkspace(ctx context.Context, userID, adminAccountID string) ([]upstream.Response, error) {
	l.workspaces = append(l.workspaces, adminAccountID)
	return l.fakeUpstreamLister.ListSitesForWorkspace(ctx, userID, adminAccountID)
}

func TestLiveMetricsReadsSitesForResolvedWorkspace(t *testing.T) {
	repo := &fakeMetricsRepository{}
	lister := &workspaceRecordingLister{fakeUpstreamLister: &fakeUpstreamLister{}}
	service := newLiveMetricsTestService(&fakePlatformClient{usageStats: 50}, lister.fakeUpstreamLister, repo)
	service.upstreams = lister
	if _, err := service.LiveMetrics(context.Background(), "user-1"); err != nil {
		t.Fatal(err)
	}
	if len(lister.workspaces) != 1 || lister.workspaces[0] != "account-1" {
		t.Fatalf("站点必须按首页已解析的工作区读取：%v", lister.workspaces)
	}
}
