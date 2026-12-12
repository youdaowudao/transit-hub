package my_sites

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"transithub/backend/internal/modules/settings"
	"transithub/backend/internal/modules/upstream"
	"transithub/backend/internal/shared/businesstime"
	"transithub/backend/internal/shared/workspacescope"
)

var visibilityScope = workspacescope.Scope{UserID: "u", AdminAccountID: "w", CreatedAt: "2026-11-27T01:00:00Z"}

func visibilitySession() upstream.Session {
	return upstream.Session{Platform: upstream.PlatformSub2API, BaseURL: "https://main.invalid", AdminAPIKey: "synthetic-key"}
}

func visibilityTransport(t *testing.T, calls *[]string, listProof, detailProof bool) scopedRoundTripper {
	t.Helper()
	return func(r *http.Request) (*http.Response, error) {
		if r.Method != http.MethodGet || r.URL.Host != "main.invalid" || r.Header.Get("x-api-key") == "" {
			t.Error("unexpected remote write or upstream read")
		}
		res := scopedResponse(`{"code":0,"data":{"items":[],"total":0}}`, 200)
		proof := listProof
		switch r.URL.Path {
		case "/api/v1/admin/groups":
			return res, nil
		case "/api/v1/admin/accounts":
			*calls = append(*calls, "list")
		case "/api/v1/admin/accounts/101":
			*calls = append(*calls, "detail")
			res = scopedResponse(`{"code":404,"message":"not found"}`, 404)
			proof = detailProof
		default:
			t.Errorf("unexpected remote request %s", r.URL.Path)
		}
		if proof {
			res.Header.Set("X-Sub2API-Account-Visibility", "all")
		}
		return res, nil
	}
}

func TestAdminVisibilityScheduleSummary(t *testing.T) {
	repo := &inventoryTestRepo{valid: true}
	for i := 0; i < 113; i++ {
		row := scopedTestRow(fmt.Sprintf("private-row-%d", i), "101")
		row.AdminAccountName = "private-name"
		row.Status = ConnectionStatusMissing
		repo.snapshots = append(repo.snapshots, row)
	}
	var calls []string
	svc, _ := scopedTestService(&repo.scopedAdditionalRepo, visibilitySession(), visibilityTransport(t, &calls, true, false))
	svc.connRepository = repo
	now := time.Date(2026, 11, 27, 9, 0, 0, 0, businesstime.Location())
	cfg := &scheduleConfigFake{items: []settings.MainAccountCheckWorkspace{{Scope: visibilityScope, Config: settings.MainAccountCheckConfig{Enabled: true, Times: []string{"09:00", "13:00", "18:00", "22:00"}}}}}
	markers := &scheduleMarkersFake{values: map[string]string{}}
	s := &InventorySchedule{configs: cfg, markers: markers, now: func() time.Time { return now }, check: svc.checkConnectionInventoryForWorkspace}
	s.run(t.Context(), scheduledAccountCheck{scope: visibilityScope, scheduled: now})
	record, err := s.RecentMainAccountCheck(t.Context(), visibilityScope)
	if err != nil || record == nil || record.Status != "failed" || record.Unconfirmed != 113 || record.ConfirmedMissing != 0 || record.Cleaned == nil || *record.Cleaned != 0 || !strings.Contains(record.Reason, "已保留 113 条对接") || !strings.Contains(record.Next, "代理设置") {
		t.Fatalf("unexpected schedule summary %+v err=%v", record, err)
	}
	for _, value := range markers.values {
		if strings.Contains(value, "private-") || strings.Contains(value, `"101"`) {
			t.Fatal("account details in schedule")
		}
	}
	cfg.items[0].Config.Enabled = false
	result, err := svc.CheckScopedRealConnections(t.Context(), "u", ScopedCheckRequest{Mode: "inventory", SiteID: "site", WorkspaceAdminAccountID: "w", WorkspaceCreatedAt: visibilityScope.CreatedAt})
	if err != nil || result.Total != 113 || len(result.UnconfirmedConnectionIDs) != 113 || len(result.Issues) != 1 || result.Issues[0].Detail != record.Reason || result.Issues[0].AccountName != "" || !slices.Equal(calls, []string{"list", "detail", "list", "detail"}) || repo.writes != 0 {
		t.Fatalf("site check did not refresh and aggregate after schedule disabled: calls=%v issues=%+v err=%v", calls, result.Issues, err)
	}
}

func TestAdminVisibilityManualRequiresProofAndCheckedRepository(t *testing.T) {
	for _, name := range []string{"automatic", "manual without list proof", "manual without detail proof", "manual legacy repository"} {
		t.Run(name, func(t *testing.T) {
			repo := &scopedAdditionalRepo{snapshots: []ScopedConnectionSnapshot{scopedTestRow("a", "101")}}
			var calls []string
			svc, _ := scopedTestService(repo, visibilitySession(), visibilityTransport(t, &calls, name != "manual without list proof", name != "manual without detail proof"))
			mode := "manual"
			want := []string{"detail", "list"}
			if name == "automatic" {
				mode = name
				want = want[:1]
			}
			result, err := svc.CheckScopedRealConnections(t.Context(), "u", ScopedCheckRequest{WorkspaceAdminAccountID: "w", Mode: mode, GroupRefs: []ScopedGroupRef{{SiteID: "site", GroupID: "1"}}})
			if err != nil || repo.writes != 0 || len(result.UnconfirmedConnectionIDs) != 1 || len(result.Issues) != 1 || !slices.Equal(calls, want) {
				t.Fatalf("invalid downgrade calls=%v writes=%d result=%+v err=%v", calls, repo.writes, result, err)
			}
		})
	}
}

func adminVisibilityPG(t *testing.T) (*Repository, workspacescope.Scope) {
	t.Helper()
	repo, _ := scopedAdditionalPGSetup(t)
	ctx := t.Context()
	_, err := repo.db.Exec(ctx, `CREATE TABLE users(id text primary key,current_admin_account_id text); INSERT INTO users VALUES('u','w');
	CREATE TABLE admin_accounts(user_id text,id text primary key,created_at timestamptz,platform text); INSERT INTO admin_accounts VALUES('u','w','2026-11-27T01:00:00Z','sub2api');
	UPDATE real_connections SET status='missing',provisioning_mode='managed_key' WHERE id='a';
	UPDATE real_connections SET provisioning_mode='managed' WHERE id='b';`)
	if err != nil {
		t.Fatal(err)
	}
	session := visibilitySession()
	if err := repo.Save(ctx, State{UserID: "u", AdminAccountID: "w", Session: session, BaseURL: session.BaseURL}); err != nil {
		t.Fatal(err)
	}
	scope, err := repo.CaptureCleanupWorkspace(ctx, "u", "w")
	if err != nil {
		t.Fatal(err)
	}
	return repo, scope
}

func TestAdminVisibilityScopedCleanupPostgres(t *testing.T) {
	for _, mode := range []string{"manual", "site", "scheduled"} {
		t.Run(mode, func(t *testing.T) {
			repo, scope := adminVisibilityPG(t)
			ctx := t.Context()
			for _, mode := range []string{ProvisioningModeExisting, ProvisioningModeLegacy, ProvisioningModeManagedAccount, "outside"} {
				row := RealConnection{ID: mode, UserID: "u", WorkspaceAdminAccountID: "w", UpstreamSiteID: "site", UpstreamGroupID: "1", UpstreamGroupName: "Group", AdminAccountID: "101", AdminPlatform: "sub2api", Status: ConnectionStatusActive, ProvisioningMode: mode, CreatedAt: time.Now().UTC().Format(time.RFC3339Nano)}
				if mode == "outside" {
					row.UpstreamSiteID = "other"
					row.ProvisioningMode = ProvisioningModeExisting
				}
				if err := repo.SaveRealConnection(ctx, row); err != nil {
					t.Fatal(err)
				}
			}
			var calls []string
			lookup := &siteNameLookupSpy{}
			svc := NewService(repo, upstream.NewPlatformService(upstream.NewHTTPClient(&http.Client{Transport: visibilityTransport(t, &calls, true, true)})), lookup)
			svc.SetAdminAccountResolver(testAdminResolver{currentID: "w"})
			clean := &cleanupRuntimeRecorder{}
			svc.SetConnectionRuntimeCleaner(clean)
			want := 5
			order := []string{"list", "detail"}
			if mode == "scheduled" {
				want++
			}
			if mode == "manual" {
				order = []string{"detail", "list"}
			}
			check := func() (ScopedCheckResult, error) {
				if mode == "scheduled" {
					return svc.checkConnectionInventoryForWorkspace(ctx, scope, false, "")
				}
				req := ScopedCheckRequest{WorkspaceAdminAccountID: "w", WorkspaceCreatedAt: scope.CreatedAt, Mode: "inventory", SiteID: "site"}
				if mode == "manual" {
					req = ScopedCheckRequest{WorkspaceAdminAccountID: "w", Mode: mode, GroupRefs: []ScopedGroupRef{{SiteID: "site", GroupID: "1"}}}
				}
				return svc.CheckScopedRealConnections(ctx, "u", req)
			}
			result, err := check()
			if err != nil || len(result.CleanedConnectionIDs) != want || len(result.Issues) != 0 || lookup.calls != 0 || clean.calls != want || !slices.Equal(calls, order) || slices.Contains(result.CleanedConnectionIDs, "outside") != (mode == "scheduled") {
				t.Fatalf("scope cleanup=%+v runtime=%d calls=%v err=%v", result, clean.calls, calls, err)
			}
			result, err = check()
			if err != nil || result.Total != 0 || len(result.CleanedConnectionIDs) != 0 || clean.calls != want || !slices.Equal(calls, order) {
				t.Fatal("retry repeated cleanup or escaped scope")
			}
		})
	}
}

// Keep both real PG transactions and perturb only the interval between them.
type visibilityCleanupRaceRepo struct {
	*Repository
	beforeDelete func() error
}

func (r *visibilityCleanupRaceRepo) DeleteConfirmedMissingConnection(ctx context.Context, conn RealConnection, runtime func(context.Context, RealConnection) error, cleanup checkedMissingCleanup) error {
	if err := r.beforeDelete(); err != nil {
		return err
	}
	return r.Repository.DeleteConfirmedMissingConnection(ctx, conn, runtime, cleanup)
}

func TestAdminVisibilityCleanupFailuresPostgres(t *testing.T) {
	for _, name := range []string{"workspace", "session", "rebound", "xmin", "same group", "runtime", "commit unknown"} {
		t.Run(name, func(t *testing.T) {
			repo, scope := adminVisibilityPG(t)
			ctx := t.Context()
			race := &visibilityCleanupRaceRepo{Repository: repo, beforeDelete: func() error {
				var err error
				switch name {
				case "workspace":
					_, err = repo.db.Exec(ctx, `UPDATE users SET current_admin_account_id='other' WHERE id='u'`)
				case "session":
					session := visibilitySession()
					session.AdminAPIKey = "synthetic-rotated"
					err = repo.Save(ctx, State{UserID: "u", AdminAccountID: "w", Session: session, BaseURL: session.BaseURL})
				case "rebound":
					_, err = repo.db.Exec(ctx, `UPDATE real_connections SET admin_account_id='202'`)
				case "xmin":
					_, err = repo.db.Exec(ctx, `UPDATE real_connections SET status=status`)
				case "commit unknown":
					return &checkedDisconnectStorageError{Uncertain: true, Cause: context.DeadlineExceeded}
				}
				if err != nil {
					t.Fatal(err)
				}
				return nil
			}}
			var calls []string
			svc := NewService(race, upstream.NewPlatformService(upstream.NewHTTPClient(&http.Client{Transport: visibilityTransport(t, &calls, true, true)})), nil)
			clean := &cleanupRuntimeRecorder{}
			svc.SetConnectionRuntimeCleaner(clean)
			if name == "same group" {
				release, err := svc.tryBeginConnectionCreation("u", "w", "site", "1", "")
				if err != nil {
					t.Fatal(err)
				}
				defer release()
			}
			if name == "runtime" {
				clean.err = context.DeadlineExceeded
			}
			result, err := svc.checkConnectionInventoryForWorkspace(ctx, scope, true, "")
			if err != nil || len(result.CleanedConnectionIDs) != 0 || len(result.ConfirmedConnectionIDs) != 2 || len(result.Issues) != 2 || name != "runtime" && clean.calls != 0 || name == "runtime" && clean.calls != 2 {
				t.Fatalf("unexpected cleanup %+v runtime=%d err=%v", result, clean.calls, err)
			}
			if name == "commit unknown" && (result.Issues[0].Step != "cleanup_save_unknown" || result.Issues[0].RetryAllowed) {
				t.Fatal("unconfirmed commit allowed a blind retry")
			}
			for _, id := range []string{"a", "b"} {
				row, err := repo.GetRealConnection(ctx, id, "u", "w")
				if err != nil || row == nil || row.Status != ConnectionStatusMissing {
					t.Fatal("expected retained missing row")
				}
			}
		})
	}
}

func TestAdminVisibilitySaveRejectsUnprovenRowsPostgres(t *testing.T) {
	repo, scope := adminVisibilityPG(t)
	ctx := t.Context()
	rows, err := repo.ReadScopedConnectionSnapshots(ctx, "u", "w", ScopedConnectionScope{WorkspaceWide: true})
	if err != nil || len(rows) != 2 {
		t.Fatal("missing fixture")
	}
	proof := confirmedMissingEvidence{scope: scope, current: true, mainSession: visibilitySession(), rows: map[string]ScopedConnectionSnapshot{"a": rows[0]}}
	for _, name := range []string{"other row", "other user", "other workspace", "other account", "stale version", "other login"} {
		t.Run(name, func(t *testing.T) {
			row := rows[0]
			evidence := proof
			switch name {
			case "other row":
				row = rows[1]
			case "other user":
				row.UserID = "other"
			case "other workspace":
				row.WorkspaceAdminAccountID = "other"
			case "other account":
				row.AdminAccountID = "202"
			case "stale version":
				row.Xmin += "1"
			case "other login":
				evidence.mainSession.AdminAPIKey = "synthetic-changed"
			}
			result, err := repo.ApplyConfirmedMissingStatuses(ctx, evidence, []ScopedConnectionSnapshot{row}, map[string]string{row.ID: ConnectionStatusMissing})
			if err == nil || len(result.ConfirmedMissingSnapshots) > 0 {
				t.Fatalf("accepted unproven row %+v", result)
			}
		})
	}
}

func TestAdminVisibilityMixedDetailFailures(t *testing.T) {
	repo := &inventoryTestRepo{valid: true}
	for _, id := range []string{"101", "102", "103", "104"} {
		row := scopedTestRow(id, id)
		row.AdminAccountName = "name-" + id
		repo.snapshots = append(repo.snapshots, row)
	}
	svc, _ := scopedTestService(&repo.scopedAdditionalRepo, visibilitySession(), func(r *http.Request) (*http.Response, error) {
		res := scopedResponse(`{"code":0,"data":{"items":[],"total":0}}`, 200)
		switch r.URL.Path {
		case "/api/v1/admin/groups", "/api/v1/admin/accounts":
		case "/api/v1/admin/accounts/101":
			return scopedResponse(`{"message":"not found"}`, 404), nil
		case "/api/v1/admin/accounts/102":
			res = scopedResponse(`{"message":"访问限制"}`, 403)
		case "/api/v1/admin/accounts/103":
			res = scopedResponse(`{"code":0,"data":{"id":103}}`, 200)
		case "/api/v1/admin/accounts/104":
			return nil, context.DeadlineExceeded
		default:
			t.Error("unexpected request")
		}
		res.Header.Set("X-Sub2API-Account-Visibility", "all")
		return res, nil
	})
	svc.connRepository = repo
	result, err := svc.CheckScopedRealConnections(t.Context(), "u", ScopedCheckRequest{WorkspaceAdminAccountID: "w", WorkspaceCreatedAt: visibilityScope.CreatedAt, WorkspaceWide: true, Mode: "inventory"})
	if err != nil || repo.writes != 0 || len(result.UnconfirmedConnectionIDs) != 4 || len(result.Issues) != 4 {
		t.Fatalf("unexpected mixed result %+v err=%v", result, err)
	}
	for i, want := range []string{"访问限制", "仍能读取", "超时", "已保留 1 条对接"} {
		issue := result.Issues[i]
		if !strings.Contains(issue.Detail, want) || issue.Next == "" || i < 3 && issue.AccountName != repo.snapshots[i+1].AdminAccountName || i == 3 && issue.AccountName != "" {
			t.Fatalf("wrong cause or name %+v", issue)
		}
	}
}

func TestAdminVisibilitySharedPricingPostgres(t *testing.T) {
	repo, scope := adminVisibilityPG(t)
	ctx := t.Context()
	if _, err := repo.db.Exec(ctx, `UPDATE real_connections SET pricing_mapping_enabled=true, own_group_names='["shared","alone"]' WHERE id='a';
		UPDATE real_connections SET pricing_mapping_enabled=true, own_group_names='["shared"]',admin_account_id='202' WHERE id='b'`); err != nil {
		t.Fatal(err)
	}
	state, err := repo.Get(ctx, "u", "w")
	if err != nil || state == nil {
		t.Fatal("missing fixture state")
	}
	for _, name := range []string{"shared", "alone"} {
		state.Mappings = append(state.Mappings, GroupMapping{OwnGroup: name, UpstreamTargets: []UpstreamGroupRef{{SiteID: "site", GroupName: "Group"}}, PrimaryUpstreamSiteID: "site", PrimaryUpstreamGroupName: "Group", EnableAutoPricing: true})
	}
	if err := repo.Save(ctx, *state); err != nil {
		t.Fatal(err)
	}
	var calls []string
	fallback := visibilityTransport(t, &calls, true, true)
	transport := scopedRoundTripper(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/api/v1/admin/accounts" {
			res := scopedResponse(`{"code":0,"data":{"items":[{"id":202}],"total":1}}`, 200)
			res.Header.Set("X-Sub2API-Account-Visibility", "all")
			return res, nil
		}
		return fallback(r)
	})
	svc := NewService(repo, upstream.NewPlatformService(upstream.NewHTTPClient(&http.Client{Transport: transport})), nil)
	clean := &cleanupRuntimeRecorder{}
	svc.SetConnectionRuntimeCleaner(clean)
	result, err := svc.checkConnectionInventoryForWorkspace(ctx, scope, true, "")
	if err != nil || !slices.Equal(result.CleanedConnectionIDs, []string{"a"}) || result.ConfirmedStatuses["b"] != ConnectionStatusActive || clean.calls != 1 || !slices.Equal(calls, []string{"detail"}) {
		t.Fatalf("invalid cleanup %+v err=%v", result, err)
	}
	got, err := repo.Get(ctx, "u", "w")
	if err != nil || got == nil || len(got.Mappings) != 2 {
		t.Fatal("missing saved mappings")
	}
	shared, alone := got.Mappings[0], got.Mappings[1]
	if !shared.EnableAutoPricing || len(shared.UpstreamTargets) != 1 || shared.PrimaryUpstreamSiteID != "site" || alone.EnableAutoPricing || len(alone.UpstreamTargets) != 0 || alone.PrimaryUpstreamSiteID != "" {
		t.Fatal("shared source removed or obsolete source retained")
	}
}
