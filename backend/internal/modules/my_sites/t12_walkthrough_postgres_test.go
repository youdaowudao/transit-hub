package my_sites

import (
	"context"
	"errors"
	"testing"
	"time"

	"transithub/backend/internal/modules/upstream"
)

func walkthroughConnection(id, account, group string) RealConnection {
	return RealConnection{
		ID: id, UserID: "user-1", WorkspaceAdminAccountID: "workspace-1", UpstreamSiteID: "site-s",
		UpstreamGroupID: group, UpstreamGroupName: "上游分组" + group, UpstreamKeyID: "416",
		AdminAccountID: account, AdminAccountName: "账号" + account,
		OwnGroupIDs: []string{"7"}, OwnGroupNames: []string{"own-a"}, GroupType: "openai",
		ProvisioningMode: ProvisioningModeManaged, Status: ConnectionStatusActive,
		UpstreamPlatform: string(upstream.PlatformSub2API), AdminPlatform: string(upstream.PlatformSub2API),
		PricingMappingEnabled: true, CreatedAt: time.Now().UTC().Format(time.RFC3339Nano),
	}
}

// SPEC T12 的操作步骤，在真实的本地存储（PostgreSQL 隔离 schema）里按合成数据走一遍：
// 账号 141 和 416 号 Key 在上游分组 X、Y 下各有一条记录，主站账号 524 实际在用 X。
//  1. 账号 141 已登记 X，再次登记同一条应被拒绝；
//  2. 只在 X 那一行取消对接，选“仅取消关联”，不勾选“同时移除调价数据源”；
//  3. 再在 X 登记 524，保存成功；
//  4. X 行变成 524，Y 行仍是 141，没有被改动；X 的调价数据源保留，没有多出也没有丢失。
func TestT12WalkthroughCancelOldLinkThenRegisterTheAccountInUse(t *testing.T) {
	pool, repo := openMySitesCleanupPostgres(t)
	prepareCleanupState(t, repo, nil)
	if _, err := pool.Exec(t.Context(), `CREATE TABLE upstream_sites (id text, user_id text, admin_account_id text, name text)`); err != nil {
		t.Fatal(err)
	}
	x := walkthroughConnection("conn-x", "141", "X")
	y := walkthroughConnection("conn-y", "141", "Y")
	for _, conn := range []RealConnection{x, y} {
		if err := repo.SaveRealConnectionWithPricingMapping(t.Context(), conn); err != nil {
			t.Fatalf("准备合成数据失败：%v", err)
		}
	}

	// 1. 同一账号重复登记同一个目标，仍应被拒绝。
	blocked := walkthroughConnection("conn-x-repeated", "141", "X")
	if err := repo.SaveRealConnectionWithPricingMapping(t.Context(), blocked); !errors.Is(err, requestError(ErrorConnectionExists)) {
		t.Fatalf("同一账号重复登记同组应拒绝，实际：%v", err)
	}

	// 2. 只在 X 那一行取消对接：仅取消关联，保留调价数据源。
	runtime := &cleanupRuntimeRecorder{}
	if err := repo.DeleteRealConnectionWithPricingMappingChecked(t.Context(), x, false, func(ctx context.Context, conn RealConnection) error {
		if conn.ID != x.ID {
			t.Fatal("runtime cleanup escaped the selected active connection")
		}
		return runtime.CleanupRealConnectionRuntime(ctx, conn.UserID, conn.WorkspaceAdminAccountID, conn.ID)
	}); err != nil {
		t.Fatalf("取消 X 行的对接失败：%v", err)
	}

	if runtime.calls != 1 {
		t.Fatal("active Sub2API unlink did not clean the old runtime exactly once")
	}

	// 取消之后、重新登记之前：X 的调价数据源仍在（没有勾选“同时移除调价数据源”）。
	if targets := walkthroughTargets(t, repo); targets["上游分组X"] != 1 || targets["上游分组Y"] != 1 {
		t.Fatalf("取消对接后两个上游分组的调价数据源都应保留：%v", targets)
	}

	// 3. 在 X 登记实际在用的 524，不会被拒绝。
	fresh := walkthroughConnection("conn-x-524", "524", "X")
	if err := repo.SaveRealConnectionWithPricingMapping(t.Context(), fresh); err != nil {
		t.Fatalf("取消旧记录后登记 524 不应被拒绝：%v", err)
	}

	// 4. X 行已改为 524，Y 行仍是 141；调价数据源保留且只有一份。
	connections, err := repo.ListRealConnections(t.Context(), "user-1", "workspace-1")
	if err != nil {
		t.Fatal(err)
	}
	byGroup := map[string]RealConnection{}
	for _, conn := range connections {
		if _, dup := byGroup[conn.UpstreamGroupID]; dup {
			t.Fatalf("同一个上游分组出现了两条有效记录：%+v", connections)
		}
		byGroup[conn.UpstreamGroupID] = conn
	}
	if len(connections) != 2 || byGroup["X"].AdminAccountID != "524" || byGroup["X"].UpstreamKeyID != "416" ||
		byGroup["Y"].AdminAccountID != "141" || byGroup["Y"].ID != "conn-y" || byGroup["Y"].UpstreamKeyID != "416" {
		t.Fatalf("X 行应为 524，Y 行应仍是 141 且没被改动：%+v", connections)
	}
	targets := walkthroughTargets(t, repo)
	if targets["上游分组X"] != 1 || targets["上游分组Y"] != 1 || len(targets) != 2 {
		t.Fatalf("两个上游分组的调价数据源都应保留且各一份：%v", targets)
	}
}

// walkthroughTargets 返回 own-a 的调价映射里每个上游分组出现的次数。
func walkthroughTargets(t *testing.T, repo *Repository) map[string]int {
	t.Helper()
	state, err := repo.Get(t.Context(), "user-1", "workspace-1")
	if err != nil {
		t.Fatal(err)
	}
	targets := map[string]int{}
	for _, mapping := range state.Mappings {
		if mapping.OwnGroup != "own-a" {
			continue
		}
		for _, target := range mapping.UpstreamTargets {
			targets[target.GroupName]++
		}
	}
	return targets
}

// Migrations added admin_platform with an empty default. The old scoped check
// already regards these rows as applicable inside a Sub2API workspace; local
// unlink must clear their running state too, without assuming other platforms.
func TestCheckedUnlinkLegacyActiveRuntimeUsesStoredWorkspacePlatformPostgres(t *testing.T) {
	for _, tc := range []struct {
		name        string
		platform    upstream.Platform
		wantRuntime int
	}{
		{"Sub2API", upstream.PlatformSub2API, 1},
		{"NewAPI", upstream.PlatformNewAPI, 0},
		{"unknown", "", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool, repo := openMySitesCleanupPostgres(t)
			if err := repo.Save(t.Context(), State{UserID: "user-1", AdminAccountID: "workspace-1", Session: upstream.Session{Platform: tc.platform}}); err != nil {
				t.Fatal(err)
			}
			conn := walkthroughConnection("legacy-active", "141", "legacy")
			conn.AdminPlatform = ""
			conn.PricingMappingEnabled = false
			if err := repo.SaveRealConnection(t.Context(), conn); err != nil {
				t.Fatal(err)
			}
			runtime := &cleanupRuntimeRecorder{}
			service := NewService(repo, nil, nil)
			service.SetAdminAccountResolver(testAdminResolver{currentID: "workspace-1"})
			service.SetConnectionRuntimeCleaner(runtime)
			expected := expectedConnectionIdentity(conn)
			if err := service.RealDisconnect(t.Context(), "user-1", RealDisconnectRequest{Mode: "unlink", ConnectionID: conn.ID, ExpectedConnection: &expected}); err != nil {
				t.Fatal(err)
			}
			assertCleanupConnectionCount(t, pool, conn.ID, 0)
			var held int
			if err := pool.QueryRow(t.Context(), "SELECT count(*) FROM real_connection_changes WHERE kind='manual_unlinked' AND admin_account_id=$1", conn.AdminAccountID).Scan(&held); err != nil || held != tc.wantRuntime {
				t.Fatal("checked legacy local unlink did not preserve the right platform", err)
			}
			conn.ID = "ordinary-legacy-active"
			if err := repo.SaveRealConnection(t.Context(), conn); err != nil {
				t.Fatal(err)
			}
			if err := repo.DeleteRealConnectionWithPricingMapping(t.Context(), conn, false); err != nil {
				t.Fatal(err)
			}
			if err := pool.QueryRow(t.Context(), "SELECT count(*) FROM real_connection_changes WHERE kind='manual_unlinked' AND admin_account_id=$1", conn.AdminAccountID).Scan(&held); err != nil || held != 2*tc.wantRuntime {
				t.Fatal("ordinary legacy local unlink did not preserve the right platform", err)
			}
			if runtime.calls != tc.wantRuntime {
				t.Fatalf("runtime cleanup calls=%d want=%d", runtime.calls, tc.wantRuntime)
			}
		})
	}
}
