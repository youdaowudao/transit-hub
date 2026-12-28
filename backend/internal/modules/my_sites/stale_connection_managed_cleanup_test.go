package my_sites

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"transithub/backend/internal/modules/notifications"
	"transithub/backend/internal/modules/upstream"
)

// Real isolated PG transactions with synthetic remote responses. These exercise
// deletion/ownership/notification together, not just a mocked repository.
func TestStaleManagedCleanupOwnershipAndFailureTransaction(t *testing.T) {
	cases := []struct {
		name                                         string
		mismatch, shared, remoteFailed, noticeFailed bool
		deletes, remaining, notices                  int
	}{
		{name: "owned-success", deletes: 1},
		{name: "same-id-different-value", mismatch: true, notices: 1},
		{name: "alias-shared-other-workspace", shared: true},
		{name: "shared-retained-after-local-unlink", shared: true},
		{name: "shared-retained-after-local-unlink-default-port", shared: true},
		{name: "shared-retained-after-local-unlink-host-case", shared: true},
		{name: "upstream-rejected", remoteFailed: true, deletes: 1, notices: 1},
		{name: "notice-save-rollback", remoteFailed: true, noticeFailed: true, deletes: 1, remaining: 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pool, repo := openMySitesCleanupPostgres(t)
			ctx := t.Context()
			if _, err := pool.Exec(ctx, `CREATE TABLE users(id text primary key,current_admin_account_id text);
                INSERT INTO users VALUES('user-1','workspace-1');
                CREATE TABLE admin_accounts(user_id text,id text primary key,created_at timestamptz,platform text);
                INSERT INTO admin_accounts VALUES('user-1','workspace-1','2026-11-27T01:00:00Z','sub2api'),('user-1','workspace-2','2026-11-27T01:00:00Z','sub2api');`); err != nil {
				t.Fatal(err)
			}
			sourceRepo := upstream.NewRepository(pool)
			if err := sourceRepo.EnsureSchema(ctx); err != nil {
				t.Fatal(err)
			}
			if _, err := pool.Exec(ctx, notifications.SchemaSQL); err != nil {
				t.Fatal(err)
			}
			if tc.noticeFailed {
				if _, err := pool.Exec(ctx, `CREATE FUNCTION reject_cleanup_notice() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'synthetic notice failure'; END $$;
                    CREATE TRIGGER reject_cleanup_notice BEFORE INSERT ON site_notifications FOR EACH ROW EXECUTE FUNCTION reject_cleanup_notice();`); err != nil {
					t.Fatal(err)
				}
			}
			main := upstream.Session{Platform: upstream.PlatformSub2API, BaseURL: "https://main.cleanup-fixture.invalid", AccessToken: "synthetic-main-session", TokenType: "Bearer"}
			source := upstream.Session{Platform: upstream.PlatformSub2API, BaseURL: "https://up.cleanup-fixture.invalid", AccessToken: "synthetic-upstream-session", TokenType: "Bearer", UserID: "8", UserIDConfirmed: true}
			enabled := true
			site := upstream.Site{ID: "site-a", UserID: "user-1", AdminAccountID: "workspace-1", Name: "synthetic-source", BaseURL: source.BaseURL, Platform: source.Platform, RequestedPlatform: source.Platform, Enabled: &enabled, Status: upstream.StatusConnected, Session: &source}
			if err := sourceRepo.SaveSite(ctx, site); err != nil {
				t.Fatal(err)
			}
			if err := repo.Save(ctx, State{UserID: "user-1", AdminAccountID: "workspace-1", BaseURL: main.BaseURL, Session: main}); err != nil {
				t.Fatal(err)
			}
			connection := RealConnection{ID: "managed-old", UserID: "user-1", WorkspaceAdminAccountID: "workspace-1", UpstreamSiteID: site.ID, UpstreamGroupID: "1", UpstreamGroupName: "synthetic-group", UpstreamKeyID: "11", UpstreamKey: "synthetic-managed-cleanup-key", AdminAccountID: "101", AdminPlatform: "sub2api", UpstreamPlatform: "sub2api", ProvisioningMode: ProvisioningModeManaged, Status: ConnectionStatusActive, CreatedAt: time.Now().UTC().Format(time.RFC3339)}
			if err := repo.SaveRealConnection(ctx, connection); err != nil {
				t.Fatal(err)
			}
			lookup := testUpstreamLookup{sites: map[string]*upstream.Site{site.ID: &site}}
			retainedAlias := strings.HasPrefix(tc.name, "shared-retained-after-local-unlink")
			if tc.shared {
				alias := site
				if retainedAlias {
					switch tc.name {
					case "shared-retained-after-local-unlink-default-port":
						alias.BaseURL = strings.TrimRight(alias.BaseURL, "/") + ":443"
					case "shared-retained-after-local-unlink-host-case":
						alias.BaseURL = strings.ToUpper(alias.BaseURL)
					}
					localSession := *site.Session
					localSession.BaseURL = alias.BaseURL
					alias.Session = &localSession
				}
				alias.ID = "site-b"
				alias.AdminAccountID = "workspace-2"
				if err := sourceRepo.SaveSite(ctx, alias); err != nil {
					t.Fatal(err)
				}
				lookup.sites[alias.ID] = &alias
				shared := connection
				if retainedAlias {
					shared.AdminPlatform = "sub2api"
					shared.Status = ConnectionStatusActive
				}
				shared.ID = "shared-alias"
				shared.UpstreamSiteID = alias.ID
				shared.WorkspaceAdminAccountID = alias.AdminAccountID
				shared.AdminAccountID = "202"
				shared.ProvisioningMode = ProvisioningModeExisting
				if err := repo.SaveRealConnection(ctx, shared); err != nil {
					t.Fatal(err)
				}
				if retainedAlias {
					if err := repo.DeleteRealConnectionWithPricingMapping(ctx, shared, false); err != nil {
						t.Fatal(err)
					}
				}
			}
			if retainedAlias {
				single := []RealConnection{publicRealConnection(connection)}
				if err := repo.protectUnlinkedKeys(ctx, "user-1", "workspace-1", single); err != nil || single[0].CanDeleteRemote {
					t.Error("shared alias after unlink offered destructive action", err)
				}
				if guarded, err := repo.ReadSharedCleanupKey(ctx, connection, &site); err != nil || !guarded {
					t.Error("manual cleanup did not confirm retained resource", err)
				}
			}
			deletes := 0
			platform := upstream.NewPlatformService(upstream.NewHTTPClient(&http.Client{Transport: scopedRoundTripper(func(r *http.Request) (*http.Response, error) {
				if r.URL.Host == "main.cleanup-fixture.invalid" && r.Method == http.MethodGet {
					switch r.URL.Path {
					case "/api/v1/auth/me":
						return scopedResponse(`{"code":0,"data":{"role":"admin"}}`, 200), nil
					case "/api/v1/admin/accounts":
						return scopedResponse(`{"code":0,"data":{"items":[],"total":0}}`, 200), nil
					case "/api/v1/admin/accounts/101":
						return scopedResponse(`{"code":404,"message":"not found"}`, 404), nil
					}
				}
				if r.URL.Host == "up.cleanup-fixture.invalid" && r.URL.Path == "/api/v1/keys/11" {
					if r.Method == http.MethodGet {
						if tc.mismatch {
							return scopedResponse(`{"code":0,"data":{"id":11,"key":"synthetic-different-value","group_id":1}}`, 200), nil
						}
						return scopedResponse(`{"code":0,"data":{"id":11,"key":"synthetic-managed-cleanup-key","group_id":1}}`, 200), nil
					}
					if r.Method == http.MethodDelete {
						deletes++
						if tc.remoteFailed {
							return scopedResponse(`{"code":503,"message":"synthetic upstream not available"}`, 503), nil
						}
						return scopedResponse(`{"code":0,"data":{"message":"deleted"}}`, 200), nil
					}
				}
				t.Errorf("unexpected synthetic remote call %s %s", r.Method, r.URL.Path)
				return scopedResponse(`{}`, 500), nil
			})}))
			svc := NewService(repo, platform, lookup)
			svc.SetAdminAccountResolver(testAdminResolver{currentID: "workspace-1"})
			svc.SetConnectionRuntimeCleaner(&cleanupRuntimeRecorder{})
			svc.cleanupNoticeWriter = notifications.NewRepository(pool)
			var created time.Time
			if err := pool.QueryRow(ctx, `SELECT created_at FROM admin_accounts WHERE id='workspace-1'`).Scan(&created); err != nil {
				t.Fatal(err)
			}
			_, err := svc.CheckScopedRealConnections(ctx, "user-1", ScopedCheckRequest{WorkspaceAdminAccountID: "workspace-1", WorkspaceCreatedAt: created.Format(time.RFC3339Nano), Mode: "inventory", WorkspaceWide: true})
			if err != nil && !tc.noticeFailed {
				t.Fatal(err)
			}
			assertCleanupConnectionCount(t, pool, "managed-old", tc.remaining)
			if tc.shared && !retainedAlias {
				assertCleanupConnectionCount(t, pool, "shared-alias", 1)
			}
			var notices int
			if err := pool.QueryRow(ctx, `SELECT count(*) FROM site_notifications WHERE kind='my_sites.upstream_key_cleanup_failed'`).Scan(&notices); err != nil {
				t.Fatal(err)
			}
			if deletes != tc.deletes || notices != tc.notices {
				t.Fatalf("actual remote deletions=%d want=%d; committed notices=%d want=%d", deletes, tc.deletes, notices, tc.notices)
			}
			if notices > 0 {
				var content string
				if err := pool.QueryRow(ctx, `SELECT content::text FROM site_notifications WHERE kind='my_sites.upstream_key_cleanup_failed'`).Scan(&content); err != nil {
					t.Fatal(err)
				}
				if strings.Contains(content, "synthetic-managed-cleanup-key") || strings.Contains(content, "synthetic-upstream-session") {
					t.Fatal("notice exposed credential")
				}
			}
		})
	}
}

func TestConnectionFollowRetainedSource(t *testing.T) {
	primary := upstream.Site{Platform: upstream.PlatformSub2API, BaseURL: "https://bill.example.invalid/Api/"}
	for _, x := range []struct {
		alias  string
		retain bool
	}{
		{"https://BILL.example.invalid:443/Api", true},
		{"https://bill.example.invalid/api", false},
		{"https://bill.example.invalid:4430/Api", false},
		{"", true},
	} {
		if retainedBillingSource(primary, upstream.Site{Platform: primary.Platform, BaseURL: x.alias}) != x.retain {
			t.Error("billing authority comparison failed for fixture", x.alias)
		}
	}
	primary.BaseURL = "http://development.invalid/Alpha"
	if !retainedBillingSource(primary, upstream.Site{Platform: primary.Platform, BaseURL: "http://DEVELOPMENT.invalid:80/Alpha/"}) {
		t.Error("explicit HTTP standard port failed to protect shared source")
	}
	if !retainedBillingSource(primary, upstream.Site{Platform: primary.Platform, BaseURL: "https://other.invalid", APIURL: primary.BaseURL}) {
		t.Error("same billing endpoint not retained")
	}
}
