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
	return StationPerformanceTarget{SiteID: "fixture-site", GroupID: "15", GroupName: "example-group", Platform: "openai", Model: "example-model", Range: "24h"}
}
func stationNoSecret(t *testing.T, value any) {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil || strings.Contains(string(raw), "synthetic-secret") {
		t.Fatal("sensitive or unapproved field escaped projection")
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
			projectNewAPIStationPerformance(&out, body)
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
	projectNewAPIStationPerformance(&out, stationFixtureJSON(t, `{"data":{"model_name":"different","groups":[]}}`))
	if out.Status != "shape_changed" {
		t.Fatal("accepted wrong model")
	}
}

func TestAIStationPerformanceSUBV2Projection(t *testing.T) {
	out := stationPerformanceResult(stationFixtureTarget())
	body := stationFixtureJSON(t, `{"data":{"group_by":"platform_group_model","coverage":{"requested_start":"2026-12-19T10:00:00Z","requested_end":"2026-12-20T10:00:00Z","coverage_start":"2026-12-19T10:00:00Z","data_through":"2026-12-20T09:55:00Z","coverage_complete":true,"bucket_seconds":3600},"items":[{"group_id":15,"platform":"anthropic","model":"example-model","metrics":{"success_rate":1}},{"group_id":15,"platform":"openai","model":"example-model","metrics":{"request_count":0,"success_requests":0,"cache_rate":0,"cache_rate_denominator":0,"success_rate":0.98,"error_rate":0.01,"rpm":2.5,"ttft":{"avg_ms":85,"p95_ms":160,"sample_count":0}},"health":{"overall":"healthy","score":92,"unexpected":"synthetic-secret"},"buckets":[{"bucket_start":"2026-12-19T10:00:00Z","metrics":{"cache_rate":0,"cache_rate_denominator":20,"cache_rate_numerator":0}}]}]}}`)
	projectSubV2StationPerformance(&out, body)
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
			r.URL.Query().Get("group") != "example-group" || r.URL.Query().Get("model") != "example-model" {
			t.Error("stored user or scoped request missing")
		}
		return 200, stationFixtureJSON(t, `{"success":true,"data":{"model_name":"example-model","groups":[{"group":"example-group","avg_latency_ms":20,"success_rate":99}],"session":"synthetic-secret"}}`)
	})
	allowed := func(context.Context) bool { return true }
	out := svc.ReadAIStationPerformance(t.Context(), "fixture-user", "fixture-workspace", stationFixtureTarget(), allowed, make(chan struct{}, 4))
	if requests.Load() != 1 || out.Status != "ok" || out.Visibility != "user" || out.HTTPStatus != 200 {
		t.Fatal("authenticated statistics not returned")
	}
	stationNoSecret(t, out)
	denied := svc.ReadAIStationPerformance(t.Context(), "fixture-user", "different-workspace", stationFixtureTarget(), allowed, make(chan struct{}, 4))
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
		case "/api/v1/settings/public", "/api/v1/channel-monitor-v2/matrix":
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
			return 200, stationFixtureJSON(t, `{"data":{"group_by":"platform_group_model","items":[{"group_id":15,"platform":"openai","model":"example-model","metrics":{"success_rate":0.98}}]}}`)
		default:
			t.Error("unapproved endpoint")
			return 500, nil
		}
	})
	repository = repo
	allowed := func(context.Context) bool { return true }
	slots := make(chan struct{}, 4)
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

func TestAIStationPerformanceSUBV1QuotaGuard(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		t.Run(map[bool]string{false: "safe", true: "quota-visible"}[enabled], func(t *testing.T) {
			var called atomic.Int32
			session := &Session{Platform: PlatformSub2API, AuthMode: AuthModeToken, BaseURL: "https://fixture.invalid", AccessToken: "synthetic-secret"}
			svc, _ := newStationService(t, session, func(r *http.Request) (int, any) {
				called.Add(1)
				switch r.URL.Path {
				case "/api/v1/settings/public":
					return 200, map[string]any{"data": map[string]any{"channel_monitor_enabled": true, "channel_monitor_mode": "v1", "channel_monitor_show_quota": enabled}}
				case "/api/v1/channel-monitors":
					return 200, stationFixtureJSON(t, `{"data":{"items":[{"id":5,"group_name":"example-group","primary_model":"example-model"}]}}`)
				case "/api/v1/channel-monitors/5/status":
					return 200, stationFixtureJSON(t, `{"data":{"id":5,"group_name":"example-group","models":[{"model":"example-model","latest_status":"failed","availability_7d":0}]}}`)
				default:
					t.Error("unknown endpoint")
					return 500, nil
				}
			})
			out := svc.ReadAIStationPerformance(t.Context(), "fixture-user", "fixture-workspace", stationFixtureTarget(), func(context.Context) bool { return true }, make(chan struct{}, 4))
			if enabled {
				if called.Load() != 1 || out.Status != "not_supported" {
					t.Fatal("quota-bearing directory queried")
				}
			} else if called.Load() != 3 || out.Status != "ok" || out.Source != "station_probe" {
				t.Fatal("V1 reads failed")
			}
			stationNoSecret(t, out)
		})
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
	ctx, err := withAIStationRead(t.Context(), site, func(context.Context) bool { return true }, make(chan struct{}, 1))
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
	priceScope, err := WithAIRead(t.Context(), site.BaseURL, false, func(context.Context) bool { return true }, make(chan struct{}, 1))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = platform.httpClient.requestJSONWithContext(priceScope, site.BaseURL+"/api/v1/auth/refresh", requestOptions{Method: "POST", Body: map[string]string{"refresh_token": "synthetic-secret"}}); err == nil {
		t.Fatal("price scope gained refresh authority")
	}
	denied, err := withAIStationRead(t.Context(), site, func(context.Context) bool { return false }, make(chan struct{}, 1))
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
	ctx, err := withAIStationRead(t.Context(), site, func(context.Context) bool { return true }, make(chan struct{}, 1))
	if err != nil {
		t.Fatal(err)
	}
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
	out := svc.ReadAIStationPerformance(t.Context(), "fixture-user", "fixture-workspace", stationFixtureTarget(), func(context.Context) bool { return true }, make(chan struct{}, 4))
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
	projectNewAPIStationPerformance(&out, body)
	if !out.SeriesSchemaPresent || !out.SummarySeriesPresent || len(out.SummarySeries) != 1 || out.Summary["success_rate"].Value == nil {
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
			ctx, err := withAIStationRead(t.Context(), site, func(context.Context) bool { return true }, make(chan struct{}, 1))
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
				case "/api/v1/channel-monitor-v2/matrix":
					return 200, stationFixtureJSON(t, `{"data":{"group_by":"platform_group_model","items":[{"group_id":15,"platform":"openai","model":"example-model","metrics":{"success_rate":0.98}}]}}`)
				case "/api/v1/channel-monitor-v2/errors":
					return code, map[string]any{"message": "synthetic-secret"}
				default:
					t.Error("unexpected URL")
					return 500, nil
				}
			})
			target := stationFixtureTarget()
			target.IncludeErrorBreakdown = true
			out := svc.ReadAIStationPerformance(t.Context(), "fixture-user", "fixture-workspace", target, func(context.Context) bool { return true }, make(chan struct{}, 4))
			expected := map[int]string{403: "not_authorized", 429: "network_error"}[code]
			if out.Status != "ok" || out.HTTPStatus != 200 || out.Metrics["success_rate"].Value == nil || out.ErrorBreakdownHTTPStatus != code || out.ErrorBreakdownStatus != expected || out.ErrorBreakdownReason == "" {
				t.Fatal("matrix success or error classification lost")
			}
			stationNoSecret(t, out)
		})
	}
}

func TestAIStationPerformanceCompositePlatformRows(t *testing.T) {
	target := stationFixtureTarget()
	target.Platform = ""
	out := stationPerformanceResult(target)
	body := stationFixtureJSON(t, `{"data":{"group_by":"platform_group_model","items":[{"group_id":15,"model":"example-model","platform":"grok","metrics":{"success_rate":0.77},"buckets":[{"bucket_start":"2026-12-20T09:00:00Z","metrics":{"success_rate":0.77}}]},{"group_id":15,"model":"example-model","platform":"openai","metrics":{"success_rate":0.99},"buckets":[{"bucket_start":"2026-12-20T10:00:00Z","metrics":{"success_rate":0.99}}]},{"group_id":16,"model":"example-model","platform":"anthropic","metrics":{"success_rate":1}}]}}`)
	projectSubV2StationPerformance(&out, body)
	if out.Status != "ok" || len(out.PlatformResults) != 2 || out.PlatformResults[0].Platform != "grok" || out.PlatformResults[1].Platform != "openai" || *out.PlatformResults[0].Metrics["success_rate"].Value != 0.77 || *out.PlatformResults[1].Metrics["success_rate"].Value != 0.99 {
		t.Fatal("different concrete platforms were merged or omitted")
	}
	if out.PlatformResults[0].Window["observedFirst"] == out.PlatformResults[1].Window["observedFirst"] {
		t.Fatal("platforms shared timeline state")
	}
}

func TestAIStationPerformanceMissingArraysVersusEmpty(t *testing.T) {
	out := stationPerformanceResult(stationFixtureTarget())
	projectNewAPIStationPerformance(&out, stationFixtureJSON(t, `{"data":{"model_name":"example-model","groups":[]}}`))
	if out.Status != "no_data" || out.HTTPStatus != 200 {
		t.Fatal("empty response classified as failure")
	}
	out = stationPerformanceResult(stationFixtureTarget())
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
