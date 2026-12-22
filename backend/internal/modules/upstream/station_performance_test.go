package upstream

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func stationFixtureJSON(t *testing.T, raw string) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		t.Fatal(err)
	}
	return out
}
func stationFixtureTarget() StationPerformanceTarget {
	return StationPerformanceTarget{SiteID: "fixture-site", Models: []string{"example-model"}, MonitorMatches: []StationMonitorMatch{{GroupName: "example-group", Model: "example-model"}}, Range: "24h", Views: []string{"groups", "group_models", "overview", "platforms", "platform_models", "models"}}
}
func stationNoSecret(t *testing.T, value any) {
	t.Helper()
	if out, ok := value.(StationPerformance); ok {
		value = stationParts(out)
	}
	raw, err := json.Marshal(value)
	if err != nil || strings.Contains(string(raw), "synthetic-secret") {
		t.Fatal("sensitive or unapproved field escaped projection")
	}
}

func stationFind(t *testing.T, out StationPerformance, matches func(StationPerformance) bool) StationPerformance {
	t.Helper()
	for _, row := range stationParts(out) {
		if matches(row) {
			return row
		}
	}
	t.Fatal("expected station statistics row missing")
	return StationPerformance{}
}

func stationV2Fixture(t *testing.T, r *http.Request) map[string]any {
	t.Helper()
	metric := map[string]any{"success_rate": 0.98}
	row := map[string]any{"group_id": 15, "platform": "openai", "model": "example-model", "metrics": metric}
	switch r.URL.Path {
	case "/api/v1/channel-monitor-v2/snapshot":
		return map[string]any{"data": map[string]any{"metrics": metric, "trend": []any{}}}
	case "/api/v1/channel-monitor-v2/models":
		return map[string]any{"data": map[string]any{"items": []any{row}}}
	default:
		return map[string]any{"data": map[string]any{"group_by": r.URL.Query().Get("group_by"), "items": []any{row}}}
	}
}

func TestAIStationPerformanceNewAPIProjection(t *testing.T) {
	for _, sample := range []struct {
		name, extra string
		window      bool
	}{
		{"new", `,"summary":{},"window_start":1766200000,"window_end":1766286400`, true},
		{"old", "", false},
	} {
		t.Run(sample.name, func(t *testing.T) {
			out := stationPerformanceResult(stationFixtureTarget())
			body := stationFixtureJSON(t, `{"success":true,"data":{"model_name":"example-model","series_schema":"synthetic-secret","groups":[{"group":"wrong","success_rate":100},{"group":"example-group","success_rate":0,"avg_latency_ms":120,"avg_ttft_ms":25,"avg_tps":10.125,"series":[{"ts":1766203600,"success_rate":0,"unknown":"synthetic-secret"},{"ts":1766200000,"avg_tps":2}]}]`+sample.extra+`,"access_token":"synthetic-secret"}}`)
			out.Model = "example-model"
			projectNewAPIStationPerformance(&out, body)
			stationFind(t, out, func(r StationPerformance) bool { return r.GroupName == "wrong" })
			stationNoSecret(t, out)
			out = stationFind(t, out, func(r StationPerformance) bool { return r.GroupName == "example-group" })
			if out.Status != "ok" || !out.SeriesSchemaPresent || out.Metrics["success_rate"].Value == nil || *out.Metrics["success_rate"].Value != 0 ||
				out.Metrics["request_count"].Value != nil || *out.Metrics["avg_tps"].Value != 10.125 {
				t.Fatal("numeric projection mismatch")
			}
			if _, ok := out.Window["actualFrom"]; ok != sample.window {
				t.Fatal("invented window")
			}
			if len(out.Series) != 2 || !out.Series[0].Time.Before(out.Series[1].Time) {
				t.Fatal("series order mismatch")
			}
			stationNoSecret(t, out)
		})
	}
	out := stationPerformanceResult(stationFixtureTarget())
	out.Model = "example-model"
	projectNewAPIStationPerformance(&out, stationFixtureJSON(t, `{"data":{"model_name":"different","groups":[]}}`))
	if out.Status != "shape_changed" {
		t.Fatal("accepted wrong model")
	}
}

func TestAIStationPerformanceSUBV2Projection(t *testing.T) {
	out := stationPerformanceResult(stationFixtureTarget())
	body := stationFixtureJSON(t, `{"data":{"group_by":"platform_group_model","coverage":{"requested_start":"2026-12-19T10:00:00Z","requested_end":"2026-12-20T10:00:00Z","coverage_start":"2026-12-19T10:00:00Z","data_through":"2026-12-20T09:55:00Z","coverage_complete":true,"bucket_seconds":3600},"items":[{"group_id":15,"platform":"anthropic","model":"example-model","metrics":{"success_rate":1}},{"group_id":15,"platform":"openai","model":"example-model","metrics":{"request_count":0,"success_requests":0,"cache_rate":0,"cache_rate_denominator":0,"success_rate":0.98,"error_rate":0.01,"rpm":2.5,"ttft":{"avg_ms":85,"p95_ms":160,"sample_count":0}},"health":{"overall":"healthy","score":92,"unexpected":"synthetic-secret"},"buckets":[{"bucket_start":"2026-12-19T10:00:00Z","metrics":{"cache_rate":0,"cache_rate_denominator":20,"cache_rate_numerator":0}}]}]}}`)
	projectSubV2StationPerformance(&out, body)
	stationFind(t, out, func(r StationPerformance) bool { return r.Platform == "anthropic" })
	out = stationFind(t, out, func(r StationPerformance) bool { return r.Platform == "openai" })
	if out.Status != "ok" || out.Metrics["request_count"].Value != nil || out.Metrics["request_count"].Reported == nil || out.Metrics["cache_rate"].Value != nil {
		t.Fatal("hidden count or undefined denominator treated as actual")
	}
	if out.Metrics["success_rate"].Percentage == nil || *out.Metrics["success_rate"].Percentage != 98 || *out.Metrics["ttft.p95_ms"].Value != 160 || out.Metrics["ttft.sample_count"].Value != nil {
		t.Fatal("rates/latency mismatch")
	}
	if out.Window["actualTo"] == nil {
		t.Fatal("coverage missing")
	}
	cache := out.Series[0].Metrics["cache_rate"]
	if cache.Value != nil || cache.Reported == nil || *cache.Reported != 0 || out.Series[0].Metrics["cache_rate_numerator"].Reported == nil || *out.Series[0].Metrics["cache_rate_numerator"].Reported != 0 || *out.Series[0].Metrics["cache_rate_denominator"].Reported != 20 || out.Series[0].Metrics["cache_rate_denominator"].Value != nil {
		t.Fatal("unverified station-reported 0/20 not preserved correctly")
	}
	projectSubV2Errors(&out, stationFixtureJSON(t, `{"data":{"items":[{"category":"rate_or_capacity","count":0,"rate":0.75,"ignored":true,"details":[{"message":"synthetic-secret"}]},{"category":"synthetic-secret","rate":0.25}]}}`))
	if len(out.ErrorBreakdown) != 1 || out.ErrorBreakdown[0].Count.Value != nil || *out.ErrorBreakdown[0].Rate.Percentage != 75 {
		t.Fatal("error categories mismatch")
	}
	stationNoSecret(t, out)
}

func TestAIStationPerformanceSUBV1Projection(t *testing.T) {
	out := stationPerformanceResult(stationFixtureTarget())
	list := stationFixtureJSON(t, `{"data":{"items":[{"id":99,"group_name":"wrong","primary_model":"example-model"},{"id":5,"group_name":"example-group","primary_model":"example-model","primary_ping_latency_ms":20,"latest_quota":{"hidden":"synthetic-secret"},"timeline":[{"status":"failed","latency_ms":1200,"checked_at":"2026-12-20T10:00:00Z"}]}]}}`)
	out.GroupName, out.Model = "example-group", "example-model"
	id, row := selectSubV1Monitor(list, out.GroupName, out.Model)
	if id != "5" {
		t.Fatal("monitor matching failed")
	}
	detail := stationFixtureJSON(t, `{"data":{"id":5,"group_name":"example-group","models":[{"model":"example-model","latest_status":"degraded","availability_7d":99.5,"availability_15d":99,"availability_30d":0,"avg_latency_7d_ms":1000}]}}`)
	projectSubV1StationPerformance(&out, detail, row, id)
	if out.Status != "ok" || out.Source != "station_probe" || out.LatestStatus != "degraded" || len(out.Series) != 1 || out.Series[0].Status != "failed" || *out.Metrics["availability_30d"].Value != 0 {
		t.Fatal("probe projection mismatch")
	}
	stationNoSecret(t, out)
}

func newStationService(t *testing.T, session *Session, transport func(*http.Request) (int, any)) (*Service, *singaporeFailureRepository) {
	t.Helper()
	site := newTestSite("fixture-site", "fixture-user", "fixture-workspace", 1, session)
	site.Platform = session.Platform
	repo := &singaporeFailureRepository{durable: cloneSite(site)}
	svc := NewService(singaporeCostPlatform(t, time.Now(), transport), repo, nil, newKeySnapshotTestCache(site))
	svc.SetBackgroundTasksDisabled(true)
	t.Cleanup(svc.Close)
	return svc, repo
}

func TestAIStationPerformanceNewAPIStoredUser(t *testing.T) {
	var requests atomic.Int32
	session := &Session{Platform: PlatformNewAPI, AuthMode: AuthModeUserKey, BaseURL: "https://fixture.invalid", UserID: "123", AccessToken: "synthetic-secret"}
	svc, _ := newStationService(t, session, func(r *http.Request) (int, any) {
		requests.Add(1)
		if r.Method != "GET" || r.URL.Host != "fixture.invalid" || r.URL.Path != "/api/perf-metrics" ||
			r.Header.Get("Authorization") != "Bearer synthetic-secret" || r.Header.Get("New-Api-User") != "123" ||
			r.URL.Query().Get("group") != "" || r.URL.Query().Get("model") != "example-model" {
			t.Error("stored user or scoped request missing")
		}
		return 200, stationFixtureJSON(t, `{"success":true,"data":{"model_name":"example-model","groups":[{"group":"example-group","avg_latency_ms":20,"success_rate":99}],"session":"synthetic-secret"}}`)
	})
	allowed := func(context.Context) bool { return true }
	out := svc.ReadAIStationPerformance(t.Context(), "fixture-user", "fixture-workspace", stationFixtureTarget(), allowed, NewAIReadSlots())
	if requests.Load() != 1 || out.Status != "ok" || out.Visibility != "user" || out.HTTPStatus != 200 {
		t.Fatal("authenticated statistics not returned")
	}
	stationNoSecret(t, out)
	denied := svc.ReadAIStationPerformance(t.Context(), "fixture-user", "different-workspace", stationFixtureTarget(), allowed, NewAIReadSlots())
	if requests.Load() != 1 || denied.Status != "not_mapped" {
		t.Fatal("foreign workspace performed a read")
	}
}

func TestAIStationPerformanceSUBRefreshIsSaved(t *testing.T) {
	expired := time.Now().Add(-time.Minute).UnixMilli()
	session := &Session{Platform: PlatformSub2API, AuthMode: AuthModeToken, BaseURL: "https://fixture.invalid", AccessToken: "synthetic-secret-old", RefreshToken: "synthetic-secret-refresh", ExpiresAt: &expired}
	var refreshes, reads atomic.Int32
	var repository *singaporeFailureRepository
	svc, repo := newStationService(t, session, func(r *http.Request) (int, any) {
		if r.URL.Host != "fixture.invalid" {
			t.Error("unexpected origin")
		}
		switch r.URL.Path {
		case "/api/v1/auth/refresh":
			refreshes.Add(1)
			var data map[string]string
			if r.Method != "POST" || json.NewDecoder(r.Body).Decode(&data) != nil || data["refresh_token"] != "synthetic-secret-refresh" {
				t.Error("existing refresh not used")
			}
			return 200, map[string]any{"data": map[string]any{"access_token": "synthetic-secret-new", "refresh_token": "synthetic-secret-next", "expires_in": 3600}}
		case "/api/v1/settings/public", "/api/v1/channel-monitor-v2/matrix", "/api/v1/channel-monitor-v2/snapshot", "/api/v1/channel-monitor-v2/models":
			reads.Add(1)
			if r.Method != "GET" || r.Header.Get("Authorization") != "Bearer synthetic-secret-new" {
				t.Error("statistics did not use renewed session")
			}
			if staleDurable(repository).Session.RefreshToken != "synthetic-secret-next" {
				t.Error("new session was not saved before querying")
			}
			if r.URL.Path == "/api/v1/settings/public" {
				return 200, map[string]any{"data": map[string]any{"channel_monitor_enabled": true, "channel_monitor_mode": "v2"}}
			}
			return 200, stationV2Fixture(t, r)
		default:
			t.Error("unapproved endpoint")
			return 500, nil
		}
	})
	repository = repo
	allowed := func(context.Context) bool { return true }
	slots := NewAIReadSlots()
	var results [2]StationPerformance
	var wg sync.WaitGroup
	for i := range results {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			results[i] = svc.ReadAIStationPerformance(t.Context(), "fixture-user", "fixture-workspace", stationFixtureTarget(), allowed, slots)
		}(i)
	}
	wg.Wait()
	if refreshes.Load() != 1 || reads.Load() < 2 {
		t.Fatalf("session refreshed %d times, %d statistics reads", refreshes.Load(), reads.Load())
	}
	success := false
	for _, result := range results {
		stationNoSecret(t, result)
		if result.Status == "ok" {
			success = true
		}
	}
	if !success {
		t.Fatal("no successful query after refresh")
	}
}

func TestAIStationPerformanceSUBV1QuotaProjection(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		session := &Session{Platform: PlatformSub2API, AuthMode: AuthModeToken, BaseURL: "https://fixture.invalid", AccessToken: "synthetic-secret"}
		var calls atomic.Int32
		svc, _ := newStationService(t, session, func(r *http.Request) (int, any) {
			calls.Add(1)
			if r.URL.Path == "/api/v1/settings/public" {
				return 200, map[string]any{"data": map[string]any{"channel_monitor_enabled": true, "channel_monitor_mode": "v1", "channel_monitor_show_quota": enabled}}
			}
			if r.URL.Path == "/api/v1/channel-monitors" {
				return 200, stationFixtureJSON(t, `{"data":{"items":[{"id":5,"group_name":"example-group","primary_model":"example-model","primary_status":"ok","availability_7d":99,"latest_quota":{"success":true,"balance":25,"currency":"USD","unknown":"synthetic-secret"}}]}}`)
			}
			t.Fatal("unexpected monitor read")
			return 500, nil
		})
		out := svc.ReadAIStationPerformance(t.Context(), "fixture-user", "fixture-workspace", StationPerformanceTarget{SiteID: "fixture-site", Range: "24h"}, func(context.Context) bool { return true }, NewAIReadSlots())
		row := stationFind(t, out, func(r StationPerformance) bool { return r.MonitorID == "5" })
		_, has := row.Health["quota"]
		if has != enabled || calls.Load() != 2 {
			t.Fatal("quota projection did not follow visibility")
		}
		stationNoSecret(t, out)
	}
}

func TestAIStationPerformanceSafeHTTPContract(t *testing.T) {
	var logs bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&logs)
	defer log.SetOutput(previous)
	var requests atomic.Int32
	platform := singaporeCostPlatform(t, time.Now(), func(r *http.Request) (int, any) {
		requests.Add(1)
		return 200, map[string]any{"success": false, "message": "synthetic-secret-private-error"}
	})
	site := &Site{BaseURL: "https://fixture.invalid", Platform: PlatformSub2API}
	ctx, err := withAIStationRead(t.Context(), site, func(context.Context) bool { return true }, NewAIReadSlots())
	if err != nil {
		t.Fatal(err)
	}
	_, err = platform.AIReadGET(ctx, site, "/api/v1/settings/public", nil, false)
	if err == nil || strings.Contains(err.Error(), "synthetic-secret") || strings.Contains(logs.String(), "synthetic-secret") {
		t.Fatal("upstream free text escaped")
	}
	for _, attempt := range []struct{ endpoint, method string }{
		{"https://another.invalid/api/v1/auth/refresh", "POST"},
		{"https://fixture.invalid/api/v1/keys", "GET"},
		{"https://fixture.invalid/api/v1/channel-monitor-v2/matrix", "POST"},
		{"https://fixture.invalid/api/v1/auth/refresh", "GET"},
	} {
		if _, err = platform.httpClient.requestJSONWithContext(ctx, attempt.endpoint, requestOptions{Method: attempt.method}); err == nil {
			t.Fatal("unapproved request accepted")
		}
	}
	priceScope, err := WithAIRead(t.Context(), site.BaseURL, false, func(context.Context) bool { return true }, NewAIReadSlots())
	if err != nil {
		t.Fatal(err)
	}
	if _, err = platform.httpClient.requestJSONWithContext(priceScope, site.BaseURL+"/api/v1/auth/refresh", requestOptions{Method: "POST", Body: map[string]string{"refresh_token": "synthetic-secret"}}); err == nil {
		t.Fatal("price scope gained refresh authority")
	}
	denied, err := withAIStationRead(t.Context(), site, func(context.Context) bool { return false }, NewAIReadSlots())
	if err != nil {
		t.Fatal(err)
	}
	if _, err = platform.AIReadGET(denied, site, "/api/v1/settings/public", nil, false); err == nil {
		t.Fatal("revoked authorization accepted")
	}
	if requests.Load() != 1 {
		t.Fatal("unapproved request reached transport")
	}
}

func TestAIStationPerformanceNoRedirect(t *testing.T) {
	var calls atomic.Int32
	client := NewHTTPClient(&http.Client{Transport: keyUsageRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls.Add(1)
		return &http.Response{StatusCode: 302, Header: http.Header{"Location": {"https://different.invalid/collect"}}, Body: io.NopCloser(strings.NewReader("synthetic-secret")), Request: r}, nil
	})})
	site := &Site{BaseURL: "https://fixture.invalid", Platform: PlatformSub2API}
	ctx, err := WithAIRead(t.Context(), site.BaseURL, false, func(context.Context) bool { return true }, NewAIReadSlots())
	if err != nil {
		t.Fatal(err)
	}
	scope := ctx.Value(aiReadContextKey{}).(aiReadScope)
	scope.paths = map[string]bool{"/api/v1/auth/refresh": true}
	scope.allowRefresh = true
	ctx = context.WithValue(ctx, aiReadContextKey{}, scope)
	_, err = client.requestJSONWithContext(ctx, site.BaseURL+"/api/v1/auth/refresh", requestOptions{Method: "POST", Body: map[string]string{"refresh_token": "synthetic-secret"}})
	if err == nil || calls.Load() != 1 || strings.Contains(err.Error(), "synthetic-secret") {
		t.Fatal("refresh redirect or raw response escaped")
	}
}

func TestAIStationPerformanceRefreshRejection(t *testing.T) {
	expired := time.Now().Add(-time.Minute).UnixMilli()
	session := &Session{Platform: PlatformSub2API, AuthMode: AuthModeToken, BaseURL: "https://fixture.invalid", AccessToken: "synthetic-secret-old", RefreshToken: "synthetic-secret-refresh", ExpiresAt: &expired}
	var calls atomic.Int32
	svc, repo := newStationService(t, session, func(r *http.Request) (int, any) {
		calls.Add(1)
		if r.URL.Path != "/api/v1/auth/refresh" {
			t.Error("statistics read after rejected refresh")
		}
		return 401, map[string]any{"message": "synthetic-secret-private-error"}
	})
	out := svc.ReadAIStationPerformance(t.Context(), "fixture-user", "fixture-workspace", stationFixtureTarget(), func(context.Context) bool { return true }, NewAIReadSlots())
	current := staleDurable(repo)
	if calls.Load() != 1 || out.Status != "not_authorized" || out.HTTPStatus != 401 || current.ErrorKey == nil || *current.ErrorKey != ErrorRefreshTokenRejected {
		t.Fatal("existing login rejection behavior not retained")
	}
	stationNoSecret(t, out)
}

func TestAIStationPerformanceSUBV2NoActualCoverage(t *testing.T) {
	out := stationPerformanceResult(stationFixtureTarget())
	body := stationFixtureJSON(t, `{"data":{"group_by":"platform_group_model","coverage":{"requested_start":"2026-12-19T10:00:00Z","requested_end":"2026-12-20T10:00:00Z","coverage_start":"2026-12-20T10:00:00Z","data_through":"2026-12-19T10:00:00Z","coverage_complete":false},"items":[]}}`)
	projectSubV2StationPerformance(&out, body)
	if out.Status != "no_data" || out.Window["actualFrom"] != nil || out.Window["actualTo"] != nil || out.Window["coverageStart"] == nil || out.Window["dataThrough"] == nil || out.Window["coverageReason"] == nil {
		t.Fatal("no coverage turned into an actual time window")
	}
}

func TestAIStationPerformanceNewAPISummaryAndSchema(t *testing.T) {
	out := stationPerformanceResult(stationFixtureTarget())
	body := stationFixtureJSON(t, `{"data":{"model_name":"example-model","series_schema":"synthetic-secret","summary":{"success_rate":99},"series":[{"ts":1766200000,"success_rate":99}],"groups":[{"group":"example-group","success_rate":99}]}}`)
	out.Model = "example-model"
	projectNewAPIStationPerformance(&out, body)
	summary := stationFind(t, out, func(r StationPerformance) bool { return r.Scope == "model" })
	if !summary.SeriesSchemaPresent || !summary.SummarySeriesPresent || len(summary.Series) != 1 || summary.Metrics["success_rate"].Value == nil {
		t.Fatal("summary or schema evidence lost")
	}
	stationNoSecret(t, out)
}

func TestAIStationPerformanceSafeFailureReasons(t *testing.T) {
	for _, sample := range []struct{ name, body, expected string }{
		{"business", `{"success":false,"message":"synthetic-secret"}`, "not_authorized"},
		{"invalid-json", "synthetic-secret", "shape_changed"},
		{"oversize", strings.Repeat("x", 2*1024*1024+1), "partial"},
	} {
		t.Run(sample.name, func(t *testing.T) {
			client := NewHTTPClient(&http.Client{Transport: keyUsageRoundTripFunc(func(r *http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(sample.body)), Request: r}, nil
			})})
			site := &Site{BaseURL: "https://fixture.invalid", Platform: PlatformSub2API}
			ctx, err := withAIStationRead(t.Context(), site, func(context.Context) bool { return true }, NewAIReadSlots())
			if err != nil {
				t.Fatal(err)
			}
			_, err = client.requestJSONWithContext(ctx, site.BaseURL+"/api/v1/settings/public", requestOptions{})
			out := stationPerformanceResult(stationFixtureTarget())
			stationPerformanceFailure(&out, err)
			if err == nil || out.Status != sample.expected || out.HTTPStatus != 200 || out.Reason == "" {
				t.Fatal("fixed reason lost")
			}
			stationNoSecret(t, out)
		})
	}
}

func TestAIStationPerformanceErrorBreakdownFailurePreservesMatrix(t *testing.T) {
	for _, code := range []int{403, 429} {
		t.Run(map[int]string{403: "forbidden", 429: "rate-limit"}[code], func(t *testing.T) {
			session := &Session{Platform: PlatformSub2API, AuthMode: AuthModeToken, BaseURL: "https://fixture.invalid", AccessToken: "synthetic-secret"}
			svc, _ := newStationService(t, session, func(r *http.Request) (int, any) {
				switch r.URL.Path {
				case "/api/v1/settings/public":
					return 200, map[string]any{"data": map[string]any{"channel_monitor_enabled": true, "channel_monitor_mode": "v2"}}
				case "/api/v1/channel-monitor-v2/matrix", "/api/v1/channel-monitor-v2/snapshot", "/api/v1/channel-monitor-v2/models":
					return 200, stationV2Fixture(t, r)
				case "/api/v1/channel-monitor-v2/errors":
					return code, map[string]any{"message": "synthetic-secret"}
				default:
					t.Error("unexpected URL")
					return 500, nil
				}
			})
			target := stationFixtureTarget()
			target.Views = append(target.Views, "errors")
			out := svc.ReadAIStationPerformance(t.Context(), "fixture-user", "fixture-workspace", target, func(context.Context) bool { return true }, NewAIReadSlots())
			expected := map[int]string{403: "not_authorized", 429: "network_error"}[code]
			matrix := stationFind(t, out, func(r StationPerformance) bool { return r.Step == "platform_group_model" })
			errorsRow := stationFind(t, out, func(r StationPerformance) bool { return r.Step == "errors" })
			if out.Status != "ok" || matrix.HTTPStatus != 200 || matrix.Metrics["success_rate"].Value == nil || errorsRow.HTTPStatus != code || errorsRow.Status != expected || errorsRow.Reason == "" {
				t.Fatal("matrix success or error classification lost")
			}
			stationNoSecret(t, out)
		})
	}
}

func TestAIStationPerformanceCompositePlatformRows(t *testing.T) {
	target := stationFixtureTarget()
	out := stationPerformanceResult(target)
	body := stationFixtureJSON(t, `{"data":{"group_by":"platform_group_model","items":[{"group_id":15,"model":"example-model","platform":"grok","metrics":{"success_rate":0.77},"buckets":[{"bucket_start":"2026-12-20T09:00:00Z","metrics":{"success_rate":0.77}}]},{"group_id":15,"model":"example-model","platform":"openai","metrics":{"success_rate":0.99},"buckets":[{"bucket_start":"2026-12-20T10:00:00Z","metrics":{"success_rate":0.99}}]},{"group_id":16,"model":"example-model","platform":"anthropic","metrics":{"success_rate":1}}]}}`)
	projectSubV2StationPerformance(&out, body)
	if out.Status != "ok" || len(out.PlatformResults) != 3 || out.PlatformResults[0].Platform != "grok" || out.PlatformResults[1].Platform != "openai" || *out.PlatformResults[0].Metrics["success_rate"].Value != 0.77 || *out.PlatformResults[1].Metrics["success_rate"].Value != 0.99 {
		t.Fatal("different concrete platforms were merged or omitted")
	}
	if out.PlatformResults[0].Window["observedFirst"] == out.PlatformResults[1].Window["observedFirst"] {
		t.Fatal("platforms shared timeline state")
	}
}

func TestAIStationPerformanceMissingArraysVersusEmpty(t *testing.T) {
	out := stationPerformanceResult(stationFixtureTarget())
	out.Model = "example-model"
	projectNewAPIStationPerformance(&out, stationFixtureJSON(t, `{"data":{"model_name":"example-model","groups":[]}}`))
	if out.Status != "no_data" || out.HTTPStatus != 200 {
		t.Fatal("empty response classified as failure")
	}
	out = stationPerformanceResult(stationFixtureTarget())
	out.Model = "example-model"
	projectNewAPIStationPerformance(&out, stationFixtureJSON(t, `{"data":{"model_name":"example-model"}}`))
	if out.Status != "shape_changed" || out.HTTPStatus != 200 {
		t.Fatal("missing response structure not distinguished")
	}
	projectSubV2Errors(&out, stationFixtureJSON(t, `{"data":{"unexpected":"synthetic-secret"}}`))
	if out.ErrorBreakdownStatus != "shape_changed" || out.ErrorBreakdownHTTPStatus != 200 || out.ErrorBreakdownReason == "" {
		t.Fatal("malformed errors response represented as success")
	}
	stationNoSecret(t, out)
}

func TestAIStationPerformanceLegacyV1WholeDirectory(t *testing.T) {
	session := &Session{Platform: PlatformSub2API, AuthMode: AuthModeToken, BaseURL: "https://fixture.invalid", AccessToken: "synthetic-secret"}
	svc, _ := newStationService(t, session, func(r *http.Request) (int, any) {
		switch r.URL.Path {
		case "/api/v1/settings/public":
			return 200, map[string]any{"data": map[string]any{"channel_monitor_enabled": true}}
		case "/api/v1/channel-monitors":
			return 200, stationFixtureJSON(t, `{"data":{"items":[{"id":5,"name":"line","group_name":"different-label","primary_model":"example-model","availability_7d":91.5,"latest_quota":{"secret":"synthetic-secret"}}]}}`)
		default:
			t.Error("unexpected endpoint")
			return 404, nil
		}
	})
	out := svc.ReadAIStationPerformance(t.Context(), "fixture-user", "fixture-workspace", stationFixtureTarget(), func(context.Context) bool { return true }, NewAIReadSlots())
	raw, _ := json.Marshal(out)
	if out.Status != "ok" || !strings.Contains(string(raw), "different-label") {
		t.Fatal("legacy monitor data discarded because mode or label does not match")
	}
	stationNoSecret(t, out)
}

func TestAIStationPerformanceAllSixV2Views(t *testing.T) {
	session := &Session{Platform: PlatformSub2API, AuthMode: AuthModeToken, BaseURL: "https://fixture.invalid", AccessToken: "synthetic-secret"}
	var paths []string
	svc, _ := newStationService(t, session, func(r *http.Request) (int, any) {
		if r.URL.Query().Has("group_id") || r.URL.Query().Has("model") {
			t.Error("default station query filtered group or model")
		}
		if r.Header.Get("Authorization") != "Bearer synthetic-secret" {
			t.Error("stored session not used")
		}
		switch r.URL.Path {
		case "/api/v1/settings/public":
			return 200, map[string]any{"data": map[string]any{"channel_monitor_enabled": true, "channel_monitor_mode": "v2"}}
		case "/api/v1/channel-monitor-v2/matrix":
			view := r.URL.Query().Get("group_by")
			paths = append(paths, view)
			if view == "platform_group_model" {
				return 403, map[string]any{"code": "GLOBAL_ACCESS_IP_BLOCKED", "message": "synthetic-secret"}
			}
			if view == "platform_group" {
				return 200, stationFixtureJSON(t, `{"data":{"group_by":"platform_group","items":[{"group_id":19,"group_name":"other group","platform":"openai","metrics":{"success_rate":0.98,"request_count":0}},{"group_id":20,"group_name":"empty group","platform":"openai","metrics":{"success_rate":0,"request_count":0},"buckets":[]}]}}`)
			}
			return 200, stationV2Fixture(t, r)
		case "/api/v1/channel-monitor-v2/snapshot", "/api/v1/channel-monitor-v2/models":
			paths = append(paths, r.URL.Path)
			return 200, stationV2Fixture(t, r)
		case "/api/v1/channel-monitor-v2/errors":
			paths = append(paths, "errors")
			return 200, stationFixtureJSON(t, `{"data":{"items":[{"category":"timeout","rate":0.01,"details":[{"message":"synthetic-secret"}]}]}}`)
		default:
			t.Error("unexpected endpoint")
			return 404, nil
		}
	})
	target := StationPerformanceTarget{SiteID: "fixture-site", Range: "90m", Views: []string{"groups", "group_models", "overview", "platforms", "platform_models", "models", "errors"}}
	out := svc.ReadAIStationPerformance(t.Context(), "fixture-user", "fixture-workspace", target, func(context.Context) bool { return true }, NewAIReadSlots())
	if len(paths) != 7 || out.Status != "ok" {
		t.Fatalf("expected six views plus one error aggregation, got %v", paths)
	}
	for _, step := range []string{"snapshot", "platform_group", "platform_group_model", "platform", "platform_model", "models", "errors"} {
		stationFind(t, out, func(r StationPerformance) bool { return r.Step == step })
	}
	group := stationFind(t, out, func(r StationPerformance) bool { return r.UpstreamGroupID == "19" })
	if group.Status != "ok" || group.GroupName != "other group" || group.Metrics["request_count"].Value != nil {
		t.Fatal("returned group or hidden count incorrect")
	}
	empty := stationFind(t, out, func(r StationPerformance) bool { return r.UpstreamGroupID == "20" })
	if empty.Status != "no_data" || empty.Metrics["success_rate"].Value != nil {
		t.Fatal("preseeded empty row presented as real data")
	}
	refused := stationFind(t, out, func(r StationPerformance) bool { return r.Step == "platform_group_model" })
	if refused.HTTPStatus != 403 || refused.RemoteReason != "GLOBAL_ACCESS_IP_BLOCKED" || refused.ElapsedMS == nil || refused.ResponseType != "json" {
		t.Fatal("403 diagnostic lost")
	}
	stationNoSecret(t, out)
}

func TestAIStationPerformanceDefaultSelectsOneV2View(t *testing.T) {
	session := &Session{Platform: PlatformSub2API, AuthMode: AuthModeToken, BaseURL: "https://fixture.invalid", AccessToken: "synthetic-secret"}
	var calls []string
	svc, _ := newStationService(t, session, func(r *http.Request) (int, any) {
		calls = append(calls, r.URL.Path)
		if r.URL.Path == "/api/v1/settings/public" {
			return 200, map[string]any{"data": map[string]any{"channel_monitor_enabled": true, "channel_monitor_mode": "v2"}}
		}
		if r.URL.Path == "/api/v1/channel-monitor-v2/matrix" && r.URL.Query().Get("group_by") == "platform_group" {
			return 200, stationV2Fixture(t, r)
		}
		t.Fatal("default query requested an unrelated view")
		return 500, nil
	})
	got := svc.ReadAIStationPerformance(t.Context(), "fixture-user", "fixture-workspace", StationPerformanceTarget{SiteID: "fixture-site", Range: "24h"}, func(context.Context) bool { return true }, NewAIReadSlots())
	if len(calls) != 2 || got.Status != "ok" {
		t.Fatalf("default performance request count=%d status=%s", len(calls), got.Status)
	}
}

func TestAIStationPerformanceUnknownModeFallbackToV2(t *testing.T) {
	for _, code := range []int{404, 200} {
		t.Run(map[int]string{404: "missing", 200: "empty_preseed"}[code], func(t *testing.T) {
			session := &Session{Platform: PlatformSub2API, AuthMode: AuthModeToken, BaseURL: "https://fixture.invalid", AccessToken: "synthetic-secret"}
			var calls []string
			svc, _ := newStationService(t, session, func(r *http.Request) (int, any) {
				calls = append(calls, r.URL.Path)
				switch r.URL.Path {
				case "/api/v1/settings/public":
					return 200, map[string]any{"data": map[string]any{"channel_monitor_enabled": true, "channel_monitor_mode": "legacy"}}
				case "/api/v1/channel-monitors":
					if code == 200 {
						return 200, stationFixtureJSON(t, `{"data":{"items":[{"id":5,"group_name":"empty","primary_model":"gpt-empty","availability_7d":0,"timeline":[]}]}}`)
					}
					return 404, map[string]any{"message": "synthetic-secret"}
				case "/api/v1/channel-monitor-v2/matrix", "/api/v1/channel-monitor-v2/snapshot", "/api/v1/channel-monitor-v2/models":
					return 200, stationV2Fixture(t, r)
				default:
					t.Error("unexpected endpoint")
					return 404, nil
				}
			})
			out := svc.ReadAIStationPerformance(t.Context(), "fixture-user", "fixture-workspace", StationPerformanceTarget{SiteID: "fixture-site", Range: "24h"}, func(context.Context) bool { return true }, NewAIReadSlots())
			if len(calls) != 3 || calls[1] != "/api/v1/channel-monitors" || calls[2] != "/api/v1/channel-monitor-v2/matrix" {
				t.Fatalf("fallback ordering incorrect: %v", calls)
			}
			if out.Status != "ok" {
				t.Fatal("fallback did not preserve V2 data")
			}
			stationNoSecret(t, out)
		})
	}
}

func TestAIStationPerformanceSafeRemoteDiagnostic(t *testing.T) {
	for _, sample := range []struct {
		name, body, contentType, challenge, reason, responseType string
	}{
		{"handler", `{"reason":"CHANNEL_MONITOR_DISABLED","message":"synthetic-secret"}`, "application/json", "", "CHANNEL_MONITOR_DISABLED", "json"},
		{"middleware", `{"code":"GLOBAL_ACCESS_IP_BLOCKED","message":"synthetic-secret"}`, "application/json", "", "GLOBAL_ACCESS_IP_BLOCKED", "json"},
		{"unknown", `{"code":403,"reason":"synthetic-secret","message":"synthetic-secret"}`, "application/json", "", "", "json"},
		{"edge", "<html>synthetic-secret</html>", "text/html", "challenge", "", "html"},
		{"backend", `{"code":403,"message":"Backend mode is active. User self-service is disabled."}`, "application/json", "", "BACKEND_MODE_ACTIVE", "json"},
	} {
		t.Run(sample.name, func(t *testing.T) {
			client := NewHTTPClient(&http.Client{Transport: keyUsageRoundTripFunc(func(r *http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: 403, Header: http.Header{"Content-Type": []string{sample.contentType}, "Cf-Mitigated": []string{sample.challenge}}, Body: io.NopCloser(strings.NewReader(sample.body)), Request: r}, nil
			})})
			ctx, err := withAIStationRead(t.Context(), &Site{BaseURL: "https://fixture.invalid", Platform: PlatformSub2API}, func(context.Context) bool { return true }, NewAIReadSlots())
			if err != nil {
				t.Fatal(err)
			}
			_, err = client.requestJSONWithContext(ctx, "https://fixture.invalid/api/v1/channel-monitor-v2/matrix", requestOptions{})
			out := stationPerformanceResult(stationFixtureTarget())
			stationPerformanceFailure(&out, err)
			if out.HTTPStatus != 403 || out.RemoteReason != sample.reason || out.ResponseType != sample.responseType || out.Challenge == nil || *out.Challenge != (sample.challenge == "challenge") {
				t.Fatalf("wrong diagnostic: %+v", out)
			}
			stationNoSecret(t, out)
		})
	}
}

func TestAIStationPerformanceNewAPISummaryWholeSite(t *testing.T) {
	session := &Session{Platform: PlatformNewAPI, AuthMode: AuthModeUserKey, BaseURL: "https://fixture.invalid", UserID: "123", AccessToken: "synthetic-secret"}
	svc, _ := newStationService(t, session, func(r *http.Request) (int, any) {
		if r.URL.Path != "/api/perf-metrics/summary" || r.URL.Query().Get("hours") != "24" || r.Header.Get("Authorization") != "Bearer synthetic-secret" {
			t.Error("wrong all-model summary query")
		}
		return 200, stationFixtureJSON(t, `{"data":{"window_start":1766200000,"window_end":1766286400,"summary":{"success_rate":99,"avg_latency_ms":300},"models":[{"model_name":"gpt-one","success_rate":99},{"model_name":"claude-two","avg_tps":5}],"recent_success_series":{"gpt-one":[{"ts":1766200000,"success_rate":98}]},"unexpected":"synthetic-secret"}}`)
	})
	out := svc.ReadAIStationPerformance(t.Context(), "fixture-user", "fixture-workspace", StationPerformanceTarget{SiteID: "fixture-site", Range: "24h"}, func(context.Context) bool { return true }, NewAIReadSlots())
	model := stationFind(t, out, func(r StationPerformance) bool { return r.Model == "gpt-one" })
	if len(stationParts(out)) != 3 || len(model.SummarySeries) != 1 || model.Scope != "model" || model.Window["actualTo"] == nil {
		t.Fatal("station summary, model rows or actual time missing")
	}
	stationNoSecret(t, out)
}

func TestAIStationPerformanceExplicitMonitorDetail(t *testing.T) {
	session := &Session{Platform: PlatformSub2API, AuthMode: AuthModeToken, BaseURL: "https://fixture.invalid", AccessToken: "synthetic-secret"}
	var details int
	svc, _ := newStationService(t, session, func(r *http.Request) (int, any) {
		switch r.URL.Path {
		case "/api/v1/settings/public":
			return 200, map[string]any{"data": map[string]any{"channel_monitor_enabled": true, "channel_monitor_mode": "v1", "channel_monitor_show_quota": false}}
		case "/api/v1/channel-monitors":
			return 200, stationFixtureJSON(t, `{"data":{"items":[{"id":5,"group_name":"billing-label","primary_model":"example-model","primary_status":"operational"},{"id":6,"group_name":"different-label","primary_model":"gpt-x","primary_status":"operational","extra_models":[{"model":"extra","status":"failed","latency_ms":20}]}]}}`)
		case "/api/v1/channel-monitors/6/status":
			details++
			return 200, stationFixtureJSON(t, `{"data":{"id":6,"group_name":"different-label","models":[{"model":"gpt-x","latest_status":"operational","availability_7d":95,"availability_30d":82},{"model":"extra","latest_status":"failed","availability_7d":0}]}}`)
		default:
			t.Error("unexpected monitor detail read")
			return 404, nil
		}
	})
	target := StationPerformanceTarget{SiteID: "fixture-site", Range: "24h", MonitorID: "6", MonitorMatches: []StationMonitorMatch{{GroupName: "billing-label", Model: "example-model"}}}
	out := svc.ReadAIStationPerformance(t.Context(), "fixture-user", "fixture-workspace", target, func(context.Context) bool { return true }, NewAIReadSlots())
	record := stationFind(t, out, func(r StationPerformance) bool { return r.Step == "monitor_detail" && r.Model == "gpt-x" })
	for _, row := range stationParts(out) {
		if row.MonitorID != "6" {
			t.Fatal("explicit monitor query returned an unrelated monitor")
		}
	}
	extra := stationFind(t, out, func(r StationPerformance) bool { return r.Step == "monitor_list" && r.Model == "extra" })
	if details != 1 || record.Metrics["availability_30d"].Value == nil || extra.Metrics["availability_7d"].Value != nil {
		t.Fatal("explicit detail or extra-model projection incorrect")
	}
	target.MonitorID = "99"
	out = svc.ReadAIStationPerformance(t.Context(), "fixture-user", "fixture-workspace", target, func(context.Context) bool { return true }, NewAIReadSlots())
	if details != 1 || stationFind(t, out, func(r StationPerformance) bool { return r.Step == "monitor_detail" }).Status != "not_mapped" {
		t.Fatal("unlisted monitor requested")
	}
	target.MonitorID, target.GroupIDs = "", []string{"6"}
	out = svc.ReadAIStationPerformance(t.Context(), "fixture-user", "fixture-workspace", target, func(context.Context) bool { return true }, NewAIReadSlots())
	if out.Status != "not_supported" || details != 1 {
		t.Fatal("V1 freeform labels must not be treated as billing group IDs")
	}
	stationNoSecret(t, out)
}

func TestAIStationPerformanceEmptyMonitorAndActualZero(t *testing.T) {
	base := stationPerformanceResult(stationFixtureTarget())
	list := stationFixtureJSON(t, `{"data":{"items":[{"id":1,"group_name":"empty","primary_model":"gpt-empty","availability_7d":0,"primary_status":"","timeline":[]},{"id":2,"group_name":"failed","primary_model":"gpt-failed","availability_7d":0,"primary_status":"failed","timeline":[{"checked_at":"2026-12-20T03:00:00Z","status":"failed"}]}]}}`)
	rows := projectSubV1Directory(&base, list)
	if len(rows) != 2 || rows[0].Status != "no_data" || rows[0].Metrics["availability_7d"].Value != nil || rows[0].Metrics["availability_7d"].Reported == nil {
		t.Fatal("V1 default zero without history counted as a measurement")
	}
	if rows[1].Status != "ok" || rows[1].Metrics["availability_7d"].Value == nil || *rows[1].Metrics["availability_7d"].Value != 0 {
		t.Fatal("V1 actual failed probe zero disappeared")
	}
	detail := stationRow(base)
	detail.GroupName, detail.Model = "empty", "gpt-empty"
	projectSubV1StationPerformance(&detail, stationFixtureJSON(t, `{"data":{"id":1,"group_name":"empty","models":[{"model":"gpt-empty","latest_status":"","availability_7d":0,"availability_15d":0,"availability_30d":0}]}}`), stationObject(stationRows(stationObject(list["data"])["items"])[0]), "1")
	if detail.Status != "no_data" || detail.Metrics["availability_30d"].Value != nil {
		t.Fatal("V1 detail default zero counted as data")
	}
}

func TestAIStationPerformancePreseedEmptyModelRow(t *testing.T) {
	out := stationPerformanceResult(stationFixtureTarget())
	out.Shape = "platform_group_model"
	projectSubV2StationPerformance(&out, stationFixtureJSON(t, `{"data":{"group_by":"platform_group_model","items":[{"platform":"openai","group_id":15,"group_name":"real group","model":"","metrics":{"request_count":0,"success_rate":0},"buckets":[]}]}}`))
	if out.Status != "no_data" || out.UpstreamGroupID != "15" || out.Platform != "openai" || out.Metrics["success_rate"].Reported == nil || out.Metrics["success_rate"].Value != nil {
		t.Fatal("valid preseeded group/model identity was discarded")
	}
}

func TestAIStationPerformanceSUBV3Status(t *testing.T) {
	session := &Session{Platform: PlatformSub2API, AuthMode: AuthModeToken, BaseURL: "https://fixture.invalid", AccessToken: "synthetic-secret"}
	var paths []string
	svc, _ := newStationService(t, session, func(r *http.Request) (int, any) {
		paths = append(paths, r.URL.Path)
		if r.Header.Get("Authorization") != "Bearer synthetic-secret" {
			t.Error("ordinary user session was not used")
		}
		switch r.URL.Path {
		case "/api/v1/settings/public":
			return 200, stationFixtureJSON(t, `{"data":{"channel_monitor_enabled":true,"channel_monitor_mode":"v3"}}`)
		case "/api/v1/channel-monitor-v3/status":
			if r.URL.RawQuery != "" {
				t.Error("V3 latest status does not accept the V2 model or range filters")
			}
			return 200, stationFixtureJSON(t, `{"data":{"window":{"start":"2026-12-20T00:00:00Z","end":"2026-12-21T00:00:00Z","latest":true},"generated_at":"2026-12-20T23:50:00Z","data_through":"2026-12-20T23:45:00Z","availability_range":"30d","availability_since":"2026-11-20T00:00:00Z","interval_minutes":5,"min_requests":2,"featured":{"id":1,"name":"featured line","availability":99.75,"requests":20,"status":"operational","cells":[]},"categories":[{"id":2,"name":"OpenAI","availability":97.5,"components":[{"id":3,"name":"premium line","availability":0,"status":"down","description":"synthetic-secret","cells":[{"start":"2026-12-20T23:30:00Z","status":"down","requests":20,"errors":20,"ignored_errors":0,"success_rate":0,"ttft_p50_ms":100,"top_error":"synthetic-secret"},{"start":"2026-12-20T23:35:00Z","status":"operational","requests":0,"success_rate":0,"probed":true,"probes":1,"probe_latency_ms":250,"top_error":"wrong_answer"},{"start":"2026-12-20T23:40:00Z","status":"insufficient","requests":0,"success_rate":0}]}]}],"access_token":"synthetic-secret"}}`)
		default:
			t.Error("unexpected endpoint")
			return 404, nil
		}
	})
	out := svc.ReadAIStationPerformance(t.Context(), "fixture-user", "fixture-workspace", stationFixtureTarget(), func(context.Context) bool { return true }, NewAIReadSlots())
	if len(paths) != 2 || paths[1] != "/api/v1/channel-monitor-v3/status" || out.Status != "ok" {
		t.Fatalf("known V3 must go directly to status, got %v / %s", paths, out.Status)
	}
	featured := stationFind(t, out, func(r StationPerformance) bool { return r.Featured })
	if featured.Scope != "status_component" || featured.Metrics["availability"].Value == nil || *featured.Metrics["availability"].Value != 99.75 || featured.Window["availabilitySince"] == nil || featured.Window["actualTo"] != time.Date(2026, 12, 20, 23, 50, 0, 0, time.UTC) || featured.Window["timelineEnd"] != time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC) || featured.Window["availabilityTo"] != featured.Window["generatedAt"] {
		t.Fatal("V3 reported availability or actual window lost")
	}
	category := stationFind(t, out, func(r StationPerformance) bool { return r.Scope == "status_category" })
	if category.MonitorName != "OpenAI" || !strings.Contains(category.Metrics["availability"].Reason, "等权平均") {
		t.Fatal("category label missing")
	}
	component := stationFind(t, out, func(r StationPerformance) bool { return r.MonitorName == "premium line" })
	if component.Model != "" || component.GroupName != "" || component.MonitorName != "premium line" || len(component.Series) != 3 || component.Metrics["availability"].Value == nil || *component.Metrics["availability"].Value != 0 {
		t.Fatal("V3 components or original zero availability lost")
	}
	if rate := component.Series[0].Metrics["success_rate"]; rate.Value == nil || *rate.Value != 0 {
		t.Fatal("actual failed requests lost")
	}
	if rate := component.Series[1].Metrics["success_rate"]; rate.Value != nil || component.Series[1].Metrics["probe_success_rate"].Value == nil || component.Series[1].Health["probed"] != true || component.Series[1].Health["topError"] != "wrong_answer" {
		t.Fatal("idle probe attributed to actual traffic")
	}
	if rate := component.Series[2].Metrics["success_rate"]; rate.Value != nil || rate.Reported == nil {
		t.Fatal("empty bucket represented as actual traffic")
	}
	if !strings.Contains(component.Series[0].Metrics["ttft_p50_ms"].Reason, "直方图") || !strings.Contains(component.Series[1].Metrics["probe_latency_ms"].Reason, "加权中位数") {
		t.Fatal("TTFT and probe latency definitions conflated")
	}
	stationNoSecret(t, out)
}

func TestAIStationPerformanceV1DirectoryReason(t *testing.T) {
	for _, sample := range []struct {
		body, status, reason string
	}{
		{`{"data":{"items":[]}}`, "no_data", "0"},
		{`{"data":{"items":[{"id":5,"name":"line"}]}}`, "shape_changed", "1"},
		{`{"data":{"items":[{"id":"not-numeric","name":"line","primary_model":"gpt-example","primary_status":"operational","availability_7d":99.5}]}}`, "ok", ""},
	} {
		out := stationPerformanceResult(stationFixtureTarget())
		rows := projectSubV1Directory(&out, stationFixtureJSON(t, sample.body))
		if len(rows) != 1 || rows[0].Status != sample.status || !strings.Contains(rows[0].Reason, sample.reason) {
			t.Fatalf("wrong directory diagnostic for %s: %s %s", sample.status, rows[0].Status, rows[0].Reason)
		}
	}
}

func TestAIStationPerformanceSUBV3HiddenCountsAndFeatured(t *testing.T) {
	out := stationPerformanceResult(stationFixtureTarget())
	out.Adapter = "sub_v3"
	rows := projectSubV3Status(&out, stationFixtureJSON(t, `{"data":{"window":{"start":"2026-12-20T00:00:00Z","end":"2026-12-21T00:00:00Z"},"availability_range":"7d","featured":{"id":7,"name":"included"},"categories":[{"id":2,"name":"Claude","availability":72,"components":[{"id":7,"name":"included","model":"a","models":["a","b"],"availability":72,"cells":[null,{"start":"2026-12-20T00:05:00Z","status":"insufficient","success_rate":0},{"start":"2026-12-20T00:10:00Z","status":"operational","probed":true,"success_rate":1,"probe_latency_ms":100,"top_error":"synthetic-secret"}]}]}]}}`))
	if len(rows) != 2 || rows[1].Scope != "status_component" || !rows[1].Featured || rows[1].CategoryName != "Claude" || rows[1].Model != "" || len(rows[1].MonitoredModels) != 2 {
		t.Fatal("featured component duplicated or multi-model aggregate misidentified")
	}
	part := rows[1]
	if len(part.Series) != 2 || part.Series[0].Status != "insufficient" || part.Series[0].Metrics["requests"].Value != nil {
		t.Fatal("null bucket or hidden volume handled incorrectly")
	}
	if rate := part.Series[0].Metrics["success_rate"]; rate.Value == nil || *rate.Value != 0 {
		t.Fatal("real zero with hidden count lost")
	}
	if rate := part.Series[1].Metrics["probe_success_rate"]; rate.Value == nil || *rate.Value != 1 {
		t.Fatal("probe success rate lost")
	}
	stationNoSecret(t, rows)
}

func TestAIStationPerformanceUnknownModeFallbackToV3(t *testing.T) {
	for _, scenario := range []string{"legacy", "known-v1", "denied"} {
		t.Run(scenario, func(t *testing.T) {
			session := &Session{Platform: PlatformSub2API, AuthMode: AuthModeToken, BaseURL: "https://fixture.invalid", AccessToken: "synthetic-secret"}
			var paths []string
			svc, _ := newStationService(t, session, func(r *http.Request) (int, any) {
				paths = append(paths, r.URL.Path)
				switch r.URL.Path {
				case "/api/v1/settings/public":
					mode := "unknown"
					if scenario == "known-v1" {
						mode = "v1"
					}
					return 200, map[string]any{"data": map[string]any{"channel_monitor_enabled": true, "channel_monitor_mode": mode}}
				case "/api/v1/channel-monitors":
					if scenario == "denied" {
						return 401, map[string]any{"message": "synthetic-secret"}
					}
					return 200, stationFixtureJSON(t, `{"data":{"items":[]}}`)
				case "/api/v1/channel-monitor-v2/matrix":
					return 403, map[string]any{"reason": "CHANNEL_MONITOR_MODE_MISMATCH"}
				case "/api/v1/channel-monitor-v3/status":
					return 200, stationFixtureJSON(t, `{"data":{"window":{"start":"2026-12-20T00:00:00Z","end":"2026-12-21T00:00:00Z"},"featured":{"id":5,"name":"line","availability":95},"categories":[]}}`)
				default:
					t.Error("unexpected endpoint")
					return 404, nil
				}
			})
			out := svc.ReadAIStationPerformance(t.Context(), "fixture-user", "fixture-workspace", stationFixtureTarget(), func(context.Context) bool { return true }, NewAIReadSlots())
			if scenario == "legacy" {
				if len(paths) != 4 || paths[3] != "/api/v1/channel-monitor-v3/status" || out.Status != "ok" {
					t.Fatalf("unknown mode fallback failed: %v / %s", paths, out.Status)
				}
			} else if len(paths) != 2 || out.Status == "ok" {
				t.Fatalf("known empty directory or denied access should stop: %v / %s", paths, out.Status)
			}
			stationNoSecret(t, out)
		})
	}
}
