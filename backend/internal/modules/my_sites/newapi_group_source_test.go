package my_sites

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"transithub/backend/internal/modules/upstream"
)

type newAPIGroupSourceLookup struct {
	site  *upstream.Site
	reads int
}

func (s *newAPIGroupSourceLookup) GetSite(_ context.Context, id string) (*upstream.Site, error) {
	s.reads++
	if s.site.ID != id {
		return nil, nil
	}
	return cloneUpstreamSite(s.site), nil
}

func TestNewAPIGroupSelectiveReadUsesActualSiteAndNoExtraLookup(t *testing.T) {
	for _, invalid := range []bool{false, true} {
		t.Run(map[bool]string{false: "valid", true: "missing-group"}[invalid], func(t *testing.T) {
			session := platformTestSession(upstream.PlatformNewAPI, "https://actual-source.invalid")
			site := &upstream.Site{ID: "site", UserID: "u", AdminAccountID: "w", Platform: upstream.PlatformNewAPI,
				BaseURL: "https://actual-source.invalid", APIURL: "https://actual-source-api.invalid", Session: &session, Status: upstream.StatusConnected}
			lookup := &newAPIGroupSourceLookup{site: site}
			calls := 0
			transport := scopedRoundTripper(func(r *http.Request) (*http.Response, error) {
				calls++
				if r.Method != http.MethodGet || r.URL.Host != "actual-source.invalid" || r.URL.Path != "/api/token/" {
					t.Fatal("selective site reader changed original network request")
				}
				token := map[string]any{"id": 11, "name": "renamed"}
				if !invalid {
					token["group"] = ""
				}
				return c5SafeResponse(r, 200, map[string]any{"success": true, "data": map[string]any{"items": []any{token}, "total": 1}}), nil
			})
			service := NewService(&testStateRepo{}, upstream.NewPlatformService(upstream.NewHTTPClient(&http.Client{Transport: transport})), lookup)
			got, err := service.ListUpstreamKeysForWorkspaceUntil(t.Context(), "u", "w", "site", []string{"11"})
			if err != nil || len(got) != 1 || calls != 1 || lookup.reads != 1 {
				t.Fatal("original selective path did not read the real site and Key exactly once")
			}
			if invalid {
				if got[0].NewAPIGroup != nil || got[0].NewAPIGroupSource != "" {
					t.Fatal("missing raw group was treated as known empty")
				}
				return
			}
			if got[0].NewAPIGroup == nil || *got[0].NewAPIGroup != "" || got[0].NewAPIGroupSource != newAPIGroupSource(site) || got[0].NewAPIGroupSource == "" {
				t.Fatal("source proof was not generated from the actual reader")
			}
			wire, _ := json.Marshal(got)
			if strings.Contains(string(wire), got[0].NewAPIGroupSource) {
				t.Fatal("source digest appeared in browser JSON")
			}
			renamed := cloneUpstreamSite(site)
			renamed.Name, renamed.RechargeRate = "renamed site", 9.5
			if newAPIGroupSource(renamed) != got[0].NewAPIGroupSource {
				t.Fatal("display-only site changes invalidated group proof")
			}
			renamed.Session.Cookie = "different-synthetic-session"
			if newAPIGroupSource(renamed) == got[0].NewAPIGroupSource {
				t.Fatal("different session credential retained the same source proof")
			}
			renamed = cloneUpstreamSite(site)
			renamed.APIURL = "https://different-api.invalid"
			if newAPIGroupSource(renamed) == got[0].NewAPIGroupSource {
				t.Fatal("different API address retained the same source proof")
			}
		})
	}
}

func TestNewAPIGroupScheduledSelectiveReadDoesNotFollowPlatformChange(t *testing.T) {
	session := platformTestSession(upstream.PlatformSub2API, "https://changed.invalid")
	lookup := &newAPIGroupSourceLookup{site: &upstream.Site{ID: "site", UserID: "u", AdminAccountID: "w", Platform: session.Platform, Session: &session}}
	transport := scopedRoundTripper(func(r *http.Request) (*http.Response, error) {
		t.Fatal("scheduled registration followed a platform change into a different Key API")
		return nil, nil
	})
	s := NewService(&testStateRepo{}, upstream.NewPlatformService(upstream.NewHTTPClient(&http.Client{Transport: transport})), lookup)
	if _, err := s.ListUpstreamKeysForWorkspaceUntil(WithNewAPIGroupRead(t.Context()), "u", "w", "site", []string{"11"}); err == nil || lookup.reads != 1 {
		t.Fatal("expected exactly one lookup and a rejected selective request")
	}
}
