package upstream

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"
)

func billingTestWindow(t *testing.T) AIQueryWindow {
	t.Helper()
	window, err := ParseAIQueryWindow("", "", "2026-12-20", "2026-12-20", "", time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	return window
}

func TestAIBillingNewAPINativeSummaryAndRegisteredKey(t *testing.T) {
	site := &Site{ID: "site", UserID: "user", AdminAccountID: "workspace", Name: "fixture",
		BaseURL: "https://fixture.example.test", Platform: PlatformNewAPI, RechargeRate: 2,
		Session: &Session{BaseURL: "https://fixture.example.test", Platform: PlatformNewAPI, UserID: "1", AccessToken: "synthetic-login"}}
	cache := newKeySnapshotTestCache(site)
	cache.snapshots[site.ID] = KeyUsageSnapshot{Complete: true, CollectedAt: time.Now(), Items: []KeyUsageTodayStat{
		{KeyID: "10123", KeyIDs: []string{"10123"}, KeyName: "billing-fixture", GroupName: "vip"},
	}}
	calls := 0
	client := &http.Client{Transport: aiReadTransport(func(req *http.Request) (*http.Response, error) {
		calls++
		var body string
		switch req.URL.Path {
		case "/api/log/self/stat":
			q := req.URL.Query()
			if q.Get("token_name") != "billing-fixture" || q.Get("group") != "vip" || q.Get("model_name") != "claude-opus" ||
				q.Get("type") != "2" || q.Get("token_id") != "" || req.Header.Get("Authorization") != "Bearer synthetic-login" {
				t.Fatal("not using exact native filters and the ordinary user session")
			}
			body = `{"success":true,"data":{"quota":1475588,"rpm":7,"tpm":13}}`
		case "/api/status":
			if req.Header.Get("Authorization") != "" {
				t.Fatal("public conversion request included a credential")
			}
			body = `{"success":true,"data":{"quota_per_unit":500000,"quota_display_type":"USD"}}`
		default:
			t.Fatalf("unexpected source %s", req.URL.Path)
		}
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
	})}
	svc := NewService(NewPlatformService(NewHTTPClient(client)), nil, nil, cache)
	query := AIBillingSummaryQuery{SiteID: site.ID, Group: "vip", Model: "claude-opus", KeyName: "billing-fixture", Window: billingTestWindow(t)}
	allowed := func(context.Context) bool { return true }
	result := svc.ReadAIBillingSummary(t.Context(), "user", "workspace", query, allowed, make(chan struct{}, 4))
	if result.Status != "ok" || calls != 2 || result.Metrics["quota"] != 1475588 ||
		result.AmountBasis == nil || result.AmountBasis.StationAmount == nil || *result.AmountBasis.StationAmount != 2.951176 ||
		result.AmountBasis.AccountingReference == nil || *result.AmountBasis.AccountingReference != 5.902352 || result.KeyIdentityNote == "" {
		t.Fatalf("summary incomplete: %+v", result)
	}
	cache.snapshots[site.ID] = KeyUsageSnapshot{Complete: true, Items: []KeyUsageTodayStat{{
		KeyID: "10123", KeyIDs: []string{"10123", "10124"}, KeyName: "billing-fixture", GroupName: "vip", Merged: true,
	}}}
	if got := svc.ReadAIBillingSummary(t.Context(), "user", "workspace", query, allowed, make(chan struct{}, 4)); got.Status != "not_mapped" || calls != 2 {
		t.Fatal("merged name was used as an exact Key")
	}
	query.KeyID = "10123"
	if got := svc.ReadAIBillingSummary(t.Context(), "user", "workspace", query, allowed, make(chan struct{}, 4)); got.Status != "not_supported" || calls != 2 {
		t.Fatal("native summary must not imply exact numeric Key identity")
	}
}

func TestAIBillingSUBSafeSummaryAndRefusesUnsafeConditions(t *testing.T) {
	site := &Site{ID: "site", UserID: "user", AdminAccountID: "workspace", Name: "fixture",
		BaseURL: "https://fixture.example.test", Platform: PlatformSub2API, RechargeRate: 1,
		Session: &Session{BaseURL: "https://fixture.example.test", Platform: PlatformSub2API, AccessToken: "synthetic-login", AdminAPIKey: "synthetic-admin"}}
	cache := newFakeSiteCache()
	cache.add(site)
	calls := 0
	body := `{"code":0,"data":{"total_requests":1,"total_input_tokens":10,"total_output_tokens":5,"total_cache_tokens":20,"total_cache_creation_tokens":10,"total_cache_read_tokens":10,"total_tokens":35,"total_actual_cost":0,"total_cost":1,"average_duration_ms":20,"cache_hit_rate_allowed":true}}`
	client := &http.Client{Transport: aiReadTransport(func(req *http.Request) (*http.Response, error) {
		calls++
		if req.URL.Path != "/api/v1/usage/stats" || req.URL.Query().Get("api_key_id") != "22" ||
			req.URL.Query().Get("group_id") != "125" || req.URL.Query().Get("stream") != "false" ||
			req.Header.Get("x-api-key") != "" {
			t.Fatal("unexpected source or filter")
		}
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
	})}
	svc := NewService(NewPlatformService(NewHTTPClient(client)), nil, nil, cache)
	stream := false
	q := AIBillingSummaryQuery{SiteID: site.ID, Group: "125", KeyID: "22", Stream: &stream, Window: billingTestWindow(t)}
	read := func() AIBillingSummary {
		return svc.ReadAIBillingSummary(t.Context(), "user", "workspace", q, func(context.Context) bool { return true }, make(chan struct{}, 4))
	}
	got := read()
	if got.Status != "ok" || calls != 1 || got.AmountBasis.StationAmount == nil || *got.AmountBasis.StationAmount != 0 ||
		got.Metrics["cache_hit_rate_percent"] < 33 || got.Metrics["cache_hit_rate_percent"] > 34 {
		t.Fatalf("safe subscription or usage summary not preserved %+v", got)
	}
	q.RequestType = "sync"
	if got := read(); got.Status != "not_supported" || calls != 1 {
		t.Fatal("conflicting request filters were forwarded")
	}
	q.RequestType = ""
	fullDay := q.Window
	q.Window = AIQueryWindow{From: fullDay.From.Add(time.Hour), To: fullDay.From.Add(2 * time.Hour), Timezone: fullDay.Timezone}
	if got := read(); got.Status != "not_supported" || calls != 1 {
		t.Fatal("an hourly SUB query was silently widened to a business day")
	}
	q.Window = fullDay
	body = `{"code":0,"data":{"total_requests":1,"api_key":{"key":"synthetic-secret-canary"}}}`
	got = read()
	encoded, _ := json.Marshal(got)
	if got.Status != "partial" || got.Metrics["total_requests"] != 1 || strings.Contains(string(encoded), "synthetic-secret-canary") {
		t.Fatal("safe aggregate should survive an unrelated credential field without returning that field")
	}
	site.BaseURL, site.Session.BaseURL = "http://fixture.example.test", "http://fixture.example.test"
	cache.add(site)
	if got := read(); got.Status != "not_supported" || calls != 2 {
		t.Fatal("HTTP source received a user credential")
	}
}

func TestAIBillingOpenBusinessDayUsesFixedBatchCutoff(t *testing.T) {
	now := time.Date(2026, 12, 21, 3, 30, 40, 510000000, time.UTC)
	window, err := ParseAIQueryWindow("", "", "2026-12-21", "2026-12-21", "", now)
	if err != nil {
		t.Fatal(err)
	}
	path, query, actual, err := billingSummaryParams(&Site{Platform: PlatformNewAPI}, AIBillingSummaryQuery{Window: window}, now)
	if err != nil || path != "/api/log/self/stat" || !actual.To.Equal(now.Truncate(time.Second)) ||
		query.Get("end_timestamp") != strconv.FormatInt(now.Unix()-1, 10) {
		t.Fatal("the current-day aggregate did not use the fixed complete-second window")
	}
}

func TestAIBillingKnownRemoteFailureReasonsAreSafe(t *testing.T) {
	for _, tc := range []struct {
		platform Platform
		code     int
		body     string
		status   string
		reason   string
		key      bool
	}{
		{PlatformSub2API, 403, `{"message":"Backend mode is active. User self-service is disabled.","private":"synthetic-secret-canary"}`, "not_authorized", "站方后台模式限制普通用户", false},
		{PlatformSub2API, 403, `{"reason":"GLOBAL_ACCESS_IP_BLOCKED","message":"synthetic-secret-canary"}`, "not_authorized", "来源 IP 被封禁", false},
		{PlatformSub2API, 404, `{"code":404,"reason":"API_KEY_NOT_FOUND","message":"api key not found"}`, "not_mapped", "Key 编号不存在", true},
		{PlatformSub2API, 403, `{"message":"Not authorized to access this API key's usage records","private":"synthetic-secret-canary"}`, "not_authorized", "禁止当前普通用户查询该 Key", true},
		{PlatformSub2API, 401, `{"reason":"TOKEN_EXPIRED","message":"synthetic-secret-canary"}`, "not_authorized", "登录已过期", false},
		{PlatformNewAPI, 200, `{"success":false,"message":"The time range cannot exceed 7 days","private":"synthetic-secret-canary"}`, "not_supported", "最多 7 天", false},
		{PlatformNewAPI, 200, `{"success":false,"message":"Statistics are still being calculated. Try again later."}`, "partial", "仍在计算用量统计", false},
		{PlatformNewAPI, 200, `{"success":false,"message":"Invalid user ID"}`, "not_authorized", "普通用户编号无效", false},
		{PlatformNewAPI, 200, `{"success":false,"message":"Failed to query statistics"}`, "partial", "用量统计查询失败", false},
		{PlatformNewAPI, 200, `{"success":false,"message":"Failed to query rpm/tpm"}`, "partial", "请求速率统计查询失败", false},
		{PlatformNewAPI, 200, `{"success":false,"message":"synthetic-secret-canary"}`, "partial", "具体原因无法安全确认", false},
	} {
		site := &Site{ID: "site", UserID: "user", AdminAccountID: "workspace", Name: "fixture",
			BaseURL: "https://fixture.example.test", Platform: tc.platform,
			Session: &Session{BaseURL: "https://fixture.example.test", Platform: tc.platform, UserID: "1", AccessToken: "synthetic-login"}}
		cache := newFakeSiteCache()
		cache.add(site)
		calls := 0
		client := &http.Client{Transport: aiReadTransport(func(req *http.Request) (*http.Response, error) {
			calls++
			if tc.key && req.URL.Query().Get("api_key_id") != "22" {
				t.Fatal("registered Key was not applied to the failing query")
			}
			return &http.Response{StatusCode: tc.code, Header: http.Header{"Content-Type": {"application/json"}},
				Body: io.NopCloser(strings.NewReader(tc.body)), Request: req}, nil
		})}
		svc := NewService(NewPlatformService(NewHTTPClient(client)), nil, nil, cache)
		query := AIBillingSummaryQuery{SiteID: site.ID, Window: billingTestWindow(t)}
		if tc.key {
			query.KeyID, query.KnownKey = "22", true
		}
		result := svc.ReadAIBillingSummary(t.Context(), "user", "workspace", query, func(context.Context) bool { return true }, make(chan struct{}, 4))
		encoded, _ := json.Marshal(result)
		if result.Status != tc.status || !strings.Contains(result.Reason, tc.reason) || result.HTTPStatus != tc.code ||
			calls != 1 || strings.Contains(string(encoded), "synthetic-secret-canary") {
			t.Fatalf("safe diagnostic lost: %s %d", result.Status, result.HTTPStatus)
		}
	}
}
