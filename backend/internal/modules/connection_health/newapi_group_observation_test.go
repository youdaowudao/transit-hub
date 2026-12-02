package connection_health

import (
	"context"
	"errors"
	"strings"
	"testing"

	"transithub/backend/internal/modules/my_sites"
	"transithub/backend/internal/modules/upstream"
)

func TestNewAPIGroupSnapshotReadEvidenceAndAttemptLifecycle(t *testing.T) {
	service, entry, _, now := rateNoticePeekFixture()
	entry.site.groups = nil // Price directory is intentionally unavailable.
	entry.keyIDs, entry.bindingSignature = []string{"11", "22"}, "11\x0022"
	entry.keys = nil
	entry.inFlight = true
	session := upstream.Session{Platform: upstream.PlatformNewAPI}
	service.sites = snapshotSiteLookup{sites: map[string]*upstream.Site{
		"site": {Platform: upstream.PlatformNewAPI, Session: &session},
	}}
	raw, automatic := " VIP ", "auto"
	reader := &snapshotMetadataReader{listItems: map[string][]upstream.Sub2APIKeyItem{
		"site": {{ID: "11", GroupID: raw, GroupName: raw, NewAPIGroup: &raw, NewAPIGroupSource: "actual-selective-reader"},
			{ID: "22", GroupID: automatic, GroupName: automatic, NewAPIGroup: &automatic, NewAPIGroupSource: "actual-selective-reader"}},
	}}
	read := func() {
		captured := *entry
		started := false
		keys, failures, siteMetadata, capability, err := service.fetchMultiplierSnapshot(context.Background(), reader, &captured, &started)
		if err != nil || !started {
			t.Fatal("original selective read did not complete")
		}
		captured.capability = capability
		service.finishMultiplierSnapshot(entry, &captured, keys, failures, siteMetadata, nil)
	}
	read()
	peek := func(key, account string) (my_sites.NewAPIGroupObservation, bool) {
		return service.PeekNewAPIGroupObservation("user", "workspace", "site", key, account)
	}
	o, ok := peek("11", "101")
	if !ok || o.Group != raw || o.Source != "actual-selective-reader" || o.SendBlocked {
		t.Fatalf("strict read evidence did not survive original snapshot: %+v", o)
	}
	if direct, list := reader.callCounts("site"); direct != 0 || list != 1 {
		t.Fatalf("new observation introduced a second Key read: direct=%d list=%d", direct, list)
	}
	if multiplier := service.resolveMultiplierSnapshotLocked(my_sites.RealConnection{UpstreamSiteID: "site", UpstreamKeyID: "11"}, "user", "workspace", false); multiplier.reason != MultiplierReasonGroupsUnavailable {
		t.Fatal("metadata evidence must not invent a multiplier for a missing directory")
	}
	if _, valid := service.PeekNewAPIGroupObservation("other", "workspace", "site", "11", "101"); valid {
		t.Fatal("cross-workspace observation exposed")
	}
	if service.RecheckObservation(o, []string{"11"}, "101", 1) {
		t.Fatal("partial key signature was sufficient to authorize write")
	}
	if !service.RecheckObservation(o, entry.keyIDs, "101", 1) {
		t.Fatal("complete unchanged key signature rejected")
	}
	service.MarkObservationAttempted(o, "101")
	if again, ok := peek("11", "101"); !ok || !again.SendBlocked || !strings.Contains(again.UnavailableReason, "已尝试") || strings.Contains(again.UnavailableReason, "上次分组登记未确认") {
		t.Fatal("attempted read evidence should be known for equality but blocked for writes")
	}
	if other, ok := peek("22", "102"); !ok || !other.SendBlocked || service.RecheckObservation(other, entry.keyIDs, "102", 99) {
		t.Fatal("new account exceeded first complete recheck's attempt cap")
	}
	// A successful next read resets the marker even if time and generation
	// are unchanged. An old completion must not mark this new observation.
	read()
	service.MarkObservationAttempted(o, "101")
	fresh, ok := peek("11", "101")
	if !ok || fresh.SendBlocked || fresh.ReadIdentity == o.ReadIdentity || service.RecheckObservation(o, entry.keyIDs, "101", 1) {
		t.Fatal("new successful read was not isolated from older attempts")
	}
	entry.fetchedAt, entry.expiresAt = now.Add(-multiplierSnapshotTTL), now
	if _, ok := peek("11", "101"); ok {
		t.Fatal("expired evidence can still register a group")
	}
	read()
	captured := *entry
	service.finishMultiplierSnapshot(entry, &captured, nil, nil, multiplierSiteMetadata{}, errors.New("fixture read failed"))
	if _, ok := peek("11", "101"); ok || entry.groupRead != nil {
		t.Fatal("failed refresh retained old notification evidence")
	}
}

func TestNewAPIGroupRefreshInventoryMergesOnlyCompleteConsistentObservations(t *testing.T) {
	a := newAPIGroupInventory()
	first := upstream.Sub2APIAccountGroupObservation{AccountID: "1", Group: "a", GroupPresent: true, Platform: "openai"}
	second := upstream.Sub2APIAccountGroupObservation{AccountID: "2", Group: "b", GroupPresent: true, Platform: "openai"}
	a.add([]upstream.AdminGroupAccountInfo{{ID: "1"}, {ID: "2"}}, map[string]upstream.Sub2APIAccountGroupObservation{"1": first, "2": second})
	a.add([]upstream.AdminGroupAccountInfo{{ID: "1"}}, map[string]upstream.Sub2APIAccountGroupObservation{"1": first})
	if got := a.observations(); len(got) != 2 || got["1"] != first {
		t.Fatal("consistent duplicate account lost its existing observation")
	}
	conflict := first
	conflict.Group = "renamed"
	a.add([]upstream.AdminGroupAccountInfo{{ID: "1"}, {ID: "2"}}, map[string]upstream.Sub2APIAccountGroupObservation{"1": conflict})
	a.add([]upstream.AdminGroupAccountInfo{{ID: "1"}, {ID: "2"}}, map[string]upstream.Sub2APIAccountGroupObservation{"1": first, "2": second})
	if got := a.observations(); len(got) != 0 {
		t.Fatal("conflicting or malformed duplicate account re-entered eligible inventory")
	}
	a.add(nil, nil)
	if a.observations() != nil {
		t.Fatal("incomplete strict inventory must disable all group writes")
	}
}

func TestNewAPIGroupRefreshFailureTerminalKeepsLatestKnownProgress(t *testing.T) {
	run := newUnitRefreshRun(t)
	defer run.cancel()
	run.setRefreshSummary(AdminGroupsRefreshSummary{State: "success", NewAPIGroupRegistration: &upstream.NewAPIGroupRegistrationSummary{Unconfirmed: 2}})
	terminal := run.failureTerminal("service_shutdown")
	// One callback may have completed between selecting shutdown and
	// terminal publication. The most recent independent result wins.
	pending := &upstream.NewAPIGroupRegistrationSummary{Updated: 1, Unconfirmed: 1, Issues: []upstream.NewAPIGroupRegistrationIssue{{AccountID: "102", Detail: "尚未确认", Next: "刷新后核对"}}}
	run.setRefreshSummary(AdminGroupsRefreshSummary{State: "success", NewAPIGroupRegistration: pending})
	if !run.publishTerminal(terminal) {
		t.Fatal("terminal rejected")
	}
	pending.Issues[0].Detail = "mutated outside runtime"
	run.setRefreshSummary(AdminGroupsRefreshSummary{State: "success", NewAPIGroupRegistration: &upstream.NewAPIGroupRegistrationSummary{Updated: 2}})
	out := run.latest()
	got := out.Terminal.Refresh.NewAPIGroupRegistration
	if out.Terminal.Status != "failed" || got == nil || got.Updated != 1 || got.Unconfirmed != 1 || got.Issues[0].Detail != "尚未确认" {
		t.Fatal("failure terminal lost progress or was overwritten after publication")
	}
}

type newAPIGroupRefreshReader struct {
	fakePlatformGroupReader
	ordinaryReads, observationReads int
}

func (r *newAPIGroupRefreshReader) ListAdminGroupAccounts(session upstream.Session, group upstream.AdminGroupInfo) ([]upstream.AdminGroupAccountInfo, error) {
	r.ordinaryReads++
	return r.fakePlatformGroupReader.ListAdminGroupAccounts(session, group)
}

func (r *newAPIGroupRefreshReader) ListAdminGroupAccountsContextWithGroupObservation(_ context.Context, session upstream.Session, group upstream.AdminGroupInfo) ([]upstream.AdminGroupAccountInfo, map[string]upstream.Sub2APIAccountGroupObservation, error) {
	r.observationReads++
	accounts, err := r.fakePlatformGroupReader.ListAdminGroupAccounts(session, group)
	if err != nil {
		return nil, nil, err
	}
	result := make(map[string]upstream.Sub2APIAccountGroupObservation)
	for _, account := range accounts {
		result[account.ID] = upstream.Sub2APIAccountGroupObservation{AccountID: account.ID, Platform: "openai", BaseURL: "https://source.invalid", Group: "old", GroupPresent: true}
	}
	return accounts, result, nil
}

type newAPIGroupRefreshSites struct {
	fakeMySitesReader
	t                           *testing.T
	notifications, sessionReads int
}

func (r *newAPIGroupRefreshSites) RequireSession(ctx context.Context, userID, adminAccountID string) (upstream.Session, error) {
	r.sessionReads++
	return r.fakeMySitesReader.RequireSession(ctx, userID, adminAccountID)
}

func (r *newAPIGroupRefreshSites) NotifyNewAPIGroupRegistration(_ context.Context, userID, workspaceID string, session upstream.Session, conns []my_sites.RealConnection, inventory map[string]upstream.Sub2APIAccountGroupObservation, progress func(upstream.NewAPIGroupRegistrationSummary)) *upstream.NewAPIGroupRegistrationSummary {
	r.notifications++
	if userID != "user1" || workspaceID != "ws1" || session != r.session || len(conns) != 1 || len(inventory) != 1 || inventory["101"].Group != "old" {
		r.t.Fatal("health notification did not reuse the same workspace inventory, existing session and connections")
	}
	summary := upstream.NewAPIGroupRegistrationSummary{Updated: 1}
	progress(summary)
	return &summary
}

func TestNewAPIGroupRefreshRunOnlyNotifiesAfterCompleteExistingAggregation(t *testing.T) {
	for _, mode := range []adminGroupsRefreshMode{adminGroupsRefreshModeAutomatic, adminGroupsRefreshModeManual} {
		for _, partial := range []bool{false, true} {
			name := string(mode)
			if partial {
				name += "-partial"
			}
			t.Run(name, func(t *testing.T) {
				sites := &newAPIGroupRefreshSites{t: t, fakeMySitesReader: fakeMySitesReader{
					session:     upstream.Session{Platform: upstream.PlatformSub2API, BaseURL: "https://main.invalid", AccessToken: "synthetic-admin"},
					connections: []my_sites.RealConnection{{ID: "conn", UserID: "user1", WorkspaceAdminAccountID: "ws1", UpstreamSiteID: "site", UpstreamKeyID: "11", AdminAccountID: "101"}},
				}}
				reader := &newAPIGroupRefreshReader{fakePlatformGroupReader: fakePlatformGroupReader{
					groups:        []upstream.AdminGroupInfo{{ID: "1", Name: "first"}, {ID: "2", Name: "second"}},
					accountsByGrp: map[string][]upstream.AdminGroupAccountInfo{"1": {{ID: "101", Platform: "openai"}}, "2": {{ID: "101", Platform: "openai"}}},
				}}
				if partial {
					reader.errByGrp = map[string]error{"2": errors.New("fixture second group unavailable")}
				}
				svc := newAdminGroupsService(reader, sites, newFakeRepository())
				svc.upstreamSync = &recordingUpstreamSyncCoordinator{}
				// Plain GET and legacy fresh one-shot method are not notification triggers.
				if _, err := svc.AdminGroups(t.Context(), "user1"); err != nil {
					t.Fatal(err)
				}
				if _, err := svc.AdminGroupsFreshResult(t.Context(), "user1"); err != nil {
					t.Fatal(err)
				}
				if sites.notifications != 0 || reader.observationReads != 0 || reader.ordinaryReads != 4 {
					t.Fatal("ordinary/legacy methods generated notification evidence or writes")
				}
				readsBefore := sites.sessionReads
				run := newUnitRefreshRun(t)
				run.runMode = mode
				defer run.cancel()
				result, err := svc.adminGroupsRefreshResultWithRun(run.ctx, "user1", run)
				if err != nil || len(result.Groups) != 2 || reader.observationReads != 2 || reader.ordinaryReads != 4 || sites.sessionReads != readsBefore+1 {
					t.Fatalf("refresh changed original group reads or re-read session: err=%v, ordinary=%d, observed=%d, session=%d", err, reader.ordinaryReads, reader.observationReads, sites.sessionReads-readsBefore)
				}
				if partial {
					if sites.notifications != 0 || result.Refresh.NewAPIGroupRegistration != nil {
						t.Fatal("partially read inventory triggered new group notification")
					}
				} else if sites.notifications != 1 || result.Refresh.NewAPIGroupRegistration == nil || result.Refresh.NewAPIGroupRegistration.Updated != 1 {
					t.Fatal("complete refresh run did not preserve independent group registration result")
				}
			})
		}
	}
}
