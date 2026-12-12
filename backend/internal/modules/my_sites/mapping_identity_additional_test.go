package my_sites

import (
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"transithub/backend/internal/modules/upstream"
	"transithub/backend/internal/shared/authctx"
)

type mappingTestSite struct {
	names            []string
	groups, verifies int
	writes           []string
	refresh, onWrite func()
}

func mappingTestMetrics(rate float64) upstream.Metrics {
	return upstream.Metrics{Groups: []upstream.GroupInfo{{Name: "source", Multiplier: &rate}}}
}

func mappingTestPolicy(name string) GroupMapping {
	return GroupMapping{OwnGroup: name, EnableAutoPricing: true, AutoPricingSource: "primary_upstream", PrimaryUpstreamSiteID: "site", PrimaryUpstreamGroupName: "source", UpstreamTargets: []UpstreamGroupRef{{SiteID: "site", GroupName: "source"}}, AdjustThresholdPercent: 50}
}

func (m *mappingTestSite) service(t *testing.T) (*Service, *testStateRepo) {
	t.Helper()
	session := upstream.Session{Platform: upstream.PlatformSub2API, BaseURL: "https://groups.invalid", AccessToken: "synthetic"}
	svc, repo := scopedTestService(&scopedAdditionalRepo{}, session, func(r *http.Request) (*http.Response, error) {
		switch r.URL.Path {
		case "/api/v1/auth/me":
			m.verifies++
			return scopedResponse(`{"code":0,"data":{"role":"admin"}}`, 200), nil
		case "/api/v1/auth/refresh":
			if m.refresh == nil {
				return scopedResponse(`{"code":0,"data":{"access_token":"synthetic"}}`, 200), nil
			}
			refresh := m.refresh
			m.refresh = nil
			refresh()
			return scopedResponse(`{"code":0,"data":{"access_token":"refreshed","expires_in":3600}}`, 200), nil
		case "/api/v1/admin/groups":
			m.groups++
			groups := make([]map[string]any, len(m.names))
			for i, name := range m.names {
				groups[i] = map[string]any{"id": i + 1, "name": name, "rate_multiplier": 1}
			}
			data, _ := json.Marshal(map[string]any{"code": 0, "data": groups})
			return scopedResponse(string(data), 200), nil
		default:
			if !strings.HasPrefix(r.URL.Path, "/api/v1/admin/groups/") {
				t.Fatalf("unexpected path %s", r.URL.Path)
			}
			if r.Method == http.MethodPut {
				var body struct {
					Rate float64 `json:"rate_multiplier"`
				}
				if json.NewDecoder(r.Body).Decode(&body) != nil || body.Rate != 1.2 {
					t.Fatal("incorrect price")
				}
				m.writes = append(m.writes, strings.TrimPrefix(r.URL.Path, "/api/v1/admin/groups/"))
				if m.onWrite != nil {
					m.onWrite()
				}
			}
			return scopedResponse(`{"code":0,"data":{}}`, 200), nil
		}
	})
	svc.upstreamLookup = testUpstreamLookup{sites: map[string]*upstream.Site{"site": {ID: "site", UserID: "u", AdminAccountID: "w", Status: upstream.StatusConnected, LastSyncedAt: int64Ptr(1), Metrics: mappingTestMetrics(1.2)}}}
	return svc, repo
}

func mappingTestRequest(t *testing.T, s *Service, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	mux := http.NewServeMux()
	RegisterRoutes(mux, s)
	req := httptest.NewRequestWithContext(authctx.WithUserID(t.Context(), "u"), method, "/api/my-sites/"+path, strings.NewReader(body))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

func TestMappingExactOptionsSaveAndRun(t *testing.T) {
	for _, name := range []string{"GPT", "GPT "} {
		t.Run(name, func(t *testing.T) {
			site := &mappingTestSite{names: []string{name}}
			svc, repo := site.service(t)
			svc.connRepository = &testConnRepo{connection: &RealConnection{UserID: "u", WorkspaceAdminAccountID: "w", UpstreamSiteID: "site", UpstreamGroupName: "source", OwnGroupIDs: []string{"1"}, PricingMappingEnabled: true}}
			read := func(query string) MappingOptionsResponse {
				rec := mappingTestRequest(t, svc, http.MethodGet, "mapping-options"+query, "")
				var options MappingOptionsResponse
				if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &options) != nil || len(options.OwnGroups) != 1 {
					t.Fatal("options request failed")
				}
				return options
			}
			if got := read(""); got.OwnGroups[0].GroupName != "GPT" || got.StoredOwnGroupNames != nil || got.Mappings[0].OwnGroup != "GPT" {
				t.Fatal("default options changed")
			}
			if got := read("?exactNames=1"); got.OwnGroups[0].GroupName != name || got.StoredOwnGroupNames == nil || len(got.StoredOwnGroupNames) != 0 || got.Mappings[0].OwnGroup != name || len(repo.saves) != 0 {
				t.Fatal("temporary target became stored or name trimmed")
			}
			repo.state.Mappings = []GroupMapping{{OwnGroup: "old "}, {OwnGroup: "old "}}
			if got := read("?exactNames=1"); !reflect.DeepEqual(got.StoredOwnGroupNames, []string{"old ", "old "}) || !reflect.DeepEqual(got.StaleOwnGroups, []string{"old "}) {
				t.Fatal("lost original stored names")
			}
			repo.state.Mappings = nil
			req := MappingRequest{OwnGroup: name, PercentageIncrease: floatPtr(0), EnableAutoPricing: true, AutoPricingSource: "primary_upstream", PrimaryUpstreamSiteID: "site", PrimaryUpstreamGroupName: "source", UpstreamTargets: mappingTestPolicy(name).UpstreamTargets}
			if _, err := svc.SaveMapping(t.Context(), "u", req); err != nil || repo.state.Mappings[0].OwnGroup != name {
				t.Fatalf("patch: %v", err)
			}
			repo.state.OwnGroups = []GroupOption{{Name: name}}
			got, err := svc.RunAutoPricingNow(t.Context(), "u", AutoPricingRunRequest{OwnGroup: name})
			if err != nil || got.Result.Status != "applied" || got.Mapping.OwnGroup != name || !reflect.DeepEqual(site.writes, []string{"1"}) || repo.state.OwnGroups[0].Multiplier != 1.2 {
				t.Fatalf("run: %v %v", err, got.Result.Status)
			}
			if _, err := svc.SaveMappings(t.Context(), "u", []MappingRequest{req}); err != nil {
				t.Fatalf("put: %v", err)
			}
			if got := read("?exactNames=1"); len(got.Mappings) != 1 || got.Mappings[0].OwnGroup != name || got.Mappings[0].LastAutoPricingRun == nil || !reflect.DeepEqual(got.StoredOwnGroupNames, []string{name}) || len(got.StaleOwnGroups) != 0 {
				t.Fatal("round trip changed name/status")
			}
		})
	}
}

func TestMappingExactRejectsConflictsWithoutWriting(t *testing.T) {
	for _, tc := range []struct {
		method, path, body string
		latest             []GroupMapping
	}{
		{"DELETE", "mappings/GPT%20", "", []GroupMapping{{OwnGroup: "GPT "}, {OwnGroup: "GPT "}}},
		{"DELETE", "mappings/GPT%20", "", []GroupMapping{{OwnGroup: "GPT"}}},
		{"PATCH", "mappings", `{"mapping":{"ownGroup":"GPT"}}`, []GroupMapping{{OwnGroup: "GPT "}}},
		{"PATCH", "mappings", `{"mapping":{"ownGroup":"GPT"}}`, []GroupMapping{{OwnGroup: "GPT"}, {OwnGroup: "gpt "}}},
		{"PUT", "mappings", `{"mappings":[{"ownGroup":"GPT "},{"ownGroup":"gpt"}]}`, nil},
		{"PUT", "mappings", `{"mappings":[{"ownGroup":"GPT "}]}`, []GroupMapping{{OwnGroup: "GPT"}}},
		{"PUT", "mappings", `{"mappings":[]}`, []GroupMapping{{OwnGroup: "GPT"}, {OwnGroup: "gpt "}}},
	} {
		svc, repo := (&mappingTestSite{}).service(t)
		repo.mutateBefore = func(current *State) { current.Mappings = tc.latest }
		rec := mappingTestRequest(t, svc, tc.method, tc.path, tc.body)
		if rec.Code != 409 || !strings.Contains(rec.Body.String(), ErrorMappingConflict) || len(repo.saves) > 0 {
			t.Fatalf("%s %s conflict: %d", tc.method, tc.path, rec.Code)
		}
	}
}

func TestMappingExactPricingConflictsAreLocalToOneName(t *testing.T) {
	for _, tc := range []struct {
		name  string
		names []string
		extra []GroupMapping
	}{
		{"same name", []string{"OK", "GPT", "GPT"}, nil},
		{"trim conflict", []string{"OK", "GPT "}, nil},
		{"case conflict", []string{"OK", "GPT", "gpt"}, nil},
		{"config collision", []string{"OK", "GPT"}, []GroupMapping{{OwnGroup: "GPT "}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			site := &mappingTestSite{names: tc.names}
			svc, repo := site.service(t)
			repo.state.Mappings = append([]GroupMapping{mappingTestPolicy("GPT"), mappingTestPolicy("OK")}, tc.extra...)
			repo.state.OwnGroups = []GroupOption{{Name: "OK ", Multiplier: 3}, {Name: "OK", Multiplier: 4}}
			if _, err := svc.RunAutoPricingNow(t.Context(), "u", AutoPricingRunRequest{OwnGroup: "GPT"}); err == nil || err.Error() != ErrorMappingConflict || len(site.writes) != 0 || len(repo.saves) != 0 {
				t.Fatalf("manual conflict: %v", err)
			}
			svc.ApplyAutoPricingAfterSync(t.Context(), "u", "w", "site", "site", mappingTestMetrics(1), mappingTestMetrics(1.2))
			if !reflect.DeepEqual(site.writes, []string{"1"}) || repo.state.Mappings[0].LastAutoPricingRun != nil || repo.state.Mappings[1].LastAutoPricingRun == nil || repo.state.OwnGroups[0].Multiplier != 3 || repo.state.OwnGroups[1].Multiplier != 4 {
				t.Fatalf("unexpected target or status, writes: %v", site.writes)
			}
		})
	}
}

func TestMappingExactRemoteSuccessReportsLocalFailure(t *testing.T) {
	for _, mode := range []string{"deleted", "collision", "save"} {
		t.Run(mode, func(t *testing.T) {
			site := &mappingTestSite{names: []string{"GPT "}}
			svc, repo := site.service(t)
			repo.state.Mappings = []GroupMapping{mappingTestPolicy("GPT ")}
			site.onWrite = func() {
				switch mode {
				case "deleted":
					repo.state.Mappings = nil
				case "collision":
					repo.state.Mappings = append(repo.state.Mappings, GroupMapping{OwnGroup: "GPT"})
				case "save":
					repo.mutateErr = errors.New("synthetic-private-error")
				}
			}
			rec := mappingTestRequest(t, svc, "POST", "auto-pricing/run", `{"ownGroup":"GPT "}`)
			text := rec.Body.String()
			if rec.Code != 500 || !strings.Contains(text, ErrorPricingRecordFailed) || !strings.Contains(text, "已改价") || !strings.Contains(text, "不要重复运行") || strings.Contains(text, "synthetic-private-error") || len(site.writes) != 1 || len(repo.saves) != 0 {
				t.Fatalf("response failed to distinguish remote success: %d", rec.Code)
			}
		})
	}
}

func TestMappingExactRefreshKeepsConcurrentChanges(t *testing.T) {
	for _, trigger := range []string{"manual", "sync"} {
		for _, mode := range []string{"deleted", "replaced", "signed out", "save failed", "gone"} {
			t.Run(trigger+"/"+mode, func(t *testing.T) {
				site := &mappingTestSite{names: []string{"GPT "}}
				svc, repo := site.service(t)
				repo.state.Session.RefreshToken = "synthetic"
				repo.state.Mappings = []GroupMapping{mappingTestPolicy("GPT ")}
				site.refresh = func() {
					switch mode {
					case "deleted":
						if _, err := svc.RemoveMapping(t.Context(), "u", "GPT "); err != nil {
							t.Fatalf("interleaved delete: %v", err)
						}
						repo.state.OwnGroups = []GroupOption{{Name: "kept"}}
					case "replaced":
						repo.state.Session.AccessToken = "new-login"
					case "signed out":
						repo.state.Session = upstream.Session{}
					case "save failed":
						repo.mutateErr = errors.New("synthetic-private-error")
					case "gone":
						repo.state = nil
					}
				}
				if trigger == "sync" {
					svc.ApplyAutoPricingAfterSync(t.Context(), "u", "w", "site", "site", mappingTestMetrics(1), mappingTestMetrics(1.2))
				} else if _, err := svc.RunAutoPricingNow(t.Context(), "u", AutoPricingRunRequest{OwnGroup: "GPT "}); err == nil {
					t.Fatal("continued using the old configuration")
				}
				if len(site.writes) != 0 || site.groups != 0 {
					t.Fatal("continued to pricing after refresh")
				}
				if mode == "deleted" {
					if len(repo.state.Mappings) != 0 || len(repo.state.OwnGroups) != 1 || repo.state.OwnGroups[0].Name != "kept" || repo.state.Session.AccessToken != "refreshed" || len(repo.saves) != 2 {
						t.Fatal("latest state was overwritten")
					}
				} else if len(repo.saves) != 0 || site.verifies != 0 {
					t.Fatal("invalid refresh reached verify or save")
				}
			})
		}
	}
}

func TestMappingExactDeleteOtherNameAndRetry(t *testing.T) {
	for _, pair := range []struct{ current, obsolete, escaped string }{
		{"GPT", "GPT ", "GPT%20"},
		{"GPT ", "GPT", "GPT"},
	} {
		svc, repo := (&mappingTestSite{names: []string{pair.current}}).service(t)
		current := GroupMapping{OwnGroup: pair.current, LastAutoPricingRun: &AutoPricingRunStatus{Status: "skipped"}}
		repo.state.Mappings = []GroupMapping{current, mappingTestPolicy(pair.obsolete)}
		for _, want := range []int{http.StatusOK, http.StatusConflict} {
			rec := mappingTestRequest(t, svc, "DELETE", "mappings/"+pair.escaped, "")
			if rec.Code != want || len(repo.saves) != 1 || !reflect.DeepEqual(repo.state.Mappings, []GroupMapping{current}) {
				t.Fatalf("delete %q HTTP %d, want %d; wrong survivor or retry", pair.obsolete, rec.Code, want)
			}
		}
	}
}

func TestMappingExactSyncReportsWrittenPriceWhenStatusFails(t *testing.T) {
	site := &mappingTestSite{names: []string{"GPT "}}
	svc, repo := site.service(t)
	repo.state.Mappings = []GroupMapping{mappingTestPolicy("GPT ")}
	repo.mutateErr = errors.New("synthetic-private-error")
	var logs strings.Builder
	previous := log.Writer()
	log.SetOutput(&logs)
	defer log.SetOutput(previous)
	svc.ApplyAutoPricingAfterSync(t.Context(), "u", "w", "site", "site", mappingTestMetrics(1), mappingTestMetrics(1.2))
	if len(site.writes) != 1 || len(repo.saves) != 0 || !strings.Contains(logs.String(), "主站已改价，但运行记录保存失败") || strings.Contains(logs.String(), "synthetic-private-error") || strings.Contains(logs.String(), "执行失败") {
		t.Fatal("sync must report a successful remote price change separately from a local failure")
	}
}
