package dashboard

import (
	"context"
	"errors"
	"fmt"
	"log"
	"math"
	"sort"
	"strings"
	"time"

	"transithub/backend/internal/modules/upstream"
	"transithub/backend/internal/shared/businesstime"
	"transithub/backend/internal/shared/workspacescope"
)

const (
	MarginModeTodayVs7d     = "today_vs_7d"
	MarginMode7dVsPrev7d    = "7d_vs_prev7d"
	marginReadTimeout       = 20 * time.Second // 取得会话之后，各项读取共用的时限
	marginPercentagePoint   = 100
	errMarginInvalidModeMsg = "对比方式无效，请重新选择后再读取。"
)

// ErrMarginInvalidMode 表示 mode 缺失、重复或取值不对，接口返回 400，页面显示 T25b。
var ErrMarginInvalidMode = errors.New(errMarginInvalidModeMsg)

// ErrMarginTodayIncomplete 表示今天的首页实时数据四项不全，整次对比不能进行（T23c）。
var ErrMarginTodayIncomplete = errors.New("今天的实时数据还不完整，暂时不能对比。请先点“刷新仪表盘数据”，再点“重新读取”")

// marginReadError 描述读取利润率对比失败的步骤、对象和原因（T25）。
type marginReadError struct {
	Step   string
	Object string
	Cause  error
}

func (e *marginReadError) Error() string {
	return "没有读完利润率对比：" + e.Step + "失败，对象 " + e.Object + "，原因：" + marginCauseText(e.Cause) + "。没有修改主站，可以点“重新读取”。"
}
func (e *marginReadError) Unwrap() error { return e.Cause }

// Reason 返回给前端显示的完整句子。
func (e *marginReadError) Reason() string { return e.Error() }

func marginCauseText(err error) string { return groupProfitCauseText(err) }

func newMarginReadError(step, object string, cause error) *marginReadError {
	if cause != nil && !errors.Is(cause, context.Canceled) {
		log.Printf("dashboard margin change: step failed step=%q object=%q err=%v", step, object, cause)
	}
	return &marginReadError{Step: step, Object: object, Cause: cause}
}

func marginStepError(step, object string, cause error) error {
	return newMarginReadError(step, object, cause)
}

type MarginChangeResponse struct {
	WorkspaceAdminAccountID string             `json:"workspaceAdminAccountId"`
	WorkspaceCreatedAt      string             `json:"workspaceCreatedAt"`
	Mode                    string             `json:"mode"`
	Current                 MarginPeriod       `json:"current"`
	Previous                MarginPeriod       `json:"previous"`
	Effects                 *MarginEffects     `json:"effects"` // 任一段利润率为空时为 null
	Groups                  []MarginGroupShare `json:"groups"`
	ObservedAt              time.Time          `json:"observedAt"`
}

type MarginPeriod struct {
	From            string     `json:"from"`
	To              string     `json:"to"`
	ValidDates      []string   `json:"validDates"`
	NotSettledDates []string   `json:"notSettledDates"` // T23a
	IncompleteDates []string   `json:"incompleteDates"` // T23b
	PartialDates    []string   `json:"partialDates"`    // T23e
	Revenue         *float64   `json:"revenue"`         // 没有有效日期时为 null
	Discount        *float64   `json:"discount"`
	Upstream        *float64   `json:"upstream"`
	Operating       *float64   `json:"operating"`
	UpstreamShare   *float64   `json:"upstreamShare"` // R<=0 时为 null
	OtherShare      *float64   `json:"otherShare"`
	DiscountShare   *float64   `json:"discountShare"`
	Margin          *float64   `json:"margin"` // R<=0 或 R−D<=0 时为 null
	TodayObservedAt *time.Time `json:"todayObservedAt,omitempty"`
}

// MarginEffects 的单位是“比例”（0.01 = 1 个百分点），页面乘以 100 显示百分点。
type MarginEffects struct {
	Upstream float64 `json:"upstream"`
	Other    float64 `json:"other"`
	Discount float64 `json:"discount"`
	Total    float64 `json:"total"`
}

type MarginGroupShare struct {
	GroupID       string   `json:"groupId"`
	GroupName     string   `json:"groupName"`
	CurrentShare  *float64 `json:"currentShare"`  // 该段合计为 0 时为 null；该段没有这个分组时为 0
	PreviousShare *float64 `json:"previousShare"` // 同上
	Change        *float64 `json:"change"`        // 本期占比 − 上期占比；两段都不为空时才有值
}

func marginShift(day string, days int) string { return operatingShift(day, days) }

// marginRanges 按 SPEC 5.4.1 算出本期、上期的起止日。
func marginRanges(mode, today string) (current, previous [2]string, err error) {
	yesterday := marginShift(today, -1)
	switch mode {
	case MarginModeTodayVs7d:
		return [2]string{today, today}, [2]string{marginShift(today, -7), yesterday}, nil
	case MarginMode7dVsPrev7d:
		return [2]string{marginShift(today, -7), yesterday}, [2]string{marginShift(today, -14), marginShift(today, -8)}, nil
	}
	return current, previous, ErrMarginInvalidMode
}

// marginTotals 是一段里有效日期的金额合计。
type marginTotals struct {
	revenue, discount, upstream, operating float64
}

func floatPtr(value float64) *float64 { return &value }

func marginFinite(values ...*float64) bool {
	for _, value := range values {
		if value == nil || math.IsNaN(*value) || math.IsInf(*value, 0) {
			return false
		}
	}
	return true
}

// marginDayStatus 判断过去的某一天能不能计入：结算状态必须是 final 或 partial_high，四项金额都有值（SPEC 5.4.2）。
// 返回：计入、状态不符或没有记录（T23a）、金额不全（T23b）、部分站点成本缺失（T23e）。
func marginDayStatus(row *DailySnapshot) (counted, notSettled, incomplete, partial bool) {
	if row == nil || (row.SettlementStatus != SettlementStatusFinal && row.SettlementStatus != SettlementStatusPartialHigh) {
		return false, true, false, false
	}
	if !marginFinite(row.TodayProfit, row.TodayPurchase, row.OperatingCost, row.AdjustedNetProfit) {
		return false, false, true, false
	}
	return true, false, false, row.SettlementStatus == SettlementStatusPartialHigh
}

func marginDiscount(row *DailySnapshot) float64 {
	if row.RevenueDiscount != nil && !math.IsNaN(*row.RevenueDiscount) && !math.IsInf(*row.RevenueDiscount, 0) {
		return *row.RevenueDiscount
	}
	return 0
}

func marginDays(from, to string) []string {
	var days []string
	for day := from; day <= to; day = marginShift(day, 1) {
		days = append(days, day)
	}
	return days
}

// buildMarginPeriod 把一段日期里的有效日期加总，并按 SPEC 5.4.3 算出占比和利润率。
func buildMarginPeriod(from, to string, byDay map[string]*DailySnapshot, today *DailySnapshot) MarginPeriod {
	period := MarginPeriod{From: from, To: to, ValidDates: []string{}, NotSettledDates: []string{}, IncompleteDates: []string{}, PartialDates: []string{}}
	var totals marginTotals
	add := func(day string, row *DailySnapshot) {
		period.ValidDates = append(period.ValidDates, day)
		totals.revenue += *row.TodayProfit
		totals.discount += marginDiscount(row)
		totals.upstream += *row.TodayPurchase
		totals.operating += *row.OperatingCost
	}
	if today != nil {
		add(from, today)
		period.TodayObservedAt = today.ObservedAt
	} else {
		for _, day := range marginDays(from, to) {
			counted, notSettled, incomplete, partial := marginDayStatus(byDay[day])
			switch {
			case counted:
				add(day, byDay[day])
				if partial {
					period.PartialDates = append(period.PartialDates, day)
				}
			case notSettled:
				period.NotSettledDates = append(period.NotSettledDates, day)
			case incomplete:
				period.IncompleteDates = append(period.IncompleteDates, day)
			}
		}
	}
	if len(period.ValidDates) == 0 {
		return period
	}
	period.Revenue, period.Discount = floatPtr(totals.revenue), floatPtr(totals.discount)
	period.Upstream, period.Operating = floatPtr(totals.upstream), floatPtr(totals.operating)
	if totals.revenue > 0 {
		period.UpstreamShare = floatPtr(totals.upstream / totals.revenue)
		period.OtherShare = floatPtr((totals.operating - totals.upstream) / totals.revenue)
		period.DiscountShare = floatPtr(totals.discount / totals.revenue)
		if totals.revenue-totals.discount > 0 {
			period.Margin = floatPtr(marginOf(*period.UpstreamShare, *period.OtherShare, *period.DiscountShare))
		}
	}
	return period
}

// marginOf 是利润率 m = 1 − (u + o) ÷ (1 − d)。
func marginOf(u, o, d float64) float64 { return 1 - (u+o)/(1-d) }

// marginEffects 按“上游成本 → 其他成本 → 折扣”的固定顺序逐项替换，三项之和恰好等于两段利润率之差。
func marginEffects(previous, current MarginPeriod) *MarginEffects {
	if previous.Margin == nil || current.Margin == nil {
		return nil
	}
	u0, o0, d0 := *previous.UpstreamShare, *previous.OtherShare, *previous.DiscountShare
	u1, o1, d1 := *current.UpstreamShare, *current.OtherShare, *current.DiscountShare
	upstreamEffect := marginOf(u1, o0, d0) - marginOf(u0, o0, d0)
	otherEffect := marginOf(u1, o1, d0) - marginOf(u1, o0, d0)
	discountEffect := marginOf(u1, o1, d1) - marginOf(u1, o1, d0)
	return &MarginEffects{Upstream: upstreamEffect, Other: otherEffect, Discount: discountEffect, Total: *current.Margin - *previous.Margin}
}

// marginGroupShares 计算每个分组在两段里的营收占比及变化（SPEC 5.4.4）。按变化的绝对值从大到小排序，没有变化值的排在最后。
func marginGroupShares(groups []upstream.AdminGroupInfo, current, previous []upstream.AccountGroupStat) []MarginGroupShare {
	names := map[string]string{}
	for _, group := range groups {
		if id := strings.TrimSpace(group.ID); id != "" {
			names[id] = strings.TrimSpace(group.Name)
		}
	}
	sum := func(stats []upstream.AccountGroupStat) (map[string]float64, float64) {
		byGroup := map[string]float64{}
		var total float64
		for _, stat := range stats {
			id := strings.TrimSpace(stat.GroupID)
			if id == "" {
				continue
			}
			if names[id] == "" {
				names[id] = strings.TrimSpace(stat.GroupName)
			}
			byGroup[id] += stat.ActualCost
			total += stat.ActualCost
		}
		return byGroup, total
	}
	currentByGroup, currentTotal := sum(current)
	previousByGroup, previousTotal := sum(previous)
	seen := map[string]struct{}{}
	var ids []string
	for _, byGroup := range []map[string]float64{currentByGroup, previousByGroup} {
		for id := range byGroup {
			if _, ok := seen[id]; !ok {
				seen[id] = struct{}{}
				ids = append(ids, id)
			}
		}
	}
	share := func(byGroup map[string]float64, total float64, id string) *float64 {
		if total <= 0 {
			return nil
		}
		return floatPtr(byGroup[id] / total)
	}
	result := make([]MarginGroupShare, 0, len(ids))
	for _, id := range ids {
		item := MarginGroupShare{GroupID: id, GroupName: names[id], CurrentShare: share(currentByGroup, currentTotal, id), PreviousShare: share(previousByGroup, previousTotal, id)}
		if item.CurrentShare != nil && item.PreviousShare != nil {
			item.Change = floatPtr(*item.CurrentShare - *item.PreviousShare)
		}
		result = append(result, item)
	}
	sort.SliceStable(result, func(i, j int) bool {
		a, b := result[i], result[j]
		if (a.Change == nil) != (b.Change == nil) {
			return a.Change != nil
		}
		if a.Change != nil && math.Abs(*a.Change) != math.Abs(*b.Change) {
			return math.Abs(*a.Change) > math.Abs(*b.Change)
		}
		return a.GroupID < b.GroupID
	})
	return result
}

// MarginChange 读取“利润率为什么变了”的数据：整体拆解只读本站记录，分组营收占比读取主站。
// 取会话这一步沿用现有写法，不能中途取消；取到会话之后各项读取共用 20 秒（SPEC 5.4.5）。
func (s *MetricsService) MarginChange(ctx context.Context, scope workspacescope.Scope, mode string) (MarginChangeResponse, error) {
	if mode != MarginModeTodayVs7d && mode != MarginMode7dVsPrev7d {
		return MarginChangeResponse{}, ErrMarginInvalidMode
	}
	if s == nil || s.metricsRepo == nil {
		return MarginChangeResponse{}, ErrOperatingInsightsUnavailable
	}
	verifier, ok := s.metricsRepo.(operatingScopeVerifier)
	if !ok {
		return MarginChangeResponse{}, ErrOperatingInsightsUnavailable
	}
	if err := verifier.verifyOperatingScope(ctx, scope); err != nil {
		return MarginChangeResponse{}, err
	}
	now := s.currentTime()
	today := businesstime.DateAt(now)
	currentRange, previousRange, err := marginRanges(mode, today)
	if err != nil {
		return MarginChangeResponse{}, err
	}
	history := map[string]*DailySnapshot{}
	earliest := previousRange[0]
	rows, err := s.metricsRepo.ListDailyStats(ctx, scope.UserID, scope.AdminAccountID, earliest, marginShift(today, -1))
	if err != nil {
		return MarginChangeResponse{}, marginStepError("读取每天的结算记录", scope.AdminAccountID, err)
	}
	for i := range rows {
		history[rows[i].Date.Format("2006-01-02")] = &rows[i]
	}
	var live *DailySnapshot
	if mode == MarginModeTodayVs7d {
		row, err := s.metricsRepo.LatestDashboardSnapshot(ctx, scope.UserID, scope.AdminAccountID, today)
		if err != nil {
			return MarginChangeResponse{}, marginStepError("读取今天的首页数据", scope.AdminAccountID, err)
		}
		if row == nil || row.SnapshotSource != SnapshotSourceLiveCache || !marginFinite(row.TodayProfit, row.TodayPurchase, row.OperatingCost, row.AdjustedNetProfit) {
			return MarginChangeResponse{}, ErrMarginTodayIncomplete
		}
		live = row
	}
	response := MarginChangeResponse{
		WorkspaceAdminAccountID: scope.AdminAccountID, WorkspaceCreatedAt: scope.CreatedAt, Mode: mode,
		Current:  buildMarginPeriod(currentRange[0], currentRange[1], history, live),
		Previous: buildMarginPeriod(previousRange[0], previousRange[1], history, nil),
		Groups:   []MarginGroupShare{}, ObservedAt: now,
	}
	response.Effects = marginEffects(response.Previous, response.Current)

	session, err := s.readOnlyAdminSession(ctx, scope.UserID, scope.AdminAccountID)
	if err != nil {
		return MarginChangeResponse{}, sessionStepError(ctx, err, func(_ context.Context, step, object string, cause error) error {
			return marginStepError(step, object, cause)
		})
	}
	timeout := s.marginTimeout
	if timeout <= 0 {
		timeout = marginReadTimeout
	}
	readCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	fail := func(step, object string, cause error) error {
		if parentErr := ctx.Err(); parentErr != nil {
			return parentErr
		}
		if cause == nil || errors.Is(readCtx.Err(), context.DeadlineExceeded) {
			// 20 秒用完了：无论具体哪个请求先报错，原因都是超时。
			cause = readCtx.Err()
		}
		return marginStepError(step, object, cause)
	}
	groups, err := s.platform.FetchAdminAllGroupsContext(readCtx, session)
	if err != nil {
		return MarginChangeResponse{}, fail("读取主站分组清单", "主站", err)
	}
	currentStats, err := s.platform.FetchSub2APIGroupStatsRange(readCtx, session, currentRange[0], currentRange[1])
	if err != nil {
		return MarginChangeResponse{}, fail("读取本期各分组营收", fmt.Sprintf("主站（%s 至 %s）", currentRange[0], currentRange[1]), err)
	}
	previousStats, err := s.platform.FetchSub2APIGroupStatsRange(readCtx, session, previousRange[0], previousRange[1])
	if err != nil {
		return MarginChangeResponse{}, fail("读取上期各分组营收", fmt.Sprintf("主站（%s 至 %s）", previousRange[0], previousRange[1]), err)
	}
	if err := readCtx.Err(); err != nil {
		return MarginChangeResponse{}, fail("读取各分组营收", "主站", err)
	}
	response.Groups = marginGroupShares(groups, currentStats, previousStats)
	// 读取期间切换了工作区或重建了工作区：丢弃全部结果。这次核对也算在 20 秒里：
	// 前面的读取用掉 19 秒、核对又花 3 秒时，不能把第 22 秒才得到的结果当成有效数据返回。
	if err := verifier.verifyOperatingScope(readCtx, scope); err != nil {
		if errors.Is(err, workspacescope.ErrChanged) {
			return MarginChangeResponse{}, err
		}
		return MarginChangeResponse{}, fail("核对工作区", scope.AdminAccountID, err)
	}
	if err := readCtx.Err(); err != nil {
		return MarginChangeResponse{}, fail("核对工作区", scope.AdminAccountID, err)
	}
	return response, nil
}
