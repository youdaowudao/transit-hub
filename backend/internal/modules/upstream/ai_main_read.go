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
func WithAIMainRead(ctx context.Context, baseURL string, allowed func(context.Context) bool, slots chan struct{}) (context.Context, error) {
	ctx, err := WithAIRead(ctx, baseURL, true, allowed, slots)
	if err != nil {
		return ctx, err
	}
	scope := ctx.Value(aiReadContextKey{}).(aiReadScope)
	scope.mainQuery = true
	return context.WithValue(ctx, aiReadContextKey{}, scope), nil
}

const mainAdminPrefix = "/api/v1/admin/"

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
	case "ops/dashboard/snapshot-v2", "ops/dashboard/overview", "ops/dashboard/latency-histogram",
		"ops/dashboard/error-distribution", "ops/dashboard/throughput-trend", "ops/dashboard/error-trend",
		"dashboard/snapshot-v2", "dashboard/models", "dashboard/groups", "dashboard/user-breakdown",
		"groups/capacity-summary", "ops/account-availability", "ops/concurrency", "ops/user-concurrency", "ops/realtime-traffic",
		"ops/error-records", "ops/requests", "ops/request-errors", "ops/upstream-errors", "ops/system-logs",
		"usage/stats", "usage/cache-hit-rate", "usage", "usage/search-users", "usage/search-api-keys",
		"groups", "accounts", "channels", "channels/model-pricing", "video-tasks":
		return true
	}
	parts := strings.Split(relative, "/")
	if len(parts) >= 2 && mainNumericID(parts[1]) {
		if len(parts) == 2 {
			switch parts[0] {
			case "users", "groups", "accounts", "channels":
				return true
			}
		}
		if len(parts) == 3 {
			switch parts[0] + "/" + parts[2] {
			case "users/api-keys", "users/rpm-status", "users/platform-quotas", "groups/model-allowlist-candidates":
				return true
			}
		}
	}
	if len(parts) >= 3 && parts[0] == "ops" && mainNumericID(parts[2]) {
		return (len(parts) == 3 && parts[1] == "errors") ||
			(len(parts) == 4 && ((parts[1] == "error-records" && parts[3] == "members") || (parts[1] == "request-errors" && parts[3] == "upstream-errors")))
	}
	return false
}

func mainNumericID(value string) bool {
	id, err := strconv.ParseInt(value, 10, 64)
	return err == nil && id > 0 && strconv.FormatInt(id, 10) == value
}

// AIMainRead is solely for the typed Hub main-query planner. It accepts no
// externally supplied URL, authentication headers or arbitrary POST body.
func (s *PlatformService) AIMainRead(ctx context.Context, session Session, path string, query url.Values, ids []int64) (map[string]any, error) {
	scope, ok := ctx.Value(aiReadContextKey{}).(aiReadScope)
	if !ok || !scope.mainQuery || session.Platform != PlatformSub2API || !session.IsAuthenticated() {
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
	} else if !mainReadGETPath(path) || len(ids) != 0 {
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
