package ai_call

import (
	"encoding/json"
	"strings"

	"transithub/backend/internal/modules/upstream"
)

// Business settings are selected by schema, never by recursively cleaning
// arbitrary configuration text. Do not read client secrets or custom prompts.
func projectBusinessSettings(out mainObject, input any) {
	for k, v := range mainFields(input, settingMetrics, "", settingSwitches) {
		out[k] = v
	}
	for _, name := range strings.Fields("email github google oidc wechat linuxdo dingtalk") {
		prefix := "auth_source_default_" + name + "_"
		for k, v := range mainFields(input, prefix+"balance "+prefix+"concurrency", "", prefix+"grant_on_signup "+prefix+"grant_on_first_bind") {
			out[k] = v
		}
		mainRowField(out, input, prefix+"subscriptions", mainTypedFields("group_id validity_days", "", "", "", ""))
		quotaSettings(out, input, prefix+"platform_quotas")
	}
	quotaSettings(out, input, "default_platform_quotas")
	mainNested(out, input, "enterprise_billing", mainTypedFields("bank_credit_percent invoice_fee_percent", "", "", "", ""))
	mainRowField(out, input, "payment_recharge_bonus_tiers", mainTypedFields("min_amount bonus_percent", "", "", "", ""))
	for _, name := range []string{"table_page_size_options", "quick_import_gpt_group_ids"} {
		mainValueArray(out, input, name, true)
	}
	mainNested(out, input, "partner_policy", mainTypedFields("settlement_hours collection_rate min_recharge min_days", "", "collection_enabled enabled", "", ""))
	mainNested(out, input, "captcha_scene_policy", mainTypedFields("", "", "register login forgot_password", "", ""))
	mainNested(out, input, "upstream_failure_rules", func(v any) mainObject {
		row := mainObject{}
		mainNested(row, v, "openai_403", mainTypedFields("threshold window_minutes pause_minutes", "", "enabled", "", ""))
		mainNested(row, v, "model", mainTypedFields("second_seconds later_seconds observe_minutes", "", "", "", ""))
		mainNested(row, v, "proxy", mainTypedFields("threshold window_seconds pause_seconds collapse_seconds", "", "enabled", "", ""))
		mainNested(row, v, "transport", mainTypedFields("reachability_seconds proxy_auth_seconds", "", "enabled", "", ""))
		mainNested(row, v, "health", mainTypedFields("", "", "enabled is_default", "", ""))
		return row
	})
	mainNested(out, input, "checkin", func(value any) mainObject {
		row := mainFields(value, "", "", "config_valid captcha_available")
		mainNested(row, value, "config", mainTypedFields("veteran_min veteran_max newcomer_min newcomer_max newcomer_cap newcomer_after_cap min_account_age_days ip_daily_limit email_verify_first email_verify_every", "", "enabled newcomer_captcha email_verify_enabled email_verify_skip_reserved", "", ""))
		return row
	})

	mainNested(out, input, "upstream_charged_failure", mainTypedFields("rate_limit_first_wait_seconds rate_limit_next_wait_seconds rate_limit_no_alternative_wait_seconds rate_limit_switch_after rate_limit_avoid_minutes unclear_switch_after avoid_minutes", "", "enabled", "", ""))
	mainNested(out, input, "auto_upstream_cooldown", func(value any) mainObject {
		row := mainObject{}
		for _, key := range []string{"current", "preset"} {
			mainNested(row, value, key, mainTypedFields("failure_threshold window_seconds cooldown_seconds revision", "effective_at", "enabled", "", ""))
		}
		return row
	})
	mainNested(out, input, "request_body_fixes", func(value any) mainObject {
		row := mainObject{}
		for _, key := range []string{"saved", "effective"} {
			mainNested(row, value, key, mainTypedFields("revision", "", "ws_bridge_tool_detection http_tool_rewrite", "", ""))
		}
		return row
	})
	mainNested(out, input, "openai_fast_policy_settings", func(value any) mainObject {
		row := mainObject{}
		mainRowField(row, value, "rules", func(rule any) mainObject {
			data := mainObject{}
			for _, k := range []string{"service_tier", "action", "scope", "fallback_action"} {
				if val := caddyString(mainGet(rule, k)); mainHas("fast flex priority all oauth apikey api_key allow block strip pass deny remove", val) {
					data[k] = val
				}
			}
			mainValueArray(data, rule, "model_whitelist", false)
			return data
		})
		return row
	})
	for _, key := range []string{"quick_import_text_model_id", "grok_default_text_model"} {
		if label, ok := mainGet(input, key).(string); ok && (label == "" || mainModelLabel(label)) {
			out[key] = label
		}
	}
	for _, key := range strings.Fields("codex_cli_only_blacklist codex_cli_only_whitelist codex_cli_only_engine_fingerprint_signals") {
		raw, ok := mainGet(input, key).(string)
		if !ok || len(raw) > 128<<10 {
			continue
		}
		if strings.TrimSpace(raw) == "" {
			out[key] = []any{}
			out[key+"_state"] = "unset"
			continue
		}
		var rows []map[string]any
		if json.Unmarshal([]byte(raw), &rows) != nil || rows == nil {
			continue
		}
		out[key] = mainRowsFromClientRules(rows, key == "codex_cli_only_engine_fingerprint_signals")
	}
}

func quotaSettings(out mainObject, input any, key string) {
	mainNested(out, input, key, func(value any) mainObject {
		row := mainObject{}
		for _, platform := range strings.Fields("openai anthropic gemini antigravity grok perplexity deepseek") {
			mainNested(row, value, platform, mainTypedFields("daily weekly monthly", "", "", "", ""))
		}
		return row
	})
}

func mainRowsFromClientRules(rows []map[string]any, engine bool) []any {
	out := make([]any, 0, len(rows))
	for _, row := range rows {
		info := mainObject{}
		key := "ua_contains"
		if engine {
			key = "match"
			if kind := caddyString(row["type"]); mainHas("header_exact header_prefix body_path", kind) {
				info["type"] = kind
			}
			if flag, ok := row["required"].(bool); ok {
				info["required"] = flag
			}
		} else {
			if source, ok := row["originator"].(string); ok && (source == "" || knownClientAttribute("originator", source)) {
				info["originator"] = source
			}
			if flag, ok := row["skip_engine_fingerprint"].(bool); ok {
				info["skip_engine_fingerprint"] = flag
			}
		}
		parts, _ := row[key].([]any)
		safe := []string{}
		for _, part := range parts {
			marker, ok := part.(string)
			if !ok || marker == "" {
				continue
			}
			if engine {
				switch info["type"] {
				case "header_exact":
					if !mainHas(caddyConversationHeaders+" "+caddyThreadHeaders+" "+caddyProtocolSignals+" "+clientBuildFields+" user-agent", strings.ToLower(marker)) {
						continue
					}
				case "header_prefix":
					if !mainHas("x-codex- x-stainless-", strings.ToLower(marker)) {
						continue
					}
				case "body_path":
					if !mainHas("client_metadata.x-codex-window-id client_metadata.x-codex-installation-id client_metadata.thread_id client_metadata.session_id", marker) {
						continue
					}
				default:
					continue
				}
			} else if upstream.SafeAIUserAgent(marker) != marker && !knownClientAttribute("originator", marker) {
				continue
			}
			safe = append(safe, marker)
		}
		info[key] = safe
		if len(parts) != len(safe) || parts == nil || engine && info["type"] == nil || !engine && row["originator"] != nil && info["originator"] == nil {
			info["incomplete"] = true
		}
		out = append(out, info)
	}
	return out
}

const settingMetrics = "auto_connect_antigravity_group_id auto_connect_claude_group_id auto_connect_codex_group_id auto_connect_dsh_group_id balance_low_notify_threshold cyber_session_block_ttl_seconds enterprise_concurrency enterprise_member_concurrency enterprise_member_daily_limit enterprise_member_total_limit enterprise_transfer_company_limit enterprise_transfer_personal_limit oidc_connect_clock_skew_seconds openai_oauth_scheduling_rate_multiplier openai_stream_diagnostics_server_time openai_stream_diagnostics_until payment_balance_recharge_multiplier payment_cancel_rate_limit_max payment_cancel_rate_limit_window payment_daily_limit payment_max_amount payment_max_pending_orders payment_min_amount payment_order_timeout_minutes payment_recharge_fee_rate payment_subscription_usd_to_cny_rate quick_import_image_group_id table_default_page_size"
const settingSwitches = "account_quota_notify_enabled aliyun_captcha_enabled api_key_acl_trust_forwarded_ip balance_low_notify_enabled balance_recharge_notify_enabled captcha_scene_policy_invalid channel_monitor_hide_throughput channel_monitor_hide_user_ranking compact_home_enabled dingtalk_connect_bypass_registration dingtalk_connect_enabled dingtalk_connect_sync_corp_email dingtalk_connect_sync_dept dingtalk_connect_sync_display_name enterprise_opening_enabled force_email_on_third_party_signup github_oauth_enabled google_oauth_enabled hide_ccs_import_button linuxdo_connect_enabled login_agreement_enabled model_plaza_require_auth oidc_connect_enabled oidc_connect_require_email_verified oidc_connect_use_pkce oidc_connect_validate_id_token openai_responses_history_failover_enabled payment_alipay_force_qrcode payment_alipay_mobile_precreate_deep_link payment_balance_disabled payment_cancel_rate_limit_enabled payment_enabled payment_visible_method_alipay_enabled payment_visible_method_wxpay_enabled plugin_management_enabled purchase_subscription_enabled redeem_page_enabled registration_country_db_loaded registration_risk_settings_invalid smtp_use_tls subscription_expiry_notify_enabled subscription_purchase_notify_enabled tencent_captcha_enabled turnstile_enabled wechat_connect_enabled wechat_connect_mobile_enabled wechat_connect_mp_enabled wechat_connect_open_enabled"
const knownExcludedSettings = "account_quota_notify_emails account_scheduling_thresholds aliyun_captcha_access_key_id aliyun_captcha_access_key_secret_configured aliyun_captcha_prefix aliyun_captcha_region aliyun_captcha_scene_id api_base_url balance_low_notify_recharge_url claude_oauth_system_prompt claude_oauth_system_prompt_blocks contact_info custom_endpoints custom_menu_items cyber_policy_user_allowlist dingtalk_connect_client_id dingtalk_connect_client_secret_configured dingtalk_connect_corp_restriction_policy dingtalk_connect_internal_corp_id dingtalk_connect_redirect_url dingtalk_connect_sync_corp_email_attr_key dingtalk_connect_sync_corp_email_attr_name dingtalk_connect_sync_dept_attr_key dingtalk_connect_sync_dept_attr_name dingtalk_connect_sync_display_name_attr_key dingtalk_connect_sync_display_name_attr_name doc_url forwarded_client_ip_headers frontend_url frontend_url_allowlist github_oauth_client_id github_oauth_client_secret_configured github_oauth_frontend_redirect_url github_oauth_redirect_url google_oauth_client_id google_oauth_client_secret_configured google_oauth_frontend_redirect_url google_oauth_redirect_url grok_default_base_url_mode home_content identity_patch_prompt linuxdo_connect_client_id linuxdo_connect_client_secret_configured linuxdo_connect_redirect_url login_agreement_documents login_agreement_mode login_agreement_updated_at model_plaza_description oidc_connect_allowed_signing_algs oidc_connect_authorize_url oidc_connect_client_id oidc_connect_client_secret_configured oidc_connect_discovery_url oidc_connect_frontend_redirect_url oidc_connect_issuer_url oidc_connect_jwks_url oidc_connect_provider_name oidc_connect_redirect_url oidc_connect_scopes oidc_connect_token_auth_method oidc_connect_token_url oidc_connect_userinfo_email_path oidc_connect_userinfo_id_path oidc_connect_userinfo_url oidc_connect_userinfo_username_path passkey_configured passkey_rp_id passkey_rp_origins payment_cancel_rate_limit_unit payment_cancel_rate_limit_window_mode payment_enabled_types payment_help_image_url payment_help_text payment_load_balance_strategy payment_product_name_prefix payment_product_name_suffix payment_recharge_bonus_mode payment_recharge_bonus_notice payment_visible_method_alipay_source payment_visible_method_wxpay_source purchase_subscription_url redeem_shops registration_country_db_path registration_email_suffix_whitelist site_brand site_logo site_name site_subtitle smtp_from_email smtp_from_name smtp_host smtp_password_configured smtp_port smtp_username tencent_captcha_app_id tencent_captcha_app_secret_key_configured tencent_captcha_cloud_secret_id_configured tencent_captcha_cloud_secret_key_configured tencent_captcha_region totp_encryption_key_configured turnstile_secret_key_configured turnstile_site_key wechat_connect_app_id wechat_connect_app_secret_configured wechat_connect_frontend_redirect_url wechat_connect_mobile_app_id wechat_connect_mobile_app_secret_configured wechat_connect_mode wechat_connect_mp_app_id wechat_connect_mp_app_secret_configured wechat_connect_open_app_id wechat_connect_open_app_secret_configured wechat_connect_redirect_url wechat_connect_scopes"
