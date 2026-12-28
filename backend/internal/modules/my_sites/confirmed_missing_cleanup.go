package my_sites

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"reflect"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5"
	"transithub/backend/internal/modules/notifications"
	"transithub/backend/internal/modules/upstream"
	"transithub/backend/internal/shared/secretbox"
	"transithub/backend/internal/shared/workspacescope"
)

// These methods are intentionally internal to the server-side evidence path;
// none receives client-supplied proof or marks old missing rows as deletable.
type confirmedMissingRepository interface {
	CaptureCleanupWorkspace(context.Context, string, string) (workspacescope.Scope, error)
	ApplyConfirmedMissingStatuses(context.Context, confirmedMissingEvidence, []ScopedConnectionSnapshot, map[string]string) (ScopedStatusApplyResult, error)
	ReadSharedCleanupKey(context.Context, RealConnection, *upstream.Site) (bool, error)
	LockCleanupSite(context.Context, pgx.Tx, RealConnection) (*upstream.Site, error)
	DeleteConfirmedMissingConnection(context.Context, RealConnection, func(context.Context, RealConnection) error, checkedMissingCleanup) error
}

type cleanupNoticeWriter interface {
	AppendTx(context.Context, pgx.Tx, notifications.NoticeInput) (string, bool, error)
}

func (s *Service) SetCleanupNoticeWriter(writer cleanupNoticeWriter) {
	s.cleanupNoticeWriter = writer
}

// One bounded phase after the existing status transaction. The next explicit or
// scheduled check must reconfirm any row left over; there is no retry queue.
func (s *Service) cleanupConfirmedMissingConnections(ctx context.Context, evidence confirmedMissingEvidence, rows []ScopedConnectionSnapshot, result *ScopedCheckResult) {
	repo, ok := s.connRepository.(confirmedMissingRepository)
	if !ok {
		return
	}
	phase, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	deadline, _ := phase.Deadline()
	ordered := append([]ScopedConnectionSnapshot(nil), rows...)
	sort.Slice(ordered, func(i, j int) bool { return ordered[i].ID < ordered[j].ID })
	for _, row := range ordered {
		if phase.Err() != nil || time.Until(deadline) < 28*time.Second {
			break
		}
		// No client may supply this snapshot. Require the committed missing row
		// and its original workspace/identity on every subsequent read.
		s.cleanupOneConfirmedMissing(phase, repo, evidence, row, result)
	}
}

func snapshotMatchesConnection(row ScopedConnectionSnapshot, conn RealConnection) bool {
	return row.ID == conn.ID && row.UserID == conn.UserID && row.WorkspaceAdminAccountID == conn.WorkspaceAdminAccountID &&
		row.UpstreamSiteID == conn.UpstreamSiteID && row.UpstreamGroupID == conn.UpstreamGroupID && row.UpstreamGroupName == conn.UpstreamGroupName &&
		row.AdminAccountID == conn.AdminAccountID && row.AdminAccountName == conn.AdminAccountName && row.AdminPlatform == conn.AdminPlatform &&
		row.Status == ConnectionStatusMissing && row.Status == conn.Status
}

func ownsCleanupKey(conn RealConnection) bool {
	return conn.ProvisioningMode == ProvisioningModeManaged || conn.ProvisioningMode == ProvisioningModeManagedKey
}

type upstreamCleanupResult struct {
	// Empty status is normal preservation (unowned/shared) or confirmed DELETE.
	status           string
	reason           string
	step             string
	sent             string
	confirmedDeleted bool
}

func notSentCleanup(step, reason string) upstreamCleanupResult {
	return upstreamCleanupResult{status: "not_sent", step: step, reason: reason, sent: "没有发送删除请求"}
}

const cleanupCheckNext = "请到该网站的 Key 管理核对，仅在确认仍存在且不用时删除"
const cleanupPendingNext = "请稍后重新核对，未完成的旧对接不会继续用于日常调度"

func (s *Service) cleanupOneConfirmedMissing(ctx context.Context, repo confirmedMissingRepository, evidence confirmedMissingEvidence, row ScopedConnectionSnapshot, result *ScopedCheckResult) {
	issue := func(step, detail, next string, retry bool) {
		result.Issues = append(result.Issues, scopedConnectionIssue(row, ScopedCheckIssue{Step: step, Detail: detail, Next: next, RetryAllowed: retry}))
	}
	if !evidence.coversCommitted(row) {
		issue("cleanup_save", "旧对接资料与本次主站核对结果不一致，本次没有删除上游 Key 或本地对接。", "请重新读取对接资料并核对", true)
		return
	}
	scope, mainSession := evidence.scope, evidence.mainSession
	release, err := s.tryBeginConnectionCreation(scope.UserID, scope.AdminAccountID, row.UpstreamSiteID, row.UpstreamGroupID, "")
	if err != nil {
		issue("cleanup_save", "旧对接尚未清理：同一个上游分组正在处理其他操作，本次没有删除上游 Key 或本地对接。", cleanupPendingNext, true)
		return
	}
	defer release()
	readCtx, stopRead := context.WithTimeout(ctx, 10*time.Second)
	defer stopRead()
	conn, err := s.connRepository.GetRealConnection(readCtx, row.ID, scope.UserID, scope.AdminAccountID)
	if err != nil {
		issue("cleanup_save", "读取待清理的旧对接失败："+safeLocalStorageCause(err)+"；本次没有删除上游 Key 或本地对接。", cleanupPendingNext, true)
		return
	}
	if conn == nil || !snapshotMatchesConnection(row, *conn) {
		issue("cleanup_save", "旧对接资料已变化，本次没有删除上游 Key 或本地对接。", "请重新读取对接资料并核对", true)
		return
	}
	if s.runtimeCleaner == nil {
		issue("cleanup_save", "Hub未提供旧运行记录清理能力，本次没有删除上游 Key 或本地对接。", "请维护人员检查后端配置后重新核对", true)
		return
	}

	var site *upstream.Site
	var remoteSession upstream.Session
	var remoteOutcome upstreamCleanupResult
	var shouldDelete bool
	if fullAdminDeletionEvidence(mainSession) && ownsCleanupKey(*conn) {
		// The same key may be reused in another local site/workspace. Hold the
		// identical in-memory full-key lock as the existing-resource import.
		keyRelease, busy := s.tryBeginConnectionKeyUse(scope.UserID, conn.UpstreamKey)
		if busy != nil {
			issue("cleanup_save", "旧对接尚未清理：这个上游 Key 正在由另一个对接操作使用，本次没有删除上游 Key 或本地对接。", cleanupPendingNext, true)
			return
		}
		defer keyRelease()

		if s.upstreamLookup != nil {
			candidate, readErr := s.upstreamLookup.GetSite(readCtx, conn.UpstreamSiteID)
			if readErr == nil && cleanupSiteOwned(candidate, *conn) {
				frozen := *candidate
				if candidate.Session != nil {
					sessionCopy := *candidate.Session
					if sessionCopy.ExpiresAt != nil {
						expiry := *sessionCopy.ExpiresAt
						sessionCopy.ExpiresAt = &expiry
					}
					frozen.Session = &sessionCopy
				}
				site = &frozen
			}
		}
		shared, sharedErr := repo.ReadSharedCleanupKey(readCtx, *conn, site)
		switch {
		case shared:
			// Normal shared retention, not an exception or an upstream write.
		case sharedErr != nil:
			remoteOutcome = notSentCleanup("核查其他对接是否仍使用上游 Key", safeLocalStorageCause(sharedErr)+"，不能安全确认这把 Key 是否专用")
		case !validScopedAccountID(conn.UpstreamKeyID):
			remoteOutcome = notSentCleanup("核查上游 Key 编号", "旧对接没有有效的确切 Key 编号")
		case !upstream.CompleteImportCredential(conn.UpstreamKey):
			remoteOutcome = notSentCleanup("核查旧对接保存的完整 Key", "旧记录缺少可安全确认的完整 Key")
		case site == nil:
			remoteOutcome = notSentCleanup("核查上游站点", "无法读取属于这条对接和原工作区的当前上游站点")
		default:
			var reason string
			remoteSession, reason = cleanupCredentialSession(site, *conn)
			if reason != "" {
				remoteOutcome = notSentCleanup("核查当前上游登录和 API 地址", reason)
			} else if s.platformService == nil {
				remoteOutcome = notSentCleanup("读取上游 Key", "Hub未提供上游 Key 读取能力")
			} else {
				value, readErr := s.platformService.ReadImportUpstreamCredentialContext(readCtx, remoteSession, conn.UpstreamKeyID, upstream.ImportCredentialOptions{DisableRedirects: true})
				if readErr != nil {
					remoteOutcome = notSentCleanup("按原编号读取上游完整 Key", cleanupUpstreamCause(readErr, remoteSession, conn.UpstreamKey))
					// A failed/missing detail does not prove the Key still exists or
					// that it was deleted. Say that the result is unconfirmed.
					remoteOutcome.status = "unknown"
				} else if value != conn.UpstreamKey || !upstream.CompleteImportCredential(value) {
					remoteOutcome = notSentCleanup("核查上游 Key 实际身份", "当前编号返回的完整 Key 与旧对接不一致，或未能确认完整内容")
				} else {
					shouldDelete = true
				}
			}
		}
	}
	stopRead()
	if ctx.Err() != nil {
		return
	}
	beforeWrite := func(txCtx, lockCtx context.Context, tx pgx.Tx, actual RealConnection) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		var stored *upstream.Site
		var sourceErr error
		if shouldDelete || remoteOutcome.status != "" {
			// Even a failure notice needs durable site existence before it can
			// include a navigation action. Missing sites remain notice subjects.
			stored, sourceErr = repo.LockCleanupSite(lockCtx, tx, actual)
			if sourceErr != nil && shouldDelete {
				remoteOutcome = notSentCleanup("核查当前站点和已保存登录来源", safeLocalStorageCause(sourceErr)+"；无法确认站点来源")
				shouldDelete = false
			}
		}
		if shouldDelete {
			latest, latestErr := s.upstreamLookup.GetSite(lockCtx, actual.UpstreamSiteID)
			if !sameCleanupSiteSource(stored, site) || latestErr != nil || !sameCleanupSiteSource(latest, site) {
				remoteOutcome = notSentCleanup("核查当前站点和已保存登录来源", "上游站点不存在、已禁用，或当前运行和保存的登录来源发生变化")
			} else if err := ctx.Err(); err != nil {
				return err
			} else {
				// If this returns an exception, its notice must commit with the
				// local unlink. Cancellation after sending cannot erase it.
				deleteCtx, stop := context.WithTimeout(txCtx, 10*time.Second)
				status, deleteErr := s.platformService.DeleteImportUpstreamCredentialContext(deleteCtx, remoteSession, actual.UpstreamKeyID, upstream.ImportCredentialOptions{DisableRedirects: true})
				stop()
				if status == upstream.ImportCleanupConfirmed && deleteErr == nil {
					remoteOutcome.confirmedDeleted = true
				} else {
					remoteOutcome = upstreamCleanupResult{status: "unknown", step: "删除已确认专用的上游 Key", reason: cleanupUpstreamCause(deleteErr, remoteSession, actual.UpstreamKey), sent: "删除请求是否到达上游尚未确认"}
					switch upstream.RemoteMutationOutcome(deleteErr) {
					case upstream.MutationNotSent:
						remoteOutcome.status, remoteOutcome.sent = "not_sent", "没有发送删除请求"
					case upstream.MutationConfirmedRejected:
						remoteOutcome.status, remoteOutcome.sent = "retained", "已发送删除请求，上游明确拒绝"
					default:
						remoteOutcome.sent = "尝试发送删除请求，实际删除结果未确认"
					}
				}
			}
		}
		if remoteOutcome.status == "" {
			return nil
		}
		if s.cleanupNoticeWriter == nil {
			return errors.New("cleanup notice writer unavailable")
		}
		// No action for an absent or unconfirmed durable site; Redis may
		// still contain a historical copy after local site deletion.
		input := cleanupFailureNotice(actual, stored, remoteOutcome, s.now(), mainSession.AccessToken, mainSession.RefreshToken, mainSession.Cookie, mainSession.AdminAPIKey)
		_, _, err := s.cleanupNoticeWriter.AppendTx(txCtx, tx, input)
		// Validation errors are raised before any SQL. If a user-supplied
		// account/site name or sanitized upstream reply still conflicts with
		// the notice text rules, preserve the exact failed step and outcome,
		// omit only unsafe optional text/links, and retry this local write once.
		if errors.Is(err, notifications.ErrInvalidInput) {
			input.Content.Action = nil
			for i := range input.Content.Details {
				switch input.Content.Details[i].Label {
				case "上游网站", "原主站账号":
					input.Content.Details[i].Value = "原名称无法安全显示"
				case "原因":
					input.Content.Details[i].Value = "上游原始回复无法安全显示，请查看已脱敏的后端检查记录和上游实际状态"
				}
			}
			_, _, err = s.cleanupNoticeWriter.AppendTx(txCtx, tx, input)
		}
		return err
	}
	runtime := func(txCtx context.Context, actual RealConnection) error {
		cleanCtx, cancel := context.WithTimeout(txCtx, 2*time.Second)
		defer cancel()
		return s.runtimeCleaner.CleanupRealConnectionRuntime(cleanCtx, actual.UserID, actual.WorkspaceAdminAccountID, actual.ID)
	}
	err = repo.DeleteConfirmedMissingConnection(ctx, *conn, runtime, checkedMissingCleanup{confirmedMissingEvidence: evidence, row: row, parent: ctx, beforeWrite: beforeWrite})
	if err != nil {
		var storage *checkedDisconnectStorageError
		var known *scopedRequestError
		step := "cleanup_save"
		detail := "本次未完成旧对接清理，原对接尚待确认。"
		reason := "具体原因无法安全确认，请核查后端保存记录"
		if errors.As(err, &storage) {
			reason = storage.Step + "：" + safeLocalStorageCause(storage.Cause)
			if storage.Uncertain {
				step = "cleanup_save_unknown"
				detail = "旧对接本地提交结果尚未确认，请先重新读取实际对接资料。"
			} else {
				detail = "旧对接本地保存没有完成，原记录继续等待核对。"
			}
		} else if errors.As(err, &known) {
			reason = "账号关联、工作区或主站登录资料已经变化"
		} else if errors.Is(err, workspacescope.ErrChanged) {
			reason = "工作区已变化"
		} else if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			reason = "本次清理已取消或超过等待时间"
		}
		if remoteOutcome.confirmedDeleted {
			detail += "上游 Key 删除已确认，但本地对接未能确认清理完成。"
		} else if remoteOutcome.status != "" {
			detail += remoteOutcome.step + "：" + remoteOutcome.reason + "；" + remoteOutcome.sent + "。"
		}
		issue(step, detail+" "+reason, cleanupPendingNext, step != "cleanup_save_unknown")
		return
	}
	result.CleanedConnectionIDs = append(result.CleanedConnectionIDs, row.ID)
	if remoteOutcome.status != "" {
		result.UpstreamCleanupFailedCount++
		issue("upstream_cleanup", "旧主站账号已删除，本地对接已清理；"+cleanupOutcomeTitle(remoteOutcome)+"。"+remoteOutcome.step+"："+remoteOutcome.reason+"；"+remoteOutcome.sent+"。", cleanupCheckNext, false)
	}
}

func cleanupSiteOwned(site *upstream.Site, conn RealConnection) bool {
	return site != nil && site.ID == conn.UpstreamSiteID && site.UserID == conn.UserID && site.AdminAccountID == conn.WorkspaceAdminAccountID
}

func cleanupCredentialSession(site *upstream.Site, conn RealConnection) (upstream.Session, string) {
	if !cleanupSiteOwned(site, conn) {
		return upstream.Session{}, "站点不属于原对接"
	}
	if !site.IsEnabled() {
		return upstream.Session{}, "上游站点已停用"
	}
	if site.Session == nil || string(site.Platform) != conn.UpstreamPlatform || site.Platform != site.Session.Platform ||
		(site.Platform != upstream.PlatformNewAPI && site.Platform != upstream.PlatformSub2API) {
		return upstream.Session{}, "上游平台或登录资料与原对接不一致"
	}
	if !site.Session.IsAuthenticated() {
		return upstream.Session{}, "上游站点登录资料不可用，请使用原账号重新登录"
	}
	if err := upstream.SiteReadAuthError(site); err != nil {
		return upstream.Session{}, cleanupUpstreamCause(err, *site.Session, conn.UpstreamKey)
	}
	session, options := (connectionContext{upstreamSite: site, upstreamSession: *site.Session}).importCredentialSession()
	parsed, err := url.Parse(session.BaseURL)
	if err != nil || parsed.Host == "" || parsed.User != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return upstream.Session{}, "有效上游 API 地址不正确"
	}
	if options.DisableRedirects && site.ImportBaseURL() != site.Session.BaseURL && parsed.Scheme != "https" {
		return upstream.Session{}, "上游 API 地址与网站地址不同，必须使用 HTTPS"
	}
	return session, ""
}

func sameCleanupSiteSource(actual, expected *upstream.Site) bool {
	if actual == nil || expected == nil || !actual.IsEnabled() || !expected.IsEnabled() ||
		actual.ID != expected.ID || actual.UserID != expected.UserID || actual.AdminAccountID != expected.AdminAccountID ||
		actual.Platform != expected.Platform || actual.Account != expected.Account || actual.BaseURL != expected.BaseURL ||
		actual.ImportBaseURL() != expected.ImportBaseURL() || !reflect.DeepEqual(actual.Session, expected.Session) {
		return false
	}
	return actual.Session != nil && upstream.SiteReadAuthError(actual) == nil
}

func cleanupOutcomeTitle(outcome upstreamCleanupResult) string {
	if outcome.status == "unknown" {
		return "上游 Key 尚未确认删除"
	}
	return "上游 Key 未删除"
}

func cleanupUpstreamCause(err error, session upstream.Session, key string) string {
	if err == nil {
		return "上游没有返回可以确认删除成功的结果"
	}
	var request *upstream.RequestError
	reason := ""
	if errors.As(err, &request) {
		reason = upstream.ImportDiagnosticHint(request.UpstreamMessage)
		if reason == "" {
			switch request.Reason {
			case upstream.ErrorNetworkTimeout:
				reason = "上游请求超时"
			case upstream.ErrorNetworkUnreachable:
				reason = "Hub暂时无法连接上游"
			case upstream.ErrorTLSFailed:
				reason = "上游安全连接未能建立"
			default:
				if request.MessageKey == upstream.ErrorInvalidResponse {
					reason = "上游返回的资料格式不正确"
				}
				if request.MessageKey == upstream.ErrorAuth {
					reason = "上游登录资料未通过验证"
				}
			}
		}
		if reason == "" {
			reason = "上游未能完成请求，具体原因无法安全确认，请核查上游和 Hub 后端记录"
		}
		if request.StatusCode != 0 {
			reason += fmt.Sprintf("（HTTP %d）", request.StatusCode)
		}
	}
	if reason == "" {
		switch {
		case errors.Is(err, context.DeadlineExceeded):
			reason = "上游请求超过等待时间"
		case errors.Is(err, context.Canceled):
			reason = "请求已取消"
		default:
			reason = "上游请求未能完成，具体原因无法安全确认，请核查上游和 Hub 后端记录"
		}
	}
	return upstream.CleanupDiagnosticText(reason, session.AccessToken, session.RefreshToken, session.Cookie, session.AdminAPIKey, key)
}

func cleanupNoticeText(value string, secrets ...string) string {
	value = upstream.CleanupDiagnosticText(value, secrets...)
	// Notifications have a separate plain-text safety check. Retain useful
	// sanitized reasons, but never turn a credential-shaped or HTML string
	// into a notification that cannot be saved with the local delete.
	value = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, value)
	value = strings.TrimSpace(value)
	value = strings.NewReplacer("<", "＜", ">", "＞").Replace(value)
	if value == "" {
		return "未能读取名称或编号"
	}
	runes := []rune(value)
	if len(runes) > 500 {
		value = string(runes[:500])
	}
	return value
}

func cleanupFailureNotice(conn RealConnection, site *upstream.Site, outcome upstreamCleanupResult, discovered time.Time, mainSecrets ...string) notifications.NoticeInput {
	name := conn.UpstreamSiteID
	var action *notifications.Action
	var secrets []string
	if site != nil {
		name = site.Name
		if name == "" {
			name = site.ID
		}
		action = &notifications.Action{Kind: "group_rates", SiteID: site.ID}
		if site.Session != nil {
			secrets = append(secrets, site.Session.AccessToken, site.Session.RefreshToken, site.Session.Cookie, site.Session.AdminAPIKey)
		}
	}
	secrets = append(secrets, conn.UpstreamKey)
	secrets = append(secrets, mainSecrets...)
	keyID, eventKeyID := conn.UpstreamKeyID, conn.UpstreamKeyID
	if !validScopedAccountID(keyID) {
		keyID, eventKeyID = "原记录的 Key 编号格式无效", "invalid-key-id"
	}
	return notifications.NoticeInput{
		UserID: conn.UserID, AdminAccountID: conn.WorkspaceAdminAccountID,
		Kind: "my_sites.upstream_key_cleanup_failed", SubjectType: "upstream_key", SubjectID: conn.ID,
		EventKey: conn.ID + ":" + eventKeyID, Level: notifications.LevelImportant, DiscoveredAt: discovered,
		Content: notifications.Content{Title: cleanupOutcomeTitle(outcome),
			Summary: "旧主站账号已删除，本地对接已清理；" + cleanupOutcomeTitle(outcome) + "。",
			Details: []notifications.Detail{
				{Label: "上游网站", Value: cleanupNoticeText(name, secrets...)},
				{Label: "原主站账号", Value: cleanupNoticeText(conn.AdminAccountName, secrets...)},
				{Label: "上游 Key 编号", Value: keyID},
				{Label: "失败步骤", Value: outcome.step},
				{Label: "原因", Value: cleanupNoticeText(outcome.reason, secrets...)},
				{Label: "删除请求", Value: outcome.sent},
				{Label: "下一步", Value: cleanupCheckNext},
			},
			Action: action,
		},
	}
}

// Source identity is relevant only for an incomplete same-ID reference.
// Full-key equality and same site/ID are stronger than any source metadata.
func ambiguousReferenceSource(candidate, other *upstream.Site) bool {
	if candidate == nil || other == nil || candidate.Session == nil || other.Session == nil {
		return true
	}
	if candidate.Platform != other.Platform {
		return false
	}
	first, _ := (connectionContext{upstreamSite: candidate, upstreamSession: *candidate.Session}).importCredentialSession()
	second, _ := (connectionContext{upstreamSite: other, upstreamSession: *other.Session}).importCredentialSession()
	firstAddress, secondAddress := followAddress(first.BaseURL), followAddress(second.BaseURL)
	if firstAddress == "" || secondAddress == "" {
		return true
	}
	if firstAddress != secondAddress {
		return false
	}
	// Same current endpoint and exact ID, with an unverifiable key, is enough
	// to retain it. Different login labels are not proof the actual resource
	// isn't shared (older records didn't preserve exact login identity).
	return true
}

// A local unlink leaves the main account running. Keep only business IDs
// in its history. Compare the sites' current billing addresses in one batch,
// never bringing login records into this projection.
func retainedBillingSource(a, b upstream.Site) bool {
	if a.Platform == "" || b.Platform == "" {
		return true
	}
	if a.Platform != b.Platform {
		return false
	}
	left, right := followAddress(a.BaseURL), followAddress(b.BaseURL)
	if left == "" || right == "" || left == right {
		return true
	}
	first, second := followAddress(a.ImportBaseURL()), followAddress(b.ImportBaseURL())
	return first == "" || second == "" || first == second
}

func (r *Repository) retainedBillingReferences(ctx context.Context, user, workspace string, ids []string) (map[string]bool, error) {
	held := make(map[string]bool)
	if len(ids) == 0 {
		return held, nil
	}
	rows, err := r.db.Query(ctx, `SELECT DISTINCT c.id,u.upstream_site_id=c.upstream_site_id,
	    coalesce(owner.platform,''),coalesce(owner.base_url,''),coalesce(owner.api_url,''),
	    coalesce(detached.platform,''),coalesce(detached.base_url,''),coalesce(detached.api_url,'')
	    FROM real_connections c
	    JOIN real_connection_changes u ON u.user_id=c.user_id AND u.kind='manual_unlinked'
	       AND u.old_value->>'keyId'=c.upstream_key_id
	    LEFT JOIN upstream_sites detached ON detached.user_id=u.user_id
	         AND detached.admin_account_id=u.workspace_admin_account_id AND detached.id=u.upstream_site_id
	    LEFT JOIN upstream_sites owner ON owner.user_id=c.user_id
	         AND owner.admin_account_id=c.workspace_admin_account_id AND owner.id=c.upstream_site_id
	    WHERE c.user_id=$1 AND c.workspace_admin_account_id=$2 AND c.id=ANY($3::text[])`, user, workspace, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var same bool
		var owner, detached upstream.Site
		if err = rows.Scan(&id, &same, &owner.Platform, &owner.BaseURL, &owner.APIURL, &detached.Platform, &detached.BaseURL, &detached.APIURL); err != nil {
			return nil, err
		}
		if same || retainedBillingSource(owner, detached) {
			held[id] = true
		}
	}
	return held, rows.Err()
}

func (r *Repository) ReadSharedCleanupKey(ctx context.Context, conn RealConnection, currentSite *upstream.Site) (bool, error) {
	rows, err := r.db.Query(ctx, `SELECT c.id,c.workspace_admin_account_id,c.upstream_site_id,c.upstream_key_id,c.upstream_key,
		COALESCE(s.id,''),COALESCE(s.base_url,''),COALESCE(s.api_url,''),COALESCE(s.platform,''),COALESCE(s.account,''),
		CASE WHEN c.upstream_key_id=$3 THEN s.session ELSE NULL END
		FROM real_connections c LEFT JOIN upstream_sites s ON s.id=c.upstream_site_id AND s.user_id=c.user_id AND s.admin_account_id=c.workspace_admin_account_id
		WHERE c.user_id=$1 AND c.id<>$2`, conn.UserID, conn.ID, conn.UpstreamKeyID)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, workspace, siteID, keyID, raw string
		var stored upstream.Site
		var sessionJSON []byte
		if err := rows.Scan(&id, &workspace, &siteID, &keyID, &raw, &stored.ID, &stored.BaseURL, &stored.APIURL, &stored.Platform, &stored.Account, &sessionJSON); err != nil {
			return false, err
		}
		if siteID == conn.UpstreamSiteID && keyID == conn.UpstreamKeyID {
			return true, nil
		}
		plain, err := r.box.Open(raw, secretbox.AAD("real_connections.upstream_key", conn.UserID, workspace, id))
		if err != nil {
			return false, err
		}
		if upstream.CompleteImportCredential(conn.UpstreamKey) && string(plain) == conn.UpstreamKey {
			return true, nil
		}
		if keyID == conn.UpstreamKeyID && !upstream.CompleteImportCredential(string(plain)) {
			if stored.ID == "" {
				return true, nil
			}
			stored.UserID, stored.AdminAccountID = conn.UserID, workspace
			stored.Session, err = upstream.DecodeConnectionCleanupReferenceSession(stored, sessionJSON, r.box)
			if err != nil {
				return false, err
			}
			if ambiguousReferenceSource(currentSite, &stored) {
				return true, nil
			}
		}
	}
	if err := rows.Err(); err != nil {
		return false, err
	}
	// Check after active references. A concurrent local unlink atomically
	// replaces the active row with this non-secret billing reference.
	retained, err := r.retainedBillingReferences(ctx, conn.UserID, conn.WorkspaceAdminAccountID, []string{conn.ID})
	return retained[conn.ID], err
}

// A group page may contain only one member of a shared bill. Don't offer
// destructive actions on that member after the other one was unlinked.
func (r *Repository) protectUnlinkedKeys(ctx context.Context, user, workspace string, items []RealConnection) error {
	var ids []string
	for _, c := range items {
		if c.CanDeleteRemote && c.UpstreamKeyID != "" {
			ids = append(ids, c.ID)
		}
	}
	held, err := r.retainedBillingReferences(ctx, user, workspace, ids)
	if err != nil {
		return err
	}
	for i, c := range items {
		if held[c.ID] {
			items[i].CanDeleteRemote = false
		}
	}
	return nil
}

func (r *Repository) LockCleanupSite(ctx context.Context, tx pgx.Tx, conn RealConnection) (*upstream.Site, error) {
	return upstream.LockStoredConnectionCleanupSite(ctx, tx, conn.UserID, conn.WorkspaceAdminAccountID, conn.UpstreamSiteID, r.box)
}
