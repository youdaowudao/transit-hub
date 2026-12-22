package upstream

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestAIBillingKeyMask(t *testing.T) {
	for raw, want := range map[string]string{
		"abcdsyntheticwxyz":  "abcd********wxyz",
		"abcd****wxyz":       "abcd********wxyz",
		"12345678":           "********",
		"ab****cd":           "********",
		"too-long******wxyz": "********",
		"\nsynthetic\n":      "********",
		"":                   "",
	} {
		if got := MaskAIKey(raw); got != want {
			t.Fatal("Key mask did not preserve the permitted display shape")
		}
	}
}

func TestAIBillingBatchSharesPagesAcrossBindingsAndPageBudgets(t *testing.T) {
	calls := 0
	svc := billingRecordFixture(PlatformSub2API, func(r *http.Request) (int, string) {
		calls++
		page := r.URL.Query().Get("page")
		return 200, fmt.Sprintf(`{"code":0,"data":{"page":%s,"page_size":1,"total":3,"items":[{"id":%s,"api_key_id":22,"group_id":125,"model":"fixture-model","actual_cost":1,"created_at":"2026-12-20T02:30:00Z","api_key":{"id":22,"key":"abcdsyntheticwxyz","name":"fixture-12345678901234567890123456"},"synthetic_unknown_field":"synthetic-private"}]}}`, page, page)
	})
	q := AIBillingRecordQuery{AIBillingSummaryQuery: AIBillingSummaryQuery{SiteID: "site", KeyID: "22", Group: "125"}, Mode: "records", Kind: "consumption", PageSize: 1, MaxPages: 1}
	first, second := q, q
	first.BindingID = "12345678901234567890123456"
	second.BindingID = "98765432109876543210987654"
	second.MaxPages = 3
	rows := svc.ReadAIBillingRecordsBatch(t.Context(), "user", "workspace", "site", []AIBillingRecordQuery{first, second}, func(context.Context) bool { return true }, NewAIReadSlots())
	if len(rows) != 2 || calls != 3 || len(rows[0].Records) != 1 || len(rows[1].Records) != 3 || rows[0].Pagination.Complete || !rows[1].Pagination.Complete {
		t.Fatalf("page sharing failed: calls=%d", calls)
	}
	keyA, _ := rows[0].Records[0]["api_key"].(map[string]any)
	keyB, _ := rows[1].Records[0]["api_key"].(map[string]any)
	if keyA["name"] != "fixture-12345678901234567890123456" || keyB["name"] != nil {
		t.Fatal("shared native page must project the Key name independently for each binding")
	}
	raw, _ := json.Marshal(rows)
	if strings.Contains(string(raw), "abcdsyntheticwxyz") || strings.Contains(string(raw), "synthetic_unknown_field") || strings.Contains(string(raw), "synthetic-private") {
		t.Fatal("raw or unknown information escaped")
	}
}

func billingRecordFixture(platform Platform, handler func(*http.Request) (int, string)) *Service {
	site := &Site{ID: "site", UserID: "user", AdminAccountID: "workspace", Name: "fixture",
		BaseURL: "https://fixture.example.test", Platform: platform, RechargeRate: 2,
		Session: &Session{BaseURL: "https://fixture.example.test", Platform: platform, UserID: "1", AccessToken: "synthetic-login"}}
	cache := newFakeSiteCache()
	cache.add(site)
	client := &http.Client{Transport: aiReadTransport(func(req *http.Request) (*http.Response, error) {
		status, body := handler(req)
		return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
	})}
	return NewService(NewPlatformService(NewHTTPClient(client)), nil, nil, cache)
}

func readBillingFixture(t *testing.T, svc *Service, q AIBillingRecordQuery) AIBillingRecords {
	t.Helper()
	return svc.ReadAIBillingRecords(t.Context(), "user", "workspace", q, func(context.Context) bool { return true }, NewAIReadSlots())
}

func TestAIBillingRecordsSUBRequestPaginationAndStableDetail(t *testing.T) {
	calls := 0
	const matching = `{"id":9007199254740993,"request_id":"client:fixture-request","api_key_id":22,"group_id":125,"model":"fixture-model","created_at":"2026-12-20T02:30:00Z","actual_cost":0.125,"input_tokens":17,"api_key":{"id":22,"name":"fixture","key":"abcdsyntheticwxyz","access_token":"synthetic-secret-token"},"user_agent":"synthetic-private-body"}`
	svc := billingRecordFixture(PlatformSub2API, func(r *http.Request) (int, string) {
		calls++
		if r.Method != "GET" || r.URL.Host != "fixture.example.test" || r.Header.Get("Authorization") != "Bearer synthetic-login" {
			t.Fatal("ordinary scoped GET required")
		}
		if r.URL.Path == "/api/v1/usage/9007199254740993" {
			return 200, `{"code":0,"data":` + matching + `}`
		}
		q := r.URL.Query()
		if r.URL.Path != "/api/v1/usage" || q.Get("api_key_id") != "22" || q.Get("group_id") != "125" ||
			q.Get("model") != "fixture-model" || q.Get("start_date") != "2026-12-20" || q.Get("end_date") != "2026-12-20" || q.Get("request_id") != "" {
			t.Fatal("SUB query lost native scope or sent unsupported request_id")
		}
		if q.Get("page") == "1" {
			return 200, `{"code":0,"data":{"total":2,"page":1,"page_size":1,"items":[{"id":3,"request_id":"another-request","api_key_id":22,"group_id":125,"model":"fixture-model","created_at":"2026-12-20T02:30:01Z","actual_cost":1}]}}`
		}
		return 200, `{"code":0,"data":{"total":2,"page":2,"page_size":1,"items":[` + matching + `]}}`
	})
	q := AIBillingRecordQuery{AIBillingSummaryQuery: AIBillingSummaryQuery{SiteID: "site", KeyID: "22", Group: "125", Model: "fixture-model", Window: billingTestWindow(t)}, Mode: "request", Kind: "consumption", RequestID: "fixture-request", PageSize: 1, MaxPages: 1}
	first := readBillingFixture(t, svc, q)
	if first.Status != "partial" || len(first.Records) != 0 || first.Pagination.NextPage == nil || *first.Pagination.NextPage != 2 || first.Pagination.Complete {
		t.Fatal("first page must not assert absence before the remaining page is read")
	}
	q.MaxPages = 2
	got := readBillingFixture(t, svc, q)
	encoded, _ := json.Marshal(got)
	if got.Status != "ok" || !got.Pagination.Complete || got.Pagination.Scanned != 2 || len(got.Records) != 1 ||
		got.Records[0]["record_id"] != "9007199254740993" || !strings.Contains(string(encoded), "abcd********wxyz") ||
		strings.Contains(string(encoded), "abcdsyntheticwxyz") || strings.Contains(string(encoded), "synthetic-secret-token") || strings.Contains(string(encoded), "synthetic-private-body") {
		t.Fatal("request lookup lost an exact record or leaked a credential/body")
	}
	detail := readBillingFixture(t, svc, AIBillingRecordQuery{AIBillingSummaryQuery: AIBillingSummaryQuery{SiteID: "site"}, Mode: "record", Kind: "consumption", RecordID: "9007199254740993"})
	if detail.Status != "ok" || len(detail.Records) != 1 || !detail.Pagination.Complete || calls != 4 {
		t.Fatal("a stable native record ID must be read directly without requiring time filters")
	}
}

func TestAIBillingRecordsNewAPIExactTokenAndRefund(t *testing.T) {
	calls := 0
	svc := billingRecordFixture(PlatformNewAPI, func(r *http.Request) (int, string) {
		calls++
		if r.URL.Path == "/api/status" {
			if r.Header.Get("Authorization") != "" {
				t.Fatal("public conversion settings must never receive login")
			}
			return 200, `{"success":true,"data":{"quota_per_unit":500000,"quota_display_type":"USD"}}`
		}
		q := r.URL.Query()
		if r.URL.Path != "/api/log/self" || q.Get("type") != "6" || q.Get("group") != "vip" || q.Get("request_id") != "fixture-request" ||
			q.Get("token_name") != "" || q.Get("token_id") != "" || q.Get("p") != "1" {
			t.Fatal("NewAPI native type/request/group scope or historical Key fallback was incorrect")
		}
		return 200, `{"success":true,"data":{"page":1,"page_size":2,"total":2,"items":[{"id":1,"type":6,"token_id":44,"token_name":"older-name","request_id":"fixture-request","group":"vip","model_name":"fixture-model","created_at":1797732000,"quota":10000,"other":"{\"stream_status\":{\"status\":\"error\",\"end_reason\":\"client_gone\",\"response_status\":\"completed\",\"end_error\":\"synthetic-private-body\"}}"},{"id":2,"type":6,"token_id":45,"request_id":"fixture-request","group":"vip","model_name":"fixture-model","created_at":1797732000,"quota":99999,"content":"synthetic-private-body"}]}}`
	})
	q := AIBillingRecordQuery{AIBillingSummaryQuery: AIBillingSummaryQuery{SiteID: "site", KeyID: "44", Group: "vip"}, Mode: "request", Kind: "refund", RequestID: "fixture-request", PageSize: 2}
	got := readBillingFixture(t, svc, q)
	encoded, _ := json.Marshal(got)
	if got.Status != "ok" || len(got.Records) != 1 || !got.Pagination.Complete || got.Records[0]["quota"] != json.Number("10000") ||
		got.Records[0]["display_id"] != "1" || got.Records[0]["record_id"] != nil || got.AmountBasis.QuotaPerUnit == nil ||
		strings.Contains(string(encoded), "synthetic-private-body") || !strings.Contains(string(encoded), "client_gone") || calls != 2 {
		t.Fatal("refund lookup, historical Key identity, exact quota or safe stream result failed")
	}
	q.Mode, q.RecordID = "record", "1"
	if result := readBillingFixture(t, svc, q); result.Status != "not_supported" || calls != 2 {
		t.Fatal("display sequence must not be used as a native single-record ID")
	}
}

func TestAIBillingRecordsErrorViewAndInvalidFilter(t *testing.T) {
	calls := 0
	svc := billingRecordFixture(PlatformSub2API, func(r *http.Request) (int, string) {
		calls++
		switch r.URL.Path {
		case "/api/v1/usage/errors/42":
			return 200, `{"code":0,"data":{"id":42,"created_at":"2026-12-20T02:30:00Z","status_code":502,"upstream_status_code":503,"category":"upstream","model":"fixture-model","message":"synthetic-private","error_body":"synthetic-secret"}}`
		case "/api/v1/usage/errors":
			return 403, `{"message":"Error requests view is disabled"}`
		default:
			t.Fatal("unexpected native error path")
			return 500, "{}"
		}
	})
	q := AIBillingRecordQuery{AIBillingSummaryQuery: AIBillingSummaryQuery{SiteID: "site"}, Mode: "record", Kind: "error", RecordID: "42"}
	got := readBillingFixture(t, svc, q)
	encoded, _ := json.Marshal(got)
	if got.Status != "ok" || len(got.Records) != 1 || got.Records[0]["upstream_status_code"] != json.Number("503") || strings.Contains(string(encoded), "synthetic-secret") || strings.Contains(string(encoded), "synthetic-private") {
		t.Fatal("error record must expose safe diagnostics only")
	}
	q.Mode, q.RecordID = "records", ""
	if got := readBillingFixture(t, svc, q); got.Status != "not_supported" || got.RemoteReason != "USER_ERROR_VIEW_DISABLED" {
		t.Fatal("error view permission must be distinguishable")
	}
	q.Kind = "refund"
	if got := readBillingFixture(t, svc, q); got.Status != "not_supported" || calls != 2 {
		t.Fatal("unsupported SUB refund must not query a different type")
	}
	q.Kind, q.Mode, q.RequestID = "consumption", "request", "sk-synthetic-key"
	q.Window = AIQueryWindow{From: time.Now().Add(-time.Hour), To: time.Now()}
	if got := readBillingFixture(t, svc, q); got.Status != "not_supported" || calls != 2 {
		t.Fatal("credential-shaped request ID must not be forwarded")
	}
}

func TestAIBillingRecordsRepeatedPageIsNotCountedTwice(t *testing.T) {
	calls := 0
	svc := billingRecordFixture(PlatformSub2API, func(r *http.Request) (int, string) {
		calls++
		return 200, `{"code":0,"data":{"total":3,"page_size":1,"items":[{"id":19,"request_id":"fixture-request","created_at":"2026-12-20T02:30:00Z","actual_cost":0.125}]}}`
	})
	got := readBillingFixture(t, svc, AIBillingRecordQuery{AIBillingSummaryQuery: AIBillingSummaryQuery{SiteID: "site"}, Mode: "records", Kind: "consumption", PageSize: 1, MaxPages: 3})
	if calls != 2 || got.Status != "partial" || len(got.Records) != 1 || got.Pagination.Complete || got.Pagination.NextPage == nil || *got.Pagination.NextPage != 2 {
		t.Fatal("repeated upstream page must not double count the charge")
	}
}

func TestAIBillingSummaryUsesExactHistoricalKeyAndHour(t *testing.T) {
	window := billingTestWindow(t)
	newAPIcalls := 0
	newAPI := billingRecordFixture(PlatformNewAPI, func(r *http.Request) (int, string) {
		newAPIcalls++
		if r.URL.Path == "/api/status" {
			return 200, `{"success":true,"data":{"quota_per_unit":500000,"quota_display_type":"USD"}}`
		}
		if r.URL.Path != "/api/log/self" || r.URL.Query().Get("type") != "2" || r.URL.Query().Get("token_name") != "" {
			t.Fatal("exact historic Key ID must not use the current-name aggregate")
		}
		at := window.From.Unix() + 1
		return 200, fmt.Sprintf(`{"success":true,"data":{"total":3,"page":1,"page_size":50,"items":[{"id":1,"type":2,"token_id":22,"token_name":"old-name","quota":10,"created_at":%d},{"id":2,"type":2,"token_id":22,"token_name":"new-name","quota":20,"created_at":%d},{"id":3,"type":2,"token_id":23,"token_name":"new-name","quota":999,"created_at":%d}]}}`, at, at, at)
	})
	got := readBillingFixture(t, newAPI, AIBillingRecordQuery{AIBillingSummaryQuery: AIBillingSummaryQuery{SiteID: "site", KeyID: "22", Window: window}, Mode: "summary", Kind: "consumption", PreferNative: true})
	if newAPIcalls != 2 || got.Status != "ok" || len(got.Records) != 2 || !got.Pagination.Complete || got.Records[0]["quota"] != json.Number("10") || got.Records[1]["quota"] != json.Number("20") {
		t.Fatal("exact historical Key ID summary missed renamed records or included a different same-name Key")
	}
	subCalls := 0
	sub := billingRecordFixture(PlatformSub2API, func(r *http.Request) (int, string) {
		subCalls++
		if r.URL.Path != "/api/v1/usage" || r.URL.Query().Get("start_date") != "2026-12-20" || r.URL.Query().Get("end_date") != "2026-12-20" {
			t.Fatal("precise hour must use covered native date and local timestamp checks")
		}
		return 200, `{"code":0,"data":{"total":2,"items":[{"id":1,"created_at":"2026-12-20T02:30:00Z","actual_cost":0.125},{"id":2,"created_at":"2026-12-20T03:30:00Z","actual_cost":1}]}}`
	})
	from, _ := time.Parse(time.RFC3339, "2026-12-20T02:00:00Z")
	hour := AIQueryWindow{From: from, To: from.Add(time.Hour), Timezone: window.Timezone}
	got = readBillingFixture(t, sub, AIBillingRecordQuery{AIBillingSummaryQuery: AIBillingSummaryQuery{SiteID: "site", Window: hour}, Mode: "summary", Kind: "consumption", PreferNative: true})
	if subCalls != 1 || got.Status != "ok" || !got.Pagination.Complete || len(got.Records) != 1 || got.Records[0]["actual_cost"] != json.Number("0.125") {
		t.Fatal("hour summary widened to a date or refused a supported local timestamp filter")
	}
}

func TestAIBillingRequestUnmatchedDuplicatePageAndBoundGroup(t *testing.T) {
	calls := 0
	sub := billingRecordFixture(PlatformSub2API, func(r *http.Request) (int, string) {
		calls++
		ids := "1,2"
		if r.URL.Query().Get("page") == "2" {
			ids = "2,3"
		}
		parts := strings.Split(ids, ",")
		return 200, fmt.Sprintf(`{"code":0,"data":{"total":4,"items":[{"id":%s,"request_id":"unrelated","created_at":"2026-12-20T02:30:00Z"},{"id":%s,"request_id":"unrelated","created_at":"2026-12-20T02:30:00Z"}]}}`, parts[0], parts[1])
	})
	got := readBillingFixture(t, sub, AIBillingRecordQuery{AIBillingSummaryQuery: AIBillingSummaryQuery{SiteID: "site", Window: billingTestWindow(t)}, Mode: "request", Kind: "consumption", RequestID: "target", PageSize: 2, MaxPages: 2})
	if calls != 2 || got.Pagination.Complete || got.Status != "partial" || len(got.Records) != 0 {
		t.Fatal("overlapping nonmatching native rows must invalidate complete no-match")
	}
	newAPI := billingRecordFixture(PlatformNewAPI, func(r *http.Request) (int, string) { t.Fatal("unsafe binding was transmitted"); return 500, "{}" })
	got = readBillingFixture(t, newAPI, AIBillingRecordQuery{AIBillingSummaryQuery: AIBillingSummaryQuery{SiteID: "site", KeyID: "22", BindingGroupName: "sk-synthetic-group"}, Mode: "records", Kind: "consumption"})
	encoded, _ := json.Marshal(got)
	if got.Status != "not_supported" || strings.Contains(string(encoded), "sk-synthetic-group") {
		t.Fatal("binding group bypassed safe selection")
	}
}

func TestAIBillingAmbiguousRequestAndPageBudget(t *testing.T) {
	svc := billingRecordFixture(PlatformNewAPI, func(r *http.Request) (int, string) {
		if r.URL.Path == "/api/status" {
			return 200, `{"success":true,"data":{"quota_per_unit":500000}}`
		}
		return 200, `{"success":true,"data":{"total":2,"items":[{"id":1,"type":2,"request_id":"fixture-request","quota":10,"created_at":1797732000},{"id":2,"type":2,"request_id":"fixture-request","quota":20,"created_at":1797732000}]}}`
	})
	q := AIBillingRecordQuery{AIBillingSummaryQuery: AIBillingSummaryQuery{SiteID: "site"}, Mode: "record", Kind: "consumption", RequestID: "fixture-request"}
	got := readBillingFixture(t, svc, q)
	if got.Status != "partial" || len(got.Records) != 2 || !got.Pagination.Complete || !strings.Contains(got.FilterNote, "多笔") {
		t.Fatal("exact request ID matching multiple records must retain and explicitly identify all candidates")
	}
	q.ReservePage = func(int) bool { return false }
	got = readBillingFixture(t, svc, q)
	if got.Status != "partial" || len(got.Records) != 0 || got.Pagination.PagesRead != 0 || got.Pagination.NextPage == nil || *got.Pagination.NextPage != 1 {
		t.Fatal("shared output budget must preserve the unconsumed page for continuation")
	}
}

func TestAIBillingSummaryOldGroupNameBinding(t *testing.T) {
	calls := 0
	svc := billingRecordFixture(PlatformSub2API, func(r *http.Request) (int, string) {
		calls++
		if r.URL.Path != "/api/v1/usage" || r.URL.Query().Get("api_key_id") != "22" || r.URL.Query().Get("group_id") != "" {
			t.Fatal("name-only legacy binding must use the closest native scoped list")
		}
		return 200, `{"code":0,"data":{"total":2,"items":[{"id":1,"api_key_id":22,"group":{"name":"old-group"},"created_at":"2026-12-20T02:30:00Z","actual_cost":0.125},{"id":2,"api_key_id":22,"group":{"name":"other-group"},"created_at":"2026-12-20T02:30:00Z","actual_cost":1}]}}`
	})
	q := AIBillingRecordQuery{AIBillingSummaryQuery: AIBillingSummaryQuery{SiteID: "site", KeyID: "22", BindingGroupName: "old-group", Window: billingTestWindow(t)}, Mode: "summary", Kind: "consumption", PreferNative: true}
	got := readBillingFixture(t, svc, q)
	if calls != 1 || got.Status != "ok" || !got.Pagination.Complete || len(got.Records) != 1 || got.Records[0]["actual_cost"] != json.Number("0.125") {
		t.Fatal("legacy group-name-only account summary must preserve the registered group scope")
	}
}

func TestAIUsageBreakdownReadsOnlySelectedNativeViews(t *testing.T) {
	calls := 0
	svc := billingRecordFixture(PlatformSub2API, func(r *http.Request) (int, string) {
		calls++
		query := r.URL.Query()
		if r.URL.Path != "/api/v1/usage/dashboard/snapshot-v2" || query.Get("include_trend") != "false" || query.Get("include_model_stats") != "true" || query.Get("include_group_stats") != "true" || query.Get("api_key_id") != "22" || query.Get("group_id") != "125" || query.Get("model") != "fixture-model" {
			t.Fatal("usage breakdown did not preserve the selected native filters")
		}
		return 200, `{"code":0,"data":{"start_date":"2026-12-20","end_date":"2026-12-20","models":[{"model":"fixture-model","requests":4,"cost":1,"actual_cost":0.5,"access_token":"synthetic-private-body"}],"groups":[{"group_id":125,"group_name":"fixture-group","requests":4,"actual_cost":0.5}]}}`
	})
	result := svc.ReadAIUsageBreakdown(t.Context(), "user", "workspace", "site", billingTestWindow(t), []string{"models", "groups"}, "fixture-model", "125", "22", func(context.Context) bool { return true }, NewAIReadSlots())
	encoded, _ := json.Marshal(result)
	if calls != 1 || result.Status != "ok" || len(result.Trend) != 0 || len(result.Models) != 1 || len(result.Groups) != 1 || strings.Contains(string(encoded), "synthetic-private-body") {
		t.Fatal("selected native aggregate views were not independently projected")
	}
}
