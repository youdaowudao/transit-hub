package my_sites

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"
	"strings"
	"time"
	"transithub/backend/internal/modules/upstream"
)

const (
	invalidMainGroups = "主站账号的分组编号缺失、无效或不在分组列表中，本轮保留原对接"
	followOK          = "verified"
	followMissing     = "key_deleted"
	followUnavailable = "group_unavailable"
)

type followDirectory struct {
	keys   map[string]upstream.KeyUsageTodayStat
	groups []upstream.GroupInfo
	sub    bool
}

func newFollowDirectory(p upstream.Platform, groups []upstream.GroupInfo, items []upstream.KeyUsageTodayStat) (followDirectory, bool) {
	d := followDirectory{make(map[string]upstream.KeyUsageTodayStat), groups, p == upstream.PlatformSub2API}
	for _, item := range items {
		ids := item.KeyIDs
		if len(ids) == 0 {
			ids = []string{item.KeyID}
		}
		for _, id := range ids {
			if id == "" {
				return d, false
			}
			if _, dup := d.keys[id]; dup {
				return d, false
			}
			d.keys[id] = item
		}
	}
	return d, true
}
func (d followDirectory) group(id, name string) (*upstream.GroupInfo, bool) {
	var match *upstream.GroupInfo
	for i, g := range d.groups {
		if d.sub && id != "" {
			if g.ID != id {
				continue
			}
		} else if name == "" || strings.TrimSpace(g.Name) != strings.TrimSpace(name) {
			continue
		}
		if match != nil {
			return nil, false
		}
		match = &d.groups[i]
	}
	return match, true
}

func (d followDirectory) observe(old followRow) (followRow, string) {
	next := old
	stat, present := d.keys[old.UpstreamKeyID]
	if !present {
		next.state = followMissing
		return next, "upstream_key_deleted"
	}
	if (stat.Merged || len(stat.KeyIDs) > 1) && (stat.GroupName == "" || stat.GroupName == "Ungrouped") {
		return followRow{}, ""
	}
	group, unique := d.group(stat.GroupID, stat.GroupName)
	if !unique {
		return followRow{}, ""
	}
	next.UpstreamGroupID, next.UpstreamGroupName = stat.GroupID, stat.GroupName
	if !d.sub && stat.GroupName == "Ungrouped" && group == nil {
		next.UpstreamGroupName = ""
	} else if group == nil {
		next.state = followUnavailable
		return next, "upstream_group_unavailable"
	} else {
		next.UpstreamGroupID, next.UpstreamGroupName = group.ID, group.Name
	}
	next.state = followOK
	if d.sub && old.UpstreamGroupID != "" && old.UpstreamGroupID == next.UpstreamGroupID {
		if strings.TrimSpace(old.UpstreamGroupName) != strings.TrimSpace(next.UpstreamGroupName) {
			return next, "upstream_group_renamed"
		}
	} else if strings.TrimSpace(old.UpstreamGroupName) != strings.TrimSpace(next.UpstreamGroupName) || d.sub && old.UpstreamGroupID != next.UpstreamGroupID {
		return next, "upstream_group_changed"
	}
	return next, ""
}

func (r *Repository) lookupFollowRate(ctx context.Context, row followRow) (*float64, error) {
	if row.UpstreamGroupID == "" && row.UpstreamGroupName == "" {
		return nil, nil
	}
	var m *float64
	var cutoff *time.Time
	if row.confirmedState() == followMissing || row.confirmedState() == followUnavailable {
		// Consecutive interruptions share one gap. Use the last assigned group
		// at its start, even if a later failed observation named another one.
		var prior followValue
		err := r.db.QueryRow(ctx, `SELECT detected_at,old_value FROM real_connection_changes
 WHERE user_id=$1 AND workspace_admin_account_id=$2 AND connection_id=$3
 AND kind IN ('upstream_key_deleted','upstream_group_unavailable')
 AND COALESCE(old_value->>'state','') NOT IN ('key_deleted','group_unavailable')
 ORDER BY detected_at DESC,seq DESC LIMIT 1`, row.UserID, row.WorkspaceAdminAccountID, row.ID).Scan(&cutoff, &prior)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		row.UpstreamSiteID, row.UpstreamGroupID, row.UpstreamGroupName = prior.SiteID, prior.GroupID, prior.GroupName
	}
	err := r.db.QueryRow(ctx, `SELECT (SELECT multiplier FROM group_rate_snapshots WHERE user_id=$1 AND admin_account_id=$2 AND site_id=$3 AND (($4<>'' AND group_id=$4) OR ($4='' AND group_name=$5)) AND ($6::timestamptz IS NULL OR created_at<$6) ORDER BY created_at DESC,id DESC LIMIT 1)`, row.UserID, row.WorkspaceAdminAccountID, row.UpstreamSiteID, row.UpstreamGroupID, row.UpstreamGroupName, cutoff).Scan(&m)
	return m, err
}

func (s *Service) followKey(ctx context.Context, r *Repository, d followDirectory, old followRow, at time.Time, stamp *int64) error {
	if old.Status != "" && old.Status != ConnectionStatusActive || old.UpstreamKeyID == "" || old.checked != nil && !at.After(*old.checked) || old.verified != nil && old.verified.After(at) {
		return nil
	}
	next, kind := d.observe(old)
	if next.state == "" {
		return s.failVerification(ctx, old.UserID, old.WorkspaceAdminAccountID, old, "本轮上游 Key 合并或分组重名，无法唯一核实")
	}
	next.reason = ""
	next.confirmed = ""
	next.checked = &at
	next.siteStamp = stamp
	old.state = old.confirmedState()
	var changes []followChange
	if (old.state == followMissing || old.state == followUnavailable) && next.state == followOK {
		changes = append(changes, followChange{kind: "upstream_restored", before: old.upstreamValue(), after: next.upstreamValue()})
	}
	if kind != "" && (next.state != old.state || old.UpstreamGroupID != next.UpstreamGroupID || old.UpstreamGroupName != next.UpstreamGroupName) {
		c := followChange{kind: kind, before: old.upstreamValue(), after: next.upstreamValue()}
		switch kind {
		case "upstream_key_deleted":
			c.notice = "上游已删除这个 Key，主站账号也不在任何分组里，可以到主站删除；删除后调度站会在定时核对时自动清理这条对接。"
			if len(old.OwnGroupIDs) > 0 {
				c.notice = "上游已删除这个 Key，主站账号已关闭调度。不用的话请到主站删除。"
				if old.schedulable != nil && *old.schedulable {
					c.notice = "上游已删除这个 Key，主站账号仍在分组里参与调度，请求会失败。请到主站停用或删除这个账号。"
				}
				if old.schedulable == nil {
					c.notice = "上游已删除这个 Key，主站账号仍在分组里，请到主站核对调度开关。"
				}
			}
		case "upstream_group_unavailable":
			c.notice = unavailableNotice(old.AdminAccountID)
		case "upstream_group_changed":
			rate, err := r.lookupFollowRate(ctx, old)
			if err != nil {
				return err
			}
			c.before.Multiplier = rate
			if group, ok := d.group(next.UpstreamGroupID, next.UpstreamGroupName); ok && group != nil {
				c.after.Multiplier = group.Multiplier
			}
			c.notice = followRateNotice(old.AdminAccountID, rate, c.after.Multiplier)
		}
		if kind == "upstream_key_deleted" && c.notice != "" {
			c.notice = "主站账号 " + old.AdminAccountID + "：" + c.notice
		}
		if c.notice != "" && !upstream.SafeAIBusinessID(old.AdminAccountID) {
			c.notice = "上游对接已变化，请核实对应的主站账号、上游分组和倍率。"
		}
		changes = append(changes, c)
	}
	source := "upstream_sync"
	if old.checked == nil {
		source = "upgrade"
	}
	return s.writeFollow(ctx, r, old, next, source, at, changes)
}

func (s *Service) FollowUpstreamKeys(ctx context.Context, site upstream.Site, snapshot upstream.KeyUsageSnapshot) (result error) {
	repo, ok := s.connRepository.(*Repository)
	if !ok || !snapshot.Complete || snapshot.FailureAt != nil || !site.IsEnabled() || site.Status != upstream.StatusConnected || site.Session == nil || site.LastSyncedAt == nil {
		return nil
	}
	obs := site.Metrics.GroupSnapshotAudit
	if obs == nil || !obs.AllowUpdate || !obs.AllowCleanup || len(site.Metrics.Groups) == 0 {
		return nil
	}
	if snapshot.CollectedAt.IsZero() || snapshot.StartedAt.IsZero() || snapshot.StartedAt.After(snapshot.CollectedAt) {
		return nil
	}
	d, complete := newFollowDirectory(site.Platform, site.Metrics.Groups, snapshot.Items)
	if !complete {
		return nil
	}
	defer func() {
		if errors.Is(result, context.Canceled) {
			return
		}
		auditCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		defer stop()
		result = errors.Join(result, s.observeFollowWrite(auditCtx, site, result))
	}()
	rows, err := repo.followRows(ctx, site.UserID, site.AdminAccountID, site.ID)
	if err != nil {
		return err
	}
	var failures []error
	for _, row := range rows {
		if err = ctx.Err(); err != nil {
			return errors.Join(err, errors.Join(failures...))
		}
		if (row.changed != nil && !snapshot.StartedAt.After(*row.changed)) || (row.verified != nil && !snapshot.StartedAt.After(*row.verified)) {
			continue
		}
		if err = s.followKey(ctx, repo, d, row, snapshot.CollectedAt, site.LastSyncedAt); err != nil && !errors.Is(err, errFollowStale) {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

func sameOwnGroups(a, b followRow) bool {
	if len(a.OwnGroupIDs) != len(b.OwnGroupIDs) || len(a.OwnGroupIDs) != len(a.OwnGroupNames) || len(b.OwnGroupIDs) != len(b.OwnGroupNames) {
		return false
	}
	for i, id := range a.OwnGroupIDs {
		j := slices.Index(b.OwnGroupIDs, id)
		if j < 0 || a.OwnGroupNames[i] != b.OwnGroupNames[j] {
			return false
		}
	}
	return true
}

func diffMainAccount(old followRow, acct upstream.AdminGroupAccountInfo, groups map[string]string, now time.Time) (followRow, []followChange, error) {
	next := old
	next.synced = &now
	next.mainStatus = acct.Status
	next.schedulable = acct.Schedulable
	next.AdminAccountName = acct.Name
	next.OwnGroupIDs = append([]string{}, acct.GroupIDs...)
	next.OwnGroupNames = []string{}
	for _, id := range next.OwnGroupIDs {
		if name := groups[id]; strings.TrimSpace(name) != "" {
			next.OwnGroupNames = append(next.OwnGroupNames, name)
		} else {
			return old, nil, errors.New("主站分组名单缺少账号所在分组，已保留原对接")
		}
	}
	var delta []followChange
	if strings.TrimSpace(old.AdminAccountName) == strings.TrimSpace(next.AdminAccountName) {
		next.AdminAccountName = old.AdminAccountName
	} else {
		delta = append(delta, followChange{kind: "main_renamed", before: followValue{Name: old.AdminAccountName}, after: followValue{Name: next.AdminAccountName}})
	}
	if old.ID != "" && sameOwnGroups(old, next) {
		next.OwnGroupNames = old.OwnGroupNames
		next.OwnGroupIDs = old.OwnGroupIDs
	} else {
		delta = append(delta, followChange{kind: "main_groups_changed", before: followValue{GroupIDs: old.OwnGroupIDs, GroupNames: old.OwnGroupNames}, after: followValue{GroupIDs: next.OwnGroupIDs, GroupNames: next.OwnGroupNames}})
	}
	if next.mainStatus != old.mainStatus && old.mainStatus != "" && (next.mainStatus == "active" || old.mainStatus == "active") {
		delta = append(delta, followChange{kind: "main_status_changed", before: followValue{State: old.mainStatus}, after: followValue{State: next.mainStatus}})
	}
	return next, delta, nil
}

func (s *Service) SyncMainAccounts(ctx context.Context, user, workspace string) (int, error) {
	return s.syncMainAccounts(ctx, user, workspace, followProgress{})
}
func (s *Service) syncMainAccounts(ctx context.Context, user, workspace string, progress followProgress) (int, error) {
	repo, ok := s.connRepository.(*Repository)
	if !ok {
		return 0, errors.New("未连接对接资料库")
	}
	session, ready, err := s.StoredSession(ctx, user, workspace)
	if err != nil || !ready || session.Platform != upstream.PlatformSub2API {
		return 0, errors.New("请在主站管理重新登录 Sub2API 管理员账号")
	}
	rows, err := repo.followRows(ctx, user, workspace, "")
	if err != nil {
		return 0, fmt.Errorf("%w: %w", errSaveFollow, err)
	}
	accounts, err := s.platformService.ListSub2APIAdminAccountsForStatusCheck(ctx, session)
	if err != nil {
		return 0, inventoryFailure("账号", err)
	}
	groups, err := s.platformService.FetchAdminAllGroupsContext(ctx, session)
	if err != nil {
		return 0, inventoryFailure("分组", err)
	}
	names := map[string]string{}
	for _, g := range groups {
		names[g.ID] = g.Name
	}
	indexed := map[string]upstream.AdminGroupAccountInfo{}
	seen := map[string]bool{}
	valid := make([]upstream.AdminGroupAccountInfo, 0, len(accounts))
	for _, a := range accounts {
		if !upstream.SafeAIBusinessID(a.ID) || strings.TrimSpace(a.Name) == "" {
			return 0, errors.New("主站账号编号或名称不完整，本轮保留原资料")
		}
		if seen[a.ID] {
			return 0, errors.New("主站账号编号重复，本轮保留原资料")
		}
		seen[a.ID] = true
		if a.GroupIDsInvalid || slices.ContainsFunc(a.GroupIDs, func(id string) bool { return names[id] == "" }) {
			progress.record(a.ID, invalidMainGroups, false, time.Time{})
			continue
		}
		if progress.reasons[a.ID] == invalidMainGroups {
			delete(progress.reasons, a.ID)
		}
		valid = append(valid, a)
		indexed[a.ID] = a
	}
	var total int
	now := s.now()
	for _, row := range rows {
		if row.Status != "" && row.Status != ConnectionStatusActive {
			continue
		}
		a, found := indexed[row.AdminAccountID]
		if !found {
			continue
		}
		next, changes, err := diffMainAccount(row, a, names, now)
		if err != nil {
			return total, err
		}
		source := "main_sync"
		if row.synced == nil {
			source = "upgrade"
		}
		if err = s.writeFollow(ctx, repo, row, next, source, now, changes); errors.Is(err, errFollowStale) {
			continue
		}
		if err != nil {
			return total, fmt.Errorf("%w: %w", errSaveFollow, err)
		}
		if len(changes) > 0 {
			total++
		}
	}
	fresh, err := repo.followRows(ctx, user, workspace, "")
	if err != nil {
		return total, fmt.Errorf("%w: %w", errSaveFollow, err)
	}
	grouped := map[string][]followRow{}
	for _, row := range fresh {
		grouped[row.AdminAccountID] = append(grouped[row.AdminAccountID], row)
	}
	for _, matches := range grouped {
		if _, exists := indexed[matches[0].AdminAccountID]; !exists || len(matches) < 2 {
			continue
		}
		if err = s.mergeDuplicate(ctx, repo, matches, now); err != nil {
			return total, fmt.Errorf("%w: %w", errSaveFollow, err)
		}
	}
	fresh, err = repo.followRows(ctx, user, workspace, "")
	if err != nil {
		return total, fmt.Errorf("%w: %w", errSaveFollow, err)
	}
	if progress.stats != nil {
		progress.stats.inventoryDone = true
	}
	traced, err := s.traceDue(ctx, user, workspace, fresh, valid, names, session, now, progress)
	return total + traced, err
}
