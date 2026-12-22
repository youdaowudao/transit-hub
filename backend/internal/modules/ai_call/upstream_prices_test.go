package ai_call

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"transithub/backend/internal/modules/chanshui"
	"transithub/backend/internal/modules/dashboard"
	"transithub/backend/internal/modules/upstream"
	"transithub/backend/internal/shared/businesstime"
)

type priceFixture struct {
	groups         []upstream.AdminGroupInfo
	accounts       []upstream.AdminGroupAccountInfo
	bindings       []safeBinding
	sites          map[string]*upstream.Site
	paths          map[string]string
	readErrors     map[string]error
	calls          []string
	mainGroupReads int
	catalogReads   int
	mu             sync.Mutex
	onRead         func(context.Context, *upstream.Site, string) error
	onCatalog      func()
}

func (f *priceFixture) StoredSession(_ context.Context, user, workspace string) (upstream.Session, bool, error) {
	if user != fixtureOwner.UserID || workspace != fixtureOwner.WorkspaceID {
		return upstream.Session{}, false, nil
	}
	return upstream.Session{BaseURL: "https://main.example.test", Platform: upstream.PlatformSub2API, AccessToken: "synthetic-user"}, true, nil
}
func (f *priceFixture) FetchAdminAllGroupsContext(_ context.Context, _ upstream.Session) ([]upstream.AdminGroupInfo, error) {
	f.mainGroupReads++
	return f.groups, nil
}
func (f *priceFixture) ListAdminGroupAccountsContext(_ context.Context, _ upstream.Session, group upstream.AdminGroupInfo) ([]upstream.AdminGroupAccountInfo, error) {
	if group.ID != "61" {
		return nil, errors.New("unexpected group")
	}
	return f.accounts, nil
}
func (f *priceFixture) scopedBindings(_ context.Context, owner chanshui.Owner, ids []string) ([]safeBinding, error) {
	if owner != fixtureOwner || len(ids) != 2 || ids[0] != "1" || ids[1] != "2" {
		return nil, errors.New("unexpected scope")
	}
	return f.bindings, nil
}
func (f *priceFixture) siteReadConfig(_ context.Context, owner chanshui.Owner, id string) (priceSiteConfig, error) {
	if owner != fixtureOwner || f.sites[id] == nil {
		return priceSiteConfig{}, errors.New("not found")
	}
	return priceConfig(f.sites[id]), nil
}
func (f *priceFixture) AISiteCatalog(_ context.Context, user, workspace string) ([]upstream.AISiteCatalogItem, error) {
	f.catalogReads++
	if f.onCatalog != nil {
		f.onCatalog()
	}
	out := []upstream.AISiteCatalogItem{}
	for _, site := range f.sites {
		if site.UserID != user || site.AdminAccountID != workspace {
			continue
		}
		item := upstream.AISiteCatalogItem{ID: site.ID, Name: site.Name, Platform: site.Platform, Enabled: site.IsEnabled(), Status: site.Status, PriceAdapter: site.Settings.PriceAdapter}
		for _, g := range site.Metrics.Groups {
			item.Groups = append(item.Groups, upstream.AIGroupCatalogItem{ID: g.ID, Name: g.Name, Platform: g.Platform, Multiplier: g.Multiplier})
		}
		out = append(out, item)
	}
	return out, nil
}
func (f *priceFixture) AIKeyCatalog(context.Context, string, string, []upstream.AISiteCatalogItem) ([]upstream.AIKeyCatalogSite, error) {
	return nil, nil
}
func (f *priceFixture) AICostDaily(context.Context, string, string, []string, string, string) ([]upstream.AICostDailyItem, error) {
	return nil, nil
}

func queryUpstream(mux *http.ServeMux, kind, view string, filters any, ip string) *httptest.ResponseRecorder {
	body, _ := json.Marshal(map[string]any{"queries": []any{map[string]any{"id": "query", "type": kind, "view": view, "filters": filters}}})
	return request(mux, "POST", "/api/ai/upstream-query", string(body), ip, false)
}
func queryValue(w *httptest.ResponseRecorder) (json.RawMessage, string) {
	var outer struct {
		Results []struct {
			Status string
			Data   []struct{ Value json.RawMessage }
		}
	}
	if json.Unmarshal(w.Body.Bytes(), &outer) != nil || len(outer.Results) != 1 {
		return nil, ""
	}
	item := outer.Results[0]
	if len(item.Data) != 1 {
		return nil, item.Status
	}
	return item.Data[0].Value, item.Status
}
func requestPrice(mux *http.ServeMux, query, ip string) *httptest.ResponseRecorder {
	q, _ := url.ParseQuery(query)
	filters := map[string]any{"mainGroupId": q.Get("mainGroupId"), "models": q["model"], "includeHistory": true}
	if q.Has("siteId") {
		filters["siteIds"] = q["siteId"]
	}
	for _, key := range []string{"historyStartDate", "historyEndDate"} {
		if q.Has(key) {
			filters[key] = q.Get(key)
		}
	}
	return queryUpstream(mux, "price", "models", filters, ip)
}
func (f *priceFixture) GetAIReadSite(_ context.Context, user, workspace, id string) (*upstream.Site, error) {
	return f.sites[id], nil
}
func (f *priceFixture) AIReadGET(ctx context.Context, site *upstream.Site, path string, query url.Values, user bool) (map[string]any, error) {
	f.mu.Lock()
	f.calls = append(f.calls, path+"?"+query.Encode())
	f.mu.Unlock()
	if f.onRead != nil {
		if err := f.onRead(ctx, site, path); err != nil {
			return nil, err
		}
	}
	if err := f.readErrors[path+"?"+query.Encode()]; err != nil {
		return nil, err
	}
	if err := f.readErrors[path]; err != nil {
		return nil, err
	}
	raw, ok := f.paths[path]
	if !ok {
		return nil, errors.New("fixture route unavailable")
	}
	var result map[string]any
	if err := json.Unmarshal([]byte(raw), &result); err != nil {
		return nil, err
	}
	return result, nil
}
func newPriceFixture(platform upstream.Platform) *priceFixture {
	base := "https://fixture.example.test"
	group := "vip"
	if platform == upstream.PlatformSub2API {
		group = "9"
	}
	return &priceFixture{
		groups: []upstream.AdminGroupInfo{{ID: "61", Name: "main"}, {ID: "62", Name: "other"}},
		accounts: []upstream.AdminGroupAccountInfo{
			{ID: "1", Name: "first", Platform: "openai", GroupIDs: []string{"61"}, ModelMappingKnown: true, ModelMapping: map[string]string{"client": "actual", "client2": "actual2"}},
			{ID: "2", Name: "second", Platform: "openai", GroupIDs: []string{"61"}, ModelMappingKnown: true, ModelMapping: map[string]string{"client": "actual", "client2": "actual2"}},
			{ID: "3", Name: "outside", Platform: "openai", GroupIDs: []string{"62"}},
		},
		bindings: []safeBinding{{"a", "1", "site", group, group, "active", "sub2api"}, {"b", "2", "site", group, group, "active", "sub2api"}},
		sites:    map[string]*upstream.Site{"site": {ID: "site", UserID: fixtureOwner.UserID, AdminAccountID: fixtureOwner.WorkspaceID, BaseURL: base, Name: "fixture", Platform: platform, RechargeRate: 2, Session: &upstream.Session{BaseURL: base, Platform: platform, UserID: "123", AccessToken: "synthetic-user"}}},
		paths:    map[string]string{},
	}
}
func fixturePriceService(f *priceFixture) (*Service, *memoryStore, *http.ServeMux) {
	s, store, _, mux := setupFixture()
	s.upstreamRead = &upstreamReadService{sessions: f, platform: f, sites: f, bindings: f, slots: upstream.NewAIReadSlots(), inflight: map[readAdmission]bool{}}
	return s, store, mux
}
func priceEnable(t *testing.T, mux *http.ServeMux) {
	t.Helper()
	w := request(mux, "PUT", "/api/settings/ai-call", `{"workspaceId":"fixture-workspace","upstreamReadEnabled":true,"mainReadEnabled":true,"allowedIp":"192.0.2.10"}`, fixtureIP, true)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"upstreamReadEnabled":true`) || !strings.Contains(w.Body.String(), `"enabled":false`) {
		t.Fatalf("permission %d %s", w.Code, w.Body)
	}
}
func decodePrices(t *testing.T, mux *http.ServeMux, path string) ([]modelPrice, []readTarget) {
	t.Helper()
	w := requestPrice(mux, path, fixtureIP)
	if w.Code != 200 {
		t.Fatalf("price HTTP %d %s", w.Code, w.Body)
	}
	if strings.Contains(w.Body.String(), "secret-fixture") || strings.Contains(w.Body.String(), "synthetic-user") {
		t.Fatal("credential or ignored fields escaped projection")
	}
	var response struct {
		Prices  []modelPrice
		Targets []readTarget
	}
	if err := json.Unmarshal(func() json.RawMessage { value, _ := queryValue(w); return value }(), &response); err != nil {
		t.Fatal(err)
	}
	return response.Prices, response.Targets
}

func TestAIUpstreamReadPermissionAndScopedDirectory(t *testing.T) {
	f := newPriceFixture(upstream.PlatformNewAPI)
	_, _, mux := fixturePriceService(f)
	if w := queryUpstream(mux, "catalog", "sites", map[string]any{}, fixtureIP); w.Code != 403 {
		t.Fatal("unpermitted catalog")
	}
	priceEnable(t, mux)
	if w := queryUpstream(mux, "catalog", "sites", map[string]any{}, wrongIP); w.Code != 403 {
		t.Fatal("wrong IP permitted")
	}
	if w := queryUpstream(mux, "catalog", "sites", map[string]any{}, fixtureIP); w.Code != 200 || !strings.Contains(w.Body.String(), "fixture") || len(f.calls) != 0 {
		t.Fatal("catalog did not stay local")
	}
	if w := request(mux, "PUT", "/api/settings/ai-call", `{"workspaceId":"fixture-workspace","upstreamReadEnabled":false,"allowedIp":"192.0.2.10"}`, fixtureIP, true); w.Code != 200 {
		t.Fatal("disable failed")
	}
	if w := requestPrice(mux, "mainGroupId=61&model=client", fixtureIP); w.Code != 403 || len(f.calls) != 0 {
		t.Fatal("revoked permission used")
	}
}

func TestAIUpstreamNewAPIDirectorySharesQueriesAndUsesUserRate(t *testing.T) {
	f := newPriceFixture(upstream.PlatformNewAPI)
	_, _, mux := fixturePriceService(f)
	priceEnable(t, mux)
	f.paths["/api/pricing"] = `{"success":true,"group_ratio":{"vip":5},"usable_group":{"vip":"secret-fixture"},"data":[{"model_name":"actual","quota_type":0,"model_ratio":1,"completion_ratio":4,"cache_ratio":0,"enable_groups":["vip"],"description":"secret-fixture"},{"model_name":"actual2","quota_type":1,"model_price":0.02,"enable_groups":["vip"]}]}`
	f.paths["/api/user/self/groups"] = `{"success":true,"data":{"vip":{"ratio":2}}}`
	f.paths["/api/status"] = `{"success":true,"data":{"quota_per_unit":500000,"key":"secret-fixture"}}`
	path := "mainGroupId=61&model=client&model=client2"
	prices, targets := decodePrices(t, mux, path)
	if len(prices) != 2 || len(targets) != 4 || len(f.calls) != 3 {
		t.Fatalf("prices=%d targets=%d calls=%v", len(prices), len(targets), f.calls)
	}
	for _, p := range prices {
		if p.Status != "ok" || len(p.Evidence) != 1 {
			t.Fatalf("price status %s", p.Status)
		}
		e := p.Evidence[0]
		if p.UpstreamModel == "actual" {
			if v := e.Prices[0].EffectiveAmount; v == nil || *v != 4 {
				t.Fatal("input user rate not applied once")
			}
			if v := e.Prices[2].EffectiveAmount; v == nil || *v != 0 {
				t.Fatal("explicit zero price omitted")
			}
		} else if v := e.Prices[0].EffectiveAmount; v == nil || *v != 0.04 {
			t.Fatal("fixed price")
		}
	}
	decodePrices(t, mux, path)
	if len(f.calls) != 3 {
		t.Fatalf("cache should share directory across models and requests: %v", f.calls)
	}
	for range 3 {
		observed := time.Now().UnixMilli()
		f.sites["site"].LastSyncedAt = &observed
		decodePrices(t, mux, path)
	}
	if len(f.calls) != 3 {
		t.Fatal("ordinary sync should preserve directory cache")
	}
	rate := 3.0
	f.sites["site"].Metrics.Groups = []upstream.GroupInfo{{ID: "vip", Name: "vip", Multiplier: &rate}}
	decodePrices(t, mux, path)
	if len(f.calls) != 6 {
		t.Fatal("changed local multiplier did not invalidate directory")
	}
	for range 3 {
		decodePrices(t, mux, path)
	}
	if len(f.calls) != 6 {
		t.Fatal("same local multiplier caused repeated reads")
	}
}

func TestAIUpstreamStandaloneFullcupPrices(t *testing.T) {
	f := newPriceFixture(upstream.PlatformSub2API)
	f.bindings = nil
	f.groups = nil
	f.accounts = nil
	f.sites["site"].Name = "fullcupai"
	f.paths["/api/v1/model-plaza"] = `{"code":0,"data":{"groups":[{"id":131,"name":"gemini","platform":"gemini","rate_multiplier":1,"user_rate_multiplier":1,"models":[{"name":"example-model","platform":"gemini","pricing":{"billing_mode":"per_request","per_request_price":0.1}}]},{"id":132,"name":"openai","platform":"openai","rate_multiplier":1,"user_rate_multiplier":1,"models":[{"name":"example-model","platform":"openai","pricing":{"billing_mode":"per_request","per_request_price":0.2}}]}]}}`
	_, _, mux := fixturePriceService(f)
	priceEnable(t, mux)
	filters := map[string]any{"siteNames": []string{"fullcupai"}, "groupIds": []string{"131", "132"}}
	w := queryUpstream(mux, "price", "models", filters, fixtureIP)
	value, status := queryValue(w)
	var out struct{ Prices []modelPrice }
	if w.Code != 200 || status != "ok" || json.Unmarshal(value, &out) != nil || len(out.Prices) != 2 || len(f.calls) != 1 || f.mainGroupReads != 0 {
		t.Fatalf("independent group pricing failed: %d directory calls %d main calls %d", w.Code, len(f.calls), f.mainGroupReads)
	}
	for _, p := range out.Prices {
		if p.Status != "ok" || len(p.Evidence) == 0 {
			t.Fatal("missing effective quote")
		}
	}
}

func TestAIUpstreamRetiredRoutesReturn404(t *testing.T) {
	_, _, mux := fixturePriceService(newPriceFixture(upstream.PlatformSub2API))
	for _, name := range []string{"groups", "targets", "model-prices", "performance", "billing"} {
		method := "GET"
		if name == "billing" {
			method = "POST"
		}
		if w := request(mux, method, "/api/ai/upstream-"+name, "", fixtureIP, false); w.Code != 404 {
			t.Fatalf("retired route %s returned %d", name, w.Code)
		}
	}
}

func TestAIUpstreamMissingPriceReadsOnlyExactHistory(t *testing.T) {
	f := newPriceFixture(upstream.PlatformNewAPI)
	_, _, mux := fixturePriceService(f)
	priceEnable(t, mux)
	now := time.Now()
	f.paths["/api/pricing"] = `{"success":true,"group_ratio":{"vip":2},"usable_group":{"vip":"x"},"data":[]}`
	f.paths["/api/user/self/groups"] = `{"success":true,"data":{"vip":{"ratio":2}}}`
	f.paths["/api/status"] = `{"success":true,"data":{"quota_per_unit":500000}}`
	row := map[string]any{"model_name": "actual", "group": "vip", "created_at": now.Unix(), "prompt_tokens": 10, "completion_tokens": 2, "quota": 28, "other": `{"model_ratio":1,"model_price":-1,"group_ratio":2,"completion_ratio":2,"cache_tokens":0,"token_name":"secret-fixture"}`, "content": "secret-fixture"}
	outside := make(map[string]any)
	for k, v := range row {
		outside[k] = v
	}
	outside["group"] = "other"
	raw, _ := json.Marshal(map[string]any{"success": true, "data": map[string]any{"total": 2, "items": []any{row, outside}}})
	f.paths["/api/log/self"] = string(raw)
	prices, _ := decodePrices(t, mux, "mainGroupId=61&model=client")
	if len(prices) != 1 || len(prices[0].Evidence) != 1 {
		t.Fatal("missing history evidence")
	}
	h := prices[0].Evidence[0].History
	if h == nil || h.ScannedCount != 2 || h.MatchingCount != 1 || h.ValidPriceCount != 1 || len(h.Warnings) == 0 {
		t.Fatalf("incorrect history: %+v", h)
	}
	last := f.calls[len(f.calls)-1]
	if !strings.Contains(last, "/api/log/self?") || !strings.Contains(last, "group=vip") || !strings.Contains(last, "model_name=actual") || !strings.Contains(last, "page_size=50") || !strings.Contains(last, "type=2") {
		t.Fatal(last)
	}
}

func TestAIUpstreamSUBVideoAndTokenNoDoubleMultiplier(t *testing.T) {
	f := newPriceFixture(upstream.PlatformSub2API)
	_, _, mux := fixturePriceService(f)
	priceEnable(t, mux)
	f.paths["/api/v1/model-plaza"] = `{"code":0,"data":{"groups":[{"id":9,"platform":"openai","rate_multiplier":3,"user_rate_multiplier":2,"long_context_pricing_enabled":true,"video_rate_independent":true,"video_rate_multiplier":5,"models":[{"name":"actual","platform":"openai","pricing":{"billing_mode":"token","input_price":0.000002,"output_price":0.000004,"cache_read_price":0,"intervals":[{"min_tokens":0,"max_tokens":100000,"input_price":0.000002,"output_price":0.000004,"cache_read_price":0},{"min_tokens":100000,"input_price":0.000004}]},"official_pricing":{"input_price":0.000003},"time_pricing":{"timezone":"Asia/Shanghai","periods":[{"start_time":"09:00:30","end_time":"09:00:45","multiplier":2},{"start_time":"22:00:00","end_time":"00:00:00","multiplier":3}]}},{"name":"actual2","platform":"openai","video":{"combinations":[{"resolution":"1080p","seconds":{"values":[5,10]},"price":{"amount":3,"unit":"per_output_second"}}]}}]}]}}`
	prices, _ := decodePrices(t, mux, "mainGroupId=61&model=client&model=client2")
	if len(prices) != 2 || len(f.calls) != 1 {
		t.Fatalf("unexpected requests: %v", f.calls)
	}
	for _, p := range prices {
		if p.Status != "ok" {
			t.Fatal(p.Status, p.Reason)
		}
		v := p.Evidence[0].Prices[0].EffectiveAmount
		if v == nil || p.UpstreamModel == "actual" && *v != 4 || p.UpstreamModel == "actual2" && *v != 3 {
			t.Fatal("effective price wrong")
		}
		if p.UpstreamModel == "actual" {
			periods := array(record(p.Evidence[0].Conditions["time_pricing"])["periods"])
			if len(periods) != 2 || record(periods[0])["start_time"] != "09:00:30" || record(periods[1])["end_time"] != "00:00:00" {
				t.Fatal("confirmed second precision and midnight pricing periods lost")
			}
		}

	}
}

func TestAIUpstreamSUBHistoryUnknownPlatformAndInvalidAmount(t *testing.T) {
	f := newPriceFixture(upstream.PlatformSub2API)
	_, _, mux := fixturePriceService(f)
	priceEnable(t, mux)
	f.paths["/api/v1/model-plaza"] = `{"code":0,"data":{"groups":[{"id":9,"platform":"composite","rate_multiplier":3,"user_rate_multiplier":2,"models":[{"name":"actual","platform":"openai"},{"name":"actual","platform":"anthropic"}]}]}}`
	f.paths["/api/v1/channels/available"] = `{"code":0,"data":[]}`
	f.paths["/api/v1/groups/available"] = `{"code":0,"data":[{"id":9,"platform":"composite","rate_multiplier":3}]}`
	row := map[string]any{"group_id": 9, "model": "actual", "created_at": time.Now().UTC(), "billing_mode": "token", "billing_type": 0, "input_tokens": 100, "input_cost": 0.1, "output_tokens": 0, "output_cost": 0, "cache_creation_tokens": 0, "cache_creation_cost": 0, "cache_read_tokens": 0, "cache_read_cost": 0, "total_cost": 0.1, "actual_cost": 0.2, "rate_multiplier": 2, "api_key": map[string]any{"key": "secret-fixture"}}
	raw, _ := json.Marshal(map[string]any{"code": 0, "data": map[string]any{"total": 1, "items": []any{row}}})
	f.paths["/api/v1/usage"] = string(raw)
	prices, _ := decodePrices(t, mux, "mainGroupId=61&model=client")
	var groupHistory *priceHistory
	for _, p := range prices {
		for _, e := range p.Evidence {
			if h := e.History; h != nil {
				if p.UpstreamPlatform != "" {
					t.Fatal("history attributed to composite platform")
				}
				groupHistory = h
			}
		}
	}
	if groupHistory == nil || groupHistory.MatchingCount != 1 || groupHistory.ValidPriceCount != 0 || groupHistory.Profiles[0].Totals["actual_cost"] != 0.2 {
		t.Fatalf("history mismatch: %+v", groupHistory)
	}
	today := businesstime.Today()
	if w := requestPrice(mux, "mainGroupId=61&model=client&historyStartDate="+today, fixtureIP); func() bool { _, status := queryValue(w); return w.Code != 200 || status != "invalid" }() {
		t.Fatal(w.Code)
	}
}

func TestAIUpstreamUnsafeExpressionAndUnknownQuota(t *testing.T) {
	if publicPricingExpression(`tier("base", p*2+c*4)`) == "" {
		t.Fatal("known public formula missing")
	}
	if publicPricingExpression(`header("Authorization") == "secret-fixture" ? tier("base",p*2) : tier("base",p)`) != "" {
		t.Fatal("private request condition escaped")
	}
	directory := priceDirectory{User: true, ObtainedAt: time.Now()}
	e, ok := newAPIEvidence(priceRecord{"quota_type": float64(0), "model_ratio": float64(1)}, directory, number(1.0), number(1.0), nil)
	if !ok || e.Prices[0].EffectiveAmount != nil {
		t.Fatal("unknown quota unit must remain unknown")
	}
}

func TestAIUpstreamDisabledAmbiguousBindingsAndCacheAuthorization(t *testing.T) {
	f := newPriceFixture(upstream.PlatformNewAPI)
	_, store, mux := fixturePriceService(f)
	priceEnable(t, mux)
	f.sites["site"].Settings.PriceAdapter = "off"
	prices, targets := decodePrices(t, mux, "mainGroupId=61&model=client")
	if len(prices) != 0 || len(targets) != 2 || targets[0].Status != "disabled" || len(f.calls) != 0 {
		t.Fatal("disabled site read")
	}
	f.sites["site"].Settings.PriceAdapter = "auto"
	f.bindings = append(f.bindings, safeBinding{"conflict", "1", "site", "other", "other", "active", "sub2api"})
	f.accounts[1].ModelMapping = map[string]string{"different": "actual"}
	prices, targets = decodePrices(t, mux, "mainGroupId=61&model=client")
	if len(prices) != 0 || len(targets) != 2 || targets[0].Status != "not_mapped" || targets[1].Status != "not_mapped" || len(f.calls) != 0 {
		t.Fatal("conflicting binding or excluded model was queried")
	}
	store.readAllowed = false
	if w := requestPrice(mux, "mainGroupId=61&model=client", fixtureIP); w.Code != 403 {
		t.Fatal(w.Code)
	}
}

func TestAIUpstreamSUBChannelBaseAndSinglePlatformUsage(t *testing.T) {
	f := newPriceFixture(upstream.PlatformSub2API)
	_, _, mux := fixturePriceService(f)
	priceEnable(t, mux)
	f.paths["/api/v1/model-plaza"] = `{"code":0,"data":{"groups":[]}}`
	f.paths["/api/v1/channels/available"] = `{"code":0,"data":[{"name":"channel-one","platforms":[{"platform":"openai","groups":[{"id":9,"rate_multiplier":2,"subscription_type":"subscription","peak_rate_enabled":true,"peak_start":"09:00","peak_end":"12:00","peak_rate_multiplier":3}],"supported_models":[{"name":"actual","platform":"openai","pricing":{"billing_mode":"token","input_price":0.000005,"reasoning_effort_multipliers":{"high":1.5},"intervals":[{"min_tokens":100000,"input_multiplier":2}]}}]}]},{"name":"channel-two","platforms":[{"platform":"openai","groups":[{"id":9}],"supported_models":[{"name":"actual","platform":"openai","pricing":{"billing_mode":"token","input_price":0.000008}}]}]}]}`
	f.paths["/api/v1/groups/available"] = `{"code":0,"data":[{"id":9,"platform":"openai","rate_multiplier":3}]}`
	raw, _ := json.Marshal(map[string]any{"code": 0, "data": map[string]any{"total": 1, "items": []any{map[string]any{"group_id": 9, "model": "actual", "created_at": time.Now().UTC(), "billing_mode": "token", "billing_type": 1, "input_tokens": 100000, "input_cost": 0.1, "output_tokens": 0, "output_cost": 0, "cache_creation_tokens": 0, "cache_creation_cost": 0, "cache_read_tokens": 0, "cache_read_cost": 0, "total_cost": 0.1, "actual_cost": 0.2, "rate_multiplier": 2}}}})
	f.paths["/api/v1/usage"] = string(raw)
	prices, _ := decodePrices(t, mux, "mainGroupId=61&model=client")
	if len(prices) != 1 || len(prices[0].Evidence) != 3 {
		t.Fatalf("all channel prices and history required: %+v", prices)
	}
	for _, e := range prices[0].Evidence[:2] {
		if e.Source != "sub_channel_catalog" || e.Prices[0].EffectiveAmount != nil || e.Prices[0].BaseAmount == nil {
			t.Fatal("channel price was promoted to actual user price or omitted")
		}
	}
	if base := prices[0].Evidence[0].Prices[0].BaseAmount; base == nil || !closeCost(*base, 10) || num(record(prices[0].Evidence[0].ModelRates["reasoningEffortMultipliers"]), "high") == nil {
		t.Fatal("channel multiplier-only interval was lost")
	}

	channel := prices[0].Evidence[0]
	if rate := num(channel.GroupRates, "defaultRate"); rate == nil || *rate != 2 || channel.Conditions["subscription_type"] != "subscription" || channel.Conditions["peak_rate_enabled"] != true || channel.Conditions["peak_start"] != "09:00" || channel.Conditions["peak_end"] != "12:00" || channel.Conditions["peak_rate_multiplier"] != float64(3) {
		t.Fatal("channel group peak and subscription evidence omitted")
	}

	h := prices[0].Evidence[2].History
	if h == nil || h.ValidPriceCount != 1 || h.Profiles[0].BillingType != "subscription" || h.Profiles[0].Prices[0].EffectiveAmount == nil || !closeCost(*h.Profiles[0].Prices[0].EffectiveAmount, 2) {
		t.Fatalf("history tariff: %+v", h)
	}
}

func TestAIUpstreamSUBSpecialRateAndImageIndependent(t *testing.T) {
	f := newPriceFixture(upstream.PlatformSub2API)
	_, _, mux := fixturePriceService(f)
	priceEnable(t, mux)
	f.paths["/api/v1/model-plaza"] = `{"code":0,"data":{"groups":[{"id":9,"platform":"openai","rate_multiplier":3,"image_rate_independent":true,"image_rate_multiplier":4,"models":[{"name":"actual","platform":"openai","pricing":{"billing_mode":"per_request","per_request_price":2}},{"name":"actual2","platform":"openai","pricing":{"billing_mode":"image","intervals":[{"tier_label":"1K","per_request_price":0.1},{"tier_label":"2K","per_request_price":0.2}]}}]}]}}`
	f.paths["/api/v1/groups/available"] = `{"code":0,"data":[{"id":9,"platform":"openai","rate_multiplier":3}]}`
	f.paths["/api/v1/groups/rates"] = `{"code":0,"data":{"9":0}}`
	prices, _ := decodePrices(t, mux, "mainGroupId=61&model=client&model=client2")
	if len(prices) != 2 || len(f.calls) != 3 {
		t.Fatal("group rates fetched more than once")
	}
	for _, p := range prices {
		e := p.Evidence[0]
		if p.UpstreamModel == "actual" {
			if v := e.Prices[0].EffectiveAmount; v == nil || *v != 0 {
				t.Fatal("zero special rate omitted")
			}
		}
		if p.UpstreamModel == "actual2" {
			if len(e.Prices) != 2 || e.Prices[0].EffectiveAmount == nil || !closeCost(*e.Prices[0].EffectiveAmount, 0.4) || !closeCost(*e.Prices[1].EffectiveAmount, 0.8) {
				t.Fatal("image rate multiplied twice or wrong tier")
			}
		}
	}
}

func TestAIUpstreamHistoryMismatchDoesNotInferPrice(t *testing.T) {
	row := priceRecord{"billing_mode": "token", "billing_type": float64(0), "input_tokens": float64(100), "input_cost": 0.1, "output_tokens": float64(0), "output_cost": float64(0), "cache_creation_tokens": float64(0), "cache_creation_cost": float64(0), "cache_read_tokens": float64(0), "cache_read_cost": float64(0), "total_cost": 0.1, "actual_cost": 0.9, "rate_multiplier": float64(2)}
	profile := subHistoryProfile(row, true)
	if len(profile.Prices) != 0 || profile.Totals["actual_cost"] != 0.9 {
		t.Fatal("inconsistent raw billing was converted into tariff")
	}
	newRow := priceRecord{"other": `{"model_ratio":1,"model_price":-1,"group_ratio":2,"completion_ratio":2,"cache_tokens":0}`, "prompt_tokens": float64(10), "completion_tokens": float64(2), "quota": float64(50)}
	n := newAPIHistoryProfile(newRow, number(500000.0), time.Now())
	if len(n.Prices) != 0 || n.Totals["quota"] != 50 {
		t.Fatal("unverified quota formula yielded price")
	}
}

func TestAIUpstreamCompositePartialHistoryNeverRepeatsPageBudget(t *testing.T) {
	f := newPriceFixture(upstream.PlatformSub2API)
	_, _, mux := fixturePriceService(f)
	priceEnable(t, mux)
	f.accounts[0].Platform = ""
	f.accounts[1].Platform = ""
	f.paths["/api/v1/model-plaza"] = `{"code":0,"data":{"groups":[{"id":9,"platform":"composite","user_rate_multiplier":2,"models":[{"name":"actual","platform":"openai"},{"name":"actual","platform":"anthropic"}]}]}}`
	f.paths["/api/v1/channels/available"] = `{"code":0,"data":[]}`
	f.paths["/api/v1/groups/available"] = `{"code":0,"data":[{"id":9,"platform":"composite"}]}`
	entries := []any{}
	for i := range 50 {
		group := 9
		if i == 0 {
			group = 99
		}
		entries = append(entries, map[string]any{"group_id": group, "model": "actual", "created_at": time.Now().UTC(), "billing_mode": "token", "actual_cost": 0.1, "input_tokens": 100})
	}
	raw, _ := json.Marshal(map[string]any{"code": 0, "data": map[string]any{"total": 100, "items": entries}})
	f.paths["/api/v1/usage"] = string(raw)
	prices, _ := decodePrices(t, mux, "mainGroupId=61&model=client")
	var calls, historyCount int
	for _, call := range f.calls {
		if strings.HasPrefix(call, "/api/v1/usage?") {
			calls++
		}
	}
	if calls != 2 {
		t.Fatalf("same group/model repeated history after a partial response: %d", calls)
	}
	for _, price := range prices {
		for _, e := range price.Evidence {
			if h := e.History; h != nil {
				historyCount++
				if price.UpstreamPlatform != "" || h.ScannedCount != 100 || h.MatchingCount != 98 || h.ValidPriceCount != 0 {
					t.Fatal("composite partial history scope or count wrong")
				}
			}
		}
	}
	if historyCount != 1 {
		t.Fatalf("history returned %d times", historyCount)
	}
}
func TestAIUpstreamObservedPerRequestImageCount(t *testing.T) {
	profile := subHistoryProfile(priceRecord{"billing_mode": "per_request", "billing_type": float64(0), "image_count": float64(2), "total_cost": 0.4, "actual_cost": 0.8, "rate_multiplier": float64(2)}, true)
	if len(profile.Prices) != 1 || profile.Prices[0].EffectiveUnit != "station_USD/image" || profile.Prices[0].EffectiveAmount == nil || !closeCost(*profile.Prices[0].EffectiveAmount, 0.4) {
		t.Fatal("per_request image settlement must respect actual image count")
	}
}

func TestAIUpstreamCompositeEmptyAndExpiredHistoryStatus(t *testing.T) {
	for _, expired := range []bool{false, true} {
		f := newPriceFixture(upstream.PlatformSub2API)
		_, _, mux := fixturePriceService(f)
		priceEnable(t, mux)
		if expired {
			at := time.Now().Add(-time.Hour).UnixMilli()
			f.sites["site"].Session.ExpiresAt = &at
		}
		f.paths["/api/v1/model-plaza"] = `{"code":0,"data":{"groups":[{"id":9,"platform":"composite","rate_multiplier":2,"user_rate_multiplier":2,"models":[{"name":"actual","platform":"openai"}]}]}}`
		f.paths["/api/v1/channels/available"] = `{"code":0,"data":[]}`
		f.paths["/api/v1/groups/available"] = `{"code":0,"data":[{"id":9,"platform":"composite"}]}`
		f.paths["/api/v1/usage"] = `{"code":0,"data":{"total":0,"items":[]}}`
		prices, _ := decodePrices(t, mux, "mainGroupId=61&model=client")
		if expired {
			if len(prices) != 1 || prices[0].Status != "not_authorized" || !strings.Contains(prices[0].Reason, "重新登录") || len(f.calls) != 1 {
				t.Fatalf("expired session status or extra user reads: %+v %v", prices, f.calls)
			}
			continue
		}
		found := false
		for _, p := range prices {
			for _, e := range p.Evidence {
				if e.History != nil {
					found = true
					if p.Status != "no_data" || len(e.History.Warnings) != 0 || e.History.MatchingCount != 0 {
						t.Fatalf("empty composite history should be no_data: %+v", p)
					}
				}
			}
		}
		if !found {
			t.Fatal("empty history evidence missing")
		}
	}
}

func TestAIUpstreamRemoteAuthRejectionWithoutSamples(t *testing.T) {
	for _, platform := range []upstream.Platform{upstream.PlatformNewAPI, upstream.PlatformSub2API} {
		for _, status := range []int{401, 403} {
			f := newPriceFixture(platform)
			_, _, mux := fixturePriceService(f)
			priceEnable(t, mux)
			f.paths["/api/pricing"] = `{"success":true,"group_ratio":{"vip":2},"usable_group":{"vip":"x"},"data":[]}`
			f.paths["/api/user/self/groups"] = `{"success":true,"data":{"vip":{"ratio":2}}}`
			f.paths["/api/status"] = `{"success":true,"data":{"quota_per_unit":500000}}`
			f.paths["/api/v1/model-plaza"] = `{"code":0,"data":{"groups":[{"id":9,"platform":"composite","rate_multiplier":2,"user_rate_multiplier":2,"models":[{"name":"actual","platform":"openai"}]}]}}`
			f.paths["/api/v1/channels/available"] = `{"code":0,"data":[]}`
			f.paths["/api/v1/groups/available"] = `{"code":0,"data":[{"id":9,"platform":"composite"}]}`
			f.readErrors = map[string]error{"/api/log/self": &upstream.RequestError{StatusCode: status}, "/api/v1/usage": &upstream.RequestError{StatusCode: status}}
			prices, _ := decodePrices(t, mux, "mainGroupId=61&model=client")
			if len(prices) == 0 {
				t.Fatal("missing result")
			}
			for _, p := range prices {
				if p.Status != "not_authorized" || p.Retryable || !strings.Contains(p.Reason, "登录") {
					t.Fatalf("remote rejection was misclassified: %+v", p)
				}
			}
		}
	}
}

func TestAIUpstreamRemoteAuthRejectionAfterSamplesIsPartial(t *testing.T) {
	f := newPriceFixture(upstream.PlatformSub2API)
	_, _, mux := fixturePriceService(f)
	priceEnable(t, mux)
	f.paths["/api/v1/model-plaza"] = `{"code":0,"data":{"groups":[{"id":9,"platform":"openai","user_rate_multiplier":2,"models":[{"name":"actual","platform":"openai"}]}]}}`
	f.paths["/api/v1/channels/available"] = `{"code":0,"data":[]}`
	today := businesstime.Today()
	row := map[string]any{"group_id": 9, "model": "actual", "created_at": time.Now().UTC(), "actual_cost": 0.1, "input_tokens": 100}
	raw, _ := json.Marshal(map[string]any{"code": 0, "data": map[string]any{"total": 51, "items": []any{row}}})
	f.paths["/api/v1/usage"] = string(raw)
	query := url.Values{"group_id": {"9"}, "model": {"actual"}, "start_date": {today}, "end_date": {today}, "timezone": {businesstime.Timezone}, "page": {"2"}, "page_size": {"50"}, "sort_by": {"created_at"}, "sort_order": {"desc"}}
	f.readErrors = map[string]error{"/api/v1/usage?" + query.Encode(): &upstream.RequestError{StatusCode: 401}}
	prices, _ := decodePrices(t, mux, "mainGroupId=61&model=client&historyStartDate="+today+"&historyEndDate="+today)
	if len(prices) != 1 || prices[0].Status != "partial" || prices[0].Retryable || len(prices[0].Evidence) != 1 || prices[0].Evidence[0].History.MatchingCount != 1 || !prices[0].Evidence[0].History.Truncated {
		t.Fatalf("completed history evidence or auth status lost: %+v", prices)
	}
}

func TestAIUpstreamPriceConfigurationChangeDiscardsRead(t *testing.T) {
	f := newPriceFixture(upstream.PlatformSub2API)
	f.paths["/api/v1/model-plaza"] = `{"code":0,"data":{"groups":[{"id":9,"name":"group","platform":"openai","rate_multiplier":1,"user_rate_multiplier":1,"models":[{"name":"actual","platform":"openai","pricing":{"billing_mode":"per_request","per_request_price":0.1}}]}]}}`
	_, _, mux := fixturePriceService(f)
	priceEnable(t, mux)
	f.onRead = func(_ context.Context, site *upstream.Site, _ string) error {
		changed := *site
		changed.Settings.PriceAdapter = "off"
		f.sites[site.ID] = &changed
		return nil
	}
	filters := map[string]any{"siteIds": []string{"site"}, "groupIds": []string{"9"}, "models": []string{"actual"}}
	w := queryUpstream(mux, "price", "models", filters, fixtureIP)
	value, _ := queryValue(w)
	var out struct{ Prices []modelPrice }
	if json.Unmarshal(value, &out) != nil || len(out.Prices) != 1 || out.Prices[0].Status != "partial" || len(out.Prices[0].Evidence) != 0 || len(f.calls) != 1 {
		t.Fatal("a quote acquired during a configuration change was used")
	}
	w = queryUpstream(mux, "price", "models", filters, fixtureIP)
	if !strings.Contains(w.Body.String(), `"status":"disabled"`) || len(f.calls) != 1 {
		t.Fatal("disabled price adapter caused another native request")
	}
}

func TestAIUpstreamPriceBatchDeadlineReportsPendingSites(t *testing.T) {
	f := newPriceFixture(upstream.PlatformSub2API)
	f.paths["/api/v1/model-plaza"] = `{"code":0,"data":{"groups":[{"id":9,"name":"group","platform":"openai","rate_multiplier":1,"user_rate_multiplier":1,"models":[{"name":"actual","platform":"openai","pricing":{"billing_mode":"per_request","per_request_price":0.1}}]}]}}`
	sample := *f.sites["site"]
	f.sites = map[string]*upstream.Site{}
	for i := range 59 {
		site := sample
		site.ID, site.Name = fmt.Sprintf("site-%02d", i), fmt.Sprintf("station-%02d", i)
		f.sites[site.ID] = &site
	}
	var first string
	f.onRead = func(ctx context.Context, site *upstream.Site, _ string) error {
		f.mu.Lock()
		if first == "" {
			first = site.ID
		}
		complete := first == site.ID
		f.mu.Unlock()
		if complete {
			return nil
		}
		<-ctx.Done()
		return ctx.Err()
	}
	svc, _, _ := fixturePriceService(f)
	allowed := func(context.Context) bool { return true }
	batch := &upstreamBatch{service: svc, owner: fixtureOwner, allowed: allowed, mainAllowed: allowed}
	var query mainQueryItem
	if err := json.Unmarshal([]byte(`{"id":"prices","type":"price","view":"models","filters":{"allSites":true,"groupIds":["9"],"models":["actual"]}}`), &query); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	result := batch.execute(ctx, query)
	var out struct {
		Prices         []modelPrice
		PendingSiteIDs []string
	}
	if len(result.Data) != 1 {
		t.Fatal("missing partial batch")
	}
	raw, _ := json.Marshal(result.Data[0].Value)
	if json.Unmarshal(raw, &out) != nil || result.Status != "partial" || len(out.PendingSiteIDs) != 58 || f.catalogReads != 1 {
		t.Fatalf("expected one completed site, 58 pending and one catalog; got %d pending and %d catalog reads", len(out.PendingSiteIDs), f.catalogReads)
	}
	before := len(f.calls)
	f.onRead = nil
	batch = &upstreamBatch{service: svc, owner: fixtureOwner, allowed: allowed, mainAllowed: allowed}
	result = batch.execute(t.Context(), query)
	if result.Status != "ok" || len(f.calls)-before != 58 {
		t.Fatalf("completed directory should be reused on continuation, new requests=%d", len(f.calls)-before)
	}
}

func TestAIUpstreamCatalogFiltersLocallyAndKeepsBatchIndependent(t *testing.T) {
	f := newPriceFixture(upstream.PlatformSub2API)
	original := *f.sites["site"]
	for i := range 58 {
		site := original
		site.ID, site.Name = fmt.Sprintf("station-%02d", i), fmt.Sprintf("station-%02d", i)
		if i == 0 {
			enabled := false
			site.Enabled = &enabled
		}
		f.sites[site.ID] = &site
	}
	_, _, mux := fixturePriceService(f)
	priceEnable(t, mux)
	w := request(mux, "POST", "/api/ai/upstream-query", `{"queries":[{"id":"directory","type":"catalog","view":"sites","filters":{}},{"id":"disabled","type":"catalog","view":"sites","filters":{"enabled":false}},{"id":"bad","type":"catalog","view":"sites","filters":{"unrecognized":true}}]}`, fixtureIP, false)
	var output struct{ Results []mainQueryResult }
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &output) != nil || len(output.Results) != 3 || f.catalogReads != 1 || len(f.calls) != 0 {
		t.Fatal("directory batch must perform a single local catalog read")
	}
	for i, count := range []int{58, 1} {
		result := output.Results[i]
		if result.Status != "ok" || len(result.Data) != 1 {
			t.Fatal("valid catalog item failed")
		}
		rows, ok := result.Data[0].Value.([]any)
		if !ok || len(rows) != count {
			t.Fatalf("catalog row count=%d, expected %d", len(rows), count)
		}
	}
	if output.Results[2].Status != "invalid" {
		t.Fatal("unknown filter ignored")
	}
}

func TestAIUpstreamMainPriceRevocationAndUnsafeRoster(t *testing.T) {
	f := newPriceFixture(upstream.PlatformNewAPI)
	f.paths["/api/pricing"] = `{"success":true,"group_ratio":{"vip":1},"usable_group":{"vip":"vip"},"data":[{"model_name":"actual","quota_type":1,"model_price":0.02,"enable_groups":["vip"]}]}`
	f.paths["/api/user/self/groups"] = `{"success":true,"data":{"vip":{"ratio":1}}}`
	f.accounts[0].Name = "sk-synthetic-roster-canary"
	f.accounts[1].ModelMapping["client"] = "sk-synthetic-mapping-canary"
	_, store, mux := fixturePriceService(f)
	priceEnable(t, mux)
	w := queryUpstream(mux, "price", "models", map[string]any{"mainGroupId": "61", "models": []string{"client"}}, fixtureIP)
	if w.Code != 200 || strings.Contains(w.Body.String(), "sk-synthetic-") || !strings.Contains(w.Body.String(), `"status":"not_mapped"`) {
		t.Fatal("unsafe roster fields escaped price projection")
	}
	w = queryUpstream(mux, "price", "models", map[string]any{"mainGroupId": "61", "siteIds": []string{"absent"}, "models": []string{"client"}}, fixtureIP)
	if _, status := queryValue(w); status != "invalid" {
		t.Fatal("unknown binding site accepted")
	}
	f.onCatalog = func() { store.mainAllowed = false }
	w = request(mux, "POST", "/api/ai/upstream-query", `{"queries":[{"id":"quote","type":"price","view":"models","filters":{"MainGroupID":"61","models":["client"]}},{"id":"catalog","type":"catalog","view":"sites","filters":{}}]}`, fixtureIP, false)
	var response struct{ Results []mainQueryResult }
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &response) != nil || len(response.Results) != 2 || response.Results[0].Status != "not_authorized" || len(response.Results[0].Data) != 0 || response.Results[1].Status != "ok" {
		t.Fatal("decoded main-group query must be suppressed after main-read is revoked")
	}
}

func TestAIUpstreamQuoteInputBudgetPrecedesRemoteRead(t *testing.T) {
	f := newPriceFixture(upstream.PlatformSub2API)
	_, _, mux := fixturePriceService(f)
	priceEnable(t, mux)
	models, groups := []string{}, []string{}
	for i := range 501 {
		models = append(models, fmt.Sprintf("model-%d", i))
		groups = append(groups, fmt.Sprint(i+1))
	}
	for i := range 58 {
		site := *f.sites["site"]
		site.ID = fmt.Sprintf("site-%d", i)
		f.sites[site.ID] = &site
	}
	for _, filters := range []map[string]any{{"allSites": true, "groupIds": groups, "models": models}, {"allSites": true, "groupIds": groups, "models": models[:20]}} {
		w := queryUpstream(mux, "price", "models", filters, fixtureIP)
		if _, status := queryValue(w); status != "invalid" || len(f.calls) != 0 {
			t.Fatal("oversized target product reached pricing reader")
		}
	}
}

func TestAIUpstreamPriceRateIdentityAndUnknownPresence(t *testing.T) {
	one, two := 1.0, 2.0
	site := &upstream.Site{Metrics: upstream.Metrics{Groups: []upstream.GroupInfo{{ID: "10", Name: "first", Multiplier: &one}, {ID: "20", Name: "10", Multiplier: &two}}}}
	before := localPriceRates(site)
	site.Metrics.Groups[0].Multiplier = &two
	if matchingLocalRates(before, localPriceRates(site), []string{"id:10"}) {
		t.Fatal("same-name other group hid ID multiplier change")
	}
	before = localPriceRates(site)
	site.Metrics.Groups = append(site.Metrics.Groups, upstream.GroupInfo{ID: "30", Name: "unknown"})
	if matchingLocalRates(before, localPriceRates(site), []string{"id:30"}) {
		t.Fatal("new group with unknown multiplier did not invalidate cache")
	}
}

type fixtureProfitReader struct {
	calls  int
	revoke func()
}

func (f *fixtureProfitReader) AIGroupProfitToday(_ context.Context, user, workspace string, session upstream.Session) (dashboard.GroupProfitTodayResponse, error) {
	f.calls++
	if user != fixtureOwner.UserID || workspace != fixtureOwner.WorkspaceID || session.Platform != upstream.PlatformSub2API {
		return dashboard.GroupProfitTodayResponse{}, errors.New("wrong scope")
	}
	if f.revoke != nil {
		f.revoke()
	}
	return dashboard.GroupProfitTodayResponse{WorkspaceAdminAccountID: workspace, AttributedRevenue: 100, AttributedCost: 40, Groups: []dashboard.GroupProfitItem{{GroupID: "1", Revenue: 60, Cost: 20, Profit: 40}, {GroupID: "2", Revenue: 40, Cost: 20, Profit: 20}}}, nil
}

func TestAIUpstreamProfitHTTPRequiresBothPermissionsAndKeepsWholeSiteTotals(t *testing.T) {
	f := newPriceFixture(upstream.PlatformSub2API)
	service, store, mux := fixturePriceService(f)
	reader := &fixtureProfitReader{}
	service.SetUpstreamProfit(reader)
	priceEnable(t, mux)
	store.readAllowed = false
	if w := queryUpstream(mux, "profit", "today", map[string]any{}, fixtureIP); w.Code != 403 || reader.calls != 0 {
		t.Fatal("upstream read permission missing")
	}
	store.readAllowed = true
	store.mainAllowed = false
	denied := queryUpstream(mux, "profit", "today", map[string]any{}, fixtureIP)
	if _, status := queryValue(denied); status != "not_authorized" || reader.calls != 0 {
		t.Fatal("main read permission missing")
	}
	store.mainAllowed = true
	w := queryUpstream(mux, "profit", "today", map[string]any{}, fixtureIP)
	value, _ := queryValue(w)
	var whole, filtered dashboard.GroupProfitTodayResponse
	if json.Unmarshal(value, &whole) != nil {
		t.Fatal("profit total absent")
	}
	w = queryUpstream(mux, "profit", "today", map[string]any{"groupIds": []string{"2"}}, fixtureIP)
	value, _ = queryValue(w)
	if json.Unmarshal(value, &filtered) != nil || len(filtered.Groups) != 1 || len(whole.Groups) != 2 || filtered.Groups[0].Profit != whole.Groups[1].Profit || filtered.AttributedRevenue != whole.AttributedRevenue || filtered.AttributedCost != whole.AttributedCost || reader.calls != 2 {
		t.Fatal("selected profit must retain whole-site totals")
	}
	reader.revoke = func() { store.mainAllowed = false }
	w = queryUpstream(mux, "profit", "today", map[string]any{}, fixtureIP)
	value, status := queryValue(w)
	if status != "not_authorized" || len(value) != 0 {
		t.Fatal("profit result escaped revoked main-read")
	}
}

type filteredRosterFixture struct{ *priceFixture }

func (f *filteredRosterFixture) scopedBindings(_ context.Context, _ chanshui.Owner, _ []string) ([]safeBinding, error) {
	return []safeBinding{{"a", "1", "site", "9", "group", "active", "sub2api"}}, nil
}

func TestAIUpstreamPriceCapacityUsesFilteredRoster(t *testing.T) {
	f := newPriceFixture(upstream.PlatformSub2API)
	s, _, _ := fixturePriceService(f)
	s.upstreamRead.bindings = &filteredRosterFixture{f}
	var roster []upstream.AdminGroupAccountInfo
	var models []string
	for i := 1; i <= 501; i++ {
		roster = append(roster, upstream.AdminGroupAccountInfo{ID: fmt.Sprint(i), Name: "fixture", Platform: "openai", GroupIDs: []string{"61"}})
	}
	for i := range 20 {
		models = append(models, fmt.Sprintf("model-%d", i))
	}
	targets, _, err := s.upstreamRead.targetsFromRoster(t.Context(), fixtureOwner, "61", models, []string{"site"}, roster, false)
	if err != nil || len(targets) != 20 {
		t.Fatalf("filtered request has 20 valid targets, got %d (%v)", len(targets), err)
	}
}

func TestAIUpstreamPriceExpansionSharesCapacityAcrossSites(t *testing.T) {
	f := newPriceFixture(upstream.PlatformSub2API)
	second := *f.sites["site"]
	second.ID = "other-site"
	f.sites[second.ID] = &second
	f.paths["/api/v1/model-plaza"] = `{"code":0,"data":{"groups":[{"id":9,"name":"group-a","platform":"openai","rate_multiplier":1,"user_rate_multiplier":1,"models":[{"name":"actual","platform":"openai","pricing":{"billing_mode":"per_request","per_request_price":0.1}}]},{"id":10,"name":"group-b","platform":"openai","rate_multiplier":1,"user_rate_multiplier":1,"models":[{"name":"actual","platform":"openai","pricing":{"billing_mode":"per_request","per_request_price":0.2}}]}]}}`
	s, _, _ := fixturePriceService(f)
	sites, err := f.AISiteCatalog(t.Context(), fixtureOwner.UserID, fixtureOwner.WorkspaceID)
	if err != nil {
		t.Fatal(err)
	}
	targets, selected := s.upstreamRead.siteTargets(t.Context(), fixtureOwner, sites, nil, nil, []string{"actual"})
	prices := s.upstreamRead.prices(t.Context(), fixtureOwner, targets, selected, historyWindow{}, func(context.Context) bool { return true }, 3)
	var complete, pending int
	for _, row := range prices {
		if row.Status == "ok" {
			complete++
		}
		if row.pending {
			pending++
		}
	}
	if complete != 2 || pending != 1 || len(f.calls) != 2 {
		t.Fatalf("combined budget must stop one site's expansion; complete=%d pending=%d requests=%d", complete, pending, len(f.calls))
	}
}
