package my_sites

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"transithub/backend/internal/modules/upstream"
	"transithub/backend/internal/shared/authctx"
)

// Public DELETE route, real repositories, isolated PG schema and synthetic transport.
func TestSiteRemovalClearsReferencesEvenWhenMainDeletionFails(t *testing.T) {
	for _, scenario := range []string{"remote_rejected", "remote_pending", "remote_deleted", "mapping_only", "local_rollback"} {
		t.Run(scenario, func(t *testing.T) {
			pool, connections := openMySitesCleanupPostgres(t)
			ctx := t.Context()
			_, err := pool.Exec(ctx, `CREATE TABLE users(id text primary key,current_admin_account_id text);
				INSERT INTO users VALUES('user-1','workspace-1');
				CREATE TABLE admin_accounts(user_id text,id text primary key,created_at timestamptz,platform text,base_url text);
				INSERT INTO admin_accounts VALUES('user-1','workspace-1',now(),'sub2api','https://main.removal-fixture.invalid'),('user-1','workspace-2',now(),'sub2api','https://other-main.removal-fixture.invalid');
				CREATE TABLE group_rate_snapshots(id text,user_id text,admin_account_id text,site_id text);
				INSERT INTO group_rate_snapshots VALUES('snapshot-a','user-1','workspace-1','site-a'),('snapshot-b','user-1','workspace-1','site-b');
				CREATE TABLE connection_health_states(connection_id text,user_id text,admin_account_id text,upstream_site_id text);
				INSERT INTO connection_health_states VALUES('old-state','user-1','workspace-1','site-a'),('orphan-state','user-1','workspace-1','site-a'),('main-independent','user-1','workspace-1',''),('other-state','user-1','workspace-1','site-b'),('other-workspace-state','user-1','workspace-2','site-a');
				CREATE TABLE connection_health_events(connection_id text);
				INSERT INTO connection_health_events VALUES('old-state')`)
			if err != nil {
				t.Fatal(err)
			}
			sites := upstream.NewRepository(pool)
			if err := sites.EnsureSchema(ctx); err != nil {
				t.Fatal(err)
			}
			mainSession := upstream.Session{Platform: upstream.PlatformSub2API, BaseURL: "https://main.removal-fixture.invalid", AccessToken: "synthetic-main-removal-session", TokenType: "Bearer"}
			if scenario == "remote_deleted" {
				expired := time.Now().Add(-time.Minute).UnixMilli()
				mainSession.ExpiresAt = &expired
				mainSession.RefreshToken = "synthetic-main-refresh-token"
			}
			siteSession := upstream.Session{Platform: upstream.PlatformSub2API, BaseURL: "https://source.removal-fixture.invalid", AccessToken: "synthetic-source-removal-session", TokenType: "Bearer", UserID: "8", UserIDConfirmed: true}
			enabled := true
			site := upstream.Site{ID: "site-a", UserID: "user-1", AdminAccountID: "workspace-1", Name: "synthetic-site", BaseURL: siteSession.BaseURL, Platform: upstream.PlatformSub2API, RequestedPlatform: upstream.PlatformSub2API, Enabled: &enabled, Status: upstream.StatusConnected, Session: &siteSession}
			otherSite := site
			otherSite.ID = "site-b"
			for _, row := range []upstream.Site{site, otherSite} {
				if err := sites.SaveSite(ctx, row); err != nil {
					t.Fatal(err)
				}
			}
			target := UpstreamGroupRef{SiteID: site.ID, GroupName: "A"}
			other := UpstreamGroupRef{SiteID: otherSite.ID, GroupName: "B"}
			mappings := []GroupMapping{
				{OwnGroup: "A", UpstreamTargets: []UpstreamGroupRef{target}, EnableAutoPricing: true, AutoPricingSource: "primary_upstream", PrimaryUpstreamSiteID: site.ID, PrimaryUpstreamGroupName: "A"},
				{OwnGroup: "mixed", UpstreamTargets: []UpstreamGroupRef{target, other}, EnableAutoPricing: true, AutoPricingSource: "primary_upstream", PrimaryUpstreamSiteID: site.ID, PrimaryUpstreamGroupName: "A", FixedIncrease: .42},
				{OwnGroup: "primary-only", UpstreamTargets: []UpstreamGroupRef{other}, EnableAutoPricing: true, PrimaryUpstreamSiteID: site.ID, PrimaryUpstreamGroupName: "A"},
				{OwnGroup: "empty-old", UpstreamTargets: []UpstreamGroupRef{}},
				{OwnGroup: "other-only", UpstreamTargets: []UpstreamGroupRef{other}, EnableAutoPricing: true, PrimaryUpstreamSiteID: otherSite.ID, PrimaryUpstreamGroupName: "B"},
				{OwnGroup: "old-primary-only-no-target", PrimaryUpstreamSiteID: site.ID, PrimaryUpstreamGroupName: "A"},
			}
			if err := connections.Save(ctx, State{UserID: "user-1", AdminAccountID: "workspace-1", BaseURL: mainSession.BaseURL, Session: mainSession, Mappings: mappings}); err != nil {
				t.Fatal(err)
			}
			if err := connections.Save(ctx, State{UserID: "user-1", AdminAccountID: "workspace-2", Mappings: []GroupMapping{{OwnGroup: "unrelated-workspace", UpstreamTargets: []UpstreamGroupRef{target}}}}); err != nil {
				t.Fatal(err)
			}
			conn := RealConnection{ID: "managed-row", UserID: "user-1", WorkspaceAdminAccountID: "workspace-1", UpstreamSiteID: site.ID, UpstreamGroupID: "1", UpstreamGroupName: "A", UpstreamKeyID: "11", UpstreamKey: "synthetic-removal-dedicated-key", AdminAccountID: "101", AdminAccountName: "删除验收账号", AdminPlatform: "sub2api", UpstreamPlatform: "sub2api", ProvisioningMode: ProvisioningModeManaged, Status: ConnectionStatusActive, CreatedAt: time.Now().UTC().Format(time.RFC3339Nano)}
			old := conn
			old.ID, old.AdminAccountID, old.UpstreamKeyID, old.UpstreamKey = "old-row", "", "", ""
			old.Status, old.ProvisioningMode = ConnectionStatusMissing, ProvisioningModeExisting
			unrelated := conn
			unrelated.ID, unrelated.UpstreamSiteID, unrelated.AdminAccountID, unrelated.UpstreamKeyID, unrelated.UpstreamKey = "unrelated", otherSite.ID, "202", "12", "synthetic-other-key"
			unrelated.ProvisioningMode = ProvisioningModeExisting
			if scenario != "mapping_only" {
				for _, row := range []RealConnection{conn, old} {
					if err := connections.SaveRealConnection(ctx, row); err != nil {
						t.Fatal(err)
					}
				}
				// An older runtime row may have the connection ID but no site ID.
				if _, err := pool.Exec(ctx, "INSERT INTO connection_health_states VALUES('managed-row','user-1','workspace-1','')"); err != nil {
					t.Fatal(err)
				}
			}
			if err := connections.SaveRealConnection(ctx, unrelated); err != nil {
				t.Fatal(err)
			}
			keyDeletes := 0
			platform := upstream.NewPlatformService(upstream.NewHTTPClient(&http.Client{Transport: scopedRoundTripper(func(r *http.Request) (*http.Response, error) {
				switch {
				case r.URL.Host == "main.removal-fixture.invalid" && r.URL.Path == "/api/v1/auth/refresh":
					return scopedResponse(`{"code":0,"data":{"access_token":"synthetic-refreshed-main-token","refresh_token":"synthetic-new-refresh-token","expires_in":3600}}`, 200), nil
				case r.URL.Host == "main.removal-fixture.invalid" && r.URL.Path == "/api/v1/auth/me":
					if scenario == "remote_deleted" && r.Header.Get("Authorization") != "Bearer synthetic-refreshed-main-token" {
						return scopedResponse(`{"code":401,"message":"expired fixture token"}`, 401), nil
					}
					return scopedResponse(`{"code":0,"data":{"role":"admin"}}`, 200), nil
				case r.URL.Host == "main.removal-fixture.invalid" && r.URL.Path == "/api/v1/admin/accounts":
					return scopedResponse(`{"code":0,"data":{"items":[{"id":101}],"total":1}}`, 200), nil
				case r.URL.Host == "main.removal-fixture.invalid" && r.URL.Path == "/api/v1/admin/accounts/101":
					return scopedResponse(`{"code":0,"data":{"id":101}}`, 200), nil
				case r.URL.Host == "source.removal-fixture.invalid" && r.URL.Path == "/api/v1/keys/11" && r.Method == http.MethodGet:
					return scopedResponse(`{"code":0,"data":{"id":11,"key":"synthetic-removal-dedicated-key","group_id":1}}`, 200), nil
				case r.URL.Host == "source.removal-fixture.invalid" && r.URL.Path == "/api/v1/keys/11" && r.Method == http.MethodDelete:
					keyDeletes++
					return scopedResponse(`{"code":0,"data":{"message":"deleted"}}`, 200), nil
				default:
					t.Errorf("unexpected synthetic request method=%s path=%s", r.Method, r.URL.Path)
					return scopedResponse(`{}`, 500), nil
				}
			})}))
			safe := &stageATestSafeDeletion{apply: func(_ context.Context, user, workspace string, session upstream.Session, account, source string) error {
				if user != "user-1" || workspace != "workspace-1" || account != "101" || source != "manual_delete" {
					t.Errorf("incorrect main deletion target")
				}
				if scenario == "remote_pending" {
					return errors.New("remote action requires confirmation")
				}
				if scenario != "remote_deleted" {
					return errors.New("admin.connectionHealth.errors.sub2apiGroupLastUsable")
				}
				if session.AccessToken != "synthetic-refreshed-main-token" {
					t.Fatal("main session must be refreshed via existing flow before deletion")
				}
				return nil
			}}
			cache := &siteRemovalFixtureCache{sites: map[string]*upstream.Site{site.ID: &site, otherSite.ID: &otherSite}}
			sourceService := upstream.NewService(platform, sites, nil, cache)
			t.Cleanup(sourceService.Close)
			sourceService.SetBackgroundTasksDisabled(true)
			resolver := testAdminResolver{currentID: "workspace-1"}
			sourceService.SetAdminAccountResolver(resolver)
			service := NewService(connections, platform, sourceService)
			service.SetAdminAccountResolver(resolver)
			service.SetSafeAdminAccountDeletion(safe)
			sourceService.SetSiteReferenceChecker(service)
			mux := http.NewServeMux()
			upstream.RegisterRoutes(mux, sourceService, resolver)
			if scenario == "local_rollback" {
				if _, err := pool.Exec(ctx, `CREATE FUNCTION reject_site_removal() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'synthetic rollback'; END $$;
				CREATE TRIGGER reject_site_removal BEFORE DELETE ON upstream_sites FOR EACH ROW EXECUTE FUNCTION reject_site_removal()`); err != nil {
					t.Fatal(err)
				}
			}
			request := httptest.NewRequest(http.MethodDelete, "/api/upstream-sites/site-a", nil)
			request = request.WithContext(authctx.WithUserID(request.Context(), "user-1"))
			response := httptest.NewRecorder()
			mux.ServeHTTP(response, request)
			if scenario == "local_rollback" {
				if response.Code < 500 || safe.calls != 1 || !strings.Contains(response.Body.String(), "101") {
					t.Fatal("local rollback did not report the local failure and attempted remote deletion")
				}
				assertCleanupConnectionCount(t, pool, conn.ID, 1)
				assertRemovalFixtureRows(t, pool, "SELECT count(*) FROM upstream_sites WHERE id='site-a'", 1)
				assertRemovalFixtureRows(t, pool, "SELECT count(*) FROM connection_health_states WHERE upstream_site_id='site-a' AND admin_account_id='workspace-1'", 2)
				assertRemovalFixtureRows(t, pool, "SELECT count(*) FROM connection_health_states WHERE connection_id='managed-row'", 1)
				stored, err := connections.Get(ctx, "user-1", "workspace-1")
				if err != nil || len(stored.Mappings) != len(mappings) || stored.Mappings[1].PrimaryUpstreamSiteID != site.ID {
					t.Fatal("local failure did not retain original mappings")
				}
				if cached, _ := cache.Get(ctx, site.ID); cached == nil {
					t.Fatal("local failure lost site cache and retry entry")
				}
				return
			}
			if response.Code != http.StatusOK {
				t.Fatalf("explicit deletion should succeed despite references or remote failure; status %d body %s", response.Code, response.Body.String())
			}
			var result struct {
				Success      bool              `json:"success"`
				RemoteIssues []json.RawMessage `json:"remoteIssues"`
			}
			if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil || !result.Success {
				t.Fatal("successful deletion response missing")
			}
			if scenario == "remote_rejected" && (len(result.RemoteIssues) == 0 || !strings.Contains(response.Body.String(), "101") || safe.calls != 1 || keyDeletes != 0) {
				t.Fatal("remote protection should retain the Key, report the account and still delete locally")
			}
			if scenario == "remote_pending" && (safe.calls != 1 || keyDeletes != 0 || !strings.Contains(response.Body.String(), "主站有操作尚未确认") || !strings.Contains(response.Body.String(), "分组健康页") || !strings.Contains(response.Body.String(), "结果尚未确认")) {
				t.Fatal("pending main-site action should retain the Key, report concrete reason and recovery page, and still clean locally")
			}
			if scenario == "remote_deleted" && (safe.calls != 1 || keyDeletes != 1) {
				t.Fatalf("exclusive remote resources not deleted exactly once: accounts=%d keys=%d", safe.calls, keyDeletes)
			}
			if scenario == "mapping_only" && (safe.calls != 0 || keyDeletes != 0) {
				t.Fatal("mapping-only deletion must not issue remote deletions")
			}
			assertRemovalFixtureRows(t, pool, "SELECT count(*) FROM upstream_sites WHERE id='site-a'", 0)
			assertRemovalFixtureRows(t, pool, "SELECT count(*) FROM upstream_sites WHERE id='site-b'", 1)
			assertRemovalFixtureRows(t, pool, "SELECT count(*) FROM group_rate_snapshots WHERE site_id='site-a'", 0)
			assertRemovalFixtureRows(t, pool, "SELECT count(*) FROM group_rate_snapshots WHERE site_id='site-b'", 1)
			assertRemovalFixtureRows(t, pool, "SELECT count(*) FROM connection_health_states WHERE upstream_site_id='site-a' AND admin_account_id='workspace-1'", 0)
			assertRemovalFixtureRows(t, pool, "SELECT count(*) FROM connection_health_states", 3)
			assertRemovalFixtureRows(t, pool, "SELECT count(*) FROM connection_health_states WHERE connection_id='managed-row'", 0)
			assertRemovalFixtureRows(t, pool, "SELECT count(*) FROM connection_health_events", 1)
			assertCleanupConnectionCount(t, pool, conn.ID, 0)
			assertCleanupConnectionCount(t, pool, old.ID, 0)
			assertCleanupConnectionCount(t, pool, unrelated.ID, 1)
			stored, err := connections.Get(ctx, "user-1", "workspace-1")
			if err != nil || len(stored.Mappings) != 4 {
				t.Fatal("incorrect mapping cleanup")
			}
			byName := map[string]GroupMapping{}
			for _, mapping := range stored.Mappings {
				byName[mapping.OwnGroup] = mapping
				if mapping.PrimaryUpstreamSiteID == site.ID {
					t.Fatal("deleted primary site reference survived")
				}
				for _, ref := range mapping.UpstreamTargets {
					if ref.SiteID == site.ID {
						t.Fatal("deleted site target survived")
					}
				}
			}
			if byName["mixed"].EnableAutoPricing || byName["mixed"].FixedIncrease != .42 || len(byName["mixed"].UpstreamTargets) != 1 || byName["mixed"].UpstreamTargets[0] != other || byName["primary-only"].EnableAutoPricing || !byName["other-only"].EnableAutoPricing || byName["empty-old"].OwnGroup == "" {
				t.Fatal("retained mapping behavior changed or primary pricing remained enabled")
			}
			foreign, err := connections.Get(ctx, "user-1", "workspace-2")
			if err != nil || len(foreign.Mappings) != 1 || foreign.Mappings[0].UpstreamTargets[0] != target {
				t.Fatal("deletion escaped current workspace")
			}
			if cached, _ := cache.Get(ctx, site.ID); cached != nil {
				t.Fatal("deleted site survived in cache")
			}
		})
	}
}

func assertRemovalFixtureRows(t *testing.T, pool *pgxpool.Pool, query string, want int) {
	t.Helper()
	var count int
	if err := pool.QueryRow(t.Context(), query).Scan(&count); err != nil || count != want {
		t.Fatalf("fixture count query %s got %d want %d err=%v", query, count, want, err)
	}
}

type siteRemovalFixtureCache struct{ sites map[string]*upstream.Site }

func (c *siteRemovalFixtureCache) Get(_ context.Context, id string) (*upstream.Site, error) {
	return c.sites[id], nil
}
func (c *siteRemovalFixtureCache) Set(_ context.Context, site *upstream.Site) error {
	c.sites[site.ID] = site
	return nil
}
func (c *siteRemovalFixtureCache) Delete(_ context.Context, id, _ string) error {
	delete(c.sites, id)
	return nil
}
func (c *siteRemovalFixtureCache) ListByUser(_ context.Context, user string) ([]*upstream.Site, error) {
	var sites []*upstream.Site
	for _, site := range c.sites {
		if site.UserID == user {
			sites = append(sites, site)
		}
	}
	return sites, nil
}
func (c *siteRemovalFixtureCache) Flush(context.Context) error {
	c.sites = map[string]*upstream.Site{}
	return nil
}
