package ai_call

import (
	"math"
	"regexp"
	"slices"
	"strings"
	"time"

	"transithub/backend/internal/modules/upstream"
)

type priceRecord = map[string]any

type priceDirectory struct {
	ObtainedAt time.Time           `json:"obtainedAt"`
	User       bool                `json:"user"`
	Record     priceRecord         `json:"record"`
	LocalRates map[string]*float64 `json:"localRates,omitempty"`
}

type priceItem struct {
	Component          string      `json:"component"`
	RawValue           *float64    `json:"rawValue"`
	RawUnit            string      `json:"rawUnit"`
	Basis              string      `json:"basis"`
	BaseAmount         *float64    `json:"baseAmount"`
	BaseUnit           string      `json:"baseUnit"`
	EffectiveAmount    *float64    `json:"effectiveAmount"`
	EffectiveUnit      string      `json:"effectiveUnit"`
	AccountingAmount   *float64    `json:"accountingAmount"`
	RechargeRate       *float64    `json:"rechargeRate,omitempty"`
	DisplayRate        *float64    `json:"displayRate,omitempty"`
	DisplayVerifiedAt  *time.Time  `json:"displayVerifiedAt,omitempty"`
	AccountingCurrency string      `json:"accountingCurrency,omitempty"`
	DisplayAmount      *float64    `json:"displayAmount,omitempty"`
	DisplayUnit        string      `json:"displayUnit,omitempty"`
	Conditions         priceRecord `json:"conditions,omitempty"`
	Reason             string      `json:"reason,omitempty"`
	Numerator          *float64    `json:"numerator,omitempty"`
	Denominator        *float64    `json:"denominator,omitempty"`
}

type priceEvidence struct {
	Source        string        `json:"source"`
	Scope         string        `json:"scope"`
	Adapter       string        `json:"adapter"`
	Visibility    string        `json:"visibility"`
	ObtainedAt    time.Time     `json:"obtainedAt"`
	BillingMode   string        `json:"billingMode"`
	CurrencyBasis string        `json:"currencyBasis"`
	GroupRates    priceRecord   `json:"groupRates,omitempty"`
	ModelRates    priceRecord   `json:"modelRates,omitempty"`
	Prices        []priceItem   `json:"prices"`
	Conditions    priceRecord   `json:"conditions,omitempty"`
	History       *priceHistory `json:"history,omitempty"`
	Warnings      []string      `json:"warnings,omitempty"`
}

type modelPrice struct {
	pending           bool
	SiteID            string          `json:"siteId"`
	UpstreamGroupID   string          `json:"upstreamGroupId"`
	UpstreamGroupName string          `json:"upstreamGroupName"`
	UpstreamPlatform  string          `json:"upstreamPlatform,omitempty"`
	UpstreamModel     string          `json:"upstreamModel"`
	Status            string          `json:"status"`
	Reason            string          `json:"reason,omitempty"`
	Retryable         bool            `json:"retryable"`
	Evidence          []priceEvidence `json:"evidence"`
}

func record(value any) priceRecord { r, _ := value.(map[string]any); return r }
func array(value any) []any        { a, _ := value.([]any); return a }
func textValue(value any) string   { s, _ := value.(string); return s }
func number(value any) *float64 {
	n, ok := value.(float64)
	if !ok || math.IsInf(n, 0) || math.IsNaN(n) || n < 0 {
		return nil
	}
	return &n
}
func signedNumber(value any) *float64 {
	n, ok := value.(float64)
	if !ok || math.IsInf(n, 0) || math.IsNaN(n) {
		return nil
	}
	return &n
}
func num(r priceRecord, key string) *float64 { return number(r[key]) }
func mul(a, b *float64) *float64 {
	if a == nil || b == nil {
		return nil
	}
	return number(*a * *b)
}
func scale(a *float64, factor float64) *float64 { return mul(a, &factor) }
func nonempty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}
func hasText(values []any, name string) bool {
	for _, value := range values {
		if value == name {
			return true
		}
	}
	return false
}
func copyNumbers(dst, src priceRecord, keys ...string) {
	for _, key := range keys {
		if value := number(src[key]); value != nil {
			dst[key] = *value
		}
	}
}
func copyBools(dst, src priceRecord, keys ...string) {
	for _, key := range keys {
		if value, ok := src[key].(bool); ok {
			dst[key] = value
		}
	}
}
func copyEnums(dst, src priceRecord, key string, values ...string) {
	if v := textValue(src[key]); slices.Contains(values, v) {
		dst[key] = v
	}
}
func copyIdentifier(dst, src priceRecord, key string, maxLen int) {
	if value := textValue(src[key]); validReadText(value, maxLen) {
		dst[key] = value
	}
}
func projectNumericMap(value any) priceRecord {
	out := priceRecord{}
	for key, v := range record(value) {
		if validReadText(key, 128) {
			if n := number(v); n != nil {
				out[key] = *n
			}
		}
	}
	return out
}
func projectStringList(value any) []any {
	out := []any{}
	for _, item := range array(value) {
		if v := textValue(item); validReadText(v, 256) {
			out = append(out, v)
		}
	}
	return out
}

var exprToken = regexp.MustCompile(`(?s)^(?:[0-9]+(?:\.[0-9]+)?(?:[eE][+-]?[0-9]+)?|\.[0-9]+|[A-Za-z_][A-Za-z0-9_]*|"[^"\\]*"|[ \t\r\n()+*/%<>=!&|?:,.-])`)
var knownExprNames = map[string]bool{"p": true, "c": true, "cr": true, "cc": true, "cc1h": true, "cc12h": true, "img": true, "img_cr": true, "img_o": true, "ai": true, "ao": true, "len": true, "image_count": true, "tier": true, "fixed": true, "max": true, "min": true, "ceil": true, "floor": true, "abs": true, "hour": true, "minute": true, "weekday": true, "month": true, "day": true, "true": true, "false": true, "nil": true, "u": true}
var knownExprStrings = map[string]bool{"base": true, "standard": true, "default": true, "long_context": true, "long": true, "medium": true, "short": true, "request": true, "image": true, "video": true, "audio": true, "Asia/Shanghai": true, "Asia/Singapore": true, "UTC": true, "America/Los_Angeles": true, "Asia/Tokyo": true, "seconds": true, "duration": true, "image_count": true, "video_count": true, "width": true, "height": true, "resolution": true, "quality": true, "size": true}

// Keep only known pricing syntax. Request-header/parameter expressions and
// unknown identifiers are intentionally not exported or executed.
func publicPricingExpression(value any) string {
	expr := textValue(value)
	if len(expr) == 0 || len(expr) > 4096 {
		return ""
	}
	remaining := expr
	for len(remaining) > 0 {
		token := exprToken.FindString(remaining)
		if token == "" {
			return ""
		}
		if token[0] == '"' {
			if !knownExprStrings[strings.Trim(token, "\"")] {
				return ""
			}
		} else if (token[0] >= 'a' && token[0] <= 'z') || (token[0] >= 'A' && token[0] <= 'Z') || token[0] == '_' {
			if !knownExprNames[token] {
				return ""
			}
		}
		remaining = remaining[len(token):]
	}
	if !strings.Contains(expr, "tier(") && !strings.Contains(expr, "fixed(") {
		return ""
	}
	return expr
}
func projectUsageSchema(value any) priceRecord {
	out := priceRecord{}
	for key, v := range record(value) {
		if !knownExprStrings[key] && !knownExprNames[key] {
			continue
		}
		schema := record(v)
		projected := priceRecord{}
		copyEnums(projected, schema, "type", "number", "integer", "boolean", "string")
		copyEnums(projected, schema, "unit", "token", "tokens", "seconds", "second", "image", "images", "request", "requests", "pixel", "pixels", "character", "characters", "item", "items")
		copyNumbers(projected, schema, "min", "max", "default")
		copyBools(projected, schema, "required")
		if len(projected) > 0 {
			out[key] = projected
		}
	}
	return out
}
func projectExpression(r priceRecord) priceRecord {
	dst := priceRecord{}
	copyEnums(dst, r, "billing_mode", "ratio", "tiered_expr", "token", "per_request", "image", "video")
	copyEnums(dst, r, "pricing_version", "v1", "v2", "v3", "1", "2", "3")
	copyBools(dst, r, "ordinary_pricing")
	if expr := publicPricingExpression(r["billing_expr"]); expr != "" {
		dst["billing_expr"] = expr
	}
	if schema := projectUsageSchema(r["billing_usage_schema"]); len(schema) > 0 {
		dst["billing_usage_schema"] = schema
	}
	return dst
}

var newRatioFields = []string{"model_ratio", "model_price", "completion_ratio", "cache_ratio", "create_cache_ratio", "image_ratio", "audio_ratio", "audio_completion_ratio"}
var subPriceFields = []string{"input_price", "output_price", "cache_write_price", "cache_write_1h_price", "cache_write_12h_price", "cache_read_price", "image_input_price", "image_output_price", "per_request_price"}

func projectNewAPICatalog(raw priceRecord) priceRecord {
	out := priceRecord{"group_ratio": projectNumericMap(raw["group_ratio"])}
	usable := priceRecord{}
	for key := range record(raw["usable_group"]) {
		if validReadText(key, 128) {
			usable[key] = true
		}
	}
	out["usable_group"] = usable
	result := []any{}
	for _, v := range array(raw["data"]) {
		r := record(v)
		if !validReadText(textValue(r["model_name"]), 256) {
			continue
		}
		entry := projectExpression(r)
		copyIdentifier(entry, r, "model_name", 256)
		copyIdentifier(entry, r, "owner_by", 64)
		copyNumbers(entry, r, "quota_type")
		copyNumbers(entry, r, newRatioFields...)
		entry["enable_groups"] = projectStringList(r["enable_groups"])
		entry["supported_endpoint_types"] = projectStringList(r["supported_endpoint_types"])
		if mode := textValue(r["billing_mode"]); mode != "" && entry["billing_mode"] == nil {
			entry["billing_mode"] = "unknown"
		}
		variants := []any{}
		for _, variant := range array(r["billing_plugin_variants"]) {
			vr := record(variant)
			p := projectExpression(vr)
			copyIdentifier(p, vr, "plugin_key", 64)
			if len(p) > 0 {
				variants = append(variants, p)
			}
		}
		if len(variants) > 0 {
			entry["billing_plugin_variants"] = variants
		}
		result = append(result, entry)
	}
	out["data"] = result
	return out
}

func projectSubPricing(value any) priceRecord {
	if value == nil {
		return nil
	}
	r := record(value)
	out := priceRecord{}
	copyEnums(out, r, "billing_mode", "token", "per_request", "image", "video")
	if textValue(r["billing_mode"]) == "" {
		out["billing_mode"] = "token"
	} else if out["billing_mode"] == nil {
		out["billing_mode"] = "unknown"
	}
	copyNumbers(out, r, subPriceFields...)
	intervals := []any{}
	for _, entry := range array(r["intervals"]) {
		row := record(entry)
		price := priceRecord{}
		copyNumbers(price, row, subPriceFields...)
		copyNumbers(price, row, "min_tokens", "max_tokens", "input_multiplier", "output_multiplier", "cache_write_multiplier", "cache_read_multiplier")
		copyIdentifier(price, row, "tier_label", 64)
		if row["max_tokens"] == nil {
			price["max_tokens"] = nil
		}
		intervals = append(intervals, price)
	}
	if len(intervals) > 0 {
		out["intervals"] = intervals
	}
	reasoning := priceRecord{}
	for _, key := range []string{"minimal", "low", "medium", "high", "xhigh", "max", "none"} {
		copyNumbers(reasoning, record(r["reasoning_effort_multipliers"]), key)
	}
	if len(reasoning) > 0 {
		out["reasoning_effort_multipliers"] = reasoning
	}
	return out
}
func projectSubGroup(r priceRecord) priceRecord {
	out := priceRecord{}
	copyNumbers(out, r, "id", "rate_multiplier", "user_rate_multiplier", "peak_rate_multiplier", "image_rate_multiplier", "video_rate_multiplier")
	copyIdentifier(out, r, "name", 128)
	copyIdentifier(out, r, "platform", 64)
	copyEnums(out, r, "subscription_type", "standard", "subscription")
	copyBools(out, r, "peak_rate_enabled", "long_context_pricing_enabled", "is_exclusive", "image_rate_independent", "video_rate_independent")
	for _, k := range []string{"peak_start", "peak_end"} {
		if _, err := time.Parse("15:04", textValue(r[k])); err == nil {
			out[k] = r[k]
		}
	}
	return out
}

// SUB channel time pricing accepts exact HH:mm or HH:mm:ss and
// represents the end of the day as 00:00 / 00:00:00.
func validSubPricingClock(value string) bool {
	for _, layout := range []string{"15:04", "15:04:05"} {
		if parsed, err := time.Parse(layout, value); err == nil && parsed.Format(layout) == value {
			return true
		}
	}
	return false
}

func projectSubTime(value any) priceRecord {
	r := record(value)
	out := priceRecord{}
	if zone := textValue(r["timezone"]); zone != "" {
		if _, err := time.LoadLocation(zone); err == nil {
			out["timezone"] = zone
		}
	}
	copyBools(out, r, "weekdays_only")
	periods := []any{}
	for _, entry := range array(r["periods"]) {
		row := record(entry)
		p := priceRecord{}
		copyNumbers(p, row, "multiplier")
		for _, k := range []string{"start_time", "end_time"} {
			if validSubPricingClock(textValue(row[k])) {
				p[k] = row[k]
			}
		}
		if len(p) == 3 {
			periods = append(periods, p)
		}
	}
	if len(periods) > 0 {
		out["periods"] = periods
	}
	return out
}
func projectSubVideo(value any) priceRecord {
	result := []any{}
	for _, entry := range array(record(value)["combinations"]) {
		r := record(entry)
		p := priceRecord{}
		copyNumbers(p, record(r["price"]), "amount", "reference_price_per_second")
		copyEnums(p, record(r["price"]), "unit", "per_item", "per_output_second")
		if p["unit"] == nil {
			copyIdentifier(p, record(r["price"]), "unit", 32)
		}
		copyEnums(p, record(r["price"]), "reference_billing_mode", "reference_seconds", "per_second", "per_output_second", "per_item", "none")
		if p["unit"] == nil || p["amount"] == nil {
			continue
		}
		row := priceRecord{"price": p}
		copyIdentifier(row, r, "resolution", 32)
		seconds := priceRecord{}
		copyNumbers(seconds, record(r["seconds"]), "min", "max")
		values := []any{}
		for _, v := range array(record(r["seconds"])["values"]) {
			if n := number(v); n != nil {
				values = append(values, *n)
			}
		}
		if len(values) > 0 {
			seconds["values"] = values
		}
		row["seconds"] = seconds
		refs := priceRecord{}
		copyNumbers(refs, record(r["references"]), "max_images", "max_audios", "max_videos", "max_total", "min_videos")
		copyBools(refs, record(r["references"]), "allow_first_frame", "allow_last_frame", "allow_image_base64", "allow_audio_only", "allow_frames_with_references", "count_frames_as_images", "allow_previous_video")
		limits := priceRecord{}
		copyNumbers(limits, record(record(r["references"])["upstream_duration_limits"]), "video_min_seconds", "video_max_seconds", "video_total_max_seconds", "audio_total_max_seconds")
		copyBools(limits, record(record(r["references"])["upstream_duration_limits"]), "video_total_le_output")
		if len(limits) > 0 {
			refs["upstream_duration_limits"] = limits
		}
		row["references"] = refs
		result = append(result, row)
	}
	return priceRecord{"combinations": result}
}
func projectSubModels(value any) []any {
	models := []any{}
	for _, v := range array(value) {
		r := record(v)
		if !validReadText(textValue(r["name"]), 256) {
			continue
		}
		row := priceRecord{"name": r["name"], "platform": safePricePlatform(textValue(r["platform"]))}
		if pricing := projectSubPricing(r["pricing"]); pricing != nil {
			row["pricing"] = pricing
		}
		if pricing := projectSubPricing(r["official_pricing"]); pricing != nil {
			row["official_pricing"] = pricing
		}
		copyEnums(row, r, "long_context_basis", "whole_request", "marginal")
		if r["time_pricing"] != nil {
			row["time_pricing"] = projectSubTime(r["time_pricing"])
		}
		if r["video"] != nil {
			row["video"] = projectSubVideo(r["video"])
		}
		models = append(models, row)
	}
	return models
}
func projectSubPlaza(raw priceRecord) priceRecord {
	groups := []any{}
	for _, v := range array(record(raw["data"])["groups"]) {
		r := record(v)
		group := projectSubGroup(r)
		group["models"] = projectSubModels(r["models"])
		groups = append(groups, group)
	}
	return priceRecord{"groups": groups}
}
func projectChannels(raw priceRecord) priceRecord {
	channels := []any{}
	for _, v := range array(raw["data"]) {
		r := record(v)
		channel := priceRecord{}
		copyIdentifier(channel, r, "name", 128)
		platforms := []any{}
		for _, v := range array(r["platforms"]) {
			sr := record(v)
			row := priceRecord{"platform": safePricePlatform(textValue(sr["platform"]))}
			groups := []any{}
			for _, g := range array(sr["groups"]) {
				groups = append(groups, projectSubGroup(record(g)))
			}
			row["groups"] = groups
			row["supported_models"] = projectSubModels(sr["supported_models"])
			platforms = append(platforms, row)
		}
		channel["platforms"] = platforms
		channels = append(channels, channel)
	}
	return priceRecord{"channels": channels}
}

func projectPriceDirectory(path string, raw priceRecord) priceRecord {
	switch path {
	case "/api/pricing":
		return projectNewAPICatalog(raw)
	case "/api/user/self/groups":
		out := priceRecord{}
		for name, value := range record(raw["data"]) {
			if validReadText(name, 128) {
				r := record(value)
				rate := priceRecord{}
				copyNumbers(rate, r, "ratio", "rate", "multiplier")
				out[name] = rate
			}
		}
		return out
	case "/api/status":
		out := priceRecord{}
		if raw["success"] == true {
			copyNumbers(out, record(raw["data"]), "quota_per_unit")
		}
		return out
	case "/api/v1/model-plaza":
		return projectSubPlaza(raw)
	case "/api/v1/channels/available":
		return projectChannels(raw)
	case "/api/v1/groups/rates":
		return projectNumericMap(raw["data"])
	case "/api/v1/groups/available":
		out := []any{}
		for _, v := range array(raw["data"]) {
			out = append(out, projectSubGroup(record(v)))
		}
		return priceRecord{"groups": out}
	}
	return nil
}

func evidenceFor(source, adapter, mode string, directory priceDirectory) priceEvidence {
	visibility, scope := "public", "public_group"
	if directory.User {
		visibility, scope = "user", "user_group"
	}
	return priceEvidence{Source: source, Scope: scope, Adapter: adapter, Visibility: visibility, ObtainedAt: directory.ObtainedAt, BillingMode: mode, CurrencyBasis: "station_pricing", Prices: []priceItem{}}
}
func itemPrice(component string, raw, base, groupRate *float64, rawUnit, unit, basis string, condition priceRecord) priceItem {
	result := priceItem{Component: component, RawValue: raw, RawUnit: rawUnit, Basis: basis, BaseAmount: base, BaseUnit: unit, EffectiveAmount: mul(base, groupRate), EffectiveUnit: unit, Conditions: condition}
	if basis == "official_reference" {
		result.EffectiveAmount = nil
		result.Reason = "官方参考价，不代表本站用户扣费"
		return result
	}
	if basis == "directory_base" && result.EffectiveAmount != nil {
		result.Basis = "user_group_effective"
	}
	if result.EffectiveAmount == nil {
		result.Reason = "缺少已确认的价格、计价单位或用户有效倍率"
	}
	return result
}

func applyCurrentConversions(e *priceEvidence, site *upstream.Site) {
	for i := range e.Prices {
		p := &e.Prices[i]
		if p.EffectiveAmount == nil || !strings.HasPrefix(p.EffectiveUnit, "station_USD/") || p.Basis == "official_reference" || p.Basis == "channel_base" {
			continue
		}
		if amount := upstream.AIReadAccountingAmount(p.EffectiveAmount, site.RechargeRate); amount != nil {
			p.AccountingAmount = amount
			p.AccountingCurrency = "CNY"
			p.RechargeRate = number(site.RechargeRate)
		}
		if d := site.Metrics.DisplayCurrency; d != nil && d.VerifiedAt > 0 && d.Rate > 0 && (d.Mode == "USD" || d.Mode == "CNY" || d.Mode == "TOKENS" || d.Mode == "CUSTOM" && validReadText(d.Symbol, 16)) {
			p.DisplayAmount = scale(p.EffectiveAmount, d.Rate)
			p.DisplayRate = number(d.Rate)
			verified := time.UnixMilli(d.VerifiedAt).UTC()
			p.DisplayVerifiedAt = &verified
			displayUnit := d.Mode
			if d.Mode == "CUSTOM" {
				displayUnit = d.Symbol
			}
			p.DisplayUnit = displayUnit + "/" + strings.TrimPrefix(p.EffectiveUnit, "station_USD/")
		}
	}
}

func recognizedDirectory(path string, raw priceRecord) bool {
	switch path {
	case "/api/pricing":
		_, ok := raw["data"].([]any)
		return ok && record(raw["group_ratio"]) != nil && record(raw["usable_group"]) != nil
	case "/api/user/self/groups", "/api/v1/groups/rates":
		return record(raw["data"]) != nil
	case "/api/status":
		unit := num(record(raw["data"]), "quota_per_unit")
		return raw["success"] == true && unit != nil && *unit > 0
	case "/api/v1/model-plaza":
		_, ok := record(raw["data"])["groups"].([]any)
		return ok
	case "/api/v1/channels/available", "/api/v1/groups/available":
		_, ok := raw["data"].([]any)
		return ok
	}
	return false
}

var platformIdentifier = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_-]{0,63}$`)

func safePricePlatform(value string) string {
	if platformIdentifier.MatchString(value) {
		return value
	}
	return ""
}
