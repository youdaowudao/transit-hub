package connection_health

import (
	"context"
	"slices"
	"strings"

	"transithub/backend/internal/modules/my_sites"
	"transithub/backend/internal/modules/upstream"
)

// PrepareNewAPIGroupObservation uses the normal queue, retry delays and
// signature. Completion only means the caller can now inspect the evidence.
func (s *Service) PrepareNewAPIGroupObservation(ctx context.Context, userID, workspaceID, siteID string, keyIDs []string) bool {
	reader, ok := s.mySites.(UpstreamKeyMetadataReader)
	if !ok || s.sites == nil || len(keyIDs) == 0 || ctx.Err() != nil {
		return false
	}
	if _, ok := reader.(UpstreamKeyMetadataSelectiveReader); !ok {
		return false
	}
	return s.prepareMultiplierSnapshots(my_sites.WithNewAPIGroupRead(ctx), reader, userID, workspaceID,
		upstream.PlatformSub2API, map[string]map[string]struct{}{siteID: stringSet(keyIDs)}, true, false)
}

type newAPIGroupRead struct {
	keys       map[string]string
	source     string
	identity   *byte
	attempted  map[string]struct{}
	attemptCap int
}

// Project only groups backed by the actual successful selective reader's
// source proof. No original key, address, names, or site session is retained.
func newAPIGroupReadFromKeys(items []upstream.Sub2APIKeyItem, neededIDs map[string]struct{}) *newAPIGroupRead {
	read := &newAPIGroupRead{keys: make(map[string]string), identity: new(byte)}
	seen := make(map[string]bool, len(items))
	for _, item := range items {
		id := strings.TrimSpace(item.ID)
		if seen[id] {
			// Ambiguous identity in the same read does not supply a proof.
			return nil
		}
		seen[id] = true
		if _, needed := neededIDs[id]; !needed || item.ID != id || item.NewAPIGroup == nil ||
			item.NewAPIGroupSource == "" || !upstream.ValidNewAPIGroupValue(*item.NewAPIGroup) {
			continue
		}
		if read.source != "" && read.source != item.NewAPIGroupSource {
			return nil
		}
		read.source = item.NewAPIGroupSource
		read.keys[id] = *item.NewAPIGroup
	}
	if len(read.keys) == 0 {
		return nil
	}
	return read
}

// groupReadCurrentLocked checks notification evidence, independent from cost
// resolution and display-only stale values. Caller holds multiplierSnapshotMu.
func (s *Service) groupReadCurrentLocked(userID, workspaceID, siteID, keyID string) (*multiplierSnapshotEntry, string) {
	key := multiplierSnapshotKey(userID, workspaceID, siteID)
	entry := s.multiplierSnapshots[key]
	now := s.multiplierCurrentTime()
	if entry == nil || entry.workspaceKey != key || entry.userID != userID || entry.adminAccountID != workspaceID ||
		entry.siteID != siteID || entry.platform != upstream.PlatformSub2API {
		return nil, "没有本工作区近期成功读取的上游 Key 分组资料；本次未发送登记请求。"
	}
	if !slices.Contains(entry.keyIDs, keyID) {
		return nil, "最近读取的 Key 分组资料不包含这个关联编号；本次未发送登记请求。"
	}
	if entry.inFlight || entry.status == multiplierResolutionUpdating {
		return nil, "上游 Key 分组资料正在刷新，还没有可确认的结果；本次未发送登记请求。"
	}
	if entry.status != "complete" || entry.manualReason != "" {
		return nil, "最近一次上游 Key 分组读取未能完整确认；本次未发送登记请求。"
	}
	if entry.fetchedAt.IsZero() || entry.fetchedAt.After(now) || !entry.expiresAt.After(now) || now.Sub(entry.fetchedAt) >= multiplierSnapshotTTL {
		return nil, "近期上游 Key 分组资料已过期或读取时间无法确认；本次未发送登记请求。"
	}
	if _, deleted := entry.confirmedDeletedKeys[keyID]; deleted {
		return nil, "现有关联的 Key 编号没有可用读取结果；本次未发送登记请求。"
	}
	if _, failed := entry.keyFailures[keyID]; failed {
		return nil, "最近一次读取这个关联 Key 未成功；本次未发送登记请求。"
	}
	if key, found := entry.keys[keyID]; !found || key.id != keyID {
		return nil, "最近的 Key 列表没有找到这个关联 Key；本次没有修改主站分组信息。"
	}
	if entry.groupRead == nil {
		return nil, "最近的 Key 列表未提供可以确认的原始分组字段；本次没有修改主站分组信息。"
	}
	if _, valid := entry.groupRead.keys[keyID]; !valid || entry.groupRead.source == "" {
		return nil, "这个 Key 的原始分组字段缺失或无法确认；本次没有修改主站分组信息。"
	}
	return entry, ""
}

func groupReadAvailable(read *newAPIGroupRead, accountID string) bool {
	if _, attempted := read.attempted[accountID]; attempted {
		return false
	}
	return read.attemptCap == 0 || len(read.attempted) < read.attemptCap
}

// PeekNewAPIGroupObservation only copies current in-memory evidence. At this
// stage it does not claim that all live bindings still have the same signature.
func (s *Service) PeekNewAPIGroupObservation(userID, workspaceID, siteID, keyID, accountID string) (my_sites.NewAPIGroupObservation, bool) {
	s.multiplierSnapshotMu.Lock()
	defer s.multiplierSnapshotMu.Unlock()
	entry, reason := s.groupReadCurrentLocked(userID, workspaceID, siteID, keyID)
	if entry == nil || accountID == "" {
		return my_sites.NewAPIGroupObservation{UnavailableReason: reason}, false
	}
	read := entry.groupRead
	blockReason := ""
	if _, attempted := read.attempted[accountID]; attempted {
		blockReason = "依据这次 Key 分组资料已尝试登记；本次不会再次发送。"
	} else if !groupReadAvailable(read, accountID) {
		blockReason = "本次上游 Key 分组资料的登记数量已达上限，此账号没有发送更新。"
	}
	return my_sites.NewAPIGroupObservation{
		UserID: userID, WorkspaceID: workspaceID, SiteID: siteID, KeyID: keyID,
		Group: read.keys[keyID], BindingSignature: entry.bindingSignature, Source: read.source,
		Generation: entry.generation, FetchedAt: entry.fetchedAt, ReadIdentity: read.identity, SendBlocked: !groupReadAvailable(read, accountID), UnavailableReason: blockReason,
	}, true
}

func groupReadMatches(entry *multiplierSnapshotEntry, observation my_sites.NewAPIGroupObservation) bool {
	if entry == nil || entry.groupRead == nil || entry.groupRead.identity != observation.ReadIdentity ||
		entry.generation != observation.Generation || !entry.fetchedAt.Equal(observation.FetchedAt) ||
		entry.bindingSignature != observation.BindingSignature ||
		entry.groupRead.source != observation.Source {
		return false
	}
	group, valid := entry.groupRead.keys[observation.KeyID]
	return valid && group == observation.Group
}

// RecheckObservation is the final in-memory guard just before the serial
// request. fullKeyIDs comes from the round's one current workspace list,
// recomputed with the old multiplier binding filter and ordered signature.
func (s *Service) RecheckObservation(observation my_sites.NewAPIGroupObservation, fullKeyIDs []string, accountID string, observationCap int) bool {
	s.multiplierSnapshotMu.Lock()
	defer s.multiplierSnapshotMu.Unlock()
	entry, _ := s.groupReadCurrentLocked(observation.UserID, observation.WorkspaceID, observation.SiteID, observation.KeyID)
	if entry == nil || !groupReadMatches(entry, observation) || accountID == "" || observationCap <= 0 ||
		entry.bindingSignature != strings.Join(fullKeyIDs, "\x00") ||
		!slices.Equal(entry.keyIDs, fullKeyIDs) || !groupReadAvailable(entry.groupRead, accountID) {
		return false
	}
	if entry.groupRead.attemptCap == 0 {
		entry.groupRead.attemptCap = observationCap
	}
	return len(entry.groupRead.attempted) < entry.groupRead.attemptCap
}

// MarkObservationAttempted runs after a sent/uncertain outcome. The shared
// workspace permit serializes sends, so an account cannot reserve capacity
// concurrently with another send. A newer observation never inherits a mark.
func (s *Service) MarkObservationAttempted(observation my_sites.NewAPIGroupObservation, accountID string) {
	s.multiplierSnapshotMu.Lock()
	defer s.multiplierSnapshotMu.Unlock()
	entry := s.multiplierSnapshots[multiplierSnapshotKey(observation.UserID, observation.WorkspaceID, observation.SiteID)]
	if !groupReadMatches(entry, observation) || accountID == "" || entry.groupRead.attemptCap <= 0 ||
		!groupReadAvailable(entry.groupRead, accountID) {
		return
	}
	if entry.groupRead.attempted == nil {
		entry.groupRead.attempted = make(map[string]struct{})
	}
	entry.groupRead.attempted[accountID] = struct{}{}
}
