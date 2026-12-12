package my_sites

import (
	"net/http"
	"testing"

	"transithub/backend/internal/modules/upstream"
)

func mappingIdentityFixture(t *testing.T) (*Service, *testStateRepo) {
	t.Helper()
	svc, repo := scopedTestService(&scopedAdditionalRepo{}, upstream.Session{Platform: upstream.PlatformSub2API, BaseURL: "https://mapping.invalid", AccessToken: "synthetic"}, func(r *http.Request) (*http.Response, error) {
		if r.URL.Path != "/api/v1/auth/me" {
			t.Errorf("unexpected call to %s", r.URL.Path)
		}
		return scopedResponse(`{"code":0,"data":{"role":"admin"}}`, 200), nil
	})
	repo.state.Mappings = []GroupMapping{{OwnGroup: "GPT", UpstreamTargets: []UpstreamGroupRef{{SiteID: "site", GroupName: "keep"}}}, {OwnGroup: "GPT ", UpstreamTargets: []UpstreamGroupRef{{SiteID: "site", GroupName: "obsolete"}}}}
	return svc, repo
}
func TestMappingIdentityRemoveOnlyExactHistoricalName(t *testing.T) {
	svc, repo := mappingIdentityFixture(t)
	if _, err := svc.RemoveMapping(t.Context(), "u", "GPT "); err != nil {
		t.Fatal(err)
	}
	check := func() {
		got := repo.state.Mappings
		if len(got) != 1 || got[0].OwnGroup != "GPT" || len(got[0].UpstreamTargets) != 1 || got[0].UpstreamTargets[0].GroupName != "keep" {
			t.Fatalf("removed current mapping instead of the historical name, count=%d", len(got))
		}
	}
	check()
	if _, err := svc.RemoveMapping(t.Context(), "u", "GPT "); err == nil {
		t.Fatal("retry matched a different group")
	}
	check()
}
func TestMappingIdentityRunMustNotUpdateFirstAmbiguousRow(t *testing.T) {
	svc, repo := mappingIdentityFixture(t)
	_, err := svc.persistAutoPricingRunStatus(t.Context(), "u", "w", autoPricingResult{OwnGroup: "GPT ", Status: "applied"}, "manual", pointerFloat64(.23))
	if err == nil || len(repo.saves) != 0 {
		t.Fatal("pricing result written although the names collide")
	}
}
func TestMappingIdentityCleanupCannotRestoreEnabledStrategy(t *testing.T) {
	svc, repo := mappingIdentityFixture(t)
	repo.state.Mappings[0].EnableAutoPricing = true
	if _, err := svc.RemoveMapping(t.Context(), "u", "GPT "); err == nil || len(repo.saves) != 0 {
		t.Fatal("cleanup could re-enable a blocked automatic pricing strategy")
	}
}
