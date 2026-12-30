package ai_call

import (
	"errors"
	"strings"
)

func mainTypedFields(numbers, texts, bools, free, ips string) mainProjection {
	return func(v any) mainObject {
		out := mainFields(v, numbers, texts, bools)
		mainText(out, v, free)
		mainIP(out, v, ips)
		return out
	}
}

// New native views report source DTO fields that have not yet been projected.
// This is applied to known response objects and rows, never to dynamic maps
// such as credentials, headers, extra, or values indexed by business IDs.
const nativeCredentialFields = "credentials password api_key api_key_value token access_token refresh_token cookie authorization headers request_headers response_headers body raw_body request_body response_body raw_request raw_response extra credential_masked credential_fingerprint api_key_prefix api_key_masked extra_headers body_override raw_config secret secrets endpoint_token token_applied"

func mainNativeUnknown(out mainObject, value any, excluded string) {
	mainDTOUnknown(out, value, nativeCredentialFields+" "+excluded)
}

func mainNativeRow(project mainProjection, excluded string) mainProjection {
	return func(value any) mainObject {
		out := project(value)
		mainNativeUnknown(out, value, excluded)
		return out
	}
}

func mainTypedPage(value any, row mainProjection, alreadyClassified ...bool) (any, error) {
	obj, ok := value.(map[string]any)
	if !ok {
		return nil, errors.New("主站分页响应格式无法识别")
	}
	items, exists := obj["items"]
	if !exists || items != nil && !mainIsArray(items) {
		return nil, errors.New("主站未返回预期的分页列表")
	}
	if len(alreadyClassified) == 0 || !alreadyClassified[0] {
		row = mainNativeRow(row, "")
	}
	return mainPage(value, row), nil
}

func mainTypedArray(value any, row mainProjection) (any, error) {
	if !mainIsArray(value) {
		return nil, errors.New("主站未返回预期的业务数组")
	}
	return mainRows(value, mainNativeRow(row, "")), nil
}

func mainProjectAccountStats(value any) mainObject {
	out := mainObject{}
	mainRowField(out, value, "history", mainTypedFields("requests tokens cost actual_cost user_cost upstream_errors", "date label", "", "", ""))
	mainNested(out, value, "summary", func(v any) mainObject {
		row := mainFields(v, "days actual_days_used total_cost total_user_cost total_standard_cost total_requests total_tokens avg_daily_cost avg_daily_user_cost avg_daily_requests avg_daily_tokens avg_duration_ms total_upstream_errors today_upstream_errors", "", "")
		for _, key := range []string{"today", "highest_cost_day", "highest_request_day"} {
			mainNested(row, v, key, mainTypedFields("requests tokens cost user_cost", "date label", "", "", ""))
		}
		return row
	})
	mainRowField(out, value, "models", mainModelUsage)
	for _, key := range []string{"endpoints", "upstream_endpoints"} {
		mainRowField(out, value, key, func(v any) mainObject {
			row := mainFields(v, "requests total_tokens cost actual_cost account_cost", "", "")
			mainEndpoint(row, v, "endpoint")
			return row
		})
	}
	return out
}

func mainAlertRule(v any) mainObject {
	out := mainTypedFields("id threshold window_minutes sustained_minutes cooldown_minutes", "name severity metric_type operator last_triggered_at created_at updated_at", "enabled notify_email", "description", "")(v)
	mainNested(out, v, "filters", mainTypedFields("group_id", "platform region", "", "", ""))
	return out
}

func mainAlertEvent(v any) mainObject {
	out := mainTypedFields("id rule_id metric_value threshold_value", "severity status fired_at resolved_at created_at", "email_sent", "title description", "")(v)
	mainNested(out, v, "dimensions", mainTypedFields("group_id account_id", "platform region", "", "", ""))
	return out
}

func mainAuditLog(v any) mainObject {
	out := mainTypedFields("id actor_user_id status_code latency_ms", "created_at actor_email actor_role auth_method action method request_id", "", "user_agent", "client_ip")(v)
	if path, complete := caddyPath(caddyString(mainGet(v, "path"))); path != "" {
		out["path"] = path
		if !complete {
			out["path_incomplete"] = true
		}
	}
	return out
}

func mainAuthCacheHealth(v any) mainObject {
	out := mainObject{}
	mainNested(out, v, "outbox", mainTypedFields("processed failures pending oldest_lag healthy_sla recovery_sla max_attempts", "", "running", "last_error stats_error", ""))
	mainNested(out, v, "subscriber", mainTypedFields("failures", "", "connected", "", ""))
	mainNested(out, v, "lookup", mainTypedFields("total rejected in_flight capacity", "", "", "", ""))
	mainNested(out, v, "invalid_abuse", mainTypedFields("tracked capacity recorded blocks rejected expired overflowed global_blocked", "", "enabled", "", ""))
	return out
}

func mainWSRuntime(v any) mainObject {
	out := mainFields(v, "accepted_connections_total message_size_closes_total http_bridge_rounds_total budget_total_bytes budget_used_bytes ws_budget_limit_bytes ws_budget_used_bytes ws_connection_budget_limit_bytes ws_user_budget_limit_bytes open_connections waiting_first_message ws_budget_denied_total", "sampled_at config_state", "enabled")
	mainNested(out, v, "retry_metrics", mainTypedFields("retry_attempts_total retry_backoff_ms_total retry_exhausted_total non_retryable_fast_fallback_total", "", "", "", ""))
	return out
}

func mainRunning(v any) mainObject {
	out := mainPage(v, mainTypedFields("user_id api_key_id group_id account_id", "execution_id user_name api_key_name group_name account_name platform requested_model upstream_model started_at kind", "requested_model_too_long upstream_model_too_long started_at_approximate", "", ""))
	for key, val := range mainFields(v, "", "scope collected_at reason", "available") {
		out[key] = val
	}
	mainNested(out, v, "summary", mainTypedFields("running_count user_count", "oldest_started_at", "oldest_started_at_approximate", "", ""))
	return out
}

func mainMetricThresholds(v any) mainObject {
	return mainFields(v, "sla_percent_min ttft_p99_ms_max request_error_rate_percent_max upstream_error_rate_percent_max", "", "")
}

func mainAdvancedSettings(v any) mainObject {
	out := mainFields(v, "auto_refresh_interval_seconds", "", "ignore_count_tokens_errors ignore_context_canceled ignore_no_available_accounts ignore_invalid_api_key_errors ignore_insufficient_balance_errors display_openai_token_stats display_alert_events auto_refresh_enabled")
	mainNested(out, v, "data_retention", mainTypedFields("error_log_retention_days minute_metrics_retention_days hourly_metrics_retention_days", "cleanup_schedule", "cleanup_enabled", "", ""))
	mainNested(out, v, "aggregation", mainTypedFields("", "", "aggregation_enabled", "", ""))
	mainNested(out, v, "openai_account_quota_auto_pause", mainTypedFields("default_threshold_5h default_threshold_7d", "", "", "", ""))
	return out
}

func mainAlertSettings(v any) mainObject {
	out := mainFields(v, "evaluation_interval_seconds", "", "")
	mainNested(out, v, "distributed_lock", mainTypedFields("ttl_seconds", "", "enabled", "", ""))
	mainNested(out, v, "thresholds", mainMetricThresholds)
	mainNested(out, v, "silencing", func(v any) mainObject {
		row := mainTypedFields("", "global_until_rfc3339", "enabled", "global_reason", "")(v)
		mainRowField(row, v, "entries", func(v any) mainObject {
			x := mainTypedFields("rule_id", "until_rfc3339", "", "reason", "")(v)
			mainValueArray(x, v, "severities", false)
			return x
		})
		return row
	})
	return out
}

func mainSettings(v any) mainObject {
	const nums = "default_concurrency default_user_rpm_limit default_balance audit_log_retention_days user_account_block_duration_hours cyber_session_block_duration_minutes channel_monitor_default_interval_seconds ops_metrics_interval_seconds gemini_image_response_read_max_mib affiliate_rebate_rate affiliate_rebate_freeze_hours affiliate_rebate_duration_days affiliate_rebate_per_invitee_cap"
	const stringsAllowed = "cache_hit_rate_default_range openai_ws_new_account_default_mode openai_advanced_scheduler_lb_top_k openai_advanced_scheduler_weight_priority openai_advanced_scheduler_weight_load openai_advanced_scheduler_weight_queue openai_advanced_scheduler_weight_error_rate openai_advanced_scheduler_weight_ttft openai_advanced_scheduler_weight_reset openai_advanced_scheduler_weight_quota_headroom openai_advanced_scheduler_weight_upstream_cost openai_advanced_scheduler_weight_previous_response openai_advanced_scheduler_weight_session_sticky openai_advanced_scheduler_effective_lb_top_k openai_advanced_scheduler_effective_weight_priority openai_advanced_scheduler_effective_weight_load openai_advanced_scheduler_effective_weight_queue openai_advanced_scheduler_effective_weight_error_rate openai_advanced_scheduler_effective_weight_ttft openai_advanced_scheduler_effective_weight_reset openai_advanced_scheduler_effective_weight_quota_headroom openai_advanced_scheduler_effective_weight_upstream_cost openai_advanced_scheduler_effective_weight_previous_response openai_advanced_scheduler_effective_weight_session_sticky channel_monitor_mode"
	const bools = "ops_monitoring_enabled ops_realtime_monitoring_enabled registration_enabled registration_overseas_verify_enabled registration_overseas_email_verify_enabled registration_repeat_ip_verify_enabled email_verify_enabled registration_email_domain_quota_enabled promo_code_enabled password_reset_enabled invitation_code_enabled totp_enabled passkey_enabled session_binding_enabled step_up_enabled allow_ungrouped_key_scheduling backend_mode_enabled openai_native_tpm_stream_recovery_enabled enable_anthropic_cache_ttl_1h_injection rewrite_message_cache_control upstream_balance_auto_pause_enabled openai_codex_version_auto_sync_enabled claude_code_version_auto_sync_enabled codex_cli_only_allow_app_server_clients web_search_emulation_enabled openai_low_upstream_rate_priority_enabled openai_advanced_scheduler_enabled openai_advanced_scheduler_sticky_weighted_enabled openai_advanced_scheduler_subscription_priority_enabled channel_monitor_enabled channel_monitor_show_quota grok_cross_client_model_map_enabled available_channels_enabled subscription_enabled model_plaza_enabled risk_control_enabled cyber_session_block_enabled allow_user_view_error_requests allow_user_view_cache_hit_rate"
	out := mainFields(v, nums, stringsAllowed, bools)
	for k, val := range mainFields(v, "", "ops_query_mode_default openai_ttft_mode fallback_model_anthropic fallback_model_openai fallback_model_gemini fallback_model_antigravity min_claude_code_version max_claude_code_version min_codex_version max_codex_version antigravity_user_agent_version openai_codex_client_version openai_codex_client_version_synced claude_code_client_version claude_code_client_version_synced", "enable_model_fallback enable_identity_patch enable_fingerprint_unification enable_metadata_passthrough enable_cch_signing enable_claude_oauth_system_prompt_injection enable_client_dateline_normalization affiliate_enabled affiliate_admin_recharge_enabled") {
		out[k] = val
	}
	mainText(out, v, "openai_codex_user_agent")
	projectBusinessSettings(out, v)
	mainRowField(out, v, "default_subscriptions", mainTypedFields("group_id validity_days", "", "", "", ""))
	mainNested(out, v, "ws_ingress_config", func(v any) mainObject {
		row := mainTypedFields("automatic_budget_bytes manual_budget_max_bytes default_ws_budget_bytes default_ws_connection_budget_bytes default_ws_user_budget_bytes detected_memory_limit_bytes http_body_limit_bytes message_limit_max_bytes", "config_state", "", "config_error", "")(v)
		for _, key := range []string{"overrides", "deployment", "effective"} {
			mainNested(row, v, key, mainTypedFields("budget_bytes ws_budget_bytes ws_connection_budget_bytes ws_user_budget_bytes first_message_timeout_seconds client_read_limit_bytes max_ingress_connections_per_api_key", "budget_mode", "enabled key_connection_follow_user_concurrency", "", ""))
		}
		return row
	})
	return out
}

func mainAccountBillingRate(value any) mainObject {
	out := mainFields(value, "account_id", "upstream_newapi_group", "")
	mainNested(out, value, "snapshot", func(v any) mainObject {
		row := mainTypedFields("failure_count http_status synced_rate_multiplier", "status received_at fresh_until last_attempt_at next_probe_at", "", "last_error", "")(v)
		mainNested(row, v, "data", mainTypedFields("schema_version group_rate_multiplier user_rate_multiplier resolved_rate_multiplier peak_rate_multiplier applied_peak_multiplier effective_rate_multiplier", "object billing_scope peak_start peak_end timezone observed_at", "peak_rate_enabled", "", ""))
		return row
	})
	return out
}

func mainWhitelistBatch(v any) mainObject {
	out := mainFields(v, "concurrency", "run_id started_at stop_reason", "cancelled draft")
	mainRowField(out, v, "models", func(v any) mainObject {
		row := mainTypedFields("latency_ms", "model status reason_code retry_at", "", "reason", "")(v)
		mainRowField(row, v, "attempts", mainTypedFields("latency_ms status_code", "status started_at finished_at reason_code", "", "reason error_message", ""))
		return row
	})
	return out
}

func mainScheduledPlan(v any) mainObject {
	out := mainFields(v, "id account_id max_results", "model_id cron_expression last_run_at next_run_at plan_kind created_at updated_at", "enabled auto_recover")
	mainNested(out, v, "batch", mainWhitelistBatch)
	return out
}

func mainScheduledResult(v any) mainObject {
	out := mainTypedFields("id plan_id latency_ms", "status started_at finished_at created_at", "", "error_message", "")(v)
	mainNested(out, v, "batch", mainWhitelistBatch)
	return out
}

func mainTempUnschedulable(v any) mainObject {
	out := mainFields(v, "", "", "active")
	mainNested(out, v, "state", mainTypedFields("until_unix triggered_at_unix status_code rule_index trigger_count trigger_threshold trigger_window_minutes", "scope model", "", "matched_keyword error_message", ""))
	return out
}

func mainCleanupTask(v any) mainObject {
	out := mainTypedFields("id created_by deleted_rows canceled_by", "status canceled_at started_at finished_at created_at updated_at", "", "error_message", "")(v)
	mainNested(out, v, "filters", mainTypedFields("user_id api_key_id account_id group_id billing_type", "start_time end_time model request_type", "stream", "", ""))
	return out
}

func mainVideoSettingsSource(value any) mainObject {
	out := mainTypedFields("account_id", "name status base_model spec_state", "videos_configured has_settings_object has_valid_route", "spec_issue", "")(value)
	mainValueArray(out, value, "group_ids", true)
	mainValueArray(out, value, "base_models", false)
	mainRowField(out, value, "groups", mainTypedFields("id sort_order", "name status", "", "", ""))
	mainNested(out, value, "defaults", mainConfiguredVideo)
	if overrides, ok := mainGet(value, "overrides").(map[string]any); ok {
		rows := mainObject{}
		for model, v := range overrides {
			if mainModelLabel(model) {
				rows[model] = mainConfiguredVideo(v)
			}
		}
		out["overrides"] = rows
	}
	return out
}

func mainConfiguredVideo(v any) mainObject {
	out := mainFields(v, "min_seconds max_seconds default_seconds expected_minutes longest_observed_minutes", "reference_format status_identity", "")
	mainValueArray(out, v, "resolutions", false)
	mainValueArray(out, v, "allowed_seconds", true)
	if mapping, ok := mainGet(v, "models_by_seconds").(map[string]any); ok {
		out["models_by_seconds"] = mainStringMap(mapping)
	}
	mainRowField(out, v, "cost_rules", mainVideoRule)
	mainText(out, v, "timing_note")
	mainNested(out, v, "reference_limits", func(v any) mainObject {
		row := mainFields(v, "max_images max_videos max_audios max_total image_base64_max_bytes base64_total_max_bytes", "", "allow_first_frame allow_last_frame allow_image_base64 allow_audio_only require_image_or_video allow_frames_with_references allow_last_frame_without_first count_frames_as_images allow_previous_video allow_mute_voice")
		mainValueArray(row, v, "reference_resolutions", false)
		return row
	})
	mainNested(out, v, "reference_upstream_limits", mainTypedFields("video_min_seconds video_max_seconds video_total_max_seconds audio_total_max_seconds", "", "video_total_le_output", "", ""))
	// Source account settings store per-model overrides under model_overrides.
	if overrides, ok := mainGet(v, "model_overrides").(map[string]any); ok {
		rows := mainObject{}
		for model, raw := range overrides {
			if mainModelLabel(model) {
				rows[model] = mainFields(raw, "min_seconds max_seconds default_seconds expected_minutes longest_observed_minutes", "reference_format", "")
				row := rows[model].(mainObject)
				mainValueArray(row, raw, "resolutions", false)
				mainValueArray(row, raw, "allowed_seconds", true)
				mainRowField(row, raw, "cost_rules", mainVideoRule)
			}
		}
		out["model_overrides"] = rows
	}
	return out
}

func mainVideoRule(v any) mainObject {
	return mainFields(v, "min_seconds max_seconds price reference_price", "resolution unit reference_billing_mode", "has_reference_video")
}

func mainVideoCombination(v any) mainObject {
	out := mainFields(v, "", "resolution reference_video_status", "")
	mainValueArray(out, v, "required_aspect_ratios", false)
	mainNested(out, v, "seconds", func(v any) mainObject {
		row := mainFields(v, "min max", "", "")
		mainValueArray(row, v, "values", true)
		return row
	})
	mainNested(out, v, "price", mainTypedFields("amount reference_price_per_second", "unit reference_billing_mode", "", "", ""))
	mainNested(out, v, "references", func(v any) mainObject {
		row := mainFields(v, "max_images max_audios max_videos max_total min_videos image_base64_max_bytes base64_total_max_bytes", "", "single_video_url_required allow_first_frame allow_last_frame allow_image_base64 allow_audio_only require_image_or_video allow_frames_with_references allow_last_frame_without_first count_frames_as_images allow_previous_video allow_mute_voice")
		mainNested(row, v, "upstream_duration_limits", mainTypedFields("video_min_seconds video_max_seconds video_total_max_seconds audio_total_max_seconds", "", "video_total_le_output", "", ""))
		return row
	})
	mainNested(out, v, "upstream_success", mainTypedFields("successes requests percent", "source kind scope start end updated_at expires_at", "", "", ""))
	return out
}

func mainVideoCatalogModel(value any) mainObject {
	out := mainFields(value, "", "id supply", " ")
	mainValueArray(out, value, "success_scopes", false)
	mainNested(out, value, "video", func(v any) mainObject {
		x := mainFields(v, "max_create_body_bytes", "protocol", "")
		mainValueArray(x, v, "operations", false)
		mainRowField(x, v, "combinations", mainVideoCombination)
		mainNested(x, v, "presentation", mainVideoPresentation)
		return x
	})
	mainNested(out, value, "source", func(v any) mainObject {
		x := mainFields(v, "price_card_index", "", "")
		mainRowField(x, v, "accounts", mainVideoSettingsSource)
		return x
	})
	for _, key := range []string{"official_contexts", "official_slots", "official_comparisons"} {
		mainRowField(out, value, key, func(v any) mainObject {
			x := mainFields(v, "combination_index seconds amount discount", "key", "unavailable mismatch")
			mainRowField(x, v, "examples", mainTypedFields("amount output_price reference_price output_seconds reference_seconds reference discount seconds", "output_unit resolution aspect_ratio", "unavailable", "", ""))
			return x
		})
	}
	return out
}

func mainVideoPresentation(v any) mainObject {
	out := mainTypedFields("rank", "family variant", "paused", "note", "")(v)
	mainRowField(out, v, "paused_specs", mainTypedFields("min_seconds max_seconds", "resolution", "with_video", "", ""))
	mainNested(out, v, "success", func(v any) mainObject {
		row := mainFields(v, "", "supply", "")
		mainRowField(row, v, "manual", mainTypedFields("successes requests percent", "scope kind start end updated_at expires_at", "real_only", "", ""))
		return row
	})
	return out
}

func mainVideoModelCost(value any) mainObject {
	out := mainObject{}
	mainRowField(out, value, "lines", func(v any) mainObject {
		x := mainFields(v, "account_id", "account_name base_model", "cost_explicit")
		mainRowField(x, v, "cost_rules", mainVideoRule)
		mainNested(x, v, "reference_upstream_limits", mainTypedFields("video_min_seconds video_max_seconds video_total_max_seconds audio_total_max_seconds", "", "video_total_le_output", "", ""))
		return x
	})
	if lists, ok := mainGet(value, "combinations").([]any); ok {
		result := make([]any, 0, len(lists))
		for _, list := range lists {
			result = append(result, mainRows(list, func(v any) mainObject {
				x := mainFields(v, "account_id margin_percent reference_cost_per_second reference_margin_percent", "cost_reason", "")
				mainNested(x, v, "cost", mainTypedFields("min max", "unit", "", "", ""))
				return x
			}))
		}
		out["combinations"] = result
	}
	return out
}

func mainVideoModels(value any) mainObject {
	out := mainObject{}
	mainRowField(out, value, "groups", mainTypedFields("id sort_order", "name status", "", "", ""))
	mainNested(out, value, "selected", func(v any) mainObject {
		x := mainFields(v, "id sort_order rate_multiplier price_warning_margin_percent", "name status video_catalog updated_at", "show_counts_to_users missing_price_checked presentation_invalid video_rate_independent enabled cost_unavailable")
		mainRowField(x, v, "models", mainVideoCatalogModel)
		mainRowField(x, v, "paused_models", mainVideoCatalogModel)
		mainRowField(x, v, "price_cards", mainPricing)
		if presentations, ok := mainGet(v, "presentation").(map[string]any); ok {
			rows := mainObject{}
			for model, raw := range presentations {
				if mainModelLabel(model) {
					rows[model] = mainVideoPresentation(raw)
				}
			}
			x["presentation"] = rows
		}
		if costs, ok := mainGet(v, "model_costs").(map[string]any); ok {
			projected := mainObject{}
			for model, cost := range costs {
				if mainModelLabel(model) {
					projected[model] = mainVideoModelCost(cost)
				}
			}
			x["model_costs"] = projected
		}
		mainRowField(x, v, "issues", func(v any) mainObject {
			row := mainFields(v, "price_card_index", "kind model restriction", "")
			mainRowField(row, v, "lines", mainTypedFields("account_id", "account_name base_model", "", "", ""))
			mainRowField(row, v, "sources", mainVideoSettingsSource)
			return row
		})
		if matches, ok := mainGet(v, "stats_matches").(map[string]any); ok {
			rows := mainObject{}
			for host, raw := range matches {
				if caddyHost(host) != "" {
					rows[host] = mainFields(raw, "total matched", "collected_at", "")
				}
			}
			x["stats_matches"] = rows
		}
		return x
	})
	return out
}

// New read shapes are explicit, and each collection validates its actual
// envelope before projection. No unknown map or response is passed through.
func projectNativeMain(call mainReadCall, value any) (any, bool, error) {
	var result any
	var err error
	switch call.Projection {
	case "userList", "userListBalance":
		result, err = mainTypedPage(value, func(v any) mainObject { return mainUser(v, call.Projection == "userListBalance") }, true)
	case "subscriptions":
		result, err = mainTypedPage(value, mainSubscription, true)
	case "subscription":
		result = mainSubscription(value)
	case "subscriptionProgress":
		out := mainFields(value, "id expires_in_days", "group_name expires_at", "")
		for _, key := range []string{"daily", "weekly", "monthly"} {
			mainNested(out, value, key, mainTypedFields("limit_usd used_usd remaining_usd percentage resets_in_seconds", "window_start resets_at", "", "", ""))
		}
		result = out
	case "balanceHistory":
		var page any
		page, err = mainTypedPage(value, mainNativeRow(func(v any) mainObject {
			row := mainTypedFields("id value used_by group_id validity_days", "type status used_at created_at expires_at", "", "notes", "")(v)
			mainNested(row, v, "user", func(v any) mainObject { return mainFields(v, "id", "email username status", "") })
			mainNested(row, v, "group", func(v any) mainObject { return mainFields(v, "id", "name platform status", "") })
			return row
		}, "code notes user group"), true)
		if err == nil {
			out := page.(mainObject)
			if v := mainGet(value, "total_recharged"); mainNumber(v) {
				out["total_recharged"] = v
			}
			result = out
		}
	case "rateMultipliers":
		result, err = mainTypedArray(value, mainTypedFields("user_id rate_multiplier rpm_override", "user_name user_email user_status", "", "user_notes", ""))
	case "compositeRoutes":
		result, err = mainTypedArray(value, mainTypedFields("id group_id priority", "public_model match_type target_platform upstream_model endpoint created_at updated_at", "enabled", "notes", ""))
	case "groupUsageSummary":
		result, err = mainTypedArray(value, mainTypedFields("group_id today_cost yesterday_cost total_cost", "", "", "", ""))
	case "proxies":
		result, err = mainTypedPage(value, mainProxy)
	case "proxy":
		result = mainProxy(value)
	case "proxyAccounts":
		result, err = mainTypedArray(value, mainTypedFields("id", "name platform type", "", "notes", ""))
	case "accountStats":
		result = mainProjectAccountStats(value)
	case "accountTodaySingle":
		result = mainWindowStats(value)
	case "accountBillingRates":
		result, err = mainTypedPage(value, mainAccountBillingRate)
	case "providerUsage":
		result = mainStoredProviderUsage(value)
	case "scheduledTests":
		result, err = mainTypedArray(value, mainScheduledPlan)
	case "testResults":
		result, err = mainTypedArray(value, mainScheduledResult)
	case "whitelistRun":
		out := mainFields(value, "", "apply_reason", "applicable supports_draft_models")
		mainNested(out, value, "plan", mainScheduledPlan)
		mainNested(out, value, "result", mainScheduledResult)
		for _, key := range []string{"testable_models", "remove_models"} {
			mainValueArray(out, value, key, false)
		}
		result = out
	case "tempUnschedulable":
		result = mainTempUnschedulable(value)
	case "grokMediaEligibility":
		result = mainFields(value, "account_id", "mode reason status checked_at", "eligible supported automatic effective")
	case "videoModels":
		result = mainVideoModels(value)
	case "videoSuccess":
		out := mainFields(value, "daily_runs", "", "enabled show_counts_to_users")
		if address := mainSafeURL(mainGet(value, "statistics_url")); address != "" {
			out["statistics_url"] = address
		}
		mainRowField(out, value, "video_stats_sources", mainTypedFields("http_status", "host metric last_at last_result", "", "last_reason", ""))
		result = out
	case "videoRepairAccounts":
		out := mainFields(value, "", "", "has_more")
		mainRowField(out, value, "accounts", mainVideoSettingsSource)
		result = out
	case "userTrend", "keyTrend", "userRanking":
		out := mainFields(value, "total_actual_cost total_requests total_tokens total_users", "start_date end_date granularity", "")
		key := "trend"
		if call.Projection == "userRanking" {
			key = "ranking"
		}
		if rows := mainGet(value, key); !mainIsArray(rows) && rows != nil {
			err = errors.New("主站未返回原生排名列表")
		} else if obj, ok := value.(map[string]any); !ok || obj[key] == nil && rows != nil {
			err = errors.New("主站排名格式无法识别")
		} else if _, exists := obj[key]; !exists {
			err = errors.New("主站未返回原生排名列表")
		}
		mainRowField(out, value, key, mainTypedFields("user_id api_key_id requests tokens cost actual_cost", "date email username key_name", "", "", ""))
		result = out
	case "windowStats":
		out := mainObject{}
		mainNested(out, value, "stats_window", mainTypedFields("group_id", mainTimeInfo, "", "", ""))
		mainMapRows(out, value, "stats", true, mainWindowStats)
		mainRowField(out, value, "groups", mainGroupUsage)
		mainRowField(out, value, "rows", mainTypedFields("account_id group_id requests tokens cost standard_cost user_cost", "group_name", "", "", ""))
		if out["stats_window"] == nil || (call.Query.Get("dimension") == "account" && out["stats"] == nil || call.Query.Get("dimension") == "group" && out["groups"] == nil || call.Query.Get("dimension") == "account_group" && out["rows"] == nil) {
			err = errors.New("主站未返回指定的完整统计窗口")
		}
		result = out
	case "cleanupTasks":
		result, err = mainTypedPage(value, mainCleanupTask)
	case "ingressRejections":
		result, err = mainTypedPage(value, mainTypedFields("id user_id api_key_id request_count", "bucket_start reject_reason route_family protocol first_seen last_seen", "", "", "client_ip"))
	case "ingressHealth":
		result = mainTypedFields("cardinality capacity pending_batches pending_rows overflowed_count dropped_count flushed_request_count flush_failure_count", "", "accepting", "last_error", "")(value)
	case "systemLogHealth":
		result = mainTypedFields("queue_depth queue_capacity dropped_count write_failed_count written_count avg_write_delay_ms", "", "", "last_error", "")(value)
	case "authCacheHealth":
		result = mainAuthCacheHealth(value)
	case "wsRuntime":
		result = mainWSRuntime(value)
	case "userConcurrency":
		out := mainFields(value, "", "timestamp", "enabled running_available")
		mainMapRows(out, value, "user", true, mainTypedFields("user_id current_in_use max_capacity load_percentage waiting_in_queue running_count", "user_email username", "observation_only", "", ""))
		result = out
	case "running":
		result = mainRunning(value)
	case "alertRules":
		result, err = mainTypedArray(value, mainAlertRule)
	case "alertEvents":
		result, err = mainTypedArray(value, mainAlertEvent)
	case "alertEvent":
		result = mainAlertEvent(value)
	case "openaiTokenStats":
		out := mainPage(value, mainTypedFields("request_count avg_tokens_per_sec avg_first_token_ms total_output_tokens avg_duration_ms requests_with_first_token", "model", "", "", ""))
		for k, v := range mainFields(value, "top_n group_id", "time_range start_time end_time platform", "") {
			out[k] = v
		}
		result = out
	case "auditLogs":
		result, err = mainTypedPage(value, mainAuditLog)
	case "auditLog":
		result = mainAuditLog(value)
	case "ipRelatedUsers":
		result, err = mainTypedPage(value, mainTypedFields("user_id usage_count", "email created_at status last_used_at", "", "", ""))
	case "settings":
		result = mainSettings(value)
	case "loggingSettings":
		result = mainFields(value, "sampling_initial sampling_thereafter retention_days request_retention_days updated_by_user_id", "level stacktrace_level source updated_at", "persist_access_logs enable_sampling caller")
	case "advancedSettings":
		result = mainAdvancedSettings(value)
	case "alertSettings":
		result = mainAlertSettings(value)
	case "metricThresholds":
		result = mainMetricThresholds(value)
	case "cooldown":
		result = mainFields(value, "cooldown_minutes cooldown_seconds", "", "enabled")
	case "streamTimeout":
		result = mainFields(value, "temp_unsched_minutes threshold_count threshold_window_minutes", "action", "enabled")
	case "panelRateLimit":
		result = mainFields(value, "user_rpm heavy_rpm public_ip_rpm", "", "enabled exempt_admin")
	case "ipBlacklist":
		out := mainFields(value, "", "updated_at", "enabled")
		for _, key := range strings.Fields("ips entries blacklist") {
			mainIPList(out, value, key)
		}
		mainIP(out, value, "client_ip")
		result = out
	default:
		return projectAdditionalMainOps(call, value)
	}
	if err == nil && !mainIsArray(value) {
		if _, ok := value.(map[string]any); !ok {
			err = errors.New("主站业务响应格式无法识别")
		}
	}
	if obj, ok := result.(mainObject); err == nil && ok && len(obj) == 0 {
		err = errors.New("主站未返回已确认的业务字段，请核对接口版本")
	}
	if obj, ok := result.(mainObject); err == nil && ok && !mainHas("subscription", call.Projection) {
		excluded := ""
		if call.Projection == "settings" {
			excluded = knownExcludedSettings
		}
		mainNativeUnknown(obj, value, excluded)
	}
	if err == nil && mainHas("running openaiTokenStats", call.Projection) {
		if _, exists := result.(mainObject)["items"]; !exists {
			err = errors.New("主站未返回预期列表")
		}
	}
	return result, true, err
}
