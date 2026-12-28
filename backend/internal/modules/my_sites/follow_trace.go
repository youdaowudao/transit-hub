package my_sites

import (
	"context"
	"errors"
	"fmt"
	"net/url"

	"github.com/jackc/pgx/v5"
	"strings"
	"time"
	"transithub/backend/internal/modules/upstream"
)

type followProof struct {
	baseURL, apiURL string
	lastSync        *int64
	item            *upstream.Sub2APIKeyItem
}

// Keep the path. Two sites on a shared reverse proxy can have different owners.
func matchesFollowAddress(account, website, api string) bool {
	address := followAddress(account)
	return address != "" && (address == followAddress(website) || address == followAddress(api))
}

func followAddress(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Scheme != "https" && u.Scheme != "http" {
		return ""
	}
	host := strings.ToLower(u.Hostname())
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	port := u.Port()
	if port != "" && !(port == "443" && u.Scheme == "https" || port == "80" && u.Scheme == "http") {
		host += ":" + port
	}
	return u.Scheme + "://" + host + strings.TrimRight(u.EscapedPath(), "/")
}

func followAccountLock(ctx context.Context, tx pgx.Tx, row RealConnection) error {
	if row.AdminAccountID == "" || row.AdminPlatform != "" && row.AdminPlatform != "sub2api" {
		return nil
	}
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext($1),hashtext($2))`, row.WorkspaceAdminAccountID, row.AdminAccountID)
	return err
}

func insertFollow(ctx context.Context, tx pgx.Tx, r *Repository, next followRow) error {
	var free bool
	if err := tx.QueryRow(ctx, `SELECT NOT EXISTS(SELECT 1 FROM real_connections WHERE user_id=$1 AND workspace_admin_account_id=$2 AND admin_account_id=$3)`, next.UserID, next.WorkspaceAdminAccountID, next.AdminAccountID).Scan(&free); err != nil {
		return err
	}
	if next.OperationID == "" && free {
		// A local unlink may have committed during the upstream lookup.
		if err := tx.QueryRow(ctx, `SELECT NOT EXISTS(SELECT 1 FROM real_connection_changes
         WHERE user_id=$1 AND workspace_admin_account_id=$2 AND admin_account_id=$3 AND kind='manual_unlinked')`, next.UserID, next.WorkspaceAdminAccountID, next.AdminAccountID).Scan(&free); err != nil {
			return err
		}
	}
	if !free {
		return errFollowStale
	}
	if r.box == nil || next.proof == nil || next.proof.item == nil || next.proof.item.Key == "" {
		return errors.New("上游登记资料不完整或未配置加密存储")
	}
	if next.OwnGroupIDs == nil {
		next.OwnGroupIDs = []string{}
	}
	if next.OwnGroupNames == nil {
		next.OwnGroupNames = []string{}
	}
	next.UpstreamKey = next.proof.item.Key
	if err := insertRealConnection(ctx, tx, next.RealConnection, r.box); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `UPDATE real_connections SET main_synced_at=$2,main_status=$3,main_schedulable=$4,key_verified_at=$2,upstream_state=$5,upstream_verified_at=$2,upstream_changed_at=clock_timestamp() WHERE id=$1`, next.ID, next.synced, next.mainStatus, next.schedulable, next.state)
	return err
}

func (s *Service) mergeDuplicate(ctx context.Context, r *Repository, rows []followRow, at time.Time) error {
	if len(rows) < 2 {
		return nil
	}
	old := rows[0]
	for _, row := range rows {
		if row.UpstreamSiteID != old.UpstreamSiteID || old.UpstreamKeyID == "" || row.UpstreamKeyID != old.UpstreamKeyID || row.Status != ConnectionStatusActive {
			return nil
		}
		if row.ProvisioningMode == ProvisioningModeManaged {
			old = row
		}
	}
	next := old
	var changes []followChange
	for _, row := range rows {
		if row.ID == old.ID {
			continue
		}
		next.duplicates = append(next.duplicates, row)
		changes = append(changes, followChange{kind: "duplicate_merged", before: row.upstreamValue(), after: old.upstreamValue()})
	}
	return s.writeFollow(ctx, r, old, next, "upgrade", at, changes)
}

func (s *Service) followTraceCandidate(ctx context.Context, repo *Repository, session upstream.Session, user, ws string, a upstream.AdminGroupAccountInfo, names map[string]string, old followRow, site upstream.Response, cursor int64, evidence *time.Time, registration *RealConnectRequest) error {
	reference, err := s.platformService.LatestMainUsageReference(ctx, session, a.ID)
	if err != nil {
		return err
	}
	if reference.ID == "" || reference.CreatedAt.UnixNano() <= cursor || reference.CreatedAt.After(s.now().Add(time.Minute)) {
		return errMainRequestAbsent
	}
	directory, ok := s.upstreamLookup.(*upstream.Service)
	if !ok {
		return errors.New("站点列表读取服务未接入")
	}
	*evidence = reference.CreatedAt
	keyID, err := directory.VerifyUsageReference(ctx, user, ws, site.ID, reference)
	if err != nil {
		return err
	}
	if !upstream.SafeAIBusinessID(a.ID) {
		return errors.New("主站账号编号无效")
	}
	if keyID == "" {
		return errBillNotFound
	}
	if old.ID != "" && old.UpstreamKeyID == keyID && old.UpstreamSiteID == site.ID && old.confirmedState() == followMissing {
		return errBillNotFound
	}
	if old.ID != "" && old.UpstreamKeyID == keyID && old.UpstreamSiteID == site.ID {
		// A repeated proof confirms identity but not the live group. Preserve the
		// independent snapshot state until a complete group observation arrives.
		tag, err := repo.db.Exec(ctx, `UPDATE real_connections SET key_verified_at=$5 WHERE id=$1 AND user_id=$2 AND workspace_admin_account_id=$3 AND xmin::text=$4`, old.ID, user, ws, old.version, s.now())
		if err != nil {
			return fmt.Errorf("%w: %w", errSaveFollow, err)
		}
		if tag.RowsAffected() == 0 {
			return errFollowStale
		}
		return err
	}
	// The expensive read is only for a proven switch or first registration.
	current, err := s.workspaceUpstreamSite(ctx, user, ws, site.ID)
	if err != nil || current.Session == nil || current.Platform != site.Platform || current.BaseURL != site.BaseURL || current.APIURL != site.APIURL || (registration == nil && !old.selectedSite && !matchesFollowAddress(a.BaseURL, current.BaseURL, current.APIURL)) {
		return errors.New("上游站点或登录已变化")
	}
	readDetail := func() (upstream.Sub2APIKeyItem, error) {
		switch current.Platform {
		case upstream.PlatformSub2API:
			return s.platformService.ReadImportSub2APIKeyContext(ctx, *current.Session, keyID, upstream.ImportCredentialOptions{DisableRedirects: true})
		case upstream.PlatformNewAPI:
			return s.platformService.ReadFollowNewAPIToken(ctx, *current.Session, keyID)
		default:
			return upstream.Sub2APIKeyItem{}, errors.New("无法识别上游类型")
		}
	}
	detail, err := readDetail()
	if err != nil {
		return errors.New("按编号读取上游登记资料失败")
	}
	releaseKey, err := s.tryBeginConnectionKeyUse(user, detail.Key)
	if err != nil {
		return errors.New("所用 Key 正在办理对接或清理，请稍后重试")
	}
	defer releaseKey()
	// A managed cleanup may have completed while the first response was in
	// flight. Re-read under the same lock and keep it until commit.
	confirmed, err := readDetail()
	if err != nil || confirmed.ID != keyID || confirmed.Key != detail.Key || confirmed.GroupID != detail.GroupID || confirmed.GroupName != detail.GroupName {
		return errFollowStale
	}
	item := &confirmed
	if (item.GroupID == "" && item.GroupName != "") || repo.box == nil {
		return errors.New("上游分组编号缺失或未配置加密存储")
	}
	if err = s.validateWorkspaceUpstreamRead(ctx, current); err != nil {
		return errFollowStale
	}
	if !current.IsEnabled() || current.Status != upstream.StatusConnected {
		return errFollowStale
	}
	now := s.now()
	if old.ID == "" {
		old.UserID = user
		old.WorkspaceAdminAccountID = ws
		old.AdminAccountID = a.ID
		old.AdminPlatform = string(upstream.PlatformSub2API)
	}
	next, _, err := diffMainAccount(old, a, names, now)
	if err != nil {
		return err
	}
	kind := "key_switched"
	if old.ID == "" {
		kind = "auto_registered"
		next.ID, err = randomConnID()
		if err != nil {
			return err
		}
		next.CreatedAt = now.UTC().Format(time.RFC3339Nano)
		next.Status = ConnectionStatusActive
		next.GroupType = a.Platform
	} else if old.UpstreamSiteID != site.ID {
		kind = "site_switched"
	}
	next.UpstreamPlatform = string(site.Platform)
	next.UpstreamSiteID = site.ID
	next.UpstreamKeyID = keyID
	next.UpstreamGroupID = item.GroupID
	next.UpstreamGroupName = item.GroupName
	next.ProvisioningMode = ProvisioningModeExisting
	next.proof = &followProof{item: item, baseURL: current.BaseURL, apiURL: current.APIURL, lastSync: current.LastSyncedAt}
	next.checked = &now
	next.verified = &now
	next.state = followOK
	catalog := followDirectory{groups: current.Metrics.Groups, sub: current.Platform == upstream.PlatformSub2API}
	group, unique := catalog.group(item.GroupID, item.GroupName)
	if !unique {
		return errors.New("上游分组无法唯一核实")
	}
	audit := current.Metrics.RateNoticeObservation
	complete := len(catalog.groups) > 0 && audit != nil && audit.Confirmed && audit.Reason == ""
	switch {
	case catalog.sub && item.GroupID == "" || !catalog.sub && item.GroupName == "":
		next.state = followUnavailable
	case group != nil:
		next.UpstreamGroupID, next.UpstreamGroupName = group.ID, group.Name
	case complete && (catalog.sub || item.GroupName != "Ungrouped"):
		next.state = followUnavailable
	case catalog.sub && item.GroupName == "":
		return errors.New("尚未取得完整上游分组列表")
	}
	old.state = old.confirmedState()
	next.confirmed = ""
	next.reason = ""
	change := followChange{kind: kind, before: old.upstreamValue(), after: next.upstreamValue()}
	if old.ID != "" {
		change.before.Multiplier, err = repo.lookupFollowRate(ctx, old)
		if err != nil {
			return fmt.Errorf("%w: %w", errSaveFollow, err)
		}
		if group != nil {
			change.after.Multiplier = group.Multiplier
		}
		if change.after.Multiplier == nil && next.state == followOK {
			change.after.Multiplier, err = repo.lookupFollowRate(ctx, next)
		}
		if err != nil {
			return fmt.Errorf("%w: %w", errSaveFollow, err)
		}
		change.notice = followRateNotice(a.ID, change.before.Multiplier, change.after.Multiplier)
	}
	changes := []followChange{change}
	if next.state == followUnavailable && (old.state != followUnavailable || old.UpstreamSiteID != next.UpstreamSiteID || old.UpstreamKeyID != next.UpstreamKeyID) {
		changes = append(changes, followChange{kind: "upstream_group_unavailable", before: old.upstreamValue(), after: next.upstreamValue(), notice: unavailableNotice(a.ID)})
	}
	source := "key_verification"
	if old.ID != "" && old.verified == nil {
		source = "upgrade"
	}

	if registration != nil {
		if next.state != followOK || group == nil || group.ID == "" || next.UpstreamGroupID != registration.UpstreamGroupID {
			return errRequestGroup
		}
		next.OperationID = registration.OperationID
		next.PricingMappingEnabled = registration.AddToPricingMapping != nil && *registration.AddToPricingMapping
		// Only unattended registrations are eligible for takeover by a
		// concurrent import. Preserve operator-confirmed identity and choices.
		changes[0].kind = "request_registered"
		source = manualProofSource
	}
	next.verifiedAtCompletion = true
	if err = s.writeFollow(ctx, repo, old, next, source, now, changes); err != nil {
		return fmt.Errorf("%w: %w", errSaveFollow, err)
	}
	return nil
}

func (s *Service) traceDue(ctx context.Context, user, ws string, rows []followRow, accounts []upstream.AdminGroupAccountInfo, groups map[string]string, session upstream.Session, now time.Time, tracker followProgress) (int, error) {
	reader, ok := s.upstreamLookup.(*upstream.Service)
	if !ok {
		return 0, nil
	}
	byAccount := map[string][]followRow{}
	for _, v := range rows {
		byAccount[v.AdminAccountID] = append(byAccount[v.AdminAccountID], v)
	}
	if ctx.Err() != nil {
		for _, a := range accounts {
			if a.Type == "apikey" && a.LastUsedAt != nil && tracker.pending(a.ID, *a.LastUsedAt) {
				tracker.record(a.ID, "本轮核对超时，下轮重试", false, *a.LastUsedAt)
			}
		}
		return 0, nil
	}
	paused, err := s.connRepository.(*Repository).unlinkedAccounts(ctx, user, ws)
	if err != nil {
		return 0, fmt.Errorf("%w: %w", errSaveFollow, err)
	}
	var sites []upstream.Response
	var ready bool
	var total int

	for _, a := range accounts {
		if !upstream.SafeAIBusinessID(a.ID) {
			continue
		}
		if tracker.reasons[a.ID] == historicalBindingReason {
			delete(tracker.reasons, a.ID)
		}
		if len(byAccount[a.ID]) == 0 && tracker.reasons != nil && a.Type != "apikey" {
			tracker.reasons[a.ID] = "此账号类型没有可登记的上游 Key 业务编号"
		}
		if a.Type != "apikey" {
			continue
		}
		if bound := byAccount[a.ID]; len(bound) == 1 && bound[0].Status != "" && bound[0].Status != ConnectionStatusActive {
			if tracker.reasons != nil {
				tracker.reasons[a.ID] = historicalBindingReason
			}
			continue
		}
		if len(byAccount[a.ID]) == 0 && paused[a.ID] {
			tracker.record(a.ID, manualUnlinkReason, false, time.Time{})
			continue
		}
		if a.LastUsedAt == nil {
			if len(byAccount[a.ID]) == 0 && tracker.reasons != nil {
				tracker.reasons[a.ID] = "主站账号尚未产生请求，等待首次用量后再登记"
			}
			continue
		}
		if a.LastUsedAt.After(now.Add(time.Minute)) || !tracker.pending(a.ID, *a.LastUsedAt) {
			continue
		}
		bound := byAccount[a.ID]
		if len(bound) > 1 {
			tracker.record(a.ID, "账号有多条不同对接，等待人工核实", false, *a.LastUsedAt)
			continue
		}
		var old followRow
		if len(bound) > 0 {
			old = bound[0]
		}

		if ctx.Err() != nil {
			tracker.record(a.ID, "本轮核对超时，下轮重试", false, *a.LastUsedAt)
			continue
		}
		if old.ID != "" && old.verified != nil && now.Sub(*old.verified) < 6*time.Hour && old.state == followOK && !reader.FollowUsageMismatch(ctx, old.UpstreamSiteID, user, ws, old.UpstreamKeyID, *a.LastUsedAt, now) {
			continue
		}
		if !ready {
			var err error
			sites, err = reader.ListSitesForWorkspace(ctx, user, ws)
			if err != nil {
				if ctx.Err() != nil {
					tracker.record(a.ID, "本轮核对超时，下轮重试", false, *a.LastUsedAt)
					continue
				}
				tracker.record(a.ID, "站点名单读取失败，请检查上游登录和调度站缓存", false, *a.LastUsedAt)
				continue
			}
			ready = true
		}
		address := followAddress(a.BaseURL)
		var matches []upstream.Response
		for _, site := range sites {
			if matchesFollowAddress(address, site.BaseURL, site.APIURL) {
				matches = append(matches, site)
			}
		}
		// A manual match authorizes just the selected site for this one
		// account. Never probe all logged-in sites or override a competing match.
		if len(matches) == 0 && old.selectedSite && old.UpstreamSiteID != "" {
			for _, site := range sites {
				if site.ID == old.UpstreamSiteID {
					matches = append(matches, site)
				}
			}
		}
		if len(matches) != 1 || matches[0].Status != upstream.StatusConnected || matches[0].Enabled != nil && !*matches[0].Enabled {
			if err := s.failVerification(ctx, user, ws, old, "未找到地址唯一且已登录的上游站点"); err != nil {
				return total, err
			}
			tracker.record(a.ID, "未找到地址唯一且已登录的上游站点", false, *a.LastUsedAt)
			continue
		}
		var proofTime time.Time
		err := s.followTraceCandidate(ctx, s.connRepository.(*Repository), session, user, ws, a, groups, old, matches[0], tracker.cursors[a.ID], &proofTime, nil)
		if err != nil {
			if errors.Is(err, errSaveFollow) {
				return total, err
			}
			if ctx.Err() != nil {
				tracker.record(a.ID, "本轮核对超时，下轮重试", false, *a.LastUsedAt)
				continue
			}
			reason := "请求号核对失败，请检查站点登录和账单完整性"
			if errors.Is(err, errMainRequestAbsent) || errors.Is(err, errBillNotFound) {
				reason = err.Error()
			}
			if !errors.Is(err, errFollowStale) {
				if err := s.failVerification(ctx, user, ws, old, reason); err != nil {
					return total, err
				}
			}
			tracker.record(a.ID, reason, false, *a.LastUsedAt)
			continue
		}
		tracker.record(a.ID, "", true, proofTime)
		if tracker.stats != nil {
			tracker.stats.verified++
			if old.ID == "" {
				tracker.stats.registered++
			}
		}
		total++
	}
	return total, nil
}

var errMainRequestAbsent = errors.New("主站最近请求没有上游请求号，暂时无法核对使用的 Key")
var errBillNotFound = errors.New("上游账单里查不到这笔请求")

func (s *Service) failVerification(ctx context.Context, user, ws string, old followRow, reason string) error {
	if old.ID == "" {
		return nil
	}
	_, err := s.connRepository.(*Repository).db.Exec(ctx, `UPDATE real_connections SET last_confirmed_state=CASE WHEN upstream_state='unchecked' THEN last_confirmed_state ELSE upstream_state END,upstream_state='unchecked',upstream_reason=$5 WHERE user_id=$1 AND workspace_admin_account_id=$2 AND id=$3 AND xmin::text=$4 AND (upstream_state,upstream_reason) IS DISTINCT FROM ('unchecked',$5::text)`, user, ws, old.ID, old.version, reason)
	if err != nil {
		return fmt.Errorf("%w: %w", errSaveFollow, err)
	}
	return nil
}
func unavailableNotice(id string) string {
	return "主站账号 " + id + "：上游 Key 所在分组已不可用或没有分组，请到上游核实这个账号可用的分组。"
}
func followRateNotice(id string, old, next *float64) string {
	if next == nil {
		return ""
	}
	if old == nil {
		return fmt.Sprintf("主站账号 %s 旧倍率未知，当前倍率为 %g 倍。请核对分组倍率。", id, *next)
	}
	if *old == *next {
		return ""
	}
	return fmt.Sprintf("主站账号 %s 的上游已变化，倍率从 %g 倍变为 %g 倍。请核对分组倍率。", id, *old, *next)
}

const historicalBindingReason = "账号已有历史对接，等待人工核实"

var errSaveFollow = errors.New("保存对接资料失败，请检查调度站数据库和加密配置")

type followCounts struct {
	verified, registered, failures int
	inventoryDone                  bool
}

type followProgress struct {
	stats   *followCounts
	cursors map[string]int64
	reasons map[string]string
}

func (p followProgress) pending(id string, used time.Time) bool {
	return p.cursors[id] < used.UnixNano()
}
func (p followProgress) record(id, reason string, definite bool, used time.Time) {
	if reason != "" && p.stats != nil {
		p.stats.failures++
	}
	if p.cursors != nil && definite {
		p.cursors[id] = used.UnixNano()
	}
	if p.reasons != nil {
		if reason == "" {
			delete(p.reasons, id)
		} else {
			p.reasons[id] = reason
		}
	}
}
