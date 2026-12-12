package connection_health

import (
	"errors"
	"reflect"
	"testing"
	"time"

	"transithub/backend/internal/modules/upstream"
)

func mainStatusInventory(at time.Time, status string) *adminWorkspaceInventory {
	return &adminWorkspaceInventory{
		snapshotStartedAt: at, groupsComplete: true,
		session: upstream.Session{Platform: upstream.PlatformSub2API, BaseURL: "https://fixture.invalid", AccessToken: "synthetic"},
		groups:  []adminInventoryGroup{{group: upstream.AdminGroupInfo{ID: "1"}, accounts: []upstream.AdminGroupAccountInfo{{ID: "42", Status: status}}}},
	}
}

func TestMainStatusOnlyReliableEvidence(t *testing.T) {
	start := time.Now()
	row := TargetActionState{UserID: "u", AdminAccountID: "w", TargetID: "sub2api:w:42", PendingActionKind: TargetMutationStatus,
		PendingStatus: "active", PendingSource: "automatic", PendingDispatchID: "d", PendingOwnerID: "owner", PendingDispatchPhase: DispatchUncertain, UpdatedAt: start.Add(-20 * time.Minute)}
	for _, tc := range []struct {
		name   string
		modify func(*TargetActionState, *adminWorkspaceInventory)
		ok     bool
	}{
		{"boundary", func(*TargetActionState, *adminWorkspaceInventory) {}, true},
		{"too early", func(_ *TargetActionState, i *adminWorkspaceInventory) {
			i.snapshotStartedAt = start.Add(-time.Nanosecond)
		}, false},
		{"legacy alias", func(s *TargetActionState, _ *adminWorkspaceInventory) { s.TargetID = "sub2api:w: 42 " }, false},
		{"logged out", func(_ *TargetActionState, i *adminWorkspaceInventory) { i.session.AccessToken = "" }, false},
		{"missing group", func(_ *TargetActionState, i *adminWorkspaceInventory) { i.groupsComplete = false }, false},
		{"read failed", func(_ *TargetActionState, i *adminWorkspaceInventory) {
			i.groups = append(i.groups, adminInventoryGroup{err: errors.New("read failed")})
		}, false},
		{"invisible", func(_ *TargetActionState, i *adminWorkspaceInventory) { i.groups = nil }, false},
		{"unknown", func(_ *TargetActionState, i *adminWorkspaceInventory) { i.groups[0].accounts[0].Status = "pending" }, false},
		{"lossy numeric status", func(_ *TargetActionState, i *adminWorkspaceInventory) { i.groups[0].accounts[0].Status = "1" }, false},
		{"opposite groups", func(_ *TargetActionState, i *adminWorkspaceInventory) {
			i.groups = append(i.groups, mainStatusInventory(start, "active").groups[0])
		}, false},
		{"agreeing groups", func(_ *TargetActionState, i *adminWorkspaceInventory) {
			i.groups = append(i.groups, mainStatusInventory(start, "disabled").groups[0])
		}, true},
		{"switch", func(s *TargetActionState, _ *adminWorkspaceInventory) {
			s.PendingActionKind = TargetMutationSchedulable
		}, false},
		{"delete", func(s *TargetActionState, _ *adminWorkspaceInventory) { s.PendingActionKind = TargetMutationDelete }, false},
		{"sending", func(s *TargetActionState, _ *adminWorkspaceInventory) { s.PendingDispatchPhase = DispatchSending }, false},
		{"confirmed old snapshot", func(s *TargetActionState, _ *adminWorkspaceInventory) {
			s.PendingDispatchPhase = DispatchConfirmedApplied
			s.UpdatedAt = start
		}, false},
		{"confirmed after update", func(s *TargetActionState, _ *adminWorkspaceInventory) {
			s.PendingDispatchPhase = DispatchConfirmedApplied
			s.UpdatedAt = start.Add(-time.Second)
		}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			current, inventory := row, mainStatusInventory(start, "inactive")
			tc.modify(&current, inventory)
			observation, ok := mainStatusObservation(&current, inventory)
			if ok != tc.ok || (ok && observation.Status != "inactive") {
				t.Fatalf("observation=%+v valid=%v", observation, ok)
			}
		})
	}
	row.PendingDispatchPhase = DispatchConfirmedApplied
	for _, status := range []string{"inactive", "unknown", ""} {
		current := row
		pair := RemoteActionCheckpoints{Target: &current}
		if reconcileRemoteAction(&pair, RemoteActionObservation{InventoryComplete: true, Visible: true, SnapshotStartedAt: start, Status: status}, func(string) bool { return false }) || !reflect.DeepEqual(pair.Target, &row) {
			t.Fatalf("ordinary reconciliation changed the waiting row for %q: %+v", status, pair.Target)
		}
	}
}

func TestMainStatusExplicitManualReplacement(t *testing.T) {
	original := TargetActionState{UserID: "u", AdminAccountID: "w", TargetID: "sub2api:w:42", AcceptedMainStatus: "inactive", Conflict: true, OriginalStatus: "active", LastAppliedStatus: "inactive", UpdatedAt: time.Now().Add(-time.Hour)}
	for _, phase := range []RemoteDispatchPhase{DispatchConfirmedApplied, DispatchConfirmedRejected, DispatchNotSent} {
		state := original
		pair := RemoteActionCheckpoints{Target: &state}
		target := AdminProbeTarget{TargetID: state.TargetID, AccountID: "42", Platform: "sub2api", AccountStatus: "inactive"}
		intent := manualTargetCheckpoint(pair, "u", "w", target, TargetMutationStatus, ActionSourceManual, "active", nil, nil)
		claim := RemoteActionClaim{RemoteActionScope: RemoteActionScope{"u", "w", state.TargetID}, Kind: ActionKindTarget, Target: &intent, DispatchID: "new", OwnerID: "manual", LeaseKey: "key"}
		if ok, err := claimRemoteAction(&pair, claim); !ok || err != nil {
			t.Fatal("manual claim blocked", err)
		}
		if !permitRemoteAction(&pair, claim) || !receiptRemoteAction(&pair, claim, phase, time.Now().Add(-time.Minute)) {
			t.Fatal("manual dispatch did not complete")
		}
		if !reconcileRemoteAction(&pair, RemoteActionObservation{InventoryComplete: true, Visible: true, SnapshotStartedAt: time.Now(), Status: "active"}, func(string) bool { return true }) || pair.Target == nil || targetActionPending(pair.Target) {
			t.Fatal("manual result not reconciled")
		}
		if phase == DispatchConfirmedApplied {
			if pair.Target.Conflict || pair.Target.AcceptedMainStatus != "" || pair.Target.LastAppliedStatus != "active" {
				t.Fatalf("manual success failed to replace protection: %+v", pair.Target)
			}
		} else if !pair.Target.Conflict || pair.Target.AcceptedMainStatus != "inactive" || pair.Target.LastAppliedStatus != "inactive" {
			t.Fatalf("failed manual write removed protection: %+v", pair.Target)
		}
	}
}

func TestMainStatusGuardAndReleasePostgres(t *testing.T) {
	pool := stageAPostgresPool(t)
	ctx := t.Context()
	repo := NewRepository(pool)
	if err := repo.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	const id = "sub2api:w:42"
	_, err := pool.Exec(ctx, `INSERT INTO connection_health_target_action_states(user_id,admin_account_id,target_id,original_status,last_applied_status,pending_status,pending_dispatch_id,pending_owner_id,pending_dispatch_phase,pending_action_kind,pending_source,updated_at)
		VALUES('u','w',$1,'active','inactive','active','d','former','uncertain','status','automatic',clock_timestamp()-interval '10 days')`, id)
	if err != nil {
		t.Fatal(err)
	}
	read := func() TargetActionState {
		t.Helper()
		row, err := repo.GetTargetActionState(ctx, "u", "w", id)
		if err != nil || row == nil {
			t.Fatal("missing row", err)
		}
		return *row
	}
	inv := mainStatusInventory(time.Now(), "inactive")
	platform := &fakePlatformActioner{}
	service := &Service{repo: repo, accounts: fakeAdminAccountResolver{id: "w"}, mySites: confirmTestSessionReader{fakeMySitesReader{session: inv.session}}, platformGroups: &actionConfirmationInventory{}, dispatcher: newRemoteActionDispatcher(nil, nil, platform)}
	cache := adminInventoryCache{"u|w": {inventory: inv}}
	run := func() {
		t.Helper()
		rows, err := repo.ListAllTargetActionStates(ctx)
		if err != nil {
			t.Fatal(err)
		}
		service.restoreUnmanagedTargetActions(ctx, nil, nil, nil, nil, rows, cache)
	}
	original := read()
	for _, statement := range []string{
		`INSERT INTO connection_health_runtime_leases(lease_key,owner_id,expires_at) VALUES('prior','former',clock_timestamp()+interval '1 minute')`,
		`DELETE FROM connection_health_runtime_leases WHERE lease_key='prior'; INSERT INTO connection_health_priority_sync_states(user_id,admin_account_id,target_id,pending_priority) VALUES('u','w','sub2api:w: 42 ',12)`,
	} {
		if _, err := pool.Exec(ctx, statement); err != nil {
			t.Fatal(err)
		}
		run()
		if !reflect.DeepEqual(read(), original) {
			t.Fatal("running owner or alias released pending")
		}
	}
	if _, err := pool.Exec(ctx, `DELETE FROM connection_health_priority_sync_states WHERE target_id='sub2api:w: 42 '`); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"connection-health:target:" + id, mutationRuntimeLeaseKey("u", "w")} {
		lease, acquired, err := repo.AcquireActionLease(ctx, key, false)
		if err != nil || !acquired {
			t.Fatal("fixture lease unavailable", err)
		}
		run()
		lease.Release()
		if !reflect.DeepEqual(read(), original) {
			t.Fatal("busy target or mutation lease was ignored")
		}
	}
	run()
	protected := read()
	if targetActionPending(&protected) || !protected.Conflict || protected.AcceptedMainStatus != "inactive" || protected.LastAppliedStatus != "inactive" {
		t.Fatalf("incorrect protected row %+v", protected)
	}
	service.repo = NewRepository(pool)
	inv.snapshotStartedAt = time.Now()
	run()
	if err := repo.UpsertTargetActionState(ctx, original); !errors.Is(err, ErrRemoteActionEvidenceChanged) {
		t.Fatal("stale upsert", err)
	}
	if err := repo.DeleteTargetActionState(ctx, "u", "w", id); !errors.Is(err, ErrRemoteActionEvidenceChanged) {
		t.Fatal("ordinary delete", err)
	}
	if err := repo.ReplaceGroupPolicyConfiguration(ctx, "u", "w", "1", "group", nil, nil, []string{id}, nil); err != nil {
		t.Fatal(err)
	}
	settings, err := repo.GetWorkspaceHealthSettings(ctx, "u", "w")
	if err != nil {
		t.Fatal(err)
	}
	if abandoned, err := repo.AbandonConflictedTargetAction(ctx, RemoteActionScope{"u", "w", id}, settings.ConfigGeneration, ConnectionHealthEvent{}); err != nil || abandoned {
		t.Fatal("abandoned protected row", err)
	}
	if !reflect.DeepEqual(read(), protected) {
		t.Fatal("restart or cleanup changed protected row")
	}
	target := AdminProbeTarget{TargetID: id, AccountID: "42", Platform: "sub2api", AccountStatus: "inactive", InventoryComplete: true, TestConfiguration: defaultTestConfiguration(), TestMemberships: []TestConfigurationSource{{AdminGroupID: "1"}}}
	spec := sub2APIActionTestSpec()
	second := spec
	second.modelName = "model-b"
	reconcile := func() {
		t.Helper()
		inv.snapshotStartedAt = time.Now()
		_, err := service.reconcileTargetRemoteActionWithFloor(ctx, "u", "w", inv.session, target, []probeModelSpec{spec, second}, nil, inv, adminMonitoringScope{})
		if err != nil {
			t.Fatal(err)
		}
	}
	writeProbe := func(model string, at time.Time) {
		t.Helper()
		state := ConnectionHealthState{UserID: "u", AdminAccountID: "w", ConnectionID: id, ModelName: model, State: StateHealthy, CurrentWeight: 100, LastRemoteAction: RemoteActionSub2APIStatusInactive, HealthEvidenceStatus: HealthEvidenceLegacy, LastProbeAt: &at}
		if model == "model-b" {
			protocol := TestProtocolChatCompletions
			now := time.Now()
			state.HealthEvidenceStatus, state.HealthEvidenceProtocol = HealthEvidenceValid, &protocol
			state.LastProbeAt, state.LastAppliedProbeAt, state.LastAppliedProbeProtocol = &now, &at, &protocol
		}
		if err := repo.UpsertState(ctx, state); err != nil {
			t.Fatal(err)
		}
	}
	writeProbe(spec.modelName, time.Now())
	writeProbe(second.modelName, time.Now())
	reconcile()
	if !reflect.DeepEqual(read(), protected) || len(platform.sub2APICalls) != 0 {
		t.Fatal("legacy inactive action re-enabled the account")
	}
	if err := repo.UpsertTargetActionState(ctx, TargetActionState{UserID: "u", AdminAccountID: "w", TargetID: "sub2api:w:43", OriginalStatus: "active", LastAppliedStatus: "inactive"}); err != nil {
		t.Fatal(err)
	}
	inv.groups[0].accounts = append(inv.groups[0].accounts, upstream.AdminGroupAccountInfo{ID: "43", Status: "inactive"})
	rows, err := repo.ListTargetActionStates(ctx, "u", "w")
	if err != nil {
		t.Fatal(err)
	}
	service.restoreEmptySub2APIGroups(ctx, rows, cache)
	if len(platform.sub2APICalls) != 1 || platform.sub2APICalls[0].accountID != "43" || platform.sub2APICalls[0].status != "active" {
		t.Fatalf("wrong empty group recovery: %+v", platform.sub2APICalls)
	}
	target.AccountStatus, inv.groups[0].accounts[0].Status = "active", "active"
	reconcile()
	active := read()
	if !active.Conflict || active.AcceptedMainStatus != "active" || !active.UpdatedAt.After(protected.UpdatedAt) {
		t.Fatal("no fresh protection after re-enable")
	}
	writeProbe(spec.modelName, time.Now())
	reconcile()
	if !reflect.DeepEqual(read(), active) {
		t.Fatal("old applied result or newer uncommitted attempt unlocked protection")
	}
	writeProbe(second.modelName, time.Now())
	reconcile()
	if row := read(); row.Conflict || row.AcceptedMainStatus != "" || row.OriginalStatus != "active" || row.LastAppliedStatus != "active" || len(platform.sub2APICalls) != 1 {
		t.Fatalf("new baseline not established: %+v", row)
	}
}

func TestMainStatusOutcomesPostgres(t *testing.T) {
	pool := stageAPostgresPool(t)
	ctx := t.Context()
	repo := NewRepository(pool)
	if err := repo.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		id, source, desired, actual, accepted, last string
		conflict, temporary                         bool
	}{
		{"1", "automatic", "inactive", "inactive", "", "inactive", false, false},
		{"2", "", "active", "active", "", "active", false, false},
		{"3", "manual", "inactive", "inactive", "", "", false, true},
		{"4", "manual", "inactive", "active", "active", "active", false, false},
		{"5", "automatic", "inactive", "active", "", "active", true, false},
	} {
		t.Run(tc.id, func(t *testing.T) {
			id := "sub2api:w:" + tc.id
			_, err := pool.Exec(ctx, `INSERT INTO connection_health_target_action_states(user_id,admin_account_id,target_id,original_status,last_applied_status,pending_status,pending_dispatch_id,pending_owner_id,pending_dispatch_phase,pending_action_kind,pending_source,conflict,updated_at)
				VALUES('u','w',$1,'active',CASE WHEN $2='active' THEN 'inactive' ELSE 'active' END,$2,'old','former','uncertain','status',$3,$4,clock_timestamp()-interval '1 day')`, id, tc.desired, tc.source, tc.conflict)
			if err != nil {
				t.Fatal(err)
			}
			current, err := repo.GetTargetActionState(ctx, "u", "w", id)
			if err != nil || current == nil {
				t.Fatal("fixture", err)
			}
			inv := mainStatusInventory(time.Now(), tc.actual)
			inv.groups[0].accounts[0].ID = tc.id
			platform := &fakePlatformActioner{}
			service := &Service{repo: repo, accounts: fakeAdminAccountResolver{id: "w"}, mySites: confirmTestSessionReader{fakeMySitesReader{session: inv.session}}, platformGroups: &actionConfirmationInventory{}, dispatcher: newRemoteActionDispatcher(nil, nil, platform)}
			if err := service.reconcileMainStatus(ctx, current, inv, RemoteActionHealthGuard{}); err != nil {
				t.Fatal(err)
			}
			got, err := repo.GetTargetActionState(ctx, "u", "w", id)
			if err != nil || len(platform.sub2APICalls) != 0 || targetActionPending(got) || (got == nil) != tc.temporary {
				t.Fatalf("result=%+v writes=%v err=%v", got, platform.sub2APICalls, err)
			}
			if got != nil && (got.AcceptedMainStatus != tc.accepted || got.LastAppliedStatus != tc.last || got.Conflict != (tc.conflict || tc.accepted != "")) {
				t.Fatalf("unexpected baseline %+v", got)
			}
		})
	}
}
