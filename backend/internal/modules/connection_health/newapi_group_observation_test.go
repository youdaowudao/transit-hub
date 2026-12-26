package connection_health

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"transithub/backend/internal/modules/my_sites"
	"transithub/backend/internal/modules/upstream"
)

func TestNewAPIGroupSnapshotReadEvidenceAndAttemptLifecycle(t *testing.T) {
	service, entry, now := newAPIGroupObservationFixture()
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

func TestNewAPIGroupRefreshNeverRegisters(t *testing.T) {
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
				if err != nil || len(result.Groups) != 2 || reader.observationReads != 0 || reader.ordinaryReads != 6 || sites.sessionReads != readsBefore+1 {
					t.Fatalf("refresh changed original group reads or re-read session: err=%v, ordinary=%d, observed=%d, session=%d", err, reader.ordinaryReads, reader.observationReads, sites.sessionReads-readsBefore)
				}
				if sites.notifications != 0 {
					t.Fatal("health refresh triggered registration")
				}
			})
		}
	}
}

func newAPIGroupObservationFixture() (*Service, *multiplierSnapshotEntry, time.Time) {
	now := time.Date(2031, 1, 2, 3, 4, 5, 0, time.UTC)
	key := multiplierSnapshotKey("user", "workspace", "site")
	entry := &multiplierSnapshotEntry{
		workspaceKey: key, siteID: "site", userID: "user", adminAccountID: "workspace",
		platform: upstream.PlatformSub2API, bindingSignature: "key-1", keyIDs: []string{"key-1"}, generation: 4,
		status: "complete", fetchedAt: now.Add(-10 * time.Second), expiresAt: now.Add(50 * time.Second),
		lastAccessAt: now.Add(-5 * time.Second),
		keys:         map[string]upstreamKeyMetadata{"key-1": {id: "key-1", groupID: "group-1", groupName: "甲组"}},
		site:         multiplierSiteMetadata{groups: []upstream.GroupInfo{{ID: "group-1", Name: "甲组"}}},
	}
	service := &Service{multiplierNow: func() time.Time { return now }, multiplierSnapshots: map[string]*multiplierSnapshotEntry{key: entry}}
	return service, entry, now
}
