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

func TestAIUpstreamBillingRejectsUnsafeSourceAndRequiresPermission(t *testing.T) {
	fixture := newPriceFixture(upstream.PlatformSub2API)
	_, _, mux := fixturePriceService(fixture)
	const path = "/api/ai/upstream-billing"
	const body = `{"mode":"records","targets":[{"siteId":"site","startDate":"2026-12-20","endDate":"2026-12-20"}]}`
	if w := request(mux, http.MethodPost, path, body, fixtureIP, false); w.Code != http.StatusForbidden {
		t.Fatalf("未授权的上游账单查询应拒绝，HTTP %d", w.Code)
	}
	priceEnable(t, mux)
	if w := request(mux, http.MethodPost, path, body, fixtureIP, false); w.Code != http.StatusOK || len(fixture.calls) != 0 {
		t.Fatalf("不安全的账单来源不得触发读取，HTTP %d, calls %d", w.Code, len(fixture.calls))
	} else if !strings.Contains(w.Body.String(), "unsafe_source") {
		t.Fatal("不安全来源未说明失败原因")
	}
}

type billingFixture struct {
	*priceFixture
	reads   atomic.Int32
	queries []group_rates.AIHistoryQuery
	revoke  func()
}

func (f *billingFixture) billingSites(_ context.Context, owner chanshui.Owner, name string, _ bool) ([]billingSite, error) {
	if owner != fixtureOwner {
		return nil, nil
	}
	sites := []billingSite{}
	for _, site := range f.sites {
		if name == "" || site.Name == name {
			sites = append(sites, billingSite{ID: site.ID, Name: site.Name, Platform: site.Platform, Enabled: true, Status: "connected"})
		}
	}
	return sites, nil
}

func (f *billingFixture) billingBindings(_ context.Context, owner chanshui.Owner, target billingTarget) ([]billingBinding, error) {
	if owner != fixtureOwner {
		return nil, nil
	}
	if target.AccountID == "637" {
		return []billingBinding{{ID: "binding", SiteID: "site", GroupID: "125", GroupName: "GPT UltraFast", KeyID: "22"}}, nil
	}
	return nil, nil
}

func (f *billingFixture) ReadAIBillingSummary(ctx context.Context, user, workspace string, q upstream.AIBillingSummaryQuery, allowed func(context.Context) bool, _ chan struct{}) upstream.AIBillingSummary {
	f.reads.Add(1)
	if f.revoke != nil {
		f.revoke()
	}
	if user != fixtureOwner.UserID || workspace != fixtureOwner.WorkspaceID || q.SiteID != "site" || q.Model != "test-model" {
		return upstream.AIBillingSummary{Status: "not_authorized"}
	}
	return upstream.AIBillingSummary{Status: "ok", SiteID: "site", Source: "own_upstream_usage", Metrics: map[string]float64{"total_requests": 2}, Window: &q.Window}
}

func (f *billingFixture) AIHistory(_ context.Context, user, workspace string, q group_rates.AIHistoryQuery) (group_rates.AIHistoryPage, error) {
	f.queries = append(f.queries, q)
	if user != fixtureOwner.UserID || workspace != fixtureOwner.WorkspaceID || q.SiteID != "site" || q.GroupID != "125" {
		return group_rates.AIHistoryPage{}, nil
	}
	return group_rates.AIHistoryPage{Page: q.Page, PageSize: q.PageSize, Items: []group_rates.AIHistoryRow{{ID: "rate-one", SiteID: "site", GroupID: "125", GroupName: "GPT UltraFast", Multiplier: 0.2, FirstRecordedAt: time.Now()}}}, nil
}

func TestAIUpstreamBillingBatchCatalogAndHistory(t *testing.T) {
	f := &billingFixture{priceFixture: newPriceFixture(upstream.PlatformSub2API)}
	s, store, mux := fixturePriceService(f.priceFixture)
	s.upstreamRead.bindings, s.upstreamRead.sites = f, f
	s.SetGroupRateHistory(f)
	priceEnable(t, mux)
	const path = "/api/ai/upstream-billing"
	catalog := request(mux, "POST", path, `{"mode":"catalog"}`, fixtureIP, false)
	if catalog.Code != 200 || !strings.Contains(catalog.Body.String(), "summaryContractAvailable") ||
		strings.Contains(catalog.Body.String(), "synthetic-user") || f.reads.Load() != 0 {
		t.Fatal("catalog was not a scope-limited local projection")
	}
	const summary = `{"mode":"summary","targets":[{"siteId":"site","model":"test-model","startDate":"2026-12-20","endDate":"2026-12-20","types":["consumption","error"]},{"siteId":"site","model":"test-model","startDate":"2026-12-20","endDate":"2026-12-20","types":["consumption","error"]}]}`
	w := request(mux, "POST", path, summary, fixtureIP, false)
	var response struct{ Results []billingResult }
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &response) != nil || len(response.Results) != 4 || f.reads.Load() != 1 ||
		response.Results[0].Metrics["total_requests"] != 2 || response.Results[1].Status != "not_supported" ||
		response.Results[2].Index != 1 || response.Results[3].Status != "not_supported" {
		t.Fatalf("bad duplicate/scoped batch: %d %s", w.Code, w.Body.String())
	}
	const history = `{"mode":"rate_history","targets":[{"accountId":"637","page":1}]}`
	w = request(mux, "POST", path, history, fixtureIP, false)
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &response) != nil || len(response.Results) != 1 ||
		len(response.Results[0].History) != 1 || response.Results[0].History[0].Multiplier != 0.2 ||
		len(f.queries) != 1 || f.queries[0].GroupID != "125" || f.reads.Load() != 1 {
		t.Fatalf("local account history not scoped: %d %s", w.Code, w.Body.String())
	}
	unsafe := request(mux, "POST", path, `{"mode":"summary","targets":[{"siteId":"site","keyword":{"field":"key","value":"synthetic-secret"},"startDate":"2026-12-20","endDate":"2026-12-20"}]}`, fixtureIP, false)
	if unsafe.Code != 200 || strings.Contains(unsafe.Body.String(), "synthetic-secret") || f.reads.Load() != 1 {
		t.Fatal("unsafe query was forwarded or echoed")
	}
	f.revoke = func() { store.readAllowed = false }
	w = request(mux, "POST", path, summary, fixtureIP, false)
	if w.Code != 403 || strings.Contains(w.Body.String(), "total_requests") {
		t.Fatal("revoked result was returned")
	}
}
