package dashboard

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"transithub/backend/internal/modules/my_sites"
	"transithub/backend/internal/modules/upstream"
	"transithub/backend/internal/shared/businesstime"
)

// profitSite 是一个上游站点：今日成本，以及首页保存的今日各 Key 明细。
type profitSite struct {
	ID    string
	Cost  float64
	Items []upstream.KeyUsageTodayItem
}

type profitFixture struct {
	service   *MetricsService
	platform  *fakePlatformClient
	repo      *fakeMetricsRepository
	upstreams *stageASnapshotUpstreams
	date      string
	now       time.Time
}

func newProfitFixture(sites []profitSite, connections []my_sites.RealConnection) *profitFixture {
	now := time.Date(2031, 2, 3, 4, 5, 6, 0, time.UTC)
	date := businesstime.DateAt(now)
	collected := now.Add(-time.Minute)
	var responses []upstream.Response
	var snapshotSites []upstream.KeyUsageSiteResult
	for _, site := range sites {
		responses = append(responses, upstream.Response{
			ID: site.ID, Name: "站点" + site.ID, Status: upstream.StatusConnected, RechargeRate: 1,
			Metrics: upstream.Metrics{TodayConsume: upstream.MetricValue{Value: ptrFloat64(site.Cost)}, TodayConsumeDate: date, TodayConsumeTimezone: businesstime.Timezone, TodayConsumeAt: &collected},
		})
		items := make([]upstream.KeyUsageTodayItem, len(site.Items))
		copy(items, site.Items)
		for i := range items {
			items[i].SiteID = site.ID
		}
		snapshotSites = append(snapshotSites, upstream.KeyUsageSiteResult{
			Timezone: businesstime.Timezone, ConsumeDate: date, SiteID: site.ID, SiteName: "站点" + site.ID,
			Complete: true, Status: "ok", CollectedAt: &collected, Items: items,
		})
	}
	upstreams := &stageASnapshotUpstreams{
		fakeUpstreamLister: &fakeUpstreamLister{cachedSites: responses},
		result:             upstream.KeyUsageForDateResult{BusinessDate: date, ExpectedSites: len(sites), CompletedSites: len(sites), Sites: snapshotSites},
	}
	store := newFakeSessionStore()
	store.set("user-1", "account-1", AdminSession{Session: authenticatedSession()})
	platform := &fakePlatformClient{}
	repo := &fakeMetricsRepository{}
	service := NewMetricsService(store, platform, upstreams, repo, &fakeAdminAccounts{current: map[string]string{"user-1": "account-1"}})
	service.now = func() time.Time { return now }
	service.realConnections = fakeRealConnectionReader{connections: connections}
	return &profitFixture{service: service, platform: platform, repo: repo, upstreams: upstreams, date: date, now: now}
}

func (f *profitFixture) liveRow(revenue, purchase, operating, discount, net float64, mode string) {
	at := f.now.Add(-time.Minute)
	f.repo.latestSnapshot = &DailySnapshot{
		SnapshotSource: SnapshotSourceLiveCache, CostQualityMode: mode, ObservedAt: &at,
		TodayProfit: &revenue, TodayPurchase: &purchase, OperatingCost: &operating, RevenueDiscount: &discount, AdjustedNetProfit: &net,
	}
}

func (f *profitFixture) run(t *testing.T) GroupProfitTodayResponse {
	t.Helper()
	response, err := f.service.GroupProfitToday(context.Background(), "user-1")
	if err != nil {
		t.Fatalf("GroupProfitToday() error: %v", err)
	}
	return response
}

func profitGroup(t *testing.T, response GroupProfitTodayResponse, id string) GroupProfitItem {
	t.Helper()
	for _, group := range response.Groups {
		if group.GroupID == id {
			return group
		}
	}
	t.Fatalf("没有分组 %q：%+v", id, response.Groups)
	return GroupProfitItem{}
}

func profitIssues(response GroupProfitTodayResponse, kind string) []GroupProfitIssue {
	var found []GroupProfitIssue
	for _, issue := range response.Issues {
		if issue.Kind == kind {
			found = append(found, issue)
		}
	}
	return found
}

func profitConn(site, key, account, accountName string) my_sites.RealConnection {
	return my_sites.RealConnection{
		Status: "active", UpstreamSiteID: site, UpstreamKeyID: key, AdminAccountID: account, AdminAccountName: accountName,
		UpstreamGroupID: "ug", UpstreamGroupName: "上游分组",
	}
}

func aimonikerProfitFixture() *profitFixture {
	const total = 69.464178
	f := newProfitFixture([]profitSite{{ID: "s", Cost: total, Items: []upstream.KeyUsageTodayItem{
		{KeyID: "9031", GroupName: "codex-smart-cheap", TodayAmount: 0.714272},
		{KeyID: "11652", GroupName: "gemini-ultra-vip", TodayAmount: 6.549758},
	}}}, []my_sites.RealConnection{
		conn("s", "9031", "545", "codex-smart-cheap", "codex-smart-cheap"),
		conn("s", "11652", "641", "gemini-ultra-vip", "gemini-ultra-vip"),
	})
	site := &f.upstreams.cachedSites[0]
	site.Platform = upstream.PlatformNewAPI
	site.BaseURL = "https://aimoniker.top"
	site.Name = "aimoniker"
	at := f.now.Add(-2 * time.Minute)
	for name, amount := range map[string]float64{"codex-smart-cheap": 0.871638, "gemini-ultra-vip": 68.59254} {
		site.Metrics.Groups = append(site.Metrics.Groups, upstream.GroupInfo{
			ID: name, Name: name, CostObservedAt: &at, CostMode: upstream.GroupCostModeExact,
			CostSource: upstream.GroupCostSourceSummary, CostComplete: true, TodayCost: ptrFloat64(amount),
			SiteReportedCost: ptrFloat64(total), GroupAttributedCost: ptrFloat64(total), UnattributedCost: ptrFloat64(0),
		})
	}
	snapshot := &f.upstreams.result.Sites[0]
	snapshot.Status = "retained"
	snapshot.AttemptKeyGroups = map[string]string{"9031": "codex-smart-cheap", "11652": "gemini-ultra-vip"}
	snapshot.CollectedRawCost = ptrFloat64(7.26403)
	old := f.now.Add(-5 * time.Hour)
	snapshot.CollectedAt = &old
	f.platform.accountGroupStats = map[string][]upstream.AccountGroupStat{
		"545": {{GroupID: "15", ActualCost: 1.961205264, StandardCost: 21.7911696}},
		"641": {{GroupID: "16", ActualCost: 80, StandardCost: 80}},
	}
	f.liveRow(81.961205264, total, total, 0, 12.497027264, "exact")
	return f
}

func TestGroupProfitAimonikerUsesBalancedGroupAmounts(t *testing.T) {
	f := aimonikerProfitFixture()
	response := f.run(t)
	group := profitGroup(t, response, "15")
	if !approx(group.Cost, 0.871638) || !approx(group.Profit, 1.089567264) || !approx(profitGroup(t, response, "16").Cost, 68.59254) ||
		len(group.Accounts) != 1 || !group.Accounts[0].Estimated {
		t.Fatalf("0.04x 成本 %.9f，毛利 %.9f，另一组成本 %.9f", group.Cost, group.Profit, profitGroup(t, response, "16").Cost)
	}
	if !approx(response.AttributedCost, 69.464178) || !approx(*response.Reconciliation.UnassignedCost, 0) ||
		len(profitIssues(response, issueShareEstimated)) != 0 || len(f.platform.matrixRanges) != 1 {
		t.Fatalf("总成本或来源异常 %+v", response)
	}
}

func TestGroupProfitAimonikerDirectKeyAmountsStopAtCutoff(t *testing.T) {
	f := aimonikerProfitFixture()
	f.upstreams.cachedSites[0].Metrics.Groups = nil
	snapshot := &f.upstreams.result.Sites[0]
	snapshot.Status = "ok"
	snapshot.RechargeRate = 1
	cutoff := f.now.Add(-time.Minute)
	snapshot.CoverageEnd = &cutoff
	snapshot.Items[0].TodayAmount = 0.871638
	snapshot.Items[1].TodayAmount = 68
	snapshot.CollectedRawCost = ptrFloat64(68.871638)
	response := f.run(t)
	group := profitGroup(t, response, "15")
	if !approx(group.Cost, 0.871638) || !approx(*response.Reconciliation.UnassignedCost, -0.59254) ||
		len(group.Accounts) != 1 || !group.Accounts[0].Estimated || len(profitIssues(response, issueGroupCostPending)) != 1 {
		t.Fatalf("截止时间之后的费用被分配或未标注 %+v", response)
	}
	snapshot.CollectedRawCost = ptrFloat64(60)
	if response := f.run(t); response.AttributedCost != 0 {
		t.Fatalf("未核平的逐 Key 金额被分配 %+v", response)
	}
}

func TestGroupProfitAimonikerCompleteKeyDetailsMustAgreeByGroup(t *testing.T) {
	f := aimonikerProfitFixture()
	snapshot := &f.upstreams.result.Sites[0]
	snapshot.Status = "ok"
	snapshot.RechargeRate = 1
	cutoff := f.now.Add(-time.Minute)
	snapshot.CoverageEnd = &cutoff
	snapshot.Items[0].TodayAmount = 0.871638
	snapshot.Items[1].TodayAmount = 68.59254
	snapshot.CollectedRawCost = ptrFloat64(69.464178)
	snapshot.AttemptKeyGroups["other"] = "codex-smart-cheap"
	snapshot.Items = append(snapshot.Items, upstream.KeyUsageTodayItem{KeyID: "other", GroupName: "codex-smart-cheap"})
	group := profitGroup(t, f.run(t), "15")
	if !approx(group.Cost, 0.871638) || len(group.Accounts) != 1 || group.Accounts[0].Estimated {
		t.Fatalf("完整逐 Key 明细与分组核平后仍未使用 %+v", group)
	}
	snapshot.Items[0].TodayAmount += 1
	snapshot.Items[1].TodayAmount -= 1
	response := f.run(t)
	if !approx(response.AttributedCost, 68.59254) || profitGroup(t, response, "15").Cost != 0 {
		t.Fatalf("不能只按站点总额相等认定各组核平 %+v", response)
	}
}

func TestGroupProfitAimonikerPendingDoesNotProducePartialAccountProfit(t *testing.T) {
	for _, scenario := range []string{"同组多把 Key", "截止后新增消费", "同名合并成员仍登记旧组", "同组候选仍登记旧组"} {
		t.Run(scenario, func(t *testing.T) {
			checkAimonikerPendingAccount(t, scenario)
		})
	}
}

func checkAimonikerPendingAccount(t *testing.T, scenario string) {
	t.Helper()
	f := aimonikerProfitFixture()
	links := f.service.realConnections.(fakeRealConnectionReader)
	if scenario == "截止后新增消费" || scenario == "同名合并成员仍登记旧组" {
		f.upstreams.cachedSites[0].Metrics.Groups = nil
		snapshot := &f.upstreams.result.Sites[0]
		snapshot.Status = "ok"
		snapshot.RechargeRate = 1
		at := f.now.Add(-time.Minute)
		snapshot.CoverageEnd = &at
		snapshot.Items[1].TodayAmount = 68.59254
		if scenario == "截止后新增消费" {
			snapshot.Items[0].TodayAmount = 0
			snapshot.CollectedRawCost = ptrFloat64(68.59254)
		} else {
			snapshot.Items[0] = mergedItem("同名", 0.871638, "new", "9031")
			snapshot.Items[0].GroupName = "codex-smart-cheap"
			snapshot.CollectedRawCost = ptrFloat64(69.464178)
		}
	} else {
		f.upstreams.result.Sites[0].AttemptKeyGroups["new"] = "codex-smart-cheap"
	}
	if scenario == "同名合并成员仍登记旧组" || scenario == "同组候选仍登记旧组" {
		links.connections[0] = conn("s", "9031", "545", "old", "old")
	}
	f.upstreams.cachedSites = append(f.upstreams.cachedSites, upstream.Response{
		ID: "b", Name: "其他站", Status: upstream.StatusConnected, RechargeRate: 1,
		Metrics: f.upstreams.cachedSites[0].Metrics,
	})
	f.upstreams.cachedSites[1].Metrics.TodayConsume.Value = ptrFloat64(2)
	f.upstreams.result.Sites = append(f.upstreams.result.Sites, upstream.KeyUsageSiteResult{
		SiteID: "b", ConsumeDate: f.date, Timezone: businesstime.Timezone, Status: "ok", Complete: true,
		Items: []upstream.KeyUsageTodayItem{{KeyID: "b1", TodayAmount: 2}},
	})
	links.connections = append(links.connections, profitConn("b", "b1", "545", "账号545"))
	f.service.realConnections = links
	f.liveRow(81.961205264, 71.464178, 71.464178, 0, 10.497027264, "exact")
	response := f.run(t)
	group := profitGroup(t, response, "15")
	if len(group.Accounts) != 0 || !approx(group.OtherRevenue, 1.961205264) ||
		!approx(response.AttributedCost, 68.59254) || !approx(*response.Reconciliation.UnassignedCost, -2.871638) {
		t.Fatalf("同一账号的另一把 Key 单独得到了全部营收 %+v", response)
	}
}

func TestGroupProfitAimonikerDoesNotGuessMissingCosts(t *testing.T) {
	for _, test := range []struct {
		name   string
		change func(*profitFixture)
		want   float64
	}{
		{"同组两把 Key", func(f *profitFixture) {
			s := &f.upstreams.result.Sites[0]
			s.AttemptKeyGroups["other"] = "codex-smart-cheap"
		}, 68.59254},
		{"旧明细没有新目录", func(f *profitFixture) {
			f.upstreams.result.Sites[0].AttemptKeyGroups = nil
		}, 0},
		{"目录里有未知分组", func(f *profitFixture) {
			f.upstreams.result.Sites[0].AttemptKeyGroups["other"] = ""
		}, 0},
		{"原 Key 已移组", func(f *profitFixture) {
			f.upstreams.result.Sites[0].AttemptKeyGroups["9031"] = "new-group"
		}, 68.59254},
		{"分组采集时间不同", func(f *profitFixture) {
			at := f.now.Add(-time.Minute)
			f.upstreams.cachedSites[0].Metrics.Groups[0].CostObservedAt = &at
		}, 0},
		{"站点总额已变化", func(f *profitFixture) {
			f.upstreams.cachedSites[0].Metrics.TodayConsume.Value = ptrFloat64(72)
			f.liveRow(81.961205264, 72, 72, 0, 9.961205264, "exact")
		}, 0},
		{"某组缺失", func(f *profitFixture) {
			f.upstreams.cachedSites[0].Metrics.Groups[0].TodayCost = nil
		}, 0},
		{"跨日", func(f *profitFixture) {
			at := f.now.Add(-24 * time.Hour)
			for i := range f.upstreams.cachedSites[0].Metrics.Groups {
				f.upstreams.cachedSites[0].Metrics.Groups[i].CostObservedAt = &at
			}
		}, 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := aimonikerProfitFixture()
			test.change(f)
			response := f.run(t)
			if !approx(response.AttributedCost, test.want) || !approx(profitGroup(t, response, "15").Cost, 0) ||
				!approx(*response.Reconciliation.UnassignedCost, test.want-*f.repo.latestSnapshot.TodayPurchase) ||
				len(response.Issues) == 0 {
				t.Fatalf("错误分配或缺少待核提醒 %+v", response)
			}
		})
	}
}

// 逐组金额：站点成本 100 全部来自 Key k1，登记在账号 10；账号 10 在分组 1、2 各有用量，
// 按标准价 30:10 分摊，所以分组 1 分到 75、分组 2 分到 25。
func TestGroupProfitTodayPerGroupAmountsAndIdentity(t *testing.T) {
	f := newProfitFixture(
		[]profitSite{{ID: "s", Cost: 100, Items: []upstream.KeyUsageTodayItem{{KeyID: "k1", KeyName: "甲", TodayAmount: 100}}}},
		[]my_sites.RealConnection{profitConn("s", "k1", "10", "账号十")},
	)
	f.platform.adminGroups = []upstream.AdminGroupInfo{{ID: "1", Name: "分组一"}, {ID: "2", Name: "分组二"}}
	f.platform.siteGroupStats = []upstream.AccountGroupStat{{GroupID: "1", ActualCost: 100, StandardCost: 80}, {GroupID: "2", ActualCost: 40, StandardCost: 20}}
	f.platform.accountGroupStats = map[string][]upstream.AccountGroupStat{"10": {{GroupID: "1", ActualCost: 60, StandardCost: 30}, {GroupID: "2", ActualCost: 40, StandardCost: 10}}}
	// R=150（含 10 的无分组营收）、U=100、O=105、D=5，所以 N=150-5-105=40。
	f.liveRow(150, 100, 105, 5, 40, "exact")

	response := f.run(t)
	g1, g2 := profitGroup(t, response, "1"), profitGroup(t, response, "2")
	if g1.Revenue != 100 || !approx(g1.Cost, 75) || !approx(g1.Profit, 25) || g2.Revenue != 40 || !approx(g2.Cost, 25) || !approx(g2.Profit, 15) {
		t.Fatalf("逐组金额不对：g1=%+v g2=%+v", g1, g2)
	}
	if len(g1.Accounts) != 1 || g1.Accounts[0].AccountID != "10" || g1.Accounts[0].AccountName != "账号十" || g1.Accounts[0].Revenue != 60 || !approx(g1.Accounts[0].Cost, 75) || !approx(g1.OtherRevenue, 40) {
		t.Fatalf("账号展开不对：%+v", g1)
	}
	if !approx(response.AttributedRevenue, 140) || !approx(response.AttributedCost, 100) || len(response.Issues) != 0 {
		t.Fatalf("A=%v C=%v issues=%+v", response.AttributedRevenue, response.AttributedCost, response.Issues)
	}
	r := response.Reconciliation
	if !r.Checkable || r.Matched == nil || !*r.Matched || !approx(*r.Discount, -5) || !approx(*r.OtherCost, -5) || !approx(*r.UngroupedRevenue, 10) || !approx(*r.UnassignedCost, 0) || !approx(*r.Total, 40) || !approx(*r.NetProfit, 40) {
		t.Fatalf("核对不对：%+v", r)
	}
	if got := f.platform.matrixRanges; len(got) != 1 || got[0] != f.date+".."+f.date {
		t.Fatalf("全站分组营收的读取范围 %v", got)
	}
}

func TestAIGroupProfitReadsUsageOnceForFortyTwoAccounts(t *testing.T) {
	f := manyAccountFixture(42, 0)
	response := f.run(t)
	if len(f.platform.matrixRanges) != 1 || len(f.platform.siteGroupStatsRanges) != 0 || !approx(profitGroup(t, response, "1").Cost, 42) {
		t.Fatalf("expected a single matrix read and cost 42; matrix reads=%d, group reads=%d", len(f.platform.matrixRanges), len(f.platform.siteGroupStatsRanges))
	}
}

func TestGroupProfitReconciliationShowsFeeWithoutAddingItAgain(t *testing.T) {
	f := newProfitFixture(nil, nil)
	f.liveRow(120, 60, 80, 10, 30, "exact")
	f.repo.latestSnapshot.RechargeFee = ptrFloat64(12)
	response := GroupProfitTodayResponse{
		AttributedRevenue: 120, AttributedCost: 60,
		Groups: []GroupProfitItem{{GroupID: "1", Profit: 50}, {GroupID: "0", Profit: 10}},
	}
	raw, err := json.Marshal(reconcileGroupProfit(f.repo.latestSnapshot, nil, response))
	if err != nil {
		t.Fatal(err)
	}
	var amounts map[string]any
	if err := json.Unmarshal(raw, &amounts); err != nil {
		t.Fatal(err)
	}
	if amounts["rechargeFee"] != float64(12) || amounts["otherCost"] != float64(-20) || amounts["total"] != float64(30) || amounts["matched"] != true {
		t.Fatalf("fee must be visible while the total counts group zero and only the parent cost: %s", raw)
	}
	f.repo.latestSnapshot.RechargeFee = nil
	raw, err = json.Marshal(reconcileGroupProfit(f.repo.latestSnapshot, nil, response))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "rechargeFee") {
		t.Fatalf("unknown fee is omitted: %s", raw)
	}
}

func TestGroupProfitReconciliationSeparatesTheDashboardAdjustments(t *testing.T) {
	f := newProfitFixture(nil, nil)
	f.liveRow(1401.2288979758, 564.933199148, 586.23, 70.23, 744.7688979758, "exact")
	f.repo.latestSnapshot.RechargeFee = ptrFloat64(21.296800852)
	response := GroupProfitTodayResponse{
		AttributedRevenue: 1401.248011564, AttributedCost: 561.850267941,
		Groups: []GroupProfitItem{{GroupID: "1", Profit: 839.397743623}},
	}
	got := reconcileGroupProfit(f.repo.latestSnapshot, nil, response)
	if !got.Checkable || got.Matched == nil || !*got.Matched ||
		!approx(*got.Total, 744.7688979758) || !approx(*got.Discount, -70.23) ||
		!approx(*got.OtherCost, -21.296800852) || !approx(*got.UngroupedRevenue, -0.0191135882) ||
		!approx(*got.UnassignedCost, -3.082931207) || !approx(*got.RechargeFee, 21.296800852) {
		t.Fatalf("expected the original net profit and separate adjustments: %+v", got)
	}
}

// 账号用了主站清单里没有的分组、无分组（0 号）用量；账号 20 只登记在成本为 0 的 Key 上，不应被读取。
func TestGroupProfitTodayUnlistedGroupUngroupedAndZeroCostKey(t *testing.T) {
	f := newProfitFixture(
		[]profitSite{{ID: "s", Cost: 100, Items: []upstream.KeyUsageTodayItem{{KeyID: "k1", KeyName: "甲", TodayAmount: 100}, {KeyID: "k2", KeyName: "乙", TodayAmount: 0}}}},
		[]my_sites.RealConnection{profitConn("s", "k1", "10", "账号十"), profitConn("s", "k2", "20", "账号二十")},
	)
	f.platform.adminGroups = []upstream.AdminGroupInfo{{ID: "1", Name: "分组一"}}
	f.platform.siteGroupStats = []upstream.AccountGroupStat{{GroupID: "1", ActualCost: 60}, {GroupID: "0", GroupName: "未分组", ActualCost: 20}}
	f.platform.accountGroupStats = map[string][]upstream.AccountGroupStat{"10": {
		{GroupID: "1", ActualCost: 60, StandardCost: 60}, {GroupID: "0", ActualCost: 20, StandardCost: 20}, {GroupID: "99", GroupName: "没在清单里", ActualCost: 10, StandardCost: 20},
	}}
	response := f.run(t)
	if len(f.platform.matrixRanges) != 1 {
		t.Fatal("expected one matrix")
	}
	g1, g0, g99 := profitGroup(t, response, "1"), profitGroup(t, response, "0"), profitGroup(t, response, "99")
	if !approx(g1.Cost, 60) || !approx(g0.Cost, 20) || !approx(g99.Cost, 20) || g99.Revenue != 10 || g0.GroupName != "未分组" || g99.GroupName != "没在清单里" {
		t.Fatalf("g1=%+v g0=%+v g99=%+v", g1, g0, g99)
	}
	// 只在账号读取里出现的分组：营收按 0，账号营收 10，所以“其他账号”是 -10（带符号的差额）。
	if !approx(g99.Profit, -10) || !approx(g99.OtherRevenue, 0) {
		t.Fatalf("g99=%+v", g99)
	}
	if !approx(response.AttributedRevenue, 90) || !approx(response.AttributedCost, 100) {
		t.Fatalf("A=%v C=%v", response.AttributedRevenue, response.AttributedCost)
	}
}

// 单个账号读取失败：该账号所在池的成本不分摊，提醒 T14，其他池照常；合计仍然一致。
func TestGroupProfitTodayRequestEvidenceOnEstimatedSharedCost(t *testing.T) {
	zero, positive := int64(0), int64(5)
	zeroRows := []upstream.AccountGroupStat{{GroupID: "1", Requests: &zero}, {GroupID: "2", Requests: &zero}}
	positiveRows := []upstream.AccountGroupStat{{GroupID: "1", Requests: &positive}}
	cases := []struct {
		name         string
		first        []upstream.AccountGroupStat
		second       []upstream.AccountGroupStat
		wantEvidence string
		attributed   float64
	}{
		{name: "explicit empty and zero", first: []upstream.AccountGroupStat{}, second: zeroRows, wantEvidence: "no_requests"},
		{name: "all rows zero", first: zeroRows, second: zeroRows, wantEvidence: "no_requests"},
		{name: "positive request evidence", first: zeroRows, second: positiveRows, wantEvidence: "has_requests"},
		{name: "zero revenue and positive standard price still allocate", first: []upstream.AccountGroupStat{{GroupID: "1", StandardCost: 3, Requests: &positive}}, second: zeroRows, attributed: 2},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			inactive := profitConn("s", "k2", "30", "历史账号")
			inactive.Status = "unlinked"
			f := newProfitFixture([]profitSite{{ID: "s", Cost: 8}}, []my_sites.RealConnection{
				profitConn("s", "k1", "10", "账号十"), profitConn("s", "k1", "20", "账号二十"), inactive,
			})
			f.upstreams.result.Sites[0].Status = "missing"
			f.upstreams.result.Sites[0].Complete = false
			f.repo.keyCostsBySite = []SiteKeyDayCost{
				{BusinessDate: "2031-02-01", SiteID: "s", KeyID: "k1", KeyName: "甲", Cents: 100, Status: "ok"},
				{BusinessDate: "2031-02-01", SiteID: "s", KeyID: "k2", KeyName: "乙", Cents: 300, Status: "ok"},
			}
			f.platform.adminGroups = []upstream.AdminGroupInfo{{ID: "1", Name: "分组一"}, {ID: "2", Name: "分组二"}}
			f.platform.siteGroupStats = []upstream.AccountGroupStat{{GroupID: "1", ActualCost: 10}}
			f.platform.accountGroupStats = map[string][]upstream.AccountGroupStat{"10": tc.first, "20": tc.second}
			f.liveRow(10, 8, 8, 0, 2, "exact")
			response := f.run(t)
			if response.AttributedCost != tc.attributed || response.Reconciliation.UnassignedCost == nil ||
				*response.Reconciliation.UnassignedCost != tc.attributed-8 ||
				response.Reconciliation.Matched == nil || !*response.Reconciliation.Matched {
				t.Fatalf("cost=%v reconciliation=%+v", response.AttributedCost, response.Reconciliation)
			}
			if len(f.platform.matrixRanges) != 1 {
				t.Fatal("expected one matrix")
			}
			estimated := profitIssues(response, issueShareEstimated)
			unlinked := profitIssues(response, issueUnlinkedKeyCost)
			if len(estimated) != 1 || len(unlinked) != 1 || unlinked[0].KeyName != "乙" || unlinked[0].Amount != 6 {
				t.Fatalf("estimated and historical-link issues = %+v", response.Issues)
			}

			cost := profitIssues(response, issueCostWithoutUsage)
			switch {
			case tc.attributed > 0:
				group := profitGroup(t, response, "1")
				if len(cost) != 0 || group.Cost != 2 ||
					len(group.Accounts) != 1 || group.Accounts[0].Revenue != 0 || group.Accounts[0].Cost != 2 {
					t.Fatalf("allocated groups=%+v issues=%+v", response.Groups, response.Issues)
				}
			default:
				if len(cost) != 1 || cost[0].Amount != 2 || cost[0].RequestEvidence != tc.wantEvidence ||
					len(cost[0].Accounts) != 2 || len(cost[0].Keys) != 1 || cost[0].Keys[0] != "站点s / 甲" {
					t.Fatalf("expected request evidence %q on one shared cost: %+v", tc.wantEvidence, response.Issues)
				}
				encoded, err := json.Marshal(cost[0])
				if err != nil {
					t.Fatal(err)
				}
				if tc.wantEvidence == "" && strings.Contains(string(encoded), "requestEvidence") {
					t.Fatalf("unknown request evidence must be omitted: %s", encoded)
				}
				if tc.wantEvidence != "" && !strings.Contains(string(encoded), `"requestEvidence":"`+tc.wantEvidence+`"`) {
					t.Fatalf("expected request evidence in JSON: %s", encoded)
				}
			}
		})
	}
}

// 所有成本都没分进分组（没有任何对接记录）：每个分组的利润等于营收，合计仍然一致。
func TestGroupProfitTodayNoConnectionsStillReconciles(t *testing.T) {
	f := newProfitFixture(
		[]profitSite{{ID: "s", Cost: 80, Items: []upstream.KeyUsageTodayItem{{KeyID: "k1", KeyName: "甲", TodayAmount: 80}}}},
		nil,
	)
	f.platform.adminGroups = []upstream.AdminGroupInfo{{ID: "1", Name: "分组一"}}
	f.platform.siteGroupStats = []upstream.AccountGroupStat{{GroupID: "1", ActualCost: 100}}
	f.liveRow(100, 80, 80, 0, 20, "exact")
	response := f.run(t)
	g1 := profitGroup(t, response, "1")
	if g1.Cost != 0 || g1.Profit != 100 || len(f.platform.matrixRanges) != 1 {
		t.Fatalf("g1=%+v calls=%v", g1, f.platform.matrixRanges)
	}
	if issues := profitIssues(response, issueUnlinkedKeyCost); len(issues) != 1 || !approx(issues[0].Amount, 80) {
		t.Fatalf("issues=%+v", response.Issues)
	}
	r := response.Reconciliation
	if !r.Checkable || !approx(*r.UnassignedCost, -80) || !approx(*r.Total, 20) || !*r.Matched {
		t.Fatalf("核对不对：%+v", r)
	}
}

// 合计与首页净利润差超过 0.005：不一致，要如实标出。
func TestGroupProfitTodayReportsMismatch(t *testing.T) {
	f := newProfitFixture(
		[]profitSite{{ID: "s", Cost: 80, Items: []upstream.KeyUsageTodayItem{{KeyID: "k1", KeyName: "甲", TodayAmount: 80}}}},
		nil,
	)
	f.platform.adminGroups = []upstream.AdminGroupInfo{{ID: "1", Name: "分组一"}}
	f.platform.siteGroupStats = []upstream.AccountGroupStat{{GroupID: "1", ActualCost: 100}}
	f.liveRow(100, 80, 80, 0, 21, "exact") // 应为 20
	r := f.run(t).Reconciliation
	if !r.Checkable || r.Matched == nil || *r.Matched || !approx(*r.Total, 20) || !approx(*r.NetProfit, 21) {
		t.Fatalf("应当不一致：%+v", r)
	}
	// 差 0.004 仍算一致。
	f.liveRow(100, 80, 80, 0, 20.004, "exact")
	if r := f.run(t).Reconciliation; r.Matched == nil || !*r.Matched {
		t.Fatalf("差 0.004 应算一致：%+v", r)
	}
}

func TestGroupProfitTodayFailsWhenMainSiteReadsFail(t *testing.T) {
	cases := []struct {
		name      string
		setup     func(*profitFixture)
		step      string
		wantCause string
	}{
		{"矩阵读取失败", func(f *profitFixture) { f.platform.matrixErr = errors.New("boom") }, "读取主站今日账号与分组用量", "本站读取数据时出错"},
		{"全站分组营收失败", func(f *profitFixture) {
			f.platform.siteGroupStatsErr = &upstream.RequestError{MessageKey: upstream.ErrorInvalidResponse}
		}, "读取主站今日账号与分组用量", "格式不正确"},
		{"站点列表失败", func(f *profitFixture) {
			f.upstreams.fakeUpstreamLister.listSitesErr = errors.New("列表坏了")
		}, "读取上游站点", "本站读取数据时出错"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newProfitFixture([]profitSite{{ID: "s", Cost: 10}}, nil)
			tc.setup(f)
			_, err := f.service.GroupProfitToday(context.Background(), "user-1")
			var readErr *groupProfitError
			if !errors.As(err, &readErr) || readErr.Step != tc.step || !strings.Contains(readErr.Reason(), tc.step) || !strings.Contains(readErr.Reason(), tc.wantCause) || strings.Contains(readErr.Reason(), "重试") || !strings.Contains(readErr.Error(), "重试") {
				t.Fatalf("err=%v", err)
			}
		})
	}
}

func TestGroupProfitTodayLiveRowReasons(t *testing.T) {
	mk := func(mut func(*DailySnapshot)) func(*profitFixture) {
		return func(f *profitFixture) {
			f.liveRow(100, 80, 80, 0, 20, "exact")
			mut(f.repo.latestSnapshot)
		}
	}
	zero := 0
	two, five, three := 2, 5, 3
	cases := []struct {
		name      string
		setup     func(*profitFixture)
		checkable bool
		reason    string
	}{
		{"读取出错", func(f *profitFixture) { f.repo.latestSnapshotErr = errors.New("数据库没开") }, false, "首页数据读取失败（"},
		{"没有这一行", func(f *profitFixture) { f.repo.latestSnapshot = nil }, false, "首页今天还没有保存过实时数据"},
		{"来源不是实时缓存", mk(func(s *DailySnapshot) { s.SnapshotSource = "backfill" }), false, "首页今天还没有保存过实时数据"},
		{"站点列表没读到", mk(func(s *DailySnapshot) {
			s.CostQualityMode = "unavailable"
			s.TodayPurchase = nil
			s.AdjustedNetProfit = nil
		}), false, "站点列表没有读到"},
		{"今日营收为空", mk(func(s *DailySnapshot) { s.TodayProfit = nil }), false, "“今日营收”"},
		{"上游成本为空", mk(func(s *DailySnapshot) { s.TodayPurchase = nil }), false, "“今日上游成本”"},
		{"经营成本为空", mk(func(s *DailySnapshot) { s.OperatingCost = nil }), false, "“经营成本”"},
		{"净利润为空", mk(func(s *DailySnapshot) { s.AdjustedNetProfit = nil }), false, "“今日净利润”"},
		{"partial 有计数", mk(func(s *DailySnapshot) {
			s.CostQualityMode = "partial"
			s.CostExpectedCount = &five
			s.CostMissingCount = &two
		}), false, "还有 2 个站点没读到（共 5 个）"},
		{"partial 只有已读数", mk(func(s *DailySnapshot) {
			s.CostQualityMode = "partial"
			s.CostExpectedCount = &five
			s.CostCollectedCount = &three
		}), false, "还有 2 个站点没读到（共 5 个）"},
		{"unavailable 有计数", mk(func(s *DailySnapshot) {
			s.CostQualityMode = "unavailable"
			s.CostExpectedCount = &two
			s.CostMissingCount = &two
		}), false, "还有 2 个站点没读到（共 2 个）"},
		{"未知状态", mk(func(s *DailySnapshot) { s.CostQualityMode = "unknown" }), false, "站点列表或站点成本没有读到"},
		{"状态为空", mk(func(s *DailySnapshot) { s.CostQualityMode = "" }), false, "站点列表或站点成本没有读到"},
		{"沿用", mk(func(s *DailySnapshot) { s.CostQualityMode = "retained" }), true, ""},
		{"回退", mk(func(s *DailySnapshot) { s.CostQualityMode = "fallback" }), true, ""},
		{"真正 0 个站点", mk(func(s *DailySnapshot) {
			s.CostQualityMode = "exact"
			s.CostExpectedCount = &zero
			s.CostCollectedCount = &zero
		}), true, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newProfitFixture([]profitSite{{ID: "s", Cost: 80, Items: []upstream.KeyUsageTodayItem{{KeyID: "k1", KeyName: "甲", TodayAmount: 80}}}}, nil)
			f.platform.adminGroups = []upstream.AdminGroupInfo{{ID: "1", Name: "分组一"}}
			f.platform.siteGroupStats = []upstream.AccountGroupStat{{GroupID: "1", ActualCost: 100}}
			tc.setup(f)
			response := f.run(t)
			r := response.Reconciliation
			if r.Checkable != tc.checkable {
				t.Fatalf("Checkable=%v reason=%q", r.Checkable, r.Reason)
			}
			if tc.checkable {
				if r.Total == nil || r.Matched == nil || !*r.Matched || r.Reason != "" {
					t.Fatalf("可核对时应给出合计且一致：%+v", r)
				}
			} else {
				if !strings.Contains(r.Reason, tc.reason) || r.Total != nil || r.Discount != nil || r.OtherCost != nil || r.UngroupedRevenue != nil || r.UnassignedCost != nil {
					t.Fatalf("不可核对时只能有原因：%+v", r)
				}
				if len(response.Groups) != 1 {
					t.Fatalf("不能核对时仍要列出各分组：%+v", response.Groups)
				}
			}
		})
	}
}

// 今天没有可用的逐 Key 明细，沿用近 7 天最新一份完整的比例（T13）；读取这份记录失败时不分配（T13b）。
func TestGroupProfitTodayHistoryShareAndFailure(t *testing.T) {
	build := func() *profitFixture {
		f := newProfitFixture(
			[]profitSite{{ID: "s", Cost: 100}},
			[]my_sites.RealConnection{profitConn("s", "k1", "10", "账号十"), profitConn("s", "k2", "20", "账号二十")},
		)
		f.upstreams.result.Sites[0].Items = nil // 今天没有逐 Key 明细
		f.upstreams.result.Sites[0].Status = "missing"
		f.upstreams.result.Sites[0].Complete = false
		f.platform.adminGroups = []upstream.AdminGroupInfo{{ID: "1", Name: "分组一"}}
		f.platform.siteGroupStats = []upstream.AccountGroupStat{{GroupID: "1", ActualCost: 100}}
		f.platform.accountGroupStats = map[string][]upstream.AccountGroupStat{
			"10": {{GroupID: "1", ActualCost: 10, StandardCost: 10}}, "20": {{GroupID: "1", ActualCost: 20, StandardCost: 20}},
		}
		return f
	}
	t.Run("沿用历史比例", func(t *testing.T) {
		f := build()
		f.repo.keyCostsBySite = []SiteKeyDayCost{
			{BusinessDate: "2031-02-01", SiteID: "s", KeyID: "k1", KeyName: "甲", Cents: 3000, Status: "ok"},
			{BusinessDate: "2031-02-01", SiteID: "s", KeyID: "k2", KeyName: "乙", Cents: 7000, Status: "ok"},
		}
		response := f.run(t)
		g1 := profitGroup(t, response, "1")
		if !approx(g1.Cost, 100) || len(g1.Accounts) != 2 {
			t.Fatalf("g1=%+v", g1)
		}
		costs := map[string]float64{}
		for _, account := range g1.Accounts {
			costs[account.AccountID] = account.Cost
		}
		if !approx(costs["10"], 30) || !approx(costs["20"], 70) {
			t.Fatalf("账号成本 %v", costs)
		}
		estimated := profitIssues(response, issueShareEstimated)
		if len(estimated) != 1 || estimated[0].SiteName != "站点s" || !strings.Contains(estimated[0].Basis, "2031-02-01") {
			t.Fatalf("T13：%+v", response.Issues)
		}
		if len(f.repo.keyCostsBySiteCalls) != 1 || !strings.Contains(f.repo.keyCostsBySiteCalls[0], "2031-01-27..2031-02-02:s") {
			t.Fatalf("历史记录的读取范围 %v", f.repo.keyCostsBySiteCalls)
		}
	})
	t.Run("读取历史记录失败", func(t *testing.T) {
		f := build()
		f.repo.keyCostsBySiteErr = errors.New("历史坏了")
		response := f.run(t)
		g1 := profitGroup(t, response, "1")
		unsplittable := profitIssues(response, issueSiteUnsplittable)
		if g1.Cost != 0 || len(unsplittable) != 1 || unsplittable[0].SiteName != "站点s" || !strings.Contains(unsplittable[0].Reason, "近 7 天记录读取失败") || !approx(unsplittable[0].Amount, 100) {
			t.Fatalf("g1=%+v issues=%+v", g1, response.Issues)
		}
	})
	t.Run("今日明细可用时不读历史", func(t *testing.T) {
		f := newProfitFixture([]profitSite{{ID: "s", Cost: 10, Items: []upstream.KeyUsageTodayItem{{KeyID: "k", KeyName: "甲", TodayAmount: 10}}}}, nil)
		f.platform.adminGroups = []upstream.AdminGroupInfo{{ID: "1", Name: "分组一"}}
		f.run(t)
		if len(f.repo.keyCostsBySiteCalls) != 0 {
			t.Fatalf("不应读取历史：%v", f.repo.keyCostsBySiteCalls)
		}
	})
}

// 池里有成本未知的站点（T13c）：整个池不读取、不分摊；其他池不受影响。
func TestGroupProfitTodayExcludedPoolIsNotRead(t *testing.T) {
	f := newProfitFixture(
		[]profitSite{
			{ID: "s", Cost: 100, Items: []upstream.KeyUsageTodayItem{{KeyID: "k1", KeyName: "甲", TodayAmount: 100}}},
			{ID: "ok", Cost: 10, Items: []upstream.KeyUsageTodayItem{{KeyID: "k3", KeyName: "丙", TodayAmount: 10}}},
		},
		[]my_sites.RealConnection{profitConn("s", "k1", "10", "账号十"), profitConn("gone", "k2", "10", "账号十"), profitConn("ok", "k3", "30", "账号三十")},
	)
	// “gone”站点不在站点列表里：成本未知，会把账号 10 所在的池整个排除。
	f.upstreams.fakeUpstreamLister.cachedSites = append(f.upstreams.fakeUpstreamLister.cachedSites, upstream.Response{ID: "gone", Name: "缺失站", Status: upstream.StatusError, RechargeRate: 1})
	f.platform.adminGroups = []upstream.AdminGroupInfo{{ID: "1", Name: "分组一"}}
	f.platform.siteGroupStats = []upstream.AccountGroupStat{{GroupID: "1", ActualCost: 50}}
	f.platform.accountGroupStats = map[string][]upstream.AccountGroupStat{"10": {{GroupID: "1", ActualCost: 10, StandardCost: 10}}, "30": {{GroupID: "1", ActualCost: 5, StandardCost: 5}}}
	response := f.run(t)
	if len(f.platform.matrixRanges) != 1 {
		t.Fatal("expected one matrix")
	}
	g1 := profitGroup(t, response, "1")
	if !approx(g1.Cost, 10) {
		t.Fatalf("g1=%+v", g1)
	}
	if issues := profitIssues(response, issueSiteCostMissing); len(issues) != 1 || issues[0].SiteName != "缺失站" {
		t.Fatalf("T13c：%+v", response.Issues)
	}
}

func manyAccountFixture(n int, delay time.Duration) *profitFixture {
	items := make([]upstream.KeyUsageTodayItem, 0, n)
	var connections []my_sites.RealConnection
	stats := map[string][]upstream.AccountGroupStat{}
	for i := 1; i <= n; i++ {
		id := fmt.Sprint(i)
		items = append(items, upstream.KeyUsageTodayItem{KeyID: "k" + id, KeyName: "Key" + id, TodayAmount: 1})
		connections = append(connections, profitConn("s", "k"+id, id, "账号"+id))
		stats[id] = []upstream.AccountGroupStat{{GroupID: "1", ActualCost: 1, StandardCost: 1}}
	}
	f := newProfitFixture([]profitSite{{ID: "s", Cost: float64(n), Items: items}}, connections)
	f.platform.adminGroups = []upstream.AdminGroupInfo{{ID: "1", Name: "分组一"}}
	f.platform.siteGroupStats = []upstream.AccountGroupStat{{GroupID: "1", ActualCost: float64(n)}}
	f.platform.matrixDelay = delay
	f.platform.accountGroupStats = stats
	return f
}

// 慢读：时限整体缩小 10 倍（总 2.5 秒 / 阶段 1.5 秒 / 单次 0.5 秒），42 个账号并发 8。
func TestGroupProfitTodaySlowMatrix(t *testing.T) {
	t.Run("one complete matrix", func(t *testing.T) {
		f := manyAccountFixture(42, 100*time.Millisecond)
		f.service.groupProfitTimeouts = groupProfitTimeouts{total: 2500 * time.Millisecond}
		response := f.run(t)
		if !approx(profitGroup(t, response, "1").Cost, 42) || len(f.platform.matrixRanges) != 1 {
			t.Fatal("matrix was not allocated in full")
		}
	})
	t.Run("最后一次检查之后才超时：同样整次失败", func(t *testing.T) {
		// 先不等待地读一遍，数出“现在时间”被取了几次；最后一次是写入采集时间，在它之前所有检查都已通过。
		count := manyAccountFixture(2, 0)
		base := count.service.now
		total := 0
		count.service.now = func() time.Time { total++; return base() }
		if _, err := count.service.GroupProfitToday(context.Background(), "user-1"); err != nil {
			t.Fatalf("基线读取应当成功：%v", err)
		}
		f := manyAccountFixture(2, 0)
		f.service.groupProfitTimeouts = groupProfitTimeouts{total: 150 * time.Millisecond}
		calls := 0
		f.service.now = func() time.Time {
			calls++
			if calls == total {
				time.Sleep(250 * time.Millisecond) // 在最后一步才跨过总时限
			}
			return base()
		}
		_, err := f.service.GroupProfitToday(context.Background(), "user-1")
		var readErr *groupProfitError
		if !errors.As(err, &readErr) || !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(readErr.Reason(), "整理分组利润失败") {
			t.Fatalf("超时后不能返回这一轮的结果：err=%v", err)
		}
	})
	t.Run("主站分组营收慢过总时限：整次失败", func(t *testing.T) {
		f := manyAccountFixture(2, 0)
		f.service.groupProfitTimeouts = groupProfitTimeouts{total: 150 * time.Millisecond}
		f.platform.matrixDelay = 3 * time.Second
		started := time.Now()
		_, err := f.service.GroupProfitToday(context.Background(), "user-1")
		var readErr *groupProfitError
		if !errors.As(err, &readErr) || !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(readErr.Reason(), "超过允许的时间") || time.Since(started) > time.Second {
			t.Fatalf("err=%v elapsed=%v", err, time.Since(started))
		}
	})
}

// 浏览器取消后，后端停止读取：不再发起新的账号读取，并尽快返回取消错误。
func TestGroupProfitTodayCancelStopsReading(t *testing.T) {
	f := manyAccountFixture(42, time.Second)
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(80*time.Millisecond, cancel)
	started := time.Now()
	_, err := f.service.GroupProfitToday(ctx, "user-1")
	if !errors.Is(err, context.Canceled) || time.Since(started) > 700*time.Millisecond {
		t.Fatalf("err=%v elapsed=%v", err, time.Since(started))
	}
	var readErr *groupProfitError
	if errors.As(err, &readErr) {
		t.Fatalf("取消不应包装成读取失败：%v", err)
	}
	time.Sleep(150 * time.Millisecond)
	f.platform.accountGroupMu.Lock()
	calls := len(f.platform.matrixRanges)
	f.platform.accountGroupMu.Unlock()
	if calls != 1 {
		t.Fatalf("取消后仍在发起读取：%d 次", calls)
	}
}

func TestWriteGroupProfitError(t *testing.T) {
	t.Run("读取失败返回 502 和 reason", func(t *testing.T) {
		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodGet, "/api/dashboard/group-profit-today", nil)
		writeGroupProfitError(recorder, request, &groupProfitError{Step: "读取主站分组清单", Object: "主站", Cause: context.DeadlineExceeded})
		var body map[string]string
		if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil || recorder.Code != http.StatusBadGateway || body["message"] != ErrorGroupProfitReadFailed || body["reason"] != "读取主站分组清单失败，对象 主站，原因：读取超过允许的时间" {
			t.Fatalf("code=%d body=%s", recorder.Code, recorder.Body.String())
		}
		// reason 不带下一步：页面的失败提示会自己接上“读取不会修改主站，可以点‘重试’再读一次”，这里重复写会让同一句话出现两遍。
		if strings.Contains(body["reason"], "可以点") || strings.HasSuffix(body["reason"], "。") {
			t.Fatalf("reason 不应带下一步或结尾句号：%q", body["reason"])
		}
	})
	t.Run("浏览器取消返回 499", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodGet, "/", nil).WithContext(ctx)
		writeGroupProfitError(recorder, request, context.Canceled)
		if recorder.Code != 499 || recorder.Body.Len() != 0 {
			t.Fatalf("code=%d body=%q", recorder.Code, recorder.Body.String())
		}
	})
	t.Run("其他错误沿用原来的映射", func(t *testing.T) {
		recorder := httptest.NewRecorder()
		writeGroupProfitError(recorder, httptest.NewRequest(http.MethodGet, "/", nil), requestError(ErrorAdminOnly))
		if recorder.Code == http.StatusOK || recorder.Code == http.StatusBadGateway {
			t.Fatalf("code=%d", recorder.Code)
		}
	})
}

func TestGroupProfitCauseText(t *testing.T) {
	cases := []struct {
		err  error
		want string
	}{
		{context.DeadlineExceeded, "读取超过允许的时间"},
		{context.Canceled, "读取已取消"},
		{&upstream.RequestError{MessageKey: upstream.ErrorAuth}, "主站登录已失效"},
		{&upstream.RequestError{MessageKey: upstream.ErrorInvalidResponse, UpstreamMessage: "bad"}, "（主站返回：bad）"},
		{&upstream.RequestError{MessageKey: upstream.ErrorRequest}, "暂时无法连接"},
		{fmt.Errorf("包装：%w", context.DeadlineExceeded), "读取超过允许的时间"},
	}
	for _, tc := range cases {
		if got := groupProfitCauseText(tc.err); !strings.Contains(got, tc.want) {
			t.Errorf("groupProfitCauseText(%v) = %q，缺少 %q", tc.err, got, tc.want)
		}
	}
}

// 同名账号同时读取失败：提醒里加上编号，用户才分得清是哪两个账号；不重名的账号照旧只写名称。
func TestGroupProfitTodayListsZeroRevenueGroupThatHasUsage(t *testing.T) {
	f := newProfitFixture(
		[]profitSite{{ID: "s", Cost: 0, Items: nil}},
		nil,
	)
	f.platform.adminGroups = []upstream.AdminGroupInfo{{ID: "1", Name: "分组一"}, {ID: "9", Name: "没有用量的分组"}}
	f.platform.siteGroupStats = []upstream.AccountGroupStat{
		{GroupID: "1", ActualCost: 100, StandardCost: 100},
		{GroupID: "0", ActualCost: 0, StandardCost: 2},
	}
	response := f.run(t)
	unset := profitGroup(t, response, "0")
	if unset.Revenue != 0 || unset.Cost != 0 || unset.Profit != 0 {
		t.Fatalf("未设置分组应列出且都是 0：%+v", unset)
	}
	for _, group := range response.Groups {
		if group.GroupID == "9" {
			t.Fatalf("没有用量的分组不应列出：%+v", response.Groups)
		}
	}
}

// 主站限流、没权限、服务端出错：页面上写明白话原因和下一步，不是笼统的“拒绝或无法连接”。
func TestGroupProfitCauseTextNamesRateLimitForbiddenAndServerError(t *testing.T) {
	for _, tc := range []struct{ reason, want string }{
		{upstream.ErrorRateLimited, "限制了读取频率"},
		{upstream.ErrorForbidden, "管理员权限"},
		{upstream.ErrorUpstreamServer, "出了错误"},
	} {
		err := &upstream.RequestError{MessageKey: upstream.ErrorRequest, Reason: tc.reason}
		if got := groupProfitCauseText(err); !strings.Contains(got, tc.want) || strings.Contains(got, "暂时无法连接") {
			t.Fatalf("%s 的原因不对：%q", tc.reason, got)
		}
	}
}

// 403 但主站给了具体原因（维护中）：只写主站的原因，不再加上与它无关的“确认管理员权限”。
func TestGroupProfitCauseTextForbiddenWithUpstreamMessageHasNoPermissionAdvice(t *testing.T) {
	err := &upstream.RequestError{MessageKey: upstream.ErrorRequest, Reason: upstream.ErrorForbidden, UpstreamMessage: "分组统计正在维护，请稍后再读"}
	got := groupProfitCauseText(err)
	if strings.Contains(got, "管理员权限") || !strings.Contains(got, "分组统计正在维护") {
		t.Fatalf("403 带主站原因时不应出现权限指引：%q", got)
	}
}

type profitScopedUpstreams struct {
	*stageASnapshotUpstreams
	workspaceReads []string
}

func (f *profitScopedUpstreams) ListSitesForWorkspace(ctx context.Context, user, workspace string) ([]upstream.Response, error) {
	f.workspaceReads = append(f.workspaceReads, workspace)
	return f.stageASnapshotUpstreams.ListSitesForWorkspace(ctx, user, workspace)
}
func (f *profitScopedUpstreams) CachedKeyUsageForDate(ctx context.Context, user, workspace, date string) (upstream.KeyUsageForDateResult, error) {
	f.workspaceReads = append(f.workspaceReads, workspace)
	return f.stageASnapshotUpstreams.CachedKeyUsageForDate(ctx, user, workspace, date)
}

type profitScopedConnections struct {
	workspace string
}

func (f *profitScopedConnections) ListRealConnectionsForWorkspace(context.Context, string, string) ([]my_sites.RealConnection, error) {
	return nil, errors.New("profit must not query credentials")
}
func (f *profitScopedConnections) ListRealConnectionMetadataForWorkspace(_ context.Context, _, workspace string) ([]my_sites.RealConnection, error) {
	f.workspace = workspace
	return nil, nil
}

func TestAIGroupProfitUsesRequestedWorkspace(t *testing.T) {
	f := newProfitFixture(nil, nil)
	scoped := &profitScopedUpstreams{stageASnapshotUpstreams: f.upstreams}
	connections := &profitScopedConnections{}
	f.service.upstreams = scoped
	f.service.realConnections = connections
	f.platform.siteGroupStats = []upstream.AccountGroupStat{{GroupID: "1", ActualCost: 40, StandardCost: 80}}
	profit, err := f.service.AIGroupProfitToday(t.Context(), "user-1", "account-2", authenticatedSession())
	if err != nil || profit.WorkspaceAdminAccountID != "account-2" || connections.workspace != "account-2" || len(scoped.workspaceReads) != 2 || scoped.workspaceReads[0] != "account-2" || scoped.workspaceReads[1] != "account-2" || len(f.platform.matrixRanges) != 1 || profit.AttributedRevenue != 40 {
		t.Fatal("AI profit did not use the selected workspace for the single matrix and local costs")
	}
}
