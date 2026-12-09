package upstream

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"reflect"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
)

type catalogGroupObservation struct {
	Name              string
	Platform          *string
	DetectedPlatforms []string
	ModelAvailability string
}

func fixtureCatalogMetrics(t *testing.T, ownGroup, groups, pricing string) Metrics {
	t.Helper()
	platform := NewPlatformService(NewHTTPClient(&http.Client{Transport: c5ImportTransport(func(r *http.Request) (*http.Response, error) {
		switch r.URL.Path {
		case "/api/user/self":
			return c5ImportResponse(r, 200, fmt.Sprintf(`{"data":{"group":%q,"quota":500000}}`, ownGroup))
		case "/api/user/self/groups":
			return c5ImportResponse(r, 200, groups)
		case "/api/pricing":
			return c5ImportResponse(r, 200, pricing)
		case "/api/log/self/stat":
			return c5ImportResponse(r, 200, `{"data":{"quota":3500000}}`)
		case "/api/subscription/self":
			return c5ImportResponse(r, 404, `{"success":false}`)
		default:
			t.Errorf("unexpected request: %s", r.URL.Path)
			return c5ImportResponse(r, 500, nil)
		}
	})}))
	session := Session{Platform: PlatformNewAPI, BaseURL: "https://fixture.invalid", Cookie: "fixture-only", UserID: "42", QuotaPerUnit: 500000}
	metrics, err := platform.fetchNewAPIMetrics(session, nil, "2031-01-01")
	if err != nil {
		t.Fatal(err)
	}
	if metrics.GroupSnapshotAudit == nil || !metrics.GroupSnapshotAudit.AllowCleanup || metrics.TodayConsume.Value == nil || *metrics.TodayConsume.Value != 7 {
		t.Fatalf("old audit or cost changed: %v, %+v", metrics.GroupSnapshotAudit, metrics.TodayConsume)
	}
	return metrics
}

func TestModelCatalogInvalidJSONFieldsPreserveGroupData(t *testing.T) {
	raw := `{"groups":[
		{"id":"a","name":"valid model","platform":"openai","multiplier":2,"detectedPlatforms":["openai",null],"modelAvailability":"available"},
		{"id":"b","name":"valid category","multiplier":3,"detectedPlatforms":["anthropic"],"modelAvailability":{"unexpected":true}},
		{"id":"c","name":"older group","multiplier":4},
		{"id":"d","name":"valid fields","multiplier":5,"detectedPlatforms":["openai"],"modelAvailability":"available"}
	]}`
	var metrics Metrics
	if err := json.Unmarshal([]byte(raw), &metrics); err != nil {
		t.Fatalf("bad model metadata made the original groups unreadable: %v", err)
	}
	if len(metrics.Groups) != 4 {
		t.Fatalf("got %d groups, want 4", len(metrics.Groups))
	}
	wantPlatforms := [][]string{nil, {"anthropic"}, nil, {"openai"}}
	wantAvailability := []string{"available", "", "", "available"}
	for i, group := range metrics.Groups {
		if group.Multiplier == nil || *group.Multiplier != float64(i+2) || !reflect.DeepEqual(group.DetectedPlatforms, wantPlatforms[i]) || group.ModelAvailability != wantAvailability[i] {
			t.Errorf("group %s did not isolate its malformed model fields: %+v", group.ID, group)
		}
	}
	if metrics.Groups[0].Platform == nil || *metrics.Groups[0].Platform != "openai" {
		t.Fatal("legacy platform changed while reading the new fields")
	}
	if err := json.Unmarshal([]byte(`{"groups":[{"id":"a","multiplier":{}}]}`), &metrics); err == nil {
		t.Fatal("an error in an original group field was incorrectly hidden")
	}
}

func TestNewAPIModelCatalogRedisRoundTrip(t *testing.T) {
	rawURL := os.Getenv("TEST_REDIS_URL")
	if rawURL == "" {
		t.Skip("TEST_REDIS_URL is required for isolated Redis acceptance")
	}
	options, err := redis.ParseURL(rawURL)
	if err != nil {
		t.Fatal("invalid Redis fixture configuration")
	}
	client := redis.NewClient(options)
	t.Cleanup(func() { _ = client.Close() })
	user := fmt.Sprintf("model-catalog-fixture-%d", time.Now().UnixNano())
	site := &Site{ID: user + "-site", UserID: user, Platform: PlatformNewAPI, Metrics: Metrics{Groups: []GroupInfo{
		{ID: "one", Name: "Good category", DetectedPlatforms: []string{"anthropic"}, ModelAvailability: "available"},
		{ID: "two", Name: "Good availability", DetectedPlatforms: []string{"openai"}, ModelAvailability: "unavailable"},
	}}}
	ctx := t.Context()
	cache := NewRedisSiteCache(client)
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := cache.Delete(cleanup, site.ID, user); err != nil {
			t.Error("could not remove isolated model catalog fixture")
		}
	})
	if err := cache.Set(ctx, site); err != nil {
		t.Fatal("could not store isolated model catalog fixture")
	}
	stored, err := cache.Get(ctx, site.ID)
	if err != nil || stored == nil || !reflect.DeepEqual(stored.Metrics.Groups, site.Metrics.Groups) {
		t.Fatal("valid model fields did not survive Redis round trip")
	}
	raw, err := client.Get(ctx, siteKey(site.ID)).Bytes()
	var payload struct {
		ID      string `json:"id"`
		UserID  string `json:"userId"`
		Metrics struct {
			Groups []map[string]any `json:"groups"`
		} `json:"metrics"`
	}
	if err != nil || json.Unmarshal(raw, &payload) != nil || len(payload.Metrics.Groups) != 2 {
		t.Fatal("could not read the fixture representation")
	}
	payload.Metrics.Groups[0]["modelAvailability"] = true
	payload.Metrics.Groups[1]["detectedPlatforms"] = []any{"openai", 7}
	raw, err = json.Marshal(payload)
	if err != nil || client.Set(ctx, siteKey(site.ID), raw, time.Minute).Err() != nil {
		t.Fatal("could not install the malformed fixture")
	}
	want := site.Metrics.Groups
	want[0].ModelAvailability = ""
	want[1].DetectedPlatforms = nil
	stored, err = cache.Get(ctx, site.ID)
	if err != nil || stored == nil || !reflect.DeepEqual(stored.Metrics.Groups, want) {
		t.Fatal("single-site read did not isolate the invalid fields")
	}
	sites, err := cache.ListByUser(ctx, user)
	if err != nil || len(sites) != 1 || !reflect.DeepEqual(sites[0].Metrics.Groups, want) {
		t.Fatal("workspace list did not isolate the invalid fields")
	}
}

func TestNewAPIModelCatalogMetrics(t *testing.T) {
	cases := []struct {
		name       string
		models     string
		code       string
		group      string
		available  string
		empty      string
		categories []string
		repeatData bool
	}{
		{"vendor ID and decimal zero", `[{"model_name":"claude-example","owner_by":"","vendor_id":1,"enable_groups":["claude"]}]`, "0.0", "own", "available", "unavailable", []string{"anthropic"}, false},
		{"both association fields and exponent zero", `[{"model_name":"claude-example","vendor_id":-1,"enable_groups":[],"enable_group":" claude "}]`, "0e0", "own", "available", "unavailable", []string{"anthropic"}, false},
		{"non-integer vendor ID", `[{"model_name":"example","vendor_id":1.0000000000000001,"enable_groups":["claude"]}]`, "0", "own", "available", "unavailable", []string{"unknown"}, false},
		{"no account group", `[{"model_name":"claude-example","vendor_id":1,"enable_groups":["claude"]}]`, "0", "", "", "", []string{"anthropic"}, false},
		{"empty catalog", `[]`, "0", "own", "unavailable", "unavailable", nil, false},
		{"duplicate price data", `[{"model_name":"claude-example","vendor_id":1,"enable_groups":["claude"]}]`, "0", "own", "", "", nil, true},
		{"duplicate enable_groups", `[{"model_name":"claude-example","vendor_id":1,"enable_groups":["claude"],"enable_groups":[]}]`, "0", "own", "", "", nil, false},
		{"duplicate enable_group", `[{"model_name":"claude-example","vendor_id":1,"enable_group":"claude","enable_group":[]}]`, "0", "own", "", "", nil, false},
		{"duplicate model_name", `[{"model_name":"claude-example","model_name":"duplicate","vendor_id":1,"enable_groups":[]}]`, "0", "own", "", "", nil, false},
		{"invalid alias cannot be ignored", `[{"model_name":"claude-example","vendor_id":1,"enable_groups":["claude"],"enable_group":[7]}]`, "0", "own", "", "", nil, false},
		{"unrelated duplicate tolerated", `[{"model_name":"claude-example","vendor_id":1,"enable_groups":["claude"],"note":1,"note":2}]`, "0", "own", "available", "unavailable", []string{"anthropic"}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pricing := fmt.Sprintf(`{"code":%s,"group_ratio":{"claude":3,"empty":2,"own":1},"usable_group":{"claude":"a","empty":"b","own":"c","auto":"d"},"data":%s,"vendors":[{"id":1,"name":"Anthropic"},{"id":-1,"name":"Anthropic"}]`, tc.code, tc.models)
			if tc.repeatData {
				pricing += `,"data":[]`
			}
			metrics := fixtureCatalogMetrics(t, tc.group, `{"data":{"claude":{"ratio":2},"empty":{"ratio":2},"own":{"ratio":1}}}`, pricing+"}")
			if rate := newAPIGroupRatio("claude", metrics.Groups); len(metrics.Groups) != 4 || rate == nil || *rate != 2 {
				t.Fatalf("want four groups and the signed-in user's Claude rate of 2, got %v", metrics.Groups)
			}
			encoded, err := json.Marshal(metrics.Groups)
			if err != nil {
				t.Fatal(err)
			}
			var groups []catalogGroupObservation
			if err := json.Unmarshal(encoded, &groups); err != nil {
				t.Fatal(err)
			}
			for _, group := range groups {
				switch group.Name {
				case "claude":
					if group.Platform != nil || group.ModelAvailability != tc.available || !reflect.DeepEqual(group.DetectedPlatforms, tc.categories) {
						t.Errorf("unexpected classification for claude: %+v", group)
					}
				case "empty":
					if group.ModelAvailability != tc.empty || len(group.DetectedPlatforms) != 0 {
						t.Errorf("unexpected classification for empty group: %+v", group)
					}
				case "auto", "own":
					if group.ModelAvailability != "" {
						t.Errorf("special group received a confirmed model status: %+v", group)
					}
				}
			}
		})
	}
}

func TestNewAPIModelCatalogKeepsObservedGroupDistribution(t *testing.T) {
	claude := []string{
		"claude-ultra", "claude-max", "ccmax-ext", "ccmax-cheap", "ccmax-ext-cheap", "claude-ultra-cheap",
		"claude-pro", "claude-pro-cheap", "kiro-power", "claude-神秘官key", "claude-max-vip",
		"Aws_Bedrock_Claude", "awsq-claude", "ccmax-0注入",
	}
	empty := []string{"ccmax-web", "codex-下游", "codex-神秘官key", "cursor-claude", "gemini", "kimi"}
	var other []string
	for i := range 34 {
		other = append(other, fmt.Sprintf("other-fixture-%02d", i+1))
	}
	ratios, usable, groups := map[string]int{}, map[string]string{}, map[string]map[string]int{}
	expected := map[string]catalogGroupObservation{}
	for _, population := range []struct {
		names        []string
		category     []string
		availability string
	}{
		{claude, []string{"anthropic"}, "available"},
		{other, []string{"openai"}, "available"},
		{empty, nil, "unavailable"},
		{[]string{"auto", "下游用户"}, nil, ""},
	} {
		for _, name := range population.names {
			ratios[name], usable[name], groups[name] = 1, name, map[string]int{"ratio": 1}
			expected[name] = catalogGroupObservation{DetectedPlatforms: population.category, ModelAvailability: population.availability}
		}
	}
	rawGroups, err := json.Marshal(map[string]any{"data": groups})
	if err != nil {
		t.Fatal(err)
	}
	models := []map[string]any{
		{"model_name": "fixture-claude", "owner_by": "", "vendor_id": 1, "enable_groups": claude},
		{"model_name": "fixture-openai", "owner_by": "", "vendor_id": 2, "enable_groups": append(other, "not-in-group-directory")},
	}
	rawPricing, err := json.Marshal(map[string]any{
		"data": models, "group_ratio": ratios, "usable_group": usable,
		"vendors": []map[string]any{{"id": 1, "name": "Anthropic"}, {"id": 2, "name": "OpenAI"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	metrics := fixtureCatalogMetrics(t, "下游用户", string(rawGroups), string(rawPricing))
	if len(metrics.Groups) != 56 {
		t.Fatalf("catalog changed group membership: %d groups", len(metrics.Groups))
	}
	for _, group := range metrics.Groups {
		want, exists := expected[group.Name]
		if !exists || group.Platform != nil || !reflect.DeepEqual(group.DetectedPlatforms, want.DetectedPlatforms) || group.ModelAvailability != want.ModelAvailability {
			t.Errorf("unexpected metadata or legacy platform for %s: %+v", group.Name, group)
		}
	}
}
