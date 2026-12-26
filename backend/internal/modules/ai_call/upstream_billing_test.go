package ai_call

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"transithub/backend/internal/modules/chanshui"
	"transithub/backend/internal/modules/group_rates"
	"transithub/backend/internal/modules/upstream"
)

func TestAIUpstreamBillingRecordsUseExistingPermission(t *testing.T) {
	fixture := &billingFixture{priceFixture: newPriceFixture(upstream.PlatformSub2API)}
	s, _, mux := fixturePriceService(fixture.priceFixture)
	s.upstreamRead.bindings, s.upstreamRead.sites = fixture, fixture
	const path = "/api/ai/upstream-query"
	const body = `{"queries":[{"id":"query","type":"usage","view":"request","filters":{"targets":[{"accountId":"637","requestId":"fixture-request","startDate":"2026-12-20","endDate":"2026-12-20","types":["consumption"],"page":2}]}}]}`
	if w := request(mux, http.MethodPost, path, body, fixtureIP, false); w.Code != http.StatusForbidden {
		t.Fatalf("未授权的上游账单查询应拒绝，HTTP %d", w.Code)
	}
	priceEnable(t, mux)
	w := request(mux, http.MethodPost, path, body, fixtureIP, false)
	if w.Code != http.StatusOK || len(fixture.recordQueries) != 1 || !strings.Contains(w.Body.String(), `"actual_cost":0.125`) ||
		!strings.Contains(w.Body.String(), `"nextPage":3`) || !strings.Contains(w.Body.String(), `"matched_records":1`) || !strings.Contains(w.Body.String(), "共用同一 Key") {
		t.Fatalf("已授权账单查询未返回安全记录或续页：%d %s", w.Code, w.Body.String())
	}
	q := fixture.recordQueries[0]
	if q.SiteID != "site" || q.KeyID != "22" || q.GroupID != "" || q.GroupName != "" || q.Group != "" || q.RequestID != "fixture-request" || q.Page != 2 {
		t.Fatal("主站账号关联的站点/Key、请求号或分组范围有误")
	}
	bad := request(mux, http.MethodPost, path, `{"queries":[{"id":"query","type":"usage","view":"records","filters":{"targets":[{"siteId":"site","keyword":{"field":"key","value":"synthetic-secret"}}]}}]}`, fixtureIP, false)
	if bad.Code != 200 || len(fixture.recordQueries) != 1 || strings.Contains(bad.Body.String(), "synthetic-secret") {
		t.Fatal("正文凭据搜索被转发")
	}
}

type billingFixture struct {
	*priceFixture
	reads           atomic.Int32
	batchCalls      atomic.Int32
	bindingReads    int
	siteReads       int
	queries         []group_rates.AIHistoryQuery
	recordQueries   []upstream.AIBillingRecordQuery
	revoke          func()
	summaryUnmapped bool
}

func (f *billingFixture) ReadAIBillingRecordsBatch(ctx context.Context, user, workspace, siteID string, queries []upstream.AIBillingRecordQuery, allowed func(context.Context) bool, slots *upstream.AIReadSlots) []upstream.AIBillingRecords {
	f.batchCalls.Add(1)
	out := make([]upstream.AIBillingRecords, 0, len(queries))
	for _, q := range queries {
		out = append(out, f.ReadAIBillingRecords(ctx, user, workspace, q, allowed, slots))
	}
	return out
}

func (f *billingFixture) ReadAIBillingRecords(ctx context.Context, user, workspace string, q upstream.AIBillingRecordQuery, allowed func(context.Context) bool, slots *upstream.AIReadSlots) upstream.AIBillingRecords {
	if q.PreferNative {
		result := f.ReadAIBillingSummary(ctx, user, workspace, q.AIBillingSummaryQuery, allowed, slots)
		if !f.summaryUnmapped {
			return upstream.AIBillingRecords{AIBillingSummary: result}
		}
	}
	f.recordQueries = append(f.recordQueries, q)
	if q.Kind != "consumption" {
		return upstream.AIBillingRecords{AIBillingSummary: upstream.AIBillingSummary{Status: "not_supported"}}
	}
	next := q.Page + 1
	return upstream.AIBillingRecords{AIBillingSummary: upstream.AIBillingSummary{Status: "partial", SiteID: q.SiteID, Platform: upstream.PlatformSub2API},
		Records:    []map[string]any{{"record_id": "9007199254740993", "actual_cost": json.Number("0.125"), "request_id": "client:fixture-request"}},
		Pagination: &upstream.AIBillingPagination{Page: q.Page, PageSize: 50, PagesRead: 1, Scanned: 50, NextPage: &next, HasMore: true}}
}

func (f *billingFixture) AISiteCatalog(ctx context.Context, user, workspace string) ([]upstream.AISiteCatalogItem, error) {
	f.siteReads++
	return f.priceFixture.AISiteCatalog(ctx, user, workspace)
}
func (f *billingFixture) billingBindings(_ context.Context, owner chanshui.Owner, target billingSelector) ([]billingBinding, error) {
	f.bindingReads++
	if owner != fixtureOwner {
		return nil, nil
	}
	if target.AccountID == "637" {
		return []billingBinding{{ID: "binding", SiteID: "site", GroupID: "125", GroupName: "GPT UltraFast", KeyID: "22"}}, nil
	}
	return nil, nil
}

func (f *billingFixture) ReadAIBillingSummary(ctx context.Context, user, workspace string, q upstream.AIBillingSummaryQuery, allowed func(context.Context) bool, _ *upstream.AIReadSlots) upstream.AIBillingSummary {
	f.reads.Add(1)
	if f.revoke != nil {
		f.revoke()
	}
	if f.summaryUnmapped {
		return upstream.AIBillingSummary{Status: "not_mapped", Platform: upstream.PlatformNewAPI}
	}
	if user != fixtureOwner.UserID || workspace != fixtureOwner.WorkspaceID || q.SiteID != "site" || q.Model != "test-model" {
		return upstream.AIBillingSummary{Status: "not_authorized"}
	}
	return upstream.AIBillingSummary{Status: "ok", SiteID: "site", Source: "own_upstream_usage", Metrics: map[string]float64{"total_requests": 2}, Window: &q.Window}
}

func TestAIBillingSummaryFallbackKeepsExactKeyID(t *testing.T) {
	f := &billingFixture{priceFixture: newPriceFixture(upstream.PlatformNewAPI), summaryUnmapped: true}
	s, _, mux := fixturePriceService(f.priceFixture)
	s.upstreamRead.bindings, s.upstreamRead.sites = f, f
	priceEnable(t, mux)
	w := request(mux, "POST", "/api/ai/upstream-query", `{"queries":[{"id":"query","type":"usage","view":"summary","filters":{"targets":[{"siteId":"site","keyId":"22","group":"vip","startDate":"2026-12-20","endDate":"2026-12-20"}]}}]}`, fixtureIP, false)
	if w.Code != 200 || f.reads.Load() != 1 || len(f.recordQueries) != 1 || f.recordQueries[0].KeyID != "22" || f.recordQueries[0].Group != "vip" || f.recordQueries[0].Mode != "summary" {
		t.Fatal("fallback summary broadened the explicit Key/Group selector")
	}
}

func (f *billingFixture) AIHistory(_ context.Context, user, workspace string, q group_rates.AIHistoryQuery) (group_rates.AIHistoryPage, error) {
	f.queries = append(f.queries, q)
	if user != fixtureOwner.UserID || workspace != fixtureOwner.WorkspaceID || q.SiteID != "site" || q.GroupID != "125" {
		return group_rates.AIHistoryPage{}, nil
	}
	return group_rates.AIHistoryPage{Page: q.Page, PageSize: q.PageSize, Items: []group_rates.AIHistoryRow{{ID: "rate-one", SiteID: "site", GroupID: "125", GroupName: "GPT UltraFast", Multiplier: 0.2, FirstRecordedAt: time.Now()}}}, nil
}

func (f *billingFixture) followTimeline(ctx context.Context, owner chanshui.Owner, job *billingJob) ([]followPoint, error) {
	page, err := f.AIHistory(ctx, owner.UserID, owner.WorkspaceID, group_rates.AIHistoryQuery{SiteID: job.binding.SiteID, GroupID: job.binding.GroupID, Page: job.target.Page, PageSize: job.target.PageSize})
	if err != nil || len(page.Items) == 0 {
		return nil, err
	}
	item := page.Items[0]
	return []followPoint{{Kind: "rate_changed", SiteID: item.SiteID, GroupID: item.GroupID, GroupName: item.GroupName, Multiplier: &item.Multiplier, DetectedAt: item.FirstRecordedAt}}, nil
}

func TestAIUpstreamBillingBatchCatalogAndHistory(t *testing.T) {
	f := &billingFixture{priceFixture: newPriceFixture(upstream.PlatformSub2API)}
	s, store, mux := fixturePriceService(f.priceFixture)
	s.upstreamRead.bindings, s.upstreamRead.sites = f, f
	s.SetGroupRateHistory(f)
	priceEnable(t, mux)
	const path = "/api/ai/upstream-query"
	catalog := request(mux, "POST", path, `{"queries":[{"id":"query","type":"catalog","view":"sites","filters":{}}]}`, fixtureIP, false)
	if catalog.Code != 200 || !strings.Contains(catalog.Body.String(), "siteId") ||
		strings.Contains(catalog.Body.String(), "synthetic-user") || f.reads.Load() != 0 {
		t.Fatal("catalog was not a scope-limited local projection")
	}
	const summary = `{"queries":[{"id":"query","type":"usage","view":"summary","filters":{"targets":[{"siteId":"site","model":"test-model","startDate":"2026-12-20","endDate":"2026-12-20","types":["consumption","error"]},{"siteId":"site","model":"test-model","startDate":"2026-12-20","endDate":"2026-12-20","types":["consumption","error"]}]}}]}`
	w := request(mux, "POST", path, summary, fixtureIP, false)
	var response struct{ Results []billingResult }
	if w.Code != 200 || json.Unmarshal(func() json.RawMessage { value, _ := queryValue(w); return value }(), &response.Results) != nil || len(response.Results) != 4 || f.reads.Load() != 1 ||
		response.Results[0].Metrics["total_requests"] != 2 || response.Results[1].Status != "not_supported" ||
		response.Results[2].Index != 1 || response.Results[3].Status != "not_supported" {
		t.Fatalf("bad duplicate/scoped batch: %d %s", w.Code, w.Body.String())
	}
	const history = `{"queries":[{"id":"query","type":"rate","view":"history","filters":{"targets":[{"accountId":"637","page":1}]}}]}`
	w = request(mux, "POST", path, history, fixtureIP, false)
	if w.Code != 200 || json.Unmarshal(func() json.RawMessage { value, _ := queryValue(w); return value }(), &response.Results) != nil || len(response.Results) != 1 ||
		len(response.Results[0].History) != 1 || response.Results[0].History[0].Multiplier != 0.2 ||
		len(f.queries) != 1 || f.queries[0].GroupID != "125" || f.reads.Load() != 1 {
		t.Fatalf("local account history not scoped: %d %s", w.Code, w.Body.String())
	}
	unsafe := request(mux, "POST", path, `{"queries":[{"id":"query","type":"usage","view":"summary","filters":{"targets":[{"siteId":"site","keyword":{"field":"key","value":"synthetic-secret"},"startDate":"2026-12-20","endDate":"2026-12-20"}]}}]}`, fixtureIP, false)
	if unsafe.Code != 200 || strings.Contains(unsafe.Body.String(), "synthetic-secret") || f.reads.Load() != 1 {
		t.Fatal("unsafe query was forwarded or echoed")
	}
	f.revoke = func() { store.readAllowed = false }
	w = request(mux, "POST", path, summary, fixtureIP, false)
	if w.Code != 403 || strings.Contains(w.Body.String(), "total_requests") {
		t.Fatal("revoked result was returned")
	}
}

func TestAIBillingBatchReusesBusinessBindingAcrossFilters(t *testing.T) {
	f := &billingFixture{priceFixture: newPriceFixture(upstream.PlatformSub2API)}
	s, _, mux := fixturePriceService(f.priceFixture)
	s.upstreamRead.bindings, s.upstreamRead.sites = f, f
	priceEnable(t, mux)
	w := request(mux, "POST", "/api/ai/upstream-query", `{"queries":[{"id":"query","type":"usage","view":"request","filters":{"targets":[{"siteName":"fixture","accountId":"637","requestId":"first-request","types":["consumption"],"startDate":"2026-12-20","endDate":"2026-12-20"},{"siteName":"fixture","accountId":"637","requestId":"second-request","types":["consumption"],"startDate":"2026-12-20","endDate":"2026-12-20"},{"siteName":"fixture","accountId":"637","requestId":"first-request","types":["consumption"],"startDate":"2026-12-20","endDate":"2026-12-20"}]}}]}`, fixtureIP, false)
	var response struct{ Results []billingResult }
	if w.Code != 200 || json.Unmarshal(func() json.RawMessage { value, _ := queryValue(w); return value }(), &response.Results) != nil || len(response.Results) != 3 || len(f.recordQueries) != 2 {
		t.Fatalf("distinct request filters or duplicate output lost: HTTP %d", w.Code)
	}
	if f.bindingReads != 1 || f.siteReads != 1 {
		t.Fatalf("same business identity was resolved %d times (site %d times)", f.bindingReads, f.siteReads)
	}
	for _, q := range f.recordQueries {
		if q.SiteID != "site" || q.KeyID != "22" || q.GroupID != "" || q.GroupName != "" || q.Group != "" {
			t.Fatal("account query must use only the registered Key ID")
		}
	}
	if f.recordQueries[0].RequestID != "first-request" || f.recordQueries[1].RequestID != "second-request" {
		t.Fatal("request conditions lost")
	}
}

func TestAIBillingMainRequestToUpstream(t *testing.T) {
	s, _, _, mux := mainFixtureService()
	f := &billingFixture{priceFixture: newPriceFixture(upstream.PlatformSub2API)}
	s.upstreamRead.sites, s.upstreamRead.bindings = f, f
	mainEnable(t, mux, `{"workspaceId":"fixture-workspace","mainReadEnabled":true,"mainReadDetailsEnabled":true,"upstreamReadEnabled":true,"allowedIp":"192.0.2.10"}`)
	w := request(mux, "POST", "/api/ai/main-query", `{"queries":[{"id":"usage","type":"usage","view":"details","filters":{"request_id":"main-fixture-request"}}]}`, fixtureIP, false)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"upstream_request_id":"fixture-request"`) || !strings.Contains(w.Body.String(), `"account_id":637`) {
		t.Fatal("fixed main contract did not expose the direct upstream ID and account")
	}
	w = request(mux, "POST", "/api/ai/upstream-query", `{"queries":[{"id":"query","type":"usage","view":"request","filters":{"targets":[{"accountId":"637","requestId":"fixture-request","types":["consumption"],"startDate":"2026-12-20","endDate":"2026-12-20"}]}}]}`, fixtureIP, false)
	if w.Code != 200 || len(f.recordQueries) != 1 || f.recordQueries[0].SiteID != "site" ||
		f.recordQueries[0].KeyID != "22" || !strings.Contains(w.Body.String(), `"request_id":"client:fixture-request"`) {
		t.Fatal("main request was not passed through the existing upstream binding")
	}
}

func TestAIBillingCoveredAmountsRemainExact(t *testing.T) {
	result := projectBillingRecords("summary", "refund", upstream.AIBillingRecords{
		AIBillingSummary: upstream.AIBillingSummary{Status: "partial"},
		Pagination:       &upstream.AIBillingPagination{Page: 1, PageSize: 2, PagesRead: 1, HasMore: true},
		Records:          []map[string]any{{"quota": json.Number("9007199254740993")}, {"quota": json.Number("2")}},
	})
	if result.PageTotals["quota"] != json.Number("9007199254740995") || result.Pagination.Complete == nil || *result.Pagination.Complete ||
		result.Records != nil || len(result.Metrics) != 0 {
		t.Fatal("partial exact page totals were rounded or misrepresented as a complete summary")
	}
}

func TestAIUpstreamBillingCombinesOuterQueryItems(t *testing.T) {
	fixture := &billingFixture{priceFixture: newPriceFixture(upstream.PlatformSub2API)}
	s, _, mux := fixturePriceService(fixture.priceFixture)
	s.upstreamRead.bindings, s.upstreamRead.sites = fixture, fixture
	priceEnable(t, mux)
	w := request(mux, "POST", "/api/ai/upstream-query", `{"queries":[{"id":"a","type":"usage","view":"records","filters":{"targets":[{"accountId":"637","startDate":"2026-12-20","endDate":"2026-12-20"}]}},{"id":"b","type":"usage","view":"request","filters":{"targets":[{"accountId":"637","requestId":"fixture-request","types":["consumption"],"startDate":"2026-12-20","endDate":"2026-12-20"}]}}]}`, fixtureIP, false)
	var response struct{ Results []mainQueryResult }
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &response) != nil || len(response.Results) != 2 || len(response.Results[0].Data) != 1 || len(response.Results[1].Data) != 1 || fixture.batchCalls.Load() != 1 || len(fixture.recordQueries) != 2 || fixture.bindingReads != 1 {
		t.Fatal("outer query items failed to share the single site page planner")
	}
}
