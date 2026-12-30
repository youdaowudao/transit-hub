package ai_call

import (
	"encoding/json"
	"errors"
	"io"
	"math/big"
	"strconv"
	"strings"

	"transithub/backend/internal/modules/upstream"
)

type mainObject = map[string]any

// Every projection names its permitted fields and checks their expected JSON
// types. Unknown fields (including entire credentials and diagnostic objects)
// are never copied by a generic traversal.
func mainFields(value any, numbers, stringsAllowed, bools string) mainObject {
	out := mainObject{}
	in, ok := value.(map[string]any)
	if !ok {
		return out
	}
	for _, key := range strings.Fields(numbers) {
		if v, exists := in[key]; exists {
			if mainNumber(v) || v == nil {
				out[key] = v
			}
		}
	}
	for _, key := range strings.Fields(stringsAllowed) {
		if v, exists := in[key]; exists {
			if str, ok := v.(string); ok {
				if upstream.LooksLikeAICredential(str) || strings.ContainsAny(str, "\r\n\x00") || strings.Contains(str, "://") || strings.Contains(str, "?") && strings.Contains(str, "=") {
					continue
				}
				if mainHas("request_id client_request_id upstream_request_id gateway_request_id observed_request_id upstream_task_id task_id run_id", key) && str != "" && !upstream.SafeAIBillingRequestID(str) {
					continue
				}
			}
			if _, ok := v.(string); ok || v == nil {
				out[key] = v
			}
		}
	}
	for _, key := range strings.Fields(bools) {
		if v, exists := in[key]; exists {
			if _, ok := v.(bool); ok || v == nil {
				out[key] = v
			}
		}
	}
	return out
}

func mainNumber(v any) bool {
	switch v.(type) {
	case json.Number, float64, float32, int, int64, int32, uint, uint64, uint32:
		return true
	default:
		return false
	}
}

func mainInteger(v any) (*big.Int, bool) {
	if !mainNumber(v) {
		return nil, false
	}
	var raw string
	switch n := v.(type) {
	case json.Number:
		raw = string(n)
	case int:
		raw = strconv.Itoa(n)
	case int64:
		raw = strconv.FormatInt(n, 10)
	case float64:
		raw = strconv.FormatFloat(n, 'f', -1, 64)
	default:
		return nil, false
	}
	return new(big.Int).SetString(raw, 10)
}

func mainPositiveID(v any) bool {
	n, ok := mainInteger(v)
	return ok && n.Sign() > 0 && n.IsInt64()
}

type mainProjection func(any) mainObject

func mainGet(v any, key string) any {
	if obj, ok := v.(map[string]any); ok {
		return obj[key]
	}
	return nil
}

func mainNested(out mainObject, in any, key string, project mainProjection) {
	if obj, ok := in.(map[string]any); ok {
		if v, exists := obj[key]; exists {
			switch v.(type) {
			case map[string]any:
				out[key] = project(v)
			case nil:
				out[key] = nil
			}
		}
	}
}

func mainIsArray(value any) bool {
	_, ok := value.([]any)
	return ok
}

func mainRows(value any, project mainProjection) []any {
	rows, _ := value.([]any)
	out := make([]any, 0, len(rows))
	for _, row := range rows {
		if _, ok := row.(map[string]any); ok {
			out = append(out, project(row))
		}
	}
	return out
}

func mainRowField(out mainObject, in any, key string, project mainProjection) {
	if obj, ok := in.(map[string]any); ok {
		if v, exists := obj[key]; exists {
			if v == nil {
				out[key] = nil
			} else if _, ok := v.([]any); ok {
				out[key] = mainRows(v, project)
			}
		}
	}
}

func mainValueArray(out mainObject, in any, key string, numbers bool) {
	if obj, ok := in.(map[string]any); ok {
		if value, exists := obj[key]; exists && value == nil {
			out[key] = nil
			return
		}
	}
	value := mainGet(in, key)
	rows, ok := value.([]any)
	if !ok {
		return
	}
	safe := make([]any, 0, len(rows))
	for _, row := range rows {
		if numbers {
			if mainPositiveID(row) {
				safe = append(safe, row)
			}
		} else if val, ok := row.(string); ok && mainModelLabel(val) {
			safe = append(safe, row)
		}
	}
	out[key] = safe
}

func mainNumericKey(key string) bool {
	num, err := strconv.ParseInt(key, 10, 64)
	return err == nil && num > 0 && strconv.FormatInt(num, 10) == key
}

func mainMapRows(out mainObject, in any, key string, numericKeys bool, project mainProjection) {
	values, ok := mainGet(in, key).(map[string]any)
	if !ok {
		return
	}
	safe := mainObject{}
	for id, value := range values {
		if numericKeys && !mainNumericKey(id) || !numericKeys && !mainModelLabel(id) {
			continue
		}
		if _, ok := value.(map[string]any); ok {
			safe[id] = project(value)
		}
	}
	out[key] = safe
}

func mainStringMap(value any) mainObject {
	out := mainObject{}
	if in, ok := value.(map[string]any); ok {
		for key, v := range in {
			if name, ok := v.(string); ok && mainModelLabel(key) && mainModelLabel(name) {
				out[key] = v
			}
		}
	}
	return out
}

func mainNumberMap(value any, numericKeys bool) mainObject {
	out := mainObject{}
	if in, ok := value.(map[string]any); ok {
		for key, v := range in {
			if (numericKeys && mainNumericKey(key) || !numericKeys && mainModelLabel(key)) && mainNumber(v) {
				out[key] = v
			}
		}
	}
	return out
}

func mainNumberMapField(out mainObject, in any, key string, numericKeys bool) {
	if value, ok := mainGet(in, key).(map[string]any); ok {
		out[key] = mainNumberMap(value, numericKeys)
	}
}

func mainPage(value any, project mainProjection) mainObject {
	out := mainFields(value, "total total_records page page_size pages total_pages", "window_start window_end recovery_window_start recovery_as_of", "")
	mainRowField(out, value, "items", project)
	return out
}

const mainAmounts = "requests input_tokens output_tokens cache_creation_tokens cache_read_tokens cache_tokens total_tokens cost actual_cost account_cost"
const mainTimeInfo = "start_date end_date start_time end_time window_start window_end generated_at"
const mainEventIDs = "id user_id api_key_id account_id group_id"
const mainNames = "platform model requested_model upstream_model user_email account_name group_name api_key_name"
const mainEventInfo = "created_at request_id client_request_id " + mainNames

func mainUsageStats(value any) mainObject {
	out := mainFields(value, "total_requests total_input_tokens total_output_tokens total_cache_tokens total_cache_creation_tokens total_cache_read_tokens total_tokens total_cost total_actual_cost total_account_cost average_duration_ms", "", "")
	for _, key := range []string{"endpoints", "upstream_endpoints", "endpoint_paths"} {
		mainRowField(out, value, key, func(v any) mainObject {
			row := mainFields(v, "requests total_tokens cost actual_cost account_cost", "", "")
			mainEndpoint(row, v, "endpoint")
			return row
		})
	}
	return out
}

func mainModelUsage(value any) mainObject {
	return mainFields(value, mainAmounts, "model", "")
}

func mainGroupUsage(value any) mainObject {
	out := mainFields(value, mainAmounts+" group_id cache_hit_rate", "group_name", "")
	total, ok := mainInteger(out["total_tokens"])
	input, i := mainInteger(out["input_tokens"])
	created, c := mainInteger(out["cache_creation_tokens"])
	read, r := mainInteger(out["cache_read_tokens"])
	if _, supplied := out["output_tokens"]; !supplied && ok && i && c && r {
		output := new(big.Int).Sub(total, input)
		output.Sub(output, created).Sub(output, read)
		if output.Sign() >= 0 {
			out["output_tokens"] = json.Number(output.String())
			out["output_tokens_basis"] = "total_tokens - input_tokens - cache_creation_tokens - cache_read_tokens"
		}
	}
	return out
}

func mainCache(value any) mainObject {
	out := mainFields(value, "id requests input_tokens cache_creation_tokens cache_read_tokens cache_hit_rate average_duration_ms upstream_error_count rate_limit_count", "name platform", "schedulable account_exists")
	input, i := mainInteger(out["input_tokens"])
	created, c := mainInteger(out["cache_creation_tokens"])
	read, r := mainInteger(out["cache_read_tokens"])
	if i && c && r {
		denominator := new(big.Int).Add(input, created)
		denominator.Add(denominator, read)
		out["cache_denominator"] = json.Number(denominator.String())
		if denominator.Sign() <= 0 {
			out["cache_hit_rate"] = nil
		}
	}
	return out
}

func mainUsersBreakdown(call mainReadCall, value any) mainObject {
	out := mainFields(value, "", "start_date end_date", "")
	rows, _ := mainGet(value, "users").([]any)
	safe := mainRows(rows, func(v any) mainObject { return mainFields(v, mainAmounts+" user_id", "email", "") })
	out["users"] = safe
	limit, _ := strconv.Atoi(call.Query.Get("limit"))
	if limit == 0 {
		limit = 50
	}
	out["top_limit"] = limit
	out["hit_limit"] = len(rows) >= limit
	allValid := len(safe) == len(rows)
	unique := make(map[string]bool)
	for _, row := range safe {
		id := row.(mainObject)["user_id"]
		n, ok := mainInteger(id)
		if !ok || !mainPositiveID(id) {
			allValid = false
			continue
		}
		unique[n.String()] = true
	}
	if call.Projection == "activeUsers" {
		if allValid && len(unique) == len(rows) && len(rows) < limit {
			out["active_users"] = len(unique)
		} else {
			out["active_users"] = nil
			out["active_users_lower_bound"] = len(unique)
		}
	}
	return out
}

func mainEndpoint(out mainObject, in any, key string) {
	v := mainGet(in, key)
	if v == nil {
		if obj, ok := in.(map[string]any); ok {
			if _, exists := obj[key]; exists {
				out[key] = nil
			}
		}
		return
	}
	path, ok := v.(string)
	if !ok {
		return
	}
	// These are the canonical endpoint constants understood by Sub2API.
	// Unknown paths can contain account-specific or request-specific text.
	if mainHas("/v1/models /v1/messages/count_tokens /v1/realtime /v1/images/batches/models /backend-api/codex/models /backend-api/codex/responses /backend-api/codex/realtime/calls /v1/messages /v1/systemone /v1/chat/completions /v1/embeddings /v1/audio/speech /v1/alpha/search /v1/responses /v1/responses/compact /v1/responses/input_tokens /v1/images/generations /v1/images/edits /v1/images/tasks /v1/videos/generations /v1/videos/edits /v1/videos/extensions /v1/videos /v1/files /api/v3/contents/generations/tasks /v1beta/models /v1beta/cachedContents /v1internal:streamGenerateContent", path) {
		out[key] = path
	}
}

func mainError(value any) mainObject {
	out := mainFields(value, mainEventIDs+" status_code resolved_by_user_id client_status_code upstream_status_code request_type representative_id recovery_candidate_id count user_count api_key_count", mainEventInfo+" severity phase type error_owner error_source record_category first_at last_at resolved_at resolved_by_user_name recovery_candidate_at", "resolved stream api_key_deleted is_request_error is_upstream_error has_unknown_user has_unknown_api_key")
	for _, key := range []string{"request_path", "inbound_endpoint", "upstream_endpoint"} {
		mainEndpoint(out, value, key)
	}
	mainIP(out, value, "client_ip single_client_ip")
	mainText(out, value, "message user_agent single_user_agent")
	return out
}

func mainRecovery(value any) mainObject {
	return mainFields(value, "", "state latest_error_at threshold_error_at recovered_at", "ever_high_risk")
}

func mainErrorRecord(value any) mainObject {
	out := mainError(value)
	for k, v := range mainFields(value, "client_ip_count user_agent_count", "", "has_unknown_client_ip has_unknown_user_agent") {
		out[k] = v
	}
	mainNested(out, value, "representative", mainError)
	mainNested(out, value, "single_user", func(v any) mainObject { return mainFields(v, "id", "email", "") })
	mainNested(out, value, "single_api_key", func(v any) mainObject { return mainFields(v, "id", "name", "deleted") })
	mainNested(out, value, "recovery", mainRecovery)
	mainDTOUnknown(out, value, "recovery_scope_key request_path inbound_endpoint upstream_endpoint message user_agent single_user_agent client_ip single_client_ip")
	return out
}

func mainAdminDiagnostic(value any) mainObject {
	kind, _ := mainGet(value, "kind").(string)
	if !mainHas("routing_selection stream_missing_terminal stream_eof stream_reset", kind) {
		return nil
	}
	if kind != "routing_selection" {
		return mainObject{"kind": kind}
	}
	pool, valid := mainInteger(mainGet(value, "pool"))
	if !valid || pool.Sign() < 0 {
		return nil
	}
	out := mainFields(value, "pool", "kind", "partial")
	filtered := mainObject{}
	for _, key := range strings.Fields("excluded runtime_blocked model_not_supported not_schedulable model_rate_limited capability_mismatch transport_incompatible compact_unsupported ineligible auto_upstream_cooldown shadow_parent_unhealthy proxy_stream_quarantined quota_auto_pause quota_auto_pause_5h quota_auto_pause_7d platform_mismatch channel_restricted channel_upstream_restricted") {
		value := mainGet(mainGet(value, "filtered"), key)
		if n, ok := mainInteger(value); ok && n.Sign() >= 0 {
			filtered[key] = value
		}
	}
	if len(filtered) > 0 {
		out["filtered"] = filtered
	}
	return out
}

func mainErrorDetail(value any) mainObject {
	out := mainError(value)
	for k, v := range mainFields(value, "auth_latency_ms routing_latency_ms upstream_latency_ms response_latency_ms time_to_first_token_ms duration_ms", "", "is_business_limited") {
		out[k] = v
	}
	if raw, ok := mainGet(value, "upstream_errors").(string); ok && raw != "" {
		decoder := json.NewDecoder(strings.NewReader(raw))
		decoder.UseNumber()
		var attempts []any
		if decoder.Decode(&attempts) == nil && decoder.Decode(new(any)) == io.EOF {
			out["upstream_errors"] = mainRows(attempts, mainUpstreamAttempt)
		}
	} else if attempts, ok := mainGet(value, "upstream_errors").([]any); ok {
		out["upstream_errors"] = mainRows(attempts, mainUpstreamAttempt)
	}
	if diag := mainAdminDiagnostic(mainGet(value, "admin_diagnostic")); diag != nil {
		out["admin_diagnostic"] = diag
	}
	mainText(out, value, "upstream_error_message upstream_error_detail")
	mainNested(out, value, "request_observation", mainRequestObservation)
	mainNested(out, value, "async_task", mainAsyncTask)
	mainDTOUnknown(out, value, "error_body api_key_prefix upstream_errors upstream_error_message upstream_error_detail message client_ip user_agent request_path inbound_endpoint upstream_endpoint admin_diagnostic")
	return out
}

// The usage DTO emits a nullable map[string]int. A map with malformed
// counts must not be mistaken for a valid empty map.
func mainImageSizes(out mainObject, value any) {
	const field = "image_size_breakdown"
	in, _ := value.(mainObject)
	raw, ok := in[field]
	if !ok {
		return
	}
	if raw == nil {
		out[field] = nil
		return
	}
	sizes, ok := raw.(mainObject)
	if !ok {
		return
	} // mainDTOUnknown reports the unexpected shape.
	counts := mainObject{}
	for key, n := range sizes {
		if size, ok := mainInteger(n); ok && size.IsInt64() && size.Sign() >= 0 && mainModelLabel(key) {
			counts[key] = n
		}
	}
	out[field] = counts
	if len(counts) != len(sizes) {
		out["invalid_fields"] = []string{field}
	}
}

func mainUsageDetail(value any) mainObject {
	out := mainFields(value, mainEventIDs+" subscription_id channel_id "+mainAmounts+" cache_creation_5m_tokens cache_creation_1h_tokens cache_creation_30m_tokens cache_creation_12h_tokens input_cost output_cost cache_creation_cost cache_read_cost total_cost rate_multiplier account_rate_multiplier account_stats_cost billing_type duration_ms first_token_ms image_count image_input_tokens image_input_cost image_output_tokens image_output_cost", "created_at request_id model response_model upstream_model upstream_response_model model_mapping_chain upstream_request_id service_tier reasoning_effort upstream_reasoning_effort request_type billing_mode billing_tier image_size image_input_size image_output_size image_size_source media_type", "long_context_billing_applied stream openai_ws_mode native_compaction_v2 upstream_model_mismatch cache_ttl_overridden")
	mainEndpoint(out, value, "inbound_endpoint")
	mainEndpoint(out, value, "upstream_endpoint")
	mainImageSizes(out, value)
	mainNested(out, value, "user", func(v any) mainObject { return mainFields(v, "id", "email username status", "") })
	mainNested(out, value, "api_key", mainKey)
	mainNested(out, value, "group", func(v any) mainObject { return mainFields(v, "id rate_multiplier", "name platform status", "") })
	mainNested(out, value, "account", func(v any) mainObject { return mainFields(v, "id", "name platform type", "") })
	mainIP(out, value, "ip_address")
	mainText(out, value, "user_agent")
	if id, ok := mainGet(value, "session_id").(string); ok && mainSessionID(id) {
		out["session_id"] = id
	}
	mainNested(out, value, "request_observation", mainRequestObservation)
	mainNested(out, value, "subscription", mainSubscription)
	mainDTOUnknown(out, value, "ip_address user_agent session_id inbound_endpoint upstream_endpoint error_body upstream_request_id")
	return out
}

func mainUser(value any, balance bool) mainObject {
	numbers := "id concurrency rpm_limit current_concurrency"
	if balance {
		numbers += " balance frozen_balance total_recharged"
	}
	out := mainFields(value, numbers, "email username role status created_at updated_at deleted_at last_active_at last_used_at", "restrict_public_groups")
	mainValueArray(out, value, "allowed_groups", true)
	mainNumberMapField(out, value, "group_rates", true)
	mainText(out, value, "notes")
	mainRowField(out, value, "subscriptions", mainSubscription)
	for k, v := range mainFields(value, "enterprise_id", "enterprise_role enterprise_name enterprise_short_name", "company_disabled owner_api_disabled") {
		out[k] = v
	}
	mainNested(out, value, "company_info", mainTypedFields("members", "", "disabled owner_api_disabled", "", ""))
	mainNested(out, value, "enterprise_group_access", func(v any) mainObject {
		access := mainFields(v, "", "", "restricted")
		for _, name := range []string{"member_groups", "company_groups"} {
			mainValueArray(access, v, name, true)
		}
		return access
	})
	if balance {
		mainNested(out, value, "enterprise_daily", mainTypedFields("daily_limit daily_used held", "", "", "", ""))
	}
	mainDTOUnknown(out, value, "api_keys enterprise_daily balance frozen_balance total_recharged balance_notify_enabled balance_notify_threshold_type balance_notify_threshold balance_notify_extra_emails notes")
	return out
}

func mainKey(value any) mainObject {
	out := mainFields(value, "id user_id group_id quota quota_used current_concurrency rate_limit_5h rate_limit_1d rate_limit_7d usage_5h usage_1d usage_7d", "name status last_used_at expires_at created_at updated_at window_5h_start window_1d_start window_7d_start reset_5h_at reset_1d_at reset_7d_at", "deleted")
	if app, ok := mainGet(value, "assistant_app").(string); ok && (app == "" || mainHas("codex image", app)) {
		out["assistant_app"] = app
	}
	if masked := upstream.MaskAIKey(mainGet(value, "key")); masked != "" {
		out["masked_key"] = masked
	}
	mainIP(out, value, "last_used_ip")
	mainIPList(out, value, "ip_whitelist")
	mainIPList(out, value, "ip_blacklist")
	mainNested(out, value, "user", func(v any) mainObject { return mainFields(v, "id", "email username status", "") })
	mainNested(out, value, "group", func(v any) mainObject {
		return mainFields(v, "id rate_multiplier", "name platform status subscription_type", "")
	})
	mainDTOUnknown(out, value, "key last_used_ip ip_whitelist ip_blacklist")
	return out
}

func mainSubscription(value any) mainObject {
	out := mainFields(value, "id user_id group_id assigned_by daily_usage_usd weekly_usage_usd monthly_usage_usd", "starts_at expires_at status daily_window_start weekly_window_start monthly_window_start created_at updated_at revoked_at assigned_at", "")
	mainText(out, value, "notes")
	mainNested(out, value, "user", func(v any) mainObject { return mainFields(v, "id concurrency rpm_limit", "email username status", "") })
	mainNested(out, value, "group", func(v any) mainObject {
		return mainFields(v, "id rate_multiplier daily_limit_usd weekly_limit_usd monthly_limit_usd", "name platform status subscription_type", "")
	})
	mainNested(out, value, "assigned_by_user", func(v any) mainObject { return mainFields(v, "id", "email username status", "") })
	mainDTOUnknown(out, value, "notes")
	return out
}

func mainPricing(value any) mainObject {
	out := mainFields(value, "id channel_id input_price output_price cache_write_price cache_write_1h_price cache_write_12h_price cache_read_price fast_multiplier flex_multiplier ultrafast_multiplier image_input_price image_output_price per_request_price", "platform billing_mode created_at updated_at", "found")
	mainValueArray(out, value, "models", false)
	mainNumberMapField(out, value, "reasoning_effort_multipliers", false)
	mainRowField(out, value, "intervals", func(v any) mainObject {
		row := mainFields(v, "id pricing_id min_tokens max_tokens input_price output_price cache_write_price cache_write_1h_price cache_write_12h_price cache_read_price input_multiplier output_multiplier cache_write_multiplier cache_read_multiplier per_request_price sort_order", "tier_label created_at updated_at", "")
		mainDTOUnknown(row, v, "")
		return row
	})
	mainNested(out, value, "time_pricing", func(v any) mainObject {
		row := mainFields(v, "", "timezone", "weekdays_only")
		mainRowField(row, v, "periods", func(v any) mainObject { return mainFields(v, "multiplier", "start_time end_time", "") })
		return row
	})
	mainRowField(out, value, "video_rules", func(v any) mainObject {
		return mainFields(v, "min_seconds max_seconds price reference_price", "resolution unit reference_billing_mode", "has_reference_video")
	})
	mainDTOUnknown(out, value, "")
	return out
}

func mainGroup(value any) mainObject {
	out := mainFields(value, "id sort_order rate_multiplier daily_limit_usd weekly_limit_usd monthly_limit_usd image_rate_multiplier batch_image_discount_multiplier batch_image_hold_multiplier video_rate_multiplier peak_rate_multiplier image_price_1k image_price_2k image_price_4k image_price_8k video_price_480p video_price_720p video_price_1080p web_search_price_per_call search_price_per_1k audio_realtime_price_per_min audio_tts_price_per_million_chars audio_stt_price_per_hour fallback_group_id fallback_group_id_on_invalid_request rpm_limit profit_min_margin profit_safety_buffer account_count active_account_count rate_limited_account_count", "name platform status subscription_type peak_start peak_end default_mapped_model max_reasoning_effort max_reasoning_effort_over_limit created_at updated_at", "is_exclusive long_context_pricing_enabled allow_image_generation allow_batch_image_generation image_count_billing image_rate_independent video_rate_independent peak_rate_enabled claude_code_only allow_messages_dispatch allow_live require_oauth_only require_privacy_set force_openai_fast force_openai_ultrafast free_openai_fast profit_control_enabled model_routing_enabled")
	mainValueArray(out, value, "model_routing_order", false)
	mainValueArray(out, value, "supported_model_scopes", false)
	mainNested(out, value, "model_allowlist", func(v any) mainObject {
		row := mainFields(v, "", "", "enabled")
		mainValueArray(row, v, "models", false)
		return row
	})
	mainRowField(out, value, "model_pricing", mainPricing)
	if routes, ok := mainGet(value, "model_routing").(map[string]any); ok {
		result := mainObject{}
		for model, ids := range routes {
			if !mainModelLabel(model) {
				continue
			}
			row := mainObject{}
			mainValueArray(row, mainObject{"ids": ids}, "ids", true)
			if safe, exists := row["ids"]; exists {
				result[model] = safe
			}
		}
		out["model_routing"] = result
	}
	if prices, ok := mainGet(value, "video_model_prices").(map[string]any); ok {
		result := mainObject{}
		for model, val := range prices {
			if !mainModelLabel(model) {
				continue
			}
			if _, valid := val.(map[string]any); valid {
				result[model] = mainNumberMap(val, false)
			}
		}
		out["video_model_prices"] = result
	}
	mainRowField(out, value, "account_groups", func(v any) mainObject { return mainFields(v, "account_id group_id priority", "created_at", "") })
	mainText(out, value, "description")
	for k, v := range mainFields(value, "", "display_category", "mcp_xml_inject") {
		out[k] = v
	}
	mainRowField(out, value, "reasoning_effort_mappings", func(v any) mainObject { return mainFields(v, "", "from to match_type model", "") })
	mainNested(out, value, "messages_dispatch_model_config", func(v any) mainObject {
		row := mainFields(v, "", "opus_mapped_model sonnet_mapped_model haiku_mapped_model", "")
		if mapping, ok := mainGet(v, "exact_model_mappings").(map[string]any); ok {
			row["exact_model_mappings"] = mainStringMap(mapping)
		}
		return row
	})
	mainNested(out, value, "codex_models_manifest_config", func(v any) mainObject {
		row := mainFields(v, "", "", "enabled fallback_to_scheduler keep_hidden_auto_modes")
		mainValueArray(row, v, "account_ids", true)
		return row
	})
	mainNested(out, value, "video_pricing_comparison", mainVideoQuoteGroup)
	mainDTOUnknown(out, value, "description display_icon i18n")
	return out
}

func mainAccount(value any) mainObject {
	out := mainFields(value, "id concurrency load_factor priority rate_multiplier expires_at window_cost_limit window_cost_sticky_reserve max_sessions session_idle_timeout_minutes base_rpm rpm_sticky_buffer quota_limit quota_used quota_daily_limit quota_daily_used quota_weekly_limit quota_weekly_used current_concurrency", "name platform type status last_used_at created_at updated_at schedule_resume_at rate_limited_at rate_limit_reset_at overload_until temp_unschedulable_until session_window_start session_window_end session_window_status rpm_strategy quota_dimension quota_daily_reset_at quota_weekly_reset_at", "schedulable auto_pause_on_expired cache_ttl_override_enabled")
	mainValueArray(out, value, "group_ids", true)
	mainRowField(out, value, "account_groups", func(v any) mainObject { return mainFields(v, "account_id group_id priority", "created_at", "") })
	// Sub2API's shallow account DTO already redacts credentials. The model
	// mapping is a documented routing configuration in that DTO.
	if mapping, ok := mainGet(mainGet(value, "credentials"), "model_mapping").(map[string]any); ok {
		out["model_mapping"] = mainStringMap(mapping)
	}
	if pass, ok := mainGet(mainGet(value, "extra"), "openai_passthrough").(bool); ok {
		out["openai_passthrough"] = pass
	} else if pass, ok := mainGet(mainGet(value, "extra"), "openai_oauth_passthrough").(bool); ok {
		out["openai_passthrough"] = pass
	}
	for k, v := range mainFields(value, "proxy_id proxy_fallback_origin_id parent_account_id tls_fingerprint_profile_id quota_daily_reset_hour quota_weekly_reset_day quota_weekly_reset_hour quota_notify_daily_threshold quota_notify_weekly_threshold quota_notify_total_threshold current_window_cost active_sessions current_rpm saved_whitelist_testable_count", "proxy_fallback_origin_name parent_email parent_plan_type parent_privacy_mode parent_subscription_expires_at user_msg_queue_mode cache_ttl_override_target quota_daily_reset_mode quota_weekly_reset_mode quota_reset_timezone", "enable_tls_fingerprint session_id_masking_enabled custom_base_url_enabled quota_notify_daily_enabled quota_notify_weekly_enabled quota_notify_total_enabled scheduled_test_enabled") {
		out[k] = v
	}
	mainText(out, value, "notes error_message temp_unschedulable_reason")
	mainNested(out, value, "proxy", mainProxy)
	mainNested(out, value, "today_stats", mainWindowStats)
	mainNested(out, value, "window_stats", mainWindowStats)
	mainNested(out, value, "cache_hit_rate_stats", mainCache)
	mainNested(out, value, "running_summary", mainRunningSummary)
	mainNested(out, value, "scheduler_score", mainSchedulerScore)
	mainRowField(out, value, "scheduler_scores", mainSchedulerScore)
	mainRowField(out, value, "video_pricing_comparison", mainVideoQuoteGroup)
	mainRowField(out, value, "groups", func(v any) mainObject { return mainFields(v, "id rate_multiplier", "name platform status", "") })
	mainAccountConfig(out, value)
	mainDTOUnknown(out, value, "credentials credentials_status api_key_suffix extra custom_base_url parent_chatgpt_account_id grok_model_diagnostics notes error_message temp_unschedulable_reason gemini_fallback_runtime")
	return out
}

func mainChannel(value any) mainObject {
	out := mainFields(value, "id", "name status billing_model_source created_at updated_at", "restrict_models apply_pricing_to_account_stats")
	mainValueArray(out, value, "group_ids", true)
	mainRowField(out, value, "model_pricing", mainPricing)
	if mapping, ok := mainGet(value, "model_mapping").(map[string]any); ok {
		result := mainObject{}
		for platform, v := range mapping {
			if !mainModelLabel(platform) {
				continue
			}
			if _, ok := v.(map[string]any); ok {
				result[platform] = mainStringMap(v)
			}
		}
		out["model_mapping"] = result
	}
	mainRowField(out, value, "account_stats_pricing_rules", func(v any) mainObject {
		row := mainFields(v, "id", "name", "")
		mainValueArray(row, v, "group_ids", true)
		mainValueArray(row, v, "account_ids", true)
		mainRowField(row, v, "pricing", mainPricing)
		return row
	})
	mainText(out, value, "description")
	if orders, ok := mainGet(value, "model_mapping_order").(map[string]any); ok {
		out["model_mapping_order"] = mainModelOrders(orders)
	}
	mainNested(out, value, "features_config", func(v any) mainObject { return mainFields(v, "", "", "expose_response_model") })
	mainDTOUnknown(out, value, "description features")
	return out
}

func mainVideoTask(value any) mainObject {
	out := mainFields(value, "user_id group_id account_id seconds progress hold_amount charged_amount refunded_amount upstream_cost profit", "task_id user_email user_name account_name group_name model upstream_model resolution display_stage status generation_status billing_state failure_reason created_at sent_at updated_at settled_at storage_state storage_due_at", "account_deleted risk storage_expired")
	if id, ok := mainGet(value, "api_key_id").(string); ok && mainNumericKey(id) {
		out["api_key_id"] = id
	}
	if mainPositiveID(mainGet(value, "api_key_id")) {
		out["api_key_id"] = mainGet(value, "api_key_id")
	}
	mainNested(out, value, "billing", func(v any) mainObject {
		return mainFields(v, "", "state maximum_amount charged_amount refunded_amount basis reference_seconds", "")
	})
	mainNested(out, value, "upstream_charge_check", func(v any) mainObject {
		return mainFields(v, "", "checked_at quota quota_per_unit display_type ratio_checked_at amount", "below_display_precision")
	})
	mainNested(out, value, "billing_check", func(v any) mainObject {
		row := mainFields(v, "", "state", "can_review")
		mainValueArray(row, v, "flags", false)
		project := func(v any) mainObject {
			x := mainFields(v, "coverage adjustment_count", "estimated_at_quantity maximum_estimate net_cost cost_difference actual_profit estimated_profit stats_cost stats_cost_source cost_source net_quality fixed_estimate basis reference_seconds checked_at outcome reason quota expected_qpu observed_qpu unit_factor candidate_total upstream_version shape", "")
			mainValueArray(x, v, "flags", false)
			if micro, ok := mainGet(v, "micro").(map[string]any); ok {
				signs := mainObject{}
				for _, key := range strings.Fields("estimated_at_quantity maximum_estimate net_cost cost_difference actual_profit estimated_profit stats_cost") {
					if sign, ok := micro[key].(string); ok && (sign == "+" || sign == "-") {
						signs[key] = sign
					}
				}
				x["micro"] = signs
			}
			return x
		}
		mainNested(row, v, "settlement", project)
		mainNested(row, v, "review", func(v any) mainObject {
			x := mainObject{}
			mainNested(x, v, "last_attempt", project)
			mainNested(x, v, "last_success", project)
			mainNested(x, v, "last_verified_reference", func(v any) mainObject { return mainFields(v, "", "checked_at reference_seconds", "") })
			return x
		})
		return row
	})
	for k, v := range mainFields(value, "storage_size storage_attempts retention_expires_at", "upstream_task_id", "storage_versioned has_upstream_diagnostic upstream_diagnostic_unreadable") {
		out[k] = v
	}
	mainText(out, value, "failure_message storage_error")
	mainNested(out, value, "upstream_status_ids", func(v any) mainObject {
		row := mainObject{}
		for _, key := range []string{"id", "task_id"} {
			mainNested(row, v, key, func(v any) mainObject {
				ids := mainObject{}
				for _, name := range []string{"first", "latest"} {
					if id, ok := mainGet(v, name).(string); ok && upstream.SafeAIBillingRequestID(id) {
						ids[name] = id
					}
				}
				return ids
			})
		}
		return row
	})
	mainDTOUnknown(out, value, "failure_message storage_error upstream_diagnostic api_key_id upstream_task_id credential_fingerprint")
	return out
}

func mainRate(value any) mainObject { return mainFields(value, "current peak avg", "", "") }

func mainOpsOverview(value any) mainObject {
	out := mainFields(value, "group_id health_score success_count error_count_total business_limited_count error_count_sla request_count_total request_count_sla token_consumed sla error_rate upstream_error_rate upstream_error_count_excl_429_529 upstream_429_count upstream_529_count", "start_time end_time platform", "")
	mainNested(out, value, "qps", mainRate)
	mainNested(out, value, "tps", mainRate)
	mainNested(out, value, "output_tps", func(v any) mainObject { return mainFields(v, "p5 p10 p50 avg sample_count", "", "") })
	for _, key := range []string{"duration", "ttft"} {
		mainNested(out, value, key, func(v any) mainObject { return mainFields(v, "p50_ms p90_ms p95_ms p99_ms avg_ms max_ms", "", "") })
	}
	mainNested(out, value, "system_metrics", func(v any) mainObject {
		return mainFields(v, "id window_minutes cpu_usage_percent memory_used_mb memory_total_mb memory_usage_percent db_max_open_conns redis_pool_size redis_conn_total redis_conn_idle db_conn_active db_conn_idle db_conn_waiting goroutine_count concurrency_queue_depth account_switch_count", "created_at", "db_ok redis_ok")
	})
	mainRowField(out, value, "job_heartbeats", func(v any) mainObject {
		return mainFields(v, "last_duration_ms", "job_name last_run_at last_success_at last_error_at updated_at", "")
	})
	return out
}

func mainThroughput(value any) mainObject {
	out := mainFields(value, "", "bucket", "")
	row := func(v any) mainObject {
		return mainFields(v, "group_id request_count token_consumed switch_count qps tps", "bucket_start platform group_name", "")
	}
	mainRowField(out, value, "points", row)
	mainRowField(out, value, "by_platform", row)
	mainRowField(out, value, "top_groups", row)
	if groups, ok := mainGet(value, "top_groups").([]any); ok {
		out["top_groups_limit"] = 10
		out["top_groups_hit_limit"] = len(groups) >= 10
	}
	return out
}

func mainErrorTrend(value any) mainObject {
	out := mainFields(value, "", "bucket", "")
	mainRowField(out, value, "points", func(v any) mainObject {
		return mainFields(v, "error_count_total business_limited_count error_count_sla upstream_error_count_excl_429_529 upstream_429_count upstream_529_count", "bucket_start", "")
	})
	return out
}

func mainDashboard(value any) mainObject {
	out := mainFields(value, "", "generated_at start_date end_date granularity trend_unavailable_reason", "")
	mainNested(out, value, "stats", func(v any) mainObject {
		row := mainFields(v, "total_users today_new_users active_users hourly_active_users total_api_keys active_api_keys total_accounts normal_accounts error_accounts ratelimit_accounts overload_accounts total_requests total_input_tokens total_output_tokens total_cache_creation_tokens total_cache_read_tokens total_tokens total_cost total_actual_cost total_account_cost today_requests today_input_tokens today_output_tokens today_cache_creation_tokens today_cache_read_tokens today_tokens today_cost today_actual_cost today_account_cost average_duration_ms today_average_duration_ms rpm tpm uptime", "stats_updated_at", "stats_stale")
		mainNested(row, v, "connection_usage", func(v any) mainObject { return mainFields(v, "ws_users http_users", "window_end", "") })
		return row
	})
	mainRowField(out, value, "trend", func(v any) mainObject {
		return mainFields(v, mainAmounts+" image_requests image_tokens video_requests video_tokens", "date", "")
	})
	mainRowField(out, value, "models", mainModelUsage)
	mainRowField(out, value, "groups", mainGroupUsage)
	mainRowField(out, value, "users_trend", func(v any) mainObject {
		return mainFields(v, "user_id requests tokens cost actual_cost", "date email username", "")
	})
	mainNested(out, value, "pricing_anomalies", func(v any) mainObject {
		row := mainFields(v, "", "as_of timezone", "")
		for _, key := range []string{"today", "yesterday"} {
			mainNested(row, v, key, func(day any) mainObject {
				data := mainFields(day, "", "date", "")
				mainRowField(data, day, "items", func(item any) mainObject {
					return mainFields(item, "group_id count", "pricing_model group_name last_seen", "")
				})
				return data
			})
		}
		return row
	})
	return out
}

// projectMainRead accepts a decoded response envelope from the trusted reader.
// It never uses the upstream envelope's message or returns the envelope itself.
func projectMainRead(call mainReadCall, envelope map[string]any) (any, error) {
	code, valid := mainInteger(envelope["code"])
	if !valid || code.Sign() != 0 {
		return nil, errors.New("主站业务读取没有返回成功状态，请检查工作区连接及权限后重试。")
	}
	value, exists := envelope["data"]
	if !exists || value == nil {
		return nil, errors.New("主站未返回可用业务数据，请检查对应接口后重试。")
	}
	if call.Projection == "requestDiagnostic" {
		return projectDiagnostic(call, value)
	}
	if result, handled, err := projectNativeMain(call, value); handled {
		return result, err
	}
	_, isObject := value.(map[string]any)
	_, isArray := value.([]any)
	arrayProjection := mainHas("capacity userPicker keyPicker", call.Projection)
	if arrayProjection && !isArray || !arrayProjection && !isObject {
		return nil, errors.New("主站业务数据格式无法识别，请检查接口版本。")
	}
	// The existing aggregate and page envelopes have explicit collection fields.
	// A successful zero-row result must remain distinguishable from a changed schema.
	collection := ""
	switch call.Projection {
	case "caddyErrorRecords", "caddyUsage", "errorRecords", "errorList", "requests", "systemLogs", "usageDetails", "keys", "catalogGroups", "catalogAccounts", "channels", "tasks", "performance":
		collection = "items"
	case "models", "candidates":
		collection = "models"
	case "groupsUsage":
		collection = "groups"
	case "activeUsers", "usersBreakdown":
		collection = "users"
	}
	if collection != "" {
		rows, exists := value.(map[string]any)[collection]
		if !exists || (rows != nil && !mainIsArray(rows)) {
			return nil, errors.New("主站未返回预期的记录列表，请检查接口版本。")
		}
	}
	if call.Projection == "usageStats" && !mainNumber(mainGet(value, "total_requests")) {
		return nil, errors.New("主站未返回预期的统计字段，请检查接口版本。")
	}
	switch call.Projection {
	case "opsSnapshot":
		out := mainFields(value, "", "generated_at", "")
		mainNested(out, value, "overview", mainOpsOverview)
		mainNested(out, value, "throughput_trend", mainThroughput)
		mainNested(out, value, "error_trend", mainErrorTrend)
		return out, nil
	case "opsOverview":
		return mainOpsOverview(value), nil
	case "latency":
		out := mainFields(value, "group_id total_requests", "start_time end_time platform", "")
		mainRowField(out, value, "buckets", func(v any) mainObject { return mainFields(v, "count", "range", "") })
		return out, nil
	case "errorDistribution":
		out := mainFields(value, "total", "", "")
		mainRowField(out, value, "items", func(v any) mainObject { return mainFields(v, "status_code total sla business_limited", "", "") })
		return out, nil
	case "dashboard", "groupsSnapshot":
		return mainDashboard(value), nil
	case "capacity":
		return mainRows(value, func(v any) mainObject {
			return mainFields(v, "group_id concurrency_used concurrency_max sessions_used sessions_max rpm_used rpm_max", "", "")
		}), nil
	case "availability", "concurrency":
		out := mainFields(value, "", "timestamp", "enabled running_available")
		project := func(v any) mainObject {
			return mainFields(v, "group_id account_id current_in_use max_capacity load_percentage waiting_in_queue running_count total_accounts available_count rate_limit_count error_count rate_limit_remaining_sec overload_remaining_sec", "platform group_name account_name status rate_limit_reset_at overload_until temp_unschedulable_until", "observation_only is_available is_rate_limited is_overloaded has_error")
		}
		mainMapRows(out, value, "platform", false, project)
		mainMapRows(out, value, "group", true, project)
		mainMapRows(out, value, "account", true, project)
		return out, nil
	case "realtime":
		out := mainFields(value, "", "timestamp", "enabled")
		mainNested(out, value, "summary", func(v any) mainObject {
			row := mainFields(v, "group_id", "window start_time end_time platform", "")
			mainNested(row, v, "qps", mainRate)
			mainNested(row, v, "tps", mainRate)
			return row
		})
		return out, nil
	case "caddyErrorRecords":
		return mainPage(value, func(v any) mainObject { return mainCaddyEvidence(v, "error") }), nil
	case "caddyUsage":
		return mainPage(value, func(v any) mainObject { return mainCaddyEvidence(v, call.Projection) }), nil
	case "errorRecords":
		out := mainPage(value, mainErrorRecord)
		mainMapRows(out, value, "recovery", true, mainRecovery)
		if reason, ok := mainGet(value, "recovery_error").(string); ok && mainHas("timeout unavailable", reason) {
			out["recovery_error"] = reason
		}
		return out, nil
	case "errorList":
		return mainPage(value, mainError), nil
	case "errorDetail":
		return mainErrorDetail(value), nil
	case "requestCount":
		count, ok := mainInteger(mainGet(value, "total"))
		if !ok || count.Sign() < 0 {
			return nil, errors.New("主站未返回有效的终态请求总数")
		}
		return mainObject{"kind": call.Query.Get("kind"), "total": json.Number(count.String())}, nil
	case "requests":
		return mainPage(value, func(v any) mainObject {
			row := mainFields(v, mainEventIDs+" duration_ms first_token_ms status_code error_id", mainEventInfo+" kind phase severity", "stream")
			mainText(row, v, "message")
			return row
		}), nil
	case "systemLogs":
		return mainPage(value, mainSystemLog), nil
	case "usageStats":
		return mainUsageStats(value), nil
	case "models":
		out := mainFields(value, "", "start_date end_date", "")
		mainRowField(out, value, "models", mainModelUsage)
		out["model_source"] = call.Query.Get("model_source")
		return out, nil
	case "groupsUsage":
		out := mainFields(value, "", "start_date end_date", "")
		mainRowField(out, value, "groups", mainGroupUsage)
		return out, nil
	case "activeUsers", "usersBreakdown":
		return mainUsersBreakdown(call, value), nil
	case "performance":
		out := mainFields(value, "", mainTimeInfo+" error_state", "")
		mainRowField(out, value, "items", mainCache)
		out["model_filter_source"] = "requested"
		out["coverage_note"] = "requests 为已记录用量请求，upstream_error_count/rate_limit_count 为错误事件；客户端终态请求成功率请使用 usage/successRate。当前调度状态不代表历史可用性。日历日截至生成或取数时。"
		return out, nil
	case "accountToday", "userToday", "keyToday":
		out := mainObject{}
		mainMapRows(out, value, "stats", true, func(v any) mainObject {
			row := mainFields(v, "account_id user_id api_key_id requests tokens cost standard_cost actual_cost user_cost upstream_errors today_actual_cost total_actual_cost", "", "")
			mainRowField(row, v, "by_platform", func(v any) mainObject { return mainFields(v, "today_actual_cost total_actual_cost", "platform", "") })
			return row
		})
		return out, nil
	case "usageDetails":
		out := mainPage(value, mainUsageDetail)
		out["total_is_exact"] = call.Query.Get("exact_total") == "true"
		return out, nil
	case "user", "userBalance":
		return mainUser(value, call.Projection == "userBalance"), nil
	case "keys":
		return mainPage(value, mainKey), nil
	case "userPicker", "keyPicker":
		if !isArray {
			return nil, errors.New("主站搜索结果格式无法识别，请检查接口版本。")
		}
		rows := mainRows(value, func(v any) mainObject { return mainFields(v, "id user_id", "email name", "deleted") })
		return mainObject{"items": rows, "limit": 30, "hit_limit": len(value.([]any)) >= 30}, nil
	case "userRPM":
		out := mainFields(value, "user_rpm_used user_rpm_limit", "", "")
		mainRowField(out, value, "per_group", func(v any) mainObject { return mainFields(v, "group_id used limit", "group_name source", "") })
		return out, nil
	case "quotas":
		out := mainObject{}
		mainRowField(out, value, "platform_quotas", func(v any) mainObject {
			return mainFields(v, "daily_usage_usd daily_limit_usd weekly_usage_usd weekly_limit_usd monthly_usage_usd monthly_limit_usd", "platform daily_window_start daily_window_resets_at weekly_window_start weekly_window_resets_at monthly_window_start monthly_window_resets_at", "")
		})
		return out, nil
	case "catalogGroups":
		return mainPage(value, mainGroup), nil
	case "group":
		return mainGroup(value), nil
	case "catalogAccounts":
		return mainAccountPage(value), nil
	case "account":
		return mainAccount(value), nil
	case "candidates":
		out := mainObject{}
		mainValueArray(out, value, "models", false)
		return out, nil
	case "defaultPricing":
		return mainPricing(value), nil
	case "channel":
		return mainChannel(value), nil
	case "channels":
		return mainPage(value, mainChannel), nil
	case "tasks":
		return mainPage(value, mainVideoTask), nil
	default:
		return nil, errors.New("主站查询视图的数据字段尚未支持，请检查当前版本。")
	}
}
