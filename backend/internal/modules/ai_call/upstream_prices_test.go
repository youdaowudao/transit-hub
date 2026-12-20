package ai_call

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"transithub/backend/internal/modules/chanshui"
	"transithub/backend/internal/modules/upstream"
	"transithub/backend/internal/shared/businesstime"
)

type priceFixture struct {
	groups     []upstream.AdminGroupInfo
	accounts   []upstream.AdminGroupAccountInfo
	bindings   []safeBinding
	sites      map[string]*upstream.Site
	paths      map[string]string
	readErrors map[string]error
	calls      []string
	version    time.Time
}

func (f *priceFixture) StoredSession(_ context.Context, user, workspace string) (upstream.Session, bool, error) {
	if user != fixtureOwner.UserID || workspace != fixtureOwner.WorkspaceID {
		return upstream.Session{}, false, nil
	}
	return upstream.Session{BaseURL: "https://main.example.test", Platform: upstream.PlatformSub2API, AccessToken: "synthetic-user"}, true, nil
}
func (f *priceFixture) FetchAdminAllGroupsContext(_ context.Context, _ upstream.Session) ([]upstream.AdminGroupInfo, error) {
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
func (f *priceFixture) siteVersion(_ context.Context, owner chanshui.Owner, id string) (time.Time, error) {
	if owner != fixtureOwner || f.sites[id] == nil {
		return time.Time{}, errors.New("not found")
	}
	return f.version, nil
}
func (f *priceFixture) GetAIReadSite(_ context.Context, user, workspace, id string) (*upstream.Site, error) {
	return f.sites[id], nil
}
func (f *priceFixture) AIReadGET(_ context.Context, site *upstream.Site, path string, query url.Values, user bool) (map[string]any, error) {
	f.calls = append(f.calls, path+"?"+query.Encode())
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
		version:  time.Now().UTC(),
	}
}
func fixturePriceService(f *priceFixture) (*Service, *memoryStore, *http.ServeMux) {
	s, store, _, mux := setupFixture()
	s.upstreamRead = &upstreamReadService{sessions: f, platform: f, sites: f, bindings: f, slots: make(chan struct{}, 4), inflight: map[chanshui.Owner]bool{}}
	return s, store, mux
}
func priceEnable(t *testing.T, mux *http.ServeMux) {
	t.Helper()
	w := request(mux, "PUT", "/api/settings/ai-call", `{"workspaceId":"fixture-workspace","upstreamReadEnabled":true,"allowedIp":"192.0.2.10"}`, fixtureIP, true)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"upstreamReadEnabled":true`) || !strings.Contains(w.Body.String(), `"enabled":false`) {
		t.Fatalf("permission %d %s", w.Code, w.Body)
	}
}
func decodePrices(t *testing.T, mux *http.ServeMux, path string) ([]modelPrice, []readTarget) {
	t.Helper()
	w := request(mux, "GET", path, "", fixtureIP, false)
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
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	return response.Prices, response.Targets
}

func TestAIUpstreamReadPermissionAndScopedDirectory(t *testing.T) {
	f := newPriceFixture(upstream.PlatformNewAPI)
	s, store, mux := fixturePriceService(f)
	s.available = false
	if w := request(mux, "GET", "/api/ai/workspaces?feature=upstream-read", "", fixtureIP, false); w.Code != 403 {
		t.Fatal(w.Code)
	}
	priceEnable(t, mux)
	if w := request(mux, "GET", "/api/ai/workspaces?feature=upstream-read", "", fixtureIP, false); w.Code != 200 {
		t.Fatal(w.Code)
	}
	if w := request(mux, "GET", "/api/ai/workspaces", "", fixtureIP, false); w.Code != 503 {
		t.Fatal(w.Code)
	}
	if w := request(mux, "GET", "/api/ai/upstream-groups", "", wrongIP, false); w.Code != 403 {
		t.Fatal(w.Code)
	}
	if w := request(mux, "GET", "/api/ai/upstream-groups", "", fixtureIP, false); w.Code != 200 {
		t.Fatal(w.Code)
	}
	if w := request(mux, "GET", "/api/ai/upstream-targets?groupId=61", "", fixtureIP, false); w.Code != 200 || strings.Contains(w.Body.String(), "synthetic-user") {
		t.Fatal(w.Code)
	}
	if w := request(mux, "GET", "/api/ai/upstream-targets?groupId=999", "", fixtureIP, false); w.Code != 422 {
		t.Fatal(w.Code)
	}
	// Legacy writer omits the new permission, and must preserve it.
	if w := request(mux, "PUT", "/api/settings/ai-call", `{"workspaceId":"fixture-workspace","enabled":true,"allowedIp":"192.0.2.10"}`, fixtureIP, true); w.Code != 200 || !store.readAllowed {
		t.Fatal(w.Code)
	}
	if w := request(mux, "PUT", "/api/settings/ai-call", `{"workspaceId":"fixture-workspace","upstreamReadEnabled":false,"allowedIp":"192.0.2.10"}`, fixtureIP, true); w.Code != 200 || !store.allowed {
		t.Fatal(w.Code)
	}
	if w := request(mux, "GET", "/api/ai/upstream-model-prices?groupId=61&model=client", "", fixtureIP, false); w.Code != 403 || len(f.calls) != 0 {
		t.Fatal(w.Code)
	}
}

func TestAIUpstreamNewAPIDirectorySharesQueriesAndUsesUserRate(t *testing.T) {
	f := newPriceFixture(upstream.PlatformNewAPI)
	_, _, mux := fixturePriceService(f)
	priceEnable(t, mux)
	f.paths["/api/pricing"] = `{"success":true,"group_ratio":{"vip":5},"usable_group":{"vip":"secret-fixture"},"data":[{"model_name":"actual","quota_type":0,"model_ratio":1,"completion_ratio":4,"cache_ratio":0,"enable_groups":["vip"],"description":"secret-fixture"},{"model_name":"actual2","quota_type":1,"model_price":0.02,"enable_groups":["vip"]}]}`
	f.paths["/api/user/self/groups"] = `{"success":true,"data":{"vip":{"ratio":2}}}`
	f.paths["/api/status"] = `{"success":true,"data":{"quota_per_unit":500000,"key":"secret-fixture"}}`
	path := "/api/ai/upstream-model-prices?groupId=61&model=client&model=client2"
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
	f.version = f.version.Add(time.Second)
	decodePrices(t, mux, path)
	if len(f.calls) != 6 {
		t.Fatal("site update did not invalidate cache")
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
	prices, _ := decodePrices(t, mux, "/api/ai/upstream-model-prices?groupId=61&model=client")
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
	prices, _ := decodePrices(t, mux, "/api/ai/upstream-model-prices?groupId=61&model=client&model=client2")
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
	prices, _ := decodePrices(t, mux, "/api/ai/upstream-model-prices?groupId=61&model=client")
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
	if w := request(mux, "GET", "/api/ai/upstream-model-prices?groupId=61&model=client&historyStartDate="+today, "", fixtureIP, false); w.Code != 422 {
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
	prices, targets := decodePrices(t, mux, "/api/ai/upstream-model-prices?groupId=61&model=client")
	if len(prices) != 0 || len(targets) != 2 || targets[0].Status != "disabled" || len(f.calls) != 0 {
		t.Fatal("disabled site read")
	}
	f.sites["site"].Settings.PriceAdapter = "auto"
	f.bindings = append(f.bindings, safeBinding{"conflict", "1", "site", "other", "other", "active", "sub2api"})
	f.accounts[1].ModelMapping = map[string]string{"different": "actual"}
	prices, targets = decodePrices(t, mux, "/api/ai/upstream-model-prices?groupId=61&model=client")
	if len(prices) != 0 || len(targets) != 2 || targets[0].Status != "not_mapped" || targets[1].Status != "not_mapped" || len(f.calls) != 0 {
		t.Fatal("conflicting binding or excluded model was queried")
	}
	store.readAllowed = false
	if w := request(mux, "GET", "/api/ai/upstream-model-prices?groupId=61&model=client", "", fixtureIP, false); w.Code != 403 {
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
	prices, _ := decodePrices(t, mux, "/api/ai/upstream-model-prices?groupId=61&model=client")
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
	prices, _ := decodePrices(t, mux, "/api/ai/upstream-model-prices?groupId=61&model=client&model=client2")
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
	prices, _ := decodePrices(t, mux, "/api/ai/upstream-model-prices?groupId=61&model=client")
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
		prices, _ := decodePrices(t, mux, "/api/ai/upstream-model-prices?groupId=61&model=client")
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
			prices, _ := decodePrices(t, mux, "/api/ai/upstream-model-prices?groupId=61&model=client")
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
	prices, _ := decodePrices(t, mux, "/api/ai/upstream-model-prices?groupId=61&model=client&historyStartDate="+today+"&historyEndDate="+today)
	if len(prices) != 1 || prices[0].Status != "partial" || prices[0].Retryable || len(prices[0].Evidence) != 1 || prices[0].Evidence[0].History.MatchingCount != 1 || !prices[0].Evidence[0].History.Truncated {
		t.Fatalf("completed history evidence or auth status lost: %+v", prices)
	}
}
