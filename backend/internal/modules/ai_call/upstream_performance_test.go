package ai_call

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"transithub/backend/internal/modules/upstream"
)

type performanceFixtureReader struct {
	*priceFixture
	calls     []upstream.StationPerformanceTarget
	composite bool
}

func (f *performanceFixtureReader) ReadAIStationPerformance(ctx context.Context, user, workspace string, target upstream.StationPerformanceTarget, allowed func(context.Context) bool, slots *upstream.AIReadSlots) upstream.StationPerformance {
	if user != fixtureOwner.UserID || workspace != fixtureOwner.WorkspaceID || !allowed(ctx) {
		panic("unapproved query")
	}
	f.calls = append(f.calls, target)
	rate := 99.25
	model := ""
	if len(target.Models) > 0 {
		model = target.Models[0]
	}
	if f.composite {
		return upstream.StationPerformance{Status: "ok", PlatformResults: []upstream.StationPerformance{{SiteID: target.SiteID, Model: model, Platform: "grok", Status: "ok"}, {SiteID: target.SiteID, Model: model, Platform: "openai", Status: "ok"}}}
	}
	return upstream.StationPerformance{SiteID: target.SiteID, GroupName: "station-other-group", Model: model, Adapter: "newapi_perf", Status: "ok", Visibility: "user", Metrics: map[string]upstream.StationMetric{"success_rate": {Value: &rate, Unit: "percent"}}}
}

func TestAIUpstreamPerformanceScopedAndIndependent(t *testing.T) {
	price := newPriceFixture(upstream.PlatformSub2API)
	fixture := &performanceFixtureReader{priceFixture: price}
	s, _, mux := fixturePriceService(price)
	s.upstreamRead.sites = fixture
	filters := map[string]any{"siteIds": []string{"site"}, "models": []string{"actual"}, "range": "24h"}
	if w := queryUpstream(mux, "performance", "site", filters, fixtureIP); w.Code != 403 || len(fixture.calls) != 0 {
		t.Fatal("unpermitted station performance")
	}
	priceEnable(t, mux)
	for _, invalid := range []map[string]any{{"siteIds": []string{"outside"}, "range": "24h"}, {"siteIds": []string{"site"}, "range": "unknown"}} {
		w := queryUpstream(mux, "performance", "site", invalid, fixtureIP)
		_, status := queryValue(w)
		if w.Code != 200 || status != "invalid" || len(fixture.calls) != 0 {
			t.Fatal("invalid target reached reader")
		}
	}
	w := queryUpstream(mux, "performance", "site", filters, fixtureIP)
	value, status := queryValue(w)
	var rows []upstream.StationPerformance
	if w.Code != 200 || status != "ok" || json.Unmarshal(value, &rows) != nil || len(rows) != 1 || len(fixture.calls) != 1 || fixture.calls[0].Models[0] != "actual" {
		t.Fatal("site model not read")
	}
	if strings.Contains(w.Body.String(), "synthetic-user") {
		t.Fatal("credential escaped")
	}
}

func TestAIUpstreamPerformanceCompositeResult(t *testing.T) {
	price := newPriceFixture(upstream.PlatformSub2API)
	fixture := &performanceFixtureReader{priceFixture: price, composite: true}
	s, _, mux := fixturePriceService(price)
	s.upstreamRead.sites = fixture
	priceEnable(t, mux)
	w := queryUpstream(mux, "performance", "site", map[string]any{"siteIds": []string{"site"}, "range": "24h"}, fixtureIP)
	value, _ := queryValue(w)
	var rows []upstream.StationPerformance
	if w.Code != 200 || json.Unmarshal(value, &rows) != nil || len(rows) != 2 || rows[0].Platform != "grok" || rows[1].Platform != "openai" {
		t.Fatal("concrete platform rows lost")
	}
}
