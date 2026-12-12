package my_sites

import (
	"net/http"
	"strings"
	"testing"
	"time"
	"transithub/backend/internal/modules/upstream"
)

func TestAdminVisibilityMissingRowsCollapsed(t *testing.T) {
	repo := &inventoryTestRepo{scopedAdditionalRepo: scopedAdditionalRepo{snapshots: []ScopedConnectionSnapshot{scopedTestRow("r1", "101"), scopedTestRow("r2", "102")}}, valid: true}
	session := upstream.Session{Platform: upstream.PlatformSub2API, BaseURL: "https://fixture.invalid", AdminAPIKey: "synthetic-key"}
	svc, _ := scopedTestService(&repo.scopedAdditionalRepo, session, func(r *http.Request) (*http.Response, error) {
		if r.Method == "GET" && (r.URL.Path == "/api/v1/admin/accounts/101" || r.URL.Path == "/api/v1/admin/accounts/102") {
			return scopedResponse(`{"code":404,"message":"账户不存在"}`, 404), nil
		}
		if r.Method != "GET" || (r.URL.Path != "/api/v1/admin/groups" && r.URL.Path != "/api/v1/admin/accounts") {
			t.Errorf("unexpected call %s", r.URL.Path)
		}
		return scopedResponse(`{"code":0,"data":{"items":[],"total":0}}`, 200), nil
	})
	svc.connRepository = repo
	result, err := svc.CheckScopedRealConnections(t.Context(), "u", ScopedCheckRequest{WorkspaceAdminAccountID: "w", WorkspaceCreatedAt: "2026-11-27T01:00:00Z", Mode: "inventory", WorkspaceWide: true})
	if err != nil || len(result.Issues) != 1 || result.Issues[0].ConnectionID != "" || len(result.UnconfirmedConnectionIDs) != 2 || result.Issues[0].Detail != "主站账号详情返回 404，但无法确认账号已删除，已保留 2 条对接。" || !strings.Contains(result.Issues[0].Next, "账号管理全权") || !result.Issues[0].RetryAllowed || result.Issues[0].HTTPStatus != 404 {
		t.Fatalf("need one workspace issue for two retained rows, got %+v err=%v", result, err)
	}
}

func TestAdminVisibilityCleanupExistingMainResponsePostgres(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
		clean  bool
	}{
		{"full access", 404, `{"code":404,"reason":"ACCOUNT_NOT_FOUND","message":"account not found"}`, true},
		{"restricted", 404, `{"code":404,"message":"账户不存在"}`, false},
		{"gateway", 404, `<html>not found</html>`, false},
		{"different reason", 404, `{"reason":"FORBIDDEN"}`, false},
		{"forbidden", 403, `{"reason":"ACCOUNT_NOT_FOUND"}`, false},
		{"business error", 200, `{"code":404,"reason":"ACCOUNT_NOT_FOUND"}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool, repo := openMySitesCleanupPostgres(t)
			ctx := t.Context()
			_, err := pool.Exec(ctx, `CREATE TABLE users(id text primary key,current_admin_account_id text);INSERT INTO users VALUES('user-1','workspace-1');
 CREATE TABLE admin_accounts(user_id text,id text primary key,created_at timestamptz,platform text);INSERT INTO admin_accounts VALUES('user-1','workspace-1','2026-11-27T01:00:00Z','sub2api');`)
			if err != nil {
				t.Fatal(err)
			}
			session := upstream.Session{Platform: upstream.PlatformSub2API, AdminAPIKey: "synthetic-admin", BaseURL: "https://main.fixture.invalid"}
			if err := repo.Save(ctx, State{UserID: "user-1", AdminAccountID: "workspace-1", BaseURL: session.BaseURL, Session: session}); err != nil {
				t.Fatal(err)
			}
			conn := RealConnection{ID: "old", UserID: "user-1", WorkspaceAdminAccountID: "workspace-1", UpstreamSiteID: "site", UpstreamGroupID: "1", UpstreamGroupName: "group", UpstreamKeyID: "11", UpstreamKey: "synthetic-owned-key", AdminAccountID: "101", AdminPlatform: "sub2api", UpstreamPlatform: "new-api", Status: ConnectionStatusActive, ProvisioningMode: ProvisioningModeManaged, CreatedAt: time.Now().UTC().Format(time.RFC3339Nano)}
			if err := repo.SaveRealConnection(ctx, conn); err != nil {
				t.Fatal(err)
			}
			details := 0
			transport := scopedRoundTripper(func(r *http.Request) (*http.Response, error) {
				if r.Header.Get("X-Admin-Account-Contract") != "" || r.Method != "GET" || r.URL.Host != "main.fixture.invalid" {
					t.Error("unexpected remote write or upstream call")
					return scopedResponse("{}", 500), nil
				}
				res := scopedResponse(`{"code":0,"data":{"items":[],"total":0}}`, 200)
				switch r.URL.Path {
				case "/api/v1/admin/groups":
					return res, nil
				case "/api/v1/admin/accounts":
				case "/api/v1/admin/accounts/101":
					details++
					res = scopedResponse(tc.body, tc.status)
				default:
					t.Errorf("unexpected path %s", r.URL.Path)
				}
				return res, nil
			})
			svc := NewService(repo, upstream.NewPlatformService(upstream.NewHTTPClient(&http.Client{Transport: transport})), nil)
			svc.SetAdminAccountResolver(testAdminResolver{currentID: "workspace-1"})
			runtime := &cleanupRuntimeRecorder{}
			svc.SetConnectionRuntimeCleaner(runtime)
			var created time.Time
			if err := pool.QueryRow(ctx, "SELECT created_at FROM admin_accounts WHERE id='workspace-1'").Scan(&created); err != nil {
				t.Fatal(err)
			}
			result, err := svc.CheckScopedRealConnections(ctx, "user-1", ScopedCheckRequest{WorkspaceAdminAccountID: "workspace-1", WorkspaceCreatedAt: created.Format(time.RFC3339Nano), Mode: "inventory", WorkspaceWide: true})
			if err != nil {
				t.Fatal(err)
			}
			want := 0
			if tc.clean {
				want = 1
			}
			if len(result.CleanedConnectionIDs) != want || runtime.calls != want || result.UpstreamCleanupFailedCount != 0 || details != 1 || len(result.UnconfirmedConnectionIDs) != 1-want {
				t.Fatalf("cleanup=%+v runtime=%d detail=%d", result, runtime.calls, details)
			}
			assertCleanupConnectionCount(t, pool, "old", 1-want)
		})
	}
}
