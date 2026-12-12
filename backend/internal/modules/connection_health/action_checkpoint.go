package connection_health

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"time"
)

type RemoteDispatchPhase string

const (
	DispatchPrepared          RemoteDispatchPhase = "prepared"
	DispatchSending           RemoteDispatchPhase = "sending"
	DispatchUncertain         RemoteDispatchPhase = "uncertain"
	DispatchNotSent           RemoteDispatchPhase = "not_sent"
	DispatchConfirmedApplied  RemoteDispatchPhase = "confirmed_applied"
	DispatchConfirmedRejected RemoteDispatchPhase = "confirmed_rejected"
)

const (
	ActionKindPriority               = "priority"
	ActionKindTarget                 = "target"
	TargetMutationStatus             = "status"
	TargetMutationSchedulable        = "schedulable"
	TargetMutationDelete             = "delete"
	ActionSourceManual               = "manual"
	ActionSourceManualDelete         = "manual_delete"
	ActionSourceCompensateDelete     = "compensate_delete"
	RemoteActionAwaitingConfirmation = "remote_action_awaiting_confirmation"
	RemoteActionTargetNotVisible     = "remote_action_target_not_visible"
)

var ErrRemoteActionPending = errors.New("remote action requires confirmation")
var ErrRemoteActionLeaseLost = errors.New("remote action lease lost")
var ErrRemoteActionEvidenceChanged = errors.New("remote action evidence changed")

type RemoteActionScope struct {
	UserID         string
	AdminAccountID string
	TargetID       string
}

type RemoteActionClaim struct {
	RemoteActionScope
	Kind                       string
	DispatchID                 string
	OwnerID                    string
	LeaseKey                   string
	MutationLeaseKey           string
	MutationOwnerID            string
	WorkspaceLeaseKey          string
	WorkspaceOwnerID           string
	ReleasePriorityOnConfirm   bool
	ClearPriorityConflict      bool
	ResetUnwrittenPriority     bool
	ExpectedPriorityCheckpoint *PrioritySyncState
	Priority                   *PrioritySyncState
	Target                     *TargetActionState
	Guard                      RemoteActionHealthGuard
}

// Only health-driven decisions need protocol evidence. Exiting management and
// the empty-group safeguard retain their independent, existing conditions.
type RemoteActionHealthGuard struct {
	ConfigGeneration           *int64
	Required                   bool
	Memberships                []TestConfigurationSource
	InventoryComplete          bool
	Configuration              EffectiveTestConfiguration
	Models                     []string
	ExpectedStates             []ConnectionHealthState
	ExpectedPriorityGeneration *string
}

type RemoteActionCheckpoints struct {
	Priority *PrioritySyncState
	Target   *TargetActionState
	// This describes only the current reconciliation transaction, never a
	// persisted checkpoint. Its caller must also verify the commit succeeded.
	reconciledWithoutRemoteEffect bool
}

type RemoteActionObservation struct {
	RemoteActionScope
	InventoryComplete bool
	Visible           bool
	SnapshotStartedAt time.Time
	Priority          *int
	Status            string
	Weight            *int
	Schedulable       *bool
}

type actionCheckpointRepository interface {
	ClaimRemoteAction(context.Context, RemoteActionClaim) (bool, error)
	PermitRemoteAction(context.Context, RemoteActionClaim) (bool, error)
	RecordRemoteActionReceipt(context.Context, RemoteActionClaim, RemoteDispatchPhase) error
	ReconcileRemoteAction(context.Context, RemoteActionObservation) (RemoteActionCheckpoints, error)
	ClearDeletedAccountCheckpoint(context.Context, RemoteActionScope, time.Time, time.Time) (bool, error)
}

func sameRemoteHealthDecisionState(current, expected ConnectionHealthState) bool {
	return current.State == expected.State && current.CurrentWeight == expected.CurrentWeight &&
		current.ConsecutiveFailures == expected.ConsecutiveFailures && current.ConsecutiveSuccesses == expected.ConsecutiveSuccesses &&
		current.HealthEvidenceStatus == expected.HealthEvidenceStatus && reflect.DeepEqual(current.HealthEvidenceProtocol, expected.HealthEvidenceProtocol) &&
		reflect.DeepEqual(current.LastSuccessProtocol, expected.LastSuccessProtocol) && reflect.DeepEqual(current.LastSuccessLatencyMs, expected.LastSuccessLatencyMs)
}

func priorityActionPending(state *PrioritySyncState) bool {
	return state != nil && (state.PendingPriority != nil || state.PendingDispatchID != "")
}

func targetActionPending(state *TargetActionState) bool {
	return state != nil && (state.PendingStatus != "" || state.PendingWeight != nil || state.PendingSchedulable != nil || state.PendingActionKind == TargetMutationDelete || state.PendingDispatchID != "")
}

func (pair RemoteActionCheckpoints) pendingCount() int {
	count := 0
	if priorityActionPending(pair.Priority) {
		count++
	}
	if targetActionPending(pair.Target) {
		count++
	}
	return count
}

func (pair RemoteActionCheckpoints) dispatch(kind string) (string, string, RemoteDispatchPhase, bool) {
	if kind == ActionKindPriority && priorityActionPending(pair.Priority) {
		return pair.Priority.PendingDispatchID, pair.Priority.PendingOwnerID, pair.Priority.PendingDispatchPhase, true
	}
	if kind == ActionKindTarget && targetActionPending(pair.Target) {
		return pair.Target.PendingDispatchID, pair.Target.PendingOwnerID, pair.Target.PendingDispatchPhase, true
	}
	return "", "", "", false
}

func claimRemoteAction(pair *RemoteActionCheckpoints, claim RemoteActionClaim) (bool, error) {
	if claim.DispatchID == "" || claim.OwnerID == "" || claim.LeaseKey == "" {
		return false, ErrRemoteActionLeaseLost
	}
	if pair.pendingCount() != 0 {
		id, owner, phase, pending := pair.dispatch(claim.Kind)
		if pair.pendingCount() == 1 && pending && id == claim.DispatchID && owner == claim.OwnerID && phase == DispatchPrepared && actionClaimIntentionMatches(*pair, claim) {
			return true, nil
		}
		return false, ErrRemoteActionPending
	}
	switch claim.Kind {
	case ActionKindPriority:
		if claim.Priority == nil || claim.Priority.PendingPriority == nil {
			return false, errors.New("missing priority intention")
		}
		state := *claim.Priority
		if state.UserID != claim.UserID || state.AdminAccountID != claim.AdminAccountID || state.TargetID != claim.TargetID {
			return false, ErrRemoteActionEvidenceChanged
		}
		if claim.ExpectedPriorityCheckpoint != nil && !reflect.DeepEqual(pair.Priority, claim.ExpectedPriorityCheckpoint) {
			return false, ErrRemoteActionEvidenceChanged
		}
		if pair.Priority != nil {
			old := pair.Priority
			reset := claim.ResetUnwrittenPriority && isUnwrittenHealthPriority(old)
			if (old.Conflict && !claim.ClearPriorityConflict) || (!reset && (old.LastAppliedPriority != state.LastAppliedPriority || old.OriginalPriority != state.OriginalPriority)) {
				return false, ErrRemoteActionEvidenceChanged
			}
			if reset && (claim.ExpectedPriorityCheckpoint == nil || claim.Guard.ConfigGeneration == nil || !isSub2APIActionTarget(claim.TargetID)) {
				return false, ErrRemoteActionEvidenceChanged
			}
		}
		if claim.ClearPriorityConflict {
			state.Conflict, state.LastConflictPriority = false, nil
		}
		state.PendingDispatchID, state.PendingOwnerID, state.PendingDispatchPhase = claim.DispatchID, claim.OwnerID, DispatchPrepared
		pair.Priority = &state
	case ActionKindTarget:
		if claim.Target == nil || !targetActionPending(claim.Target) {
			return false, errors.New("missing target intention")
		}
		state := *claim.Target
		if state.UserID != claim.UserID || state.AdminAccountID != claim.AdminAccountID || state.TargetID != claim.TargetID {
			return false, ErrRemoteActionEvidenceChanged
		}
		// An explicit manual command can supersede this protection only after
		// success. Its pending row must carry the exact protected baseline.
		if state.AcceptedMainStatus != "" || (pair.Target != nil && pair.Target.AcceptedMainStatus != "") {
			if !manualTargetAction(&state) || pair.Target == nil || pair.Target.AcceptedMainStatus != state.AcceptedMainStatus ||
				!pair.Target.UpdatedAt.Equal(state.UpdatedAt) || !state.Conflict || !state.PendingHadAutomaticBaseline {
				return false, ErrRemoteActionEvidenceChanged
			}
		}
		if pair.Target != nil && !manualTargetAction(&state) && (pair.Target.Conflict || pair.Target.LastAppliedStatus != state.LastAppliedStatus || pair.Target.OriginalStatus != state.OriginalStatus) {
			return false, ErrRemoteActionEvidenceChanged
		}
		state.PendingDispatchID, state.PendingOwnerID, state.PendingDispatchPhase = claim.DispatchID, claim.OwnerID, DispatchPrepared
		pair.Target = &state
	default:
		return false, errors.New("unknown remote action")
	}
	return true, nil
}

func permitRemoteAction(pair *RemoteActionCheckpoints, claim RemoteActionClaim) bool {
	id, owner, phase, pending := pair.dispatch(claim.Kind)
	if pair.pendingCount() != 1 || !pending || id != claim.DispatchID || owner != claim.OwnerID || phase != DispatchPrepared || !actionClaimIntentionMatches(*pair, claim) {
		return false
	}
	if claim.Kind == ActionKindPriority {
		pair.Priority.PendingDispatchPhase = DispatchSending
	} else {
		pair.Target.PendingDispatchPhase = DispatchSending
	}
	return true
}

func actionClaimIntentionMatches(pair RemoteActionCheckpoints, claim RemoteActionClaim) bool {
	if claim.Kind == ActionKindPriority {
		return pair.Priority != nil && claim.Priority != nil && pair.Priority.UserID == claim.UserID && pair.Priority.AdminAccountID == claim.AdminAccountID && pair.Priority.TargetID == claim.TargetID && equalIntPointers(pair.Priority.PendingPriority, claim.Priority.PendingPriority)
	}
	if claim.Kind == ActionKindTarget {
		return pair.Target != nil && claim.Target != nil && pair.Target.UserID == claim.UserID && pair.Target.AdminAccountID == claim.AdminAccountID && pair.Target.TargetID == claim.TargetID && pair.Target.PendingStatus == claim.Target.PendingStatus && equalIntPointers(pair.Target.PendingWeight, claim.Target.PendingWeight) && pair.Target.PendingActionKind == claim.Target.PendingActionKind && reflect.DeepEqual(pair.Target.PendingSchedulable, claim.Target.PendingSchedulable) && pair.Target.PendingSource == claim.Target.PendingSource && slices.Equal(pair.Target.PendingGroupIDs, claim.Target.PendingGroupIDs) && pair.Target.PendingHadAutomaticBaseline == claim.Target.PendingHadAutomaticBaseline
	}
	return false
}

func terminalDispatchPhase(phase RemoteDispatchPhase) bool {
	return phase == DispatchNotSent || phase == DispatchConfirmedApplied || phase == DispatchConfirmedRejected
}

func receiptRemoteAction(pair *RemoteActionCheckpoints, claim RemoteActionClaim, phase RemoteDispatchPhase, now time.Time) bool {
	id, owner, current, pending := pair.dispatch(claim.Kind)
	if !pending || id == "" || id != claim.DispatchID || owner != claim.OwnerID {
		return false
	}
	if phase != DispatchUncertain && !terminalDispatchPhase(phase) {
		return false
	}
	if terminalDispatchPhase(current) {
		return current == phase
	}
	if claim.Kind == ActionKindPriority {
		pair.Priority.PendingDispatchPhase = phase
		pair.Priority.UpdatedAt = now
	} else {
		pair.Target.PendingDispatchPhase = phase
		pair.Target.UpdatedAt = now
	}
	return true
}

func clearPriorityDispatch(state *PrioritySyncState) {
	state.PendingPriority = nil
	state.PendingDispatchID = ""
	state.PendingOwnerID = ""
	state.PendingDispatchPhase = ""
}

func clearTargetDispatch(state *TargetActionState) {
	state.PendingStatus = ""
	state.PendingWeight = nil
	state.PendingDispatchID = ""
	state.PendingOwnerID = ""
	state.PendingDispatchPhase = ""
	state.PendingActionKind = ""
	state.PendingSchedulable = nil
	state.PendingSource = ""
	state.PendingGroupIDs = nil
	state.PendingHadAutomaticBaseline = false
}

func validatePriorityCheckpointUpdate(pair RemoteActionCheckpoints, state PrioritySyncState) error {
	if !isSub2APIActionTarget(state.TargetID) {
		return nil
	}
	if priorityActionPending(&state) && !priorityActionPending(pair.Priority) {
		return ErrRemoteActionPending
	}
	if priorityActionPending(pair.Priority) {
		old := pair.Priority
		if state.PendingDispatchID != old.PendingDispatchID || state.PendingOwnerID != old.PendingOwnerID || state.PendingDispatchPhase != old.PendingDispatchPhase || !equalIntPointers(state.PendingPriority, old.PendingPriority) || state.LastAppliedPriority != old.LastAppliedPriority || state.OriginalPriority != old.OriginalPriority {
			return ErrRemoteActionPending
		}
	}
	return nil
}

func validateTargetCheckpointUpdate(pair RemoteActionCheckpoints, state TargetActionState) error {
	if !isSub2APIActionTarget(state.TargetID) {
		return nil
	}
	if state.AcceptedMainStatus != "" || (pair.Target != nil && pair.Target.AcceptedMainStatus != "") {
		return ErrRemoteActionEvidenceChanged
	}
	if targetActionPending(&state) && !targetActionPending(pair.Target) {
		return ErrRemoteActionPending
	}
	if targetActionPending(pair.Target) {
		old := pair.Target
		if state.PendingDispatchID != old.PendingDispatchID || state.PendingOwnerID != old.PendingOwnerID || state.PendingDispatchPhase != old.PendingDispatchPhase || state.PendingStatus != old.PendingStatus || !equalIntPointers(state.PendingWeight, old.PendingWeight) || state.LastAppliedStatus != old.LastAppliedStatus || !equalIntPointers(state.LastAppliedWeight, old.LastAppliedWeight) || state.OriginalStatus != old.OriginalStatus || !equalIntPointers(state.OriginalWeight, old.OriginalWeight) || state.PendingActionKind != old.PendingActionKind || state.PendingSource != old.PendingSource || !reflect.DeepEqual(state.PendingSchedulable, old.PendingSchedulable) || !slices.Equal(state.PendingGroupIDs, old.PendingGroupIDs) || state.PendingHadAutomaticBaseline != old.PendingHadAutomaticBaseline {
			return ErrRemoteActionPending
		}
	}
	return nil
}

func manualTargetAction(state *TargetActionState) bool {
	return state != nil && (state.PendingSource == ActionSourceManual || state.PendingSource == ActionSourceManualDelete || state.PendingSource == ActionSourceCompensateDelete)
}

func finishManualTargetAction(pair *RemoteActionCheckpoints, applied bool) {
	state := pair.Target
	if state.AcceptedMainStatus != "" && applied && state.PendingActionKind == TargetMutationStatus {
		state.AcceptedMainStatus = normalizedRemoteActionStatus(state.PendingStatus)
		if state.AcceptedMainStatus == "active" {
			resetMainStatusBaseline(state)
		}
	}
	if !state.PendingHadAutomaticBaseline && !state.Conflict {
		pair.Target = nil
		return
	}
	if applied && state.PendingActionKind == TargetMutationStatus && normalizeTargetStatus("sub2api", state.PendingStatus) == "inactive" {
		state.Conflict = true
	}
	clearTargetDispatch(state)
}

// A confirmed receipt is not reconciliation. Its subsequent complete visible
// snapshot must match the expected or original value before the claim releases.
func reconcileRemoteAction(pair *RemoteActionCheckpoints, observation RemoteActionObservation, ownerValid func(string) bool) bool {
	pair.reconciledWithoutRemoteEffect = false
	if pair.pendingCount() != 1 {
		return false
	}
	// A no-send or pre-write rejection carries direct proof of no side effect.
	// It must release even when no inventory can be read.
	if state := pair.Target; targetActionPending(state) {
		if state.PendingDispatchPhase == DispatchNotSent || state.PendingDispatchPhase == DispatchConfirmedRejected || (state.PendingDispatchPhase == DispatchPrepared && !ownerValid(state.PendingOwnerID)) {
			pair.reconciledWithoutRemoteEffect = true
			if manualTargetAction(state) {
				finishManualTargetAction(pair, false)
			} else {
				clearTargetDispatch(state)
			}
			return true
		}
		if state.PendingActionKind == TargetMutationDelete {
			if state.PendingDispatchPhase != DispatchConfirmedApplied || !observation.InventoryComplete || observation.Visible || !observation.SnapshotStartedAt.After(state.UpdatedAt) {
				return false
			}
			pair.Target = nil
			pair.Priority = nil
			return true
		}
		// A mismatching or unknown status belongs to the scheduled, guarded
		// check. Do not turn it into a permanent conflict or move UpdatedAt.
		if state.PendingActionKind == TargetMutationStatus && state.PendingDispatchPhase == DispatchConfirmedApplied {
			observation.Status = groupedMainStatus(observation.Status)
			if remoteActionConfirmationPhase(state.PendingStatus, observation.Status) != DispatchConfirmedApplied {
				return false
			}
		}
		if manualTargetAction(state) {
			if state.PendingDispatchPhase != DispatchConfirmedApplied || !observation.InventoryComplete || !observation.Visible || !observation.SnapshotStartedAt.After(state.UpdatedAt) {
				return false
			}
			matches := false
			if state.PendingActionKind == TargetMutationSchedulable {
				matches = observation.Schedulable != nil && state.PendingSchedulable != nil && *observation.Schedulable == *state.PendingSchedulable
			} else {
				matches = observation.Status != "" && normalizeTargetStatus("sub2api", observation.Status) == normalizeTargetStatus("sub2api", state.PendingStatus)
			}
			if !matches {
				return false
			}
			finishManualTargetAction(pair, true)
			return true
		}
	}
	if state := pair.Priority; priorityActionPending(state) && (state.PendingDispatchPhase == DispatchNotSent || state.PendingDispatchPhase == DispatchConfirmedRejected || (state.PendingDispatchPhase == DispatchPrepared && !ownerValid(state.PendingOwnerID))) {
		pair.reconciledWithoutRemoteEffect = true
		if isUnwrittenHealthPriority(state) {
			pair.Priority = nil
			return true
		}
		clearPriorityDispatch(state)
		return true
	}
	if !observation.InventoryComplete || !observation.Visible {
		return false
	}
	if state := pair.Priority; priorityActionPending(state) {
		if state.PendingDispatchID == "" || state.PendingOwnerID == "" {
			return false
		}
		if state.PendingDispatchPhase == DispatchPrepared && !ownerValid(state.PendingOwnerID) {
			clearPriorityDispatch(state)
			return true
		}
		if !terminalDispatchPhase(state.PendingDispatchPhase) || !observation.SnapshotStartedAt.After(state.UpdatedAt) || observation.Priority == nil {
			return false
		}
		expected := state.LastAppliedPriority
		if state.PendingDispatchPhase == DispatchConfirmedApplied && state.PendingPriority != nil {
			expected = *state.PendingPriority
		}
		if *observation.Priority != expected {
			state.Conflict = true
			state.LastConflictPriority = cloneIntPointer(observation.Priority)
			return false
		}
		state.LastAppliedPriority = expected
		if state.PendingDispatchPhase == DispatchConfirmedApplied && strings.HasPrefix(state.PendingDispatchID, "priority-release:") {
			pair.Priority = nil
			return true
		}
		clearPriorityDispatch(state)
		return true
	}
	if state := pair.Target; targetActionPending(state) {
		if state.PendingDispatchID == "" || state.PendingOwnerID == "" {
			return false
		}
		if state.PendingDispatchPhase == DispatchPrepared && !ownerValid(state.PendingOwnerID) {
			clearTargetDispatch(state)
			return true
		}
		if !terminalDispatchPhase(state.PendingDispatchPhase) || !observation.SnapshotStartedAt.After(state.UpdatedAt) || observation.Status == "" {
			return false
		}
		expected := state.LastAppliedStatus
		if state.PendingDispatchPhase == DispatchConfirmedApplied {
			expected = state.PendingStatus
		}
		if normalizeTargetStatus("sub2api", observation.Status) != normalizeTargetStatus("sub2api", expected) {
			state.Conflict = true
			return false
		}
		state.LastAppliedStatus = expected
		if state.PendingDispatchPhase == DispatchConfirmedApplied {
			state.LastAppliedWeight = cloneIntPointer(state.PendingWeight)
		}
		clearTargetDispatch(state)
		return true
	}
	return false
}

func isUnwrittenHealthPriority(state *PrioritySyncState) bool {
	return state != nil && isSub2APIActionTarget(state.TargetID) && state.OriginalPriority > 0 && state.LastAppliedPriority == 0
}
