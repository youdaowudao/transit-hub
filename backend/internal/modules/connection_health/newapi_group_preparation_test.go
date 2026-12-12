package connection_health

import (
	"context"
	"errors"
	"testing"
	"time"

	"transithub/backend/internal/modules/my_sites"
	"transithub/backend/internal/modules/upstream"
)

type scheduledGroupKeys struct {
	*snapshotMetadataReader
}

func (r *scheduledGroupKeys) ListUpstreamKeysForWorkspaceUntil(ctx context.Context, userID, workspaceID, siteID string, keyIDs []string) ([]upstream.Sub2APIKeyItem, error) {
	if !my_sites.IsNewAPIGroupRead(ctx) || userID != "u" || workspaceID != "w" || siteID != "site" || len(keyIDs) != 1 || keyIDs[0] != "11" {
		return nil, errors.New("selective request lost its site, platform or key scope")
	}
	return r.snapshotMetadataReader.ListUpstreamKeysForWorkspaceUntil(ctx, userID, workspaceID, siteID, keyIDs)
}

func TestNewAPIGroupPrepareSelectiveSnapshotWithoutHealthRefresh(t *testing.T) {
	group := "vip"
	reader := &scheduledGroupKeys{&snapshotMetadataReader{listItems: map[string][]upstream.Sub2APIKeyItem{
		"site": {{ID: "11", NewAPIGroup: &group, NewAPIGroupSource: "proof"}},
	}}}
	site := &upstream.Site{ID: "site", UserID: "u", AdminAccountID: "w", Platform: upstream.PlatformNewAPI, Session: &upstream.Session{Platform: upstream.PlatformNewAPI}}
	unrelated := multiplierSnapshotKey("u", "w", "other")
	old := &multiplierSnapshotEntry{siteID: "other", lastAccessAt: time.Now().Add(-2 * multiplierSnapshotRetention)}
	s := &Service{mySites: reader, sites: snapshotSiteLookup{sites: map[string]*upstream.Site{"site": site}},
		multiplierSnapshots: map[string]*multiplierSnapshotEntry{unrelated: old}}
	defer s.multiplierRefreshWG.Wait()
	check := func(wantCalls int, wantProof bool) {
		t.Helper()
		if !s.PrepareNewAPIGroupObservation(t.Context(), "u", "w", "site", []string{"11"}) {
			t.Fatal("preparation did not finish")
		}
		o, ok := s.PeekNewAPIGroupObservation("u", "w", "site", "11", "101")
		if ok != wantProof || ok && (o.Group != group || o.Source != "proof") {
			t.Fatalf("unexpected group evidence availability %t", ok)
		}
		if direct, list := reader.callCounts("site"); direct != 0 || list != wantCalls || s.multiplierSnapshots[unrelated] != old {
			t.Fatalf("direct=%d listed=%d or unrelated cache removed", direct, list)
		}
	}
	check(1, true)
	check(1, true)
	entry := s.multiplierSnapshots[multiplierSnapshotKey("u", "w", "site")]
	entry.expiresAt = time.Now().Add(-time.Minute)
	reader.listErrs = map[string]error{"site": errors.New("synthetic read failure")}
	check(2, false)
	check(2, false) // Retry backoff must not expose the old group.
	site.Platform, site.Session.Platform = upstream.PlatformSub2API, upstream.PlatformSub2API
	check(2, false)
}
