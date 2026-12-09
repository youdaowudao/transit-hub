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
	if got := f.platform.siteGroupStatsRanges; len(got) != 1 || got[0] != f.date+".."+f.date {
		t.Fatalf("全站分组营收的读取范围 %v", got)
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
	if calls := f.platform.accountGroupCalls; len(calls) != 1 || calls[0] != "10" {
		t.Fatalf("成本为 0 的 Key 不应让账号 20 被读取：%v", calls)
	}
	g1, g0, g99 := profitGroup(t, response, "1"), profitGroup(t, response, "0"), profitGroup(t, response, "99")
	if !approx(g1.Cost, 60) || !approx(g0.Cost, 20) || !approx(g99.Cost, 20) || g99.Revenue != 0 || g0.GroupName != "未分组" || g99.GroupName != "没在清单里" {
		t.Fatalf("g1=%+v g0=%+v g99=%+v", g1, g0, g99)
	}
	// 只在账号读取里出现的分组：营收按 0，账号营收 10，所以“其他账号”是 -10（带符号的差额）。
	if !approx(g99.Profit, -20) || !approx(g99.OtherRevenue, -10) {
		t.Fatalf("g99=%+v", g99)
	}
	if !approx(response.AttributedRevenue, 80) || !approx(response.AttributedCost, 100) {
		t.Fatalf("A=%v C=%v", response.AttributedRevenue, response.AttributedCost)
	}
}

// 单个账号读取失败：该账号所在池的成本不分摊，提醒 T14，其他池照常；合计仍然一致。
func TestGroupProfitTodayFailedAccountIsReportedAndExcluded(t *testing.T) {
	f := newProfitFixture(
		[]profitSite{
			{ID: "s1", Cost: 100, Items: []upstream.KeyUsageTodayItem{{KeyID: "a", KeyName: "甲", TodayAmount: 100}}},
			{ID: "s2", Cost: 50, Items: []upstream.KeyUsageTodayItem{{KeyID: "b", KeyName: "乙", TodayAmount: 50}}},
		},
		[]my_sites.RealConnection{profitConn("s1", "a", "10", "账号十"), profitConn("s2", "b", "20", "账号二十")},
	)
	f.platform.adminGroups = []upstream.AdminGroupInfo{{ID: "1", Name: "分组一"}}
	f.platform.siteGroupStats = []upstream.AccountGroupStat{{GroupID: "1", ActualCost: 200}}
	f.platform.accountGroupStats = map[string][]upstream.AccountGroupStat{"10": {{GroupID: "1", ActualCost: 120, StandardCost: 120}}}
	f.platform.accountGroupErr = map[string]error{"20": &upstream.RequestError{MessageKey: upstream.ErrorAuth, UpstreamMessage: "token expired"}}
	// R=200，U=150，O=150，D=0 → N=50；分组利润 200-100=100，未分到分组的成本 -(150-100)=-50。
	f.liveRow(200, 150, 150, 0, 50, "exact")

	response := f.run(t)
	g1 := profitGroup(t, response, "1")
	if !approx(g1.Cost, 100) || !approx(g1.Profit, 100) {
		t.Fatalf("g1=%+v", g1)
	}
	failed := profitIssues(response, issueAccountReadFailed)
	if len(failed) != 1 || failed[0].AccountName != "账号二十" || !approx(failed[0].Amount, 50) || !strings.Contains(failed[0].Reason, "token expired") {
		t.Fatalf("T14 提醒不对：%+v", response.Issues)
	}
	r := response.Reconciliation
	if !r.Checkable || !approx(*r.UnassignedCost, -50) || r.Matched == nil || !*r.Matched {
		t.Fatalf("核对不对：%+v", r)
	}
}

func TestGroupProfitTodayRequestEvidenceOnEstimatedSharedCost(t *testing.T) {
	zero, positive := int64(0), int64(5)
	zeroRows := []upstream.AccountGroupStat{{GroupID: "1", Requests: &zero}, {GroupID: "2", Requests: &zero}}
	positiveRows := []upstream.AccountGroupStat{{GroupID: "1", Requests: &positive}}
	unknownRows := []upstream.AccountGroupStat{{GroupID: "1"}}
	cases := []struct {
		name         string
		first        []upstream.AccountGroupStat
		second       []upstream.AccountGroupStat
		secondErr    error
		wantEvidence string
		attributed   float64
	}{
		{name: "explicit empty and zero", first: []upstream.AccountGroupStat{}, second: zeroRows, wantEvidence: "no_requests"},
		{name: "all rows zero", first: zeroRows, second: zeroRows, wantEvidence: "no_requests"},
		{name: "positive overrides unknown", first: unknownRows, second: positiveRows, wantEvidence: "has_requests"},
		{name: "old row prevents zero claim", first: zeroRows, second: unknownRows},
		{name: "failed account takes priority", first: positiveRows, secondErr: &upstream.RequestError{MessageKey: upstream.ErrorRequest, UpstreamMessage: "合成读取失败"}},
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
			f.platform.accountGroupErr = map[string]error{"20": tc.secondErr}
			f.liveRow(10, 8, 8, 0, 2, "exact")
			response := f.run(t)
			if response.AttributedCost != tc.attributed || response.Reconciliation.UnassignedCost == nil ||
				*response.Reconciliation.UnassignedCost != tc.attributed-8 ||
				response.Reconciliation.Matched == nil || !*response.Reconciliation.Matched {
				t.Fatalf("cost=%v reconciliation=%+v", response.AttributedCost, response.Reconciliation)
			}
			calls := f.platform.accountGroupCalls
			if len(calls) != 2 || calls[0] == calls[1] || (calls[0] != "10" && calls[1] != "10") || (calls[0] != "20" && calls[1] != "20") {
				t.Fatalf("account requests = %v", calls)
			}
			estimated := profitIssues(response, issueShareEstimated)
			unlinked := profitIssues(response, issueUnlinkedKeyCost)
			if len(estimated) != 1 || len(unlinked) != 1 || unlinked[0].KeyName != "乙" || unlinked[0].Amount != 6 {
				t.Fatalf("estimated and historical-link issues = %+v", response.Issues)
			}

			cost := profitIssues(response, issueCostWithoutUsage)
			failed := profitIssues(response, issueAccountReadFailed)
			switch {
			case tc.secondErr != nil:
				if len(cost) != 0 || len(failed) != 1 || failed[0].RequestEvidence != "" ||
					failed[0].AccountName != "账号二十" || failed[0].Amount != 2 || !strings.Contains(failed[0].Reason, "合成读取失败") {
					t.Fatalf("failure and cost issues = %+v", response.Issues)
				}
			case tc.attributed > 0:
				group := profitGroup(t, response, "1")
				if len(cost) != 0 || len(failed) != 0 || group.Cost != 2 ||
					len(group.Accounts) != 1 || group.Accounts[0].Revenue != 0 || group.Accounts[0].Cost != 2 {
					t.Fatalf("allocated groups=%+v issues=%+v", response.Groups, response.Issues)
				}
			default:
				if len(cost) != 1 || cost[0].Amount != 2 || cost[0].RequestEvidence != tc.wantEvidence ||
					len(cost[0].Accounts) != 2 || len(cost[0].Keys) != 1 || cost[0].Keys[0] != "站点s / 甲" || len(failed) != 0 {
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
	if g1.Cost != 0 || g1.Profit != 100 || len(f.platform.accountGroupCalls) != 0 {
		t.Fatalf("g1=%+v calls=%v", g1, f.platform.accountGroupCalls)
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
		{"分组清单失败", func(f *profitFixture) { f.platform.adminGroupsErr = errors.New("boom") }, "读取主站分组清单", "本站读取数据时出错"},
		{"全站分组营收失败", func(f *profitFixture) {
			f.platform.siteGroupStatsErr = &upstream.RequestError{MessageKey: upstream.ErrorInvalidResponse}
		}, "读取主站各分组今日营收", "格式不正确"},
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
	if calls := f.platform.accountGroupCalls; len(calls) != 1 || calls[0] != "30" {
		t.Fatalf("被排除的池不应读取：%v", calls)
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
	delays := map[string]time.Duration{}
	stats := map[string][]upstream.AccountGroupStat{}
	for i := 1; i <= n; i++ {
		id := fmt.Sprint(i)
		items = append(items, upstream.KeyUsageTodayItem{KeyID: "k" + id, KeyName: "Key" + id, TodayAmount: 1})
		connections = append(connections, profitConn("s", "k"+id, id, "账号"+id))
		delays[id] = delay
		stats[id] = []upstream.AccountGroupStat{{GroupID: "1", ActualCost: 1, StandardCost: 1}}
	}
	f := newProfitFixture([]profitSite{{ID: "s", Cost: float64(n), Items: items}}, connections)
	f.platform.adminGroups = []upstream.AdminGroupInfo{{ID: "1", Name: "分组一"}}
	f.platform.siteGroupStats = []upstream.AccountGroupStat{{GroupID: "1", ActualCost: float64(n)}}
	f.platform.accountGroupDelay = delays
	f.platform.accountGroupStats = stats
	return f
}

// 慢读：时限整体缩小 10 倍（总 2.5 秒 / 阶段 1.5 秒 / 单次 0.5 秒），42 个账号并发 8。
func TestGroupProfitTodaySlowAccountReads(t *testing.T) {
	timeouts := groupProfitTimeouts{total: 2500 * time.Millisecond, stage: 1500 * time.Millisecond, request: 500 * time.Millisecond}
	t.Run("每个账号 0.1 秒：全部读完", func(t *testing.T) {
		f := manyAccountFixture(42, 100*time.Millisecond)
		f.service.groupProfitTimeouts = timeouts
		response := f.run(t)
		if len(profitIssues(response, issueAccountReadFailed)) != 0 || !approx(profitGroup(t, response, "1").Cost, 42) || len(f.platform.accountGroupCalls) != 42 {
			t.Fatalf("issues=%+v calls=%d", response.Issues, len(f.platform.accountGroupCalls))
		}
	})
	t.Run("每个账号 0.4 秒：阶段上限生效，剩下的账号出现 T14", func(t *testing.T) {
		f := manyAccountFixture(42, 400*time.Millisecond)
		f.service.groupProfitTimeouts = timeouts
		started := time.Now()
		response := f.run(t)
		elapsed := time.Since(started)
		failed := profitIssues(response, issueAccountReadFailed)
		g1 := profitGroup(t, response, "1")
		done := int(g1.Cost + 0.5)
		if len(failed) == 0 || len(failed) == 42 || done < 16 || done+len(failed) != 42 {
			t.Fatalf("完成 %d 个，失败 %d 个", done, len(failed))
		}
		if elapsed > 2200*time.Millisecond {
			t.Fatalf("阶段上限没有生效，耗时 %v", elapsed)
		}
		for _, issue := range failed {
			if !approx(issue.Amount, 1) || !strings.Contains(issue.Reason, "超过允许的时间") {
				t.Fatalf("T14=%+v", issue)
			}
		}
		// 已读完的照常分摊，失败的进入“没分到分组的上游成本”，C 与分组成本一致。
		if !approx(response.AttributedCost, g1.Cost) {
			t.Fatalf("C=%v g1=%+v", response.AttributedCost, g1)
		}
	})
	t.Run("单个账号读完才发现超过单次时限：这个账号不参与分摊", func(t *testing.T) {
		f := manyAccountFixture(1, 120*time.Millisecond)
		f.service.groupProfitTimeouts = groupProfitTimeouts{total: 2 * time.Second, stage: time.Second, request: 50 * time.Millisecond}
		f.platform.accountGroupIgnoreCtx = true
		response := f.run(t)
		if len(profitIssues(response, issueAccountReadFailed)) != 1 || !approx(profitGroup(t, response, "1").Cost, 0) {
			t.Fatalf("超时的账号应报 T14 且不分摊：issues=%+v groups=%+v", response.Issues, response.Groups)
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
		f.platform.groupsDelay = 3 * time.Second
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
	calls := len(f.platform.accountGroupCalls)
	f.platform.accountGroupMu.Unlock()
	if calls > groupProfitAccountWorkers {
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
func TestGroupProfitTodayFailedSameNameAccountsAreLabelledByID(t *testing.T) {
	f := newProfitFixture(
		[]profitSite{
			{ID: "s", Cost: 100, Items: []upstream.KeyUsageTodayItem{{KeyID: "k1", KeyName: "甲", TodayAmount: 100}}},
			{ID: "t", Cost: 30, Items: []upstream.KeyUsageTodayItem{{KeyID: "k2", KeyName: "乙", TodayAmount: 30}}},
		},
		[]my_sites.RealConnection{
			profitConn("s", "k1", "141", "Claude"), profitConn("s", "k1", "524", "Claude"), profitConn("t", "k2", "30", "独一个"),
		},
	)
	f.platform.adminGroups = []upstream.AdminGroupInfo{{ID: "1", Name: "分组一"}}
	f.platform.siteGroupStats = []upstream.AccountGroupStat{{GroupID: "1", ActualCost: 200}}
	timeout := &upstream.RequestError{MessageKey: upstream.ErrorAuth, UpstreamMessage: "timeout"}
	f.platform.accountGroupErr = map[string]error{"141": timeout, "524": timeout, "30": timeout}
	response := f.run(t)
	names := map[string]int{}
	for _, issue := range profitIssues(response, issueAccountReadFailed) {
		names[issue.AccountName]++
	}
	if len(names) != 3 || names["Claude（编号 141）"] != 1 || names["Claude（编号 524）"] != 1 || names["独一个"] != 1 {
		t.Fatalf("同名账号应带编号、不重名的不带：%+v", names)
	}
}

// 全站统计里明确返回了有用量、但营收为 0 且没分到成本的分组：照样列出（营收、成本、利润都是 0）；
// 没有任何用量的分组（只在分组清单里）不列。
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
