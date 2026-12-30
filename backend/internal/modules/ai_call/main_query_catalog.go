package ai_call

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"transithub/backend/internal/modules/upstream"
)

type mainQueryItem struct {
	ID      string                     `json:"id"`
	Type    string                     `json:"type"`
	View    string                     `json:"view"`
	Filters map[string]json.RawMessage `json:"filters"`
}

type mainReadCall struct {
	finishDiagnostic func(mainObject) (mainObject, error)
	pageRef          string
	diagnosticCursor string
	Path             string
	Query            url.Values
	IDs              []int64
	Projection       string
	Details          bool
}

type mainQueryPlan struct {
	Calls           []mainReadCall
	Window          map[string]any
	Missing         []string
	TargetGroup     string
	TargetModels    []string
	TargetSupply    bool
	Rolling         bool
	TimelineErrorID string
}

const mainAdminPath = "/api/v1/admin"

const (
	mainIDFilters       = "user_id api_key_id account_id group_id"
	mainUsageCommon     = mainIDFilters + " request_type stream billing_type"
	mainUsageFilters    = mainUsageCommon + " model billing_mode native_compaction_v2 upstream_model_mismatch"
	mainDateFilters     = "start_date end_date timezone"
	mainExactFilters    = "start_time end_time"
	mainUsageWindow     = mainDateFilters + " " + mainExactFilters
	mainOpsWindow       = mainExactFilters + " time_range"
	mainPageFilters     = "page page_size"
	mainOpsGroupFilters = "platform group_id"
	mainErrorFilters    = mainIDFilters + " " + mainOpsWindow + " " + mainPageFilters + " platform model scope display finance view phase error_owner error_source category resolved status_codes status_codes_other sort_by sort_order q task_id timezone recovery_state"
	mainRequestFilters  = mainIDFilters + " " + mainOpsWindow + " " + mainPageFilters + " platform model kind request_id q sort min_duration_ms max_duration_ms"
	mainTaskFilters     = mainIDFilters + " " + mainUsageWindow + " " + mainPageFilters + " model status task_id billing_state failure_reason risk_only billing_check send_state"
)

var errMainUnsupported = errors.New("主站现有接口不支持此查询条件")

func mainInvalid(key, requirement string) error {
	return fmt.Errorf("筛选参数 %s 无效，请%s后重试。", key, requirement)
}

func mainHas(choices, value string) bool {
	for _, choice := range strings.Fields(choices) {
		if value == choice {
			return true
		}
	}
	return false
}

func mainCopyValues(values url.Values) url.Values {
	out := make(url.Values, len(values))
	for key, value := range values {
		out[key] = append([]string(nil), value...)
	}
	return out
}

func mainSelected(values url.Values, keys string) url.Values {
	out := make(url.Values)
	for _, key := range strings.Fields(keys) {
		if values.Has(key) {
			out[key] = append([]string(nil), values[key]...)
		}
	}
	return out
}

func mainString(raw json.RawMessage) (string, bool) {
	var s string
	err := json.Unmarshal(raw, &s)
	return s, err == nil && s != "" && strings.TrimSpace(s) == s && !strings.ContainsAny(s, "\x00\r\n") && !upstream.UnsafeAIQueryText(s)
}

func mainInt(raw json.RawMessage, min, max int64) (int64, bool) {
	var n int64
	err := json.Unmarshal(raw, &n)
	return n, err == nil && strings.TrimSpace(string(raw)) != "null" && n >= min && n <= max
}

func mainIDs(raw json.RawMessage) ([]int64, bool) {
	var values []int64
	if json.Unmarshal(raw, &values) != nil || len(values) == 0 {
		return nil, false
	}
	seen := make(map[int64]bool, len(values))
	unique := values[:0]
	for _, id := range values {
		if id <= 0 {
			return nil, false
		}
		if !seen[id] {
			seen[id] = true
			unique = append(unique, id)
		}
	}
	return unique, true
}

func mainStrings(raw json.RawMessage) ([]string, bool) {
	var values []string
	if json.Unmarshal(raw, &values) != nil || len(values) == 0 {
		return nil, false
	}
	for _, value := range values {
		if value == "" || strings.TrimSpace(value) != value || strings.ContainsAny(value, "\x00\r\n") || upstream.UnsafeAIQueryText(value) {
			return nil, false
		}
	}
	return values, true
}

func mainJoinIDs(ids []int64) string {
	values := make([]string, len(ids))
	for i, id := range ids {
		values[i] = strconv.FormatInt(id, 10)
	}
	return strings.Join(values, ",")
}

// Decode only explicitly supported filters. Values which the source silently
// ignores or replaces with defaults are rejected before a main-site request.
func mainFilterValues(item mainQueryItem, allowed string, pageMax int) (url.Values, error) {
	values := make(url.Values)
	for key, raw := range item.Filters {
		if !mainHas(allowed, key) {
			return nil, errors.New("该查询视图含不支持的筛选参数，请按视图支持的参数重新提交。")
		}
		var value string
		switch {
		case mainHas(mainIDFilters+" representative_id error_id channel_id api_key_group_id subscription_id proxy_id plan_id alert_id audit_id actor_user_id before_id monitor_id", key):
			id, ok := mainInt(raw, 1, 1<<63-1)
			if !ok {
				return nil, mainInvalid(key, "填写正整数编号")
			}
			value = strconv.FormatInt(id, 10)
		case mainHas("page page_size limit top_n days min_duration_ms max_duration_ms billing_type rolling_hours", key):
			min, max := int64(1), int64(1<<31-1)
			switch key {
			case "page_size":
				max = int64(pageMax)
			case "limit":
				max = 200
			case "top_n":
				max = 100
			case "days":
				max = 90
			case "min_duration_ms", "max_duration_ms":
				min = 0
			case "billing_type":
				min, max = 0, 1
			case "rolling_hours":
				max = 24
			}
			n, ok := mainInt(raw, min, max)
			if !ok {
				return nil, mainInvalid(key, "检查允许的整数范围")
			}
			value = strconv.FormatInt(n, 10)
		case mainHas("stream native_compaction_v2 upstream_model_mismatch resolved status_codes_other risk_only is_exclusive exact_total include_balance include_deleted include_performance include_subscriptions include_window_stats include_scheduler_score include_running include_upstream_errors include_avoidance include_video_pricing_comparison include_pricing_anomalies include_trend_breakdown include_stats stats_match email_sent success enabled", key):
			var b bool
			if json.Unmarshal(raw, &b) != nil || strings.TrimSpace(string(raw)) == "null" {
				return nil, mainInvalid(key, "填写 true 或 false")
			}
			value = strconv.FormatBool(b)
			if mainHas("include_window_stats include_running include_upstream_errors include_avoidance stats_match", key) {
				if b {
					value = "1"
				} else {
					value = "0"
				}
			}
		case mainHas("account_ids user_ids api_key_ids group_ids", key):
			ids, ok := mainIDs(raw)
			if !ok || len(ids) > 1000 {
				return nil, mainInvalid(key, "填写非空正整数编号数组（最多1000项）")
			}
			value = mainJoinIDs(ids)
		case mainHas("models request_ids", key):
			if _, ok := mainStrings(raw); !ok {
				return nil, mainInvalid(key, "填写非空字符串数组")
			}
			// Only used by the local planning branches.
			continue
		case key == "status_codes":
			var statuses []int
			if json.Unmarshal(raw, &statuses) != nil || len(statuses) == 0 || len(statuses) > 20 {
				return nil, mainInvalid(key, "填写状态码数组（最多20项）")
			}
			codes := make([]string, len(statuses))
			for i, code := range statuses {
				if code < 0 || code > 599 {
					return nil, mainInvalid(key, "填写0至599的状态码")
				}
				codes[i] = strconv.Itoa(code)
			}
			value = strings.Join(codes, ",")
		default:
			var ok bool
			value, ok = mainString(raw)
			if !ok {
				return nil, mainInvalid(key, "填写有效文字")
			}
			enums := map[string]string{
				"request_type":   "unknown sync stream ws_v2 cyber live",
				"model_source":   "requested upstream mapping",
				"period":         "today week month",
				"dimension":      "total group account account_group",
				"scope":          "all request upstream",
				"display":        "grouped raw",
				"finance":        "hide include only",
				"view":           "all errors excluded",
				"phase":          "request auth account_auth routing upstream network internal",
				"error_owner":    "provider client platform",
				"category":       "auth rate_limit quota invalid_request service_unavailable upstream internal cyber",
				"recovery_state": "high_risk observing recovered",
				"sort_order":     "asc desc",
				"kind":           "success error all",
				"sort":           "created_at_desc duration_desc ttft_desc",
				"granularity":    "minute hour day",
				"billing_mode":   "token image per_request",
				"endpoint_type":  "inbound upstream",
				"window":         "1min 5min 30min 1h",
				"billing_state":  "held charged refunded",
				"failure_reason": "not_sent upstream_rejected upstream_failed unconfirmed_unresolvable tracking_expired account_deleted api_key_deleted user_deleted",
			}
			if choices := enums[key]; choices != "" && !mainHas(choices, value) {
				return nil, mainInvalid(key, "选择支持的值")
			}
			if key == "search" && len(value) > 100 || key == "q" && len([]rune(value)) > 512 || key == "error_source" && len(value) > 64 {
				return nil, mainInvalid(key, "缩短搜索条件")
			}
		}
		values.Set(key, value)
	}
	if values.Has("request_type") && values.Has("stream") || values.Has("status_codes") && values.Has("status_codes_other") {
		return nil, errors.New("筛选条件互相冲突，请保留其中一个后重试。")
	}
	if values.Has("timezone") {
		if values.Get("timezone") == "Local" {
			return nil, mainInvalid("timezone", "填写明确时区")
		}
		if _, err := time.LoadLocation(values.Get("timezone")); err != nil {
			return nil, mainInvalid("timezone", "填写有效时区")
		}
	}
	return values, nil
}

func mainExactWindow(values url.Values, kind string, now time.Time) (time.Time, time.Time, error) {
	start, e1 := time.Parse(time.RFC3339Nano, values.Get("start_time"))
	end, e2 := time.Parse(time.RFC3339Nano, values.Get("end_time"))
	if e1 != nil || e2 != nil || !start.Before(end) {
		return start, end, errors.New("请同时填写带时区的 start_time/end_time，结束时刻必须晚于开始时刻。")
	}
	switch kind {
	case "minute":
		if start.Second() != 0 || end.Second() != 0 || start.Nanosecond() != 0 || end.Nanosecond() != 0 || end.Sub(start) > 3*time.Hour {
			return start, end, fmt.Errorf("%w。主站普通用量精确时段必须整分钟且最长3小时；请选择支持的日期或时间窗口。", errMainUnsupported)
		}
	case "ranking":
		if start.Second() != 0 || end.Second() != 0 || start.Nanosecond() != 0 || end.Nanosecond() != 0 {
			return start, end, mainInvalid("start_time/end_time", "填写整分钟的时段")
		}
		if end.Sub(start) > 3*time.Hour {
			if !values.Has("timezone") {
				return start, end, mainInvalid("timezone", "长排名窗口需明确时区")
			}
			loc, _ := time.LoadLocation(values.Get("timezone"))
			localNow := now.In(loc)
			day := time.Date(localNow.Year(), localNow.Month(), localNow.Day(), 0, 0, 0, 0, loc)
			if (!start.Equal(day) && !start.Equal(day.AddDate(0, 0, -1))) || end.After(now) || end.After(start.In(loc).AddDate(0, 0, 1)) {
				return start, end, fmt.Errorf("%w。排名精确时段最长3小时，或今日/昨日当地零点至该日时刻。", errMainUnsupported)
			}
		}
	case "performance":
		localNow := now
		if values.Has("timezone") {
			loc, _ := time.LoadLocation(values.Get("timezone"))
			localNow = now.In(loc)
		}
		today := time.Date(localNow.Year(), localNow.Month(), localNow.Day(), 0, 0, 0, 0, localNow.Location())
		if start.After(now) || end.Sub(start) > 3*time.Hour && (!values.Has("timezone") || !start.Equal(today) || end.After(today.AddDate(0, 0, 1))) {
			return start, end, fmt.Errorf("%w。主站性能精确时段最长3小时，或明确时区的今天零点至当天结束前；请调整窗口。", errMainUnsupported)
		}
	case "ops":
		if end.Sub(start) > 30*24*time.Hour {
			return start, end, fmt.Errorf("%w。主站运维精确时段最长30天，请缩小范围。", errMainUnsupported)
		}
	}
	return start, end, nil
}

// mainWindow records the source's temporal contract, including defaults.
// Exact timestamps are never rounded to make a source accept them.
func mainWindow(values url.Values, kind, fallback string, now time.Time) (map[string]any, error) {
	hasTime := values.Has("start_time") || values.Has("end_time")
	hasDate := values.Has("start_date") || values.Has("end_date")
	if hasTime && hasDate || (hasTime || hasDate) && (values.Has("time_range") || values.Has("period")) {
		return nil, errors.New("时间筛选互相冲突，请选择一种时间范围。")
	}
	window := make(map[string]any)
	if hasTime {
		start, end, err := mainExactWindow(values, kind, now)
		if err != nil {
			return nil, err
		}
		window["start_time"], window["end_time"], window["kind"] = start.Format(time.RFC3339Nano), end.Format(time.RFC3339Nano), "exact"
	} else if hasDate {
		start, e1 := time.Parse("2006-01-02", values.Get("start_date"))
		end, e2 := time.Parse("2006-01-02", values.Get("end_date"))
		if e1 != nil || e2 != nil || start.After(end) || !values.Has("timezone") {
			return nil, errors.New("请同时填写有效的 start_date/end_date/timezone，结束日期不得早于开始日期。")
		}
		if kind == "cache" || kind == "performance" {
			loc, _ := time.LoadLocation(values.Get("timezone"))
			today, _ := time.Parse("2006-01-02", now.In(loc).Format("2006-01-02"))
			if start.Before(today.AddDate(0, 0, -1)) || end.After(today) {
				return nil, fmt.Errorf("%w。主站缓存率及性能日期查询仅支持昨天、今天，请调整日期范围。", errMainUnsupported)
			}
		}
		window["start_date"], window["end_date"], window["kind"] = values.Get("start_date"), values.Get("end_date"), "calendar_inclusive"
	} else {
		switch fallback {
		case "ops", "records", "associated":
			if !values.Has("time_range") {
				if fallback == "associated" {
					values.Set("time_range", "30d")
				} else {
					values.Set("time_range", "1h")
				}
			}
			choices := "5m 30m 1h 3h 6h 24h 7d 30d"
			if fallback == "records" {
				choices = "5m 30m 1h 3h 6h 24h"
			}
			if !mainHas(choices, values.Get("time_range")) {
				return nil, mainInvalid("time_range", "选择支持的相对时段")
			}
			window["kind"], window["time_range"] = "relative", values.Get("time_range")
		case "stats":
			if !values.Has("period") {
				values.Set("period", "today")
			}
			window["kind"], window["period"] = "source_period", values.Get("period")
		case "minute":
			end := now.UTC().Truncate(time.Minute)
			values.Set("start_time", end.Add(-time.Hour).Format(time.RFC3339))
			values.Set("end_time", end.Format(time.RFC3339))
			window["kind"], window["start_time"], window["end_time"] = "exact", values.Get("start_time"), values.Get("end_time")
		case "cache":
			if !values.Has("timezone") {
				values.Set("timezone", "UTC")
			}
			loc, _ := time.LoadLocation(values.Get("timezone"))
			date := now.In(loc).Format("2006-01-02")
			values.Set("start_date", date)
			values.Set("end_date", date)
			window["kind"], window["start_date"], window["end_date"] = "calendar_inclusive", date, date
		default:
			window["kind"] = fallback
		}
	}
	if values.Has("timezone") {
		window["timezone"] = values.Get("timezone")
	}
	return window, nil
}

func (p *mainQueryPlan) add(path, projection string, values url.Values) {
	call := mainReadCall{Path: mainAdminPath + path, Projection: projection, Query: mainCopyValues(values)}
	call.Details = mainDetailPath(call.Path)
	p.Calls = append(p.Calls, call)
}

func mainRequired(values url.Values, key string) error {
	if !values.Has(key) {
		return fmt.Errorf("该视图需要 %s，请补充筛选条件后重试。", key)
	}
	return nil
}

func mainSnapshot(values url.Values, trend, models, groups, stats bool) url.Values {
	out := mainCopyValues(values)
	out.Set("include_stats", strconv.FormatBool(stats))
	out.Set("include_trend", strconv.FormatBool(trend))
	out.Set("include_model_stats", strconv.FormatBool(models))
	out.Set("include_group_stats", strconv.FormatBool(groups))
	return out
}

func planMainQuery(item mainQueryItem, now time.Time) (mainQueryPlan, error) {
	if native, ok := mainNativeViews[item.Type+"/"+item.View]; ok {
		return planMainNative(item, native)
	}
	p := mainQueryPlan{}
	parse := func(keys string, max int) (url.Values, error) { return mainFilterValues(item, keys, max) }
	window := func(v url.Values, kind, fallback string) error {
		var err error
		p.Window, err = mainWindow(v, kind, fallback, now)
		return err
	}
	view := item.Type + "/" + item.View
	switch view {
	case "summary/overview", "summary/trend", "summary/distribution":
		v, err := parse(mainOpsGroupFilters+" "+mainOpsWindow+" "+mainDateFilters, 0)
		if err != nil {
			return p, err
		}
		if v.Has("start_date") || v.Has("end_date") {
			// The calendar choice is translated to the equivalent ops instants.
			if err := window(v, "minute", ""); err != nil {
				return p, err
			}
			loc, _ := time.LoadLocation(v.Get("timezone"))
			start, _ := time.ParseInLocation("2006-01-02", v.Get("start_date"), loc)
			end, _ := time.ParseInLocation("2006-01-02", v.Get("end_date"), loc)
			ops := mainSelected(v, mainOpsGroupFilters)
			ops.Set("start_time", start.Format(time.RFC3339))
			ops.Set("end_time", end.AddDate(0, 0, 1).Format(time.RFC3339))
			if _, _, err := mainExactWindow(ops, "ops", now); err != nil {
				return p, err
			}
			if item.View == "distribution" {
				p.add("/ops/dashboard/latency-histogram", "latency", ops)
				p.add("/ops/dashboard/error-distribution", "errorDistribution", ops)
			} else {
				p.add("/ops/dashboard/snapshot-v2", "opsSnapshot", ops)
			}
		} else {
			if err := window(v, "ops", "ops"); err != nil {
				return p, err
			}
			ops := mainSelected(v, mainOpsGroupFilters+" "+mainOpsWindow)
			if item.View == "distribution" {
				p.add("/ops/dashboard/latency-histogram", "latency", ops)
				p.add("/ops/dashboard/error-distribution", "errorDistribution", ops)
			} else {
				p.add("/ops/dashboard/snapshot-v2", "opsSnapshot", ops)
			}
		}
		ordinary := mainSelected(v, "group_id "+mainUsageWindow)
		if item.View == "overview" && !v.Has("group_id") && !v.Has("platform") && !v.Has("start_date") && !v.Has("start_time") {
			// Dashboard stats are always today's and cumulative global values.
			p.add("/dashboard/snapshot-v2", "dashboard", mainSnapshot(nil, false, false, false, true))
		}
		if !v.Has("platform") && (ordinary.Has("start_date") || ordinary.Has("start_time")) {
			if _, err := mainWindow(ordinary, "minute", "", now); err == nil {
				ordinary.Set("match_usage_filters", "true")
				p.add("/dashboard/snapshot-v2", "dashboard", mainSnapshot(ordinary, item.View != "distribution", true, true, false))
			} else {
				p.Missing = append(p.Missing, "普通用量聚合仅支持整分钟且最长3小时的精确窗口。")
			}
		} else if item.View != "overview" {
			p.Missing = append(p.Missing, "当前筛选缺少普通用量聚合支持的明确窗口或使用了平台筛选；模型/组用量分解未读取。")
		}
	case "summary/capacity":
		v, err := parse(mainOpsGroupFilters+" window", 0)
		if err != nil {
			return p, err
		}
		p.Window = map[string]any{"kind": "current"}
		p.add("/ops/account-availability", "availability", mainSelected(v, mainOpsGroupFilters))
		p.add("/ops/concurrency", "concurrency", mainSelected(v, mainOpsGroupFilters))
		p.add("/ops/realtime-traffic", "realtime", v)
		if !v.Has("group_id") && !v.Has("platform") {
			p.add("/groups/capacity-summary", "capacity", nil)
		} else {
			p.Missing = append(p.Missing, "组容量来源仅提供全站当前分组列表；指定组或平台的会话/RPM容量未读取。")
		}
	case "summary/activeUsers", "usage/users":
		v, err := parse(mainUsageFilters+" "+mainUsageWindow+" model_source endpoint endpoint_type limit sort_by", 0)
		if err != nil {
			return p, err
		}
		if v.Has("endpoint_type") && !v.Has("endpoint") {
			return p, mainInvalid("endpoint_type", "提供 endpoint")
		}
		match := v.Has("billing_mode") || v.Has("upstream_model_mismatch")
		if match && v.Has("model_source") && v.Get("model_source") != "requested" {
			return p, mainInvalid("model_source", "此筛选使用 requested 模型")
		}
		if match {
			v.Set("match_usage_filters", "true")
		}
		if !v.Has("model_source") {
			v.Set("model_source", "requested")
		}
		if v.Has("sort_by") && !mainHas("actual_cost cost total_tokens requests input_tokens output_tokens cache_tokens", v.Get("sort_by")) {
			return p, mainInvalid("sort_by", "选择支持的排序")
		}
		if err := window(v, "minute", "minute"); err != nil {
			return p, err
		}
		if !v.Has("limit") || item.Type == "summary" {
			v.Set("limit", "200")
		}
		if item.Type == "summary" && item.Filters["limit"] != nil && string(item.Filters["limit"]) != "200" {
			return p, mainInvalid("limit", "活跃用户计数使用200条上限")
		}
		p.Window["top_limit"], _ = strconv.Atoi(v.Get("limit"))
		projection := "usersBreakdown"
		if item.Type == "summary" {
			projection = "activeUsers"
		}
		p.add("/dashboard/user-breakdown", projection, v)
	case "usage/stats", "users/usage", "billing/usageStats":
		v, err := parse(mainUsageFilters+" "+mainUsageWindow+" period rolling_hours", 0)
		if err != nil {
			return p, err
		}
		if item.Type == "users" && !v.Has("user_id") {
			return p, mainRequired(v, "user_id")
		}
		if v.Has("rolling_hours") {
			if v.Has("start_time") || v.Has("end_time") || v.Has("start_date") || v.Has("end_date") || v.Has("period") {
				return p, mainInvalid("rolling_hours", "仅选择一种时间范围")
			}
			hours, _ := strconv.Atoi(v.Get("rolling_hours"))
			end := now.UTC().Truncate(time.Minute)
			start := end.Add(-time.Duration(hours) * time.Hour)
			p.Window = map[string]any{"kind": "rolling", "start_time": start.Format(time.RFC3339), "end_time": end.Format(time.RFC3339)}
			p.Rolling = true
			v.Del("rolling_hours")
			for cursor := start; cursor.Before(end); {
				next := cursor.Add(3 * time.Hour)
				if next.After(end) {
					next = end
				}
				part := mainCopyValues(v)
				part.Set("start_time", cursor.Format(time.RFC3339))
				part.Set("end_time", next.Format(time.RFC3339))
				p.add("/usage/stats", "usageStats", part)
				cursor = next
			}
		} else {
			if err := window(v, "minute", "stats"); err != nil {
				return p, err
			}
			p.add("/usage/stats", "usageStats", v)
		}
	case "usage/models", "usage/groups":
		keys := mainUsageCommon + " " + mainUsageWindow
		if item.View == "models" {
			if item.Filters["model"] != nil || item.Filters["billing_mode"] != nil {
				return p, fmt.Errorf("%w。模型构成接口没有单模型或计费模式筛选，请指定模型视角并读取已有模型行，或查询用量总计。", errMainUnsupported)
			}
			keys += " model_source native_compaction_v2 upstream_model_mismatch"
		} else {
			keys = mainUsageFilters + " " + mainUsageWindow
		}
		v, err := parse(keys, 0)
		if err != nil {
			return p, err
		}
		if err := window(v, "minute", "minute"); err != nil {
			return p, err
		}
		if item.View == "models" {
			if !v.Has("model_source") {
				v.Set("model_source", "requested")
			}
			p.add("/dashboard/models", "models", v)
		} else if v.Has("start_time") || v.Has("model") || v.Has("billing_mode") || v.Has("native_compaction_v2") || v.Has("upstream_model_mismatch") {
			v.Set("match_usage_filters", "true")
			p.add("/dashboard/snapshot-v2", "groupsSnapshot", mainSnapshot(v, false, false, true, false))
		} else {
			p.add("/dashboard/groups", "groupsUsage", v)
		}
	case "usage/successRate":
		return planMainSuccessRate(item, now)
	case "usage/performance":
		v, err := parse(mainUsageFilters+" "+mainUsageWindow+" dimension account_ids platform include_performance model_source", 0)
		if err != nil {
			return p, err
		}
		if !v.Has("dimension") {
			v.Set("dimension", "account")
		}
		if v.Get("dimension") == "account_group" {
			return p, mainInvalid("dimension", "账号×分组汇总请使用 usage/windowStats")
		}
		if v.Has("model_source") && v.Get("model_source") != "requested" {
			return p, fmt.Errorf("%w。账号性能按请求模型筛选；上游模型构成请使用 usage/models 的 upstream 视角。", errMainUnsupported)
		}
		v.Del("model_source")
		if v.Get("dimension") != "account" && (v.Has("account_ids") || v.Has("platform")) {
			return p, mainInvalid("dimension", "账号列表和平台筛选仅用于账号性能")
		}
		if v.Has("account_ids") && v.Has("account_id") {
			return p, mainInvalid("account_ids", "选择单账号或账号列表")
		}
		kind := "cache"
		if v.Get("dimension") == "account" && v.Get("include_performance") != "false" {
			kind = "performance"
			v.Set("include_performance", "1")
		} else if v.Get("include_performance") == "true" {
			return p, mainInvalid("include_performance", "性能统计只支持 account 维度")
		} else {
			v.Del("include_performance")
			if v.Has("platform") {
				return p, mainInvalid("platform", "平台筛选只用于账号性能")
			}
		}
		if v.Has("start_time") && kind == "cache" {
			if _, _, err := mainExactWindow(v, "minute", now); err != nil {
				return p, err
			}
		}
		if err := window(v, kind, "cache"); err != nil {
			return p, err
		}
		p.add("/usage/cache-hit-rate", "performance", v)
	case "usage/todayBatch":
		v, err := parse("account_ids user_ids api_key_ids "+mainUsageWindow, 0)
		if err != nil {
			return p, err
		}
		if !v.Has("account_ids") && !v.Has("user_ids") && !v.Has("api_key_ids") {
			return p, errors.New("请选择要查询的账号、用户或Key编号数组。")
		}
		explicit := v.Has("start_time") || v.Has("end_time") || v.Has("start_date") || v.Has("end_date")
		if explicit {
			if err := window(v, "minute", ""); err != nil {
				return p, err
			}
		} else {
			if v.Has("timezone") {
				return p, mainInvalid("timezone", "原生今日批量使用主站时区，或指定完整日期窗口")
			}
			p.Window = map[string]any{"kind": "source_today_and_lifetime"}
		}
		for _, batch := range []struct{ key, id, path, projection string }{
			{"account_ids", "account_id", "/accounts/today-stats/batch", "accountToday"},
			{"user_ids", "user_id", "/dashboard/users-usage", "userToday"},
			{"api_key_ids", "api_key_id", "/dashboard/api-keys-usage", "keyToday"},
		} {
			if !v.Has(batch.key) {
				continue
			}
			ids, _ := mainIDs(item.Filters[batch.key])
			if explicit {
				for _, id := range ids {
					part := mainSelected(v, mainUsageWindow)
					part.Set(batch.id, strconv.FormatInt(id, 10))
					p.add("/usage/stats", "usageStats", part)
				}
			} else {
				p.Calls = append(p.Calls, mainReadCall{Path: mainAdminPath + batch.path, IDs: ids, Projection: batch.projection})
			}
		}
	case "usage/details", "billing/evidence":
		v, err := parse(mainUsageFilters+" "+mainUsageWindow+" "+mainPageFilters+" request_id request_ids session_id exact_total sort_by sort_order", 1000)
		if err != nil {
			return p, err
		}
		if v.Has("sort_by") && !mainHas("id created_at model", v.Get("sort_by")) {
			return p, mainInvalid("sort_by", "选择主站支持的用量排序")
		}
		if v.Has("request_id") && item.Filters["request_ids"] != nil {
			return p, mainInvalid("request_ids", "选择单个或多个请求编号")
		}
		if err := window(v, "minute", "all_recorded"); err != nil {
			return p, err
		}
		if v.Has("session_id") && (!mainSessionID(v.Get("session_id")) || !v.Has("api_key_id") || !v.Has("start_time") && !v.Has("start_date")) {
			return p, mainInvalid("session_id", "填写业务会话编号、Key 数字编号及完整时段")
		}
		if item.Type == "billing" {
			p.Missing = append(p.Missing, "普通用量记录不提供独立余额/订阅交易实际扣款与退款证据。")
			if !v.Has("request_id") && item.Filters["request_ids"] == nil && ((!v.Has("user_id") && !v.Has("api_key_id")) || (!v.Has("start_time") && !v.Has("start_date"))) {
				return p, errors.New("请选择请求编号，或时间范围与用户/Key编号后读取账单证据。")
			}
		}
		if raw := item.Filters["request_ids"]; raw != nil {
			ids, _ := mainStrings(raw)
			for _, id := range ids {
				part := mainCopyValues(v)
				part.Set("request_id", id)
				p.add("/usage", "usageDetails", part)
				if item.Type == "billing" {
					assoc := mainSelected(part, "request_id "+mainIDFilters+" "+mainExactFilters)
					if !assoc.Has("start_time") {
						assoc.Set("time_range", "30d")
					}
					p.add("/ops/requests", "requests", assoc)
				}
			}
		} else {
			p.add("/usage", "usageDetails", v)
			if item.Type == "billing" && v.Has("request_id") {
				assoc := mainSelected(v, "request_id "+mainIDFilters+" "+mainExactFilters)
				if !assoc.Has("start_time") {
					assoc.Set("time_range", "30d")
				}
				p.add("/ops/requests", "requests", assoc)
			}
		}
	case "users/profile", "users/limits", "users/keys":
		keys := "user_id"
		if item.View == "profile" {
			keys += " include_balance include_deleted"
		}
		if item.View == "keys" {
			keys += " " + mainPageFilters + " sort_by sort_order q"
		}
		v, err := parse(keys, 1000)
		if err != nil {
			return p, err
		}
		if item.View == "keys" && v.Has("q") {
			if len(v) > 2 || len(v) == 2 && !v.Has("user_id") {
				return p, mainInvalid("q", "名称选择器仅支持搜索文字及用户编号")
			}
			p.Window = map[string]any{"kind": "current"}
			p.add("/usage/search-api-keys", "keyPicker", v)
			break
		}
		if err := mainRequired(v, "user_id"); err != nil {
			return p, err
		}
		base := "/users/" + v.Get("user_id")
		v.Del("user_id")
		p.Window = map[string]any{"kind": "current"}
		switch item.View {
		case "profile":
			projection := "user"
			if v.Get("include_balance") == "true" {
				projection = "userBalance"
			}
			p.add(base, projection, mainSelected(v, "include_deleted"))
		case "limits":
			p.add(base, "user", nil)
			p.add(base+"/rpm-status", "userRPM", nil)
			p.add(base+"/platform-quotas", "quotas", nil)
		case "keys":
			if v.Has("sort_by") && !mainHas("id created_at name status last_used_at expires_at group", v.Get("sort_by")) {
				return p, mainInvalid("sort_by", "选择支持的排序")
			}
			p.add(base+"/api-keys", "keys", v)
		}
	case "users/identity":
		v, err := parse("q user_id", 0)
		if err != nil {
			return p, err
		}
		p.Window = map[string]any{"kind": "current"}
		if v.Has("user_id") {
			if v.Has("q") {
				return p, mainInvalid("q", "选择数字ID或用户名/邮箱搜索")
			}
			p.add("/users/"+v.Get("user_id"), "user", nil)
		} else {
			if err := mainRequired(v, "q"); err != nil {
				return p, err
			}
			p.add("/usage/search-users", "userPicker", v)
		}

	case "catalog/groups", "catalog/accounts":
		idKey := "group_id"
		path, projection := "/groups", "catalogGroups"
		keys := "group_id platform status search is_exclusive sort_by sort_order " + mainPageFilters
		if item.View == "accounts" {
			idKey = "account_id"
			path, projection = "/accounts", "catalogAccounts"
			keys = "account_id group_id group platform status search type privacy_mode sort_by sort_order include_window_stats include_scheduler_score include_running include_upstream_errors include_avoidance include_video_pricing_comparison " + mainUsageWindow + " " + mainPageFilters
		}
		v, err := parse(keys, 1000)
		if err != nil {
			return p, err
		}
		p.Window = map[string]any{"kind": "current"}
		if v.Has(idKey) && len(v) == 1 {
			if item.View == "groups" {
				projection = "group"
			} else {
				projection = "account"
			}
			p.add(path+"/"+v.Get(idKey), projection, nil)
		} else {
			if item.View == "groups" && v.Has(idKey) {
				return p, mainInvalid(idKey, "直接编号详情不与列表筛选或分页混用")
			}
			if item.View == "groups" && v.Has("sort_by") && !mainHas("sort_order name platform billing_type subscription_type rate_multiplier is_exclusive status created_at id account_count", v.Get("sort_by")) {
				return p, mainInvalid("sort_by", "选择主站支持的分组排序")
			}
			if item.View == "accounts" {
				if err := planMainAccountList(&p, v, now); err != nil {
					return p, err
				}
			}
			p.add(path, projection, v)
		}
	case "catalog/targets", "catalog/supply", "catalog/models":
		keys := "group_id models model"
		if item.View == "models" {
			keys = "group_id platform"
		}
		v, err := parse(keys, 0)
		if err != nil {
			return p, err
		}
		if err := mainRequired(v, "group_id"); err != nil {
			return p, err
		}
		group := v.Get("group_id")
		p.Window = map[string]any{"kind": "current"}
		if item.View == "models" {
			p.add("/groups/"+group+"/model-allowlist-candidates", "candidates", mainSelected(v, "platform"))
		} else {
			p.TargetGroup = group
			if raw := item.Filters["models"]; raw != nil {
				p.TargetModels, _ = mainStrings(raw)
			}
			if v.Has("model") {
				if len(p.TargetModels) != 0 {
					return p, mainInvalid("models", "选择单个或多个模型")
				}
				p.TargetModels = []string{v.Get("model")}
			}
			if !validReadList(p.TargetModels, 0) {
				return p, mainInvalid("models", "填写有效的模型名")
			}
			if item.View == "supply" {
				if len(p.TargetModels) == 0 {
					return p, errors.New("请指定要查询当前配置供给的模型。")
				}
				p.TargetSupply = true
				p.add("/groups/"+group, "group", nil)
				p.Missing = append(p.Missing, "主站没有每模型实时调度供给数，当前已知配置及未知数不代表实际调度结果。")
			}
		}
	case "catalog/pricing":
		v, err := parse("model channel_id status search "+mainPageFilters, 1000)
		if err != nil {
			return p, err
		}
		p.Window = map[string]any{"kind": "current"}
		if v.Has("model") {
			p.add("/channels/model-pricing", "defaultPricing", mainSelected(v, "model"))
			v.Del("model")
		}
		if v.Has("channel_id") {
			if len(v) != 1 {
				return p, mainInvalid("channel_id", "直接编号详情不与列表筛选或分页混用")
			}
			p.add("/channels/"+v.Get("channel_id"), "channel", nil)
		} else if len(v) > 0 || len(p.Calls) == 0 {
			p.add("/channels", "channels", v)
		}
		p.Missing = append(p.Missing, "当前默认及配置价格不能确定历史单次请求的有效价格或个人优惠。")
	case "tasks/list", "tasks/detail", "billing/video":
		v, err := parse(mainTaskFilters, 200)
		if err != nil {
			return p, err
		}
		if item.View == "detail" {
			if err := mainRequired(v, "task_id"); err != nil {
				return p, err
			}
			if len(v) != 1 {
				return p, mainInvalid("task_id", "详情仅使用精确任务编号")
			}
		}
		if v.Has("task_id") && !mainValidTaskID(v.Get("task_id")) {
			return p, mainInvalid("task_id", "填写有效视频任务编号")
		}
		if v.Has("status") && !mainHas("processing confirmation completed failed", v.Get("status")) {
			return p, mainInvalid("status", "选择有效任务状态")
		}
		if v.Has("send_state") && v.Get("send_state") != "pending" {
			return p, mainInvalid("send_state", "选择 pending")
		}
		if err := window(v, "video", "all_recorded"); err != nil {
			return p, err
		}
		p.add("/video-tasks", "tasks", v)
	case "errors/records", "errors/members", "logs/error":
		if _, exists := item.Filters["error_id"]; exists && item.View == "records" {
			v, err := parse("error_id", 0)
			if err != nil {
				return p, err
			}
			p.Window = map[string]any{"kind": "record"}
			p.add("/ops/errors/"+v.Get("error_id"), "errorDetail", nil)
			break
		}
		keys := mainErrorFilters
		if item.View == "members" {
			keys += " representative_id"
			keys = strings.ReplaceAll(keys, " display", "")
			keys = strings.ReplaceAll(keys, " recovery_state", "")
		}
		v, err := parse(keys, 100)
		if err != nil {
			return p, err
		}
		if v.Has("sort_by") && !mainHas("created_at model status_code", v.Get("sort_by")) {
			return p, mainInvalid("sort_by", "选择主站支持的错误排序")
		}
		if err := window(v, "records", "records"); err != nil {
			return p, err
		}
		path := "/ops/error-records"
		if item.View == "members" {
			if err := mainRequired(v, "representative_id"); err != nil {
				return p, err
			}
			path += "/" + v.Get("representative_id") + "/members"
			v.Del("representative_id")
		}
		if v.Has("recovery_state") && !v.Has("timezone") {
			return p, mainInvalid("timezone", "故障恢复筛选需要明确时区")
		}
		if item.Type == "logs" {
			if v.Has("display") && v.Get("display") != "raw" {
				return p, mainInvalid("display", "日志只读取原始条目")
			}
			v.Set("display", "raw")
		}
		p.add(path, "errorRecords", v)
	case "errors/requests", "logs/request", "logs/timeline":
		keys := mainRequestFilters
		if item.View == "timeline" {
			keys = "request_id error_id user_id api_key_id account_id platform model " + mainOpsWindow + " " + mainPageFilters
		}
		v, err := parse(keys, 100)
		if err != nil {
			return p, err
		}
		if v.Has("min_duration_ms") && v.Has("max_duration_ms") {
			min, _ := strconv.Atoi(v.Get("min_duration_ms"))
			max, _ := strconv.Atoi(v.Get("max_duration_ms"))
			if min > max {
				return p, mainInvalid("max_duration_ms", "填写不小于最短耗时的值")
			}
		}
		if item.View == "timeline" && !v.Has("request_id") {
			return p, mainRequired(v, "request_id")
		}
		if err := window(v, "ops", "ops"); err != nil {
			return p, err
		}
		errorID := v.Get("error_id")
		v.Del("error_id")
		p.add("/ops/requests", "requests", v)
		if item.View == "timeline" {
			log := mainSelected(v, mainOpsWindow+" "+"platform model request_id user_id api_key_id account_id "+mainPageFilters)
			p.add("/ops/system-logs", "systemLogs", log)
			// The executor follows only final error IDs returned by this exact request query.
			p.TimelineErrorID = errorID
		}
	case "errors/upstream", "logs/upstream":
		// Exact final error ID links the same request's upstream records.
		if _, ok := item.Filters["error_id"]; ok {
			v, err := parse("error_id "+mainOpsWindow+" "+mainPageFilters+" platform error_source q sort_by sort_order", 500)
			if err != nil {
				return p, err
			}
			if v.Has("sort_by") && !mainHas("created_at model status_code", v.Get("sort_by")) {
				return p, mainInvalid("sort_by", "选择支持的错误排序")
			}
			if err := window(v, "ops", "associated"); err != nil {
				return p, err
			}
			path := "/ops/request-errors/" + v.Get("error_id") + "/upstream-errors"
			v.Del("error_id")
			p.add(path, "errorList", v)
		} else {
			v, err := parse("group_id account_id "+mainOpsWindow+" "+mainPageFilters+" platform error_source q resolved status_codes sort_by sort_order view", 500)
			if err != nil {
				return p, err
			}
			if v.Has("sort_by") && !mainHas("created_at model status_code", v.Get("sort_by")) {
				return p, mainInvalid("sort_by", "选择支持的错误排序")
			}
			if err := window(v, "ops", "ops"); err != nil {
				return p, err
			}
			p.add("/ops/upstream-errors", "errorList", v)
		}
	case "errors/detail", "logs/detail":
		v, err := parse("error_id", 0)
		if err != nil {
			return p, err
		}
		if err := mainRequired(v, "error_id"); err != nil {
			return p, err
		}
		p.Window = map[string]any{"kind": "record"}
		p.add("/ops/errors/"+v.Get("error_id"), "errorDetail", nil)
	case "logs/system":
		v, err := parse("user_id api_key_id account_id "+mainOpsWindow+" "+mainPageFilters+" host level component request_id client_request_id platform model q", 200)
		if err != nil {
			return p, err
		}
		if err := window(v, "ops", "ops"); err != nil {
			return p, err
		}
		p.add("/ops/system-logs", "systemLogs", v)
		p.Missing = append(p.Missing, "系统日志仅覆盖主站索引日志；未索引的容器日志、自由正文及附加诊断未读取。")
	default:
		return p, errors.New("不支持该查询类型或视图，请选择主站查询清单中的固定视图。")
	}
	return p, nil
}

func mainValidTaskID(id string) bool {
	if len(id) != 38 || !strings.HasPrefix(id, "video_") {
		return false
	}
	for _, c := range id[6:] {
		if !strings.ContainsRune("0123456789abcdef", c) {
			return false
		}
	}
	return true
}
