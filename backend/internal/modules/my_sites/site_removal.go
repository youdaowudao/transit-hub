package my_sites

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"transithub/backend/internal/modules/upstream"
)

// BeginSiteRemoval excludes any mutation already in the site's connection flow.
func (s *Service) BeginSiteRemoval(user, workspace, site string) (func(), error) {
	target := connectionCreationTarget{user: user, workspace: workspace, site: site, removingSite: true}
	s.creationMutex.Lock()
	defer s.creationMutex.Unlock()
	for active := range s.creationTargets {
		if active.user == user && active.workspace == workspace && active.site == site {
			return nil, errors.New("该站点正在处理其他对接")
		}
	}
	if s.creationTargets == nil {
		s.creationTargets = make(map[connectionCreationTarget]bool)
	}
	s.creationTargets[target] = true
	return func() {
		s.creationMutex.Lock()
		defer s.creationMutex.Unlock()
		delete(s.creationTargets, target)
	}, nil
}

// RemoveSiteReferencesTx uses the upstream repository's deletion transaction and
// reads only the mapping JSON, so damaged login credentials cannot block cleanup.
func (s *Service) RemoveSiteReferencesTx(ctx context.Context, tx pgx.Tx, user, workspace, site string) error {
	var raw []byte
	err := tx.QueryRow(ctx, `SELECT mappings FROM my_site_states WHERE user_id=$1 AND admin_account_id=$2 FOR UPDATE`, user, workspace).Scan(&raw)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if err == nil {
		var mappings []GroupMapping
		if err := json.Unmarshal(raw, &mappings); err != nil {
			return err
		}
		remaining := make([]GroupMapping, 0, len(mappings))
		changed := false
		for _, mapping := range mappings {
			hit := false
			targets := make([]UpstreamGroupRef, 0, len(mapping.UpstreamTargets))
			for _, target := range mapping.UpstreamTargets {
				if target.SiteID == site {
					hit = true
					continue
				}
				targets = append(targets, target)
			}
			if mapping.PrimaryUpstreamSiteID == site {
				hit = true
				mapping.PrimaryUpstreamSiteID = ""
				mapping.PrimaryUpstreamGroupName = ""
				if mapping.AutoPricingSource == "" || mapping.AutoPricingSource == "primary_upstream" {
					mapping.EnableAutoPricing = false
				}
			}
			if hit {
				changed = true
				if len(targets) == 0 {
					continue
				}
				mapping.UpstreamTargets = targets
			}
			remaining = append(remaining, mapping)
		}
		if changed {
			encoded, err := json.Marshal(remaining)
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `UPDATE my_site_states SET mappings=$3::jsonb,updated_at=now() WHERE user_id=$1 AND admin_account_id=$2`, user, workspace, string(encoded)); err != nil {
				return err
			}
		}
	}
	if _, err := tx.Exec(ctx, `DELETE FROM connection_health_states WHERE user_id=$1 AND admin_account_id=$2 AND (upstream_site_id=$3 OR connection_id IN (SELECT id FROM real_connections WHERE user_id=$1 AND workspace_admin_account_id=$2 AND upstream_site_id=$3))`, user, workspace, site); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `DELETE FROM real_connections WHERE user_id=$1 AND workspace_admin_account_id=$2 AND upstream_site_id=$3`, user, workspace, site)
	return err
}

const removalMainNext = "请核对对应主站账号，仍存在的账号可能继续参与调度"
const removalKeyNext = "请核对上游 Key，仅在确认无人使用时删除"

func (s *Service) PrepareSiteRemovalRemote(ctx context.Context, site upstream.Site) upstream.SiteRemovalResult {
	result := upstream.SiteRemovalResult{RemoteIssues: []upstream.SiteRemovalIssue{}}
	issue := func(resource, id, reason, outcome, next string) {
		if !validScopedAccountID(id) {
			id = upstream.CleanupDiagnosticText(id)
		}
		result.RemoteIssues = append(result.RemoteIssues, upstream.SiteRemovalIssue{Resource: resource, ResourceID: id, Reason: reason, Result: outcome, Next: next})
	}
	if s.connRepository == nil {
		issue("local", "", "无法读取旧对接资料", "未执行远端清理", "请核对对应主站账号和上游 Key")
		return result
	}
	deadline := time.Now().Add(90 * time.Second)
	phase, stop := context.WithDeadline(ctx, deadline)
	defer stop()
	connections, err := s.connRepository.ListRealConnections(phase, site.UserID, site.AdminAccountID)
	if err != nil {
		issue("local", "", "无法核对旧对接："+safeLocalStorageCause(err), "未执行远端清理", "请核对对应主站账号和上游 Key")
		return result
	}
	var rows []RealConnection
	for _, conn := range connections {
		if conn.UserID == site.UserID && conn.WorkspaceAdminAccountID == site.AdminAccountID && conn.UpstreamSiteID == site.ID {
			rows = append(rows, conn)
		}
	}
	if len(rows) == 0 {
		return result
	}
	repo, ok := s.connRepository.(*Repository)
	var session upstream.Session
	mainReason := ""
	state, err := s.repository.Get(phase, site.UserID, site.AdminAccountID)
	switch {
	case err != nil:
		mainReason = "无法读取主站登录：" + safeLocalStorageCause(err)
	case state == nil || state.Session.Platform != upstream.PlatformSub2API || !state.Session.IsAuthenticated():
		mainReason = "当前工作区没有有效的 Sub2API 管理员登录"
	case !ok || s.platformService == nil:
		mainReason = "Hub 无法核对主站资源归属"
	default:
		session = state.Session
		platform, base, err := repo.removalMainSource(phase, site.UserID, site.AdminAccountID)
		if err != nil {
			mainReason = "无法核对当前主站工作区：" + safeLocalStorageCause(err)
		} else if platform != string(upstream.PlatformSub2API) || !sameRemovalMainAddress(base, session.BaseURL) {
			mainReason = "当前主站登录地址或平台与工作区不一致"
		} else {
			refreshed, refreshErr := s.platformService.RefreshSessionContext(phase, session)
			if refreshErr != nil {
				detail, _ := scopedRemoteCause(refreshErr, session)
				mainReason = "主站登录刷新失败：" + detail
			} else if latest, saveErr := s.mergeRefreshedSession(phase, state, refreshed); saveErr != nil {
				mainReason = "保存或核对主站登录失败：" + safeLocalStorageCause(saveErr)
			} else {
				session = latest.Session
				if err := s.platformService.VerifyAdminContext(phase, session); err != nil {
					detail, _ := scopedRemoteCause(err, session)
					mainReason = "主站管理员登录校验失败：" + detail
				}
			}
		}
	}

	checked := make(map[string]bool)
	deleted := make(map[string]bool)
	for _, conn := range rows {
		id := conn.AdminAccountID
		if id == "" || checked[id] {
			continue
		}
		checked[id] = true
		if mainReason != "" {
			issue("main_account", id, mainReason, "未删除", removalMainNext)
			continue
		}
		if phase.Err() != nil {
			issue("main_account", id, "远端清理等待时间已到或请求已取消", "未尝试", removalMainNext)
			continue
		}
		release, err := s.tryBeginConnectionAdminUse(site.UserID, site.AdminAccountID, id)
		if err != nil {
			issue("main_account", id, "该主站账号正在处理其他对接", "未删除", removalMainNext)
			continue
		}
		gone, removed, reason, outcome := s.removeSiteMainAccount(ctx, phase, repo, site, conn, session)
		release()
		deleted[id] = gone
		if removed {
			result.DeletedAccounts++
		}
		if reason != "" {
			issue("main_account", id, reason, outcome, removalMainNext)
		}
	}
	keys := make(map[string]bool)
	for _, conn := range rows {
		id := conn.UpstreamKeyID
		if id == "" && conn.UpstreamKey == "" || keys[id] {
			continue
		}
		keys[id] = true
		reason, outcome := "", "未删除"
		switch {
		case !ownsCleanupKey(conn):
			reason = "旧对接无法确认这把 Key 是 Hub 创建的专用 Key"
		case !deleted[conn.AdminAccountID]:
			reason = "关联的主站账号仍存在或尚未确认不存在，保留这把 Key"
		case phase.Err() != nil:
			reason, outcome = "远端清理等待时间已到或请求已取消", "未尝试"
		default:
			reason, outcome = s.removeSiteUpstreamKey(phase, repo, site, conn)
		}
		if reason != "" {
			issue("upstream_key", id, reason, outcome, removalKeyNext)
		} else {
			result.DeletedKeys++
		}
	}
	return result
}

func (r *Repository) removalMainSource(ctx context.Context, user, workspace string) (platform, base string, err error) {
	err = r.db.QueryRow(ctx, `SELECT platform,base_url FROM admin_accounts WHERE user_id=$1 AND id=$2`, user, workspace).Scan(&platform, &base)
	return
}

func sameRemovalMainAddress(a, b string) bool {
	return strings.TrimRight(strings.TrimSpace(a), "/") != "" && strings.TrimRight(strings.TrimSpace(a), "/") == strings.TrimRight(strings.TrimSpace(b), "/")
}

func (r *Repository) removalMainAccountShared(ctx context.Context, site upstream.Site, accountID, base string) (bool, error) {
	rows, err := r.db.Query(ctx, `SELECT c.workspace_admin_account_id,c.upstream_site_id,c.provisioning_mode,c.admin_platform,COALESCE(a.base_url,''),COALESCE(a.platform,'')
		FROM real_connections c LEFT JOIN admin_accounts a ON a.user_id=c.user_id AND a.id=c.workspace_admin_account_id
		WHERE c.user_id=$1 AND c.admin_account_id=$2`, site.UserID, accountID)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var workspace, source, mode, platform, address, workspacePlatform string
		if err := rows.Scan(&workspace, &source, &mode, &platform, &address, &workspacePlatform); err != nil {
			return false, err
		}
		if workspace == site.AdminAccountID {
			if source != site.ID || (mode != ProvisioningModeManaged && mode != ProvisioningModeManagedAccount) || platform != string(upstream.PlatformSub2API) {
				return true, nil
			}
		} else {
			// Another saved address must be distinguishable to treat the same ID as independent.
			if workspacePlatform != "" && workspacePlatform != string(upstream.PlatformSub2API) {
				continue
			}
			other, otherErr := url.Parse(address)
			current, currentErr := url.Parse(base)
			if otherErr != nil || currentErr != nil || other.Host == "" || current.Host == "" || strings.EqualFold(other.Hostname(), current.Hostname()) {
				return true, nil
			}
		}
	}
	return false, rows.Err()
}

func (s *Service) removeSiteMainAccount(ctx, phase context.Context, repo *Repository, site upstream.Site, conn RealConnection, session upstream.Session) (gone, removed bool, reason, outcome string) {
	id := conn.AdminAccountID
	if !validScopedAccountID(id) || conn.AdminPlatform != string(upstream.PlatformSub2API) {
		return false, false, "主站账号编号或平台无法确认", "未删除"
	}
	// Absence is independent of ownership. A managed_key connection may retain
	// a Hub-created key even though the reused main account is already gone.
	checkAbsent := conn.Status == ConnectionStatusMissing || conn.ProvisioningMode == ProvisioningModeManagedKey
	if checkAbsent && s.removalMainAccountAbsent(phase, session, id) {
		return true, false, "", ""
	}
	shared, err := repo.removalMainAccountShared(phase, site, id, session.BaseURL)
	if err != nil {
		return false, false, "无法核对其他对接是否使用该账号：" + safeLocalStorageCause(err), "未删除"
	}
	if shared {
		if !checkAbsent && ownsCleanupKey(conn) && s.removalMainAccountAbsent(phase, session, id) {
			return true, false, "", ""
		}
		return false, false, "其他对接可能仍使用该主站账号，或资源归属不能确认", "未删除"
	}
	if conn.ProvisioningMode != ProvisioningModeManaged && conn.ProvisioningMode != ProvisioningModeManagedAccount {
		return false, false, "无法确认主站账号由 Hub 创建", "未删除"
	}
	if phase.Err() != nil {
		return false, false, "远端清理等待时间已到或请求已取消", "未尝试"
	}
	err = s.safeDeleteAdminResource(ctx, site.UserID, site.AdminAccountID, session, id, "manual_delete")
	if err == nil {
		return true, true, "", ""
	}
	if s.removalMainAccountAbsent(phase, session, id) {
		return true, upstream.RemoteMutationOutcome(err) == upstream.MutationConfirmedApplied, "", ""
	}
	switch safeManagedDeleteReason(err) {
	case "admin.connectionHealth.errors.sub2apiGroupLastModelSource":
		return false, false, "主站安全保护阻止了删除：该账号仍是分组模型的最后来源", "未删除"
	case "admin.connectionHealth.errors.sub2apiGroupLastUsable":
		return false, false, "主站安全保护阻止了删除：该账号仍是分组最后可用账号", "未删除"
	case "admin.connectionHealth.errors.sub2apiInventoryIncomplete":
		return false, false, "主站账号清单不完整，安全保护阻止了删除", "未删除"
	case "admin.connectionHealth.errors.remoteActionPending":
		return false, false, "主站有操作尚未确认，请查看分组健康页的处理记录", "结果尚未确认"
	case "admin.mySites.errors.safeDeletionUnavailable":
		return false, false, "Hub 未提供主站安全删除能力", "未删除"
	}
	if upstream.RemoteMutationOutcome(err) == upstream.MutationConfirmedApplied {
		return false, true, "主站确认删除请求成功，但尚不能核实账号已经不存在", "结果尚未确认"
	}
	detail, _ := scopedRemoteCause(err, session)
	outcome = "结果尚未确认"
	if mutation := upstream.RemoteMutationOutcome(err); mutation == upstream.MutationConfirmedRejected || mutation == upstream.MutationNotSent {
		outcome = "未删除"
	}
	return false, false, detail, outcome
}

func (s *Service) removalMainAccountAbsent(ctx context.Context, session upstream.Session, id string) bool {
	if ctx.Err() != nil {
		return false
	}
	ids, err := s.platformService.ListSub2APIAdminAccountsForCleanupContext(ctx, session)
	if err != nil {
		return false
	}
	if _, present := ids[id]; present {
		return false
	}
	_, err = s.platformService.ReadSub2APIAdminAccountForCleanupContext(ctx, session, id)
	if !scopedAccountNotFound(err) {
		return false
	}
	var remote *upstream.RequestError
	return fullAdminDeletionEvidence(session) || strings.TrimSpace(session.AdminAPIKey) != "" && errors.As(err, &remote) && remote.RemoteReason == "ACCOUNT_NOT_FOUND"
}

func (s *Service) removeSiteUpstreamKey(ctx context.Context, repo *Repository, site upstream.Site, conn RealConnection) (string, string) {
	if !validScopedAccountID(conn.UpstreamKeyID) || !upstream.CompleteImportCredential(conn.UpstreamKey) {
		return "旧对接没有可确认的确切 Key 编号和完整内容", "未删除"
	}
	release, err := s.tryBeginConnectionKeyUse(conn.UserID, conn.UpstreamKey)
	if err != nil {
		return "该 Key 正在处理其他对接", "未删除"
	}
	defer release()
	readCtx, stop := context.WithTimeout(ctx, 10*time.Second)
	defer stop()
	shared, err := repo.ReadSharedCleanupKey(readCtx, conn, &site)
	if err != nil {
		return "无法核对 Key 是否专用：" + safeLocalStorageCause(err), "未删除"
	}
	if shared {
		return "其他对接仍可能使用这把 Key", "未删除"
	}
	session, reason := cleanupCredentialSession(&site, conn)
	if reason != "" {
		return reason, "未删除"
	}
	value, err := s.platformService.ReadImportUpstreamCredentialContext(readCtx, session, conn.UpstreamKeyID, upstream.ImportCredentialOptions{DisableRedirects: true})
	if err != nil {
		return cleanupUpstreamCause(err, session, conn.UpstreamKey), "结果尚未确认"
	}
	if value != conn.UpstreamKey || !upstream.CompleteImportCredential(value) {
		return "上游返回的完整 Key 与原对接不一致", "未删除"
	}
	stop()

	writeCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	tx, err := repo.db.Begin(writeCtx)
	if err != nil {
		return "无法核对保存的上游登录：" + safeLocalStorageCause(err), "未删除"
	}
	defer func() {
		rollbackCtx, stop := context.WithTimeout(context.WithoutCancel(writeCtx), 2*time.Second)
		defer stop()
		_ = tx.Rollback(rollbackCtx)
	}()
	stored, err := repo.LockCleanupSite(writeCtx, tx, conn)
	if err != nil {
		return "无法核对保存的上游登录：" + safeLocalStorageCause(err), "未删除"
	}
	if !sameCleanupSiteSource(stored, &site) {
		return "上游站点当前保存的登录或地址已变化", "未删除"
	}
	if writeCtx.Err() != nil {
		return "远端清理等待时间已到或请求已取消", "未尝试"
	}
	status, err := s.platformService.DeleteImportUpstreamCredentialContext(writeCtx, session, conn.UpstreamKeyID, upstream.ImportCredentialOptions{DisableRedirects: true})
	if status == upstream.ImportCleanupConfirmed && err == nil {
		return "", ""
	}
	if status == upstream.ImportCleanupRetained {
		return cleanupUpstreamCause(err, session, conn.UpstreamKey), "未删除"
	}
	return cleanupUpstreamCause(err, session, conn.UpstreamKey), "结果尚未确认"
}

func (s *Service) removalPricingSourceDeleted(mapping GroupMapping, trigger string) bool {
	reader, ok := s.upstreamLookup.(interface{ IsSiteDeleted(string) bool })
	if !ok {
		return false
	}
	if trigger != "" && reader.IsSiteDeleted(trigger) {
		return true
	}
	if mapping.PrimaryUpstreamSiteID != "" && reader.IsSiteDeleted(mapping.PrimaryUpstreamSiteID) {
		return true
	}
	for _, target := range mapping.UpstreamTargets {
		if reader.IsSiteDeleted(target.SiteID) {
			return true
		}
	}
	return false
}
