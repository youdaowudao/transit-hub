package my_sites

import (
	"context"
	"net/http"
	"testing"
	"time"

	"transithub/backend/internal/modules/upstream"
)

func TestSiteRemovalRemoteOwnershipAndSharingPostgres(t *testing.T) {
	for _, scenario := range []string{"managed_key_missing", "managed_key_present", "shared_account", "shared_workspace", "shared_key", "key_identity_changed"} {
		t.Run(scenario, func(t *testing.T) {
			pool, repo := openMySitesCleanupPostgres(t)
			ctx := t.Context()
			if _, err := pool.Exec(ctx, `CREATE TABLE users(id text primary key,current_admin_account_id text);
				INSERT INTO users VALUES('user-1','workspace-1');
				CREATE TABLE admin_accounts(id text primary key,user_id text,platform text,base_url text);
				INSERT INTO admin_accounts VALUES('workspace-1','user-1','sub2api','https://main.removal.invalid'),('workspace-2','user-1','sub2api','https://main.removal.invalid')`); err != nil {
				t.Fatal(err)
			}
			sites := upstream.NewRepository(pool)
			if err := sites.EnsureSchema(ctx); err != nil {
				t.Fatal(err)
			}
			main := upstream.Session{Platform: upstream.PlatformSub2API, BaseURL: "https://main.removal.invalid", AccessToken: "synthetic-admin-session", TokenType: "Bearer"}
			source := upstream.Session{Platform: upstream.PlatformSub2API, BaseURL: "https://source.removal.invalid", AccessToken: "synthetic-source-session", TokenType: "Bearer", UserID: "8", UserIDConfirmed: true}
			enabled := true
			site := upstream.Site{ID: "site-a", UserID: "user-1", AdminAccountID: "workspace-1", Name: "fixture", BaseURL: source.BaseURL, Platform: source.Platform, RequestedPlatform: source.Platform, Enabled: &enabled, Status: upstream.StatusConnected, Session: &source}
			otherSite := site
			otherSite.ID = "site-b"
			for _, row := range []upstream.Site{site, otherSite} {
				if err := sites.SaveSite(ctx, row); err != nil {
					t.Fatal(err)
				}
			}
			if err := repo.Save(ctx, State{UserID: site.UserID, AdminAccountID: site.AdminAccountID, BaseURL: main.BaseURL, Session: main}); err != nil {
				t.Fatal(err)
			}
			row := RealConnection{ID: "row", UserID: site.UserID, WorkspaceAdminAccountID: site.AdminAccountID, UpstreamSiteID: site.ID, UpstreamGroupID: "1", UpstreamKeyID: "11", UpstreamKey: "synthetic-exclusive-key", AdminAccountID: "101", AdminPlatform: "sub2api", UpstreamPlatform: "sub2api", ProvisioningMode: ProvisioningModeManaged, Status: ConnectionStatusActive, CreatedAt: time.Now().Format(time.RFC3339Nano)}
			if scenario == "managed_key_missing" || scenario == "managed_key_present" {
				row.ProvisioningMode = ProvisioningModeManagedKey
			}
			if err := repo.SaveRealConnection(ctx, row); err != nil {
				t.Fatal(err)
			}
			other := row
			other.ID = "other"
			other.UpstreamSiteID = otherSite.ID
			other.ProvisioningMode = ProvisioningModeExisting
			switch scenario {
			case "shared_account":
				other.UpstreamKeyID = "22"
				other.UpstreamKey = "synthetic-other-key"
			case "shared_workspace":
				other.UpstreamKeyID = "22"
				other.UpstreamKey = "synthetic-other-key"
				other.WorkspaceAdminAccountID = "workspace-2"
			case "shared_key":
				other.AdminAccountID = "202"
			default:
				other.ID = ""
			}
			if other.ID != "" {
				if err := repo.SaveRealConnection(ctx, other); err != nil {
					t.Fatal(err)
				}
			}
			keyDeletes, detailReads := 0, 0
			platform := upstream.NewPlatformService(upstream.NewHTTPClient(&http.Client{Transport: scopedRoundTripper(func(r *http.Request) (*http.Response, error) {
				switch r.URL.Path {
				case "/api/v1/auth/me":
					return scopedResponse(`{"code":0,"data":{"role":"admin"}}`, 200), nil
				case "/api/v1/admin/accounts":
					if scenario == "managed_key_missing" {
						return scopedResponse(`{"code":0,"data":{"items":[],"total":0}}`, 200), nil
					}
					return scopedResponse(`{"code":0,"data":{"items":[{"id":101}],"total":1}}`, 200), nil
				case "/api/v1/admin/accounts/101":
					detailReads++
					return scopedResponse(`{"code":404,"reason":"ACCOUNT_NOT_FOUND"}`, 404), nil
				case "/api/v1/keys/11":
					if r.Method == http.MethodDelete {
						keyDeletes++
						return scopedResponse(`{"code":0,"data":{"message":"deleted"}}`, 200), nil
					}
					if scenario == "key_identity_changed" {
						return scopedResponse(`{"code":0,"data":{"id":11,"key":"synthetic-other-key"}}`, 200), nil
					}
					return scopedResponse(`{"code":0,"data":{"id":11,"key":"synthetic-exclusive-key"}}`, 200), nil
				default:
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
					return scopedResponse(`{}`, 500), nil
				}
			})}))
			safe := &stageATestSafeDeletion{apply: func(context.Context, string, string, upstream.Session, string, string) error { return nil }}
			service := NewService(repo, platform, nil)
			service.SetSafeAdminAccountDeletion(safe)
			result := service.PrepareSiteRemovalRemote(ctx, site)
			wantMain, wantKey, wantDetail := 0, 0, 0
			switch scenario {
			case "managed_key_missing":
				wantKey, wantDetail = 1, 1
			case "shared_key", "key_identity_changed":
				wantMain = 1
			}
			if safe.calls != wantMain || keyDeletes != wantKey || detailReads != wantDetail {
				t.Fatalf("remote requests main=%d key=%d detail=%d", safe.calls, keyDeletes, detailReads)
			}
			if result.DeletedAccounts != wantMain || result.DeletedKeys != wantKey {
				t.Fatalf("incorrect result counts %#v", result)
			}
			if wantKey == 0 && len(result.RemoteIssues) == 0 {
				t.Fatal("preserved remote resources not reported")
			}
		})
	}
}

func TestSiteRemovalRejectsStaleMappingsAndPreservesSessionUpdatesPostgres(t *testing.T) {
	pool, repo := openMySitesCleanupPostgres(t)
	ctx := t.Context()
	if _, err := pool.Exec(ctx, `CREATE TABLE upstream_sites(id text primary key,user_id text,admin_account_id text);
	INSERT INTO upstream_sites VALUES('site-b','user-1','workspace-1'),('foreign','user-1','workspace-2')`); err != nil {
		t.Fatal(err)
	}
	main := upstream.Session{Platform: upstream.PlatformSub2API, BaseURL: "https://main.removal.invalid", AccessToken: "synthetic-admin-session", TokenType: "Bearer"}
	state := State{UserID: "user-1", AdminAccountID: "workspace-1", BaseURL: main.BaseURL, Session: main, Mappings: []GroupMapping{{OwnGroup: "keep", UpstreamTargets: []UpstreamGroupRef{{SiteID: "site-b", GroupName: "B"}}}}, OwnGroups: []GroupOption{{Name: "keep", Multiplier: 1.2}}}
	if err := repo.Save(ctx, state); err != nil {
		t.Fatal(err)
	}
	platform := upstream.NewPlatformService(upstream.NewHTTPClient(&http.Client{Transport: scopedRoundTripper(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path != "/api/v1/auth/me" {
			t.Errorf("unexpected request %s", r.URL.Path)
		}
		return scopedResponse(`{"code":0,"data":{"role":"admin"}}`, 200), nil
	})}))
	service := NewService(repo, platform, nil)
	service.SetAdminAccountResolver(testAdminResolver{currentID: "workspace-1"})
	for _, id := range []string{"site-a", "foreign"} {
		stale := MappingRequest{OwnGroup: "keep", UpstreamTargets: []UpstreamGroupRef{{SiteID: id, GroupName: "A"}}}
		if _, err := service.SaveMapping(ctx, "user-1", stale); err == nil {
			t.Fatal("stale single mapping was restored")
		}
		if _, err := service.SaveMappings(ctx, "user-1", []MappingRequest{stale}); err == nil {
			t.Fatal("stale batch mapping was restored")
		}
		stale.UpstreamTargets = nil
		stale.PrimaryUpstreamSiteID = id
		if _, err := service.SaveMapping(ctx, "user-1", stale); err == nil {
			t.Fatal("stale primary-only mapping was restored")
		}
	}
	main.AccessToken = "synthetic-rotated-session"
	if err := service.SyncAdminSession(ctx, "user-1", "workspace-1", main, "fixture"); err != nil {
		t.Fatal(err)
	}
	saved, err := repo.Get(ctx, "user-1", "workspace-1")
	if err != nil || len(saved.Mappings) != 1 || saved.Mappings[0].UpstreamTargets[0].SiteID != "site-b" || len(saved.OwnGroups) != 1 || saved.Session.AccessToken != main.AccessToken {
		t.Fatal("mapping, own groups or session restoration failed")
	}
}
