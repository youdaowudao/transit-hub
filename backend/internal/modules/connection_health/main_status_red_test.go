package connection_health

import (
	"testing"
	"time"
	"transithub/backend/internal/modules/upstream"
)

func TestMainStatusAutoFinishPostgres(t *testing.T) {
	p := stageAPostgresPool(t)
	ctx := t.Context()
	repo := NewRepository(p)
	if err := repo.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		id, phase, source string
		age               time.Duration
		done              bool
	}{
		{"11", "uncertain", "", 20 * time.Minute, true},
		{"12", "uncertain", "manual", 19*time.Minute + 59*time.Second, false},
		{"13", "uncertain", "manual", 24 * time.Hour, true},
		{"14", "confirmed_applied", "", time.Minute, true},
	} {
		t.Run(tc.id, func(t *testing.T) {
			target := "sub2api:w:" + tc.id
			_, err := p.Exec(ctx, `INSERT INTO connection_health_target_action_states(user_id,admin_account_id,target_id,original_status,last_applied_status,pending_status,pending_dispatch_id,pending_owner_id,pending_dispatch_phase,pending_action_kind,pending_source,updated_at) VALUES('u','w',$1,'active','inactive','active','dispatch','expired-owner',$2,'status',$3,$4)`, target, tc.phase, tc.source, time.Now().Add(-tc.age))
			if err != nil {
				t.Fatal(err)
			}
			row, err := repo.GetTargetActionState(ctx, "u", "w", target)
			if err != nil || row == nil {
				t.Fatal("missing fixture", err)
			}
			session := upstream.Session{Platform: upstream.PlatformSub2API, BaseURL: "https://fixture.invalid", AccessToken: "synthetic-token"}
			svc := &Service{repo: repo, accounts: fakeAdminAccountResolver{id: "other-workspace"}, mySites: confirmTestSessionReader{fakeMySitesReader: fakeMySitesReader{session: session}}, platformGroups: &actionConfirmationInventory{}}
			inv := &adminWorkspaceInventory{session: session, groupsComplete: true, snapshotStartedAt: row.UpdatedAt.Add(tc.age), groups: []adminInventoryGroup{{group: upstream.AdminGroupInfo{ID: "1"}, accounts: []upstream.AdminGroupAccountInfo{{ID: tc.id, Status: "inactive"}}}}}
			if tc.done {
				inv.session.AccessToken = "different-synthetic-session"
				if err := svc.reconcileMainStatus(ctx, row, inv, RemoteActionHealthGuard{}); err != nil {
					t.Fatal(err)
				}
				fresh, err := repo.GetTargetActionState(ctx, "u", "w", target)
				if err != nil || fresh == nil || !targetActionPending(fresh) {
					t.Fatal("observation from replaced login ended a pending action")
				}
				inv.session = session
			}
			for i := 0; i < 2; i++ {
				svc.restoreUnmanagedTargetActions(ctx, nil, nil, nil, nil, []TargetActionState{*row}, adminInventoryCache{"u|w": {inventory: inv}})
				row, err = repo.GetTargetActionState(ctx, "u", "w", target)
				if err != nil || row == nil || targetActionPending(row) == tc.done || row.Conflict != tc.done || row.LastAppliedStatus != "inactive" {
					t.Fatalf("pass %d: expected done=%t and main inactive protected, got %+v err=%v", i, tc.done, row, err)
				}
			}
		})
	}
}
