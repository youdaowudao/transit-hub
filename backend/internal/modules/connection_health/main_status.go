package connection_health

import (
	"context"
	"reflect"
	"strings"
	"time"

	"transithub/backend/internal/modules/upstream"

	"github.com/jackc/pgx/v5"
)

const uncertainStatusWait = 20 * time.Minute

func mainStatusClaim(ctx context.Context, state *TargetActionState) RemoteActionClaim {
	target, mutation := actionLeaseFromContext(ctx), mutationLeaseFromContext(ctx)
	claim := RemoteActionClaim{
		RemoteActionScope: RemoteActionScope{state.UserID, state.AdminAccountID, state.TargetID},
		Kind:              ActionKindTarget, DispatchID: state.PendingDispatchID, Target: state,
		LeaseKey: target.Key, OwnerID: target.OwnerID,
		MutationLeaseKey: mutation.Key, MutationOwnerID: mutation.OwnerID,
	}
	if workspace := workspacePriorityLeaseFromContext(ctx); workspace != nil {
		claim.WorkspaceLeaseKey, claim.WorkspaceOwnerID = workspace.Key, workspace.OwnerID
	}
	return claim
}

func mainStatusDue(state *TargetActionState, started time.Time) bool {
	if state.UpdatedAt.IsZero() || !started.After(state.UpdatedAt) {
		return false
	}
	if !targetActionPending(state) {
		return state.AcceptedMainStatus != "" && state.Conflict
	}
	if state.PendingActionKind != TargetMutationStatus || state.PendingDispatchID == "" || state.PendingOwnerID == "" ||
		(state.PendingSource != "" && state.PendingSource != "automatic" && state.PendingSource != ActionSourceManual) {
		return false
	}
	return state.PendingDispatchPhase == DispatchConfirmedApplied ||
		(state.PendingDispatchPhase == DispatchUncertain && !started.Before(state.UpdatedAt.Add(uncertainStatusWait)))
}

// Group inventory converts numeric fields to integers before this point, so
// "0" and "1" cannot distinguish exact values from truncated fractions. The
// manual status reader preserves numbers and normalizes them before use.
func groupedMainStatus(status string) string {
	if status == "0" || status == "1" {
		return ""
	}
	return normalizedRemoteActionStatus(status)
}

// Use the original group membership rows, including repeated appearances of
// the same account. A projection containing only one group is insufficient.
func mainStatusObservation(state *TargetActionState, inventory *adminWorkspaceInventory) (RemoteActionObservation, bool) {
	var observation RemoteActionObservation
	id, ok := scopedActionAccountID(state.TargetID, state.AdminAccountID)
	if !ok || state.TargetID != buildTargetID(string(upstream.PlatformSub2API), state.AdminAccountID, id) ||
		inventory == nil || inventory.session.Platform != upstream.PlatformSub2API || !inventory.session.IsAuthenticated() ||
		!adminInventoryComplete(*inventory) || !mainStatusDue(state, inventory.snapshotStartedAt) {
		return observation, false
	}
	for _, group := range inventory.groups {
		for _, account := range group.accounts {
			if strings.TrimSpace(account.ID) != id {
				continue
			}
			status := groupedMainStatus(account.Status)
			if status == "" || (observation.Visible && observation.Status != status) {
				return RemoteActionObservation{}, false
			}
			observation.Visible, observation.Status = true, status
		}
	}
	observation.RemoteActionScope = RemoteActionScope{state.UserID, state.AdminAccountID, state.TargetID}
	observation.InventoryComplete, observation.SnapshotStartedAt = true, inventory.snapshotStartedAt
	return observation, observation.Visible
}

func probeAfterMainStatus(state ConnectionHealthState, since time.Time) bool {
	at := state.LastAppliedProbeAt
	if state.HealthEvidenceProtocol == nil && (state.HealthEvidenceStatus == HealthEvidenceLegacy || state.HealthEvidenceStatus == "") {
		at = state.LastProbeAt
	}
	return at != nil && at.After(since)
}

func resetMainStatusBaseline(state *TargetActionState) {
	state.OriginalStatus, state.LastAppliedStatus = "active", "active"
	state.OriginalWeight, state.LastAppliedWeight = nil, nil
	state.AcceptedMainStatus, state.Conflict = "", false
}

// Called with a scheduler snapshot, or from a probe with its target lease
// already held. Neither path waits for a busy sender or performs upstream IO.
func (s *Service) reconcileMainStatus(ctx context.Context, state *TargetActionState, inventory *adminWorkspaceInventory, guard RemoteActionHealthGuard) error {
	observation, valid := mainStatusObservation(state, inventory)
	if !valid || (!targetActionPending(state) && observation.Status == state.AcceptedMainStatus && (observation.Status != "active" || !guard.Required)) {
		return nil
	}
	repo, ok := s.repo.(interface {
		resolveMainStatus(context.Context, RemoteActionClaim, RemoteActionObservation, bool) (RemoteActionCheckpoints, error)
	})
	sessions, canRead := s.mySites.(remoteActionStoredSessionReader)
	if !ok || !canRead {
		return nil
	}
	if handle := actionLeaseFromContext(ctx); handle == nil || handle.Key != "connection-health:target:"+state.TargetID {
		leased, release, acquired, err := s.acquireActionTargetLease(ctx, state.TargetID, false)
		if err != nil || !acquired {
			return err
		}
		defer release()
		ctx = leased
	}
	ctx, release, err := s.acquireActionMutationLeaseMode(ctx, state.UserID, state.AdminAccountID, false)
	if err != nil {
		return err
	}
	defer release()
	// Scheduler snapshots belong to the recorded workspace, independently
	// of the workspace currently selected in the browser.
	workspace := state.AdminAccountID
	session, available, err := sessions.StoredSession(ctx, state.UserID, workspace)
	if err != nil || !available || !session.IsAuthenticated() || session.Platform != upstream.PlatformSub2API ||
		!reflect.DeepEqual(session, inventory.session) {
		return err
	}
	claim := mainStatusClaim(ctx, state)
	claim.Guard = guard
	floor := s.sub2APIFloorGuardFor(state.UserID, workspace)
	version, reserved := floor.reservationVersion(state.TargetID)
	pair, err := repo.resolveMainStatus(ctx, claim, observation, true)
	if err == nil && reserved && pair.reconciledWithoutRemoteEffect && pair.pendingCount() == 0 {
		floor.releaseUnchangedReservation(state.TargetID, version)
	}
	return err
}

// The manual endpoint may confirm an uncertain status immediately. Only the
// scheduler can accept a changed confirmed value or advance a protected row.
func (r *Repository) resolveMainStatus(ctx context.Context, claim RemoteActionClaim, observation RemoteActionObservation, scheduled bool) (RemoteActionCheckpoints, error) {
	scope := claim.RemoteActionScope
	return r.actionCheckpointTransaction(ctx, scope, &claim, true, func(tx pgx.Tx, pair *RemoteActionCheckpoints, _ time.Time) error {
		state := pair.Target
		accountID, valid := scopedActionAccountID(scope.TargetID, scope.AdminAccountID)
		if !valid || scope.TargetID != buildTargetID(string(upstream.PlatformSub2API), scope.AdminAccountID, accountID) ||
			state == nil || !reflect.DeepEqual(state, claim.Target) || state.PendingDispatchID != claim.DispatchID ||
			!observation.SnapshotStartedAt.After(state.UpdatedAt) || claim.MutationLeaseKey == "" {
			return actionConfirmChanged
		}
		if scheduled {
			if !mainStatusDue(state, observation.SnapshotStartedAt) {
				return actionConfirmChanged
			}
		} else if state.PendingDispatchID == "" || state.PendingActionKind != TargetMutationStatus || state.PendingDispatchPhase != DispatchUncertain {
			return actionConfirmChanged
		}
		if observation.RemoteActionScope != scope || !observation.InventoryComplete || !observation.Visible || normalizedRemoteActionStatus(observation.Status) == "" {
			return actionConfirmReconcileFailed
		}
		aliases, err := lockActionCheckpointAliases(ctx, tx, scope)
		if err != nil {
			return err
		}
		pending := 0
		for _, alias := range aliases {
			pending += alias.pendingCount()
		}
		if !targetActionPending(state) {
			if pending != 0 {
				return actionConfirmMultiple
			}
			if observation.Status != state.AcceptedMainStatus {
				state.AcceptedMainStatus = observation.Status
				return nil
			}
			if observation.Status != "active" || !claim.Guard.Required {
				return actionConfirmChanged
			}
			if err := validateRemoteActionHealthTx(ctx, tx, claim); err != nil {
				return err
			}
			resetMainStatusBaseline(state)
			return nil
		}
		if pending != 1 {
			return actionConfirmMultiple
		}
		running, err := remoteActionOwnerRunning(ctx, tx, state.PendingOwnerID)
		if err != nil {
			return err
		}
		if running {
			return actionConfirmOriginalRunning
		}
		switch remoteActionConfirmationPhase(state.PendingStatus, observation.Status) {
		case DispatchConfirmedRejected:
			// This proves the current value, not who wrote it. Preserve any
			// older conflict without making it eligible for automatic release.
			if !state.Conflict || state.AcceptedMainStatus != "" {
				state.AcceptedMainStatus = observation.Status
			}
			state.Conflict = true
			clearTargetDispatch(state)
			pair.reconciledWithoutRemoteEffect = true
		case DispatchConfirmedApplied:
			state.PendingDispatchPhase = DispatchConfirmedApplied
			if !reconcileRemoteAction(pair, observation, func(string) bool { return false }) || pair.pendingCount() != 0 {
				return actionConfirmReconcileFailed
			}
		default:
			return actionConfirmReconcileFailed
		}
		return nil
	})
}
