package ai_call

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"transithub/backend/internal/modules/chanshui"
	"transithub/backend/internal/modules/dashboard"
	"transithub/backend/internal/modules/upstream"
)

type upstreamCatalogReader interface {
	AISiteCatalog(context.Context, string, string) ([]upstream.AISiteCatalogItem, error)
	AIKeyCatalog(context.Context, string, string, []upstream.AISiteCatalogItem) ([]upstream.AIKeyCatalogSite, error)
	AICostDaily(context.Context, string, string, []string, string, string) ([]upstream.AICostDailyItem, error)
}
type upstreamBreakdownReader interface {
	ReadAIUsageBreakdown(context.Context, string, string, string, upstream.AIQueryWindow, []string, string, string, string, func(context.Context) bool, *upstream.AIReadSlots) upstream.AIUsageBreakdown
}
type upstreamProfitReader interface {
	AIGroupProfitToday(context.Context, string, string, upstream.Session) (dashboard.GroupProfitTodayResponse, error)
}

func (s *Service) SetUpstreamProfit(reader upstreamProfitReader) { s.upstreamRead.profit = reader }

type siteSelection struct {
	SiteIDs   []string `json:"siteIds"`
	SiteNames []string `json:"siteNames"`
	AllSites  bool     `json:"allSites"`
}
type upstreamBatch struct {
	service        *Service
	owner          chanshui.Owner
	allowed        func(context.Context) bool
	mainAllowed    func(context.Context) bool
	catalog        []upstream.AISiteCatalogItem
	catalogErr     error
	catalogLoaded  bool
	items          []mainQueryItem
	billingResults map[string]mainQueryResult
	resultBudget   int
}

var upstreamViews = map[string][]string{
	"catalog":     {"sites", "keys", "changes", "capabilities"},
	"price":       {"models"},
	"usage":       {"summary", "records", "request", "record", "breakdown"},
	"performance": {"site"},
	"rate":        {"history"},
	"cost":        {"daily"},
	"profit":      {"today"},
}

func (s *Service) upstreamQuery(w http.ResponseWriter, r *http.Request) {
	var input mainQueryRequest
	if !readJSON(w, r, &input) {
		return
	}
	if len(input.Queries) == 0 || len(input.Queries) > 50 {
		fail(w, 422, makeProblem("input", "请指定1至50项上游查询", "not_started", false))
		return
	}
	owner, ok := s.owner(w, r, input.WorkspaceID, true)
	if !ok {
		return
	}
	if !s.upstreamRead.begin(owner, "upstream") {
		fail(w, 429, makeProblem("read", "当前工作区已有上游读取，请等待查询结束", "not_started", true))
		return
	}
	defer s.upstreamRead.end(owner, "upstream")
	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()
	ctx = upstream.WithAIReadBatch(ctx)
	allowed := s.readAuthorization(r, owner)
	ips := sourceIP(r)
	mainAllowed := func(ctx context.Context) bool {
		workspaces, err := s.store.mainWorkspaces(ctx, ips, owner.WorkspaceID)
		return err == nil && len(workspaces) == 1 && workspaces[0].Owner == owner
	}
	batch := &upstreamBatch{service: s, owner: owner, allowed: allowed, mainAllowed: mainAllowed, items: input.Queries}
	results := make([]mainQueryResult, 0, len(input.Queries))
	seen := map[string]bool{}
	remaining := 8 << 20
	for _, item := range input.Queries {
		result := mainQueryResult{ID: item.ID, Type: item.Type, View: item.View}
		switch {
		case !requestIDPattern.MatchString(item.ID) || upstream.UnsafeAIQueryText(item.ID) || seen[item.ID]:
			result.ID, result.Type, result.View = "", "", ""
			result.Status = "invalid"
			result.Error = makeProblem("input", "查询编号无效或重复", "not_started", false)
		case !slices.Contains(upstreamViews[item.Type], item.View):
			result.Type, result.View, result.Status = "", "", "invalid"
			result.Error = makeProblem("input", "未知上游查询类别或视图", "not_started", false)
		case ctx.Err() != nil && batch.billingResults[item.ID].Status == "":
			result.Status = "partial"
			result.Error = makeProblem("read", "读取时限已到，本项尚未执行", "not_started", true)
		case !allowed(r.Context()):
			result.Status = "not_authorized"
			result.Error = makeProblem("permission", "当前工作区读取许可无法确认", "not_started", false)
		case remaining <= 0:
			result.Status = "partial"
			result.Error = makeProblem("budget", "本批已经达到结果大小限制", "not_started", true)
		default:
			batch.resultBudget = remaining
			result = batch.execute(ctx, item)
			raw, _ := json.Marshal(result)
			if len(raw) > remaining {
				result.Data = nil
				result.Aggregate = nil
				result.Status = "partial"
				result.Error = makeProblem("budget", "查询结果超过本批大小限制，请缩小条件或分页", "not_started", true)
			} else {
				remaining -= len(raw)
			}
		}
		if requestIDPattern.MatchString(item.ID) && !upstream.UnsafeAIQueryText(item.ID) {
			seen[item.ID] = true
		}
		results = append(results, result)
	}
	if !allowed(r.Context()) {
		fail(w, 403, makeProblem("permission", "读取许可或来源 IP 已变化", "not_started", false))
		return
	}
	// Main-site permission is independently revocable during a combined batch.
	for i := range results {
		if results[i].requiresMainRead {
			if !mainAllowed(r.Context()) {
				results[i].Data = nil
				results[i].Aggregate = nil
				results[i].Status = "not_authorized"
				results[i].Error = makeProblem("permission", "主站读取许可已变化", "not_started", false)
			}
		}
	}
	reply(w, 200, map[string]any{"workspaceId": owner.WorkspaceID, "results": results})
}

func (b *upstreamBatch) siteCatalog(ctx context.Context) ([]upstream.AISiteCatalogItem, error) {
	if !b.catalogLoaded {
		b.catalogLoaded = true
		reader, ok := b.service.upstreamRead.sites.(upstreamCatalogReader)
		if !ok {
			b.catalogErr = errors.New("站点目录不可用")
		} else {
			b.catalog, b.catalogErr = reader.AISiteCatalog(ctx, b.owner.UserID, b.owner.WorkspaceID)
		}
	}
	return b.catalog, b.catalogErr
}

func (b *upstreamBatch) resolveSites(ctx context.Context, selection siteSelection, directory bool) ([]upstream.AISiteCatalogItem, error) {
	catalog, err := b.siteCatalog(ctx)
	if err != nil {
		return nil, err
	}
	choices := 0
	if len(selection.SiteIDs) > 0 {
		choices++
	}
	if len(selection.SiteNames) > 0 {
		choices++
	}
	if selection.AllSites {
		choices++
	}
	if choices > 1 || choices == 0 && !directory {
		return nil, errors.New("请在站点编号、站点名称或全部启用站点中选择一种")
	}
	if choices == 0 {
		return catalog, nil
	}
	var selected []upstream.AISiteCatalogItem
	if selection.AllSites {
		for _, site := range catalog {
			if site.Enabled {
				selected = append(selected, site)
			}
		}
		return selected, nil
	}
	keys := selection.SiteIDs
	byName := len(selection.SiteNames) > 0
	if byName {
		keys = selection.SiteNames
	}
	for _, key := range uniqueReadList(keys) {
		if !upstream.SafeAIBusinessLabel(key) && !upstream.SafeAIBusinessID(key) {
			return nil, errors.New("站点选择条件无效")
		}
		var matches []upstream.AISiteCatalogItem
		for _, site := range catalog {
			if (!byName && site.ID == key) || (byName && site.Name == key) {
				matches = append(matches, site)
			}
		}
		if len(matches) != 1 {
			return nil, errors.New("所选站点不存在或名称不唯一")
		}
		selected = append(selected, matches[0])
	}
	return selected, nil
}

func decodeUpstreamFilters(item mainQueryItem, dst any) error {
	raw, err := json.Marshal(item.Filters)
	if err != nil {
		return err
	}
	decoder := json.NewDecoder(strings.NewReader(string(raw)))
	decoder.DisallowUnknownFields()
	return decoder.Decode(dst)
}

func (b *upstreamBatch) execute(ctx context.Context, item mainQueryItem) mainQueryResult {
	result := mainQueryResult{ID: item.ID, Type: item.Type, View: item.View, Status: "ok"}
	failure := func(status, message string) mainQueryResult {
		result.Status = status
		result.Error = makeProblem("input", message, "not_started", false)
		return result
	}
	emit := func(source string, value any) mainQueryResult {
		result.Data = []mainQueryPart{{Source: source, SourceIndex: 0, Value: value}}
		return result
	}
	u := b.service.upstreamRead
	reader, _ := u.sites.(upstreamCatalogReader)
	switch item.Type + "/" + item.View {
	case "catalog/capabilities":
		if len(item.Filters) != 0 {
			return failure("invalid", "能力目录不接受筛选条件")
		}
		return emit("local_capabilities", map[string]any{
			"views":                   upstreamViews,
			"catalogKeyBindingFields": []string{"accountName", "ownGroupIds", "ownGroupNames", "groupId", "state", "reason", "verifiedAt", "lastChange"},
			"usageByAccount":          "按当前 Key 查询，keyChanges 提供查询时段内更换前的站点、Key 业务编号和发现时间。",
			"rateHistoryByAccount":    "按主站账号读取 timeline，包括对接分组变化和前后倍率历史。",
			"siteSelection":           []string{"siteIds", "siteNames", "allSites"},
			"filters": map[string][]string{
				"catalog/keys":     {"accountId", "siteIds", "siteNames", "allSites"},
				"catalog/changes":  {"accountId", "siteId", "kind", "startDate", "endDate", "page", "pageSize"},
				"catalog/sites":    {"platform", "status", "enabled", "groupName"},
				"price/models":     {"groupIds", "groupNames", "models", "mainGroupId", "includeHistory", "historyStartDate", "historyEndDate", "page", "pageSize"},
				"usage/summary":    {"targets", "startDate", "endDate", "groupId", "groupName", "model"},
				"usage/breakdown":  {"startDate", "endDate", "views", "groupId", "keyId", "model"},
				"performance/site": {"range", "models", "groupIds", "platforms", "monitorId", "views"},
				"cost/daily":       {"startDate", "endDate"},
				"profit/today":     {"groupIds"},
			},
			"targetViews": []string{"usage/records", "usage/record", "usage/request", "rate/history"},
		})

	case "catalog/sites":
		var f struct {
			siteSelection
			Platform  string `json:"platform"`
			Status    string `json:"status"`
			Enabled   *bool  `json:"enabled"`
			GroupName string `json:"groupName"`
		}
		if decodeUpstreamFilters(item, &f) != nil {
			return failure("invalid", "站点目录筛选参数无效")
		}
		sites, err := b.resolveSites(ctx, f.siteSelection, true)
		if err != nil {
			return failure("invalid", err.Error())
		}
		selected := []upstream.AISiteCatalogItem{}
		for _, site := range sites {
			if len(f.SiteIDs) == 0 && len(f.SiteNames) == 0 && f.Enabled == nil && !site.Enabled {
				continue
			}
			if f.Platform != "" && string(site.Platform) != f.Platform || f.Status != "" && string(site.Status) != f.Status || f.Enabled != nil && site.Enabled != *f.Enabled {
				continue
			}
			if f.GroupName != "" && !slices.ContainsFunc(site.Groups, func(g upstream.AIGroupCatalogItem) bool { return g.Name == f.GroupName }) {
				continue
			}
			selected = append(selected, site)
		}
		return emit("local_site_catalog", selected)
	case "catalog/changes":
		value, err := b.changes(ctx, item)
		if err != nil {
			return failure("invalid", "请核对工作区、账号、站点和时间范围后重试")
		}
		return emit("local_connection_changes", value)
	case "catalog/keys":
		var f struct {
			siteSelection
			AccountID string `json:"accountId"`
		}
		if decodeUpstreamFilters(item, &f) != nil || f.AccountID != "" && !upstream.SafeAIBusinessID(f.AccountID) {
			return failure("invalid", "Key 目录筛选参数无效")
		}
		if f.AccountID != "" && len(f.SiteIDs) == 0 && len(f.SiteNames) == 0 {
			f.AllSites = true
		}
		sites, err := b.resolveSites(ctx, f.siteSelection, false)
		if err != nil {
			return failure("invalid", err.Error())
		}
		items, err := reader.AIKeyCatalog(ctx, b.owner.UserID, b.owner.WorkspaceID, sites)
		if err != nil {
			return failure("storage_error", "读取已保存的 Key 用量目录失败")
		}
		if f.AccountID != "" {
			for i := range items {
				for j := range items[i].Items {
					entry := &items[i].Items[j]
					entry.Bindings = slices.DeleteFunc(entry.Bindings, func(b upstream.AIKeyCatalogBinding) bool { return b.AccountID != f.AccountID })
				}
				items[i].Items = slices.DeleteFunc(items[i].Items, func(v upstream.AIKeyCatalogItem) bool { return len(v.Bindings) == 0 })
			}
		}
		return emit("local_key_usage", items)
	case "price/models":
		var f struct {
			siteSelection
			GroupIDs         []string `json:"groupIds"`
			GroupNames       []string `json:"groupNames"`
			Models           []string `json:"models"`
			MainGroupID      string   `json:"mainGroupId"`
			IncludeHistory   bool     `json:"includeHistory"`
			HistoryStartDate string   `json:"historyStartDate"`
			HistoryEndDate   string   `json:"historyEndDate"`
			Page             int      `json:"page"`
			PageSize         int      `json:"pageSize"`
		}
		if decodeUpstreamFilters(item, &f) != nil || !safeQueryLabels(f.GroupIDs) || !safeQueryLabels(f.GroupNames) || !validReadList(f.Models, 20) || len(f.GroupIDs) > 0 && len(f.GroupNames) > 0 {
			return failure("invalid", "报价筛选参数无效")
		}
		if (f.Page != 0 || f.PageSize != 0) && (f.Page < 1 || f.Page > 1000000 || f.PageSize < 1 || f.PageSize > 1000) {
			return failure("invalid", "报价分页参数无效")
		}
		var window historyWindow
		var err error
		if f.IncludeHistory {
			window, err = parsePriceWindow(map[string][]string{"historyStartDate": {f.HistoryStartDate}, "historyEndDate": {f.HistoryEndDate}}, time.Now())
			if err != nil {
				return failure("invalid", err.Error())
			}
		} else if f.HistoryStartDate != "" || f.HistoryEndDate != "" {
			return failure("invalid", "查询历史请启用 includeHistory")
		}
		remoteAllowed := b.allowed
		var targets []readTarget
		var selected map[string]selectedSite
		if f.MainGroupID != "" {
			result.requiresMainRead = true
			if !upstream.SafeAIBusinessID(f.MainGroupID) || !b.mainAllowed(ctx) {
				return failure("not_authorized", "主站分组选择需要主站和上游读取许可")
			}
			remoteAllowed = func(c context.Context) bool { return b.allowed(c) && b.mainAllowed(c) }
			if len(f.Models) == 0 || len(f.GroupIDs) > 0 || len(f.GroupNames) > 0 || len(f.SiteNames) > 0 || f.AllSites {
				return failure("invalid", "主站分组查询请选择模型及可选站点编号")
			}
			targets, selected, err = u.targets(ctx, b.owner, f.MainGroupID, f.Models, f.SiteIDs, remoteAllowed)
			if err != nil {
				return failure("partial", safeReadReason(err))
			}
			for _, id := range f.SiteIDs {
				if !slices.ContainsFunc(targets, func(target readTarget) bool { return target.SiteID == id }) {
					return failure("invalid", "所选站点未绑定当前主站分组的账号")
				}
			}
		} else {
			sites, err := b.resolveSites(ctx, f.siteSelection, false)
			if err != nil {
				return failure("invalid", err.Error())
			}
			if len(f.Models) == 0 && len(sites) != 1 {
				return failure("invalid", "查询全部模型时请选择单个站点")
			}
			if len(sites) > maxPriceTargets/max(1, len(f.GroupIDs)+len(f.GroupNames))/max(1, len(f.Models)) {
				return failure("invalid", "报价目标超出单项结果容量，请缩小站点、分组或模型范围")
			}
			targets, selected = u.siteTargets(ctx, b.owner, sites, f.GroupIDs, f.GroupNames, uniqueReadList(f.Models))
		}
		for i := range targets {
			protectPriceTarget(&targets[i])
		}
		capacity := maxPriceTargets
		if b.resultBudget > 0 {
			capacity = min(capacity, max(1, b.resultBudget/400))
		}
		prices := u.prices(ctx, b.owner, targets, selected, window, remoteAllowed, capacity)
		pending := []string{}
		for _, price := range prices {
			if price.pending && !slices.Contains(pending, price.SiteID) {
				pending = append(pending, price.SiteID)
			}
		}
		if ctx.Err() != nil {
			for _, target := range targets {
				if target.Status == "ok" && !slices.Contains(pending, target.SiteID) {
					if !slices.ContainsFunc(prices, func(price modelPrice) bool { return price.SiteID == target.SiteID }) || slices.ContainsFunc(prices, func(price modelPrice) bool {
						return price.SiteID == target.SiteID && price.Retryable
					}) {
						pending = append(pending, target.SiteID)
					}
				}
			}
		}
		if len(pending) > 0 {
			result.Status = "partial"
		}
		total := len(prices)
		if f.Page != 0 || f.PageSize != 0 {
			start := min(total, (f.Page-1)*f.PageSize)
			end := min(total, start+f.PageSize)
			prices = prices[start:end]
		}
		return emit("station_price", map[string]any{"targets": targets, "prices": prices, "total": total, "pendingSiteIds": pending})
	case "usage/summary", "usage/records", "usage/request", "usage/record", "rate/history":
		if b.billingResults == nil {
			b.readBillingBatch(ctx, item)
		}
		return b.billingResults[item.ID]
	case "usage/breakdown":
		var f struct {
			siteSelection
			StartDate string   `json:"startDate"`
			EndDate   string   `json:"endDate"`
			Model     string   `json:"model"`
			GroupID   string   `json:"groupId"`
			KeyID     string   `json:"keyId"`
			Views     []string `json:"views"`
		}
		if decodeUpstreamFilters(item, &f) != nil || !safeQueryLabels([]string{f.Model, f.GroupID, f.KeyID}) {
			return failure("invalid", "用量分解筛选参数无效")
		}
		sites, err := b.resolveSites(ctx, f.siteSelection, false)
		if err != nil {
			return failure("invalid", err.Error())
		}
		window, err := upstream.ParseAIQueryWindow("", "", f.StartDate, f.EndDate, "", time.Now())
		if err != nil {
			return failure("invalid", err.Error())
		}
		reader, ok := u.sites.(upstreamBreakdownReader)
		if !ok {
			return failure("not_supported", "用量分解不可用")
		}
		if len(f.Views) == 0 {
			f.Views = []string{"models"}
		}
		values := make([]upstream.AIUsageBreakdown, len(sites))
		readSelectedSites(ctx, sites, func(i int, site upstream.AISiteCatalogItem) {
			values[i] = reader.ReadAIUsageBreakdown(ctx, b.owner.UserID, b.owner.WorkspaceID, site.ID, window, f.Views, f.Model, f.GroupID, f.KeyID, b.allowed, u.slots)
		})
		for i, site := range sites {
			if values[i].SiteID == "" {
				values[i].SiteID = site.ID
				if values[i].Status == "" {
					values[i].Status, values[i].Reason, values[i].Retryable = "partial", "读取时间已到，本站等待下一次查询", true
				}
			}
		}
		return emit("station_usage_breakdown", values)
	case "performance/site":
		var f struct {
			siteSelection
			Range     string   `json:"range"`
			Models    []string `json:"models"`
			GroupIDs  []string `json:"groupIds"`
			Platforms []string `json:"platforms"`
			MonitorID string   `json:"monitorId"`
			Views     []string `json:"views"`
			Include   []string `json:"include"`
		}
		if decodeUpstreamFilters(item, &f) != nil || !validReadList(f.Models, 20) || !safeQueryLabels(f.GroupIDs) || !safeQueryLabels(f.Platforms) || len(f.Views) > 0 && len(f.Include) > 0 {
			return failure("invalid", "站方性能筛选参数无效")
		}
		if len(f.Views) == 0 {
			f.Views = f.Include
		}
		for _, view := range f.Views {
			if !slices.Contains([]string{"groups", "group_models", "overview", "platforms", "platform_models", "models", "errors"}, view) {
				return failure("invalid", "站方统计视图无效")
			}
		}
		if f.Range == "" {
			f.Range = "24h"
		}
		if !slices.Contains([]string{"90m", "24h", "7d", "30d"}, f.Range) {
			return failure("invalid", "站方统计时段无效")
		}
		sites, err := b.resolveSites(ctx, f.siteSelection, false)
		if err != nil {
			return failure("invalid", err.Error())
		}
		if f.MonitorID != "" && (len(sites) != 1 || !upstream.SafeAIBusinessID(f.MonitorID)) {
			return failure("invalid", "请选择一个站点及监控编号")
		}
		reader, ok := u.sites.(stationPerformanceReader)
		if !ok {
			return failure("not_supported", "站方统计不可用")
		}
		rows := make([][]upstream.StationPerformance, len(sites))
		readSelectedSites(ctx, sites, func(i int, site upstream.AISiteCatalogItem) {
			target := upstream.StationPerformanceTarget{SiteID: site.ID, Range: f.Range, Models: f.Models, GroupIDs: f.GroupIDs, Platforms: f.Platforms, MonitorID: f.MonitorID, Views: f.Views}
			value := reader.ReadAIStationPerformance(ctx, b.owner.UserID, b.owner.WorkspaceID, target, b.allowed, u.slots)
			if len(value.PlatformResults) > 0 {
				rows[i] = value.PlatformResults
			} else {
				rows[i] = []upstream.StationPerformance{value}
			}
		})
		values := []upstream.StationPerformance{}
		for i, part := range rows {
			if len(part) == 0 {
				part = []upstream.StationPerformance{{SiteID: sites[i].ID, Status: "partial", Reason: "读取时间已到，本站等待下一次查询", Retryable: true}}
			}
			values = append(values, part...)
		}

		return emit("station_reported", values)
	case "cost/daily":
		var f struct {
			siteSelection
			StartDate string `json:"startDate"`
			EndDate   string `json:"endDate"`
		}
		if decodeUpstreamFilters(item, &f) != nil {
			return failure("invalid", "历史费用筛选参数无效")
		}
		sites, err := b.resolveSites(ctx, f.siteSelection, false)
		if err != nil {
			return failure("invalid", err.Error())
		}
		if _, err := upstream.ParseAIQueryWindow("", "", f.StartDate, f.EndDate, "", time.Now()); err != nil {
			return failure("invalid", err.Error())
		}
		ids := []string{}
		for _, site := range sites {
			ids = append(ids, site.ID)
		}
		items, err := reader.AICostDaily(ctx, b.owner.UserID, b.owner.WorkspaceID, ids, f.StartDate, f.EndDate)
		if err != nil {
			return failure("storage_error", "读取已保存历史费用失败")
		}
		return emit("local_daily_costs", items)
	case "profit/today":
		result.requiresMainRead = true
		var f struct {
			GroupIDs []string `json:"groupIds"`
		}
		if decodeUpstreamFilters(item, &f) != nil || !safeQueryLabels(f.GroupIDs) {
			return failure("invalid", "分组利润筛选参数无效")
		}
		if !b.mainAllowed(ctx) || u.profit == nil {
			return failure("not_authorized", "实时分组利润需要主站和上游读取许可")
		}
		session, exists, err := u.sessions.StoredSession(ctx, b.owner.UserID, b.owner.WorkspaceID)
		if err != nil || !exists || session.Platform != upstream.PlatformSub2API {
			return failure("not_authorized", "主站登录不可用")
		}
		allowed := func(c context.Context) bool { return b.allowed(c) && b.mainAllowed(c) }
		scope, err := upstream.WithAIMainRead(ctx, session.BaseURL, allowed, u.slots)
		if err != nil {
			return failure("invalid", "主站地址不可用")
		}
		profit, err := u.profit.AIGroupProfitToday(scope, b.owner.UserID, b.owner.WorkspaceID, session)
		if err != nil {
			var reason interface{ Reason() string }
			if errors.As(err, &reason) {
				return failure("partial", upstream.SafeAIDiagnosticText(reason.Reason()))
			}
			return failure("partial", "读取分组利润失败，请检查主站接口及本地费用数据")
		}
		sanitizeAIProfit(&profit)
		if len(f.GroupIDs) > 0 {
			profit.Groups = slices.DeleteFunc(profit.Groups, func(row dashboard.GroupProfitItem) bool { return !slices.Contains(f.GroupIDs, row.GroupID) })
			if len(profit.Groups) == 0 {
				result.Status = "no_data"
			}
		}
		return emit("main_account_group_matrix", profit)
	default:
		return failure("invalid", "未知上游查询类别或视图")
	}
}

// Plan all valid billing views in the outer POST before reading remote pages.
// Only per-target safe projections survive in the batch result map.
func (b *upstreamBatch) readBillingBatch(ctx context.Context, current mainQueryItem) {
	b.billingResults = map[string]mainQueryResult{}
	items := b.items
	if len(items) == 0 {
		items = []mainQueryItem{current}
	}
	seen := map[string]bool{}
	var inputs []billingInput
	var valid []mainQueryItem
	started := false
	for _, item := range items {
		if !requestIDPattern.MatchString(item.ID) || upstream.UnsafeAIQueryText(item.ID) || seen[item.ID] {
			continue
		}
		seen[item.ID] = true
		if item.ID == current.ID {
			started = true
		}
		if !started {
			continue
		}
		if !slices.Contains([]string{"usage/summary", "usage/records", "usage/request", "usage/record", "rate/history"}, item.Type+"/"+item.View) {
			continue
		}
		input, err := b.prepareBillingInput(ctx, item)
		if err != nil {
			b.billingResults[item.ID] = mainQueryResult{ID: item.ID, Type: item.Type, View: item.View, Status: "invalid", Error: makeProblem("input", err.Error(), "not_started", false)}
			continue
		}
		inputs = append(inputs, input)
		valid = append(valid, item)
	}
	budget := b.resultBudget
	if budget <= 0 {
		budget = 8 << 20
	}
	rows := b.service.upstreamRead.billingTargets(ctx, b.owner, inputs, b.allowed, budget)
	for i, item := range valid {
		b.billingResults[item.ID] = mainQueryResult{ID: item.ID, Type: item.Type, View: item.View, Status: "ok", Data: []mainQueryPart{{Source: "upstream_billing", SourceIndex: 0, Value: rows[i]}}}
	}
}

func (b *upstreamBatch) prepareBillingInput(ctx context.Context, item mainQueryItem) (billingInput, error) {
	var f struct {
		siteSelection
		Targets   []billingTarget `json:"targets"`
		StartDate string          `json:"startDate"`
		EndDate   string          `json:"endDate"`
		Model     string          `json:"model"`
		GroupID   string          `json:"groupId"`
		GroupName string          `json:"groupName"`
	}
	if decodeUpstreamFilters(item, &f) != nil {
		return billingInput{}, errors.New("账单筛选参数无效")
	}
	mode := item.View
	if item.Type == "rate" {
		mode = "rate_history"
	}
	if len(f.Targets) == 0 && mode == "summary" {
		sites, err := b.resolveSites(ctx, f.siteSelection, false)
		if err != nil {
			return billingInput{}, err
		}
		for _, site := range sites {
			f.Targets = append(f.Targets, billingTarget{billingSelector: billingSelector{SiteID: site.ID, GroupID: f.GroupID, GroupName: f.GroupName}, Model: f.Model, StartDate: f.StartDate, EndDate: f.EndDate})
		}
	} else if len(f.Targets) > 50 || len(f.Targets) == 0 || len(f.SiteIDs) > 0 || len(f.SiteNames) > 0 || f.AllSites || f.StartDate != "" || f.EndDate != "" || f.Model != "" || f.GroupID != "" || f.GroupName != "" {
		return billingInput{}, errors.New("请指定独立账单目标，最多50项")
	}
	for i := range f.Targets {
		if f.Targets[i].SiteName != "" {
			sites, err := b.resolveSites(ctx, siteSelection{SiteNames: []string{f.Targets[i].SiteName}}, false)
			if err != nil || len(sites) != 1 || f.Targets[i].SiteID != "" && f.Targets[i].SiteID != sites[0].ID {
				return billingInput{}, errors.New("账单站点名称无法唯一定位")
			}
			f.Targets[i].SiteID, f.Targets[i].SiteName = sites[0].ID, ""
		}
	}
	return billingInput{Mode: mode, Targets: f.Targets}, nil

}

func safeQueryLabels(values []string) bool {
	for _, value := range values {
		if value != "" && (!upstream.SafeAIBusinessLabel(value) || upstream.UnsafeAIQueryText(value)) {
			return false
		}
	}
	return true
}

// Even the smallest target and quote contain multiple labels, status and
// evidence fields. Bound explicitly materialized targets before allocating them.
const maxPriceTargets = 10000

func protectPriceTarget(target *readTarget) {
	if target.UpstreamGroupID == "" && target.UpstreamGroupName != "" && !validReadText(target.UpstreamGroupName, 256) {
		target.Status, target.Reason = "not_mapped", "上游分组名称无法确认"
	}
	for _, label := range []*string{&target.AccountName, &target.AccountPlatform, &target.SiteName, &target.UpstreamGroupName, &target.UpstreamPlatform} {
		if *label != "" && !validReadText(*label, 256) {
			*label = ""
		}
	}
	if target.ModelMapping != nil {
		target.ModelMapping = nil
	}
	if target.AccountID != "" && !upstream.SafeAIBusinessID(target.AccountID) {
		target.AccountID = ""
		target.Status, target.Reason = "not_mapped", "主站账号编号无法确认"
	}
	if target.SiteID != "" && !upstream.SafeAIBusinessID(target.SiteID) {
		target.SiteID = ""
		target.Status = "not_mapped"
		target.Reason = "站点业务编号无法确认"
	}
	if target.UpstreamGroupID != "" && !validReadText(target.UpstreamGroupID, 256) {
		target.UpstreamGroupID = ""
		target.Status = "not_mapped"
		target.Reason = "上游分组编号无法确认"
	}
	if target.UpstreamModel != "" && !validReadText(target.UpstreamModel, 256) {
		target.UpstreamModel = ""
		target.Status = "not_mapped"
		target.Reason = "实际模型名无法确认"
	}
	if target.SitePlatform != upstream.PlatformSub2API && target.SitePlatform != upstream.PlatformNewAPI {
		target.SitePlatform = ""
	}
}

func (u *upstreamReadService) siteTargets(ctx context.Context, owner chanshui.Owner, sites []upstream.AISiteCatalogItem, groupIDs, groupNames, models []string) ([]readTarget, map[string]selectedSite) {
	selected := map[string]selectedSite{}
	var targets []readTarget
	if len(models) == 0 {
		models = []string{""}
	}
	for _, entry := range sites {
		status, reason := "ok", ""
		if !entry.Enabled || entry.PriceAdapter == "off" {
			status, reason = "disabled", "本站已停用或已停止价格读取"
		}
		if status == "ok" {
			site, err := u.sites.GetAIReadSite(ctx, owner.UserID, owner.WorkspaceID, entry.ID)
			if err != nil || site == nil || site.UserID != owner.UserID || site.AdminAccountID != owner.WorkspaceID {
				status, reason = "not_mapped", "站点无法在当前工作区读取"
			} else if !site.IsEnabled() || site.Settings.PriceAdapter == "off" {
				status, reason = "disabled", "本站已停用或已停止价格读取"
			} else if upstream.SiteReadAuthError(site) != nil {
				status, reason = "not_authorized", "本站登录不可用"
			} else {
				selected[entry.ID] = selectedSite{site: site}
			}
		}
		groups := []upstream.AIGroupCatalogItem{}
		if len(groupIDs)+len(groupNames) == 0 {
			groups = []upstream.AIGroupCatalogItem{{}}
		}
		for _, key := range uniqueReadList(groupIDs) {
			i := slices.IndexFunc(entry.Groups, func(g upstream.AIGroupCatalogItem) bool { return g.ID == key })
			if i >= 0 {
				groups = append(groups, entry.Groups[i])
			} else {
				groups = append(groups, upstream.AIGroupCatalogItem{ID: key})
			}
		}
		for _, name := range uniqueReadList(groupNames) {
			groups = append(groups, upstream.AIGroupCatalogItem{Name: name})
		}
		if len(groups) == 0 {
			groups = []upstream.AIGroupCatalogItem{{}}
		}
		for _, group := range groups {
			for _, model := range models {
				target := readTarget{SiteID: entry.ID, SiteName: entry.Name, SitePlatform: entry.Platform, SiteEnabled: &entry.Enabled, UpstreamGroupID: group.ID, UpstreamGroupName: group.Name, UpstreamModel: model, RequestedModel: model, Status: status, Reason: reason}
				if group.Platform != nil {
					target.UpstreamPlatform = knownPricePlatform(*group.Platform)
				}
				if entry.Platform == upstream.PlatformSub2API && group.ID != "" {
					if n, e := strconv.ParseInt(group.ID, 10, 64); e != nil || n <= 0 {
						target.Status, target.Reason = "not_mapped", "上游分组编号无效"
					}
				}
				targets = append(targets, target)
			}
		}
	}
	return targets, selected
}

func sanitizeAIProfit(profit *dashboard.GroupProfitTodayResponse) {
	label := func(value string) string {
		if upstream.SafeAIBusinessLabel(value) {
			return value
		}
		return ""
	}
	list := func(values []string) []string {
		var out []string
		for _, value := range values {
			if text := label(value); text != "" {
				out = append(out, text)
			}
		}
		return out
	}
	for i := range profit.Groups {
		group := &profit.Groups[i]
		group.GroupName = label(group.GroupName)
		for j := range group.Accounts {
			group.Accounts[j].AccountName = label(group.Accounts[j].AccountName)
		}
	}
	for i := range profit.Issues {
		issue := &profit.Issues[i]
		issue.SiteName = label(issue.SiteName)
		issue.KeyName = label(issue.KeyName)
		issue.AccountName = label(issue.AccountName)
		issue.Sites = list(issue.Sites)
		issue.Keys = list(issue.Keys)
		issue.Accounts = list(issue.Accounts)
		issue.UpstreamGroups = list(issue.UpstreamGroups)
		issue.Reason = upstream.SafeAIDiagnosticText(issue.Reason)
		issue.Basis = upstream.SafeAIDiagnosticText(issue.Basis)
	}
	profit.Reconciliation.Reason = upstream.SafeAIDiagnosticText(profit.Reconciliation.Reason)
}

func readSelectedSites(ctx context.Context, sites []upstream.AISiteCatalogItem, read func(int, upstream.AISiteCatalogItem)) {
	jobs := make(chan int, len(sites))
	for i := range sites {
		jobs <- i
	}
	close(jobs)
	var workers sync.WaitGroup
	for range min(3, len(sites)) {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for i := range jobs {
				if ctx.Err() != nil {
					return
				}
				read(i, sites[i])
			}
		}()
	}
	workers.Wait()
}
