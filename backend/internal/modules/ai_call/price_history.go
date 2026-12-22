package ai_call

import (
	"encoding/json"
	"math"
	"net/url"
	"strconv"
	"time"

	"transithub/backend/internal/shared/businesstime"
)

type priceHistory struct {
	Window          historyWindow    `json:"window"`
	ObservedStart   *time.Time       `json:"observedStart"`
	ObservedEnd     *time.Time       `json:"observedEnd"`
	ScannedCount    int              `json:"scannedCount"`
	MatchingCount   int              `json:"matchingCount"`
	ValidPriceCount int              `json:"validPriceCount"`
	Truncated       bool             `json:"truncated"`
	Profiles        []historyProfile `json:"profiles"`
	Warnings        []string         `json:"warnings,omitempty"`
}
type historyProfile struct {
	Samples       int                `json:"samples"`
	BillingMode   string             `json:"billingMode"`
	BillingType   string             `json:"billingType"`
	CurrencyBasis string             `json:"currencyBasis"`
	Rates         priceRecord        `json:"rates,omitempty"`
	Conditions    priceRecord        `json:"conditions,omitempty"`
	Totals        map[string]float64 `json:"totals"`
	FieldSamples  map[string]int     `json:"fieldSamples"`
	Prices        []priceItem        `json:"prices"`
	ActualAverage *float64           `json:"actualAverage"`
	ObservedStart time.Time          `json:"observedStart"`
	ObservedEnd   time.Time          `json:"observedEnd"`
}

const historyPlatformWarning = "普通用户历史记录缺少平台归属，仅保留本组和模型的金额及用量"

type historyRead struct {
	evidence  priceEvidence
	err       error
	attribute bool
}

func unassignedHistory(e priceEvidence) priceEvidence {
	if e.History == nil {
		return e
	}
	h := *e.History
	h.Profiles = append([]historyProfile(nil), h.Profiles...)
	for i := range h.Profiles {
		h.Profiles[i].Prices = nil
	}
	h.ValidPriceCount = 0
	if h.MatchingCount > 0 {
		h.Warnings = append(append([]string(nil), h.Warnings...), historyPlatformWarning)
	}
	e.History = &h
	return e
}

func (r *sitePriceReader) addHistory(result modelPrice, window historyWindow, adapter, group string, attribute bool) modelPrice {
	if window.StartDate == "" {
		return result
	}
	if group == "" || result.UpstreamModel == "" {
		result.Status, result.Reason = "not_mapped", "没有精确的上游组和实际模型，无法定向查询历史"
		return result
	}
	if !r.user {
		result.Status, result.Reason = "not_authorized", "当前目录缺少对应价格，本站没有可用普通用户登录，请在上游站点编辑中重新登录"
		return result
	}
	// Failed or partial reads also remain reusable within this single site
	// query. This prevents multiple platform entries from spending a second
	// two-page budget for the same group and model.
	localKey := priceKey(adapter, group, result.UpstreamModel, window.StartDate, window.EndDate)
	stored, exists := r.histories[localKey]
	if !exists {
		key := priceKey(r.baseKey, "history", localKey, strconv.FormatBool(attribute))
		var evidence priceEvidence
		var readErr error
		if !r.service.cache.get(key, &evidence) {
			if readErr = r.prepareUser(); readErr == nil {
				evidence, readErr = r.history(result, window, adapter, group, attribute)
			}
			if readErr == nil && evidence.History != nil && (len(evidence.History.Warnings) == 0 || !attribute && len(evidence.History.Warnings) == 1 && evidence.History.Warnings[0] == historyPlatformWarning) {
				r.service.cache.put(key, evidence, 10*time.Minute)
			}
		}
		stored = historyRead{evidence, readErr, attribute}
		r.histories[localKey] = stored
	}
	evidence := stored.evidence
	if !attribute && stored.attribute {
		evidence = unassignedHistory(evidence)
	}
	if stored.err != nil {
		status, retryable := readErrorStatus(stored.err)
		result.Status, result.Reason, result.Retryable = "partial", safeReadReason(stored.err), retryable
		if status == "not_authorized" && (evidence.History == nil || evidence.History.MatchingCount == 0) {
			result.Status = status
		}
	}

	if evidence.History != nil {
		result.Evidence = append(result.Evidence, evidence)
		history := evidence.History
		if stored.err != nil {
			return result
		}
		if history.MatchingCount == 0 && len(history.Warnings) == 0 {
			result.Status, result.Reason = "no_data", "当前目录缺价，指定组及模型的历史范围内没有匹配记录"
		} else if history.ValidPriceCount > 0 && len(history.Warnings) == 0 {
			result.Status, result.Reason = "ok", "历史计费样本，仅代表所列使用时间"
		} else {
			result.Status, result.Reason = "partial", "已保留可核对的历史金额和用量；实际单价、平台归属或筛选范围尚未完全确认"
		}
	}
	return result
}

func (r *sitePriceReader) history(result modelPrice, window historyWindow, adapter, group string, attribute bool) (priceEvidence, error) {
	newAPI := adapter == "newapi_pricing"
	source := priceEvidence{Source: "usage_evidence", Scope: "own_usage", Adapter: adapter, Visibility: "user", ObtainedAt: time.Now().UTC(), BillingMode: "historical", Prices: []priceItem{}, CurrencyBasis: "station_USD"}
	if newAPI {
		source.CurrencyBasis = "quota"
	}
	history := priceHistory{Window: window, Profiles: []historyProfile{}}
	source.History = &history

	profiles := map[string]int{}
	var unit *float64
	if newAPI {
		unit = r.quotaUnit()
	}
	var readErr error
	for page := 1; page <= 2; page++ {
		path := "/api/v1/usage"
		q := url.Values{"group_id": {group}, "model": {result.UpstreamModel}, "start_date": {window.StartDate}, "end_date": {window.EndDate}, "timezone": {window.Timezone}, "page": {strconv.Itoa(page)}, "page_size": {"50"}, "sort_by": {"created_at"}, "sort_order": {"desc"}}
		if newAPI {
			path = "/api/log/self"
			q = url.Values{"type": {"2"}, "model_name": {result.UpstreamModel}, "group": {group}, "start_timestamp": {strconv.FormatInt(window.From.Unix(), 10)}, "end_timestamp": {strconv.FormatInt(window.To.Unix(), 10)}, "p": {strconv.Itoa(page)}, "page_size": {"50"}}
		}
		raw, err := r.service.platform.AIReadGET(r.ctx, r.item.site, path, q, true)
		if err != nil {
			readErr = err
			history.Warnings = append(history.Warnings, safeReadReason(err))
			break
		}
		data := record(raw["data"])
		items, ok := data["items"].([]any)
		if !ok {
			history.Warnings = append(history.Warnings, "站方历史列表形态未确认，请核对接口版本")
			break
		}
		total := num(data, "total")
		oversized := len(items) > 50
		if oversized {
			history.Warnings = append(history.Warnings, "站方未遵守每页50条限制，超出部分没有采用")
			history.Truncated = true
			items = items[:50]
		}
		for _, v := range items {
			history.ScannedCount++
			row := record(v)
			observed, matched := historyDateAndScope(row, newAPI, group, result.UpstreamModel, window)
			if !matched {
				if !hasTextString(history.Warnings, "站方返回了目标分组、模型或日期之外的记录，已丢弃，筛选是否完整尚未确认") {
					history.Warnings = append(history.Warnings, "站方返回了目标分组、模型或日期之外的记录，已丢弃，筛选是否完整尚未确认")
				}
				continue
			}
			history.MatchingCount++
			if history.ObservedStart == nil || observed.Before(*history.ObservedStart) {
				history.ObservedStart = &observed
			}
			if history.ObservedEnd == nil || observed.After(*history.ObservedEnd) {
				history.ObservedEnd = &observed
			}
			var profile historyProfile
			if newAPI {
				profile = newAPIHistoryProfile(row, unit, observed)
			} else {
				profile = subHistoryProfile(row, attribute)
			}
			if !attribute {
				profile.Prices = nil
			}
			if len(profile.Prices) > 0 {
				history.ValidPriceCount++
			}
			profile.ObservedStart, profile.ObservedEnd = observed, observed
			profile.Samples = 1
			profile.FieldSamples = map[string]int{}
			for k := range profile.Totals {
				profile.FieldSamples[k] = 1
			}
			// The grouping key contains only the pricing conditions, observed tariff,
			// billing mode/type, and which quantities were actually available.
			encoded, _ := json.Marshal([]any{profile.BillingMode, profile.BillingType, profile.CurrencyBasis, profile.Rates, profile.Conditions, profile.Prices, profile.FieldSamples})
			key := string(encoded)
			if index, ok := profiles[key]; ok {
				p := &history.Profiles[index]
				p.Samples++
				for k, value := range profile.Totals {
					p.Totals[k] += value
					p.FieldSamples[k]++
				}
				if observed.Before(p.ObservedStart) {
					p.ObservedStart = observed
				}
				if observed.After(p.ObservedEnd) {
					p.ObservedEnd = observed
				}
			} else {
				profiles[key] = len(history.Profiles)
				history.Profiles = append(history.Profiles, profile)
			}
		}
		more := total != nil && *total > float64(page*50)
		if total == nil && len(items) == 50 {
			history.Truncated = true
		}
		if total != nil && *total <= float64(page*50) && !oversized {
			history.Truncated = false
		}
		if !more {
			break
		}
		history.Truncated = true
		if page == 2 || history.ValidPriceCount >= 50 {
			break
		}
	}
	for i := range history.Profiles {
		p := &history.Profiles[i]
		key := "actual_cost"
		if newAPI {
			key = "quota"
		}
		if value, ok := p.Totals[key]; ok && p.FieldSamples[key] > 0 {
			p.ActualAverage = number(value / float64(p.FieldSamples[key]))
		}
	}
	if !attribute && history.MatchingCount > 0 {
		history.Warnings = append(history.Warnings, historyPlatformWarning)
	}
	return source, readErr
}
func hasTextString(values []string, value string) bool {
	for _, s := range values {
		if s == value {
			return true
		}
	}
	return false
}
func historyDateAndScope(row priceRecord, newAPI bool, group, model string, window historyWindow) (time.Time, bool) {
	var date time.Time
	if newAPI {
		if row["model_name"] != model || row["group"] != group {
			return date, false
		}
		timestamp := num(row, "created_at")
		if timestamp == nil || *timestamp != math.Trunc(*timestamp) || *timestamp > float64(window.To.Unix()) {
			return date, false
		}
		date = time.Unix(int64(*timestamp), 0)
	} else {
		if row["model"] != model {
			return date, false
		}
		id := num(row, "group_id")
		if id == nil || strconv.FormatFloat(*id, 'f', -1, 64) != group {
			return date, false
		}
		var err error
		date, err = time.Parse(time.RFC3339Nano, textValue(row["created_at"]))
		if err != nil {
			return date, false
		}
	}
	return date.UTC(), !date.Before(window.From) && !date.After(window.To)
}
func amountTotals(src priceRecord, keys ...string) map[string]float64 {
	result := map[string]float64{}
	for _, key := range keys {
		if value := num(src, key); value != nil {
			result[key] = *value
		}
	}
	return result
}
func closeCost(a, b float64) bool {
	return math.Abs(a-b) <= math.Max(1e-9, math.Max(math.Abs(a), math.Abs(b))*1e-6)
}

func subHistoryProfile(row priceRecord, attribute bool) historyProfile {
	mode := textValue(row["billing_mode"])
	if mode != "token" && mode != "image" && mode != "per_request" && mode != "video" {
		mode = "unknown"
	}
	billing := "unknown"
	if t := num(row, "billing_type"); t != nil {
		switch *t {
		case 0:
			billing = "wallet"
		case 1:
			billing = "subscription"
		}
	}
	profile := historyProfile{BillingMode: mode, BillingType: billing, CurrencyBasis: "station_USD", Rates: priceRecord{}, Conditions: priceRecord{}, Prices: []priceItem{}}
	profile.Totals = amountTotals(row, "input_tokens", "output_tokens", "cache_creation_tokens", "cache_read_tokens", "cache_creation_5m_tokens", "cache_creation_1h_tokens", "cache_creation_30m_tokens", "cache_creation_12h_tokens", "input_cost", "output_cost", "cache_creation_cost", "cache_read_cost", "total_cost", "actual_cost", "image_count", "image_input_tokens", "image_output_tokens", "image_input_cost", "image_output_cost")
	copyNumbers(profile.Rates, row, "rate_multiplier")
	copyBools(profile.Conditions, row, "long_context_billing_applied", "cache_ttl_overridden")
	copyEnums(profile.Conditions, row, "reasoning_effort", "minimal", "low", "medium", "high", "xhigh", "max")
	copyEnums(profile.Conditions, row, "service_tier", "priority", "flex", "default", "standard", "auto")
	copyEnums(profile.Conditions, row, "image_size", "1K", "2K", "4K", "1024x1024", "1024x1536", "1536x1024")
	actual, total, rate := num(row, "actual_cost"), num(row, "total_cost"), num(row, "rate_multiplier")
	if !attribute || actual == nil || total == nil || rate == nil || !closeCost(*total**rate, *actual) {
		return profile
	}
	if mode == "per_request" || (mode == "image" && num(row, "image_count") != nil && *num(row, "image_count") > 0) {
		for _, component := range []string{"input_cost", "output_cost", "cache_creation_cost", "cache_read_cost", "image_input_cost", "image_output_cost"} {
			if positive(row, component) {
				return profile
			}
		}

		count := 1.0
		unit := "station_USD/request"
		component := "request"
		if imageCount := num(row, "image_count"); imageCount != nil && *imageCount > 0 {
			count = *imageCount
			unit = "station_USD/image"
			component = "image"
		}
		base := number(*total / count)
		item := itemPrice(component, base, base, rate, unit, unit, "observed_component_unit", nil)
		// The profile totals retain actual cost and usage count.
		profile.Prices = append(profile.Prices, item)
		return profile
	}
	if mode != "token" || positive(row, "image_count") || positive(row, "image_input_tokens") || positive(row, "image_output_tokens") || positive(row, "image_input_cost") || positive(row, "image_output_cost") {
		return profile
	}
	keys := []struct{ tokens, cost, component string }{{"input_tokens", "input_cost", "input"}, {"output_tokens", "output_cost", "output"}, {"cache_creation_tokens", "cache_creation_cost", "cache_write"}, {"cache_read_tokens", "cache_read_cost", "cache_read"}}
	var sum float64
	for _, k := range keys {
		n, c := num(row, k.tokens), num(row, k.cost)
		if n == nil || c == nil || *n == 0 && *c > 0 {
			return profile
		}
		sum += *c
	}
	if !closeCost(sum, *total) {
		return profile
	}
	for _, k := range keys {
		tokens, cost := num(row, k.tokens), num(row, k.cost)
		if *tokens <= 0 {
			continue
		}
		component := k.component
		conditions := priceRecord{}
		if component == "cache_write" {
			var slots int
			for _, ttl := range []string{"5m", "1h", "30m", "12h"} {
				if count := num(row, "cache_creation_"+ttl+"_tokens"); count != nil && *count > 0 {
					slots++
					conditions["ttl"] = ttl
				}
			}
			if slots > 1 {
				continue
			}
			if slots == 1 {
				ttl := textValue(conditions["ttl"])
				if count := num(row, "cache_creation_"+ttl+"_tokens"); count == nil || *count != *tokens {
					continue
				}
				component += "_" + ttl
			}
		}
		raw := number(*cost / *tokens)
		item := itemPrice(component, raw, scale(raw, 1e6), rate, "station_USD/token", "station_USD/million_tokens", "observed_component_unit", conditions)
		// Numerator/denominator live in profile totals, rather than grouping by individual request size.
		profile.Prices = append(profile.Prices, item)
	}
	return profile
}

func positive(row priceRecord, key string) bool { n := num(row, key); return n != nil && *n > 0 }
func zeroOrNumber(row priceRecord, key string) float64 {
	if n := num(row, key); n != nil {
		return *n
	}
	return 0
}

func newAPIHistoryProfile(row priceRecord, unit *float64, observed time.Time) historyProfile {
	profile := historyProfile{BillingMode: "unknown", BillingType: "unknown", CurrencyBasis: "quota", Rates: priceRecord{}, Conditions: priceRecord{}, Prices: []priceItem{}, Totals: amountTotals(row, "prompt_tokens", "completion_tokens", "quota")}
	var other priceRecord
	text := textValue(row["other"])
	if len(text) > 64<<10 || json.Unmarshal([]byte(text), &other) != nil || other == nil {
		return profile
	}
	copyNumbers(profile.Rates, other, "model_ratio", "completion_ratio", "group_ratio", "user_group_ratio", "model_price", "cache_ratio", "cache_creation_ratio", "cache_creation_ratio_5m", "cache_creation_ratio_1h", "cache_creation_ratio_12h", "image_ratio", "audio_ratio", "audio_completion_ratio", "fixed_price")
	copyEnums(profile.Conditions, other, "usage_semantic", "openai", "anthropic", "claude")
	copyEnums(profile.Conditions, other, "reasoning_effort", "minimal", "low", "medium", "high", "xhigh", "max")
	copyEnums(profile.Conditions, other, "billing_unit", "token", "request", "image")
	copyEnums(profile.Conditions, other, "matched_tier", "base", "standard", "long_context", "long", "medium", "short", "request", "image")
	copyBools(profile.Conditions, other, "claude", "image", "audio", "ws")
	copyEnums(profile.Conditions, other, "billing_mode", "ratio", "tiered_expr", "token", "per_request")
	if source := textValue(other["billing_source"]); source == "wallet" || source == "subscription" {
		profile.BillingType = source
	}
	for k, v := range amountTotals(other, "cache_tokens", "cache_creation_tokens", "cache_creation_tokens_5m", "cache_creation_tokens_1h", "cache_creation_tokens_12h", "image_count", "image_output", "audio_input", "audio_output", "audio_input_token_count") {
		profile.Totals[k] = v
	}
	quota := num(row, "quota")
	groupRate, modelRatio, completion := num(other, "group_ratio"), num(other, "model_ratio"), num(other, "completion_ratio")
	if quota == nil || *quota != math.Trunc(*quota) || groupRate == nil {
		return profile
	}
	if other["billing_mode"] == "tiered_expr" || other["request_rules"] != nil || other["other_ratios"] != nil || other["tool_surcharges"] != nil || other["web_search"] == true || other["file_search"] == true || other["image"] == true || other["audio"] == true || other["ws"] == true || other["audio_input_seperate_price"] == true {
		return profile
	}
	// Standard fixed-price logs can be verified only when a currently confirmed
	// unit belongs to this business day and the recorded quota agrees.
	if price := num(other, "model_price"); price != nil {
		profile.BillingMode = "per_request"
		if unit == nil || *unit <= 0 || businesstime.DateAt(observed) != businesstime.Today() {
			return profile
		}
		profile.Rates["quotaPerUnit"] = unit
		expected := math.Round(*price * *unit * *groupRate)
		if math.Abs(expected-*quota) > 1 {
			return profile
		}
		profile.Prices = append(profile.Prices, itemPrice("request", price, price, groupRate, "station_USD/request", "station_USD/request", "observed_verified_tariff", nil))
		return profile
	}
	profile.BillingMode = "token"
	prompt, output := num(row, "prompt_tokens"), num(row, "completion_tokens")
	if prompt == nil || output == nil || modelRatio == nil || completion == nil || other["model_price"] == nil {
		return profile
	}
	if fixed := signedNumber(other["model_price"]); fixed == nil || *fixed >= 0 {
		return profile
	}
	cacheRead := num(other, "cache_tokens")
	if cacheRead == nil {
		return profile
	}
	cacheRatio := num(other, "cache_ratio")
	write := zeroOrNumber(other, "cache_creation_tokens")
	writeRatio := num(other, "cache_creation_ratio")
	if (*cacheRead > 0 && cacheRatio == nil) || (write > 0 && writeRatio == nil) {
		return profile
	}
	base := *prompt
	claude := other["claude"] == true || other["usage_semantic"] == "anthropic" || other["usage_semantic"] == "claude"
	if !claude {
		if other["usage_semantic"] != nil && other["usage_semantic"] != "openai" {
			return profile
		}
		base -= *cacheRead + write
		if base < 0 {
			return profile
		}
	}
	weighted := base + *output**completion
	if *cacheRead > 0 {
		weighted += *cacheRead * *cacheRatio
	}
	splitTotal := 0.0
	for _, ttl := range []string{"5m", "1h", "12h"} {
		count := zeroOrNumber(other, "cache_creation_tokens_"+ttl)
		if count <= 0 {
			continue
		}
		ratio := num(other, "cache_creation_ratio_"+ttl)
		if ratio == nil {
			return profile
		}
		splitTotal += count
		weighted += count * *ratio
	}
	if splitTotal > write {
		return profile
	}
	if write > splitTotal {
		weighted += (write - splitTotal) * *writeRatio
	}
	expected := math.Round(weighted * *modelRatio * *groupRate)
	if (*prompt+*output+*cacheRead+write) > 0 && *modelRatio**groupRate != 0 && expected <= 0 {
		expected = 1
	}
	if math.Abs(expected-*quota) > 1 {
		return profile
	}
	// Ratios are validated against recorded quota. No historical currency
	// exchange is inferred from a current display setting.
	baseQuota := scale(modelRatio, 1e6)
	profile.Prices = append(profile.Prices, itemPrice("input", modelRatio, baseQuota, groupRate, "ratio", "quota/million_tokens", "observed_verified_tariff", nil))
	for _, k := range []struct {
		component, key string
		used           bool
	}{
		{"output", "completion_ratio", *output > 0}, {"cache_read", "cache_ratio", *cacheRead > 0}, {"cache_write", "cache_creation_ratio", write > splitTotal}, {"cache_write_5m", "cache_creation_ratio_5m", positive(other, "cache_creation_tokens_5m")}, {"cache_write_1h", "cache_creation_ratio_1h", positive(other, "cache_creation_tokens_1h")}, {"cache_write_12h", "cache_creation_ratio_12h", positive(other, "cache_creation_tokens_12h")},
	} {
		if k.used {
			ratio := num(other, k.key)
			profile.Prices = append(profile.Prices, itemPrice(k.component, ratio, mul(baseQuota, ratio), groupRate, "ratio", "quota/million_tokens", "observed_verified_tariff", nil))
		}
	}
	return profile
}
