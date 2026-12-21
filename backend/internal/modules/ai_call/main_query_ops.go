package ai_call

import "errors"

func mainMonitorQuota(v any) mainObject {
	out := mainTypedFields("balance", "source currency plan_level fetched_at", "success balance_low credential_invalid", "error", "")(v)
	mainRowField(out, v, "tiers", mainNativeRow(mainTypedFields("used_percent used limit", "window label reset_at", "", "", ""), ""))
	mainRowField(out, v, "balances", mainNativeRow(mainTypedFields("balance", "currency", "", "", ""), ""))
	mainNativeUnknown(out, v, "error")
	return out
}

func mainChannelMonitor(v any) mainObject {
	out := mainFields(v, "id interval_seconds jitter_seconds created_by primary_latency_ms availability_7d template_id account_id", "name provider api_mode primary_model group_name last_checked_at created_at updated_at primary_status body_override_mode check_mode", "enabled api_key_decrypt_failed")
	if endpoint := mainSafeURL(mainGet(v, "endpoint")); endpoint != "" {
		out["endpoint"] = endpoint
	}
	mainValueArray(out, v, "extra_models", false)
	mainRowField(out, v, "extra_models_status", mainNativeRow(mainTypedFields("latency_ms", "model status", "", "", ""), ""))
	mainNested(out, v, "latest_quota", mainMonitorQuota)
	mainNativeUnknown(out, v, "endpoint")
	return out
}

func mainMonitorThresholds(v any) mainObject {
	return mainFields(v, "minimum_sample warning_error_rate critical_error_rate target_ttft_ms warning_ttft_ms critical_ttft_ms warning_cache_rate critical_cache_rate error_weight ttft_weight cache_weight", "", "")
}

func mainMonitorConfig(v any) mainObject {
	out := mainFields(v, "version refresh_interval_seconds updated_by", "updated_at", "enabled")
	mainValueArray(out, v, "group_ids", true)
	mainValueArray(out, v, "ignored_error_categories", false)
	mainNested(out, v, "health_thresholds", mainNativeRow(mainMonitorThresholds, ""))
	mainRowField(out, v, "platforms", func(v any) mainObject {
		r := mainFields(v, "", "platform", "enabled")
		mainValueArray(r, v, "models", false)
		mainNativeUnknown(r, v, "")
		return r
	})
	return out
}

func mainMonitorMetrics(v any) mainObject {
	out := mainFields(v, "success_requests error_requests request_count input_tokens output_tokens cache_creation_tokens cache_read_tokens token_count rpm tpm error_rate success_rate cache_rate cache_rate_numerator cache_rate_denominator upstream_affected_requests upstream_attempt_count", "", "")
	for _, key := range []string{"ttft", "duration"} {
		mainNested(out, v, key, mainNativeRow(mainTypedFields("sample_count p50_ms p90_ms p95_ms avg_ms", "", "", "", ""), ""))
	}
	mainNativeUnknown(out, v, "")
	return out
}

func mainMonitorHealth(v any) mainObject {
	out := mainFields(v, "score error_rate_score ttft_score cache_score minimum_sample", "overall error_rate ttft cache", "")
	mainNested(out, v, "thresholds", mainNativeRow(mainMonitorThresholds, ""))
	mainNativeUnknown(out, v, "")
	return out
}

func mainMonitorCoverage(v any) mainObject {
	out := mainFields(v, "aggregation_lag_seconds bucket_seconds", "requested_start requested_end coverage_start data_through computed_at", "coverage_complete")
	mainNested(out, v, "bootstrap", mainNativeRow(mainTypedFields("progress_percent", "covered_from target_start", "active", "", ""), ""))
	mainNativeUnknown(out, v, "")
	return out
}

func mainMonitorTrend(v any) mainObject {
	out := mainFields(v, "", "bucket_start", "")
	mainNested(out, v, "metrics", mainMonitorMetrics)
	mainNested(out, v, "health", mainMonitorHealth)
	mainNativeUnknown(out, v, "")
	return out
}

func mainMonitorRow(v any) mainObject {
	out := mainFields(v, "group_id user_id rank", "platform group_name model email username display_label", "is_self can_drilldown")
	mainNested(out, v, "metrics", mainMonitorMetrics)
	mainNested(out, v, "health", mainMonitorHealth)
	mainRowField(out, v, "buckets", mainMonitorTrend)
	mainNativeUnknown(out, v, "")
	return out
}

func mainPromptEvent(v any) mainObject {
	out := mainFields(v, "id job_id policy_version config_version chunk_total latency_ms", "decision risk_level action scanner_backend scanner_version guard_endpoint_id policy_id created_at", "")
	mainValueArray(out, v, "categories", false)
	mainValueArray(out, v, "matched_scanners", false)
	mainNumberMapField(out, v, "scanner_scores", false)
	mainNested(out, v, "snapshot", mainNativeRow(mainTypedFields("user_id api_key_id group_id prompt_length message_count", "request_id username user_email api_key_name group_name provider endpoint protocol model stage", "", "", ""), "prompt_hash redacted_preview full_prompt"))
	mainNativeUnknown(out, v, "scanner_evidence evidence evidence_hash")
	return out
}

func projectAdditionalMainOps(call mainReadCall, value any) (any, bool, error) {
	var result any
	var err error
	switch call.Projection {
	case "inviter":
		out := mainObject{}
		mainNested(out, value, "inviter", mainTypedFields("id user_id", "email username", "", "", ""))
		result = out
	case "affiliateOverview":
		result = mainFields(value, "user_id rebate_rate_percent invited_count rebated_invitee_count available_quota history_quota", "email username", "")
	case "affiliateUsers":
		result, err = mainTypedPage(value, mainTypedFields("user_id aff_rebate_rate_percent aff_count", "email username", "", "", ""))
	case "affiliateInvites":
		result, err = mainTypedPage(value, mainTypedFields("inviter_id invitee_id total_rebate", "inviter_email inviter_username invitee_email invitee_username created_at", "", "", ""))
	case "affiliateRebates":
		result, err = mainTypedPage(value, mainTypedFields("order_id inviter_id invitee_id order_amount pay_amount rebate_amount", "inviter_email inviter_username invitee_email invitee_username payment_type order_status created_at", "", "", ""))
	case "affiliateTransfers":
		result, err = mainTypedPage(value, mainTypedFields("ledger_id user_id amount balance_after available_quota_after frozen_quota_after history_quota_after", "action user_email username created_at", "snapshot_available", "", ""))
	case "rectifier":
		result = mainFields(value, "", "", "enabled thinking_signature_enabled thinking_budget_enabled apikey_signature_enabled")
	case "betaPolicy":
		out := mainObject{}
		mainRowField(out, value, "rules", func(v any) mainObject {
			r := mainTypedFields("", "beta_token action scope fallback_action", "", "error_message fallback_error_message", "")(v)
			mainValueArray(r, v, "model_whitelist", false)
			return r
		})
		result = out
	case "userAccountBlocks":
		result, err = mainTypedPage(value, mainTypedFields("user_id account_id", "created_at expires_at", "", "", ""))
	case "providerUsageSettings":
		result = mainFields(value, "interval_minutes debounce_minutes", "schedule_mode", "enabled")
	case "channelMonitors":
		result, err = mainTypedPage(value, mainChannelMonitor)
	case "channelMonitor":
		result = mainChannelMonitor(value)
	case "channelMonitorHistory":
		result, err = mainTypedPage(value, func(v any) mainObject {
			r := mainTypedFields("id latency_ms ping_latency_ms", "model status checked_at", "", "message", "")(v)
			mainNested(r, v, "quota", mainMonitorQuota)
			return r
		})
	case "passiveMonitorConfig":
		result = mainMonitorConfig(value)
	case "passiveMonitorDimensions":
		out := mainObject{}
		for _, k := range []string{"platforms", "groups", "models"} {
			mainRowField(out, value, k, mainNativeRow(mainTypedFields("id request_count", "value label name platform", "", "", ""), ""))
		}
		result = out
	case "passiveMonitorSnapshot":
		out := mainObject{}
		mainNested(out, value, "config", mainNativeRow(mainMonitorConfig, ""))
		mainNested(out, value, "coverage", mainMonitorCoverage)
		mainNested(out, value, "metrics", mainMonitorMetrics)
		mainNested(out, value, "health", mainMonitorHealth)
		mainRowField(out, value, "trend", mainMonitorTrend)
		result = out
	case "passiveMonitorModels", "passiveMonitorMatrix", "passiveMonitorUsers", "passiveMonitorErrors":
		row := mainMonitorRow
		if call.Projection == "passiveMonitorErrors" {
			row = func(v any) mainObject {
				x := mainFields(v, "count rate", "category", "ignored")
				mainRowField(x, v, "details", mainNativeRow(mainTypedFields("status_code upstream_status_code count", "platform model error_type", "", "message", ""), "message"))
				mainNativeUnknown(x, v, "")
				return x
			}
		}
		out := mainFields(value, "", "group_by", "")
		mainNested(out, value, "coverage", mainMonitorCoverage)
		mainRowField(out, value, "items", mainNativeRow(row, ""))
		result = out
	case "riskLogs":
		result, err = mainTypedPage(value, func(v any) mainObject {
			x := mainTypedFields("id user_id api_key_id group_id highest_score upstream_latency_ms violation_count queue_delay_ms", "request_id user_email api_key_name group_name endpoint provider model mode action highest_category user_status created_at", "flagged auto_banned email_sent", "error", "")(v)
			mainNumberMapField(x, v, "category_scores", false)
			mainNumberMapField(x, v, "threshold_snapshot", false)
			return x
		})
	case "riskStatus":
		out := mainFields(value, "worker_count max_workers active_workers idle_workers queue_size queue_length queue_usage_percent enqueued dropped processed errors pre_block_active pre_block_checked pre_block_allowed pre_block_blocked pre_block_errors pre_block_avg_latency_ms pre_block_api_key_active pre_block_api_key_available_count pre_block_api_key_total_calls flagged_hash_count last_cleanup_deleted_hit last_cleanup_deleted_non_hit", "engine mode last_cleanup_at", "enabled risk_control_enabled")
		mainRowField(out, value, "api_key_statuses", mainNativeRow(mainTypedFields("index failure_count success_count last_latency_ms last_http_status", "status last_checked_at frozen_until", "last_tested configured", "last_error", ""), "key_hash masked last_error"))
		mainRowField(out, value, "pre_block_api_key_loads", mainNativeRow(mainTypedFields("index active total success errors avg_latency_ms last_latency_ms last_http_status", "status", "", "", ""), "key_hash masked"))
		result = out
	case "promptAuditConfig":
		out := mainTypedFields("worker_count queue_capacity config_version updated_by", "effective_mode strategy updated_at", "enabled blocking_enabled blocking_latest_turn_only store_pass_events all_groups", "change_summary", "")(value)
		mainValueArray(out, value, "scanners", false)
		mainValueArray(out, value, "group_ids", true)
		mainRowField(out, value, "endpoints", func(v any) mainObject {
			r := mainFields(v, "timeout_ms input_limit", "id name protocol model", "enabled")
			if address := mainSafeURL(mainGet(v, "base_url")); address != "" {
				r["base_url"] = address
			}
			return r
		})
		result = out
	case "promptAuditRuntime":
		out := mainTypedFields("expected_config_version active_config_version worker_total worker_active queue_capacity processed_total failed_total enqueued_total dropped_total", "process_status effective_mode config_loaded_at worker_heartbeat_at last_processed_at last_error_code database_status redis_status", "", "config_load_error last_error_message", "")(value)
		mainNested(out, value, "queue", mainNativeRow(mainTypedFields("staging queued processing retry done failed active", "", "", "", ""), ""))
		mainNested(out, value, "guard_metrics", mainNativeRow(mainTypedFields("total allowed flagged blocked unavailable invalid timeouts failovers bulkhead_full record_failed latency_count latency_avg_ms latency_p50_ms latency_p95_ms latency_p99_ms latency_max_ms", "", "", "", ""), ""))
		mainMapRows(out, value, "endpoints", false, mainNativeRow(mainTypedFields("latency_ms http_status", "status error_code checked_at", "ok retryable", "message", ""), "token_applied"))
		result = out
	case "promptAuditEvents":
		result, err = mainTypedPage(value, mainPromptEvent, true)
	default:
		return nil, false, nil
	}
	if _, ok := value.(map[string]any); !ok && err == nil {
		err = errors.New("主站运营响应格式无法识别")
	}
	if obj, ok := result.(mainObject); err == nil && ok && len(obj) == 0 {
		err = errors.New("主站未返回已确认的运营字段")
	}
	if obj, ok := result.(mainObject); err == nil && ok {
		mainNativeUnknown(obj, value, "")
	}
	if err == nil && mainHas("passiveMonitorModels passiveMonitorMatrix passiveMonitorUsers passiveMonitorErrors", call.Projection) {
		obj := result.(mainObject)
		if _, exists := obj["items"]; !exists {
			err = errors.New("主站未返回原生监控列表")
		}
	}
	return result, true, err
}
