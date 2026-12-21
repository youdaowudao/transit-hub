package ai_call

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"

	"transithub/backend/internal/modules/chanshui"
	"transithub/backend/internal/modules/upstream"
)

type mainFixtureCall struct {
	path  string
	query url.Values
	ids   []int64
}
type mainFixture struct {
	*priceFixture
	mu           sync.Mutex
	calls        []mainFixtureCall
	origin       string
	rosterReads  int
	groupReads   int
	groupRosters map[string][]upstream.AdminGroupAccountInfo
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
		data = map[string]any{"items": []any{map[string]any{"id": json.Number("9007199254740993"), "user_id": json.Number("123"), "api_key_id": json.Number("456"), "account_id": json.Number("637"), "request_id": "main-fixture-request", "upstream_request_id": "fixture-request", "model": "fixture-model", "actual_cost": json.Number("2.34"), "api_key": map[string]any{"id": json.Number("456"), "name": "customer-key", "key": "synthetic-real-key"}, "user_agent": "synthetic-private-text", "session_id": "synthetic-private-session", "error_body": "synthetic-private-body"}}, "total": json.Number("1"), "page": json.Number("1"), "page_size": json.Number("20")}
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

func mainFixtureService() (*Service, *memoryStore, *mainFixture, *http.ServeMux) {
	s, store, _, mux := setupFixture()
	f := &mainFixture{priceFixture: &priceFixture{}}
	s.upstreamRead = &upstreamReadService{sessions: f, platform: f, sites: f, bindings: f, slots: make(chan struct{}, 4), inflight: map[chanshui.Owner]bool{}}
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
