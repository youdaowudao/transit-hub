package my_sites

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"transithub/backend/internal/shared/workspacescope"
)

type scheduledGroupRepo struct {
	newAPIGroupInventoryRepo
	metadata    map[string]InventoryGroupBindingMetadata
	validations int
}

func (r *scheduledGroupRepo) ReadInventoryConnectionSnapshots(ctx context.Context, u, w string, scope ScopedConnectionScope) ([]ScopedConnectionSnapshot, map[string]InventoryGroupBindingMetadata, error) {
	rows, _, err := r.newAPIGroupInventoryRepo.ReadInventoryConnectionSnapshots(ctx, u, w, scope)
	return rows, r.metadata, err
}

func (r *scheduledGroupRepo) ValidateInventoryWorkspace(ctx context.Context, scope workspacescope.Scope, current bool) error {
	r.validations++
	if current || scope.UserID != "u" || scope.AdminAccountID != "w" || scope.CreatedAt != "2026-11-27T01:00:00Z" {
		return workspacescope.ErrChanged
	}
	return r.inventoryTestRepo.ValidateInventoryWorkspace(ctx, scope, current)
}

type scheduledGroupObservations struct {
	*newAPIGroupCriticalObservation
	preparations int
	secondPeeks  int
	expireSecond bool
	onPrepare    func()
}

func (r *scheduledGroupObservations) PrepareNewAPIGroupObservation(ctx context.Context, u, w, site string, keys []string) bool {
	r.preparations++
	if r.onPrepare != nil {
		r.onPrepare()
	}
	r.available = ctx.Err() == nil && u == "u" && w == "w" && site == "site" && strings.Join(keys, "\x00") == r.observation.BindingSignature
	return r.available
}

func (r *scheduledGroupObservations) PeekNewAPIGroupObservation(u, w, site, key, id string) (NewAPIGroupObservation, bool) {
	if id == "102" {
		r.secondPeeks++
		if r.expireSecond && r.secondPeeks == 1 {
			o := r.observation
			o.KeyID = key
			return o, true
		}
		return NewAPIGroupObservation{UnavailableReason: "上游未返回这个 Key 的原始分组。"}, false
	}
	return r.newAPIGroupCriticalObservation.PeekNewAPIGroupObservation(u, w, site, key, id)
}

func TestNewAPIGroupScheduledIndependentRegistration(t *testing.T) {
	for _, tc := range []struct {
		name                                                             string
		verify, prepare, validate, puts, updated, unchanged, unconfirmed int
		reason                                                           string
	}{
		{"new", 1, 1, 1, 1, 1, 0, 0, ""},
		{"unchanged", 1, 1, 0, 0, 0, 1, 0, ""},
		{"missing", 0, 0, 0, 0, 0, 0, 0, ""},
		{"disabled", 0, 0, 0, 0, 0, 0, 1, "停用"},
		{"legacy-invalid-key", 0, 0, 0, 0, 0, 0, 1, "编号"},
		{"ambiguous", 0, 0, 0, 0, 0, 0, 1, "不一致"},
		{"legacy-not-listed", 1, 1, 1, 1, 1, 0, 1, "主站名单"},
		{"legacy-unavailable", 1, 1, 1, 1, 1, 0, 1, "原始分组"},
		{"legacy-expired-on-second-peek", 1, 1, 1, 1, 1, 0, 1, "原始分组"},
		{"absent-main", 1, 0, 0, 0, 0, 0, 1, "主站名单"},
		{"workspace-changed", 1, 1, 1, 0, 0, 0, 1, "工作区"},
		{"login-changed", 1, 1, 1, 0, 0, 0, 1, "主站登录"},
		{"busy", 1, 1, 0, 0, 0, 0, 1, "另一轮"},
		{"conflict", 1, 1, 1, 1, 0, 0, 1, "主站未接受"},
		{"unknown", 1, 1, 1, 1, 0, 0, 1, "发送后结果未知"},
		{"incomplete-main", 1, 0, 0, 0, 0, 0, 0, "未取得完整"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, _, sites, obs, peer, main, connections, stock := newAPIGroupCriticalFixture(t, "new", "old", true)
			obs.available = false // No health refresh or prior observation.
			reader := &scheduledGroupObservations{newAPIGroupCriticalObservation: obs}
			repo := &scheduledGroupRepo{metadata: map[string]InventoryGroupBindingMetadata{"conn": {UpstreamKeyID: "11", UpstreamPlatform: "newapi"}}}
			repo.valid = true
			repo.rows = connections
			row := scopedTestRow("conn", "101")
			row.AdminPlatform = connections[0].AdminPlatform
			repo.snapshots = []ScopedConnectionSnapshot{row}
			account := func(id int) map[string]any {
				return map[string]any{"id": id, "type": "apikey", "platform": "openai", "credentials": map[string]any{"base_url": stock["101"].BaseURL}, "extra": map[string]any{"upstream_newapi_group": "old"}}
			}
			items := []map[string]any{account(101)}
			verify, lists := 0, 0
			svc, state := scopedTestService(&repo.scopedAdditionalRepo, main, func(r *http.Request) (*http.Response, error) {
				switch r.URL.Path {
				case "/api/v1/auth/me":
					verify++
					return c5SafeResponse(r, 200, map[string]any{"code": 0, "data": map[string]any{"role": "admin"}}), nil
				case "/api/v1/admin/accounts":
					lists++
					if tc.name == "incomplete-main" {
						return c5SafeResponse(r, 200, map[string]any{"code": 0, "data": map[string]any{"items": items, "total": -1}}), nil
					}
					return c5SafeResponse(r, 200, map[string]any{"code": 0, "data": map[string]any{"items": items, "total": len(items), "page": 1, "page_size": 100}}), nil
				default:
					return peer.RoundTrip(r)
				}
			})
			svc.connRepository = repo
			svc.upstreamLookup = sites
			svc.SetGroupObservationReader(reader)
			switch tc.name {
			case "unchanged":
				obs.observation.Group = "old"
			case "missing":
				repo.snapshots[0].Status = "missing"
			case "disabled":
				disabled := false
				sites.site.Enabled = &disabled
			case "legacy-invalid-key":
				repo.metadata["conn"] = InventoryGroupBindingMetadata{UpstreamKeyID: "0"}
			case "ambiguous":
				repo.snapshots = append(repo.snapshots, scopedTestRow("other", "101"))
				repo.metadata["other"] = InventoryGroupBindingMetadata{UpstreamKeyID: "12", UpstreamPlatform: "sub2api"}
			case "legacy-unavailable", "legacy-expired-on-second-peek", "legacy-not-listed":
				legacy := connections[0]
				legacy.ID, legacy.AdminAccountID, legacy.UpstreamPlatform, legacy.UpstreamKeyID = "legacy", "102", "", "12"
				repo.rows = append(repo.rows, legacy)
				repo.snapshots = append(repo.snapshots, scopedTestRow("legacy", "102"))
				repo.metadata["legacy"] = InventoryGroupBindingMetadata{UpstreamKeyID: "12"}
				reader.observation.BindingSignature = "11\x0012"
				reader.expireSecond = tc.name == "legacy-expired-on-second-peek"
				if tc.name != "legacy-not-listed" {
					items = append(items, account(102))
				}
			case "absent-main":
				items = []map[string]any{account(103)}
			case "workspace-changed":
				reader.onPrepare = func() { repo.valid = false }
			case "login-changed":
				reader.onPrepare = func() { state.state.Session.AccessToken = "synthetic-replacement" }
			case "busy":
				release, _ := svc.admitGroupRegistration("u", "w")
				defer release()
			case "conflict":
				peer.errorMessage = "分组已变化 " + peer.actualKey
			case "unknown":
				peer.badReceipt = true
			}
			summary, reason, next := svc.RunScheduledNewAPIGroupRegistration(t.Context(), workspacescope.Scope{UserID: "u", AdminAccountID: "w", CreatedAt: "2026-11-27T01:00:00Z"})
			if repo.sidecars != 1 || !repo.scope.WorkspaceWide || repo.scope.WorkspaceAdminAccountID != "w" || repo.writes != 0 || repo.reads != tc.validate || repo.validations != tc.validate || verify != tc.verify || lists != tc.verify || reader.preparations != tc.prepare || int(peer.requests.Load()) != tc.puts {
				t.Fatalf("snapshots=%d writes=%d rereads=%d identity=%d verify=%d lists=%d prepared=%d put=%d", repo.sidecars, repo.writes, repo.reads, repo.validations, verify, lists, reader.preparations, peer.requests.Load())
			}
			if tc.name == "incomplete-main" {
				if summary != nil || !strings.Contains(reason, tc.reason) || next == "" {
					t.Fatal("an incomplete account list must fail the round")
				}
				return
			}
			if summary == nil || reason != "" || next != "" || summary.Updated != tc.updated || summary.Unchanged != tc.unchanged || summary.Unconfirmed != tc.unconfirmed || len(summary.Issues) != tc.unconfirmed {
				t.Fatalf("wrong account counts or success note leaked into issues: %+v", summary)
			}
			if tc.updated > 0 && (peer.applied.Load() != 1 || peer.actualGroup != "new") {
				t.Fatal("conditional peer did not receive the actual group")
			}
			if tc.unconfirmed != 0 {
				issue := summary.Issues[0]
				if issue.AccountID != "" || issue.AccountName != "" || issue.Next == "" || !strings.Contains(issue.Detail, tc.reason) || strings.Contains(issue.Detail, "synthetic") || tc.puts == 0 && !strings.Contains(issue.Detail, "未发送") {
					t.Fatalf("unsafe or incorrect first failure: %+v", issue)
				}
			}
			if tc.name == "legacy-not-listed" && reader.secondPeeks != 0 {
				t.Fatal("excluded account re-entered the sender through the shared snapshot")
			}
			if reader.expireSecond && reader.secondPeeks != 2 {
				t.Fatal("the original legacy binding must be checked again after admission")
			}
		})
	}
}
