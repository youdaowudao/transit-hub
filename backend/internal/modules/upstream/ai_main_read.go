package upstream

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// WithAIMainRead uses the same origin, cancellation, permission and concurrency
// checks as existing AI reads, with a separate fixed administrator read scope.
func WithAIMainRead(ctx context.Context, baseURL string, allowed func(context.Context) bool, slots *AIReadSlots) (context.Context, error) {
	ctx, err := WithAIRead(ctx, baseURL, true, allowed, slots)
	if err != nil {
		return ctx, err
	}
	scope := ctx.Value(aiReadContextKey{}).(aiReadScope)
	scope.mainQuery = true
	return context.WithValue(ctx, aiReadContextKey{}, scope), nil
}

const mainAdminPrefix = "/api/v1/admin/"
const RequestDiagnosticPath = mainAdminPrefix + "ops/request-diagnostics"

func WithRequestDiagnostic(ctx context.Context, cursor string) (context.Context, error) {
	scope, ok := ctx.Value(aiReadContextKey{}).(aiReadScope)
	if !ok || !scope.mainQuery || cursor != "" && !ValidDiagnosticCursor(cursor) {
		return ctx, errors.New("主站按单明细授权或续页参数无效")
	}
	scope.diagnostic = true
	scope.diagnosticCursor = cursor
	return context.WithValue(ctx, aiReadContextKey{}, scope), nil
}

// A POST is a read only for these three existing batch statistics endpoints.
func mainBatchField(path string) string {
	switch path {
	case mainAdminPrefix + "accounts/today-stats/batch":
		return "account_ids"
	case mainAdminPrefix + "dashboard/users-usage":
		return "user_ids"
	case mainAdminPrefix + "dashboard/api-keys-usage":
		return "api_key_ids"
	}
	return ""
}

func mainReadGETPath(path string) bool {
	if !strings.HasPrefix(path, mainAdminPrefix) {
		return false
	}
	relative := strings.TrimPrefix(path, mainAdminPrefix)
	switch relative {
	case "ops/request-diagnostics":
		return true
	case "ops/dashboard/snapshot-v2", "ops/dashboard/overview", "ops/dashboard/latency-histogram",
		"ops/dashboard/error-distribution", "ops/dashboard/throughput-trend", "ops/dashboard/error-trend",
		"dashboard/snapshot-v2", "dashboard/models", "dashboard/groups", "dashboard/user-breakdown",
		"groups/capacity-summary", "ops/account-availability", "ops/concurrency", "ops/user-concurrency", "ops/realtime-traffic",
		"ops/error-records", "ops/requests", "ops/request-errors", "ops/upstream-errors", "ops/system-logs",
		"usage/stats", "usage/cache-hit-rate", "usage", "usage/search-users", "usage/search-api-keys",
		"groups", "accounts", "channels", "channels/model-pricing", "video-tasks",
		"users", "subscriptions", "groups/usage-summary", "proxies", "accounts/upstream-billing-rates", "channels/pricing/sync-models", "video-models", "video-models/repair-accounts", "video-success",
		"dashboard/users-trend", "dashboard/api-keys-trend", "dashboard/users-ranking", "usage/cleanup-tasks", "usage/running",
		"ops/ingress-rejections", "ops/ingress-rejections/health", "ops/auth-cache-invalidation/health", "ops/system-logs/health", "dashboard/ws-ingress-runtime",
		"ops/alert-rules", "ops/alert-events", "ops/dashboard/openai-token-stats", "audit-logs", "audit-logs/ip-related-users", "settings", "ops/runtime/logging", "ops/advanced-settings", "ops/runtime/alert", "ops/settings/metric-thresholds",
		"settings/overload-cooldown", "settings/rate-limit-429-cooldown", "settings/openai-images-oauth-unavailable-cooldown", "settings/stream-timeout", "settings/panel-rate-limit", "settings/global-access-ip-blacklist":
		return true
	case "settings/rectifier", "settings/beta-policy", "settings/user-account-blocks", "accounts/upstream-billing-probe/settings", "accounts/ollama-cloud-usage/settings", "accounts/opencode-go-usage/settings", "channel-monitors", "channel-monitor-v2/config", "channel-monitor-v2/dimensions", "channel-monitor-v2/snapshot", "channel-monitor-v2/models", "channel-monitor-v2/matrix", "channel-monitor-v2/errors", "channel-monitor-v2/users", "risk-control/logs", "risk-control/status", "affiliates/users", "affiliates/invites", "affiliates/rebates", "affiliates/transfers", "prompt-audit/config", "prompt-audit/runtime", "prompt-audit/events":
		return true
	}
	parts := strings.Split(relative, "/")
	if len(parts) >= 2 && mainNumericID(parts[1]) {
		if len(parts) == 2 {
			switch parts[0] {
			case "users", "groups", "accounts", "channels", "subscriptions", "proxies", "audit-logs", "channel-monitors":
				return true
			}
		}
		if len(parts) == 3 {
			switch parts[0] + "/" + parts[2] {
			case "users/api-keys", "users/inviter", "users/rpm-status", "users/platform-quotas", "users/balance-history", "groups/model-allowlist-candidates", "groups/rate-multipliers", "groups/api-keys", "groups/composite-routes", "groups/subscriptions", "subscriptions/progress", "proxies/accounts", "accounts/stats", "accounts/today-stats", "accounts/usage", "accounts/ollama-cloud-usage", "accounts/opencode-go-usage", "accounts/scheduled-test-plans", "scheduled-test-plans/results", "accounts/whitelist-test-run", "accounts/temp-unschedulable", "accounts/grok-media-eligibility", "channel-monitors/history":
				return true
			}
		}
	}
	if len(parts) == 4 && parts[0] == "affiliates" && parts[1] == "users" && mainNumericID(parts[2]) && parts[3] == "overview" {
		return true
	}
	if len(parts) >= 3 && parts[0] == "ops" && mainNumericID(parts[2]) {
		return (len(parts) == 3 && (parts[1] == "errors" || parts[1] == "alert-events")) ||
			(len(parts) == 4 && ((parts[1] == "error-records" && parts[3] == "members") || (parts[1] == "request-errors" && parts[3] == "upstream-errors")))
	}
	return false
}

func mainRawArrayPath(path string) bool {
	parts := strings.Split(strings.TrimPrefix(path, mainAdminPrefix), "/")
	return len(parts) == 3 && mainNumericID(parts[1]) && ((parts[0] == "accounts" && parts[2] == "scheduled-test-plans") || (parts[0] == "scheduled-test-plans" && parts[2] == "results"))
}

// Whitelist test results are saved records returned as a raw DTO.
func mainRawWhitelistPath(path string) bool {
	parts := strings.Split(strings.TrimPrefix(path, mainAdminPrefix), "/")
	return len(parts) == 3 && parts[0] == "accounts" && mainNumericID(parts[1]) && parts[2] == "whitelist-test-run"
}

// The account usage GET defaults to an active provider query. Only its
// explicitly passive, stored-data form belongs to the main-read scope.
func mainReadQueryAllowed(path string, query url.Values) bool {
	if path == RequestDiagnosticPath {
		return len(query) == 2 && len(query["kind"]) == 1 && len(query["id"]) == 1 && (query.Get("kind") == "usage" || query.Get("kind") == "error") && mainNumericID(query.Get("id"))
	}
	for _, values := range query {
		for _, value := range values {
			if UnsafeAIQueryText(value) {
				return false
			}
		}
	}
	parts := strings.Split(strings.TrimPrefix(path, mainAdminPrefix), "/")
	if len(parts) == 3 && parts[0] == "accounts" && mainNumericID(parts[1]) && parts[2] == "usage" {
		return len(query) == 1 && len(query["source"]) == 1 && query.Get("source") == "passive"
	}
	return !query.Has("force") && !query.Has("nocache") && !query.Has("include_detail") && !query.Has("include_upstream_diagnostic")
}

// Diagnostic cursors are opaque pagination handles. The main site verifies
// the anchor, grant and snapshot on every page.
func ValidDiagnosticCursor(value string) bool {
	if len(value) == 0 || len(value) > 512 {
		return false
	}
	for _, c := range value {
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_' {
			continue
		}
		return false
	}
	return true
}

func mainNumericID(value string) bool {
	id, err := strconv.ParseInt(value, 10, 64)
	return err == nil && id > 0 && strconv.FormatInt(id, 10) == value
}

// AIMainRead is solely for the typed Hub main-query planner. It accepts no
// externally supplied URL, authentication headers or arbitrary POST body.
func (s *PlatformService) AIMainRead(ctx context.Context, session Session, path string, query url.Values, ids []int64) (map[string]any, error) {
	scope, ok := ctx.Value(aiReadContextKey{}).(aiReadScope)
	if !ok || !scope.mainQuery || (path == RequestDiagnosticPath) != scope.diagnostic || session.Platform != PlatformSub2API || !session.IsAuthenticated() {
		return nil, errors.New("当前工作区没有可用的主站读取范围")
	}
	options := adminAuthOptions(session)
	if field := mainBatchField(path); field != "" {
		if len(ids) == 0 || len(query) != 0 {
			return nil, errors.New("主站批量统计只接受有效数字编号")
		}
		for _, id := range ids {
			if id <= 0 {
				return nil, errors.New("主站批量统计只接受有效数字编号")
			}
		}
		options.Method = http.MethodPost
		options.Body = map[string][]int64{field: ids}
	} else if !mainReadGETPath(path) || !mainReadQueryAllowed(path, query) || len(ids) != 0 {
		return nil, errors.New("请求超出已授权的主站只读接口范围")
	}
	endpoint := strings.TrimRight(session.BaseURL, "/") + path
	if len(query) > 0 {
		endpoint += "?" + query.Encode()
	}
	response, err := s.httpClient.requestJSONWithContext(ctx, endpoint, options)
	if err != nil {
		return nil, err
	}
	payload, ok := response.Payload.(map[string]any)
	if !ok {
		return nil, errors.New("主站响应格式未确认，请检查主站接口版本")
	}
	return payload, nil
}
