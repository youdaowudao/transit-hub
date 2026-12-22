package ai_call

import (
	"net/netip"
	"net/url"
	"sort"
	"strings"
	"time"
)

// A native view identifies one existing management read and its actual
// parameters. This definition also supplies capability discovery. The HTTP
// transport independently restricts paths and methods to approved reads.
type mainNativeView struct {
	Path, Projection, Filters, Required, Sorts, Window, Description string
	PageMax                                                         int
}

var mainNativeViews = map[string]mainNativeView{
	"users/list":                   {Path: "/users", Projection: "userList", Filters: "status role search group_name api_key_group_id sort_by sort_order include_subscriptions include_balance " + mainPageFilters, Sorts: "id email username role balance concurrency status created_at last_active_at last_used_at usage_today usage_total usage_anthropic_today usage_anthropic_total usage_openai_today usage_openai_total usage_gemini_today usage_gemini_total usage_antigravity_today usage_antigravity_total", PageMax: 1000, Description: "用户列表与当前并发，消费排序使用主站今日或滚动30天"},
	"users/subscriptions":          {Path: "/subscriptions", Projection: "subscriptions", Filters: "user_id group_id status platform sort_by sort_order " + mainPageFilters, Sorts: "created_at expires_at status", PageMax: 1000, Description: "订阅列表与日周月历史窗口"},
	"users/subscription":           {Path: "/subscriptions/{subscription_id}", Projection: "subscription", Filters: "subscription_id", Required: "subscription_id"},
	"users/subscriptionProgress":   {Path: "/subscriptions/{subscription_id}/progress", Projection: "subscriptionProgress", Filters: "subscription_id", Required: "subscription_id"},
	"users/balanceHistory":         {Path: "/users/{user_id}/balance-history", Projection: "balanceHistory", Filters: "user_id type " + mainPageFilters, Required: "user_id", PageMax: 1000, Description: "余额、并发及订阅变动记录，普通请求实际扣费事务仍未知"},
	"catalog/rateMultipliers":      {Path: "/groups/{group_id}/rate-multipliers", Projection: "rateMultipliers", Filters: "group_id", Required: "group_id"},
	"catalog/groupKeys":            {Path: "/groups/{group_id}/api-keys", Projection: "keys", Filters: "group_id " + mainPageFilters, Required: "group_id", PageMax: 1000, Description: "组内Key业务元数据，需已有明细权限"},
	"catalog/groupSubscriptions":   {Path: "/groups/{group_id}/subscriptions", Projection: "subscriptions", Filters: "group_id " + mainPageFilters, Required: "group_id", PageMax: 1000},
	"catalog/compositeRoutes":      {Path: "/groups/{group_id}/composite-routes", Projection: "compositeRoutes", Filters: "group_id", Required: "group_id"},
	"catalog/groupUsage":           {Path: "/groups/usage-summary", Projection: "groupUsageSummary", Description: "全组当日、昨日与累计记录费用"},
	"catalog/proxies":              {Path: "/proxies", Projection: "proxies", Filters: "protocol status search sort_by sort_order " + mainPageFilters, Sorts: "id name protocol status created_at expiry", PageMax: 1000},
	"catalog/proxy":                {Path: "/proxies/{proxy_id}", Projection: "proxy", Filters: "proxy_id", Required: "proxy_id"},
	"catalog/proxyAccounts":        {Path: "/proxies/{proxy_id}/accounts", Projection: "proxyAccounts", Filters: "proxy_id", Required: "proxy_id"},
	"catalog/accountStats":         {Path: "/accounts/{account_id}/stats", Projection: "accountStats", Filters: "account_id days", Required: "account_id", Description: "主站当地今日至过去指定天数的账号统计"},
	"catalog/accountToday":         {Path: "/accounts/{account_id}/today-stats", Projection: "accountTodaySingle", Filters: "account_id", Required: "account_id"},
	"catalog/accountBillingRates":  {Path: "/accounts/upstream-billing-rates", Projection: "accountBillingRates", Filters: "account_ids group_id group platform type status search privacy_mode sort_by sort_order " + mainPageFilters, Sorts: "id name status schedulable priority rate_multiplier last_used_at expires_at created_at", PageMax: 1000},
	"catalog/accountPassiveUsage":  {Path: "/accounts/{account_id}/usage", Projection: "providerUsage", Filters: "account_id", Required: "account_id", Description: "仅Anthropic OAuth/SetupToken已保存被动用量"},
	"catalog/ollamaUsage":          {Path: "/accounts/{account_id}/ollama-cloud-usage", Projection: "providerUsage", Filters: "account_id", Required: "account_id"},
	"catalog/openCodeUsage":        {Path: "/accounts/{account_id}/opencode-go-usage", Projection: "providerUsage", Filters: "account_id", Required: "account_id"},
	"catalog/scheduledTests":       {Path: "/accounts/{account_id}/scheduled-test-plans", Projection: "scheduledTests", Filters: "account_id", Required: "account_id"},
	"catalog/testResults":          {Path: "/scheduled-test-plans/{plan_id}/results", Projection: "testResults", Filters: "plan_id limit", Required: "plan_id"},
	"catalog/whitelistRun":         {Path: "/accounts/{account_id}/whitelist-test-run", Projection: "whitelistRun", Filters: "account_id", Required: "account_id"},
	"catalog/tempUnschedulable":    {Path: "/accounts/{account_id}/temp-unschedulable", Projection: "tempUnschedulable", Filters: "account_id", Required: "account_id"},
	"catalog/priceModels":          {Path: "/channels/pricing/sync-models", Projection: "candidates", Filters: "platform", Required: "platform", Description: "已加载的定价模型名称目录"},
	"catalog/videoSuccess":         {Path: "/video-success", Projection: "videoSuccess"},
	"catalog/videoModels":          {Path: "/video-models", Projection: "videoModels", Filters: "group_id stats_match"},
	"catalog/videoRepairAccounts":  {Path: "/video-models/repair-accounts", Projection: "videoRepairAccounts", Filters: "group_id " + mainPageFilters, Required: "group_id", PageMax: 200},
	"catalog/grokMediaEligibility": {Path: "/accounts/{account_id}/grok-media-eligibility", Projection: "grokMediaEligibility", Filters: "account_id", Required: "account_id"},
	"usage/userTrend":              {Path: "/dashboard/users-trend", Projection: "userTrend", Filters: mainDateFilters + " granularity limit metric", Window: "date", Description: "全站用户有限排名趋势"},
	"usage/keyTrend":               {Path: "/dashboard/api-keys-trend", Projection: "keyTrend", Filters: mainDateFilters + " granularity limit", Window: "date"},
	"usage/userRanking":            {Path: "/dashboard/users-ranking", Projection: "userRanking", Filters: mainUsageWindow + " limit", Window: "ranking", Description: "全站客户消费排名和总计，最多50条"},
	"usage/pricingAnomalies":       {Path: "/dashboard/snapshot-v2", Projection: "dashboard", Description: "主站当前时区今日昨日定价异常"},
	"usage/windowStats":            {Path: "/usage/cache-hit-rate", Projection: "windowStats", Filters: "dimension account_ids group_id include_upstream_errors " + mainUsageWindow, Required: "dimension", Window: "cache", Description: "主站完整管理员账号/组统计窗口"},
	"usage/cleanupTasks":           {Path: "/usage/cleanup-tasks", Projection: "cleanupTasks", Filters: mainPageFilters, PageMax: 1000},
	"ops/ingressRejections":        {Path: "/ops/ingress-rejections", Projection: "ingressRejections", Filters: "reason route_family protocol client_ip user_id api_key_id " + mainOpsWindow + " " + mainPageFilters, Window: "ops", PageMax: 200},
	"ops/ingressHealth":            {Path: "/ops/ingress-rejections/health", Projection: "ingressHealth"},
	"ops/authCacheHealth":          {Path: "/ops/auth-cache-invalidation/health", Projection: "authCacheHealth"},
	"ops/systemLogHealth":          {Path: "/ops/system-logs/health", Projection: "systemLogHealth"},
	"ops/wsRuntime":                {Path: "/dashboard/ws-ingress-runtime", Projection: "wsRuntime"},
	"ops/userConcurrency":          {Path: "/ops/user-concurrency", Projection: "userConcurrency", Filters: "platform group_id"},
	"ops/running":                  {Path: "/usage/running", Projection: "running", Filters: mainIDFilters + " platform model q " + mainPageFilters, PageMax: 100, Description: "当前实例运行请求，源授权全权管理员和特定限定账号Key"},
	"ops/alertRules":               {Path: "/ops/alert-rules", Projection: "alertRules"},
	"ops/alertEvents":              {Path: "/ops/alert-events", Projection: "alertEvents", Filters: "limit status severity email_sent before_fired_at before_id platform group_id " + mainOpsWindow, Window: "optionalOps"},
	"ops/alertEvent":               {Path: "/ops/alert-events/{alert_id}", Projection: "alertEvent", Filters: "alert_id", Required: "alert_id"},
	"ops/openaiTokenStats":         {Path: "/ops/dashboard/openai-token-stats", Projection: "openaiTokenStats", Filters: "platform group_id time_range top_n " + mainPageFilters, PageMax: 100},
	"ops/auditLogs":                {Path: "/audit-logs", Projection: "auditLogs", Filters: "actor_user_id actor_email registration_email auth_method action method client_ip success q " + mainExactFilters + " " + mainPageFilters, Window: "optionalExact", PageMax: 200},
	"ops/auditLog":                 {Path: "/audit-logs/{audit_id}", Projection: "auditLog", Filters: "audit_id", Required: "audit_id"},
	"ops/ipRelatedUsers":           {Path: "/audit-logs/ip-related-users", Projection: "ipRelatedUsers", Filters: "ip relation_window relation_kind " + mainPageFilters, Required: "ip relation_kind", PageMax: 20},
	"ops/settings":                 {Path: "/settings", Projection: "settings", Description: "主站已保存的安全业务设置"},
	"ops/loggingSettings":          {Path: "/ops/runtime/logging", Projection: "loggingSettings"},
	"ops/advancedSettings":         {Path: "/ops/advanced-settings", Projection: "advancedSettings"},
	"ops/alertSettings":            {Path: "/ops/runtime/alert", Projection: "alertSettings"},
	"ops/metricThresholds":         {Path: "/ops/settings/metric-thresholds", Projection: "metricThresholds"},
	"ops/overloadCooldown":         {Path: "/settings/overload-cooldown", Projection: "cooldown"},
	"ops/rateLimitCooldown":        {Path: "/settings/rate-limit-429-cooldown", Projection: "cooldown"},
	"ops/imageCooldown":            {Path: "/settings/openai-images-oauth-unavailable-cooldown", Projection: "cooldown"},
	"ops/streamTimeout":            {Path: "/settings/stream-timeout", Projection: "streamTimeout"},
	"ops/panelRateLimit":           {Path: "/settings/panel-rate-limit", Projection: "panelRateLimit"},
	"ops/ipBlacklist":              {Path: "/settings/global-access-ip-blacklist", Projection: "ipBlacklist"},
	"usage/trend":                  {Path: "/dashboard/snapshot-v2", Projection: "dashboard", Filters: mainUsageFilters + " " + mainUsageWindow + " granularity include_trend_breakdown", Window: "minute"},
	"ops/rectifier":                {Path: "/settings/rectifier", Projection: "rectifier"},
	"ops/betaPolicy":               {Path: "/settings/beta-policy", Projection: "betaPolicy"},
	"ops/userAccountBlocks":        {Path: "/settings/user-account-blocks", Projection: "userAccountBlocks"},
	"ops/billingProbeSettings":     {Path: "/accounts/upstream-billing-probe/settings", Projection: "providerUsageSettings"},
	"ops/ollamaUsageSettings":      {Path: "/accounts/ollama-cloud-usage/settings", Projection: "providerUsageSettings"},
	"ops/openCodeUsageSettings":    {Path: "/accounts/opencode-go-usage/settings", Projection: "providerUsageSettings"},
	"ops/channelMonitors":          {Path: "/channel-monitors", Projection: "channelMonitors", Filters: "provider enabled search " + mainPageFilters, PageMax: 100},
	"ops/channelMonitor":           {Path: "/channel-monitors/{monitor_id}", Projection: "channelMonitor", Filters: "monitor_id", Required: "monitor_id"},
	"ops/channelMonitorHistory":    {Path: "/channel-monitors/{monitor_id}/history", Projection: "channelMonitorHistory", Filters: "monitor_id model limit", Required: "monitor_id"},
	"ops/passiveMonitorConfig":     {Path: "/channel-monitor-v2/config", Projection: "passiveMonitorConfig"},
	"ops/passiveMonitorDimensions": {Path: "/channel-monitor-v2/dimensions", Projection: "passiveMonitorDimensions", Filters: "range platform model group_id group_ids models"},
	"ops/passiveMonitorSnapshot":   {Path: "/channel-monitor-v2/snapshot", Projection: "passiveMonitorSnapshot", Filters: "range platform model group_id group_ids models"},
	"ops/passiveMonitorModels":     {Path: "/channel-monitor-v2/models", Projection: "passiveMonitorModels", Filters: "range platform model group_id group_ids models"},
	"ops/passiveMonitorMatrix":     {Path: "/channel-monitor-v2/matrix", Projection: "passiveMonitorMatrix", Filters: "range platform model group_id group_ids models group_by"},
	"ops/passiveMonitorErrors":     {Path: "/channel-monitor-v2/errors", Projection: "passiveMonitorErrors", Filters: "range platform model group_id group_ids models"},
	"ops/passiveMonitorUsers":      {Path: "/channel-monitor-v2/users", Projection: "passiveMonitorUsers", Filters: "range platform model group_id group_ids models"},
	"ops/riskLogs":                 {Path: "/risk-control/logs", Projection: "riskLogs", Filters: "result endpoint search group_id from to " + mainPageFilters, PageMax: 1000},
	"ops/riskStatus":               {Path: "/risk-control/status", Projection: "riskStatus"},
	"ops/promptAuditConfig":        {Path: "/prompt-audit/config", Projection: "promptAuditConfig"},
	"ops/promptAuditRuntime":       {Path: "/prompt-audit/runtime", Projection: "promptAuditRuntime"},
	"ops/promptAuditEvents":        {Path: "/prompt-audit/events", Projection: "promptAuditEvents", Filters: "decision risk_level endpoint group_id user_id api_key_id request_id start_at end_at " + mainPageFilters, PageMax: 100},
	"users/inviter":                {Path: "/users/{user_id}/inviter", Projection: "inviter", Filters: "user_id", Required: "user_id"},
	"users/affiliateOverview":      {Path: "/affiliates/users/{user_id}/overview", Projection: "affiliateOverview", Filters: "user_id", Required: "user_id"},
	"users/affiliateUsers":         {Path: "/affiliates/users", Projection: "affiliateUsers", Filters: "search " + mainPageFilters, PageMax: 100},
	"users/affiliateInvites":       {Path: "/affiliates/invites", Projection: "affiliateInvites", Filters: "search start_at end_at timezone sort_by sort_order " + mainPageFilters, Sorts: "inviter invitee total_rebate created_at", PageMax: 100},
	"users/affiliateRebates":       {Path: "/affiliates/rebates", Projection: "affiliateRebates", Filters: "search start_at end_at timezone sort_by sort_order " + mainPageFilters, Sorts: "order inviter invitee order_amount pay_amount rebate_amount payment_type order_status created_at", PageMax: 100},
	"users/affiliateTransfers":     {Path: "/affiliates/transfers", Projection: "affiliateTransfers", Filters: "search start_at end_at timezone sort_by sort_order " + mainPageFilters, Sorts: "user action amount balance_after available_quota_after frozen_quota_after history_quota_after created_at", PageMax: 100},
	"errors/requestErrors":         {Path: "/ops/request-errors", Projection: "errorList", Filters: mainIDFilters + " platform model phase error_owner error_source category q user_query resolved status_codes view sort_by sort_order " + mainOpsWindow + " " + mainPageFilters, Sorts: "created_at model status_code", Window: "ops", PageMax: 500},
}

func mainAccountGroup(values url.Values) error {
	if values.Has("group") && (values.Get("group") != "ungrouped" || values.Has("group_id")) {
		return mainInvalid("group", "填写 ungrouped 或单独使用 group_id")
	}
	if values.Has("group_id") {
		values.Set("group", values.Get("group_id"))
		values.Del("group_id")
	}
	return nil
}

func planMainAccountList(p *mainQueryPlan, values url.Values, now time.Time) error {
	metric := mainHas("cache_hit_rate today_requests today_tokens today_account_cost today_user_cost", values.Get("sort_by"))
	if values.Has("sort_by") && !metric && !mainHas("id name status schedulable priority rate_multiplier last_used_at expires_at created_at", values.Get("sort_by")) {
		return mainInvalid("sort_by", "选择主站支持的账号排序")
	}
	window := values.Get("include_window_stats") == "1"
	if window && !metric {
		return mainInvalid("include_window_stats", "选择用量指标排序")
	}
	if values.Get("include_upstream_errors") == "1" && (!window || values.Get("sort_by") != "cache_hit_rate") {
		return mainInvalid("include_upstream_errors", "选择统计窗口及 cache_hit_rate 排序，或使用 usage/performance 查询")
	}
	hasTime := values.Has("start_time") || values.Has("end_time")
	hasDate := values.Has("start_date") || values.Has("end_date")
	if window || values.Get("sort_by") == "cache_hit_rate" {
		if hasTime && !window {
			return mainInvalid("start_time", "精确窗口需启用 include_window_stats")
		}
		kind := "cache"
		if hasTime {
			kind = "minute"
		}
		var err error
		p.Window, err = mainWindow(values, kind, "cache", now)
		if err != nil {
			return err
		}
	} else if hasTime || hasDate || values.Has("timezone") {
		return mainInvalid("start_time", "选择支持时段的指标排序")
	}
	return mainAccountGroup(values)
}

func planMainNative(item mainQueryItem, view mainNativeView) (mainQueryPlan, error) {
	p := mainQueryPlan{Window: map[string]any{"kind": "current"}}
	v, err := mainFilterValues(item, view.Filters, view.PageMax)
	if err != nil {
		return p, err
	}
	for _, key := range strings.Fields(view.Required) {
		if err := mainRequired(v, key); err != nil {
			return p, err
		}
	}
	if v.Has("sort_by") && !mainHas(view.Sorts, v.Get("sort_by")) {
		return p, mainInvalid("sort_by", "选择该视图支持的排序")
	}
	now := time.Now()
	switch view.Window {
	case "ops", "minute", "cache", "ranking":
		fallback := view.Window
		if view.Window == "ranking" {
			fallback = "source_default_dates"
		}
		p.Window, err = mainWindow(v, view.Window, fallback, now)
	case "optionalOps":
		if v.Has("start_time") || v.Has("end_time") || v.Has("time_range") {
			p.Window, err = mainWindow(v, "ops", "ops", now)
		} else {
			p.Window = map[string]any{"kind": "all_recorded"}
		}
	case "optionalExact":
		p.Window = map[string]any{"kind": "source_filter"}
		var start, end time.Time
		for _, key := range []string{"start_time", "end_time"} {
			if v.Has(key) {
				stamp, e := time.Parse(time.RFC3339Nano, v.Get(key))
				if e != nil {
					return p, mainInvalid(key, "填写带时区的时刻")
				}
				p.Window[key] = stamp.Format(time.RFC3339Nano)
				if key == "start_time" {
					start = stamp
				} else {
					end = stamp
				}
			}
		}
		if !start.IsZero() && !end.IsZero() && !start.Before(end) {
			return p, mainInvalid("end_time", "填写晚于开始时刻的结束时间")
		}
	case "date":
		if v.Has("granularity") && !mainHas("day hour", v.Get("granularity")) {
			return p, mainInvalid("granularity", "选择 day 或 hour")
		}
		p.Window, err = mainWindow(v, "date", "source_default_dates", now)
	}
	if err != nil {
		return p, err
	}
	path := view.Path
	for _, key := range strings.Fields(view.Required) {
		if marker := "{" + key + "}"; strings.Contains(path, marker) {
			path = strings.ReplaceAll(path, marker, v.Get(key))
			v.Del(key)
		}
	}
	switch item.Type + "/" + item.View {
	case "users/list":
		if !v.Has("include_subscriptions") {
			v.Set("include_subscriptions", "false")
		}
		if v.Get("include_balance") == "true" {
			view.Projection = "userListBalance"
		}
		v.Del("include_balance")
	case "users/balanceHistory":
		if v.Has("type") && !mainHas("balance affiliate_balance admin_balance concurrency admin_concurrency subscription", v.Get("type")) {
			return p, mainInvalid("type", "选择余额历史类型")
		}
	case "catalog/accountBillingRates":
		if v.Has("account_ids") && len(mainSelected(v, "group_id group platform type status search privacy_mode sort_by sort_order page page_size")) != 0 {
			return p, mainInvalid("account_ids", "选择编号数组或列表筛选及分页")
		}
		if err := mainAccountGroup(v); err != nil {
			return p, err
		}
	case "catalog/accountPassiveUsage":
		v.Set("source", "passive")
	case "usage/userTrend":
		if v.Has("metric") && !mainHas("tokens actual_cost", v.Get("metric")) {
			return p, mainInvalid("metric", "选择 tokens 或 actual_cost")
		}
	case "usage/userRanking":
		if v.Has("limit") && len(v.Get("limit")) > 0 && !mainLimitAtMost(v.Get("limit"), 50) {
			return p, mainInvalid("limit", "填写最多50条")
		}
	case "usage/pricingAnomalies":
		v = mainSnapshot(v, false, false, false, true)
		v.Set("include_pricing_anomalies", "true")
		p.Window = map[string]any{"kind": "source_today_yesterday"}
	case "usage/trend":
		v = mainSnapshot(v, true, false, false, false)
		v.Set("match_usage_filters", "true")
	case "usage/windowStats":
		if v.Get("dimension") == "account" && !v.Has("account_ids") || mainHas("group account_group", v.Get("dimension")) && (v.Has("account_ids") || v.Has("group_id") || v.Has("include_upstream_errors")) || !mainHas("account group account_group", v.Get("dimension")) {
			return p, mainInvalid("dimension", "账号维度指定 account_ids，分组维度只支持时间")
		}
		if v.Has("start_time") {
			if _, _, err := mainExactWindow(v, "minute", now); err != nil {
				return p, err
			}
		}
		v.Set("include_window_stats", "1")
	case "ops/ingressRejections":
		if v.Has("reason") && !mainHas("query_api_key_deprecated api_key_required invalid_api_key invalid_auth_rate_limited api_key_auth_overloaded api_key_disabled ip_restricted user_inactive group_deleted group_disabled group_not_allowed group_unassigned other", v.Get("reason")) {
			return p, mainInvalid("reason", "选择入口拒绝原因")
		}
		if v.Has("route_family") && !mainHas("antigravity gemini codex messages responses chat_completions images videos embeddings models other", v.Get("route_family")) {
			return p, mainInvalid("route_family", "选择入口路径族")
		}
		if v.Has("protocol") && !mainHas("google anthropic openai gateway other", v.Get("protocol")) {
			return p, mainInvalid("protocol", "选择协议")
		}
	case "ops/alertEvents":
		if v.Has("before_id") != v.Has("before_fired_at") {
			return p, mainInvalid("before_id", "同时提供游标时间和编号")
		}
		if v.Has("before_fired_at") {
			if _, err := time.Parse(time.RFC3339Nano, v.Get("before_fired_at")); err != nil {
				return p, mainInvalid("before_fired_at", "填写带时区的时间")
			}
		}
	case "ops/openaiTokenStats":
		if v.Has("top_n") && (v.Has("page") || v.Has("page_size")) {
			return p, mainInvalid("top_n", "选择排名或分页")
		}
		if !v.Has("time_range") {
			v.Set("time_range", "30d")
		}
		if !mainHas("30m 1h 1d 15d 30d", v.Get("time_range")) {
			return p, mainInvalid("time_range", "选择支持的时段")
		}
		p.Window = map[string]any{"kind": "relative", "time_range": v.Get("time_range")}
	case "ops/ipRelatedUsers":
		kind := v.Get("relation_kind")
		if !mainHas("registered used", kind) || kind == "registered" && v.Has("relation_window") || kind == "used" && v.Has("relation_window") && !mainHas("24h 7d", v.Get("relation_window")) {
			return p, mainInvalid("relation_kind", "选择 registered 或 used，后者可选择24h/7d")
		}
		v.Set("kind", kind)
		v.Del("relation_kind")
		if v.Has("relation_window") {
			v.Set("window", v.Get("relation_window"))
			v.Del("relation_window")
		}
	case "ops/riskLogs", "ops/promptAuditEvents", "users/affiliateInvites", "users/affiliateRebates", "users/affiliateTransfers":
		keys := []string{"from", "to"}
		if item.View != "riskLogs" {
			keys = []string{"start_at", "end_at"}
		}
		p.Window = map[string]any{"kind": "source_filter"}
		for _, key := range keys {
			if v.Has(key) {
				if _, err := time.Parse(time.RFC3339Nano, v.Get(key)); err != nil {
					if _, err := time.Parse(time.DateOnly, v.Get(key)); err != nil {
						return p, mainInvalid(key, "填写日期或带时区的时刻")
					}
				}
				p.Window[key] = v.Get(key)
			}
		}
	}
	if strings.HasPrefix(view.Projection, "passiveMonitor") && view.Projection != "passiveMonitorConfig" {
		if !v.Has("range") {
			v.Set("range", "90m")
		}
		if !mainHas("90m 24h 7d 30d", v.Get("range")) {
			return p, mainInvalid("range", "选择主站监控时段")
		}
		if v.Has("group_id") && v.Has("group_ids") || v.Has("model") && item.Filters["models"] != nil {
			return p, mainInvalid("group_ids/models", "选择单项编号或数组")
		}
		if v.Has("group_ids") {
			v.Set("group_id", v.Get("group_ids"))
			v.Del("group_ids")
		}
		if raw := item.Filters["models"]; raw != nil {
			models, _ := mainStrings(raw)
			for _, name := range models {
				if !mainModelLabel(name) || strings.Contains(name, ",") {
					return p, mainInvalid("models", "填写有效模型名称")
				}
				v.Add("model", name)
			}
		}
		if v.Has("group_by") && !mainHas("platform platform_group platform_model platform_group_model", v.Get("group_by")) {
			return p, mainInvalid("group_by", "选择主站支持的分组方式")
		}
		p.Window = map[string]any{"kind": "source_monitor_window", "range": v.Get("range")}
	}
	for _, key := range []string{"ip", "client_ip"} {
		if v.Has(key) {
			if addr, err := netip.ParseAddr(v.Get(key)); err != nil || addr.Zone() != "" {
				return p, mainInvalid(key, "填写有效IP地址")
			}
		}
	}
	p.add(path, view.Projection, v)
	return p, nil
}

func mainLimitAtMost(text string, max int64) bool {
	n, ok := mainInt([]byte(text), 1, max)
	return ok && n <= max
}

func mainCapabilities() []mainObject {
	views := make([]string, 0, len(mainNativeViews))
	for name := range mainNativeViews {
		views = append(views, name)
	}
	sort.Strings(views)
	result := make([]mainObject, 0, len(views)+len(mainExistingViews))
	for _, name := range views {
		view := mainNativeViews[name]
		kind, sub, _ := strings.Cut(name, "/")
		result = append(result, mainObject{"type": kind, "view": sub, "source": mainAdminPath + view.Path, "filters": strings.Fields(view.Filters), "required": strings.Fields(view.Required), "sort_by": strings.Fields(view.Sorts), "page_size_max": view.PageMax, "description": view.Description})
	}
	for _, v := range mainExistingViews {
		result = append(result, v)
	}
	return result
}

func mainCapability(kind, view, source, filters, description string) mainObject {
	return mainObject{"type": kind, "view": view, "source": source, "filters": strings.Fields(filters), "description": description}
}

var mainExistingViews = []mainObject{
	mainCapability("catalog", "capabilities", "Hub", "", "当前版本的固定业务查询；主站权限和数据覆盖以实际结果为准"),
	mainCapability("summary", "overview", "/ops/dashboard/snapshot-v2 + /dashboard/snapshot-v2", mainOpsGroupFilters+" "+mainOpsWindow+" "+mainDateFilters, "营业与故障概要"),
	mainCapability("summary", "trend", "/ops/dashboard/snapshot-v2 + /dashboard/snapshot-v2", mainOpsGroupFilters+" "+mainOpsWindow+" "+mainDateFilters, "吞吐和用量趋势"),
	mainCapability("summary", "distribution", "/ops/dashboard/latency-histogram + /ops/dashboard/error-distribution", mainOpsGroupFilters+" "+mainOpsWindow+" "+mainDateFilters, "模型/分组与延迟分布"),
	mainCapability("summary", "capacity", "/ops/account-availability + /ops/concurrency + /ops/realtime-traffic", mainOpsGroupFilters+" window", "当前容量与实时流量"),
	mainCapability("summary", "activeUsers", "/dashboard/user-breakdown", mainUsageFilters+" "+mainUsageWindow+" model_source endpoint endpoint_type limit sort_by", "有限排名的活跃用户证据"),
	mainCapability("usage", "stats", "/usage/stats", mainUsageFilters+" "+mainUsageWindow+" period rolling_hours", "用量计费聚合"),
	mainCapability("usage", "models", "/dashboard/models", mainUsageCommon+" "+mainUsageWindow+" model_source native_compaction_v2 upstream_model_mismatch", "请求/上游/映射模型统计"),
	mainCapability("usage", "groups", "/dashboard/groups", mainUsageFilters+" "+mainUsageWindow, "分组用量统计"),
	mainCapability("usage", "users", "/dashboard/user-breakdown", mainUsageFilters+" "+mainUsageWindow+" model_source endpoint endpoint_type limit sort_by", "指定维度用户统计"),
	mainCapability("usage", "successRate", "/ops/requests", "account_id group_id platform model "+mainOpsWindow+" "+mainDateFilters, "主站最终请求记录成功率；两个源端总数，同一精确窗口。上游重试事件另查"),
	mainCapability("usage", "performance", "/usage/cache-hit-rate", mainUsageFilters+" "+mainUsageWindow+" dimension account_ids platform include_performance model_source", "账号/组缓存、账号请求模型性能，错误事件与成功请求单独提供"),
	mainCapability("usage", "todayBatch", "/accounts/today-stats/batch + /dashboard/users-usage + /dashboard/api-keys-usage", "account_ids user_ids api_key_ids "+mainUsageWindow, "批量今日或指定窗口统计"),
	mainCapability("usage", "details", "/usage", mainUsageFilters+" "+mainUsageWindow+" "+mainPageFilters+" request_id request_ids session_id exact_total sort_by sort_order", "已授权明细，含请求观测、客户链路及金额"),
	mainCapability("billing", "evidence", "/usage", mainUsageFilters+" "+mainUsageWindow+" "+mainPageFilters+" request_id request_ids session_id exact_total sort_by sort_order", "记录费用与已知请求证据"),
	mainCapability("billing", "usageStats", "/usage/stats", mainUsageFilters+" "+mainUsageWindow+" period rolling_hours", "已记录费用统计"),
	mainCapability("billing", "video", "/video-tasks", mainTaskFilters, "视频扣退与结算证据"),
	mainCapability("users", "profile", "/users/{user_id}", "user_id include_balance include_deleted", "当前用户资料"),
	mainCapability("users", "limits", "/users/{user_id} + /users/{user_id}/rpm-status + /users/{user_id}/platform-quotas", "user_id", "用户限额"),
	mainCapability("users", "keys", "/users/{user_id}/api-keys", "user_id q sort_by sort_order "+mainPageFilters, "用户Key元数据或业务选择器"),
	mainCapability("users", "identity", "/usage/search-users + /users/{user_id}", "q user_id", "合法业务身份搜索"),
	mainCapability("users", "usage", "/usage/stats", mainUsageFilters+" "+mainUsageWindow+" period rolling_hours", "指定用户用量"),
	mainCapability("catalog", "groups", "/groups", "group_id platform status search is_exclusive sort_by sort_order "+mainPageFilters, "分组目录与配置"),
	mainCapability("catalog", "accounts", "/accounts", "account_id group_id group platform status search type privacy_mode sort_by sort_order include_window_stats include_scheduler_score include_running include_upstream_errors include_avoidance include_video_pricing_comparison "+mainUsageWindow+" "+mainPageFilters, "账号配置与按需统计，窗口/运行/避让依源权限"),
	mainCapability("catalog", "targets", "Hub", "group_id models model", "既有上游对接"),
	mainCapability("catalog", "supply", "/groups/{group_id} + Hub", "group_id models model", "配置候选及未知数"),
	mainCapability("catalog", "models", "/groups/{group_id}/model-allowlist-candidates", "group_id platform", "已配置模型候选"),
	mainCapability("catalog", "pricing", "/channels + /channels/model-pricing", "model channel_id status search "+mainPageFilters, "现行价格配置"),
	mainCapability("tasks", "list", "/video-tasks", mainTaskFilters, "视频任务与扣退状态，pending 为尚未发送的 held/submitting 任务"),
	mainCapability("tasks", "detail", "/video-tasks", "task_id", "单任务已有证据"),
	mainCapability("errors", "records", "/ops/error-records", mainErrorFilters+" error_id", "错误记录原始或归并"),
	mainCapability("errors", "members", "/ops/error-records/{representative_id}/members", mainErrorFilters+" representative_id", "归并成员"),
	mainCapability("errors", "requests", "/ops/requests", mainRequestFilters, "成功和错误请求"),
	mainCapability("errors", "detail", "/ops/errors/{error_id}", "error_id", "错误观测及分段延迟"),
	mainCapability("errors", "upstream", "/ops/upstream-errors + /ops/request-errors/{error_id}/upstream-errors", "error_id group_id account_id "+mainOpsWindow+" "+mainPageFilters+" platform error_source q resolved status_codes sort_by sort_order view", "上游错误事件"),
	mainCapability("logs", "system", "/ops/system-logs", "user_id api_key_id account_id "+mainOpsWindow+" "+mainPageFilters+" host level component request_id client_request_id platform model q", "已索引安全日志和结构诊断"),
	mainCapability("logs", "timeline", "/ops/requests + /ops/system-logs + /ops/errors/{error_id}", mainRequestFilters+" error_id", "精确请求关联时间线"),
	mainCapability("logs", "request", "/ops/requests", mainRequestFilters, "请求记录"),
	mainCapability("logs", "error", "/ops/error-records", mainErrorFilters, "错误记录"),
	mainCapability("logs", "detail", "/ops/errors/{error_id}", "error_id", "错误详情"),
	mainCapability("logs", "upstream", "/ops/upstream-errors", "error_id group_id account_id "+mainOpsWindow+" "+mainPageFilters+" platform error_source q resolved status_codes sort_by sort_order view", "上游错误事件"),
}
