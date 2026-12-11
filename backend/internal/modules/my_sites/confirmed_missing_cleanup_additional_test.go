package my_sites

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"transithub/backend/internal/modules/notifications"
	"transithub/backend/internal/modules/upstream"
)

func TestConfirmedMissingCleanupEffectiveSourceAndFreshVersionPostgres(t *testing.T) {
	for _, name := range []string{"newapi-api-origin", "site-changed-after-read", "row-changed-after-read", "missing-key", "disabled-site", "managed-key", "same-source-incomplete-reference", "main-session-changed-after-read"} {
		t.Run(name, func(t *testing.T) {
			pool, repo := openMySitesCleanupPostgres(t)
			ctx := t.Context()
			_, err := pool.Exec(ctx, `CREATE TABLE users(id text primary key,current_admin_account_id text); INSERT INTO users VALUES('user-1','workspace-1');
				CREATE TABLE admin_accounts(user_id text,id text primary key,created_at timestamptz,platform text);
				INSERT INTO admin_accounts VALUES('user-1','workspace-1','2026-11-27T01:00:00Z','sub2api'),('user-1','workspace-2','2026-11-27T01:00:00Z','sub2api');`)
			if err != nil {
				t.Fatal(err)
			}
			sourceRepo := upstream.NewRepository(pool)
			if err := sourceRepo.EnsureSchema(ctx); err != nil {
				t.Fatal(err)
			}
			if _, err := pool.Exec(ctx, notifications.SchemaSQL); err != nil {
				t.Fatal(err)
			}
			main := upstream.Session{Platform: upstream.PlatformSub2API, BaseURL: "https://main.fixture.invalid", AccessToken: "synthetic-main-session"}
			source := upstream.Session{Platform: upstream.PlatformSub2API, BaseURL: "https://up.fixture.invalid", AccessToken: "synthetic-site-session", UserID: "7", UserIDConfirmed: true}
			enabled := name != "disabled-site"
			site := upstream.Site{ID: "site-a", UserID: "user-1", AdminAccountID: "workspace-1", Name: "simulated site", BaseURL: source.BaseURL, Platform: source.Platform, RequestedPlatform: source.Platform, Session: &source, Enabled: &enabled, Status: upstream.StatusConnected}
			if name == "newapi-api-origin" {
				source.Platform = upstream.PlatformNewAPI
				site.Platform, site.RequestedPlatform = source.Platform, source.Platform
				site.APIURL = "https://api.fixture.invalid"
			}
			if err := sourceRepo.SaveSite(ctx, site); err != nil {
				t.Fatal(err)
			}
			mainState := State{UserID: "user-1", AdminAccountID: "workspace-1", BaseURL: main.BaseURL, Session: main}
			if err := repo.Save(ctx, mainState); err != nil {
				t.Fatal(err)
			}
			conn := RealConnection{ID: "old", UserID: "user-1", WorkspaceAdminAccountID: "workspace-1", UpstreamSiteID: site.ID, UpstreamGroupID: "1", UpstreamGroupName: "group", UpstreamKeyID: "11", UpstreamKey: "synthetic-owned-key", AdminAccountID: "101", AdminPlatform: "sub2api", UpstreamPlatform: string(source.Platform), Status: ConnectionStatusActive, ProvisioningMode: ProvisioningModeManaged, CreatedAt: time.Now().UTC().Format(time.RFC3339Nano)}
			if name == "managed-key" {
				conn.ProvisioningMode = ProvisioningModeManagedKey
			}
			if err := repo.SaveRealConnection(ctx, conn); err != nil {
				t.Fatal(err)
			}
			if name == "same-source-incomplete-reference" {
				alias := site
				alias.ID = "site-b"
				alias.AdminAccountID = "workspace-2"
				if err := sourceRepo.SaveSite(ctx, alias); err != nil {
					t.Fatal(err)
				}
				other := conn
				other.ID = "legacy-ref"
				other.WorkspaceAdminAccountID = alias.AdminAccountID
				other.UpstreamSiteID = alias.ID
				other.AdminAccountID = "202"
				other.UpstreamKey = ""
				other.ProvisioningMode = ProvisioningModeExisting
				other.Status = ConnectionStatusMissing
				if err := repo.SaveRealConnection(ctx, other); err != nil {
					t.Fatal(err)
				}
			}
			reads, deletes := 0, 0
			lookup := testUpstreamLookup{sites: map[string]*upstream.Site{site.ID: &site}}
			transport := scopedRoundTripper(func(r *http.Request) (*http.Response, error) {
				if r.URL.Host == "main.fixture.invalid" && r.Method == http.MethodGet {
					switch r.URL.Path {
					case "/api/v1/auth/me":
						return scopedResponse(`{"code":0,"data":{"role":"admin"}}`, 200), nil
					case "/api/v1/admin/accounts":
						return scopedResponse(`{"code":0,"data":{"items":[],"total":0}}`, 200), nil
					case "/api/v1/admin/accounts/101":
						return scopedResponse(`{"code":404,"message":"not found"}`, 404), nil
					}
				}
				if name == "newapi-api-origin" {
					if r.URL.Host != "api.fixture.invalid" {
						t.Errorf("NewAPI cleanup used wrong API origin %s", r.URL.Host)
					}
					if r.Method == http.MethodPost && r.URL.Path == "/api/token/11/key" {
						reads++
						return scopedResponse(`{"success":true,"data":{"key":"synthetic-owned-key"}}`, 200), nil
					}
					if r.Method == http.MethodDelete && r.URL.Path == "/api/token/11" {
						deletes++
						return scopedResponse(`{"success":true,"data":null}`, 200), nil
					}
				} else if r.URL.Host == "up.fixture.invalid" && r.URL.Path == "/api/v1/keys/11" {
					if r.Method == http.MethodGet {
						reads++
						switch name {
						case "missing-key":
							return scopedResponse(`{"code":404,"message":"not found"}`, 404), nil
						case "site-changed-after-read":
							changed := site
							newSession := source
							newSession.AccessToken = "synthetic-new-login"
							changed.Session = &newSession
							if err := sourceRepo.SaveSite(ctx, changed); err != nil {
								t.Error(err)
							}
						case "row-changed-after-read":
							if _, err := pool.Exec(ctx, "UPDATE real_connections SET status='active' WHERE id='old'"); err != nil {
								t.Error(err)
							}
						case "main-session-changed-after-read":
							changed := mainState
							changed.Session.AccessToken = "synthetic-new-main-session"
							if err := repo.Save(ctx, changed); err != nil {
								t.Error(err)
							}
						}
						return scopedResponse(`{"code":0,"data":{"id":11,"key":"synthetic-owned-key","group_id":1}}`, 200), nil
					}
					if r.Method == http.MethodDelete {
						deletes++
						return scopedResponse(`{"code":0,"data":{"message":"deleted"}}`, 200), nil
					}
				}
				t.Errorf("unexpected remote %s %s", r.Method, r.URL.Path)
				return scopedResponse(`{}`, 500), nil
			})
			s := NewService(repo, upstream.NewPlatformService(upstream.NewHTTPClient(&http.Client{Transport: transport})), lookup)
			s.SetAdminAccountResolver(testAdminResolver{currentID: "workspace-1"})
			runtime := &cleanupRuntimeRecorder{}
			s.SetConnectionRuntimeCleaner(runtime)
			s.SetCleanupNoticeWriter(notifications.NewRepository(pool))
			var created time.Time
			if err := pool.QueryRow(ctx, "SELECT created_at FROM admin_accounts WHERE id='workspace-1'").Scan(&created); err != nil {
				t.Fatal(err)
			}
			result, err := s.CheckScopedRealConnections(ctx, "user-1", ScopedCheckRequest{WorkspaceAdminAccountID: "workspace-1", Mode: "inventory", WorkspaceCreatedAt: created.Format(time.RFC3339Nano), WorkspaceWide: true})
			if err != nil {
				t.Fatal(err)
			}
			wantDeleted, wantReads, wantCleaned, wantNotices := 1, 1, 1, 0
			switch name {
			case "site-changed-after-read", "missing-key":
				wantDeleted, wantNotices = 0, 1
			case "row-changed-after-read", "main-session-changed-after-read":
				wantDeleted, wantCleaned = 0, 0
			case "disabled-site":
				wantDeleted, wantReads, wantNotices = 0, 0, 1
			case "same-source-incomplete-reference":
				wantDeleted, wantReads = 0, 0
			}
			assertCleanupConnectionCount(t, pool, "old", 1-wantCleaned)
			var notices int
			if err := pool.QueryRow(ctx, "SELECT count(*) FROM site_notifications WHERE kind='my_sites.upstream_key_cleanup_failed'").Scan(&notices); err != nil {
				t.Fatal(err)
			}
			if deletes != wantDeleted || reads != wantReads || len(result.CleanedConnectionIDs) != wantCleaned || result.UpstreamCleanupFailedCount != wantNotices || notices != wantNotices || runtime.calls != wantCleaned {
				t.Fatalf("reads=%d deletes=%d cleaned=%d failed=%d notices=%d runtime=%d; want reads=%d deletes=%d cleaned=%d failed=%d", reads, deletes, len(result.CleanedConnectionIDs), result.UpstreamCleanupFailedCount, notices, runtime.calls, wantReads, wantDeleted, wantCleaned, wantNotices)
			}
			if name == "missing-key" {
				var content string
				if err := pool.QueryRow(ctx, "SELECT content::text FROM site_notifications WHERE kind='my_sites.upstream_key_cleanup_failed'").Scan(&content); err != nil {
					t.Fatal(err)
				}
				if !strings.Contains(content, "尚未确认删除") || !strings.Contains(content, "没有发送删除请求") {
					t.Fatal("single upstream 404 was misreported as definite deletion")
				}
			}
		})
	}
}
