package ai_call

import (
	"net/url"
	"strings"

	"transithub/backend/internal/modules/upstream"
)

func mainWindowStats(value any) mainObject {
	return mainFields(value, "requests tokens cost standard_cost user_cost upstream_errors cache_hit_rate", "", "")
}

func mainRunningSummary(value any) mainObject {
	out := mainFields(value, "count other_model_count", "oldest_started_at", "oldest_started_at_approximate")
	mainRowField(out, value, "models", func(v any) mainObject { return mainFields(v, "count", "model", "") })
	return out
}

func mainSchedulerScore(value any) mainObject {
	return mainFields(value, "base_score sticky_score group_id group_priority", "group_name", "sticky_score_infinity sticky_weighted_enabled")
}

func mainProxy(value any) mainObject {
	out := mainFields(value, "id port backup_proxy_id expiry_warn_days account_count latency_ms quality_score quality_checked", "name protocol host status created_at updated_at expires_at fallback_mode latency_status country country_code region city quality_status quality_grade latency_checked_at", "")
	if host, exists := out["host"]; exists && caddyHost(host) == "" {
		delete(out, "host")
	}
	mainIP(out, value, "ip_address")
	mainText(out, value, "latency_message quality_summary notes")
	return out
}

func mainSafeURL(raw any) string {
	parsed, err := url.Parse(caddyString(raw))
	if err != nil || !mainHas("http https", parsed.Scheme) || caddyHost(parsed.Host) == "" || upstream.LooksLikeAICredential(parsed.Host) {
		return ""
	}
	result := parsed.Scheme + "://" + parsed.Host
	if path, complete := caddyPath(parsed.EscapedPath()); complete && path != "/" {
		result += path
	}
	return result
}

func mainModelOrders(orders mainObject) mainObject {
	out := mainObject{}
	for platform, values := range orders {
		if !mainModelLabel(platform) {
			continue
		}
		if rows, ok := values.([]any); ok {
			safe := []any{}
			for _, row := range rows {
				if name, ok := row.(string); ok && mainModelLabel(name) {
					safe = append(safe, name)
				}
			}
			out[platform] = safe
		}
	}
	return out
}

func mainModelLabel(value string) bool {
	return value != "" && validReadText(value, 512) && !strings.ContainsAny(value, "?&#=\"'\\ <>\t\r\n") && !strings.Contains(value, "://") && !upstream.LooksLikeAICredential(value)
}

func mainVideoQuoteGroup(value any) mainObject {
	out := mainFields(value, "id rate_multiplier video_rate_multiplier", "name platform", "video_rate_independent")
	mainRowField(out, value, "model_pricing", mainPricing)
	mainNested(out, value, "channel", func(v any) mainObject {
		row := mainFields(v, "id", "billing_model_source", "restrict_models")
		mainRowField(row, v, "pricing", mainPricing)
		if mapping, ok := mainGet(v, "mapping").(map[string]any); ok {
			mapped := mainObject{}
			for platform, names := range mapping {
				if mainModelLabel(platform) {
					mapped[platform] = mainStringMap(names)
				}
			}
			row["mapping"] = mapped
		}
		return row
	})
	return out
}

func mainAvoidance(value any) mainObject {
	out := mainFields(value, "", "scope reason collected_at", "available")
	mainRowField(out, value, "coverage", func(v any) mainObject { return mainFields(v, "", "kind platform account_type mode", "requires_proxy") })
	mainMapRows(out, value, "by_account", true, func(v any) mainObject {
		row := mainFields(v, "whitelist_count active_count observe_count total_count", "next_change_at", "")
		mainRowField(row, v, "items", func(v any) mainObject {
			return mainFields(v, "proxy_id failure_count", "kind state model until last_failure_at observe_until", "")
		})
		return row
	})
	return out
}

func mainAccountPage(value any) mainObject {
	out := mainPage(value, mainAccount)
	for key, v := range mainFields(value, "group_running_count", "running_collected_at", "running_available") {
		out[key] = v
	}
	for _, key := range []string{"stats_window", "cache_hit_rate_window"} {
		mainNested(out, value, key, func(v any) mainObject { return mainFields(v, "group_id", mainTimeInfo, "") })
	}
	mainNested(out, value, "avoidance_snapshot", mainAvoidance)
	return out
}

func mainAccountConfig(out mainObject, value any) {
	// Only documented business keys are read from these dynamic source maps.
	creds := mainGet(value, "credentials")
	extra := mainGet(value, "extra")
	config := mainFields(creds, "pool_mode_retry_count", "account_mode api_protocol auth_mode oauth_type plan_type tier_id", "pool_mode custom_error_codes_enabled intercept_warmup_requests temp_unschedulable_enabled chatgpt_account_is_fedramp")
	for k, v := range mainFields(extra, "base_rpm max_sessions session_idle_timeout_minutes rpm_sticky_buffer window_cost_limit window_cost_sticky_reserve tls_fingerprint_profile_id quota_weekly_reset_day passive_usage_7d_utilization passive_usage_7d_reset passive_usage_7d_oi_utilization passive_usage_7d_oi_reset", "privacy_mode openai_compact_mode rpm_strategy user_msg_queue_mode cache_ttl_override_target quota_daily_reset_mode quota_weekly_reset_mode quota_reset_timezone quota_notify_daily_threshold_type quota_notify_weekly_threshold_type quota_notify_total_threshold_type passive_usage_sampled_at", "allow_overages anthropic_passthrough codex_cli_only codex_cli_only_allow_app_server codex_request_compression openai_apikey_responses_websockets_v2_enabled openai_compact_supported openai_oauth_passthrough openai_oauth_responses_websockets_v2_enabled openai_passthrough openai_passthrough_model_filter openai_responses_flatten_namespaces openai_ws_allow_store_recovery openai_ws_enabled openai_ws_force_http responses_websockets_v2_enabled mixed_scheduling cache_ttl_override_enabled custom_base_url_enabled enable_tls_fingerprint session_id_masking_enabled user_msg_queue_enabled") {
		config[k] = v
	}
	for k, v := range mainFields(extra, "auto_pause_5h_threshold auto_pause_7d_threshold auto_reset_credit_5h_threshold auto_reset_credit_7d_threshold quota_daily_limit quota_limit quota_weekly_limit quota_daily_reset_hour quota_weekly_reset_hour", "anthropic_apikey_auth_scheme codex_fingerprint_mode codex_image_generation_explicit_tool_policy openai_alpha_search_mode openai_compact_checked_at openai_responses_mode openai_apikey_responses_websockets_v2_mode openai_oauth_responses_websockets_v2_mode", "auto_pause_5h_disabled auto_pause_7d_disabled auto_reset_credit_5h_disabled auto_reset_credit_7d_disabled auto_reset_credit_enabled codex_image_generation_bridge_enabled codex_video_read_bridge_enabled grok_media_eligible images_url_to_b64_json openai_long_context_billing_enabled openai_responses_supported upstream_billing_group_sync_enabled upstream_billing_probe_enabled upstream_billing_rate_sync_enabled upstream_newapi_detected upstream_newapi_manual web_search_emulation") {
		config[k] = v
	}
	for k, v := range mainFields(creds, "monthly_credit_usd explicit_cache_upstream_max_ttl_seconds", "location vertex_location", "explicit_cache_upstream aws_force_global") {
		config[k] = v
	}
	for _, key := range []string{"model_mapping_order", "compact_model_mapping_order", "model_whitelist", "openai_capabilities"} {
		mainValueArray(config, creds, key, false)
	}
	for _, key := range []string{"allowed_models", "codex_cli_only_allowed_clients"} {
		mainValueArray(config, extra, key, false)
	}
	mainRowField(config, extra, "openai_reasoning_effort_mappings", mainTypedFields("", "from to match_type model", "", "", ""))
	mainRowField(config, creds, "protocol_rules", func(v any) mainObject {
		r := mainFields(v, "", "pattern protocol", "")
		mainValueArray(r, v, "protocols", false)
		return r
	})
	if rules, ok := mainGet(creds, "gemini_model_fallbacks").(map[string]any); ok {
		r := mainObject{}
		for model, raw := range rules {
			if mainModelLabel(model) {
				entry := mainFields(raw, "", "", "enabled")
				mainValueArray(entry, raw, "targets", false)
				r[model] = entry
			}
		}
		config["gemini_model_fallbacks"] = r
	}
	if baseURLs, ok := mainGet(creds, "api_base_urls").(map[string]any); ok {
		r := mainObject{}
		for protocol, raw := range baseURLs {
			if mainModelLabel(protocol) {
				if address := mainSafeURL(raw); address != "" {
					r[protocol] = address
				}
			}
		}
		config["api_base_urls"] = r
	}
	mainNested(config, creds, "openai_videos", mainConfiguredVideo)
	for _, key := range []string{"model_mapping", "compact_model_mapping"} {
		if mapping, ok := mainGet(creds, key).(map[string]any); ok {
			config[key] = mainStringMap(mapping)
		}
	}
	for _, key := range []string{"custom_error_codes", "pool_mode_retry_status_codes"} {
		mainValueArray(config, creds, key, true)
	}
	mainRowField(config, creds, "temp_unschedulable_rules", func(v any) mainObject { return mainFields(v, "error_code duration_minutes", "", "") })
	if address := mainSafeURL(mainGet(creds, "base_url")); address != "" {
		config["base_url"] = address
	}
	if address := mainSafeURL(mainGet(value, "custom_base_url")); address != "" {
		config["custom_base_url"] = address
	}
	if header := caddyString(mainGet(extra, "upstream_request_id_header")); len(header) <= 64 && mainCorrelationPart.MatchString(header) && !upstream.LooksLikeAICredential(header) {
		config["upstream_request_id_header"] = header
	}
	mainNested(config, extra, "upstream_request_id_detection", func(v any) mainObject {
		row := mainFields(v, "", "warning", "checked")
		if header := caddyString(mainGet(v, "header")); len(header) <= 64 && mainCorrelationPart.MatchString(header) && !upstream.LooksLikeAICredential(header) {
			row["header"] = header
		}
		return row
	})
	if len(config) > 0 {
		out["config"] = config
	}
	if fallback, ok := mainGet(value, "gemini_fallback_runtime").(map[string]any); ok {
		out["gemini_fallback_runtime"] = mainStringMap(fallback)
	}
	mainNested(out, value, "grok_model_diagnostics", func(v any) mainObject {
		row := mainFields(v, "", "state fetched_at expires_at", "")
		if endpoint := mainSafeURL(mainGet(v, "endpoint")); endpoint != "" {
			row["endpoint"] = endpoint
		}
		mainValueArray(row, v, "models", false)
		mainRowField(row, v, "mappings", mainTypedFields("", "requested upstream status", "", "", ""))
		mainNested(row, v, "last_attempt", mainTypedFields("", "started_at finished_at status error_code", "", "", ""))
		return row
	})
	for _, key := range []string{"ollama_cloud_usage", "opencode_go_usage"} {
		mainNested(out, value, key, mainStoredProviderUsage)
	}
}

func mainStoredProviderUsage(value any) mainObject {
	out := mainFields(value, "account_id monthly_credit_usd grok_retry_after_seconds grok_last_status_code grok_free_token_limit", "updated_at status source eligible_reason mode grok_entitlement_status grok_quota_snapshot_state grok_last_quota_probe_at grok_last_headers_seen_at", "eligible configured auto_refresh_enabled")
	for _, key := range []string{"five_hour", "seven_day", "seven_day_sonnet", "seven_day_fable", "thirty_day", "gemini_shared_daily", "gemini_pro_daily", "gemini_flash_daily", "gemini_shared_minute", "gemini_pro_minute", "gemini_flash_minute"} {
		mainNested(out, value, key, func(v any) mainObject {
			row := mainFields(v, "utilization remaining_seconds used_requests limit_requests", "resets_at", "utilization_unknown")
			mainNested(row, v, "window_stats", mainWindowStats)
			return row
		})
	}
	for _, key := range []string{"grok_local_usage", "grok_local_usage_24h", "grok_local_usage_7d", "grok_local_usage_monthly"} {
		mainNested(out, value, key, mainWindowStats)
	}
	mainNested(out, value, "snapshot", func(v any) mainObject {
		row := mainTypedFields("failure_count http_status", "status fetched_at last_attempt_at next_refresh_at", "", "last_error", "")(v)
		mainNested(row, v, "data", func(v any) mainObject {
			x := mainFields(v, "", "plan balance", "")
			for _, key := range []string{"five_hour", "seven_day", "rolling", "weekly", "monthly"} {
				mainNested(x, v, key, mainTypedFields("used_percent percent", "status reset_at resets_at", "", "reset_text", ""))
			}
			mainRowField(x, v, "models", mainTypedFields("requests", "model window", "", "", ""))
			return x
		})
		return row
	})
	return out
}
