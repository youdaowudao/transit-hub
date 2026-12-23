package ai_call

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"transithub/backend/internal/modules/upstream"
)

type mainFixtureCall struct {
	path  string
	query url.Values
	ids   []int64
}
type mainFixture struct {
	*priceFixture
	mu            sync.Mutex
	calls         []mainFixtureCall
	origin        string
	rosterReads   int
	groupReads    int
	groupRosters  map[string][]upstream.AdminGroupAccountInfo
	responses     map[string]any
	requestCounts map[string]any
}

func (f *mainFixture) StoredSession(ctx context.Context, user, workspace string) (upstream.Session, bool, error) {
	session, exists, err := f.priceFixture.StoredSession(ctx, user, workspace)
	if f.origin != "" {
		session.BaseURL = f.origin
	}
	return session, exists, err
}

func (f *mainFixture) FetchAdminAllGroupsContext(ctx context.Context, session upstream.Session) ([]upstream.AdminGroupInfo, error) {
	f.mu.Lock()
	f.groupReads++
	f.mu.Unlock()
	return f.priceFixture.FetchAdminAllGroupsContext(ctx, session)
}

func (f *mainFixture) ListAdminGroupAccountsContext(ctx context.Context, session upstream.Session, group upstream.AdminGroupInfo) ([]upstream.AdminGroupAccountInfo, error) {
	f.mu.Lock()
	f.rosterReads++
	f.mu.Unlock()
	if f.groupRosters != nil {
		return f.groupRosters[group.ID], nil
	}
	return f.priceFixture.ListAdminGroupAccountsContext(ctx, session, group)
}

func (f *mainFixture) AIMainRead(_ context.Context, _ upstream.Session, path string, query url.Values, ids []int64) (map[string]any, error) {
	f.mu.Lock()
	f.calls = append(f.calls, mainFixtureCall{path, query, ids})
	f.mu.Unlock()
	var data any
	if path == "/api/v1/admin/ops/requests" && f.requestCounts != nil {
		if total, ok := f.requestCounts[query.Get("kind")]; ok {
			return map[string]any{"code": json.Number("0"), "data": mainObject{"items": []any{}, "total": total, "page": 1, "page_size": 1}}, nil
		}
	}
	if data, ok := f.responses[path]; ok {
		return map[string]any{"code": json.Number("0"), "data": data}, nil
	}
	switch path {
	case "/api/v1/admin/ops/dashboard/snapshot-v2":
		data = map[string]any{"overview": map[string]any{"success_count": json.Number("1605"), "error_count_total": json.Number("33"), "ttft": map[string]any{"p95_ms": json.Number("230")}}, "throughput_trend": map[string]any{"points": []any{map[string]any{"switch_count": json.Number("2")}}}}
	case "/api/v1/admin/dashboard/snapshot-v2":
		data = map[string]any{"stats": map[string]any{"active_users": json.Number("64"), "today_requests": json.Number("303")}}
	case "/api/v1/admin/ops/error-records":
		data = map[string]any{"items": []any{map[string]any{"representative_id": json.Number("42"), "count": json.Number("5"), "user_count": json.Number("1"), "representative": map[string]any{"status_code": json.Number("429"), "api_key_id": json.Number("456"), "message": "synthetic-private-body"}}}, "total": json.Number("1"), "total_records": json.Number("5"), "recovery_error": "timeout"}
	case "/api/v1/admin/groups/61":
		data = map[string]any{"id": json.Number("61"), "name": "fixture-group", "status": "active", "rate_multiplier": json.Number("0.45"), "model_allowlist": map[string]any{"enabled": false, "models": []any{}}}
	case "/api/v1/admin/video-tasks":
		data = map[string]any{"items": []any{map[string]any{"task_id": "fixture-task", "api_key_id": "456", "billing_state": "refunded", "billing": map[string]any{"maximum_amount": "1.00000000", "refunded_amount": "1.00000000", "charged_amount": "0.00000000"}, "failure_reason": "upstream_failed", "credential_fingerprint": "synthetic-real-key"}}, "total": json.Number("1")}
	case "/api/v1/admin/dashboard/users-usage":
		data = map[string]any{"stats": map[string]any{"123": map[string]any{"user_id": json.Number("123"), "today_actual_cost": json.Number("1.5"), "total_actual_cost": json.Number("6.5")}}}
	case "/api/v1/admin/usage/stats":
		data = map[string]any{"total_requests": json.Number("303"), "total_cost": json.Number("19.80164920"), "total_actual_cost": json.Number("8.91074214"), "total_account_cost": json.Number("3.96032984"), "total_input_tokens": json.Number("200"), "total_cache_creation_tokens": json.Number("50"), "total_cache_read_tokens": json.Number("750"), "extra": map[string]any{"key": "synthetic-real-key"}}
	case "/api/v1/admin/dashboard/models":
		data = map[string]any{"models": []any{map[string]any{"model": "fixture-model", "requests": json.Number("303"), "actual_cost": json.Number("8.91074214")}}, "start_date": "2026-12-21", "end_date": "2026-12-21"}
	case "/api/v1/admin/dashboard/user-breakdown":
		data = map[string]any{"users": []any{map[string]any{"user_id": json.Number("123"), "email": "fixture@example.test", "requests": json.Number("303"), "actual_cost": json.Number("8.91074214")}}, "start_date": "2026-12-21", "end_date": "2026-12-21"}
	case "/api/v1/admin/usage":
		data = map[string]any{"items": []any{map[string]any{"id": json.Number("9007199254740993"), "user_id": json.Number("123"), "api_key_id": json.Number("456"), "account_id": json.Number("637"), "request_id": "main-fixture-request", "upstream_request_id": "fixture-request", "model": "fixture-model", "actual_cost": json.Number("2.34"), "api_key": map[string]any{"id": json.Number("456"), "name": "customer-key", "key": "synthetic-real-key"}, "user_agent": "synthetic-private-text", "session_id": "sk-synthetic-private-session", "error_body": "synthetic-private-body"}}, "total": json.Number("1"), "page": json.Number("1"), "page_size": json.Number("20")}
	case "/api/v1/admin/ops/requests":
		data = map[string]any{"items": []any{map[string]any{"request_id": "fixture-request", "error_id": json.Number("42"), "created_at": "2026-12-21T06:00:00Z", "kind": "error"}, map[string]any{"request_id": "unrelated", "error_id": json.Number("43")}}, "total": json.Number("2")}
	case "/api/v1/admin/ops/system-logs":
		data = map[string]any{"items": []any{map[string]any{"request_id": "fixture-request", "level": "warn", "created_at": "2026-12-21T05:59:59Z", "message": "synthetic-private-body", "extra": map[string]any{"key": "synthetic-real-key"}}}, "total": json.Number("1")}
	case "/api/v1/admin/ops/request-errors/42/upstream-errors":
		data = map[string]any{"items": []any{map[string]any{"id": json.Number("87"), "request_id": "fixture-request", "created_at": "2026-12-21T05:59:58Z", "status_code": json.Number("429")}}, "total": json.Number("1")}
	case "/api/v1/admin/ops/errors/42":
		data = map[string]any{"id": json.Number("42"), "request_id": "fixture-request"}
	case "/api/v1/admin/usage/search-users":
		data = []any{map[string]any{"id": json.Number("123"), "email": "fixture@example.test", "deleted": false, "key": "synthetic-real-key"}}
	case "/api/v1/admin/users/123/api-keys":
		data = map[string]any{"items": []any{map[string]any{"id": json.Number("456"), "name": "customer-key", "key": "synthetic-real-key", "status": "active", "group_id": json.Number("61")}}, "total": json.Number("1")}
	default:
		data = map[string]any{}
	}
	return map[string]any{"code": json.Number("0"), "data": data}, nil
}

// 误填进模型映射或模型筛选的凭据不能返回给 AI；正常模型名照常使用。
func TestAIMainModelMappingNeverReturnsCredentials(t *testing.T) {
	_, _, f, mux := mainFixtureService()
	f.priceFixture = newPriceFixture(upstream.PlatformSub2API)
	schedulable := true
	prefixed, opaque, proxy := "sk-synthetic0123456789abcdefghijkl", strings.Repeat("0123456789abcdef", 2), "synthetic-user:synthetic-pass@proxy.example.test:8080"
	f.accounts = []upstream.AdminGroupAccountInfo{
		{ID: "1", Name: "first", GroupIDs: []string{"61"}, Status: "active", Schedulable: &schedulable, ModelMappingKnown: true, ModelMapping: map[string]string{"fixture-model": prefixed, "other-model": opaque, "proxy-model": proxy, "opus": "claude-opus-4-6"}},
		{ID: "2", Name: "second", GroupIDs: []string{"61"}, Status: "active", Schedulable: &schedulable, ModelMappingKnown: true, ModelMapping: map[string]string{"unrelated-model": "actual"}},
	}
	mainEnable(t, mux, `{"workspaceId":"fixture-workspace","mainReadEnabled":true,"allowedIp":"192.0.2.10"}`)
	w := request(mux, "POST", "/api/ai/main-query", `{"queries":[{"id":"all","type":"catalog","view":"targets","filters":{"group_id":61}},{"id":"one","type":"catalog","view":"targets","filters":{"group_id":61,"models":["fixture-model","other-model","proxy-model","opus"]}},{"id":"supply","type":"catalog","view":"supply","filters":{"group_id":61,"models":["fixture-model","other-model","proxy-model","opus"]}}]}`, fixtureIP, false)
	body := w.Body.String()
	if w.Code != 200 || strings.Contains(body, prefixed) || strings.Contains(body, opaque) || strings.Contains(body, "synthetic-pass") {
		t.Errorf("mapping credential exposed: %d %s", w.Code, body)
	}
	for _, want := range []string{`"opus":"claude-opus-4-6"`, `"upstreamModel":"claude-opus-4-6"`, `"mappedModel":"claude-opus-4-6"`, `"unknownEligibility":1`, `"modelMappingKnown":false`} {
		if !strings.Contains(body, want) {
			t.Errorf("missing mapping evidence %s in %s", want, body)
		}
	}
	if len(f.accounts[0].ModelMapping) != 4 {
		t.Error("projection changed the shared account mapping")
	}
	reads := f.rosterReads
	for _, filter := range []string{`"model":"` + opaque + `"`, `"models":["opus","` + opaque + `"]`} {
		for _, view := range []string{"targets", "supply"} {
			w := request(mux, "POST", "/api/ai/main-query", `{"queries":[{"id":"q","type":"catalog","view":"`+view+`","filters":{"group_id":61,`+filter+`}}]}`, fixtureIP, false)
			if !strings.Contains(w.Body.String(), `"status":"invalid"`) || strings.Contains(w.Body.String(), opaque) {
				t.Errorf("credential-shaped model filter accepted by %s: %s", view, w.Body)
			}
		}
	}
	if f.rosterReads != reads {
		t.Error("invalid model filter still read the account directory")
	}
}

// 主站账号性能接口只接受 total、group、account；账号×分组汇总走 windowStats。
func TestAIMainPerformanceRejectsAccountGroupDimension(t *testing.T) {
	_, _, f, mux := mainFixtureService()
	mainEnable(t, mux, `{"workspaceId":"fixture-workspace","mainReadEnabled":true,"allowedIp":"192.0.2.10"}`)
	w := request(mux, "POST", "/api/ai/main-query", `{"queries":[{"id":"p","type":"usage","view":"performance","filters":{"dimension":"account_group"}}]}`, fixtureIP, false)
	if w.Code != 200 || len(f.calls) != 0 || !strings.Contains(w.Body.String(), "usage/windowStats") {
		t.Fatalf("unsupported dimension reached the main site: %d calls=%d %s", w.Code, len(f.calls), w.Body)
	}
}

func TestAIMainQueryUploadEvidence(t *testing.T) {
	_, _, f, mux := mainFixtureService()
	f.responses = map[string]any{
		"/api/v1/admin/usage": mainObject{"items": []any{mainObject{
			"id": 17, "request_id": "request-17", "api_key_id": 456, "session_id": "conversation-17", "ip_address": "192.0.2.17", "user_agent": "Codex CLI/1.2", "actual_cost": json.Number("0.12345678"),
			"request_observation": mainObject{"client_transport": "http", "body_bytes": 1000, "input_items": 3, "input_images": 0, "has_previous_response": false, "send_attempts": 2, "attempted_body_bytes": 2000, "upstream_retries": 1, "account_switches": 0, "secret_blob": "synthetic-private-body"},
		}}, "total": 1, "page": 1, "page_size": 20},
		"/api/v1/admin/ops/errors/42":   mainObject{"id": 42, "request_id": "request-17", "client_ip": "192.0.2.17", "user_agent": "Codex CLI/1.2", "message": "Timed out reading request body", "duration_ms": 30001, "request_observation": mainObject{"failure_stage": "read_body", "failure_kind": "timeout", "declared_bytes": 1000, "bytes_read": 0, "upload_ms": 120034, "memory_budget": mainObject{"requested_bytes": 0, "total_used": 1024, "total_limit": 4096, "connection_exceeded": false}}, "error_body": "synthetic-private-body"},
		"/api/v1/admin/ops/system-logs": mainObject{"items": []any{mainObject{"request_id": "request-17", "message": "request body read failed", "extra": mainObject{"error_kind": "timeout", "status": 408, "protocol": "HTTP/2.0", "content_encoding": "identity", "content_length": 1000, "chunked": false, "bytes_read": 0, "read_ms": 30000, "authorization": "synthetic-private-body"}}}, "total": 1},
	}
	mainEnable(t, mux, `{"workspaceId":"fixture-workspace","mainReadEnabled":true,"mainReadDetailsEnabled":true,"allowedIp":"192.0.2.10"}`)
	w := request(mux, "POST", "/api/ai/main-query", `{"queries":[{"id":"usage","type":"usage","view":"details","filters":{"api_key_id":456,"session_id":"conversation-17","start_date":"2026-12-21","end_date":"2026-12-21","timezone":"Asia/Singapore"}},{"id":"error","type":"errors","view":"detail","filters":{"error_id":42}},{"id":"logs","type":"logs","view":"system","filters":{"request_id":"request-17","q":"read body"}}]}`, fixtureIP, false)
	if w.Code != 200 || len(f.calls) != 3 {
		t.Fatalf("upload evidence requests: %d %d", w.Code, len(f.calls))
	}
	for _, want := range []string{`"session_id":"conversation-17"`, `"input_images":0`, `"has_previous_response":false`, `"attempted_body_bytes":2000`, `"bytes_read":0`, `"declared_bytes":1000`, `"upload_ms":120034`, `"total_used":1024`, `"connection_exceeded":false`, `"read_ms":30000`, `"client_ip":"192.0.2.17"`, `"user_agent":"Codex CLI/1.2"`, `Timed out reading request body`} {
		if !strings.Contains(w.Body.String(), want) {
			t.Errorf("missing upload evidence %s", want)
		}
	}
	if strings.Contains(w.Body.String(), "synthetic-private-body") {
		t.Fatal("unsafe upload response")
	}
	for _, call := range f.calls {
		if strings.HasSuffix(call.path, "/usage") && (call.query.Get("session_id") != "conversation-17" || call.query.Get("api_key_id") != "456") {
			t.Fatal("session lookup lost source constraints")
		}
	}
}

func TestAIMainQueryExpandedNativeOperations(t *testing.T) {
	_, _, f, mux := mainFixtureService()
	f.responses = map[string]any{
		"/api/v1/admin/accounts":                   mainObject{"items": []any{mainObject{"id": 637, "proxy_id": 12, "name": "fixture account", "rate_multiplier": 0.5, "window_stats": mainObject{"requests": 3, "cost": 0.25, "user_cost": 1.2, "cache_hit_rate": 75}, "current_concurrency": 2, "credentials": mainObject{"model_mapping": mainObject{"public-model": "provider-model"}, "api_key": "synthetic-private-body"}, "extra": mainObject{"codex_request_compression": true, "upstream_request_id_header": "X-Request-ID", "upstream_request_id_detection": mainObject{"checked": true, "generation": "synthetic-private-body"}}}}, "total": 1, "page": 2, "page_size": 10, "stats_window": mainObject{"group_id": 61, "window_start": "2026-12-21T00:00:00+08:00", "window_end": "2026-12-22T00:00:00+08:00"}},
		"/api/v1/admin/users":                      mainObject{"items": []any{mainObject{"id": 123, "email": "fixture@example.test", "current_concurrency": 4, "balance": 10, "api_keys": []any{mainObject{"key": "synthetic-private-body"}}}}, "total": 1},
		"/api/v1/admin/groups/61/rate-multipliers": []any{mainObject{"user_id": 123, "rate_multiplier": 0.2, "rpm_override": 100}},
		"/api/v1/admin/subscriptions":              mainObject{"items": []any{mainObject{"id": 33, "group_id": 61, "user_id": 123, "daily_usage_usd": 1.2, "status": "active"}}, "total": 1},
		"/api/v1/admin/dashboard/users-ranking":    mainObject{"ranking": []any{mainObject{"user_id": 123, "actual_cost": 1.2, "requests": 3}}, "total_users": 1, "total_actual_cost": 1.2},
		"/api/v1/admin/ops/ingress-rejections":     mainObject{"items": []any{mainObject{"id": 1, "client_ip": "192.0.2.17", "reject_reason": "ip_restricted", "request_count": 3}}, "total": 1},
		"/api/v1/admin/video-tasks":                mainObject{"items": []any{mainObject{"task_id": "video_0123456789abcdef0123456789abcdef", "upstream_task_id": "provider-task-17", "upstream_status_ids": mainObject{"id": mainObject{"first": "provider-task-17", "latest": "provider-task-18"}}, "billing_state": "refunded", "billing": mainObject{"refunded_amount": "0.12345678", "charged_amount": "0.00000000"}, "storage_size": 0, "storage_attempts": 2, "upstream_diagnostic": mainObject{"body": "synthetic-private-body"}}}, "total": 1},
	}
	mainEnable(t, mux, `{"workspaceId":"fixture-workspace","mainReadEnabled":true,"allowedIp":"192.0.2.10"}`)
	// 账号用量指标只支持昨天、今天，日期取当天，避免写死后过期。
	today := time.Now().In(time.FixedZone("Asia/Singapore", 8*60*60)).Format(time.DateOnly)
	w := request(mux, "POST", "/api/ai/main-query", strings.ReplaceAll(`{"queries":[
	{"id":"account","type":"catalog","view":"accounts","filters":{"group_id":61,"sort_by":"today_user_cost","sort_order":"desc","include_window_stats":true,"start_date":"2026-12-21","end_date":"2026-12-21","timezone":"Asia/Singapore","page":2,"page_size":10}},
	{"id":"users","type":"users","view":"list","filters":{"api_key_group_id":61,"sort_by":"usage_today","sort_order":"desc"}},
	{"id":"rates","type":"catalog","view":"rateMultipliers","filters":{"group_id":61}},
	{"id":"subscriptions","type":"users","view":"subscriptions","filters":{"group_id":61,"status":"active"}},
	{"id":"ranking","type":"usage","view":"userRanking","filters":{"start_date":"2026-12-21","end_date":"2026-12-21","timezone":"Asia/Singapore","limit":10}},
	{"id":"ingress","type":"ops","view":"ingressRejections","filters":{"client_ip":"192.0.2.17","reason":"ip_restricted"}},
	{"id":"video","type":"tasks","view":"detail","filters":{"task_id":"video_0123456789abcdef0123456789abcdef"}},
	{"id":"caps","type":"catalog","view":"capabilities"}
	]}`, "2026-12-21", today), fixtureIP, false)
	if w.Code != 200 || len(f.calls) != 7 {
		t.Fatalf("expanded native source count: %d %d", w.Code, len(f.calls))
	}
	for _, want := range []string{`"window_stats"`, `"cache_hit_rate":75`, `"proxy_id":12`, `"codex_request_compression":true`, `"upstream_request_id_header":"X-Request-ID"`, `"current_concurrency":4`, `"rpm_override":100`, `"daily_usage_usd":1.2`, `"total_actual_cost":1.2`, `"request_count":3`, `"storage_size":0`, `"refunded_amount":"0.12345678"`, `"latest":"provider-task-18"`, `"capabilities"`} {
		if !strings.Contains(w.Body.String(), want) {
			t.Errorf("missing expanded business evidence %s", want)
		}
	}
	if strings.Contains(w.Body.String(), "synthetic-private-body") {
		t.Fatal("expanded response disclosed unsafe fields")
	}
	for _, call := range f.calls {
		switch call.path {
		case "/api/v1/admin/accounts":
			if call.query.Get("group") != "61" || call.query.Get("include_window_stats") != "1" || call.query.Get("sort_by") != "today_user_cost" || call.query.Get("page") != "2" {
				t.Fatal("account native window filters lost")
			}
		case "/api/v1/admin/users":
			if call.query.Get("api_key_group_id") != "61" || call.query.Get("sort_by") != "usage_today" {
				t.Fatal("user list native filters lost")
			}
		}
	}
}

func TestAIMainAccountInspectionKeepsModelAndErrorPopulation(t *testing.T) {
	_, _, f, mux := mainFixtureService()
	f.responses = map[string]any{
		"/api/v1/admin/usage/cache-hit-rate": mainObject{"items": []any{
			mainObject{"id": 1, "name": "fixture-current", "requests": 127, "input_tokens": 837, "cache_creation_tokens": 0, "cache_read_tokens": 9163, "cache_hit_rate": 91.63, "average_duration_ms": 8620, "upstream_error_count": 0, "rate_limit_count": 0, "schedulable": true, "account_exists": true},
			mainObject{"id": 2, "name": "fixture-errors-only", "requests": 0, "input_tokens": 0, "cache_creation_tokens": 0, "cache_read_tokens": 0, "cache_hit_rate": nil, "average_duration_ms": nil, "upstream_error_count": 9, "rate_limit_count": 3, "schedulable": true, "account_exists": true},
		}, "error_state": "available", "window_start": "2026-12-21T22:08:00+08:00", "window_end": "2026-12-21T23:08:00+08:00", "generated_at": "2026-12-21T23:08:01+08:00"},
		"/api/v1/admin/dashboard/models": mainObject{"models": []any{mainObject{"model": "gpt-6.2-sol", "requests": 12, "actual_cost": 1.2}}},
	}
	mainEnable(t, mux, `{"workspaceId":"fixture-workspace","mainReadEnabled":true,"allowedIp":"192.0.2.10"}`)
	w := request(mux, "POST", "/api/ai/main-query", `{"queries":[
	{"id":"performance","type":"usage","view":"performance","filters":{"group_id":61,"model":"Luna","model_source":"requested","account_ids":[1,2,2],"start_time":"2026-12-21T22:08:00+08:00","end_time":"2026-12-21T23:08:00+08:00"}},
	{"id":"repeat","type":"usage","view":"performance","filters":{"group_id":61,"model":"Luna","account_ids":[1,2],"start_time":"2026-12-21T22:08:00+08:00","end_time":"2026-12-21T23:08:00+08:00"}},
	{"id":"upstream","type":"usage","view":"models","filters":{"group_id":61,"account_id":1,"model_source":"upstream","start_date":"2026-12-21","end_date":"2026-12-21","timezone":"Asia/Singapore"}},
	{"id":"unsupported","type":"usage","view":"performance","filters":{"group_id":61,"model_source":"upstream","model":"gpt-6.2-sol"}}
	]}`, fixtureIP, false)
	if w.Code != 200 || len(f.calls) != 2 {
		t.Fatalf("unexpected inspection fanout %d %d", w.Code, len(f.calls))
	}
	for _, call := range f.calls {
		if strings.HasSuffix(call.path, "cache-hit-rate") && (call.query.Get("group_id") != "61" || call.query.Get("model") != "Luna" || call.query.Get("account_ids") != "1,2" || call.query.Get("include_performance") != "1") {
			t.Fatal("performance scope was broadened or duplicate IDs forwarded")
		}
		if strings.HasSuffix(call.path, "/models") && call.query.Get("model_source") != "upstream" {
			t.Fatal("lost upstream model dimension")
		}
	}
	var response struct {
		Results []mainQueryResult `json:"results"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil || len(response.Results) != 4 {
		t.Fatal("inspection response", err)
	}
	rows := mainGet(response.Results[0].Data[0].Value, "items").([]any)
	if mainGet(rows[1], "requests") != float64(0) || mainGet(rows[1], "upstream_error_count") != float64(9) || mainGet(rows[1], "cache_hit_rate") != nil || mainGet(rows[1], "schedulable") != true || response.Results[3].Status != "unsupported" {
		t.Fatal("error-only account was misclassified")
	}
	if strings.Contains(w.Body.String(), `"success_rate":`) {
		t.Fatal("invented success rate from error events")
	}
}

func TestAIMainOpsHealthAndUnsupportedSourceConditions(t *testing.T) {
	_, _, f, mux := mainFixtureService()
	f.responses = map[string]any{
		"/api/v1/admin/video-tasks":                        mainObject{"items": []any{mainObject{"task_id": "fixture-task", "billing_state": "held", "display_stage": "submitting", "sent_at": nil, "upstream_task_id": ""}}, "total": 1},
		"/api/v1/admin/ops/auth-cache-invalidation/health": mainObject{"outbox": mainObject{"running": true, "processed": 12, "pending": 0, "healthy_sla": 100000000}, "subscriber": mainObject{"connected": true, "failures": 0}, "lookup": mainObject{"total": 25, "rejected": 0}, "invalid_abuse": mainObject{"enabled": true, "tracked": 0}},
		"/api/v1/admin/dashboard/ws-ingress-runtime":       mainObject{"budget_total_bytes": 10000, "budget_used_bytes": 0, "enabled": true, "retry_metrics": mainObject{"retry_attempts_total": 0}},
		"/api/v1/admin/accounts":                           mainObject{"items": []any{mainObject{"id": 637, "schedulable": true}}, "total": 1, "avoidance_snapshot": mainObject{"scope": "instance", "reason": "not_authorized", "available": false}},
		"/api/v1/admin/channel-monitor-v2/matrix":          mainObject{"group_by": "platform_group_model", "coverage": mainObject{"coverage_complete": false, "data_through": "2026-12-21T23:00:00Z"}, "items": []any{mainObject{"group_id": 61, "model": "fixture-model", "metrics": mainObject{"success_requests": 10, "error_requests": 1, "upstream_attempt_count": 4, "ttft": mainObject{"p95_ms": 100, "sample_count": 10}}}}},
	}
	mainEnable(t, mux, `{"workspaceId":"fixture-workspace","mainReadEnabled":true,"allowedIp":"192.0.2.10"}`)
	w := request(mux, "POST", "/api/ai/main-query", `{"queries":[
	{"id":"auth","type":"ops","view":"authCacheHealth"},
	{"id":"ws","type":"ops","view":"wsRuntime"},
	{"id":"account","type":"catalog","view":"accounts","filters":{"include_window_stats":true,"sort_by":"today_user_cost","include_avoidance":true}},
	{"id":"matrix","type":"ops","view":"passiveMonitorMatrix","filters":{"group_ids":[61,61],"models":["fixture-model"],"range":"24h","group_by":"platform_group_model"}},
	{"id":"send","type":"tasks","view":"list","filters":{"send_state":"pending"}}
	]}`, fixtureIP, false)
	if w.Code != 200 || len(f.calls) != 5 {
		t.Fatalf("ops source requests %d %d", w.Code, len(f.calls))
	}
	var response struct {
		Results []mainQueryResult `json:"results"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil || len(response.Results) != 5 {
		t.Fatal("ops response", err)
	}
	if response.Results[2].Status != "partial" || len(response.Results[2].Missing) < 2 || response.Results[3].Status != "partial" || response.Results[4].Status != "ok" {
		t.Fatal("source condition reported as successful")
	}
	for _, want := range []string{`"pending":0`, `"budget_used_bytes":0`, `"retry_attempts_total":0`, `"upstream_attempt_count":4`, `"p95_ms":100`} {
		if !strings.Contains(w.Body.String(), want) {
			t.Errorf("missing %s", want)
		}
	}
	for _, call := range f.calls {
		if strings.HasSuffix(call.path, "/video-tasks") && call.query.Get("send_state") != "pending" {
			t.Fatal("video pending selector lost")
		}
		if strings.HasSuffix(call.path, "/matrix") && (call.query.Get("group_id") != "61" || call.query.Get("model") != "fixture-model" || call.query.Get("group_by") != "platform_group_model") {
			t.Fatal("native matrix filter lost")
		}
	}
}

func mainFixtureService() (*Service, *memoryStore, *mainFixture, *http.ServeMux) {
	s, store, _, mux := setupFixture()
	f := &mainFixture{priceFixture: &priceFixture{}}
	s.upstreamRead = &upstreamReadService{sessions: f, platform: f, sites: f, bindings: f, slots: upstream.NewAIReadSlots(), inflight: map[readAdmission]bool{}}
	return s, store, f, mux
}

func mainEnable(t *testing.T, mux *http.ServeMux, body string) {
	t.Helper()
	w := request(mux, "PUT", "/api/settings/ai-call", body, fixtureIP, true)
	if w.Code != 200 {
		t.Fatalf("settings status %d %s", w.Code, w.Body)
	}
}

func TestAIMainQueryIndependentPermissionAndAccountGroupIntersection(t *testing.T) {
	_, _, f, mux := mainFixtureService()
	body := `{"queries":[{"id":"stats","type":"usage","view":"stats","filters":{"account_id":637,"group_id":61,"start_date":"2026-12-21","end_date":"2026-12-21","timezone":"Asia/Singapore"}},{"id":"models","type":"usage","view":"models","filters":{"account_id":637,"group_id":61,"user_id":123,"start_date":"2026-12-21","end_date":"2026-12-21","timezone":"Asia/Singapore"}},{"id":"users","type":"usage","view":"users","filters":{"account_id":637,"group_id":61,"start_date":"2026-12-21","end_date":"2026-12-21","timezone":"Asia/Singapore"}}]}`
	mainEnable(t, mux, `{"workspaceId":"fixture-workspace","upstreamReadEnabled":true,"allowedIp":"192.0.2.10"}`)
	if w := request(mux, "POST", "/api/ai/main-query", body, fixtureIP, false); w.Code != 403 || len(f.calls) != 0 {
		t.Fatalf("upstream permission expanded: %d %d", w.Code, len(f.calls))
	}
	mainEnable(t, mux, `{"workspaceId":"fixture-workspace","mainReadEnabled":true,"allowedIp":"192.0.2.10"}`)
	if w := request(mux, "POST", "/api/ai/main-query", body, wrongIP, false); w.Code != 403 {
		t.Fatal(w.Code)
	}
	w := request(mux, "POST", "/api/ai/main-query", body, fixtureIP, false)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "8.91074214") || !strings.Contains(w.Body.String(), "19.80164920") || strings.Contains(w.Body.String(), "synthetic-real-key") {
		t.Fatalf("query %d %s", w.Code, w.Body)
	}
	if len(f.calls) != 3 {
		t.Fatalf("unexpected source fanout: %d", len(f.calls))
	}
	for _, call := range f.calls {
		if call.query.Get("account_id") != "637" || call.query.Get("group_id") != "61" {
			t.Fatalf("lost account/group intersection: %s", call.path)
		}
		if strings.HasSuffix(call.path, "/models") && call.query.Get("user_id") != "123" {
			t.Fatal("lost selected user")
		}
	}
	if w := request(mux, "GET", "/api/ai/workspaces?feature=main-read", "", fixtureIP, false); w.Code != 200 {
		t.Fatal(w.Code)
	}
}

func TestAIMainQueryDetailsRequireConfirmedSourceAndNeverExposeCredentials(t *testing.T) {
	_, _, f, mux := mainFixtureService()
	mainEnable(t, mux, `{"workspaceId":"fixture-workspace","mainReadEnabled":true,"allowedIp":"192.0.2.10"}`)
	body := `{"queries":[{"id":"details","type":"usage","view":"details","filters":{"request_id":"fixture-request"}},{"id":"keys","type":"users","view":"keys","filters":{"user_id":123}}]}`
	w := request(mux, "POST", "/api/ai/main-query", body, fixtureIP, false)
	if w.Code != 200 || len(f.calls) != 0 || !strings.Contains(w.Body.String(), "unavailable") {
		t.Fatalf("unconfirmed details %d %s", w.Code, w.Body)
	}
	mainEnable(t, mux, `{"workspaceId":"fixture-workspace","mainReadDetailsEnabled":true,"allowedIp":"192.0.2.10"}`)
	w = request(mux, "POST", "/api/ai/main-query", body, fixtureIP, false)
	if w.Code != 200 || len(f.calls) != 2 || !strings.Contains(w.Body.String(), "9007199254740993") || !strings.Contains(w.Body.String(), "customer-key") || !strings.Contains(w.Body.String(), `"masked_key":"synt********-key"`) {
		t.Fatalf("missing safe detail %d %s", w.Code, w.Body)
	}
	for _, forbidden := range []string{"synthetic-real-key", "synthetic-private-text", "synthetic-private-session", "synthetic-private-body"} {
		if strings.Contains(w.Body.String(), forbidden) {
			t.Fatal("sensitive response field leaked")
		}
	}
	f.origin = "https://another.example.test"
	w = request(mux, "POST", "/api/ai/main-query", body, fixtureIP, false)
	if w.Code != 200 || len(f.calls) != 2 || !strings.Contains(w.Body.String(), "unavailable") {
		t.Fatalf("confirmation followed new origin %d", w.Code)
	}
}

func TestAIMainQueryRejectsUnsupportedAndDoesNotBroadenFilter(t *testing.T) {
	_, _, f, mux := mainFixtureService()
	mainEnable(t, mux, `{"workspaceId":"fixture-workspace","mainReadEnabled":true,"allowedIp":"192.0.2.10"}`)
	body := `{"queries":[{"id":"unknown","type":"usage","view":"stats","filters":{"account_id":637,"url":"https://outside.example.test"}},{"id":"seconds","type":"usage","view":"stats","filters":{"start_time":"2026-12-21T13:51:48+08:00","end_time":"2026-12-21T14:21:48+08:00"}},{"id":"search","type":"users","view":"identity","filters":{"q":"fixture@example.test"}}]}`
	w := request(mux, "POST", "/api/ai/main-query", body, fixtureIP, false)
	if w.Code != 200 || len(f.calls) != 1 || f.calls[0].path != "/api/v1/admin/usage/search-users" || !strings.Contains(w.Body.String(), "fixture@example.test") || strings.Contains(w.Body.String(), "synthetic-real-key") {
		t.Fatalf("query %d %s", w.Code, w.Body)
	}
}

func TestAIMainQueryTimelineUsesConfirmedErrorAndServerFilters(t *testing.T) {
	_, _, f, mux := mainFixtureService()
	mainEnable(t, mux, `{"workspaceId":"fixture-workspace","mainReadEnabled":true,"allowedIp":"192.0.2.10"}`)
	w := request(mux, "POST", "/api/ai/main-query", `{"queries":[{"id":"timeline","type":"logs","view":"timeline","filters":{"request_id":"fixture-request","page_size":50}}]}`, fixtureIP, false)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"timeline"`) || len(f.calls) != 4 {
		t.Fatalf("request timeline %d %s", w.Code, w.Body)
	}
	for _, call := range f.calls {
		if strings.Contains(call.path, "43") {
			t.Fatal("unrelated error queried")
		}
		if strings.HasSuffix(call.path, "/requests") || strings.HasSuffix(call.path, "/system-logs") {
			if call.query.Get("request_id") != "fixture-request" {
				t.Fatal("missing source correlation filter")
			}
		}
	}
	if strings.Contains(w.Body.String(), "synthetic-private-body") || strings.Contains(w.Body.String(), "synthetic-real-key") {
		t.Fatal("raw log leaked")
	}
}

func TestAIMainQueryRollingStatsAndMissingFields(t *testing.T) {
	_, _, f, mux := mainFixtureService()
	mainEnable(t, mux, `{"workspaceId":"fixture-workspace","mainReadEnabled":true,"allowedIp":"192.0.2.10"}`)
	w := request(mux, "POST", "/api/ai/main-query", `{"queries":[{"id":"rolling","type":"usage","view":"stats","filters":{"account_id":637,"group_id":61,"rolling_hours":6}}]}`, fixtureIP, false)
	if w.Code != 200 || len(f.calls) != 2 || !strings.Contains(w.Body.String(), `"total_actual_cost":17.82148428`) || !strings.Contains(w.Body.String(), `"cache_denominator":2000`) || !strings.Contains(w.Body.String(), `"cache_hit_rate":75.00000000`) || !strings.Contains(w.Body.String(), `"status":"partial"`) {
		t.Fatalf("rolling %d %s", w.Code, w.Body)
	}
	if f.calls[0].query.Get("end_time") != f.calls[1].query.Get("start_time") {
		t.Fatal("rolling intervals overlap or have gaps")
	}
	if _, err := projectMainRead(mainReadCall{Projection: "usageStats"}, map[string]any{"code": json.Number("0"), "data": map[string]any{}}); err == nil {
		t.Fatal("missing stats reported as success")
	}
}

func TestAIMainQueryEightTypesAndBatchDeduplication(t *testing.T) {
	_, _, f, mux := mainFixtureService()
	mainEnable(t, mux, `{"workspaceId":"fixture-workspace","mainReadEnabled":true,"allowedIp":"192.0.2.10"}`)
	w := request(mux, "POST", "/api/ai/main-query", `{"queries":[
		{"id":"summary","type":"summary","view":"overview","filters":{"group_id":61}},
		{"id":"errors","type":"errors","view":"records","filters":{"group_id":61,"status_codes":[429],"page":2,"page_size":50}},
		{"id":"usage","type":"usage","view":"todayBatch","filters":{"user_ids":[123]}},
		{"id":"user","type":"users","view":"identity","filters":{"q":"fixture@example.test"}},
		{"id":"catalog","type":"catalog","view":"groups","filters":{"group_id":61}},
		{"id":"task","type":"tasks","view":"list","filters":{"group_id":61}},
		{"id":"log","type":"logs","view":"system","filters":{"q":"failure","page":2}},
		{"id":"billing","type":"billing","view":"video","filters":{"group_id":61}}
	]}`, fixtureIP, false)
	if w.Code != 200 || len(f.calls) != 7 {
		t.Fatalf("query %d calls %d %s", w.Code, len(f.calls), w.Body)
	}
	for _, want := range []string{`"success_count":1605`, `"total_records":5`, `"today_actual_cost":1.5`, `fixture@example.test`, `"rate_multiplier":0.45`, `"refunded_amount":"1.00000000"`, `"level":"warn"`} {
		if !strings.Contains(w.Body.String(), want) {
			t.Fatalf("missing %s: %s", want, w.Body)
		}
	}
	for _, unwanted := range []string{"synthetic-private-body", "synthetic-real-key"} {
		if strings.Contains(w.Body.String(), unwanted) {
			t.Fatal("unsafe data returned")
		}
	}
	for _, call := range f.calls {
		if strings.HasSuffix(call.path, "/ops/error-records") && (call.query.Get("page") != "2" || call.query.Get("status_codes") != "429") {
			t.Fatal("pagination or code filter lost")
		}
	}
}

func TestAIMainQuerySourceWindowAndRecoveryCoverage(t *testing.T) {
	_, _, _, mux := mainFixtureService()
	mainEnable(t, mux, `{"workspaceId":"fixture-workspace","mainReadEnabled":true,"allowedIp":"192.0.2.10"}`)
	w := request(mux, "POST", "/api/ai/main-query", `{"queries":[{"id":"overview","type":"summary","view":"overview"},{"id":"models","type":"usage","view":"models","filters":{"account_id":637,"group_id":61,"start_date":"2026-11-01","end_date":"2026-11-01","timezone":"America/New_York"}},{"id":"errors","type":"errors","view":"records","filters":{"group_id":61}}]}`, fixtureIP, false)
	if w.Code != 200 {
		t.Fatal(w.Code)
	}
	var response struct {
		Results []mainQueryResult `json:"results"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil || len(response.Results) != 3 {
		t.Fatal("invalid response", err)
	}
	if response.Results[0].Sources[1].Window["kind"] != "source_today_and_lifetime" {
		t.Fatal("missing today/total scope")
	}
	if item := response.Results[1]; item.Status != "partial" || item.Sources[0].Window["effective_end_time"] != "2026-11-01T23:00:00-05:00" {
		t.Fatal("incorrect DST end window", item)
	}
	if item := response.Results[2]; item.Status != "partial" || mainGet(item.Data[0].Value, "recovery_error") != "timeout" {
		t.Fatal("lost source recovery error", item)
	}
}

func TestAIMainQueryCatalogueCandidatesAndDuplicateReads(t *testing.T) {
	group := map[string]any{"status": "active", "model_allowlist": map[string]any{"enabled": true, "models": []any{"gemini-2.5-pro"}}}
	if allowed, known := configuredGroupModelAllowed(group, "models/gemini-2.5-pro"); allowed || known {
		t.Fatal("source-native alias incorrectly denied")
	}
	if allowed, known := configuredGroupModelAllowed(group, "gemini-2.5-pro"); !allowed || !known {
		t.Fatal("direct match lost")
	}
	_, _, f, mux := mainFixtureService()
	f.priceFixture = newPriceFixture(upstream.PlatformSub2API)
	schedulable := true
	f.accounts = []upstream.AdminGroupAccountInfo{
		{ID: "1", Name: "first", GroupIDs: []string{"61"}, Status: "active", Schedulable: &schedulable, ModelMappingKnown: true, ModelMapping: map[string]string{"fixture-model": "actual-first"}},
		{ID: "2", Name: "second", GroupIDs: []string{"61"}, Status: "active", Schedulable: &schedulable, ModelMappingKnown: true, ModelMapping: map[string]string{"other-model": "actual-second"}},
	}
	mainEnable(t, mux, `{"workspaceId":"fixture-workspace","mainReadEnabled":true,"allowedIp":"192.0.2.10"}`)
	w := request(mux, "POST", "/api/ai/main-query", `{"queries":[{"id":"target1","type":"catalog","view":"targets","filters":{"group_id":61,"model":"fixture-model"}},{"id":"target2","type":"catalog","view":"targets","filters":{"group_id":61,"model":"other-model"}},{"id":"supply1","type":"catalog","view":"supply","filters":{"group_id":61,"model":"fixture-model"}},{"id":"supply2","type":"catalog","view":"supply","filters":{"group_id":61,"model":"other-model"}}]}`, fixtureIP, false)
	if w.Code != 200 || f.rosterReads != 1 || f.groupReads != 1 || len(f.calls) != 1 {
		t.Fatalf("duplicate directory read %d roster %d groups %d source %d", w.Code, f.rosterReads, f.groupReads, len(f.calls))
	}
	if strings.Count(w.Body.String(), `"accountCount":2`) != 2 || strings.Count(w.Body.String(), `"configuredCandidates":1`) != 2 ||
		!strings.Contains(w.Body.String(), `"mappedModel":"actual-first"`) || !strings.Contains(w.Body.String(), `"mappedModel":"actual-second"`) ||
		!strings.Contains(w.Body.String(), `"upstreamModel":"actual-first"`) || !strings.Contains(w.Body.String(), `"upstreamModel":"actual-second"`) {
		t.Fatalf("missing supply result %s", w.Body)
	}
}

func TestAIMainCatalogLargeRosterDoesNotAccumulateBatchMemory(t *testing.T) {
	s, _, f, _ := mainFixtureService()
	schedulable := true
	f.accounts = []upstream.AdminGroupAccountInfo{{ID: "1", Name: "fixture", GroupIDs: []string{"61"}, Status: "active", Schedulable: &schedulable, ModelMappingKnown: true, ModelMapping: map[string]string{"other-model": strings.Repeat("x", 9<<20)}}}
	session, ok, err := f.StoredSession(t.Context(), fixtureOwner.UserID, fixtureOwner.WorkspaceID)
	if err != nil || !ok {
		t.Fatal("fixture session unavailable")
	}
	batch := &mainQueryBatch{service: s, owner: fixtureOwner, session: session, allowed: func(context.Context, bool) bool { return true }, platform: f, cached: make(map[string]*mainQueryCached)}
	group := map[string]any{"status": "active", "model_allowlist": map[string]any{"enabled": false}}
	for i := 0; i < 2; i++ {
		value, err := batch.supply(t.Context(), "61", []string{"fixture-model"}, group)
		if err != nil {
			t.Fatal(err)
		}
		result := value.(map[string]any)["models"].([]map[string]any)[0]
		if result["configuredCandidates"] != 0 {
			t.Fatal("large unrelated mapping changed the configured candidate count")
		}
	}
	if f.rosterReads != 2 || batch.cached["catalog-group-roster:61"] != nil {
		t.Fatalf("over-budget roster was retained, source calls=%d", f.rosterReads)
	}
	// Two individually affordable groups must share the total budget.
	f.groupRosters = map[string][]upstream.AdminGroupAccountInfo{}
	for _, id := range []string{"61", "62"} {
		f.groupRosters[id] = []upstream.AdminGroupAccountInfo{{ID: id, ModelMapping: map[string]string{"other-model": strings.Repeat(id, 5<<19)}}}
	}
	for _, id := range []string{"61", "62", "61", "62"} {
		roster, err := batch.catalogRoster(t.Context(), id)
		if err != nil || len(roster) != 1 || roster[0].ID != id {
			t.Fatal("cache budget altered the roster")
		}
	}
	if f.rosterReads != 5 || batch.cached["catalog-group-roster:61"] == nil || batch.cached["catalog-group-roster:62"] != nil {
		t.Fatalf("combined roster budget not enforced, source calls=%d", f.rosterReads)
	}
}

func TestAIMainReviewNativeContracts(t *testing.T) {
	_, _, f, mux := mainFixtureService()
	f.responses = map[string]any{
		"/api/v1/admin/channel-monitor-v2/matrix":     mainObject{"group_by": "platform_group_model", "items": []any{mainObject{"platform": "openai", "model": "fixture-model", "future_item_field": 12, "metrics": mainObject{"request_count": 1, "ttft": mainObject{"sample_count": 1, "future_latency_field": 17}}}}},
		"/api/v1/admin/users/1/balance-history":       mainObject{"items": []any{mainObject{"id": 1, "type": "subscription", "validity_days": 30, "code": "synthetic-private-text"}}, "total": 1},
		"/api/v1/admin/accounts/1/whitelist-test-run": mainObject{"plan": nil, "result": nil, "applicable": false, "supports_draft_models": true},
		"/api/v1/admin/accounts":                      mainObject{"items": []any{}, "total": 0},
		"/api/v1/admin/ops/errors/42":                 mainObject{"id": 42, "upstream_errors": `[{"kind":"retry"},{"kind":"stream_error"},{"kind":"first_output_timeout"},{"kind":"retry_exhausted_failover"}]`},
		"/api/v1/admin/video-tasks":                   mainObject{"items": []any{mainObject{"task_id": "video_0123456789abcdef0123456789abcdef", "billing_check": mainObject{"settlement": mainObject{"net_cost": "0.00000000", "micro": mainObject{"net_cost": "+", "actual_profit": "-", "secret": "synthetic-private-text"}}}}}, "total": 1},
		"/api/v1/admin/prompt-audit/runtime":          mainObject{"process_status": "running", "guard_metrics": mainObject{"total": 4, "latency_p95_ms": 87, "future_metric": 42}, "endpoints": mainObject{"endpoint-1": mainObject{"ok": true, "latency_ms": 12, "token_applied": true}}, "future_field": "synthetic-private-text"},
	}
	mainEnable(t, mux, `{"workspaceId":"fixture-workspace","mainReadEnabled":true,"mainReadDetailsEnabled":true,"allowedIp":"192.0.2.10"}`)
	w := request(mux, "POST", "/api/ai/main-query", `{"queries":[
 {"id":"search","type":"users","view":"keys","filters":{"q":"sk-synthetic-canary"}},
 {"id":"masked","type":"users","view":"list","filters":{"search":"abcd****wxyz"}},
 {"id":"rates","type":"catalog","view":"accountBillingRates","filters":{"account_ids":[1,2],"page_size":1,"page":2}},
 {"id":"group","type":"catalog","view":"accounts","filters":{"group":"ungrouped"}},
 {"id":"attempt","type":"errors","view":"detail","filters":{"error_id":42}},
 {"id":"video","type":"tasks","view":"detail","filters":{"task_id":"video_0123456789abcdef0123456789abcdef"}},
 {"id":"runtime","type":"ops","view":"promptAuditRuntime"},
 {"id":"whitelist","type":"catalog","view":"whitelistRun","filters":{"account_id":1}},
 {"id":"basic","type":"users","view":"list","filters":{"search":"Basic Zml4dHVyZTpwYXNz"}},
 {"id":"monitor","type":"ops","view":"passiveMonitorMatrix","filters":{"range":"24h","group_by":"platform_group_model"}},
 {"id":"balance","type":"users","view":"balanceHistory","filters":{"user_id":1}}
 ]}`, fixtureIP, false)
	if w.Code != 200 {
		t.Fatal("review contract batch failed", w.Code)
	}
	var response struct {
		Results []mainQueryResult `json:"results"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil || len(response.Results) != 11 {
		t.Fatal("review results", err)
	}
	for _, index := range []int{0, 1, 2, 8} {
		if response.Results[index].Status != "invalid" {
			t.Errorf("invalid selector %s accepted", response.Results[index].ID)
		}
	}
	if len(f.calls) != 7 {
		t.Errorf("source read count %d, want 7", len(f.calls))
	}
	for _, call := range f.calls {
		if strings.HasSuffix(call.path, "/accounts") && call.query.Get("group") != "ungrouped" {
			t.Error("ungrouped scope lost")
		}
	}
	for _, want := range []string{`"kind":"retry"`, `"kind":"stream_error"`, `"kind":"first_output_timeout"`, `"kind":"retry_exhausted_failover"`, `"net_cost":"+"`, `"actual_profit":"-"`, `"latency_p95_ms":87`, `"latency_ms":12`, `"future_metric"`, `"future_field"`, `"supports_draft_models":true`, `"future_item_field"`, `"future_latency_field"`, `"validity_days":30`} {
		if !strings.Contains(w.Body.String(), want) {
			t.Errorf("missing review evidence %s", want)
		}
	}
	for _, unsafe := range []string{"sk-synthetic-canary", "abcd****wxyz", "synthetic-private-text", "token_applied", "Zml4dHVyZTpwYXNz"} {
		if strings.Contains(w.Body.String(), unsafe) {
			t.Errorf("unsafe review response %s", unsafe)
		}
	}
	if response.Results[6].Status != "partial" {
		t.Error("new structured fields were not flagged")
	}
}

func TestAIMainFinalRequestSuccessRate(t *testing.T) {
	_, _, f, mux := mainFixtureService()
	f.requestCounts = map[string]any{"success": json.Number("17"), "error": json.Number("0")}
	mainEnable(t, mux, `{"workspaceId":"fixture-workspace","mainReadEnabled":true,"allowedIp":"192.0.2.10"}`)
	filters := `{"account_id":582,"group_id":16,"model":"fixture-model","start_time":"2026-12-22T10:02:00+08:00","end_time":"2026-12-22T11:02:00+08:00"}`
	body := `{"queries":[{"id":"one","type":"usage","view":"successRate","filters":` + filters + `},{"id":"same","type":"usage","view":"successRate","filters":` + filters + `}]}`
	w := request(mux, "POST", "/api/ai/main-query", body, fixtureIP, false)
	var response struct {
		Results []mainQueryResult `json:"results"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil || len(response.Results) != 2 {
		t.Fatal("success rate result", err)
	}
	if w.Code != 200 || len(f.calls) != 2 {
		t.Errorf("expected two source count calls, got %d", len(f.calls))
	}
	for _, r := range response.Results {
		if r.Status != "ok" || mainGet(r.Aggregate, "success_count") != float64(17) || mainGet(r.Aggregate, "failure_count") != float64(0) || mainGet(r.Aggregate, "success_rate") != float64(100) {
			t.Errorf("unexpected final request result: %s", r.Status)
		}
	}
	for _, call := range f.calls {
		if !strings.HasSuffix(call.path, "/ops/requests") || call.query.Get("account_id") != "582" || call.query.Get("group_id") != "16" || call.query.Get("model") != "fixture-model" || call.query.Get("page_size") != "1" || call.query.Get("start_time") != "2026-12-22T10:02:00+08:00" {
			t.Error("source filters lost")
		}
	}
	for _, fixture := range []struct {
		counts map[string]any
		status string
	}{{map[string]any{"success": json.Number("0"), "error": json.Number("0")}, "ok"}, {map[string]any{"success": json.Number("17"), "error": nil}, "partial"}} {
		f.requestCounts = fixture.counts
		response.Results = nil
		w = request(mux, "POST", "/api/ai/main-query", `{"queries":[{"id":"rate","type":"usage","view":"successRate","filters":`+filters+`}]}`, fixtureIP, false)
		if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil || len(response.Results) != 1 {
			t.Fatal("null rate result", err)
		}
		if response.Results[0].Status != fixture.status || response.Results[0].Aggregate == nil || mainGet(response.Results[0].Aggregate, "success_rate") != nil {
			t.Errorf("unknown or empty rate incorrectly represented: %s", response.Results[0].Status)
		}
	}
}

func TestAIMainGroupRoutingOrderNullAndOrder(t *testing.T) {
	_, _, f, mux := mainFixtureService()
	f.responses = map[string]any{"/api/v1/admin/groups": mainObject{"items": []any{mainObject{"id": 1, "model_routing_order": nil, "image_price_8k": nil}, mainObject{"id": 2, "model_routing_order": []any{}, "image_price_8k": json.Number("0")}, mainObject{"id": 3, "model_routing_order": []any{"gpt-*", "gemini-*"}, "image_price_8k": json.Number("0.12345678")}}, "total": 3}}
	mainEnable(t, mux, `{"workspaceId":"fixture-workspace","mainReadEnabled":true,"allowedIp":"192.0.2.10"}`)
	w := request(mux, "POST", "/api/ai/main-query", `{"queries":[{"id":"groups","type":"catalog","view":"groups"}]}`, fixtureIP, false)
	for _, want := range []string{`"model_routing_order":null`, `"model_routing_order":[]`, `"model_routing_order":["gpt-*","gemini-*"]`} {
		if w.Code != 200 || !strings.Contains(w.Body.String(), want) {
			t.Errorf("group projection evidence missing %s", want)
		}
	}
	var response struct {
		Results []mainQueryResult `json:"results"`
	}
	decoder := json.NewDecoder(strings.NewReader(w.Body.String()))
	decoder.UseNumber()
	if err := decoder.Decode(&response); err != nil || len(response.Results) != 1 || len(response.Results[0].Data) != 1 {
		t.Fatal("group response", err)
	}
	items, ok := mainGet(response.Results[0].Data[0].Value, "items").([]any)
	if !ok || len(items) != 3 {
		t.Fatal("group list shape")
	}
	expected := map[json.Number]any{"1": nil, "2": json.Number("0"), "3": json.Number("0.12345678")}
	for _, item := range items {
		row, ok := item.(mainObject)
		if !ok {
			t.Fatal("group row shape")
		}
		id, ok := row["id"].(json.Number)
		want, known := expected[id]
		price, present := row["image_price_8k"]
		if !ok || !known || !present || price != want {
			t.Fatalf("group %s unexpected 8K price", id)
		}
		delete(expected, id)
	}
	if len(expected) != 0 {
		t.Fatal("expected 8K price rows missing")
	}
	if strings.Contains(w.Body.String(), "unclassified_fields") {
		t.Fatal("known group fields misclassified")
	}
}

func TestAIMainFullAdministratorReadContract(t *testing.T) {
	_, _, f, mux := mainFixtureService()
	f.responses = map[string]any{
		"/api/v1/admin/accounts":                          mainObject{"items": []any{mainObject{"id": 582, "scheduled_test_enabled": true, "saved_whitelist_testable_count": 2, "window_stats": mainObject{"requests": 17, "user_cost": 2.5, "cost": 1.5}, "running_summary": mainObject{"count": 1, "models": []any{mainObject{"model": "fixture-model", "count": 1}}}}}, "total": 1, "stats_window": mainObject{"group_id": 16, "window_start": "2026-12-22T10:02:00+08:00", "window_end": "2026-12-22T11:02:00+08:00"}, "running_available": true, "group_running_count": 1, "avoidance_snapshot": mainObject{"scope": "instance", "available": true, "by_account": mainObject{"582": mainObject{"whitelist_count": 1, "total_count": 1, "items": []any{mainObject{"kind": "whitelist_pause", "model": "fixture-paused", "state": "active"}}}}}},
		"/api/v1/admin/usage/cache-hit-rate":              mainObject{"stats": mainObject{"582": mainObject{"requests": 17, "user_cost": 2.5, "cost": 1.5}}, "stats_window": mainObject{"group_id": 16, "window_start": "2026-12-22T10:02:00+08:00", "window_end": "2026-12-22T11:02:00+08:00"}},
		"/api/v1/admin/usage/running":                     mainObject{"items": []any{mainObject{"execution_id": "7", "user_id": 123, "user_name": "fixture-user", "api_key_id": 456, "api_key_name": "fixture-key", "group_id": 16, "account_id": 582, "requested_model": "fixture-model", "api_key": "synthetic-private-body"}}, "total": 1, "page": 1, "page_size": 1, "scope": "instance", "available": true, "summary": mainObject{"running_count": 1, "user_count": 1}},
		"/api/v1/admin/accounts/582/scheduled-test-plans": []any{mainObject{"id": 3, "account_id": 582, "enabled": true}},
		"/api/v1/admin/video-tasks":                       mainObject{"items": []any{}, "total": 0},
	}
	mainEnable(t, mux, `{"workspaceId":"fixture-workspace","mainReadEnabled":true,"allowedIp":"192.0.2.10"}`)
	w := request(mux, "POST", "/api/ai/main-query", `{"queries":[
 {"id":"accounts","type":"catalog","view":"accounts","filters":{"group_id":16,"include_window_stats":true,"include_running":true,"include_avoidance":true,"sort_by":"today_user_cost","page_size":1,"start_time":"2026-12-22T10:02:00+08:00","end_time":"2026-12-22T11:02:00+08:00"}},
 {"id":"window","type":"usage","view":"windowStats","filters":{"dimension":"account","account_ids":[582],"group_id":16,"start_time":"2026-12-22T10:02:00+08:00","end_time":"2026-12-22T11:02:00+08:00"}},
 {"id":"running","type":"ops","view":"running","filters":{"account_id":582,"page_size":1}},
 {"id":"plans","type":"catalog","view":"scheduledTests","filters":{"account_id":582}},
 {"id":"pending","type":"tasks","view":"list","filters":{"send_state":"pending","page_size":1}},
 {"id":"invalid","type":"tasks","view":"list","filters":{"send_state":"invalid"}}
 ]}`, fixtureIP, false)
	var response struct {
		Results []mainQueryResult `json:"results"`
	}
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &response) != nil || len(response.Results) != 6 || len(f.calls) != 5 {
		t.Fatal("full-admin response shape or source count")
	}
	for i := 0; i < 5; i++ {
		if response.Results[i].Status != "ok" {
			t.Errorf("source %d: %s %v", i, response.Results[i].Status, response.Results[i].Missing)
		}
	}
	if response.Results[5].Status != "invalid" {
		t.Error("invalid send_state was accepted")
	}
	for _, want := range []string{`"user_cost":2.5`, `"cost":1.5`, `"running_available":true`, `"group_running_count":1`, `"api_key_id":456`, `"api_key_name":"fixture-key"`, `"saved_whitelist_testable_count":2`, `"scheduled_test_enabled":true`, `"model":"fixture-paused"`, `"total":0`} {
		if !strings.Contains(w.Body.String(), want) {
			t.Errorf("missing evidence %s", want)
		}
	}
	if strings.Contains(w.Body.String(), "synthetic-private-body") {
		t.Fatal("running secret returned")
	}
	for _, call := range f.calls {
		switch call.path {
		case "/api/v1/admin/accounts":
			if call.query.Get("include_window_stats") != "1" || call.query.Get("include_running") != "1" || call.query.Get("include_avoidance") != "1" || call.query.Get("sort_by") != "today_user_cost" {
				t.Error("account source flags lost")
			}
		case "/api/v1/admin/usage/cache-hit-rate":
			if call.query.Get("include_window_stats") != "1" || call.query.Get("account_ids") != "582" {
				t.Error("window filter lost")
			}
		case "/api/v1/admin/video-tasks":
			if call.query.Get("send_state") != "pending" {
				t.Error("send state lost")
			}
		}
	}
}

func TestAIMainFinalRequestSuccessRateSharedWindow(t *testing.T) {
	_, _, f, mux := mainFixtureService()
	f.requestCounts = map[string]any{"success": json.Number("17"), "error": json.Number("1")}
	mainEnable(t, mux, `{"workspaceId":"fixture-workspace","mainReadEnabled":true,"allowedIp":"192.0.2.10"}`)
	w := request(mux, "POST", "/api/ai/main-query", `{"queries":[{"id":"r1","type":"usage","view":"successRate","filters":{"account_id":1,"time_range":"1h"}},{"id":"r2","type":"usage","view":"successRate","filters":{"account_id":1,"time_range":"1h"}}]}`, fixtureIP, false)
	if w.Code != 200 || len(f.calls) != 2 {
		t.Fatal("relative window was not deduplicated")
	}
	if f.calls[0].query.Get("start_time") != f.calls[1].query.Get("start_time") || f.calls[0].query.Get("end_time") != f.calls[1].query.Get("end_time") || f.calls[0].query.Has("time_range") {
		t.Fatal("relative requests have different exact source intervals")
	}
	loc, _ := time.LoadLocation("Asia/Singapore")
	now := time.Now().In(loc)
	today := now.Format(time.DateOnly)
	item := mainQueryItem{Type: "usage", View: "successRate", Filters: map[string]json.RawMessage{"account_id": json.RawMessage("1"), "start_date": json.RawMessage(strconv.Quote(today)), "end_date": json.RawMessage(strconv.Quote(today)), "timezone": json.RawMessage(`"Asia/Singapore"`)}}
	plan, err := planMainQuery(item, now)
	if err != nil || len(plan.Calls) != 2 {
		t.Fatal("calendar plan", err)
	}
	for _, call := range plan.Calls {
		if call.Query.Get("end_time") != now.Format(time.RFC3339Nano) || call.Query.Has("start_date") || call.Query.Has("timezone") {
			t.Fatal("calendar source end not clipped as of query time")
		}
	}
}
