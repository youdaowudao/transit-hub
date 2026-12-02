package connection_health

import (
	"context"

	"transithub/backend/internal/modules/my_sites"
	"transithub/backend/internal/modules/upstream"
)

// The optional reader uses the original per-group page requests. The ordinary
// GET and all decision/scheduler readers remain on the original interface.
type adminGroupObservationReader interface {
	ListAdminGroupAccountsContextWithGroupObservation(context.Context, upstream.Session, upstream.AdminGroupInfo) ([]upstream.AdminGroupAccountInfo, map[string]upstream.Sub2APIAccountGroupObservation, error)
}

type newAPIGroupRegistrationNotifier interface {
	NotifyNewAPIGroupRegistration(context.Context, string, string, upstream.Session, []my_sites.RealConnection, map[string]upstream.Sub2APIAccountGroupObservation, func(upstream.NewAPIGroupRegistrationSummary)) *upstream.NewAPIGroupRegistrationSummary
}

// Retains the session already used by health aggregation, never fetching it
// again for metadata registration. This object is local to a successful run.
type newAPIGroupRefreshInventory struct {
	session      upstream.Session
	observations map[string]upstream.Sub2APIAccountGroupObservation
	ready        bool
}

type newAPIGroupInventoryAccumulator struct {
	byAccount map[string]upstream.Sub2APIAccountGroupObservation
	conflicts map[string]bool
	complete  bool
}

func newAPIGroupInventory() *newAPIGroupInventoryAccumulator {
	return &newAPIGroupInventoryAccumulator{
		byAccount: make(map[string]upstream.Sub2APIAccountGroupObservation),
		conflicts: make(map[string]bool),
		complete:  true,
	}
}

func (a *newAPIGroupInventoryAccumulator) add(accounts []upstream.AdminGroupAccountInfo, observations map[string]upstream.Sub2APIAccountGroupObservation) {
	if observations == nil {
		a.complete = false
		return
	}
	for _, account := range accounts {
		id := account.ID
		current, present := observations[id]
		previous, observed := a.byAccount[id]
		if a.conflicts[id] || !present || (observed && previous != current) {
			// A single ineligible/malformed or conflicting observation of an
			// account disqualifies that account for the entire refresh run.
			a.conflicts[id] = true
			delete(a.byAccount, id)
		} else {
			a.byAccount[id] = current
		}
	}
}

func (a *newAPIGroupInventoryAccumulator) observations() map[string]upstream.Sub2APIAccountGroupObservation {
	if !a.complete {
		return nil
	}
	return a.byAccount
}
