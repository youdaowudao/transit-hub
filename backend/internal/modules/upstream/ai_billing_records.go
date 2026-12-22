package upstream

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"transithub/backend/internal/shared/businesstime"
)

// MaskAIKey is exclusively for the explicitly designated Key display field
// of an authorized business response. It never searches or returns the raw Key.
func MaskAIKey(value any) string {
	key, ok := value.(string)
	if !ok || key == "" {
		return ""
	}
	const mask = "********"
	if !aiKeyDisplayPattern.MatchString(key) || strings.Contains(key, "*") {
		matches := aiMaskedKeyPattern.FindStringSubmatch(key)
		if len(matches) == 3 {
			if len(key) <= 8 || len(matches[1])+len(matches[2]) < 1 {
				return mask
			}
			return matches[1] + mask + matches[2]
		}
		return mask
	}
	if len(key) <= 8 {
		return mask
	}
	return key[:4] + mask + key[len(key)-4:]
}

var (
	aiKeyDisplayPattern = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)
	aiMaskedKeyPattern  = regexp.MustCompile(`^([A-Za-z0-9_.-]{0,4})\*+([A-Za-z0-9_.-]{0,4})$`)
	aiRequestIDPattern  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:-]{0,127}$`)
	aiBillNumberPattern = regexp.MustCompile(`^-?(?:0|[1-9][0-9]*)(?:\.[0-9]+)?(?:[eE][+-]?[0-9]+)?$`)
)

func SafeAIBillingRequestID(value string) bool {
	return aiRequestIDPattern.MatchString(value) && !aiCredentialShape.MatchString(value)
}

type AIBillingRecordQuery struct {
	AIBillingSummaryQuery
	Mode, Kind, ModelContains              string
	RequestID, UpstreamRequestID, RecordID string
	StatusCode                             *int
	ErrorCategory                          string
	Page, PageSize, MaxPages               int
	PreferNative                           bool
	ReservePage                            func(int) bool
}

type AIBillingPagination struct {
	Page        int  `json:"page"`
	PageSize    int  `json:"pageSize"`
	HasMore     bool `json:"hasMore"`
	NextPage    *int `json:"nextPage"`
	SourceTotal *int `json:"sourceTotal,omitempty"`
	PagesRead   int  `json:"pagesRead,omitempty"`
	Scanned     int  `json:"scanned,omitempty"`
	Complete    bool `json:"complete"`
}

type AIBillingRecords struct {
	AIBillingSummary
	Records    []map[string]any     `json:"records"`
	Pagination *AIBillingPagination `json:"pagination,omitempty"`
}

type billingRecordPlan struct {
	path       string
	params     url.Values
	query      AIBillingRecordQuery
	window     AIQueryWindow
	newAPI     bool
	detail     bool
	localKey   bool
	localGroup bool
	localModel bool
	localTime  bool
	localID    bool
}

func billingInteger(value any) (int64, bool) {
	switch v := value.(type) {
	case json.Number:
		n, err := v.Int64()
		return n, err == nil
	case string:
		n, err := strconv.ParseInt(v, 10, 64)
		return n, err == nil && strconv.FormatInt(n, 10) == v
	case float64:
		if math.Trunc(v) == v && math.Abs(v) <= float64(maxNewAPILogQuota) {
			return int64(v), true
		}
	}
	return 0, false
}

func billingPositiveID(value any) string {
	if n, ok := billingInteger(value); ok && n > 0 {
		return strconv.FormatInt(n, 10)
	}
	return ""
}

func billingRecordPathAllowed(platform Platform, path string) bool {
	if platform == PlatformNewAPI {
		return path == "/api/log/self"
	}
	if platform != PlatformSub2API {
		return false
	}
	for _, base := range []string{"/api/v1/usage/errors", "/api/v1/usage"} {
		if path == base {
			return true
		}
		if id, ok := strings.CutPrefix(path, base+"/"); ok && billingPositiveID(id) != "" {
			return true
		}
	}
	return false
}

func planBillingRecords(site *Site, q AIBillingRecordQuery, now time.Time) (billingRecordPlan, error) {
	p := billingRecordPlan{query: q, params: url.Values{}, window: q.Window, newAPI: site.Platform == PlatformNewAPI}
	unsupported := func(reason string) (billingRecordPlan, error) { return p, errors.New(reason) }
	if !slices.Contains([]string{"consumption", "error", "refund"}, q.Kind) ||
		!slices.Contains([]string{"records", "record", "request", "summary"}, q.Mode) {
		return unsupported("请选择有效的账单查询类别")
	}
	for _, id := range []string{q.RequestID, q.UpstreamRequestID} {
		if id != "" && !SafeAIBillingRequestID(id) {
			return unsupported("请使用站方账单中的安全请求业务编号")
		}
	}
	if q.RecordID != "" && billingPositiveID(q.RecordID) == "" {
		return unsupported("请选择站方稳定的数字记录编号")
	}
	if q.Mode == "record" && q.RecordID == "" && q.RequestID == "" && q.UpstreamRequestID == "" ||
		q.Mode == "request" && q.RequestID == "" && q.UpstreamRequestID == "" ||
		q.Mode != "record" && q.RecordID != "" {
		return unsupported("请为单笔或请求号查询指定对应的业务编号")
	}
	for _, label := range []string{q.Group, q.GroupID, q.GroupName, q.Model, q.ModelContains} {
		if label != "" && (!SafeAIBusinessLabel(label) || strings.Contains(label, "%")) {
			return unsupported("请使用安全、明确的分组和模型名称")
		}
	}
	if q.KeyID != "" && billingPositiveID(q.KeyID) == "" ||
		q.KeyName != "" && !SafeAIKeyBusinessName(q.KeyName, q.BindingID) {
		return unsupported("请使用安全的 Key 业务编号或名称")
	}
	if q.Model != "" && q.ModelContains != "" {
		return unsupported("请只指定精确模型或模型包含条件之一")
	}
	if q.StatusCode != nil && (*q.StatusCode < 0 || *q.StatusCode > 599) {
		return unsupported("状态码超出站方支持范围")
	}
	if q.Stream != nil && q.RequestType != "" {
		return unsupported("流式与请求类型筛选请选择其一")
	}

	// A binding may constrain both forms of group identity. The upstream's
	// native group identifier is separate from the main-site group.
	group := q.Group
	if p.newAPI {
		if q.GroupID != "" && q.GroupID != q.GroupName && q.GroupID != q.BindingGroupID {
			return unsupported("NewAPI 请选择站内实际分组名称")
		}
		if group == "" {
			group = q.GroupName
		} else if q.GroupName != "" && group != q.GroupName {
			return unsupported("指定分组条件不一致")
		}
		if q.BindingGroupID != "" && q.BindingGroupName == "" {
			return unsupported("所选账号缺少 NewAPI 分组名称，请核对绑定")
		}
		if q.BindingGroupName != "" {
			if group != "" && group != q.BindingGroupName {
				return unsupported("指定分组与所选账号绑定不一致")
			}
			group = q.BindingGroupName
		}
	} else {
		if q.GroupID != "" && group != "" && group != q.GroupID {
			return unsupported("指定分组编号不一致")
		}
		if q.GroupID != "" {
			group = q.GroupID
		}
		if q.BindingGroupID != "" {
			if group != "" && group != q.BindingGroupID {
				return unsupported("指定分组与所选账号绑定不一致")
			}
			group = q.BindingGroupID
		}
		if group != "" && billingPositiveID(group) == "" {
			return unsupported("Sub2API 请使用数字分组编号")
		}
		if q.GroupName != "" && q.BindingGroupName != "" && q.GroupName != q.BindingGroupName {
			return unsupported("指定分组名称与所选账号绑定不一致")
		}
		if q.GroupName == "" && (q.Kind == "error" || q.BindingGroupID == "") {
			q.GroupName = q.BindingGroupName
		}
	}
	q.Group = group
	if q.Group != "" && !SafeAIBusinessLabel(q.Group) || q.GroupName != "" && !SafeAIBusinessLabel(q.GroupName) {
		return unsupported("已登记分组不能确认为安全业务名称，请核对本站绑定")
	}
	p.query = q

	if p.newAPI {
		if q.RecordID != "" {
			return unsupported("NewAPI 普通用户账单显示序号不是稳定记录编号，请按该笔请求号及类别查询")
		}
		if q.StatusCode != nil || q.ErrorCategory != "" || q.RequestType != "" || q.BillingType != nil || q.BillingMode != "" {
			return unsupported("NewAPI 当前普通账单接口不提供这些结构化筛选")
		}
		p.path = "/api/log/self"
		p.params.Set("type", map[string]string{"consumption": "2", "error": "5", "refund": "6"}[q.Kind])
		for key, value := range map[string]string{"group": group, "model_name": q.Model, "token_name": q.KeyName,
			"request_id": q.RequestID, "upstream_request_id": q.UpstreamRequestID} {
			if value != "" {
				p.params.Set(key, value)
			}
		}
		p.localKey, p.localModel = q.KeyID != "", q.ModelContains != ""
		if !q.Window.From.IsZero() {
			if p.window.To.After(now) {
				p.window.To = now.Truncate(time.Second).UTC()
			}
			if !p.window.From.Before(p.window.To) {
				return unsupported("该时间范围没有完整查询秒")
			}
			p.params.Set("start_timestamp", strconv.FormatInt(p.window.From.Unix(), 10))
			p.params.Set("end_timestamp", strconv.FormatInt(p.window.To.Unix()-1, 10))
		}
		return p, nil
	}

	if site.Platform != PlatformSub2API || q.Kind == "refund" {
		return unsupported("本站没有已确认的普通用户退款账单接口")
	}
	if q.UpstreamRequestID != "" || q.Kind == "error" && q.RequestID != "" {
		return unsupported("本站普通用户的所选记录不提供该请求编号，请使用站方可见的记录编号")
	}
	if q.RequestID != "" && q.Window.From.IsZero() {
		return unsupported("Sub2API 请求号搜索需要明确日期或时间范围")
	}
	p.path = "/api/v1/usage"
	if q.Kind == "error" {
		p.path += "/errors"
		if q.Stream != nil || q.RequestType != "" || q.BillingType != nil || q.BillingMode != "" {
			return unsupported("本站普通错误列表不提供这些计费或请求类型筛选")
		}
		if group != "" && q.GroupName == "" {
			return unsupported("本站错误记录不提供数字分组筛选，请指定可核对的站内分组名称")
		}
		p.localGroup = q.GroupName != ""
		if q.ModelContains != "" {
			p.params.Set("model", q.ModelContains)
		}
		if q.Model != "" {
			p.params.Set("model", q.Model)
		}
		p.localModel = q.Model != ""
		if q.StatusCode != nil {
			p.params.Set("status_code", strconv.Itoa(*q.StatusCode))
		}
		if q.ErrorCategory != "" {
			if !slices.Contains([]string{"auth", "service_unavailable", "upstream", "internal", "rate_limit", "quota", "invalid_request", "cyber", "other"}, q.ErrorCategory) {
				return unsupported("本站错误类别无效")
			}
			if q.ErrorCategory != "other" {
				p.params.Set("category", q.ErrorCategory)
			}
		}
	} else {
		if q.StatusCode != nil || q.ErrorCategory != "" {
			return unsupported("本站消费记录不提供 HTTP 状态或错误类别筛选")
		}
		for key, value := range map[string]string{"group_id": group, "model": q.Model, "request_type": q.RequestType, "billing_mode": q.BillingMode} {
			if value != "" {
				p.params.Set(key, value)
			}
		}
		if q.RequestType != "" && !slices.Contains([]string{"unknown", "sync", "stream", "ws_v2", "cyber", "live"}, q.RequestType) ||
			q.BillingMode != "" && !slices.Contains([]string{"token", "image", "per_request", "video"}, q.BillingMode) ||
			q.BillingType != nil && *q.BillingType != 0 && *q.BillingType != 1 {
			return unsupported("本站请求或计费类型筛选无效")
		}
		if q.Stream != nil {
			p.params.Set("stream", strconv.FormatBool(*q.Stream))
		}
		if q.BillingType != nil {
			p.params.Set("billing_type", strconv.Itoa(*q.BillingType))
		}
		p.localModel = q.ModelContains != ""
		p.localGroup = q.GroupName != ""
	}
	if q.KeyID != "" {
		p.params.Set("api_key_id", q.KeyID)
	}
	p.localID = q.RequestID != ""
	if !q.Window.From.IsZero() {
		start, end := businesstime.DateAt(q.Window.From), businesstime.DateAt(q.Window.To.Add(-time.Nanosecond))
		p.params.Set("start_date", start)
		p.params.Set("end_date", end)
		p.params.Set("timezone", businesstime.Timezone)
		p.localTime = q.Window.StartDate == ""
	}
	if q.RecordID != "" {
		if q.Page > 1 || q.MaxPages > 1 {
			return unsupported("稳定记录编号只需要一次单笔查询，无需指定后续页")
		}
		p.path += "/" + q.RecordID
		p.detail = true
		p.params = url.Values{}
	}
	return p, nil
}

// Project only defined, typed business fields. The native number representation
// is retained so record IDs and quota amounts do not round through float64.
func billingRecordFields(row map[string]any, out map[string]any, integers, numbers, labels, bools string) {
	for _, key := range strings.Fields(integers) {
		if n, ok := billingInteger(row[key]); ok && (n >= 0 || key == "quota" || key == "subscription_post_delta") {
			out[key] = json.Number(strconv.FormatInt(n, 10))
		}
	}
	for _, key := range strings.Fields(numbers) {
		var n json.Number
		switch value := row[key].(type) {
		case json.Number:
			n = value
		case string:
			n = json.Number(value)
		case float64:
			n = json.Number(strconv.FormatFloat(value, 'g', -1, 64))
		}
		if len(n.String()) <= 100 && aiBillNumberPattern.MatchString(n.String()) && readNumber(n) != nil {
			out[key] = n
		}
	}
	for _, key := range strings.Fields(labels) {
		if value, ok := row[key].(string); ok && SafeAIBusinessLabel(value) {
			out[key] = value
		}
	}
	for _, key := range strings.Fields(bools) {
		if value, ok := row[key].(bool); ok {
			out[key] = value
		}
	}
}

func projectBillingRecord(row map[string]any, newAPI bool, bindingID string) (map[string]any, time.Time) {
	out := map[string]any{}
	if newAPI {
		billingRecordFields(row, out, "type token_id quota prompt_tokens completion_tokens use_time", "", "model_name group", "is_stream")
		if id := billingPositiveID(row["id"]); id != "" {
			out["display_id"] = id
		}
		if name, ok := row["token_name"].(string); ok && SafeAIKeyBusinessName(name, bindingID) {
			out["token_name"] = name
		}
		// Other is a normal billing extension, but only explicitly typed
		// monetary and usage fields leave the backend.
		var other map[string]any
		switch v := row["other"].(type) {
		case string:
			if len(v) <= 64<<10 {
				dec := json.NewDecoder(strings.NewReader(v))
				dec.UseNumber()
				var tail any
				if dec.Decode(&other) != nil || dec.Decode(&tail) != io.EOF {
					other = nil
				}
			}
		case map[string]any:
			other = v
		}
		task := suanliaiTaskID(row["task_id"])
		if task == "" {
			task = suanliaiTaskID(other["task_id"])
		}
		if SafeAIBillingRequestID(task) {
			out["task_id"] = task
		}
		billingRecordFields(other, out, "cache_tokens cache_creation_tokens cache_creation_tokens_5m cache_creation_tokens_1h cache_creation_tokens_12h image_count image_output image_cache_tokens audio_input_token_count audio_input audio_output text_input text_output subscription_id subscription_plan_id subscription_pre_consumed subscription_post_delta subscription_total subscription_used subscription_remain subscription_consumed wallet_quota_deducted",
			"model_ratio group_ratio user_group_ratio completion_ratio cache_ratio cache_creation_ratio cache_creation_ratio_5m cache_creation_ratio_1h cache_creation_ratio_12h model_price fixed_price image_ratio audio_ratio audio_completion_ratio audio_input_price", "reasoning_effort matched_tier billing_unit", "")
		for key, options := range map[string][]string{
			"billing_source": {"wallet", "subscription"}, "billing_mode": {"ratio", "tiered_expr", "token", "per_request"},
			"usage_semantic": {"openai", "anthropic", "claude"},
		} {
			if value, ok := other[key].(string); ok && slices.Contains(options, value) {
				out[key] = value
			}
		}
		if stream, ok := other["stream_status"].(map[string]any); ok {
			safe := map[string]any{}
			for key, choices := range map[string][]string{
				"status": {"ok", "error"}, "end_reason": {"done", "timeout", "client_gone", "scanner_error", "handler_stop", "eof", "panic", "ping_fail"},
				"response_status": {"completed", "failed", "incomplete", "cancelled"},
			} {
				if v, ok := stream[key].(string); ok && slices.Contains(choices, v) {
					safe[key] = v
				}
			}
			if len(safe) > 0 {
				out["stream_status"] = safe
			}
		}
	} else {
		billingRecordFields(row, out, "api_key_id group_id account_id subscription_id user_id input_tokens output_tokens cache_creation_tokens cache_read_tokens cache_creation_5m_tokens cache_creation_1h_tokens cache_creation_30m_tokens cache_creation_12h_tokens billing_type duration_ms first_token_ms image_count image_input_tokens image_output_tokens status_code upstream_status_code",
			"input_cost output_cost cache_creation_cost cache_read_cost total_cost actual_cost rate_multiplier image_input_cost image_output_cost",
			"model response_model group_name image_size image_input_size image_output_size image_size_source media_type service_tier reasoning_effort", "stream openai_ws_mode key_deleted long_context_billing_applied native_compaction_v2 cache_ttl_overridden")
		if name, ok := row["key_name"].(string); ok && SafeAIKeyBusinessName(name, bindingID) {
			out["key_name"] = name
		}
		if id := billingPositiveID(row["id"]); id != "" {
			out["record_id"] = id
		}
		if key, ok := row["api_key"].(map[string]any); ok {
			safe := map[string]any{}
			billingRecordFields(key, safe, "id", "", "", "")
			if name, ok := key["name"].(string); ok && SafeAIKeyBusinessName(name, bindingID) {
				safe["name"] = name
			}
			if masked := MaskAIKey(key["key"]); masked != "" {
				safe["masked_key"] = masked
			}
			if len(safe) > 0 {
				out["api_key"] = safe
			}
			if out["api_key_id"] == nil && safe["id"] != nil {
				out["api_key_id"] = safe["id"]
			}
		}
		if group, ok := row["group"].(map[string]any); ok {
			if out["group_id"] == nil {
				billingRecordFields(map[string]any{"group_id": group["id"]}, out, "group_id", "", "", "")
			}
			if name, ok := group["name"].(string); ok && SafeAIBusinessLabel(name) {
				out["group_name"] = name
			}
		}
		for key, choices := range map[string][]string{
			"category":     {"auth", "service_unavailable", "upstream", "internal", "rate_limit", "quota", "invalid_request", "cyber", "other"},
			"request_type": {"unknown", "sync", "stream", "ws_v2", "cyber", "live"},
			"billing_mode": {"token", "image", "per_request", "video"},
			"platform":     {"openai", "anthropic", "gemini", "grok", "antigravity", "deepseek"},
		} {
			if value, ok := row[key].(string); ok && slices.Contains(choices, value) {
				out[key] = value
			}
		}
	}
	if !newAPI {
		if text, ok := row["message"].(string); ok {
			if safe := SafeAIDiagnosticText(text); safe != "" {
				out["message"] = safe
			}
		}
		for _, key := range []string{"inbound_endpoint", "upstream_endpoint"} {
			if path, ok := row[key].(string); ok {
				if safe := safeBillingEndpoint(path); safe != "" {
					out[key] = safe
				}
			}
		}
		if values, ok := row["image_size_breakdown"].(map[string]any); ok {
			projected := map[string]int64{}
			for _, size := range []string{"1k", "2k", "4k", "8k", "1K", "2K", "4K", "8K"} {
				if n, ok := billingInteger(values[size]); ok && n >= 0 {
					projected[size] = n
				}
			}
			if len(projected) > 0 {
				out["image_size_breakdown"] = projected
			}
		}
	} else if text, ok := row["content"].(string); ok {
		if safe := SafeAIDiagnosticText(text); safe != "" {
			out["message"] = safe
		}
	}
	// Unknown source-controlled field names are never copied.
	known := strings.Fields("id record_id display_id api_key_id api_key group_id group account_id user_id model model_name response_model key_name token_name token_id type quota prompt_tokens completion_tokens use_time is_stream other content username request_id upstream_request_id created_at message error_body inbound_endpoint upstream_endpoint ip_address client_ip user_agent session_id user subscription account image_size_breakdown")
	for key := range out {
		known = append(known, key)
	}
	count := 0
	for key := range row {
		if !slices.Contains(known, key) {
			count++
		}
	}
	if count > 0 {
		out["unclassified_count"] = count
	}
	for _, key := range []string{"request_id", "upstream_request_id"} {
		if value, ok := row[key].(string); ok && SafeAIBillingRequestID(value) {
			out[key] = value
		}
	}
	var at time.Time
	if newAPI {
		if seconds, ok := billingInteger(row["created_at"]); ok && seconds > 0 && seconds <= 253402300799 {
			at = time.Unix(seconds, 0).UTC()
		}
	} else if value, ok := row["created_at"].(string); ok {
		at, _ = time.Parse(time.RFC3339Nano, value)
	}
	if !at.IsZero() {
		out["created_at"] = at.UTC().Format(time.RFC3339Nano)
	}
	return out, at
}

// Native-filter inconsistencies make the page coverage uncertain; a local
// filter can legitimately discard records returned from a wider native range.
func (p billingRecordPlan) matches(row map[string]any, at time.Time) (match, verified bool) {
	q := p.query
	if at.IsZero() || !p.newAPI && billingPositiveID(row["record_id"]) == "" {
		return false, false
	}
	if !p.window.From.IsZero() && (at.Before(p.window.From) || !at.Before(p.window.To)) {
		day := businesstime.DateAt(at)
		return false, p.detail || p.localTime && day >= p.params.Get("start_date") && day <= p.params.Get("end_date")
	}
	if p.detail && row["record_id"] != q.RecordID {
		return false, false
	}
	if p.newAPI {
		kind, _ := billingInteger(row["type"])
		if strconv.FormatInt(kind, 10) != p.params.Get("type") {
			return false, false
		}
	}
	modelField, groupField, keyField, nameField := "model", "group_id", "api_key_id", "key_name"
	streamField := "stream"
	if p.newAPI {
		modelField, groupField, keyField, nameField, streamField = "model_name", "group", "token_id", "token_name", "is_stream"
	}
	if q.Model != "" && row[modelField] != q.Model {
		return false, (p.detail || p.localModel) && row[modelField] != nil
	}
	if q.ModelContains != "" {
		value, ok := row[modelField].(string)
		if !ok || !strings.Contains(strings.ToLower(value), strings.ToLower(q.ModelContains)) {
			return false, ok && (p.detail || p.localModel)
		}
	}
	if q.Group != "" && !(q.Kind == "error" && !p.newAPI) {
		actual := row[groupField]
		if !p.newAPI {
			actual = billingPositiveID(actual)
		}
		if actual != q.Group {
			return false, p.detail && actual != nil && actual != ""
		}
	}
	if p.localGroup && row["group_name"] != q.GroupName {
		return false, row["group_name"] != nil
	}
	if q.KeyID != "" {
		actual := billingPositiveID(row[keyField])
		if actual == "" && q.Kind == "error" && !p.newAPI && !p.detail {
			// Native error list filters by Key ID, but its user DTO omits it.
			// The result explicitly states that row-level identity is unavailable.
		} else if actual != q.KeyID {
			return false, actual != "" && (p.detail || p.localKey)
		}
	}
	if q.KeyName != "" {
		actual := row[nameField]
		if key, ok := row["api_key"].(map[string]any); ok && actual == nil {
			actual = key["name"]
		}
		if actual != q.KeyName {
			return false, actual != nil && !p.newAPI
		}
	}
	if q.RequestID != "" {
		actual := row["request_id"]
		if actual != q.RequestID && !(p.localID && !strings.HasPrefix(q.RequestID, "client:") && actual == "client:"+q.RequestID) {
			return false, actual != nil && p.localID
		}
	}
	if q.UpstreamRequestID != "" && row["upstream_request_id"] != q.UpstreamRequestID {
		return false, false
	}
	if q.StatusCode != nil {
		actual, ok := billingInteger(row["status_code"])
		if !ok || actual != int64(*q.StatusCode) {
			return false, p.detail && ok
		}
	}
	if q.ErrorCategory != "" && row["category"] != q.ErrorCategory {
		return false, (p.detail || q.ErrorCategory == "other") && row["category"] != nil
	}
	if q.Stream != nil && row[streamField] != *q.Stream {
		return false, (p.detail || p.newAPI) && row[streamField] != nil
	}
	if q.RequestType != "" && row["request_type"] != q.RequestType ||
		q.BillingMode != "" && row["billing_mode"] != q.BillingMode {
		return false, false
	}
	if q.BillingType != nil {
		actual, ok := billingInteger(row["billing_type"])
		if !ok || actual != int64(*q.BillingType) {
			return false, false
		}
	}
	return true, true
}

func billingPageTotal(data map[string]any, key string) *int {
	n, ok := billingInteger(data[key])
	if !ok || n < 0 || n > int64(math.MaxInt) {
		return nil
	}
	value := int(n)
	return &value
}

type billingRecordState struct {
	ctx                    context.Context
	query                  AIBillingRecordQuery
	plan                   billingRecordPlan
	result                 *AIBillingRecords
	seenPages, seenRecords map[string]bool
	uncertain              bool
	outputSize             int
}

func (s *Service) prepareBillingRecordState(ctx context.Context, site *Site, q AIBillingRecordQuery, allowed func(context.Context) bool, slots *AIReadSlots, result *AIBillingRecords) *billingRecordState {
	if site.Platform == PlatformSub2API && q.KeyID == "" && q.KeyName != "" {
		key, _, at, err := s.resolveBillingKey(ctx, site, q.AIBillingSummaryQuery)
		if err != nil {
			billingFailure(&result.AIBillingSummary, "not_mapped", err.Error(), false)
			return nil
		}
		q.KeyID, result.KeyIdentityAt = key, at
	}
	now := time.Now().UTC()
	if !q.AsOf.IsZero() && q.AsOf.Before(now) {
		now = q.AsOf
	}
	plan, err := planBillingRecords(site, q, now)
	if err != nil {
		billingFailure(&result.AIBillingSummary, "not_supported", err.Error(), false)
		return nil
	}
	ctx, err = withAIBillingRead(ctx, site, allowed, slots, plan.path)
	if err != nil {
		billingFailure(&result.AIBillingSummary, "not_supported", err.Error(), false)
		return nil
	}
	result.Source, result.SourcePath = "own_upstream_usage", plan.path
	result.Filters = map[string]string{}
	for key := range plan.params {
		result.Filters[key] = plan.params.Get(key)
	}
	if plan.localKey {
		result.Filters["token_id"] = q.KeyID
	}
	if plan.localID {
		result.Filters["request_id"] = q.RequestID
	}
	for key, value := range map[string]string{"record_id": q.RecordID, "model_contains": q.ModelContains, "group_name": plan.query.GroupName} {
		if value != "" {
			result.Filters[key] = value
		}
	}
	if q.Stream != nil && plan.newAPI {
		result.Filters["is_stream"] = strconv.FormatBool(*q.Stream)
	}
	if !plan.window.From.IsZero() {
		result.Window = &plan.window
		if !plan.newAPI && plan.window.To.After(now) {
			result.WindowNote = "所选日期包含尚未结束的业务日，账单仅反映站方查询时已有记录"
		}
	} else {
		result.WindowNote = "未指定时间，按站方默认可查范围读取"
	}
	if !plan.newAPI && q.Kind == "error" && q.KeyID != "" {
		result.KeyIdentityNote = "按站方原生 Key 编号筛选；普通错误列表未提供逐行 Key 编号"
	} else if plan.newAPI && q.KeyID == "" && q.KeyName != "" {
		result.KeyIdentityNote = "按站方账单中的 Key 名称筛选，历史同名或更名应使用明确数字 Key 编号核对"
	}
	if q.Page == 0 {
		q.Page = 1
	}
	if q.PageSize == 0 {
		q.PageSize = 50
	}
	if q.MaxPages == 0 {
		q.MaxPages = 1
		if q.Mode == "request" || q.Mode == "record" {
			q.MaxPages = 2
		}
	}
	if q.Page < 1 || q.Page > 1000000 || q.PageSize < 1 || q.PageSize > 100 || q.MaxPages < 1 || q.MaxPages > 1000001-q.Page {
		billingFailure(&result.AIBillingSummary, "not_supported", "页码及读取页数须为正整数，单页最多100条", false)
		return nil
	}
	pages := &AIBillingPagination{Page: q.Page, PageSize: q.PageSize}
	result.Pagination = pages
	result.Status = "ok"
	result.Records = []map[string]any{}

	return &billingRecordState{ctx: ctx, query: q, plan: plan, result: result, seenPages: map[string]bool{}, seenRecords: map[string]bool{}}
}

func (state *billingRecordState) applyPage(page int, raw map[string]any, readErr error) bool {
	result, q, plan := state.result, state.query, state.plan
	pages := result.Pagination
	if readErr != nil {
		billingNetworkFailure(&result.AIBillingSummary, readErr)
		if pages.PagesRead > 0 {
			result.Status = "partial"
		}
		if !plan.detail {
			pages.HasMore, pages.NextPage = true, &page
		}
		return false
	}
	at := time.Now().UTC()
	result.ObservedAt, result.HTTPStatus = &at, 200
	data, ok := raw["data"].(map[string]any)
	code, codeOK := billingInteger(raw["code"])
	if !ok || plan.newAPI && raw["success"] != true || !plan.newAPI && (!codeOK || code != 0) {
		billingFailure(&result.AIBillingSummary, "partial", "站方未返回可确认的账单数据", true)
		return false
	}
	rows, valid := data["items"].([]any)
	if plan.detail {
		rows, valid = []any{data}, true
	}
	if !valid || !plan.detail && len(rows) > q.PageSize {
		billingFailure(&result.AIBillingSummary, "partial", "站方账单列表形态或分页大小不一致", true)
		return false
	}
	var matches []map[string]any
	var identities [][]any
	for _, rawRow := range rows {
		row, _ := rawRow.(map[string]any)
		projected, created := projectBillingRecord(row, plan.newAPI, q.BindingID)
		identities = append(identities, []any{projected["record_id"], projected["display_id"], projected["request_id"], projected["created_at"], projected["type"], projected["quota"], projected["token_id"], projected["actual_cost"]})
		if id, ok := projected["record_id"].(string); ok {
			if state.seenRecords[id] {
				state.uncertain = true
				continue
			}
			state.seenRecords[id] = true
		}
		match, verified := plan.matches(projected, created)
		if !verified {
			state.uncertain = true
		}
		if match {
			matches = append(matches, projected)
		}
	}
	// Detect a repeated source page from independent business identifiers.
	// Never fingerprint a Key or its masked display value.
	identity, _ := json.Marshal(identities)
	if len(rows) > 0 && state.seenPages[string(identity)] {
		billingFailure(&result.AIBillingSummary, "partial", "站方重复返回已读取的账单页，请缩小查询范围后重试", true)
		return false
	}
	state.seenPages[string(identity)] = true
	encoded, _ := json.Marshal(matches)
	if state.outputSize+len(encoded) > 8<<20 || q.ReservePage != nil && !q.ReservePage(len(encoded)) {
		billingFailure(&result.AIBillingSummary, "partial", "本次账单结果达到读取大小限制，请从下一页继续", true)
		pages.HasMore, pages.NextPage = true, &page
		return false
	}
	state.outputSize += len(encoded)
	pages.PagesRead++
	pages.Scanned += len(rows)
	result.Records = append(result.Records, matches...)
	if plan.detail {
		pages.Complete = !state.uncertain
		return false
	}
	total := billingPageTotal(data, "total")
	if pages.SourceTotal != nil && total != nil && *pages.SourceTotal != *total {
		state.uncertain = true
	}
	pages.SourceTotal = total
	if returnedPage := billingPageTotal(data, "page"); returnedPage != nil && *returnedPage != page {
		state.uncertain = true
	}
	if returnedSize := billingPageTotal(data, "page_size"); returnedSize != nil && *returnedSize != q.PageSize {
		state.uncertain = true
	}
	capped := plan.newAPI && total != nil && *total >= newAPICostLogMaxRows
	pages.HasMore = len(rows) == q.PageSize
	if total != nil && !capped {
		offset := (page - 1) * q.PageSize
		expected := min(q.PageSize, max(0, *total-offset))
		if len(rows) != expected {
			state.uncertain = true
		}
		pages.HasMore = offset+len(rows) < *total
	} else {
		state.uncertain = true
	}
	if pages.HasMore {
		next := page + 1
		pages.NextPage = &next
	} else {
		pages.NextPage = nil
		pages.Complete = q.Page == 1 && !state.uncertain
		return false
	}
	if len(rows) == 0 {
		state.uncertain = true
		return false
	}
	return true
}

func (s *Service) finishBillingRecordState(user, workspace string, site *Site, state *billingRecordState, allowed func(context.Context) bool) {
	ctx, result, q, plan := state.ctx, state.result, state.query, state.plan
	pages := result.Pagination
	if result.Status == "ok" {
		if plan.newAPI && plan.window.From.IsZero() && len(result.Records) == 0 && q.Mode != "records" {
			pages.Complete = false
			state.uncertain = true
			result.WindowNote = "站方默认时间范围内未匹配，请指定账单发生时间继续核查"
		}
		switch {
		case state.uncertain:
			billingFailure(&result.AIBillingSummary, "partial", "站方筛选、账单总数或分页范围未能完整确认；请按返回范围继续或缩小条件", true)
		case (q.Mode != "records" || len(result.Records) == 0) && !pages.Complete:
			if pages.HasMore {
				billingFailure(&result.AIBillingSummary, "partial", "本次仅覆盖部分账单范围，可按下一页继续查询", true)
			} else {
				billingFailure(&result.AIBillingSummary, "partial", "已读取至当前范围末页，本次金额及记录须结合之前读取的页面核对", false)
			}
		case len(result.Records) == 0 && pages.Complete:
			billingFailure(&result.AIBillingSummary, "no_data", "已读取范围内没有匹配账单", false)
		}
	}
	if (q.Mode == "request" || q.Mode == "record") && len(result.Records) > 1 {
		result.FilterNote = "指定请求号匹配多笔站方记录，请逐笔核对；不能认定为唯一账单"
		if q.Mode == "record" && result.Status == "ok" {
			billingFailure(&result.AIBillingSummary, "partial", "该请求号对应多笔账单，请选择明确的记录", false)
		}
	}
	if len(result.Records) > 0 {
		basis := AIBillingAmountBasis{RawUnit: "station_USD"}
		if plan.newAPI {
			basis = s.billingQuotaBasis(ctx, site, 0)
			basis.StationAmount, basis.DisplayAmount = nil, nil
			basis.ConversionNote = "按查询时额度单位与当前充值倍率换算；历史单位及倍率未核实"
		}
		if site.RechargeRate > 0 && isFinite(site.RechargeRate) {
			rate := site.RechargeRate
			basis.CurrentRechargeRate = &rate
		}
		result.AmountBasis = &basis
	}
	checkCtx := ctx
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		var cancel context.CancelFunc
		checkCtx, cancel = context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer cancel()
	}
	if pages.PagesRead > 0 && (!allowed(checkCtx) || !s.billingSiteUnchanged(checkCtx, user, workspace, site)) {
		result.Records, result.AmountBasis, result.Pagination = nil, nil, nil
		billingFailure(&result.AIBillingSummary, "partial", "查询期间本站登录、配置或读取许可发生变化，结果未采用，请重新查询", true)
	}
}

// ReadAIBillingRecords uses the same page planner as the multi-target entry.
func (s *Service) ReadAIBillingRecords(ctx context.Context, user, workspace string, q AIBillingRecordQuery, allowed func(context.Context) bool, slots *AIReadSlots) AIBillingRecords {
	return s.ReadAIBillingRecordsBatch(ctx, user, workspace, q.SiteID, []AIBillingRecordQuery{q}, allowed, slots)[0]
}

type billingPageGroup struct {
	path   string
	params url.Values
	states []*billingRecordState
}
type billingSummaryTask struct {
	ctx    context.Context
	result *AIBillingRecords
}
type billingSummaryGroup struct {
	path   string
	params url.Values
	tasks  []billingSummaryTask
}

// ReadAIBillingRecordsBatch acquires each native page only once. Each target
// projects and verifies that page independently, while the raw response is
// still in scope. Only projected results survive the page.
func (s *Service) ReadAIBillingRecordsBatch(ctx context.Context, user, workspace, siteID string, queries []AIBillingRecordQuery, allowed func(context.Context) bool, slots *AIReadSlots) []AIBillingRecords {
	results := make([]AIBillingRecords, len(queries))
	if len(queries) == 0 {
		return results
	}
	ctx = context.WithValue(ctx, billingBasisCacheKey{}, &billingBasisCache{})
	var initial AIBillingSummary
	initial.Status = "not_mapped"
	site := s.billingSite(ctx, user, workspace, siteID, allowed, slots, &initial)
	pageGroups := map[string]*billingPageGroup{}
	summaryGroups := map[string]*billingSummaryGroup{}
	var orderedPages []*billingPageGroup
	var orderedSummaries []*billingSummaryGroup
	asOf := time.Now()
	for i, q := range queries {
		if q.AsOf.IsZero() {
			q.AsOf = asOf
		}
		result := &results[i]
		result.AIBillingSummary = initial
		if !q.Window.From.IsZero() {
			result.RequestedWindow = &q.Window
		}
		if site == nil {
			continue
		}
		if q.SiteID != siteID {
			billingFailure(&result.AIBillingSummary, "not_mapped", "账单目标与站点不一致", false)
			continue
		}
		if q.Mode == "summary" && q.Kind == "consumption" && q.PreferNative {
			summary := result.AIBillingSummary
			scope, path, params, ok := s.prepareBillingSummary(ctx, site, q.AIBillingSummaryQuery, allowed, slots, &summary)
			if ok {
				result.AIBillingSummary = summary
				key := path + "?" + params.Encode()
				group := summaryGroups[key]
				if group == nil {
					group = &billingSummaryGroup{path: path, params: params}
					summaryGroups[key] = group
					orderedSummaries = append(orderedSummaries, group)
				}
				group.tasks = append(group.tasks, billingSummaryTask{scope, result})
				continue
			}
			fallback := summary.SourcePath == "" &&
				(site.Platform == PlatformNewAPI && (q.KeyID != "" || q.KeyName != "" || q.Stream != nil) ||
					site.Platform == PlatformSub2API && (q.Window.StartDate == "" || q.GroupName != "" || q.BindingGroupID == "" && q.BindingGroupName != "")) &&
				(summary.Status == "not_supported" || summary.Status == "not_mapped")
			if !fallback {
				result.AIBillingSummary = summary
				continue
			}
		}
		state := s.prepareBillingRecordState(ctx, site, q, allowed, slots, result)
		if state == nil {
			continue
		}
		key := state.plan.path + "?" + state.plan.params.Encode() + "|" + strconv.Itoa(state.query.Page) + "|" + strconv.Itoa(state.query.PageSize)
		group := pageGroups[key]
		if group == nil {
			group = &billingPageGroup{path: state.plan.path, params: state.plan.params}
			pageGroups[key] = group
			orderedPages = append(orderedPages, group)
		}
		group.states = append(group.states, state)
	}
	for _, group := range orderedSummaries {
		raw, err := s.platformService.AIReadGET(group.tasks[0].ctx, site, group.path, group.params, true)
		for _, task := range group.tasks {
			result := &task.result.AIBillingSummary
			if err != nil {
				billingNetworkFailure(result, err)
				continue
			}
			at := time.Now().UTC()
			result.ObservedAt, result.HTTPStatus = &at, 200
			if !s.projectBillingSummary(task.ctx, site, raw, result) {
				billingFailure(result, "shape_changed", "站方没有返回可确认的账户消费汇总，请核对本站接口版本", true)
			} else if !s.billingSiteUnchanged(task.ctx, user, workspace, site) {
				result.Metrics, result.AmountBasis = nil, nil
				billingFailure(result, "partial", "查询期间本站登录或配置发生变化，结果未采用，请重新查询", true)
			}
		}
	}
	for _, group := range orderedPages {
		active := group.states
		start := active[0].query.Page
		for page := start; len(active) > 0; page++ {
			pending := make([]*billingRecordState, 0, len(active))
			for _, state := range active {
				q := state.query
				if page >= q.Page+q.MaxPages {
					continue
				}
				if q.ReservePage != nil && !q.ReservePage(0) {
					billingFailure(&state.result.AIBillingSummary, "partial", "本批账单结果达到读取大小限制，请从该页继续", true)
					state.result.Pagination.HasMore = true
					next := page
					state.result.Pagination.NextPage = &next
					continue
				}
				pending = append(pending, state)
			}
			if len(pending) == 0 {
				break
			}
			first := pending[0]
			params := url.Values{}
			for key, values := range group.params {
				params[key] = append([]string(nil), values...)
			}
			if !first.plan.detail {
				pageKey := "page"
				if first.plan.newAPI {
					pageKey = "p"
				}
				params.Set(pageKey, strconv.Itoa(page))
				params.Set("page_size", strconv.Itoa(first.query.PageSize))
				if !first.plan.newAPI {
					params.Set("sort_by", "created_at")
					params.Set("sort_order", "desc")
				}
			}
			raw, err := s.platformService.AIReadGET(first.ctx, site, group.path, params, true)
			active = nil
			for _, state := range pending {
				if state.applyPage(page, raw, err) {
					active = append(active, state)
				}
			}
		}
		for _, state := range group.states {
			s.finishBillingRecordState(user, workspace, site, state, allowed)
		}
	}
	return results
}

func safeBillingEndpoint(raw string) string {
	path, _, _ := strings.Cut(raw, "?")
	switch path {
	case "/v1/chat/completions", "/v1/responses", "/v1/messages", "/v1/images/generations", "/v1/images/edits", "/v1/embeddings", "/v1/audio/transcriptions", "/v1/audio/speech", "/v1/models", "/v1/realtime", "/v1/messages/count_tokens":
		return path
	default:
		return ""
	}
}
