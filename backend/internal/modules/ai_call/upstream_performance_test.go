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

func (f *performanceFixtureReader) ReadAIStationPerformance(ctx context.Context, user, workspace string, target upstream.StationPerformanceTarget, allowed func(context.Context) bool, slots chan struct{}) upstream.StationPerformance {
	if user != fixtureOwner.UserID || workspace != fixtureOwner.WorkspaceID || !allowed(ctx) {
		panic("unapproved query")
	}
	f.calls = append(f.calls, target)
	rate := 99.25
	if f.composite {
		return upstream.StationPerformance{Status: "ok", PlatformResults: []upstream.StationPerformance{{SiteID: target.SiteID, Model: target.Model, Platform: "grok", Status: "ok"}, {SiteID: target.SiteID, Model: target.Model, Platform: "openai", Status: "ok"}}}
	}
	return upstream.StationPerformance{SiteID: target.SiteID, GroupName: target.GroupName, Model: target.Model, Adapter: "newapi_perf", Status: "ok", Visibility: "user", Metrics: map[string]upstream.StationMetric{"success_rate": {Value: &rate, Unit: "percent"}}}
}

func TestAIUpstreamPerformanceScopedAndIndependent(t *testing.T) {
	price := newPriceFixture(upstream.PlatformNewAPI)
	price.sites["site"].Settings.PriceAdapter = "off"
	fixture := &performanceFixtureReader{priceFixture: price}
	s, _, mux := fixturePriceService(price)
	s.upstreamRead.sites = fixture
	path := "/api/ai/upstream-performance?groupId=61&model=client&siteId=site&range=24h"
	if w := request(mux, "GET", path, "", fixtureIP, false); w.Code != 403 || len(fixture.calls) != 0 {
		t.Fatal("disabled permission allowed call")
	}
	priceEnable(t, mux)
	for _, invalid := range []struct {
		path, ip string
		status   int
	}{
		{path, wrongIP, 403},
		{"/api/ai/upstream-performance?groupId=61&model=client&siteId=outside&range=24h", fixtureIP, 422},
		{"/api/ai/upstream-performance?groupId=61&model=client&siteId=site&range=unknown", fixtureIP, 422},
	} {
		if w := request(mux, "GET", invalid.path, "", invalid.ip, false); w.Code != invalid.status || len(fixture.calls) != 0 {
			t.Fatalf("invalid request was not rejected: %d", w.Code)
		}
	}
	w := request(mux, "GET", path, "", fixtureIP, false)
	if w.Code != 200 || len(fixture.calls) != 1 || fixture.calls[0].Model != "actual" || fixture.calls[0].GroupName != "vip" {
		t.Fatalf("scope/dedup failed status=%d calls=%d", w.Code, len(fixture.calls))
	}
	var response struct {
		Upstream []upstream.StationPerformance
		Targets  []readTarget
	}
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil || len(response.Upstream) != 1 || len(response.Targets) != 2 {
		t.Fatal("missing scoped result")
	}
	if strings.Contains(w.Body.String(), "synthetic-user") || strings.Contains(w.Body.String(), "outside") {
		t.Fatal("incorrect scope or sensitive output")
	}
}

func TestAIUpstreamPerformanceCompositeResult(t *testing.T) {
	price := newPriceFixture(upstream.PlatformSub2API)
	fixture := &performanceFixtureReader{priceFixture: price, composite: true}
	s, _, mux := fixturePriceService(price)
	s.upstreamRead.sites = fixture
	priceEnable(t, mux)
	w := request(mux, "GET", "/api/ai/upstream-performance?groupId=61&model=client&siteId=site&range=24h", "", fixtureIP, false)
	var response struct{ Upstream []upstream.StationPerformance }
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &response) != nil || len(response.Upstream) != 2 || response.Upstream[0].Platform != "grok" || response.Upstream[1].Platform != "openai" {
		t.Fatal("actual concrete platform rows not preserved")
	}
}
