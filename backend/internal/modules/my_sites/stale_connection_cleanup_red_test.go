package my_sites

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"transithub/backend/internal/modules/upstream"
)

// Primary-agent RED: an inventory absence is insufficient for irreversible cleanup.
// None of these responses prove deletion, even when the complete inventory omits the account.
func TestStaleCleanupREDInventoryAbsenceNeedsIndependentConfirmation(t *testing.T) {
	cases := []struct {
		name         string
		restricted   bool
		detailStatus int
		detailBody   string
	}{
		{"detail-exists", false, 200, `{"code":0,"data":{"id":101,"status":"inactive"}}`},
		{"detail-timeout", false, 504, `{"message":"upstream gateway timeout"}`},
		{"detail-forbidden", false, 403, `{"message":"access denied"}`},
		{"restricted-admin-key", true, 404, `{"message":"not found"}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			row := scopedTestRow("candidate", "101")
			repo := &inventoryTestRepo{scopedAdditionalRepo: scopedAdditionalRepo{snapshots: []ScopedConnectionSnapshot{row}}, valid: true}
			session := upstream.Session{Platform: upstream.PlatformSub2API, BaseURL: "https://fixture.invalid", AccessToken: "synthetic-jwt"}
			if tc.restricted {
				session.AdminAPIKey = "synthetic-restricted-key"
			}
			detailCalls, deletes := 0, 0
			svc, _ := scopedTestService(&repo.scopedAdditionalRepo, session, func(r *http.Request) (*http.Response, error) {
				if r.Method == http.MethodDelete {
					deletes++
					return scopedResponse(`{}`, 500), nil
				}
				switch r.URL.Path {
				case "/api/v1/auth/me":
					return scopedResponse(`{"code":0,"data":{"role":"admin"}}`, 200), nil
				case "/api/v1/admin/groups":
					return scopedResponse(`{"code":0,"data":{"items":[],"total":0}}`, 200), nil
				case "/api/v1/admin/accounts":
					return scopedResponse(`{"code":0,"data":{"items":[],"total":0}}`, 200), nil
				case "/api/v1/admin/accounts/101":
					detailCalls++
					return scopedResponse(tc.detailBody, tc.detailStatus), nil
				default:
					t.Errorf("unexpected fixture request: %s %s", r.Method, r.URL.Path)
					return scopedResponse(`{}`, 500), nil
				}
			})
			svc.connRepository = repo
			result, err := svc.CheckScopedRealConnections(t.Context(), "u", ScopedCheckRequest{WorkspaceAdminAccountID: "w", WorkspaceCreatedAt: "2026-11-27T01:00:00Z", Mode: "inventory", WorkspaceWide: true})
			if err != nil {
				t.Fatal(err)
			}
			if result.ConfirmedStatuses["candidate"] == "missing" || repo.determined["candidate"] == "missing" || deletes != 0 {
				t.Fatalf("absence without full access and detail proof must not confirm deletion: status=%s writes=%d deletes=%d", result.ConfirmedStatuses["candidate"], repo.writes, deletes)
			}
			if !tc.restricted && detailCalls != 1 {
				t.Fatalf("missing candidate requires one independent detail query, got %d", detailCalls)
			}
		})
	}
}

// This uses the existing isolated schema helper. No live upstream or main-site request is made.
func TestStaleCleanupREDConfirmedMissingExistingKeyRemovesLocalReference(t *testing.T) {
	pool, repo := openMySitesCleanupPostgres(t)
	ctx := t.Context()
	if _, err := pool.Exec(ctx, `CREATE TABLE users(id text primary key,current_admin_account_id text);
        INSERT INTO users VALUES('user-1','workspace-1');
        CREATE TABLE admin_accounts(user_id text,id text primary key,created_at timestamptz,platform text);
        INSERT INTO admin_accounts VALUES('user-1','workspace-1','2026-11-27T01:00:00Z','sub2api');`); err != nil {
		t.Fatal(err)
	}
	session := upstream.Session{Platform: upstream.PlatformSub2API, AccessToken: "synthetic-jwt", BaseURL: "https://main.fixture.invalid"}
	state := State{UserID: "user-1", AdminAccountID: "workspace-1", BaseURL: session.BaseURL, Session: session, Mappings: []GroupMapping{{
		OwnGroup: "own-a", UpstreamTargets: []UpstreamGroupRef{{SiteID: "site", GroupName: "group"}, {SiteID: "kept", GroupName: "other"}},
		EnableAutoPricing: true, AutoPricingSource: "primary_upstream", PrimaryUpstreamSiteID: "site", PrimaryUpstreamGroupName: "group",
	}}}
	if err := repo.Save(ctx, state); err != nil {
		t.Fatal(err)
	}
	conn := RealConnection{ID: "dead-row", UserID: "user-1", WorkspaceAdminAccountID: "workspace-1", UpstreamSiteID: "site", UpstreamGroupID: "1", UpstreamGroupName: "group", UpstreamKeyID: "11", AdminAccountID: "101", AdminPlatform: "sub2api", UpstreamPlatform: "sub2api", Status: ConnectionStatusActive, ProvisioningMode: ProvisioningModeExisting, PricingMappingEnabled: true, OwnGroupNames: []string{"own-a"}, CreatedAt: time.Now().UTC().Format(time.RFC3339)}
	if err := repo.SaveRealConnection(ctx, conn); err != nil {
		t.Fatal(err)
	}
	detailCalls := 0
	platform := upstream.NewPlatformService(upstream.NewHTTPClient(&http.Client{Transport: scopedRoundTripper(func(r *http.Request) (*http.Response, error) {
		if r.Method != http.MethodGet || r.URL.Host != "main.fixture.invalid" {
			t.Errorf("existing-key cleanup touched remote resource: %s %s", r.Method, r.URL.Path)
			return scopedResponse(`{}`, 500), nil
		}
		switch r.URL.Path {
		case "/api/v1/auth/me":
			return scopedResponse(`{"code":0,"data":{"role":"admin"}}`, 200), nil
		case "/api/v1/admin/accounts":
			return scopedResponse(`{"code":0,"data":{"items":[],"total":0}}`, 200), nil
		case "/api/v1/admin/accounts/101":
			detailCalls++
			return scopedResponse(`{"code":404,"message":"not found"}`, 404), nil
		default:
			t.Errorf("unexpected fixture request %s", r.URL.Path)
			return scopedResponse(`{}`, 500), nil
		}
	})}))
	svc := NewService(repo, platform, nil)
	svc.SetAdminAccountResolver(testAdminResolver{currentID: "workspace-1"})
	clean := &cleanupRuntimeRecorder{}
	svc.SetConnectionRuntimeCleaner(clean)
	var created time.Time
	if err := pool.QueryRow(ctx, "SELECT created_at FROM admin_accounts WHERE id='workspace-1'").Scan(&created); err != nil {
		t.Fatal(err)
	}
	_, err := svc.CheckScopedRealConnections(ctx, "user-1", ScopedCheckRequest{WorkspaceAdminAccountID: "workspace-1", WorkspaceCreatedAt: created.Format(time.RFC3339Nano), Mode: "inventory", WorkspaceWide: true})
	if err != nil {
		t.Fatal(err)
	}
	assertCleanupConnectionCount(t, pool, "dead-row", 0)
	after, err := repo.Get(ctx, "user-1", "workspace-1")
	if err != nil || after == nil || len(after.Mappings) != 1 {
		t.Fatalf("mapping readback error=%v", err)
	}
	m := after.Mappings[0]
	if m.LastAutoPricingRun == nil || m.LastAutoPricingRun.Status != "skipped" || m.LastAutoPricingRun.Reason != "main_account_missing" || m.LastAutoPricingRun.Trigger != "connection_cleanup" {
		t.Fatal("missing primary removal must preserve a truthful stopped-pricing reason even before an old pricing run")
	}
	if m.EnableAutoPricing || m.PrimaryUpstreamSiteID != "" || m.PrimaryUpstreamGroupName != "" || len(m.UpstreamTargets) != 1 || m.UpstreamTargets[0].SiteID != "kept" || detailCalls != 1 || clean.calls != 1 {
		t.Fatalf("confirmed cleanup must remove only obsolete source, disable its primary and clean runtime: detail=%d runtime=%d", detailCalls, clean.calls)
	}
}

// Ordinary import: reusing a selected Key must never create or delete that Key.
// Exercise the JSON contract so this test fails on the old implementation as well.
func TestStaleCleanupREDImportExistingKeyCreatesOnlyMainAccount(t *testing.T) {
	for _, fail := range []bool{false, true} {
		t.Run(map[bool]string{false: "success", true: "main-config-mismatch"}[fail], func(t *testing.T) {
			remote := &c5RedTransport{platform: "openai", configurationMismatch: fail}
			svc, repo := c5RedService(t, remote)
			c5UseOverride(svc, remote, func(r *http.Request) (*http.Response, error, bool) {
				if r.Method == http.MethodGet && r.URL.Path == "/api/v1/keys" {
					return c5SafeResponse(r, 200, map[string]any{"code": 0, "data": map[string]any{"items": []any{map[string]any{"id": 11, "key": "synthetic-c5-key", "group_id": 70, "name": "existing"}}, "total": 1}}), nil, true
				}
				if r.Method == http.MethodGet && r.URL.Path == "/api/v1/keys/11" {
					return c5SafeResponse(r, 200, map[string]any{"code": 0, "data": map[string]any{"id": 11, "key": "synthetic-c5-key", "group_id": 70, "name": "existing"}}), nil, true
				}
				return nil, nil, false
			})
			var req RealConnectRequest
			if err := json.Unmarshal([]byte(`{"upstreamSiteId":"site-1","upstreamGroupId":"70","upstreamGroupName":"upstream-only","upstreamKeyId":"11","groupType":"openai","ownGroupIds":["7","8"],"operationId":"reuse-key-red","addToPricingMapping":false}`), &req); err != nil {
				t.Fatal(err)
			}
			response, err := svc.RealConnect(t.Context(), "user-1", req)
			if remote.keyCreates != 0 || remote.keyDeletes != 0 {
				t.Fatalf("reused credential was created or deleted: creates=%d deletes=%d", remote.keyCreates, remote.keyDeletes)
			}
			if fail {
				if err == nil || repo.saveCalls != 0 {
					t.Fatal("failed new main account must not save the binding")
				}
			} else if err != nil || response.Connection.UpstreamKeyID != "11" || response.Connection.ProvisioningMode != "managed_account" || remote.accountCreates != 1 || repo.saveCalls != 1 {
				t.Fatalf("reused credential import did not create only a main account: err=%v accounts=%d saves=%d mode=%s", err, remote.accountCreates, repo.saveCalls, response.Connection.ProvisioningMode)
			}
		})
	}
}
