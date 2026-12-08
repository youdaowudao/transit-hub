package dashboard

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"transithub/backend/internal/modules/upstream"
	"transithub/backend/internal/shared/businesstime"
)

const (
	groupProfitTotalTimeout     = 25 * time.Second // 取得会话之后，整次读取的总时限
	groupProfitAccountStageTime = 15 * time.Second // 按账号读取分组用量这一步的时限
	groupProfitAccountReadTime  = 5 * time.Second  // 单个账号一次读取的时限
	groupProfitAccountWorkers   = 8
	groupProfitHistoryDays      = 7
	reconcileTolerance          = 0.005
)

// groupProfitTimeouts 让测试可以缩短时限；零值使用上面的默认值。
type groupProfitTimeouts struct {
	total, stage, request time.Duration
}

func (t groupProfitTimeouts) resolve() groupProfitTimeouts {
	if t.total <= 0 {
		t.total = groupProfitTotalTimeout
	}
	if t.stage <= 0 {
		t.stage = groupProfitAccountStageTime
	}
	if t.request <= 0 {
		t.request = groupProfitAccountReadTime
	}
	return t
}

// groupProfitError 描述整次读取失败的步骤、对象和原因，由接口转成给用户看的白话提示。
type groupProfitError struct {
	Step   string
	Object string
	Cause  error
}

func (e *groupProfitError) Error() string {
	return e.Reason() + "。读取不会修改主站，可以点‘重试’再读一次。"
}

func (e *groupProfitError) Unwrap() error { return e.Cause }

// Reason 返回给前端显示的原因：哪一步失败、对象、原因。不带结尾的句号和下一步：
// 页面的“分组利润这次没有读出来：{reason}。读取不会修改主站，可以点“重试”再读一次。”会自己接上，
// 这里再写一遍会让同一句话重复出现。
func (e *groupProfitError) Reason() string {
	return fmt.Sprintf("%s失败，对象 %s，原因：%s", e.Step, e.Object, groupProfitCauseText(e.Cause))
}

// groupProfitCauseText 把错误转成白话原因：超时、本地读取问题、主站拒绝或返回异常。
func groupProfitCauseText(err error) string {
	switch {
	case err == nil:
		return "原因未知"
	case errors.Is(err, context.DeadlineExceeded):
		return "读取超过允许的时间"
	case errors.Is(err, context.Canceled):
		return "读取已取消"
	}
	var requestErr *upstream.RequestError
	if errors.As(err, &requestErr) {
		var text string
		switch {
		case requestErr.Timeout:
			text = "读取超过允许的时间"
		case requestErr.MessageKey == upstream.ErrorAuth:
			text = "主站登录已失效或没有管理员权限，请重新登录主站账号"
		case requestErr.Reason == upstream.ErrorRateLimited:
			text = "主站暂时限制了读取频率，请稍等一会儿再读"
		case requestErr.Reason == upstream.ErrorForbidden && strings.TrimSpace(requestErr.UpstreamMessage) == "":
			// 主站给了具体原因时只写“主站返回：…”，不再加上与这个原因无关的权限指引。
			text = "主站拒绝了这次读取，请确认这个主站账号有管理员权限"
		case requestErr.Reason == upstream.ErrorUpstreamServer:
			text = "主站自己出了错误，请稍后再读"
		case requestErr.MessageKey == upstream.ErrorInvalidResponse:
			text = "主站返回的数据格式不正确"
		case requestErr.MessageKey == upstream.ErrorUnsupported:
			text = "主站平台不支持这项读取"
		default:
			text = "主站拒绝了这次读取或暂时无法连接"
		}
		if message := strings.TrimSpace(requestErr.UpstreamMessage); message != "" {
			text += "（主站返回：" + message + "）"
		}
		return text
	}
	// 其他错误（本站数据库、缓存读取出错等）不把原始错误显示给用户，详细原因写在服务日志里。
	return "本站读取数据时出错，详细原因已记录在服务日志中"
}

func (s *MetricsService) GroupProfitToday(ctx context.Context, userID string) (GroupProfitTodayResponse, error) {
	adminAccountID, err := s.requireCurrentAdminAccount(ctx, userID)
	if err != nil {
		// 本站查不到当前工作区（数据库出错等）：写明是哪一步，页面才不会显示“无法识别的内容”。
		if ctx.Err() != nil || errors.Is(err, requestError(ErrorAdminOnly)) {
			return GroupProfitTodayResponse{}, err
		}
		return GroupProfitTodayResponse{}, groupProfitStepError(ctx, "读取当前工作区", "本站", err)
	}
	session, err := s.readOnlyAdminSession(ctx, userID, adminAccountID)
	if err != nil {
		return GroupProfitTodayResponse{}, sessionStepError(ctx, err, groupProfitStepError)
	}
	timeouts := s.groupProfitTimeouts.resolve()
	readCtx, cancel := context.WithTimeout(ctx, timeouts.total)
	defer cancel()
	response, err := s.realGroupProfitToday(readCtx, userID, adminAccountID, session, businesstime.DateAt(s.currentTime()), timeouts)
	if err == nil {
		// 分摊和组装结果也在 25 秒里：最后一次检查之后才超时的，同样整次失败，不返回这一轮的结果。
		if timeoutErr := readCtx.Err(); timeoutErr != nil {
			err = groupProfitStepError(readCtx, "整理分组利润", "本站", timeoutErr)
		}
	}
	if err != nil {
		if parentErr := ctx.Err(); parentErr != nil {
			return GroupProfitTodayResponse{}, parentErr
		}
		return GroupProfitTodayResponse{}, err
	}
	return response, nil
}

// readOnlyAdminSession 取得只读主站数据要用的管理员会话。freshAdminSession 走 my_sites 的 RequireSession，
// 已经完成续期和管理员校验；这一步沿用现有写法，不能中途取消（SPEC 5.5），所以各读取的总时限从拿到会话之后才开始算。
func (s *MetricsService) readOnlyAdminSession(ctx context.Context, userID, adminAccountID string) (upstream.Session, error) {
	record, err := s.store.Get(ctx, userID, adminAccountID)
	if err != nil {
		return upstream.Session{}, err
	}
	if record == nil || !record.Session.IsAuthenticated() {
		return upstream.Session{}, requestError(ErrorAdminOnly)
	}
	session, err := s.freshAdminSession(ctx, userID, adminAccountID, record)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return upstream.Session{}, ctxErr
		}
		if isAdminSessionRejection(err) {
			return upstream.Session{}, requestError(ErrorAdminOnly)
		}
		// 本站自己读写会话出错（数据库等）：和主站登录失效分开，不能让用户去重新登录。
		return upstream.Session{}, err
	}
	if err := ctx.Err(); err != nil {
		return upstream.Session{}, err
	}
	return session, nil
}

// isAdminSessionRejection 判断取会话失败是不是“主站管理员登录失效或没有管理员权限”：
// 主站平台的请求错误、本模块和 my_sites 的错误码都算；其余（本站数据库等）不算。
func isAdminSessionRejection(err error) bool {
	var upstreamErr *upstream.RequestError
	if errors.As(err, &upstreamErr) {
		return true
	}
	var dashboardErr requestError
	if errors.As(err, &dashboardErr) {
		return true
	}
	return strings.HasPrefix(err.Error(), "admin.mySites.errors.")
}

// sessionStepError：取会话失败时，主站登录问题和取消原样返回（页面提示重新登录或不提示），
// 本站读取问题按“读取失败”处理，写明哪一步、什么原因。
func sessionStepError(ctx context.Context, err error, wrap func(context.Context, string, string, error) error) error {
	if ctx.Err() != nil || errors.Is(err, requestError(ErrorAdminOnly)) {
		return err
	}
	return wrap(ctx, "读取主站管理员会话", "本站", err)
}

func groupProfitStepError(ctx context.Context, step, object string, cause error) error {
	if cause == nil || errors.Is(ctx.Err(), context.DeadlineExceeded) {
		// 总时限用完了：无论具体哪个请求先报错，原因都是超时。
		cause = ctx.Err()
	}
	if cause != nil && !errors.Is(cause, context.Canceled) {
		log.Printf("dashboard group profit: step failed step=%q object=%q err=%v", step, object, cause)
	}
	return &groupProfitError{Step: step, Object: object, Cause: cause}
}

// realGroupProfitToday 按 SPEC 5.1 计算今天各分组的营收、分摊成本和利润，并与首页实时数据核对。
func (s *MetricsService) realGroupProfitToday(ctx context.Context, userID, adminAccountID string, session upstream.Session, date string, timeouts groupProfitTimeouts) (GroupProfitTodayResponse, error) {
	timeouts = timeouts.resolve()
	if s.realConnections == nil || s.upstreams == nil {
		return GroupProfitTodayResponse{}, groupProfitStepError(ctx, "读取对接记录", "当前工作区", errors.New("本站没有接入对接记录读取"))
	}
	connections, err := s.realConnections.ListRealConnectionsForWorkspace(ctx, userID, adminAccountID)
	if err != nil {
		return GroupProfitTodayResponse{}, groupProfitStepError(ctx, "读取对接记录", "当前工作区", err)
	}
	if err := ctx.Err(); err != nil {
		return GroupProfitTodayResponse{}, groupProfitStepError(ctx, "读取对接记录", "当前工作区", err)
	}
	sites, err := s.upstreams.ListSitesForWorkspace(ctx, userID, adminAccountID)
	if err != nil {
		return GroupProfitTodayResponse{}, groupProfitStepError(ctx, "读取上游站点", "当前工作区", err)
	}
	snapshotReader, ok := s.upstreams.(upstreamKeySnapshotReader)
	if !ok {
		return GroupProfitTodayResponse{}, groupProfitStepError(ctx, "读取今日各 Key 成本", "当前工作区", requestError(ErrorUpstreamKeyUsageUnavailable))
	}
	snapshot, err := snapshotReader.CachedKeyUsageForDate(ctx, userID, adminAccountID, date)
	if err != nil {
		return GroupProfitTodayResponse{}, groupProfitStepError(ctx, "读取今日各 Key 成本", "当前工作区", err)
	}
	if err := ctx.Err(); err != nil {
		return GroupProfitTodayResponse{}, groupProfitStepError(ctx, "读取今日各 Key 成本", "当前工作区", err)
	}
	// 首页实时数据行：读不到不算整次失败，只是不能核对。
	liveRow, liveErr := s.readLiveRow(ctx, userID, adminAccountID, date)

	// 1. 站点成本与比例来源。
	_, _, perSite := summarizeCachedUpstreamCostsBySiteAt(sites, date, s.maxStaleness(), nil, s.currentTime())
	shares, needHistory := chooseKeyShares(perSite, snapshot, date, nil)
	historyFailedSites := map[string]struct{}{}
	if len(needHistory) > 0 {
		history, historyErr := s.loadKeyShareHistory(ctx, userID, adminAccountID, date, needHistory)
		if historyErr != nil {
			history = map[string][]SiteKeyDayCost{}
			for _, id := range needHistory {
				historyFailedSites[id] = struct{}{}
			}
		}
		shares, _ = chooseKeyShares(perSite, snapshot, date, history)
	}
	poolConnections := normalizePoolConnections(connections)
	costs, unknown, _, issues := siteKeyCosts(perSite, shares, poolConnections)
	for i := range issues {
		if issues[i].Kind != issueSiteUnsplittable {
			continue
		}
		for _, site := range perSite {
			if site.SiteName == issues[i].SiteName {
				if _, failed := historyFailedSites[site.SiteID]; failed {
					issues[i].Reason = "近 7 天记录读取失败"
				}
			}
		}
	}
	pools, poolIssues := buildCostPools(poolConnections, costs, unknown)
	issues = append(issues, poolIssues...)

	// 2. 主站分组清单和今天的全站分组营收。
	groups, err := s.platform.FetchAdminAllGroupsContext(ctx, session)
	if err != nil {
		return GroupProfitTodayResponse{}, groupProfitStepError(ctx, "读取主站分组清单", "主站", err)
	}
	siteStats, err := s.platform.FetchSub2APIGroupStatsRange(ctx, session, date, date)
	if err != nil {
		return GroupProfitTodayResponse{}, groupProfitStepError(ctx, "读取主站各分组今日营收", "主站", err)
	}

	// 3. 按账号读取分组用量，只读未排除的池。
	var accounts []string
	accountSeen := map[string]struct{}{}
	for _, pool := range pools {
		if pool.Excluded {
			continue
		}
		for _, account := range pool.Accounts {
			if _, ok := accountSeen[account]; !ok {
				accountSeen[account] = struct{}{}
				accounts = append(accounts, account)
			}
		}
	}
	sort.Strings(accounts)
	accountStats, accountErrs := s.readAccountGroupStats(ctx, session, accounts, date, timeouts)
	if err := ctx.Err(); err != nil {
		return GroupProfitTodayResponse{}, groupProfitStepError(ctx, "读取主站各账号的分组用量", "主站", err)
	}

	// 4. 分摊。
	var allocated []allocRow
	for _, pool := range pools {
		if pool.Excluded {
			continue
		}
		var failed []string
		for _, account := range pool.Accounts {
			if _, bad := accountErrs[account]; bad {
				failed = append(failed, account)
			}
		}
		if len(failed) > 0 {
			for _, account := range failed {
				issues = append(issues, GroupProfitIssue{Kind: issueAccountReadFailed, AccountName: pool.AccountOf[account], Amount: pool.Cost, Reason: groupProfitCauseText(accountErrs[account])})
			}
			continue
		}
		rows, issue := allocatePool(pool, accountStats)
		if issue != nil {
			issues = append(issues, *issue)
			continue
		}
		allocated = append(allocated, rows...)
	}

	response := s.assembleGroupProfit(adminAccountID, date, groups, siteStats, allocated, pools, issues, poolAccountNames(pools))
	response.Reconciliation = reconcileGroupProfit(liveRow, liveErr, response)
	response.CollectedAt = s.currentTime()
	return response, nil
}

func poolAccountNames(pools []*costPool) map[string]string {
	names := map[string]string{}
	for _, pool := range pools {
		for id, name := range pool.AccountOf {
			names[id] = name
		}
	}
	return names
}

func (s *MetricsService) readLiveRow(ctx context.Context, userID, adminAccountID, date string) (*DailySnapshot, error) {
	if s.metricsRepo == nil {
		return nil, errors.New("本站没有接入首页数据读取")
	}
	return s.metricsRepo.LatestDashboardSnapshot(ctx, userID, adminAccountID, date)
}

// loadKeyShareHistory 对没有今日比例来源的站点，读取今天之前 7 天内最新一份完整的逐 Key 记录，按站点分组。
func (s *MetricsService) loadKeyShareHistory(ctx context.Context, userID, adminAccountID, date string, siteIDs []string) (map[string][]SiteKeyDayCost, error) {
	if s.metricsRepo == nil {
		return nil, errors.New("本站没有接入历史记录读取")
	}
	today, err := time.ParseInLocation("2006-01-02", date, businesstime.Location())
	if err != nil {
		return nil, err
	}
	from := today.AddDate(0, 0, -groupProfitHistoryDays).Format("2006-01-02")
	to := today.AddDate(0, 0, -1).Format("2006-01-02")
	rows, err := s.metricsRepo.LatestCompleteKeyCostsBySite(ctx, userID, adminAccountID, from, to, siteIDs)
	if err != nil {
		return nil, err
	}
	result := make(map[string][]SiteKeyDayCost, len(siteIDs))
	for _, row := range rows {
		result[row.SiteID] = append(result[row.SiteID], row)
	}
	return result, nil
}

// readAccountGroupStats 并发读取每个账号今天各分组的用量：并发 8，单次最多 request，整个步骤最多 stage。
// 读取失败、超时或没轮到读取的账号放进 errs；外层请求被取消时尽快返回。
func (s *MetricsService) readAccountGroupStats(ctx context.Context, session upstream.Session, accounts []string, date string, timeouts groupProfitTimeouts) (stats map[string][]upstream.AccountGroupStat, errs map[string]error) {
	stats = make(map[string][]upstream.AccountGroupStat, len(accounts))
	errs = make(map[string]error)
	if len(accounts) == 0 {
		return stats, errs
	}
	stageCtx, cancel := context.WithTimeout(ctx, timeouts.stage)
	defer cancel()
	var mu sync.Mutex
	jobs := make(chan string)
	var wg sync.WaitGroup
	workers := groupProfitAccountWorkers
	if workers > len(accounts) {
		workers = len(accounts)
	}
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for account := range jobs {
				if err := stageCtx.Err(); err != nil {
					mu.Lock()
					errs[account] = err
					mu.Unlock()
					continue
				}
				requestCtx, requestCancel := context.WithTimeout(stageCtx, timeouts.request)
				result, err := s.platform.FetchSub2APIAccountGroupStats(requestCtx, session, account, date, date)
				if err == nil {
					// 读完正文、解析完才超过单次时限：和读取超时一样处理，这个账号的结果不能参与分摊。
					err = requestCtx.Err()
				}
				requestCancel()
				mu.Lock()
				if err != nil {
					errs[account] = err
				} else {
					stats[account] = result
				}
				mu.Unlock()
			}
		}()
	}
	for _, account := range accounts {
		jobs <- account
	}
	close(jobs)
	wg.Wait()
	return stats, errs
}

// assembleGroupProfit 把全站分组营收和分摊结果合成每个分组的行（SPEC 5.1.4、5.1.5）。
func (s *MetricsService) assembleGroupProfit(adminAccountID, date string, groups []upstream.AdminGroupInfo, siteStats []upstream.AccountGroupStat, allocated []allocRow, pools []*costPool, issues []GroupProfitIssue, accountNames map[string]string) GroupProfitTodayResponse {
	revenueStats := make([]groupRevenueStat, 0, len(siteStats))
	for _, stat := range siteStats {
		revenueStats = append(revenueStats, groupRevenueStat{GroupID: stat.GroupID, GroupName: stat.GroupName, Revenue: stat.ActualCost})
	}
	revenueItems := mergeGroupRevenue(groups, revenueStats)
	// 全站统计里有用量的分组（哪怕营收为 0、也没分到成本）要列出来：主站明确返回了它，不能当成没有这个分组。
	hasUsage := make(map[string]bool, len(siteStats))
	for _, stat := range siteStats {
		if stat.StandardCost != 0 || stat.ActualCost != 0 {
			hasUsage[strings.TrimSpace(stat.GroupID)] = true
		}
	}
	byID := make(map[string]*GroupProfitItem, len(revenueItems))
	order := make([]string, 0, len(revenueItems))
	var attributedRevenue float64
	for _, item := range revenueItems {
		byID[item.GroupID] = &GroupProfitItem{GroupID: item.GroupID, GroupName: item.GroupName, Revenue: item.TodayRevenue, Accounts: []GroupProfitAccount{}}
		order = append(order, item.GroupID)
		attributedRevenue += item.TodayRevenue
	}
	var attributedCost float64
	for _, row := range allocated {
		group := byID[row.GroupID]
		if group == nil {
			// 只出现在账号读取结果里的分组：营收按 0 计，成本照常分摊。
			group = &GroupProfitItem{GroupID: row.GroupID, GroupName: row.GroupName, Accounts: []GroupProfitAccount{}}
			byID[row.GroupID] = group
			order = append(order, row.GroupID)
		}
		group.Cost += row.Cost
		attributedCost += row.Cost
		if row.Cost > 0 {
			name := accountNames[row.AccountID]
			if name == "" {
				name = "账号 " + row.AccountID
			}
			group.Accounts = append(group.Accounts, GroupProfitAccount{AccountID: row.AccountID, AccountName: name, Revenue: row.Revenue, Cost: row.Cost})
		}
	}
	items := make([]GroupProfitItem, 0, len(order))
	for _, id := range order {
		group := byID[id]
		if group.Revenue == 0 && group.Cost == 0 && !hasUsage[id] {
			continue
		}
		var listed float64
		for _, account := range group.Accounts {
			listed += account.Revenue
		}
		group.OtherRevenue = group.Revenue - listed
		group.Profit = group.Revenue - group.Cost
		sort.SliceStable(group.Accounts, func(i, j int) bool { return group.Accounts[i].Cost > group.Accounts[j].Cost })
		items = append(items, *group)
	}
	sort.SliceStable(items, func(i, j int) bool { return items[i].Revenue > items[j].Revenue })
	if issues == nil {
		issues = []GroupProfitIssue{}
	}
	return GroupProfitTodayResponse{
		WorkspaceAdminAccountID: adminAccountID,
		Date:                    date,
		Groups:                  items,
		AttributedRevenue:       attributedRevenue,
		AttributedCost:          attributedCost,
		Issues:                  issues,
	}
}

// reconcileGroupProfit 按 SPEC 5.1.6 与首页当天的实时数据核对。
// 只有在首页那一行的营收、成本、经营成本、净利润都有值，并且成本读取模式是完整（exact/retained/fallback）时才计算 4 项和合计。
func reconcileGroupProfit(row *DailySnapshot, readErr error, response GroupProfitTodayResponse) GroupProfitReconciliation {
	notCheckable := func(reason string) GroupProfitReconciliation {
		result := GroupProfitReconciliation{Checkable: false, Reason: reason}
		if row != nil {
			result.LiveObservedAt = row.ObservedAt
			result.CostMode = row.CostQualityMode
		}
		return result
	}
	if readErr != nil {
		return notCheckable("首页数据读取失败（" + groupProfitCauseText(readErr) + "）")
	}
	if row == nil || row.SnapshotSource != SnapshotSourceLiveCache {
		return notCheckable("首页今天还没有保存过实时数据")
	}
	if row.CostQualityMode == costModeSiteListUnavailable && row.CostExpectedCount == nil {
		return notCheckable("首页今日成本没有读全：站点列表没有读到")
	}
	missingField := ""
	switch {
	case row.TodayProfit == nil:
		missingField = "今日营收"
	case row.TodayPurchase == nil:
		missingField = "今日上游成本"
	case row.OperatingCost == nil:
		missingField = "经营成本"
	case row.AdjustedNetProfit == nil:
		missingField = "今日净利润"
	}
	if missingField != "" {
		return notCheckable("首页数据里的“" + missingField + "”还没有读到")
	}
	switch row.CostQualityMode {
	case "exact", "retained", "fallback":
	case "partial", "unavailable":
		if row.CostExpectedCount != nil {
			missing := 0
			if row.CostMissingCount != nil {
				missing = *row.CostMissingCount
			} else if row.CostCollectedCount != nil {
				missing = *row.CostExpectedCount - *row.CostCollectedCount
			}
			return notCheckable("首页今日成本还有 " + strconv.Itoa(missing) + " 个站点没读到（共 " + strconv.Itoa(*row.CostExpectedCount) + " 个）")
		}
		return notCheckable("首页今日成本没有读全：站点列表或站点成本没有读到")
	default:
		return notCheckable("首页今日成本没有读全：站点列表或站点成本没有读到")
	}

	revenue, purchase, operating, net := *row.TodayProfit, *row.TodayPurchase, *row.OperatingCost, *row.AdjustedNetProfit
	discount := 0.0
	if row.RevenueDiscount != nil {
		discount = *row.RevenueDiscount
	}
	var groupProfit float64
	for _, group := range response.Groups {
		groupProfit += group.Profit
	}
	discountItem := -discount
	otherItem := -(operating - purchase)
	ungroupedItem := revenue - response.AttributedRevenue
	unassignedItem := -(purchase - response.AttributedCost)
	total := groupProfit + discountItem + otherItem + ungroupedItem + unassignedItem
	matched := absFloat(total-net) <= reconcileTolerance
	return GroupProfitReconciliation{
		Checkable: true, LiveObservedAt: row.ObservedAt, CostMode: row.CostQualityMode,
		Discount: &discountItem, OtherCost: &otherItem, UngroupedRevenue: &ungroupedItem, UnassignedCost: &unassignedItem,
		RechargeFee: row.RechargeFee,
		Total:       &total, NetProfit: &net, Matched: &matched,
	}
}

func absFloat(value float64) float64 {
	if value < 0 {
		return -value
	}
	return value
}
