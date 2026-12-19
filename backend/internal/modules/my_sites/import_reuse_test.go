package my_sites

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"transithub/backend/internal/modules/upstream"
)

type reuseChangerFixture func(context.Context, string, string, upstream.Session, upstream.Sub2APIImportConfiguration, upstream.ProbeCredential, upstream.ProbeCredential, func(context.Context) error) (ManagedAccountCredentialChangeResult, error)

func (f reuseChangerFixture) ChangeManagedSub2APIAccountCredential(ctx context.Context, u, w string, sess upstream.Session, config upstream.Sub2APIImportConfiguration, a, b upstream.ProbeCredential, guard func(context.Context) error) (ManagedAccountCredentialChangeResult, error) {
	return f(ctx, u, w, sess, config, a, b, guard)
}

type reuseGuardReadRepository struct {
	*testConnRepo
	failRead bool
}

func (r *reuseGuardReadRepository) ListRealConnections(ctx context.Context, user, workspace string) ([]RealConnection, error) {
	if r.failRead {
		return nil, errors.New("synthetic guard repository read failure")
	}
	return r.testConnRepo.ListRealConnections(ctx, user, workspace)
}

func TestImportReuseAccountModesAndFailureSafety(t *testing.T) {
	for _, tc := range []struct {
		name                                                      string
		reuseKey, replace, matched, occupied, failSave, composite bool
		outcome                                                   string
		creates, deletes, writes                                  int
		wantMode                                                  string
	}{
		{name: "both match", reuseKey: true, matched: true, wantMode: ProvisioningModeExisting},
		{name: "both match composite", reuseKey: true, matched: true, composite: true, wantMode: ProvisioningModeExisting},
		{name: "both mismatch without confirmation", reuseKey: true},
		{name: "both replace", reuseKey: true, replace: true, writes: 1, wantMode: ProvisioningModeExisting},
		{name: "new key replace", replace: true, creates: 1, writes: 1, wantMode: ProvisioningModeManagedKey},
		{name: "new key replace composite", replace: true, composite: true, creates: 1, writes: 1, wantMode: ProvisioningModeManagedKey},
		{name: "new key not confirmed"},
		{name: "occupied missing record", replace: true, occupied: true},
		{name: "new key rejected and confirmed unchanged", replace: true, creates: 1, deletes: 1, writes: 1, outcome: "unchanged"},
		{name: "new key write unknown", replace: true, creates: 1, writes: 1, outcome: "unknown"},
		{name: "local guard blocks reused Key", reuseKey: true, replace: true, writes: 1, outcome: "guard"},
		{name: "local guard blocks after confirmed change", replace: true, creates: 1, writes: 1, outcome: "after guard"},
		{name: "repository guard read fails before replacement after new Key", replace: true, creates: 1, deletes: 1, writes: 1, outcome: "guard read failure"},
		{name: "repository guard read fails after confirmed replacement", replace: true, creates: 1, writes: 1, outcome: "after guard read failure"},
		{name: "both unknown", reuseKey: true, replace: true, writes: 1, outcome: "unknown"},
		{name: "already changed save failed", replace: true, creates: 1, writes: 1, failSave: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			remote := &c5RedTransport{platform: "openai"}
			selectedGroup := "7"
			if tc.composite {
				remote.secondGroupPlatform = "composite"
				selectedGroup = "8"
			}
			svc, repo := c5RedService(t, remote)
			guardRepo := &reuseGuardReadRepository{testConnRepo: repo}
			if strings.Contains(tc.outcome, "guard read failure") {
				svc.connRepository = guardRepo
			}
			cleaner := &cleanupRuntimeRecorder{}
			svc.SetConnectionRuntimeCleaner(cleaner)
			oldKey, oldURL := "synthetic-fixture-old", "https://old-source.invalid"
			if tc.matched {
				oldKey, oldURL = "synthetic-c5-key", "https://c5-source.invalid"
			}
			detail := func() map[string]any {
				return map[string]any{"id": 22, "name": "existing-account", "platform": "openai", "type": "apikey", "priority": 4, "concurrency": 63, "group_ids": []int{7, 8}, "credentials": map[string]any{"pool_mode": false, "model_mapping": map[string]any{"original-model": "original-model"}}}
			}
			c5UseOverride(svc, remote, func(r *http.Request) (*http.Response, error, bool) {
				if r.Method != http.MethodGet {
					return nil, nil, false
				}
				switch r.URL.Path {
				case "/api/v1/admin/accounts":
					if r.URL.Query().Get("group") != selectedGroup {
						t.Fatal("account selection was not scoped to selected group")
					}
					return c5SafeResponse(r, 200, map[string]any{"code": 0, "data": map[string]any{"items": []map[string]any{{"id": 22, "name": "existing-account", "platform": "openai", "type": "apikey", "status": "active", "group_ids": []int{7, 8}}}, "total": 1, "page": 1, "page_size": 100}}), nil, true
				case "/api/v1/admin/accounts/22":
					return c5SafeResponse(r, 200, map[string]any{"code": 0, "data": detail()}), nil, true
				case "/api/v1/admin/accounts/data":
					if r.URL.Query().Get("ids") != "22" {
						t.Fatal("export was not limited to selected account")
					}
					return c5SafeResponse(r, 200, map[string]any{"code": 0, "data": map[string]any{"accounts": []map[string]any{{"name": "existing-account", "platform": "openai", "type": "apikey", "credentials": map[string]any{"base_url": oldURL, "api_key": oldKey}}}}}), nil, true
				case "/api/v1/keys/11":
					return c5SafeResponse(r, 200, map[string]any{"code": 0, "data": map[string]any{"id": 11, "name": "existing-key", "group_id": 70, "key": "synthetic-c5-key"}}), nil, true
				}
				return nil, nil, false
			})
			writes := 0
			svc.SetManagedAccountCredentialChanger(reuseChangerFixture(func(ctx context.Context, u, w string, sess upstream.Session, c upstream.Sub2APIImportConfiguration, old, new upstream.ProbeCredential, guard func(context.Context) error) (ManagedAccountCredentialChangeResult, error) {
				writes++
				if u != "user-1" || w != "admin-1" || c.ID != "22" || c.Concurrency != 63 || c.Priority != 4 || old.Key != oldKey || new.Key != "synthetic-c5-key" || new.BaseURL != "https://c5-source.invalid" {
					t.Fatal("wrong account/credential selection")
				}
				if tc.outcome == "guard" {
					svc.upstreamLookup.(testUpstreamLookup).sites["site-1"].APIURL = "https://changed.fixture.invalid"
				}
				if tc.outcome == "guard read failure" {
					guardRepo.failRead = true
				}
				if err := guard(ctx); err != nil {
					if tc.outcome == "guard" || tc.outcome == "guard read failure" {
						return ManagedAccountCredentialChangeResult{OriginalUnchanged: true}, err
					}
					t.Fatal(err)
				}
				if tc.outcome == "after guard" {
					svc.upstreamLookup.(testUpstreamLookup).sites["site-1"].APIURL = "https://changed.fixture.invalid"
				}
				if tc.outcome == "after guard read failure" {
					guardRepo.failRead = true
				}
				switch tc.outcome {
				case "unknown":
					return ManagedAccountCredentialChangeResult{}, errors.New("synthetic lost response")
				case "unchanged":
					return ManagedAccountCredentialChangeResult{OriginalUnchanged: true}, errors.New("synthetic rejected")
				default:
					return ManagedAccountCredentialChangeResult{Confirmed: true, Configuration: c}, nil
				}
			}))
			if tc.occupied {
				repo.connection = &RealConnection{ID: "old-state", UserID: "user-1", WorkspaceAdminAccountID: "admin-1", UpstreamSiteID: "other-site", AdminAccountID: "22", Status: ConnectionStatusMissing}
			}
			if tc.failSave {
				repo.saveErr = &ConnectionCommitError{Outcome: CommitConfirmedNotCommitted, Cause: errors.New("synthetic database failure")}
			}
			req := RealConnectRequest{UpstreamSiteID: "site-1", UpstreamGroupID: "70", UpstreamGroupName: "upstream-only", GroupType: "openai", AdminGroupID: selectedGroup, AdminResourceID: "22", ReplaceAdminCredential: tc.replace, OperationID: "reuse-account"}
			if tc.reuseKey {
				req.UpstreamKeyID = "11"
			}
			response, err := svc.RealConnect(t.Context(), "user-1", req)
			if remote.keyCreates != tc.creates || remote.keyDeletes != tc.deletes || writes != tc.writes || remote.accountCreates != 0 || remote.protectedDeletes != 0 || remote.previews != 0 {
				t.Fatalf("unexpected resource mutations: Key create/delete=%d/%d, account write/create/delete=%d/%d/%d, previews=%d", remote.keyCreates, remote.keyDeletes, writes, remote.accountCreates, remote.protectedDeletes, remote.previews)
			}
			if tc.wantMode != "" {
				if err != nil || repo.saveCalls != 1 || response.ConfigurationStatus != "confirmed" || response.Configuration == nil || response.Configuration.Observation != "current" || response.Configuration.Concurrency != 63 || response.Connection.ProvisioningMode != tc.wantMode || response.Connection.AdminAccountID != "22" || response.Connection.UpstreamKeyID != "11" || response.Connection.CanDeleteRemote || response.WorkspaceAdminAccountID != "admin-1" {
					t.Fatalf("valid reuse did not save confirmed selection/mode: %v", err)
				}
				if err := svc.RealDisconnect(t.Context(), "user-1", RealDisconnectRequest{ConnectionID: response.Connection.ID, Mode: "full"}); !errors.Is(err, requestError(ErrorManagedDeleteOnly)) {
					t.Fatal("mixed/owned resource became remotely deletable")
				}
				if err := svc.RealDisconnect(t.Context(), "user-1", RealDisconnectRequest{ConnectionID: response.Connection.ID, Mode: "unlink"}); err != nil || cleaner.calls != 1 || repo.connection != nil {
					t.Fatal("active local-only unlink failed")
				}
				encoded, _ := json.Marshal(response)
				if strings.Contains(string(encoded), "synthetic-") {
					t.Fatal("response leaked a synthetic fixture credential")
				}
			} else {
				if err == nil || (!tc.failSave && repo.saveCalls != 0) {
					t.Fatalf("unconfirmed change saved a binding: writes=%d saveCalls=%d", writes, repo.saveCalls)
				}
				var failure *ImportFailure
				if !errors.As(err, &failure) {
					t.Fatal("missing import failure diagnostic")
				}
				if (tc.failSave || tc.outcome == "unknown") && failure.RetryAllowed {
					t.Fatal("unconfirmed operation allowed immediate retry")
				}
				if tc.outcome == "unchanged" && (!failure.RetryAllowed || failure.Cleanup != "confirmed") {
					t.Fatal("confirmed unchanged/reclaimed should allow retry")
				}
				if tc.outcome == "guard" {
					if failure.Stage != "validation" || failure.Diagnostics[0].Target != "local" || failure.StatusCode != 502 || failure.Cleanup != "not_needed" || !failure.RetryAllowed || !strings.Contains(failure.Diagnostics[0].Detail, "没有修改原凭据") || strings.Contains(failure.Diagnostics[0].Detail, "已读回") {
						t.Fatalf("guard rejection misreported: %+v", failure.Diagnostics)
					}
				}
				if tc.outcome == "guard read failure" || tc.outcome == "after guard read failure" {
					if len(failure.Diagnostics) != 1 || !strings.Contains(failure.Diagnostics[0].Detail, "未能确认主站账号的已有对接") || strings.Contains(failure.Diagnostics[0].Detail, "本次未创建或修改资源") || strings.Contains(failure.Diagnostics[0].Detail, "本次不会修改该账号") {
						t.Fatalf("guard reused a false no-resource-write promise: %+v", failure.Diagnostics)
					}
					if tc.outcome == "guard read failure" && (failure.Stage != "validation" || failure.Cleanup != "confirmed" || !failure.RetryAllowed || failure.StatusCode != 502) {
						t.Fatalf("pre-write guard changed cleanup result: %+v", failure)
					}
					if tc.outcome == "after guard read failure" && (failure.Stage != "persistence" || failure.Cleanup != "retained" || failure.RetryAllowed || failure.StatusCode != 409 || failure.AdminResourceID != "22" || failure.UpstreamKeyID != "11") {
						t.Fatalf("post-write guard changed outcome: %+v", failure)
					}
				}
				if tc.outcome == "after guard" {
					if failure.Stage != "persistence" || failure.Diagnostics[0].Target != "local" || failure.StatusCode != 409 || failure.Cleanup != "retained" || failure.RetryAllowed || !strings.Contains(failure.Diagnostics[0].Detail, "关联未保存") {
						t.Fatalf("post-change local failure misreported: %+v", failure.Diagnostics)
					}
				}
			}
		})
	}
}

func TestImportReuseChecksNewAPICopyPrefixAndExplainsMismatch(t *testing.T) {
	const sourceKey = "source-fixture-key-5678"
	const sourceURL = "https://c5-source.invalid"
	for _, tc := range []struct {
		name, mainKey, mainURL, changedKey string
		platform                           upstream.Platform
		matches, readbackError             bool
		wants                              []string
	}{
		{name: "copy prefix", mainKey: "sk-" + sourceKey, mainURL: sourceURL, platform: upstream.PlatformNewAPI, matches: true},
		{name: "different body", mainKey: "sk-main-fixture-key-1234", mainURL: sourceURL, platform: upstream.PlatformNewAPI, wants: []string{"API 地址一致", "Key 内容不同", "sk-mai...1234", "source...5678"}},
		{name: "different address", mainKey: "sk-" + sourceKey, mainURL: "https://fixture-user:fixture-password@c5-source.invalid/fixture-path?token=fixture-query", platform: upstream.PlatformNewAPI, wants: []string{"API 地址不同", "完整地址的写法不同", "Key 仅有 sk- 前缀差异"}},
		{name: "short unrelated key", mainKey: "demo1234", mainURL: sourceURL, platform: upstream.PlatformNewAPI, wants: []string{"****", "Key 内容不同"}},
		{name: "Sub2API still exact", mainKey: "sk-" + sourceKey, mainURL: sourceURL, platform: upstream.PlatformSub2API, wants: []string{"API 地址一致", "Key 内容不同"}},
		{name: "literal readback changed", mainKey: "sk-" + sourceKey, mainURL: sourceURL, changedKey: sourceKey, platform: upstream.PlatformNewAPI},
		{name: "readback export unavailable", mainKey: "sk-" + sourceKey, mainURL: sourceURL, readbackError: true, platform: upstream.PlatformNewAPI},
	} {
		t.Run(tc.name, func(t *testing.T) {
			remote := &c5RedTransport{platform: "openai"}
			svc, repo := c5RedService(t, remote)
			site := svc.upstreamLookup.(testUpstreamLookup).sites["site-1"]
			session := platformTestSession(tc.platform, sourceURL)
			site.Platform, site.Session = tc.platform, &session
			detail := map[string]any{"id": 22, "name": "existing-account", "platform": "openai", "type": "apikey", "status": "active", "priority": 4, "concurrency": 63, "group_ids": []int{7, 8}, "credentials": map[string]any{"pool_mode": false}}
			accountReads, writes := 0, 0
			c5UseOverride(svc, remote, func(r *http.Request) (*http.Response, error, bool) {
				switch r.URL.Path {
				case "/api/v1/admin/accounts":
					if r.Method == http.MethodGet {
						return c5SafeResponse(r, 200, map[string]any{"code": 0, "data": map[string]any{"items": []map[string]any{detail}, "total": 1, "page": 1, "page_size": 100}}), nil, true
					}
				case "/api/v1/admin/accounts/22":
					if r.Method == http.MethodGet {
						return c5SafeResponse(r, 200, map[string]any{"code": 0, "data": detail}), nil, true
					}
				case "/api/v1/admin/accounts/data":
					accountReads++
					if accountReads == 2 && tc.readbackError {
						return c5SafeResponse(r, 403, map[string]any{"code": "FORBIDDEN", "message": "synthetic-export-rejection"}), nil, true
					}
					key := tc.mainKey
					if accountReads == 2 && tc.changedKey != "" {
						key = tc.changedKey
					}
					account := map[string]any{"name": "existing-account", "platform": "openai", "type": "apikey", "credentials": map[string]any{"base_url": tc.mainURL, "api_key": key}}
					return c5SafeResponse(r, 200, map[string]any{"code": 0, "data": map[string]any{"accounts": []map[string]any{account}}}), nil, true
				case "/api/v1/keys/11":
					return c5SafeResponse(r, 200, map[string]any{"code": 0, "data": map[string]any{"id": 11, "group_id": 70, "key": sourceKey}}), nil, true
				case "/api/token/":
					return c5SafeResponse(r, 200, map[string]any{"success": true, "data": map[string]any{"items": []map[string]any{{"id": 11, "name": "existing-key", "group": "70"}}, "total": 1}}), nil, true
				case "/api/token/11/key":
					return c5SafeResponse(r, 200, map[string]any{"success": true, "data": map[string]any{"key": sourceKey}}), nil, true
				}
				return nil, nil, false
			})
			svc.SetManagedAccountCredentialChanger(reuseChangerFixture(func(context.Context, string, string, upstream.Session, upstream.Sub2APIImportConfiguration, upstream.ProbeCredential, upstream.ProbeCredential, func(context.Context) error) (ManagedAccountCredentialChangeResult, error) {
				writes++
				return ManagedAccountCredentialChangeResult{}, errors.New("unexpected credential replacement")
			}))
			request := RealConnectRequest{UpstreamSiteID: "site-1", UpstreamGroupID: "70", UpstreamGroupName: "upstream-only", GroupType: "openai", AdminGroupID: "7", AdminResourceID: "22", UpstreamKeyID: "11", OperationID: "existing-key-format"}
			result, err := svc.RealConnect(t.Context(), "user-1", request)
			if writes != 0 || remote.keyCreates != 0 || remote.keyDeletes != 0 || remote.accountCreates != 0 || remote.protectedDeletes != 0 {
				t.Fatal("existing-resource comparison changed remote resources")
			}
			if tc.matches {
				if err != nil || accountReads != 2 || repo.saveCalls != 1 || repo.connection.UpstreamKey != sourceKey || !equalImportIDSets(result.Connection.OwnGroupIDs, []string{"7", "8"}) || result.Connection.UpstreamKeyID != "11" || !result.Connection.PricingMappingEnabled {
					var failure *ImportFailure
					if errors.As(err, &failure) {
						t.Logf("import diagnostics: %+v", failure.Diagnostics)
					}
					t.Fatalf("expected a local binding preserving both groups and the chosen Key, got %v", err)
				}
				return
			}
			var failure *ImportFailure
			if !errors.As(err, &failure) || repo.saveCalls != 0 {
				t.Fatalf("expected refusal without saving, got %v", err)
			}
			if tc.readbackError {
				if accountReads != 2 || failure.Stage != "configuration_check" || failure.Diagnostics[0].Target != "main" || failure.RetryAllowed || !strings.Contains(failure.Diagnostics[0].Detail, "单项导出接口未取得可用响应") || strings.Contains(failure.Diagnostics[0].Detail, "已变化") || strings.Contains(failure.Diagnostics[0].Detail, "synthetic-export-rejection") {
					t.Fatalf("readback failure falsely attributed to credential change: %+v", failure.Diagnostics)
				}
				return
			}
			if tc.changedKey != "" {
				if accountReads != 2 || failure.Stage != "configuration_check" {
					t.Fatal("did not reject a change between the two account reads")
				}
				return
			}
			if failure.Message != "admin.mySites.errors.importCredentialMismatch" || !failure.RetryAllowed || len(failure.Diagnostics) != 1 {
				t.Fatalf("expected actionable mismatch, got %v (%+v)", err, failure.Diagnostics)
			}
			for _, want := range tc.wants {
				if !strings.Contains(failure.Diagnostics[0].Detail, want) {
					t.Errorf("comparison missing %q", want)
				}
			}
			encoded, _ := json.Marshal(failure)
			for _, private := range []string{sourceKey, tc.mainKey, "fixture-password", "fixture-path", "fixture-query"} {
				if strings.Contains(string(encoded), private) {
					t.Fatal("comparison exposed a complete credential or private URL part")
				}
			}
		})
	}
}

func TestCompositeImportReusesExistingKeyForOneNewGeminiAccount(t *testing.T) {
	remote := &c5RedTransport{platform: "gemini", secondGroupPlatform: "composite"}
	svc, repo := c5RedService(t, remote)
	c5UseOverride(svc, remote, func(r *http.Request) (*http.Response, error, bool) {
		if r.Method == http.MethodGet && r.URL.Path == "/api/v1/keys/11" {
			return c5SafeResponse(r, 200, map[string]any{"code": 0, "data": map[string]any{"id": 11, "group_id": 70, "key": "synthetic-c5-key"}}), nil, true
		}
		return nil, nil, false
	})
	req := c5RedRequest(t, "")
	req.UpstreamKeyID = "11"
	req.GroupType = "gemini"
	result, err := svc.RealConnect(t.Context(), "user-1", req)
	if err != nil || repo.saveCalls != 1 || remote.keyCreates != 0 || remote.keyDeletes != 0 || remote.accountCreates != 1 || remote.previews != 1 || result.Connection.ProvisioningMode != ProvisioningModeManagedAccount || result.Connection.GroupType != "gemini" || result.Connection.UpstreamKeyID != "11" || !reflect.DeepEqual(result.Connection.OwnGroupIDs, []string{"7", "8"}) {
		t.Fatalf("existing Key composite import did not preserve a single concrete account: %v", err)
	}
}

func TestImportReuseExistingKeyRechecksGroupAfterLock(t *testing.T) {
	remote := &c5RedTransport{platform: "openai"}
	svc, repo := c5RedService(t, remote)
	reads := 0
	c5UseOverride(svc, remote, func(r *http.Request) (*http.Response, error, bool) {
		if r.Method == http.MethodGet && r.URL.Path == "/api/v1/keys/11" {
			reads++
			group := 70
			if reads == 2 {
				group = 71
			}
			return c5SafeResponse(r, 200, map[string]any{"code": 0, "data": map[string]any{"id": 11, "group_id": group, "key": "synthetic-c5-key"}}), nil, true
		}
		return nil, nil, false
	})
	req := c5RedRequest(t, "")
	req.UpstreamKeyID = "11"
	_, err := svc.RealConnect(t.Context(), "user-1", req)
	if err == nil || reads != 2 || remote.keyCreates != 0 || remote.accountCreates != 0 || remote.keyDeletes != 0 || repo.saveCalls != 0 {
		t.Fatal("changed actual Key group allowed an import")
	}
}

func TestImportReuseNewAPIOptionsAndActualReadUseEffectiveAPI(t *testing.T) {
	remote := &c5RedTransport{platform: "openai", previewBaseURL: "https://effective.invalid"}
	svc, repo := c5RedService(t, remote)
	source := svc.upstreamLookup.(testUpstreamLookup).sites["site-1"]
	source.Platform = upstream.PlatformNewAPI
	source.Session = &upstream.Session{Platform: upstream.PlatformNewAPI, BaseURL: "https://c5-source.invalid", Cookie: "synthetic-cookie", UserID: "7"}
	source.APIURL = "https://effective.invalid"
	dirReads, valueReads := 0, 0
	c5UseOverride(svc, remote, func(r *http.Request) (*http.Response, error, bool) {
		switch r.URL.Path {
		case "/api/token/":
			dirReads++
			if r.URL.Host != "effective.invalid" {
				return nil, fmt.Errorf("test unexpected directory host"), true
			}
			return c5SafeResponse(r, 200, map[string]any{"success": true, "data": map[string]any{"items": []map[string]any{{"id": 11, "name": "same-id", "group": "70", "key": "synthetic-masked****"}}, "total": 1, "page": 1, "page_size": 100}}), nil, true
		case "/api/token/11/key":
			valueReads++
			if r.URL.Host != "effective.invalid" {
				return nil, fmt.Errorf("test unexpected Key host"), true
			}
			return c5SafeResponse(r, 200, map[string]any{"success": true, "data": map[string]any{"key": "synthetic-c5-key"}}), nil, true
		}
		return nil, nil, false
	})
	choices, err := svc.ListUpstreamCredentials(t.Context(), "user-1", "site-1", "70", "upstream-only")
	if err != nil || len(choices) != 1 || choices[0].ID != "11" {
		t.Fatalf("effective selection list failed: %v", err)
	}
	req := c5RedRequest(t, "")
	req.UpstreamKeyID = "11"
	_, err = svc.RealConnect(t.Context(), "user-1", req)
	if err != nil || repo.saveCalls != 1 || dirReads != 3 || valueReads != 2 || remote.keyCreates != 0 || remote.accountCreates != 1 {
		t.Fatalf("effective API selection/submission mismatch: dirs=%d keys=%d creates=%d err=%v", dirReads, valueReads, remote.accountCreates, err)
	}
}

func TestImportReuseLegacyBlankPlatformUnlinkCleansSub2APIRuntime(t *testing.T) {
	for _, platform := range []upstream.Platform{upstream.PlatformSub2API, upstream.PlatformNewAPI} {
		t.Run(string(platform), func(t *testing.T) {
			session := platformTestSession(platform, "https://main.fixture.invalid")
			state := &testStateRepo{state: &State{UserID: "user-1", AdminAccountID: "admin-1", Session: session}}
			repo := &testConnRepo{stateRepo: state, connection: &RealConnection{ID: "legacy-record", UserID: "user-1", WorkspaceAdminAccountID: "admin-1", UpstreamSiteID: "site-1", UpstreamGroupID: "70", AdminAccountID: "22", Status: ConnectionStatusActive, AdminPlatform: "", ProvisioningMode: ProvisioningModeLegacy}}
			svc := NewService(state, nil, nil)
			svc.connRepository = repo
			svc.SetAdminAccountResolver(testAdminResolver{currentID: "admin-1"})
			cleaner := &cleanupRuntimeRecorder{}
			svc.SetConnectionRuntimeCleaner(cleaner)
			if err := svc.RealDisconnect(t.Context(), "user-1", RealDisconnectRequest{ConnectionID: "legacy-record", Mode: "unlink"}); err != nil {
				t.Fatal(err)
			}
			want := 0
			if platform == upstream.PlatformSub2API {
				want = 1
			}
			if repo.connection != nil || cleaner.calls != want {
				t.Fatalf("legacy unlink runtime cleanup=%d want=%d", cleaner.calls, want)
			}
		})
	}
}

func TestImportReusePermissionDiagnosticsIdentifyActualReadStep(t *testing.T) {
	for _, tc := range []struct {
		name, path, step string
		platform         upstream.Platform
		cancel           bool
		existingAccount  bool
		selectionList    bool
	}{
		{"NewAPI directory denied", "/api/token/", "读取上游 Key 列表时失败", upstream.PlatformNewAPI, false, false, false},
		{"NewAPI full Key denied", "/api/token/11/key", "读取上游 Key 完整内容时失败", upstream.PlatformNewAPI, false, true, false},
		{"NewAPI directory timeout", "/api/token/", "读取上游 Key 列表时失败", upstream.PlatformNewAPI, true, false, false},
		{"Sub2API detail denied", "/api/v1/keys/11", "读取上游 Key 完整内容时失败", upstream.PlatformSub2API, false, false, false},
		{"selection list denied", "/api/token/", "读取上游 Key 列表时失败", upstream.PlatformNewAPI, false, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			remote := &c5RedTransport{platform: "gemini"}
			svc, repo := c5RedService(t, remote)
			site := svc.upstreamLookup.(testUpstreamLookup).sites["site-1"]
			session := platformTestSession(tc.platform, site.BaseURL)
			site.Platform, site.Session = tc.platform, &session
			account := map[string]any{"id": 22, "name": "existing-account", "platform": "gemini", "type": "apikey", "status": "active", "priority": 4, "concurrency": 63, "group_ids": []int{7, 8}, "credentials": map[string]any{"pool_mode": false}}
			reads := 0
			c5UseOverride(svc, remote, func(r *http.Request) (*http.Response, error, bool) {
				if r.URL.Path == tc.path {
					reads++
					if tc.cancel {
						return nil, context.DeadlineExceeded, true
					}
					return c5SafeResponse(r, 403, map[string]any{"success": false, "message": "The access token lacks the required permission: synthetic-permission"}), nil, true
				}
				switch r.URL.Path {
				case "/api/token/":
					return c5SafeResponse(r, 200, map[string]any{"success": true, "data": map[string]any{"items": []map[string]any{{"id": 11, "name": "existing-key", "group": "70"}}, "total": 1}}), nil, true
				case "/api/v1/admin/accounts":
					return c5SafeResponse(r, 200, map[string]any{"code": 0, "data": map[string]any{"items": []map[string]any{account}, "total": 1, "page": 1, "page_size": 100}}), nil, true
				case "/api/v1/admin/accounts/22":
					return c5SafeResponse(r, 200, map[string]any{"code": 0, "data": account}), nil, true
				case "/api/v1/admin/accounts/data":
					return c5SafeResponse(r, 200, map[string]any{"code": 0, "data": map[string]any{"accounts": []map[string]any{{"name": "existing-account", "platform": "gemini", "type": "apikey", "credentials": map[string]any{"base_url": site.BaseURL, "api_key": "synthetic-main-key"}}}}}), nil, true
				}
				return nil, nil, false
			})
			var err error
			wantStatus := 400
			if tc.selectionList {
				wantStatus = 500
				_, err = svc.ListUpstreamCredentials(t.Context(), "user-1", "site-1", "70", "upstream-only")
			} else {
				req := c5RedRequest(t, "")
				req.GroupType, req.UpstreamKeyID = "gemini", "11"
				if tc.existingAccount {
					req.AccountSettings, req.OwnGroupIDs = nil, nil
					req.AdminGroupID, req.AdminResourceID = "7", "22"
				}
				_, err = svc.RealConnect(t.Context(), "user-1", req)
			}
			var f *ImportFailure
			if !errors.As(err, &f) || f.Message != ErrorImportUpstreamKeyFailed || f.Stage != "validation" || f.StatusCode != wantStatus || f.Cleanup != "not_needed" || !f.RetryAllowed || len(f.Diagnostics) != 1 {
				t.Fatalf("expected actionable read-only failure, got %#v, err=%v", f, err)
			}
			d := f.Diagnostics[0]
			if d.Target != "upstream" || !strings.Contains(d.Detail, tc.step) || (!tc.cancel && (d.Reason != upstream.ErrorForbidden || d.HTTPStatus != 403 || !strings.Contains(d.Detail, "lacks the required permission"))) {
				t.Fatalf("wrong read/permission details: %+v", d)
			}
			if reads != 1 || remote.keyCreates != 0 || remote.accountCreates != 0 || remote.previews != 0 || remote.keyDeletes != 0 || repo.saveCalls != 0 {
				t.Fatal("selection failure continued into mutations")
			}
		})
	}
}

func TestImportReuseExistingAccountDetailTimeoutIsMainRead(t *testing.T) {
	remote := &c5RedTransport{platform: "openai"}
	svc, repo := c5RedService(t, remote)
	c5UseOverride(svc, remote, func(r *http.Request) (*http.Response, error, bool) {
		switch r.URL.Path {
		case "/api/v1/admin/accounts":
			return c5SafeResponse(r, 200, map[string]any{"code": 0, "data": map[string]any{"items": []map[string]any{{"id": 22, "name": "existing-account", "platform": "openai", "type": "apikey", "group_ids": []int{7, 8}}}, "total": 1, "page": 1, "page_size": 100}}), nil, true
		case "/api/v1/admin/accounts/22":
			return nil, context.DeadlineExceeded, true
		}
		return nil, nil, false
	})
	_, err := svc.RealConnect(t.Context(), "user-1", RealConnectRequest{UpstreamSiteID: "site-1", UpstreamGroupID: "70", GroupType: "openai", AdminGroupID: "7", AdminResourceID: "22", UpstreamKeyID: "11"})
	var f *ImportFailure
	if !errors.As(err, &f) || f.Message != ErrorImportConfigurationUnavailable || f.Stage != "validation" || f.StatusCode != 400 || len(f.Diagnostics) != 1 || f.Diagnostics[0].Target != "main" || !strings.Contains(f.Diagnostics[0].Detail, "读取主站已有账号配置时失败") || !f.RetryAllowed || remote.keyCreates != 0 || remote.accountCreates != 0 || repo.saveCalls != 0 {
		t.Fatalf("wrong main detail failure: %#v, %v", f, err)
	}
}

func TestImportReuseSourceRecheckAfterModelPreviewIsLocal(t *testing.T) {
	remote := &c5RedTransport{platform: "openai"}
	svc, repo := c5RedService(t, remote)
	site := svc.upstreamLookup.(testUpstreamLookup).sites["site-1"]
	c5UseOverride(svc, remote, func(r *http.Request) (*http.Response, error, bool) {
		if r.URL.Path == "/api/v1/keys/11" {
			return c5SafeResponse(r, 200, map[string]any{"code": 0, "data": map[string]any{"id": 11, "group_id": 70, "key": "synthetic-c5-key"}}), nil, true
		}
		if strings.HasSuffix(r.URL.Path, "sync-upstream-preview") {
			response, err := remote.RoundTrip(r)
			site.APIURL = "https://changed-source.invalid"
			return response, err, true
		}
		return nil, nil, false
	})
	req := c5RedRequest(t, "")
	req.UpstreamKeyID = "11"
	_, err := svc.RealConnect(t.Context(), "user-1", req)
	var f *ImportFailure
	if !errors.As(err, &f) || f.Stage != "validation" || f.StatusCode != 502 || f.Cleanup != "not_needed" || !f.RetryAllowed || len(f.Diagnostics) != 1 || f.Diagnostics[0].Target != "local" || !strings.Contains(f.Diagnostics[0].Detail, "本次未创建主站账号") {
		t.Fatalf("source recheck misreported: %#v, %v", f, err)
	}
	if remote.previews != 1 || remote.keyCreates != 0 || remote.accountCreates != 0 || remote.keyDeletes != 0 || repo.saveCalls != 0 {
		t.Fatal("source recheck changed actual import safety")
	}
}

func TestImportReuseDirectContextCancellationKeepsActualTarget(t *testing.T) {
	for _, target := range []string{"upstream", "main"} {
		t.Run(target, func(t *testing.T) {
			remote := &c5RedTransport{platform: "openai"}
			svc, repo := c5RedService(t, remote)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			account := map[string]any{"id": 22, "name": "existing-account", "platform": "openai", "type": "apikey", "group_ids": []int{7, 8}}
			c5UseOverride(svc, remote, func(r *http.Request) (*http.Response, error, bool) {
				if target == "upstream" && r.URL.Path == "/api/v1/keys/11" || target == "main" && r.URL.Path == "/api/v1/admin/accounts/22" {
					cancel()
					return nil, context.Canceled, true
				}
				if r.URL.Path == "/api/v1/admin/accounts" {
					return c5SafeResponse(r, 200, map[string]any{"code": 0, "data": map[string]any{"items": []map[string]any{account}, "total": 1, "page": 1, "page_size": 100}}), nil, true
				}
				return nil, nil, false
			})
			req := c5RedRequest(t, "")
			req.UpstreamKeyID = "11"
			step := "读取上游 Key 完整内容时失败"
			if target == "main" {
				req.GroupType, req.AdminGroupID, req.AdminResourceID, req.OwnGroupIDs = "openai", "7", "22", nil
				step = "读取主站已有账号配置时失败"
			}
			_, err := svc.RealConnect(ctx, "user-1", req)
			var f *ImportFailure
			if !errors.As(err, &f) || !errors.Is(err, context.Canceled) || f.StatusCode != 400 || f.Cleanup != "not_needed" || !f.RetryAllowed || len(f.Diagnostics) != 1 || f.Diagnostics[0].Target != target || f.Diagnostics[0].Reason != ErrorImportCancelled || !strings.Contains(f.Diagnostics[0].Detail, step) || !strings.Contains(f.Diagnostics[0].Detail, "请求已取消") {
				t.Fatalf("raw cancellation lost cause or step: %#v, %v", f, err)
			}
			if remote.accountCreates != 0 || remote.keyCreates != 0 || remote.keyDeletes != 0 || repo.saveCalls != 0 {
				t.Fatal("canceled read changed resources")
			}
		})
	}
}

func TestImportAdminSelectionListPreservesReadFailureStatusAndCause(t *testing.T) {
	for _, path := range []string{"/api/v1/admin/groups", "/api/v1/admin/accounts"} {
		t.Run(path, func(t *testing.T) {
			remote := &c5RedTransport{platform: "openai"}
			svc, repo := c5RedService(t, remote)
			c5UseOverride(svc, remote, func(r *http.Request) (*http.Response, error, bool) {
				if r.URL.Path == path {
					return c5SafeResponse(r, 403, map[string]any{"code": "FORBIDDEN", "message": "管理员权限不足"}), nil, true
				}
				return nil, nil, false
			})
			_, err := svc.ListAdminResources(t.Context(), "user-1", "7")
			var f *ImportFailure
			if !errors.As(err, &f) || f.StatusCode != 500 || f.Cleanup != "not_needed" || len(f.Diagnostics) != 1 || f.Diagnostics[0].Target != "main" || f.Diagnostics[0].HTTPStatus != 403 || !strings.Contains(f.Diagnostics[0].Detail, "管理员权限不足") {
				t.Fatalf("admin selection lost actual cause: %#v, %v", f, err)
			}
			if repo.saveCalls != 0 || remote.keyCreates != 0 || remote.accountCreates != 0 {
				t.Fatal("read failure wrote resources")
			}
		})
	}
}
