package my_sites

import (
	"net/http"

	"testing"
	"time"

	"transithub/backend/internal/modules/upstream"
	"transithub/backend/internal/shared/workspacescope"
)

func followMainRound(t *testing.T, service *Service, scope workspacescope.Scope) {
	t.Helper()
	count, err := service.SyncMainAccounts(t.Context(), scope.UserID, scope.AdminAccountID)
	if err != nil || count != 1 {
		t.Fatalf("main sync updated=%d err=%v", count, err)
	}
}

func TestConnectionFollowR3MainRenamePostgres(t *testing.T) {
	ctx := t.Context()
	pool, repo := openMySitesCleanupPostgres(t)
	_, err := pool.Exec(ctx, `CREATE TABLE users(id text PRIMARY KEY,current_admin_account_id text);
 INSERT INTO users VALUES('u','w');
 CREATE TABLE admin_accounts(user_id text,id text primary key,created_at timestamptz,platform text);
 INSERT INTO admin_accounts VALUES('u','w','2026-11-27T01:00:00Z','sub2api');
 CREATE TABLE upstream_sites(id text,user_id text,admin_account_id text,name text,base_url text,enabled boolean DEFAULT true,last_synced_at bigint);
 INSERT INTO upstream_sites(id,user_id,admin_account_id,name,base_url) VALUES ('site','u','w','Site','https://site.invalid');`)
	if err != nil {
		t.Fatal(err)
	}
	scope, err := repo.CaptureCleanupWorkspace(ctx, "u", "w")
	if err != nil {
		t.Fatal(err)
	}
	session := platformTestSession(upstream.PlatformSub2API, "https://main.invalid")
	if err = repo.Save(ctx, State{UserID: "u", AdminAccountID: "w", Session: session, BaseURL: session.BaseURL}); err != nil {
		t.Fatal(err)
	}
	if err = repo.SaveRealConnection(ctx, RealConnection{ID: "c1", UserID: "u", WorkspaceAdminAccountID: "w", AdminAccountID: "101", AdminAccountName: "旧名", OwnGroupIDs: []string{"1"}, OwnGroupNames: []string{"旧组"}, UpstreamSiteID: "site", UpstreamKeyID: "22", UpstreamGroupID: "11", UpstreamGroupName: "Group", AdminPlatform: "sub2api", UpstreamPlatform: "sub2api", Status: ConnectionStatusActive, CreatedAt: time.Now().UTC().Format(time.RFC3339Nano)}); err != nil {
		t.Fatal(err)
	}
	platform := upstream.NewPlatformService(upstream.NewHTTPClient(&http.Client{Transport: scopedRoundTripper(func(r *http.Request) (*http.Response, error) {
		responses := map[string]string{
			"/api/v1/auth/me":        `{"code":0,"data":{"role":"admin"}}`,
			"/api/v1/admin/accounts": `{"code":0,"data":{"items":[{"id":101,"name":"新名","group_ids":[2],"type":"apikey","platform":"openai","status":"active","schedulable":true,"last_used_at":null}],"total":1}}`,
			"/api/v1/admin/groups":   `{"code":0,"data":{"items":[{"id":2,"name":"新组","platform":"openai","status":"active"}],"total":1}}`,
		}
		body, ok := responses[r.URL.Path]
		if !ok || r.Method != "GET" {
			t.Errorf("unexpected main operation %s %s", r.Method, r.URL.Path)
			return scopedResponse("{}", 404), nil
		}
		return scopedResponse(body, 200), nil
	})}))
	sites := NewService(repo, platform, nil)
	sites.SetAdminAccountResolver(testAdminResolver{currentID: "w"})
	followMainRound(t, sites, scope)
	rows, err := sites.ListRealConnectionMetadataForWorkspace(ctx, "u", "w")
	if err != nil || len(rows) != 1 {
		t.Fatalf("bindings=%d err=%v", len(rows), err)
	}
	if rows[0].AdminAccountName != "新名" || len(rows[0].OwnGroupIDs) != 1 || rows[0].OwnGroupIDs[0] != "2" || len(rows[0].OwnGroupNames) != 1 || rows[0].OwnGroupNames[0] != "新组" {
		t.Errorf("after scheduled inventory got %q %v %v want 新名 [2] [新组]", rows[0].AdminAccountName, rows[0].OwnGroupIDs, rows[0].OwnGroupNames)
	}
}
