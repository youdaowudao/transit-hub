package dashboard

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"transithub/backend/internal/modules/upstream"
	"transithub/backend/internal/shared/authctx"
	"transithub/backend/internal/shared/workspacescope"
)

// marginRepo 在 fakeMetricsRepository 上补一个工作区校验：可以让第 N 次校验失败，用来模拟读取期间切换工作区。
type marginRepo struct {
	*fakeMetricsRepository
	mu          sync.Mutex
	verifyCalls int
	failOnCall  int // 第几次校验返回 ErrChanged；0 表示不失败
	verifyErr   error
	delayOnCall int // 第几次校验要等 verifyDelay（遇到 ctx 结束立刻返回）；0 表示不等
	verifyDelay time.Duration
}

func (r *marginRepo) verifyOperatingScope(ctx context.Context, _ workspacescope.Scope) error {
	r.mu.Lock()
	r.verifyCalls++
	call := r.verifyCalls
	r.mu.Unlock()
	if r.delayOnCall != 0 && call == r.delayOnCall {
		if err := fakeSleep(ctx, r.verifyDelay); err != nil {
			return err
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.verifyErr != nil {
		return r.verifyErr
	}
	if r.failOnCall != 0 && r.verifyCalls == r.failOnCall {
		return workspacescope.ErrChanged
	}
	return nil
}

type marginFixture struct {
	service  *MetricsService
	platform *fakePlatformClient
	repo     *marginRepo
	scope    workspacescope.Scope
	now      time.Time
}

// 固定“现在”为业务日 2031-03-02 中午（新加坡时间），这样往前数 7 天会跨月：
// 昨天 03-01，最近 7 天 = 02-23..03-01，前 7 天 = 02-16..02-22，今天对比的上期 = 02-23..03-01。
func newMarginFixture() *marginFixture {
	now := time.Date(2031, 3, 2, 4, 0, 0, 0, time.UTC)
	store := newFakeSessionStore()
	store.set("user-1", "account-1", AdminSession{Session: authenticatedSession()})
	platform := &fakePlatformClient{}
	repo := &marginRepo{fakeMetricsRepository: &fakeMetricsRepository{}}
	service := NewMetricsService(store, platform, &fakeUpstreamLister{}, repo, &fakeAdminAccounts{current: map[string]string{"user-1": "account-1"}})
	service.now = func() time.Time { return now }
	return &marginFixture{service: service, platform: platform, repo: repo, now: now,
		scope: workspacescope.Scope{UserID: "user-1", AdminAccountID: "account-1", CreatedAt: "2031-01-01T00:00:00Z"}}
}

func marginDay(date string, status string, revenue, purchase, operating, discount float64) DailySnapshot {
	day, _ := time.Parse("2006-01-02", date)
	return DailySnapshot{Date: day, SettlementStatus: status, TodayProfit: &revenue, TodayPurchase: &purchase, OperatingCost: &operating, RevenueDiscount: &discount, AdjustedNetProfit: ptrFloat64(revenue - discount - operating)}
}

func (f *marginFixture) days(rows ...DailySnapshot) { f.repo.dailyStatsSnapshots = rows }

func (f *marginFixture) run(t *testing.T, mode string) MarginChangeResponse {
	t.Helper()
	response, err := f.service.MarginChange(context.Background(), f.scope, mode)
	if err != nil {
		t.Fatalf("MarginChange(%s) error: %v", mode, err)
	}
	return response
}

func closeTo(a, b float64) bool { return math.Abs(a-b) < 1e-12 }

func TestMarginRangesAcrossMonth(t *testing.T) {
	cases := []struct {
		mode, today                              string
		currentFrom, currentTo, prevFrom, prevTo string
	}{
		{MarginMode7dVsPrev7d, "2031-03-02", "2031-02-23", "2031-03-01", "2031-02-16", "2031-02-22"},
		{MarginModeTodayVs7d, "2031-03-02", "2031-03-02", "2031-03-02", "2031-02-23", "2031-03-01"},
		{MarginMode7dVsPrev7d, "2032-01-03", "2031-12-27", "2032-01-02", "2031-12-20", "2031-12-26"}, // 跨年
		{MarginMode7dVsPrev7d, "2032-03-05", "2032-02-27", "2032-03-04", "2032-02-20", "2032-02-26"}, // 闰年二月
	}
	for _, tc := range cases {
		current, previous, err := marginRanges(tc.mode, tc.today)
		if err != nil || current != [2]string{tc.currentFrom, tc.currentTo} || previous != [2]string{tc.prevFrom, tc.prevTo} {
			t.Errorf("%s %s: current=%v previous=%v err=%v", tc.mode, tc.today, current, previous, err)
		}
	}
	if _, _, err := marginRanges("whatever", "2031-03-02"); !errors.Is(err, ErrMarginInvalidMode) {
		t.Fatalf("无效 mode 应报 ErrMarginInvalidMode：%v", err)
	}
}

func TestMarginValidDates(t *testing.T) {
	f := newMarginFixture()
	partialZeroDiscount := marginDay("2031-02-24", SettlementStatusPartialHigh, 100, 50, 60, 0)
	missingField := marginDay("2031-02-25", SettlementStatusFinal, 100, 50, 60, 0)
	missingField.OperatingCost = nil
	f.days(
		marginDay("2031-02-23", SettlementStatusFinal, 100, 50, 60, 10),
		partialZeroDiscount,
		missingField,
		marginDay("2031-02-26", SettlementStatusProvisional, 100, 50, 60, 0), // 未日结
		marginDay("2031-02-27", SettlementStatusPartial, 100, 50, 60, 0),     // 状态不符
		// 02-28 没有这一行
		marginDay("2031-03-01", SettlementStatusFinal, 200, 100, 120, 0),
	)
	response := f.run(t, MarginMode7dVsPrev7d)
	current := response.Current
	if current.From != "2031-02-23" || current.To != "2031-03-01" {
		t.Fatalf("日期范围 %+v", current)
	}
	if strings.Join(current.ValidDates, ",") != "2031-02-23,2031-02-24,2031-03-01" ||
		strings.Join(current.NotSettledDates, ",") != "2031-02-26,2031-02-27,2031-02-28" ||
		strings.Join(current.IncompleteDates, ",") != "2031-02-25" ||
		strings.Join(current.PartialDates, ",") != "2031-02-24" {
		t.Fatalf("T23 日期表不对：%+v", current)
	}
	if !closeTo(*current.Revenue, 400) || !closeTo(*current.Discount, 10) || !closeTo(*current.Upstream, 200) || !closeTo(*current.Operating, 240) {
		t.Fatalf("金额合计不对：%+v", current)
	}
	if !closeTo(*current.UpstreamShare, 0.5) || !closeTo(*current.OtherShare, 0.1) || !closeTo(*current.DiscountShare, 0.025) {
		t.Fatalf("占比不对：%+v", current)
	}
	wantMargin := (400.0 - 10 - 240) / (400 - 10)
	if !closeTo(*current.Margin, wantMargin) {
		t.Fatalf("利润率 %v，应为 %v", *current.Margin, wantMargin)
	}
	// 上期整段都没有记录：金额为空，不是 0。
	previous := response.Previous
	if previous.Revenue != nil || previous.Margin != nil || len(previous.ValidDates) != 0 || len(previous.NotSettledDates) != 7 || response.Effects != nil {
		t.Fatalf("没有有效日期的段：%+v effects=%+v", previous, response.Effects)
	}
	if got := f.repo.dailyStatsRanges; len(got) != 1 || got[0] != "2031-02-16..2031-03-01" {
		t.Fatalf("ListDailyStats 读取范围 %v", got)
	}
}

func TestMarginEffectsSumToChange(t *testing.T) {
	f := newMarginFixture()
	var rows []DailySnapshot
	// 上期：营收 700，上游成本 350，其他成本 70，折扣 35。
	for _, day := range []string{"2031-02-16", "2031-02-17", "2031-02-18", "2031-02-19", "2031-02-20", "2031-02-21", "2031-02-22"} {
		rows = append(rows, marginDay(day, SettlementStatusFinal, 100, 50, 60, 5))
	}
	// 本期：营收 1400，上游成本 910，其他成本 校正后 140，折扣 70。
	for _, day := range []string{"2031-02-23", "2031-02-24", "2031-02-25", "2031-02-26", "2031-02-27", "2031-02-28", "2031-03-01"} {
		rows = append(rows, marginDay(day, SettlementStatusFinal, 200, 130, 150, 10))
	}
	f.days(rows...)
	response := f.run(t, MarginMode7dVsPrev7d)
	effects := response.Effects
	if effects == nil || !closeTo(effects.Upstream+effects.Other+effects.Discount, effects.Total) || !closeTo(effects.Total, *response.Current.Margin-*response.Previous.Margin) {
		t.Fatalf("三项之和必须等于利润率变化：%+v current=%v previous=%v", effects, *response.Current.Margin, *response.Previous.Margin)
	}
	u0, o0, d0 := *response.Previous.UpstreamShare, *response.Previous.OtherShare, *response.Previous.DiscountShare
	u1, o1, d1 := *response.Current.UpstreamShare, *response.Current.OtherShare, *response.Current.DiscountShare
	if !closeTo(effects.Upstream, marginOf(u1, o0, d0)-marginOf(u0, o0, d0)) || !closeTo(effects.Other, marginOf(u1, o1, d0)-marginOf(u1, o0, d0)) || !closeTo(effects.Discount, marginOf(u1, o1, d1)-marginOf(u1, o1, d0)) {
		t.Fatalf("按固定顺序逐项替换的结果不对：%+v", effects)
	}
}

// 只改折扣：另外两项为 0；只改上游成本：只有上游一项有值；只改其他成本：只有其他一项有值。
func TestMarginSingleFactorEffects(t *testing.T) {
	run := func(u0, u1, o0, o1, d0, d1 float64) *MarginEffects {
		f := newMarginFixture()
		f.days(
			marginDay("2031-02-22", SettlementStatusFinal, 100, u0, o0, d0),
			marginDay("2031-03-01", SettlementStatusFinal, 100, u1, o1, d1),
		)
		// 用 7d_vs_prev7d：每段只有 1 个有效日期，其他日期没有记录，不影响比例。
		response := f.run(t, MarginMode7dVsPrev7d)
		if response.Effects == nil {
			t.Fatalf("利润率都不为空时应有三项影响：%+v %+v", response.Current, response.Previous)
		}
		return response.Effects
	}
	onlyDiscount := run(50, 50, 60, 60, 0, 10)
	if !closeTo(onlyDiscount.Upstream, 0) || !closeTo(onlyDiscount.Other, 0) || onlyDiscount.Discount == 0 {
		t.Fatalf("只改折扣：%+v", onlyDiscount)
	}
	onlyUpstream := run(50, 70, 60, 80, 5, 5) // 其他成本 = O−U = 10 不变
	if onlyUpstream.Upstream == 0 || !closeTo(onlyUpstream.Other, 0) || !closeTo(onlyUpstream.Discount, 0) {
		t.Fatalf("只改上游成本：%+v", onlyUpstream)
	}
	onlyOther := run(50, 50, 60, 75, 5, 5)
	if !closeTo(onlyOther.Upstream, 0) || onlyOther.Other == 0 || !closeTo(onlyOther.Discount, 0) {
		t.Fatalf("只改其他成本：%+v", onlyOther)
	}
}

func TestMarginNullRules(t *testing.T) {
	t.Run("R<=0：占比和利润率都为空，金额仍显示", func(t *testing.T) {
		f := newMarginFixture()
		f.days(marginDay("2031-03-01", SettlementStatusFinal, 0, 5, 7, 0), marginDay("2031-02-22", SettlementStatusFinal, 100, 50, 60, 0))
		response := f.run(t, MarginMode7dVsPrev7d)
		current := response.Current
		if current.Revenue == nil || *current.Revenue != 0 || current.UpstreamShare != nil || current.OtherShare != nil || current.DiscountShare != nil || current.Margin != nil || response.Effects != nil {
			t.Fatalf("%+v effects=%+v", current, response.Effects)
		}
	})
	t.Run("R−D<=0：利润率和三项影响为空，占比仍有值", func(t *testing.T) {
		f := newMarginFixture()
		f.days(marginDay("2031-03-01", SettlementStatusFinal, 100, 50, 60, 100), marginDay("2031-02-22", SettlementStatusFinal, 100, 50, 60, 0))
		response := f.run(t, MarginMode7dVsPrev7d)
		current := response.Current
		if current.Margin != nil || current.UpstreamShare == nil || !closeTo(*current.DiscountShare, 1) || response.Effects != nil || response.Previous.Margin == nil {
			t.Fatalf("%+v effects=%+v", current, response.Effects)
		}
	})
	t.Run("有效日期的金额全是 0：金额为 0 而不是空", func(t *testing.T) {
		f := newMarginFixture()
		f.days(marginDay("2031-03-01", SettlementStatusFinal, 0, 0, 0, 0))
		response := f.run(t, MarginMode7dVsPrev7d)
		if response.Current.Revenue == nil || *response.Current.Revenue != 0 || response.Previous.Revenue != nil {
			t.Fatalf("current=%+v previous=%+v", response.Current, response.Previous)
		}
	})
	t.Run("折扣为空按 0 计", func(t *testing.T) {
		f := newMarginFixture()
		row := marginDay("2031-03-01", SettlementStatusFinal, 100, 50, 60, 0)
		row.RevenueDiscount = nil
		f.days(row)
		response := f.run(t, MarginMode7dVsPrev7d)
		if response.Current.Discount == nil || *response.Current.Discount != 0 || !closeTo(*response.Current.Margin, 0.4) {
			t.Fatalf("%+v", response.Current)
		}
	})
	t.Run("金额不是有限数值：按金额不全处理", func(t *testing.T) {
		f := newMarginFixture()
		row := marginDay("2031-03-01", SettlementStatusFinal, 100, 50, 60, 0)
		row.TodayPurchase = ptrFloat64(math.NaN())
		f.days(row)
		response := f.run(t, MarginMode7dVsPrev7d)
		if len(response.Current.IncompleteDates) != 1 || response.Current.Revenue != nil {
			t.Fatalf("%+v", response.Current)
		}
	})
}

func TestMarginTodayMode(t *testing.T) {
	f := newMarginFixture()
	f.days(marginDay("2031-02-23", SettlementStatusFinal, 100, 50, 60, 0), marginDay("2031-03-01", SettlementStatusFinal, 100, 50, 60, 0))
	t.Run("缺少实时行", func(t *testing.T) {
		_, err := f.service.MarginChange(context.Background(), f.scope, MarginModeTodayVs7d)
		if !errors.Is(err, ErrMarginTodayIncomplete) {
			t.Fatalf("err=%v", err)
		}
	})
	t.Run("某一项为空", func(t *testing.T) {
		at := f.now
		f.repo.latestSnapshot = &DailySnapshot{SnapshotSource: SnapshotSourceLiveCache, ObservedAt: &at, TodayProfit: ptrFloat64(100), TodayPurchase: ptrFloat64(50), OperatingCost: ptrFloat64(60)}
		_, err := f.service.MarginChange(context.Background(), f.scope, MarginModeTodayVs7d)
		if !errors.Is(err, ErrMarginTodayIncomplete) {
			t.Fatalf("err=%v", err)
		}
	})
	t.Run("来源不是实时缓存", func(t *testing.T) {
		at := f.now
		f.repo.latestSnapshot = &DailySnapshot{SnapshotSource: "backfill", ObservedAt: &at, TodayProfit: ptrFloat64(100), TodayPurchase: ptrFloat64(50), OperatingCost: ptrFloat64(60), AdjustedNetProfit: ptrFloat64(40)}
		if _, err := f.service.MarginChange(context.Background(), f.scope, MarginModeTodayVs7d); !errors.Is(err, ErrMarginTodayIncomplete) {
			t.Fatalf("err=%v", err)
		}
	})
	t.Run("四项齐全", func(t *testing.T) {
		at := f.now.Add(-time.Minute)
		f.repo.latestSnapshot = &DailySnapshot{SnapshotSource: SnapshotSourceLiveCache, ObservedAt: &at, TodayProfit: ptrFloat64(300), TodayPurchase: ptrFloat64(120), OperatingCost: ptrFloat64(150), AdjustedNetProfit: ptrFloat64(150)}
		response := f.run(t, MarginModeTodayVs7d)
		if response.Current.From != "2031-03-02" || response.Current.To != "2031-03-02" || len(response.Current.ValidDates) != 1 || response.Current.TodayObservedAt == nil || !response.Current.TodayObservedAt.Equal(at) {
			t.Fatalf("今天：%+v", response.Current)
		}
		if response.Previous.From != "2031-02-23" || response.Previous.To != "2031-03-01" || len(response.Previous.ValidDates) != 2 || len(response.Previous.NotSettledDates) != 5 {
			t.Fatalf("上期：%+v", response.Previous)
		}
		if got := f.repo.dailyStatsRanges; got[len(got)-1] != "2031-02-23..2031-03-01" {
			t.Fatalf("今天模式只读上期的结算记录：%v", got)
		}
	})
}

func TestMarginGroupShares(t *testing.T) {
	groups := []upstream.AdminGroupInfo{{ID: "1", Name: "分组一"}, {ID: "2", Name: "分组二"}, {ID: "3", Name: "分组三"}}
	current := []upstream.AccountGroupStat{{GroupID: "1", ActualCost: 50}, {GroupID: "2", ActualCost: 30}, {GroupID: "4", GroupName: "只在本期", ActualCost: 20}}
	previous := []upstream.AccountGroupStat{{GroupID: "1", ActualCost: 20}, {GroupID: "2", ActualCost: 20}, {GroupID: "3", ActualCost: 60}}
	result := marginGroupShares(groups, current, previous)
	byID := map[string]MarginGroupShare{}
	var order []string
	for _, item := range result {
		byID[item.GroupID] = item
		order = append(order, item.GroupID)
	}
	if len(result) != 4 {
		t.Fatalf("应出现 4 个分组：%+v", result)
	}
	check := func(id string, cur, prev, change float64) {
		item := byID[id]
		if item.CurrentShare == nil || item.PreviousShare == nil || item.Change == nil || !closeTo(*item.CurrentShare, cur) || !closeTo(*item.PreviousShare, prev) || !closeTo(*item.Change, change) {
			t.Errorf("分组 %s：%+v", id, item)
		}
	}
	check("1", 0.5, 0.2, 0.3)
	check("2", 0.3, 0.2, 0.1)
	check("3", 0, 0.6, -0.6) // 本期没有出现：占比为 0
	check("4", 0.2, 0, 0.2)  // 上期没有出现：占比为 0
	if byID["4"].GroupName != "只在本期" || byID["3"].GroupName != "分组三" {
		t.Fatalf("分组名称：%+v", result)
	}
	if strings.Join(order, ",") != "3,1,4,2" {
		t.Fatalf("应按变化的绝对值从大到小排序：%v", order)
	}
	// 某一段合计为 0：这一段的占比和变化都为空。
	empty := marginGroupShares(groups, []upstream.AccountGroupStat{{GroupID: "1", ActualCost: 0}}, previous)
	for _, item := range empty {
		if item.CurrentShare != nil || item.Change != nil || item.PreviousShare == nil {
			t.Fatalf("本期合计为 0：%+v", item)
		}
	}
	if len(marginGroupShares(groups, nil, nil)) != 0 {
		t.Fatal("两段都没有用量时不应有分组")
	}
}

func TestMarginReadsMainSiteRanges(t *testing.T) {
	f := newMarginFixture()
	f.days(marginDay("2031-03-01", SettlementStatusFinal, 100, 50, 60, 0))
	f.platform.adminGroups = []upstream.AdminGroupInfo{{ID: "1", Name: "分组一"}}
	f.platform.siteGroupStats = []upstream.AccountGroupStat{{GroupID: "1", ActualCost: 10}}
	response := f.run(t, MarginMode7dVsPrev7d)
	if got := strings.Join(f.platform.siteGroupStatsRanges, "|"); got != "2031-02-23..2031-03-01|2031-02-16..2031-02-22" {
		t.Fatalf("主站读取范围 %s", got)
	}
	if len(response.Groups) != 1 || response.Groups[0].GroupName != "分组一" || response.Groups[0].Change == nil || *response.Groups[0].Change != 0 {
		t.Fatalf("分组：%+v", response.Groups)
	}
	if f.repo.verifyCalls != 2 {
		t.Fatalf("读取前、返回前各校验一次，实际 %d 次", f.repo.verifyCalls)
	}
}

func TestMarginReadFailures(t *testing.T) {
	cases := []struct {
		name  string
		setup func(*marginFixture)
		step  string
	}{
		{"分组清单失败", func(f *marginFixture) { f.platform.adminGroupsErr = errors.New("boom") }, "读取主站分组清单"},
		{"主站分组营收失败", func(f *marginFixture) {
			f.platform.siteGroupStatsErr = &upstream.RequestError{MessageKey: upstream.ErrorAuth}
		}, "读取本期各分组营收"},
		{"读本站结算记录失败", func(f *marginFixture) { f.repo.dailyStatsErr = errors.New("db down") }, "读取每天的结算记录"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newMarginFixture()
			f.repo.dailyStatsSnapshots = nil
			tc.setup(f)
			_, err := f.service.MarginChange(context.Background(), f.scope, MarginMode7dVsPrev7d)
			var readErr *marginReadError
			if !errors.As(err, &readErr) || readErr.Step != tc.step || !strings.Contains(readErr.Reason(), "没有修改主站，可以点“重新读取”") || !strings.Contains(readErr.Reason(), tc.step+"失败") {
				t.Fatalf("err=%v", err)
			}
		})
	}
}

func TestMarginRejectsInvalidModeBeforeAnyRead(t *testing.T) {
	f := newMarginFixture()
	for _, mode := range []string{"", "today", "7d_vs_prev7d,today_vs_7d", "TODAY_VS_7D"} {
		if _, err := f.service.MarginChange(context.Background(), f.scope, mode); !errors.Is(err, ErrMarginInvalidMode) {
			t.Fatalf("mode %q: %v", mode, err)
		}
	}
	if f.repo.verifyCalls != 0 || len(f.repo.dailyStatsRanges) != 0 {
		t.Fatal("无效 mode 不应读取任何数据")
	}
}

func TestMarginWorkspaceChangedDuringReadDiscardsResult(t *testing.T) {
	f := newMarginFixture()
	f.days(marginDay("2031-03-01", SettlementStatusFinal, 100, 50, 60, 0))
	f.repo.failOnCall = 2 // 返回前的第二次校验失败
	response, err := f.service.MarginChange(context.Background(), f.scope, MarginMode7dVsPrev7d)
	if !errors.Is(err, workspacescope.ErrChanged) || len(response.Groups) != 0 || response.Mode != "" {
		t.Fatalf("response=%+v err=%v", response, err)
	}
	f = newMarginFixture()
	f.repo.failOnCall = 1
	if _, err := f.service.MarginChange(context.Background(), f.scope, MarginMode7dVsPrev7d); !errors.Is(err, workspacescope.ErrChanged) || len(f.repo.dailyStatsRanges) != 0 {
		t.Fatalf("读取前校验失败时不应读取任何数据：%v", err)
	}
}

type slowSessionSync struct {
	delay   time.Duration
	session upstream.Session
}

func (s slowSessionSync) SyncAdminSession(context.Context, string, string, upstream.Session, string) error {
	return nil
}
func (s slowSessionSync) StoredSession(context.Context, string, string) (upstream.Session, bool, error) {
	return s.session, true, nil
}

// 取会话这一步不能取消，也不占读取的时限：时限从拿到会话之后才开始算。
func (s slowSessionSync) RequireSession(context.Context, string, string) (upstream.Session, error) {
	time.Sleep(s.delay)
	return s.session, nil
}

// 时限整体缩小 100 倍（20 秒 → 0.2 秒）：取会话慢到超过时限，后续读取仍能完成；后续读取累计超过时限才算超时。
func TestMarginTimeoutStartsAfterSession(t *testing.T) {
	t.Run("取会话慢过时限，后续读取仍完成", func(t *testing.T) {
		f := newMarginFixture()
		f.service.marginTimeout = 200 * time.Millisecond
		f.service.SetMySiteSync(slowSessionSync{delay: 300 * time.Millisecond, session: authenticatedSession()})
		f.platform.groupsDelay = 50 * time.Millisecond
		f.platform.siteGroupStatsDelay = 50 * time.Millisecond
		f.days(marginDay("2031-03-01", SettlementStatusFinal, 100, 50, 60, 0))
		started := time.Now()
		response, err := f.service.MarginChange(context.Background(), f.scope, MarginMode7dVsPrev7d)
		if err != nil || response.Mode != MarginMode7dVsPrev7d || time.Since(started) < 300*time.Millisecond {
			t.Fatalf("err=%v elapsed=%v", err, time.Since(started))
		}
	})
	t.Run("后续读取累计超过时限：整体超时，不返回部分结果", func(t *testing.T) {
		f := newMarginFixture()
		f.service.marginTimeout = 200 * time.Millisecond
		f.platform.groupsDelay = 80 * time.Millisecond
		f.platform.siteGroupStatsDelay = 80 * time.Millisecond // 清单 + 两段共 240 毫秒
		f.days(marginDay("2031-03-01", SettlementStatusFinal, 100, 50, 60, 0))
		response, err := f.service.MarginChange(context.Background(), f.scope, MarginMode7dVsPrev7d)
		var readErr *marginReadError
		if !errors.As(err, &readErr) || !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(readErr.Reason(), "读取超过允许的时间") || !strings.Contains(readErr.Reason(), "重新读取") || response.Mode != "" || len(response.Groups) != 0 {
			t.Fatalf("response=%+v err=%v", response, err)
		}
	})
	t.Run("返回前的工作区核对也算在时限里", func(t *testing.T) {
		f := newMarginFixture()
		f.service.marginTimeout = 200 * time.Millisecond
		f.platform.groupsDelay = 50 * time.Millisecond
		f.platform.siteGroupStatsDelay = 50 * time.Millisecond // 清单 + 两段共 150 毫秒，还在时限内
		f.repo.delayOnCall = 2
		f.repo.verifyDelay = 100 * time.Millisecond // 最后一次核对再花 100 毫秒，合计超过 200 毫秒
		f.days(marginDay("2031-03-01", SettlementStatusFinal, 100, 50, 60, 0))
		response, err := f.service.MarginChange(context.Background(), f.scope, MarginMode7dVsPrev7d)
		var readErr *marginReadError
		if !errors.As(err, &readErr) || !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(readErr.Reason(), "读取超过允许的时间") || response.Mode != "" || len(response.Groups) != 0 {
			t.Fatalf("超时后不能把结果当成有效数据返回：response=%+v err=%v", response, err)
		}
	})
	t.Run("请求被取消：返回取消错误", func(t *testing.T) {
		f := newMarginFixture()
		f.platform.groupsDelay = 2 * time.Second
		ctx, cancel := context.WithCancel(context.Background())
		time.AfterFunc(50*time.Millisecond, cancel)
		started := time.Now()
		_, err := f.service.MarginChange(ctx, f.scope, MarginMode7dVsPrev7d)
		var readErr *marginReadError
		if !errors.Is(err, context.Canceled) || errors.As(err, &readErr) || time.Since(started) > time.Second {
			t.Fatalf("err=%v elapsed=%v", err, time.Since(started))
		}
	})
}

func TestMarginChangeHandler(t *testing.T) {
	newHandler := func(f *marginFixture) *Handler { return &Handler{metricsService: f.service} }
	call := func(f *marginFixture, rawQuery string, withUser bool) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodGet, "/api/dashboard/margin-change?"+rawQuery, nil)
		if withUser {
			request = request.WithContext(authctx.WithUserID(request.Context(), "user-1"))
		}
		recorder := httptest.NewRecorder()
		newHandler(f).marginChange(recorder, request)
		return recorder
	}
	const workspace = "workspaceAdminAccountId=account-1&workspaceCreatedAt=2031-01-01T00%3A00%3A00Z"
	body := func(recorder *httptest.ResponseRecorder) map[string]string {
		var result map[string]string
		_ = json.Unmarshal(recorder.Body.Bytes(), &result)
		return result
	}
	t.Run("未登录", func(t *testing.T) {
		if got := call(newMarginFixture(), "mode=today_vs_7d&"+workspace, false); got.Code != http.StatusUnauthorized {
			t.Fatalf("code=%d", got.Code)
		}
	})
	for _, query := range []string{"", "mode=bad&" + workspace, "mode=today_vs_7d&mode=7d_vs_prev7d&" + workspace, workspace} {
		t.Run("无效 mode "+query, func(t *testing.T) {
			got := call(newMarginFixture(), query, true)
			if got.Code != http.StatusBadRequest || body(got)["reason"] != "对比方式无效，请重新选择后再读取。" || body(got)["message"] != ErrorMarginInvalidMode {
				t.Fatalf("code=%d body=%s", got.Code, got.Body.String())
			}
		})
	}
	t.Run("工作区参数缺失或多余", func(t *testing.T) {
		for _, query := range []string{"mode=today_vs_7d", "mode=today_vs_7d&workspaceAdminAccountId=a&workspaceCreatedAt=notatime", "mode=today_vs_7d&extra=1&" + workspace} {
			if got := call(newMarginFixture(), query, true); got.Code != http.StatusBadRequest || body(got)["message"] != ErrorMarginInvalidWorkspace {
				t.Fatalf("%s: code=%d body=%s", query, got.Code, got.Body.String())
			}
		}
	})
	t.Run("成功", func(t *testing.T) {
		f := newMarginFixture()
		f.days(marginDay("2031-03-01", SettlementStatusFinal, 100, 50, 60, 0))
		got := call(f, "mode=7d_vs_prev7d&"+workspace, true)
		var decoded MarginChangeResponse
		if got.Code != http.StatusOK || json.Unmarshal(got.Body.Bytes(), &decoded) != nil || decoded.Mode != MarginMode7dVsPrev7d || decoded.WorkspaceAdminAccountID != "account-1" {
			t.Fatalf("code=%d body=%s", got.Code, got.Body.String())
		}
	})
	t.Run("今天数据不全", func(t *testing.T) {
		got := call(newMarginFixture(), "mode=today_vs_7d&"+workspace, true)
		if got.Code != http.StatusUnprocessableEntity || body(got)["message"] != ErrorMarginTodayIncomplete || !strings.Contains(body(got)["reason"], "刷新仪表盘数据") {
			t.Fatalf("code=%d body=%s", got.Code, got.Body.String())
		}
	})
	t.Run("工作区已变化", func(t *testing.T) {
		f := newMarginFixture()
		f.repo.verifyErr = workspacescope.ErrChanged
		if got := call(f, "mode=7d_vs_prev7d&"+workspace, true); got.Code != http.StatusConflict || body(got)["message"] != ErrorMarginWorkspaceChanged {
			t.Fatalf("code=%d body=%s", got.Code, got.Body.String())
		}
	})
	t.Run("读取失败", func(t *testing.T) {
		f := newMarginFixture()
		f.platform.siteGroupStatsErr = &upstream.RequestError{MessageKey: upstream.ErrorInvalidResponse}
		got := call(f, "mode=7d_vs_prev7d&"+workspace, true)
		if got.Code != http.StatusBadGateway || body(got)["message"] != ErrorMarginReadFailed || !strings.Contains(body(got)["reason"], "读取本期各分组营收失败，对象 主站（2031-02-23 至 2031-03-01），原因：主站返回的数据格式不正确") {
			t.Fatalf("code=%d body=%s", got.Code, got.Body.String())
		}
	})
	t.Run("检查工作区出错也要给出白话原因", func(t *testing.T) {
		f := newMarginFixture()
		f.repo.verifyErr = errors.New("db down")
		got := call(f, "mode=7d_vs_prev7d&"+workspace, true)
		if got.Code != http.StatusBadGateway || !strings.Contains(body(got)["reason"], "没有修改主站，可以点“重新读取”") {
			t.Fatalf("code=%d body=%s", got.Code, got.Body.String())
		}
	})
	t.Run("浏览器取消", func(t *testing.T) {
		f := newMarginFixture()
		f.platform.groupsDelay = 2 * time.Second
		ctx, cancel := context.WithCancel(authctx.WithUserID(context.Background(), "user-1"))
		time.AfterFunc(50*time.Millisecond, cancel)
		request := httptest.NewRequest(http.MethodGet, "/api/dashboard/margin-change?mode=7d_vs_prev7d&"+workspace, nil).WithContext(ctx)
		recorder := httptest.NewRecorder()
		newHandler(f).marginChange(recorder, request)
		if recorder.Code != 499 || recorder.Body.Len() != 0 {
			t.Fatalf("code=%d body=%q", recorder.Code, recorder.Body.String())
		}
	})
}
