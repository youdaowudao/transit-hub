package my_sites

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"transithub/backend/internal/modules/upstream"
	"transithub/backend/internal/shared/authctx"
	"transithub/backend/internal/shared/httpjson"
	"transithub/backend/internal/shared/workspacescope"
)

type ScopedConnectionStatusRepository interface {
	ReadScopedConnectionSnapshots(context.Context, string, string, ScopedConnectionScope) ([]ScopedConnectionSnapshot, error)
	ApplyScopedConnectionStatuses(context.Context, []ScopedConnectionSnapshot, map[string]string) (ScopedStatusApplyResult, error)
}

type InventoryConnectionStatusRepository interface {
	ScopedConnectionStatusRepository
	ValidateInventoryWorkspace(context.Context, workspacescope.Scope, bool) error
	ApplyInventoryConnectionStatuses(context.Context, workspacescope.Scope, bool, []ScopedConnectionSnapshot, map[string]string) (ScopedStatusApplyResult, error)
}

// Optional: legacy repositories keep their original single snapshot query.
type inventoryGroupBindingReader interface {
	ReadInventoryConnectionSnapshots(context.Context, string, string, ScopedConnectionScope) ([]ScopedConnectionSnapshot, map[string]InventoryGroupBindingMetadata, error)
}

func scopedCheckLimits(mode string) (time.Duration, time.Duration) {
	if mode == "manual" || mode == "inventory" {
		return 45 * time.Second, 10 * time.Second
	}
	return 20 * time.Second, 5 * time.Second
}
func validScopedAccountID(id string) bool {
	n, err := strconv.ParseUint(id, 10, 64)
	return err == nil && n > 0 && strconv.FormatUint(n, 10) == id
}
func fullAdminDeletionEvidence(session upstream.Session) bool {
	return session.Platform == upstream.PlatformSub2API && strings.TrimSpace(session.AdminAPIKey) == "" && strings.TrimSpace(session.AccessToken) != ""
}

func scopedAccountNotFound(err error) bool {
	var remote *upstream.RequestError
	return errors.As(err, &remote) && remote.StatusCode == http.StatusNotFound
}

// Only rows absent from the complete list and independently confirmed by
// detail in this invocation enter rows. Keep the original snapshot immutable.
type confirmedMissingEvidence struct {
	scope       workspacescope.Scope
	current     bool
	mainSession upstream.Session
	rows        map[string]ScopedConnectionSnapshot
}

func (e confirmedMissingEvidence) covers(row ScopedConnectionSnapshot) bool {
	original, ok := e.rows[row.ID]
	return ok && original == row && row.UserID == e.scope.UserID && row.WorkspaceAdminAccountID == e.scope.AdminAccountID &&
		e.mainSession.Platform == upstream.PlatformSub2API && e.mainSession.IsAuthenticated()
}

func (e confirmedMissingEvidence) coversCommitted(row ScopedConnectionSnapshot) bool {
	original := e.rows[row.ID]
	if !e.covers(original) || row.Status != ConnectionStatusMissing || row.Xmin == "" || row.Xmin == original.Xmin {
		return false
	}
	original.Status, original.Xmin = row.Status, row.Xmin
	return original == row
}

func scopedApplicable(row ScopedConnectionSnapshot) bool {
	return strings.TrimSpace(row.AdminAccountID) != "" && (row.AdminPlatform == "" || row.AdminPlatform == string(upstream.PlatformSub2API))
}
func scopedConnectionIssue(row ScopedConnectionSnapshot, issue ScopedCheckIssue) ScopedCheckIssue {
	issue.ConnectionID = row.ID
	issue.AccountID = row.AdminAccountID
	issue.AccountName = strings.TrimSpace(row.AdminAccountName)
	return issue
}
func newScopedCheckResult(workspace string, total int) ScopedCheckResult {
	return ScopedCheckResult{WorkspaceAdminAccountID: workspace, Total: total, ConfirmedConnectionIDs: []string{}, UnconfirmedConnectionIDs: []string{}, SkippedConnectionIDs: []string{}, ChangedConnectionIDs: []string{}, ConfirmedStatuses: make(map[string]string), Issues: []ScopedCheckIssue{}, CleanedConnectionIDs: []string{}}
}
func scopedRemoteCause(err error, session upstream.Session) (string, int) {
	detail := "原因无法安全确认，请查看主站响应及Hub后端检查记录"
	status := 0
	var remote *upstream.RequestError
	if errors.As(err, &remote) {
		status = remote.StatusCode
		if remote.UpstreamMessage != "" {
			detail = upstream.ImportDiagnosticHint(remote.UpstreamMessage)
		}
		if detail == "" || detail == "原因无法安全确认，请查看主站响应及Hub后端检查记录" {
			switch remote.Reason {
			case upstream.ErrorNetworkTimeout:
				detail = "读取主站资料超时"
			case upstream.ErrorNetworkUnreachable:
				detail = "Hub暂时无法连接主站"
			case upstream.ErrorTLSFailed:
				detail = "主站安全连接未能建立"
			default:
				switch remote.MessageKey {
				case upstream.ErrorInvalidResponse:
					detail = "主站返回的资料格式不正确，无法确认账号"
				case upstream.ErrorAuth:
					detail = "已有主站登录资料未通过管理员验证"
				default:
					detail = "主站未能完成本次读取，具体原因无法安全确认，请查看主站与Hub后端记录"
				}
			}
		}
	}
	if errors.Is(err, context.Canceled) {
		detail = "检查请求已取消，本次未继续保存结果"
	} else if errors.Is(err, context.DeadlineExceeded) {
		detail = "本次检查已到时限，尚未取得完整结果"
	}
	for _, secret := range []string{session.AccessToken, session.RefreshToken, session.Cookie, session.AdminAPIKey} {
		if secret != "" {
			detail = strings.ReplaceAll(detail, secret, "[已遮盖]")
		}
	}
	return detail, status
}

type scopedAccountObservation struct {
	found   bool
	visible bool
	err     error
}

// Keep the existing two-worker limit; only absent inventory candidates take this path.
func (s *Service) observeScopedAccounts(batchCtx context.Context, session upstream.Session, accountOrder []string, itemLimit time.Duration, cleanup bool) map[string]scopedAccountObservation {
	observations := make(map[string]scopedAccountObservation, len(accountOrder))
	var mu sync.Mutex
	next := 0
	var workers sync.WaitGroup
	for worker := 0; worker < 2; worker++ {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for {
				mu.Lock()
				if batchCtx.Err() != nil || next >= len(accountOrder) {
					mu.Unlock()
					return
				}
				accountID := accountOrder[next]
				next++
				mu.Unlock()
				if batchCtx.Err() != nil {
					return
				}
				itemCtx, itemCancel := context.WithTimeout(batchCtx, itemLimit)
				var observed scopedAccountObservation
				if cleanup {
					observed.found, observed.visible, observed.err = s.platformService.ReadSub2APIAdminAccountForCleanupContext(itemCtx, session, accountID)
				} else {
					observed.found, observed.err = s.platformService.ReadSub2APIAdminAccountExistenceContext(itemCtx, session, accountID)
				}
				itemCancel()
				mu.Lock()
				observations[accountID] = observed
				mu.Unlock()
			}
		}()
	}
	workers.Wait()
	return observations
}

func (s *Service) CheckScopedRealConnections(ctx context.Context, userID string, req ScopedCheckRequest) (ScopedCheckResult, error) {
	workspace, err := s.scopedWorkspace(ctx, userID, req.WorkspaceAdminAccountID)
	if err != nil {
		return ScopedCheckResult{}, err
	}
	req.SiteID = strings.TrimSpace(req.SiteID)
	if req.Mode == "inventory" {
		if req.WorkspaceCreatedAt == "" || len(req.SiteID) > 128 || req.GroupRefs != nil || req.WorkspaceWide == (req.SiteID != "") {
			return ScopedCheckResult{}, scopedInvalid("完整账号核对必须明确选择全部主站账号或一个上游站点，并提供当前工作区资料")
		}
		return s.checkConnectionInventoryForWorkspace(ctx, workspacescope.Scope{UserID: userID, AdminAccountID: workspace, CreatedAt: req.WorkspaceCreatedAt}, true, req.SiteID)
	}
	if req.WorkspaceWide || req.WorkspaceCreatedAt != "" {
		return ScopedCheckResult{}, scopedInvalid("全站范围只用于完整账号核对")
	}
	if (req.Mode != "automatic" && req.Mode != "manual") || len(req.SiteID) > 128 || (req.SiteID != "" && req.GroupRefs != nil) || (req.SiteID == "" && req.GroupRefs == nil) {
		return ScopedCheckResult{}, scopedInvalid("检查方式必须是进入检查或手动刷新，网站与当前页分组必须且只能选择一种")
	}
	return s.checkScopedForWorkspace(ctx, userID, workspace, req, nil, false)
}

func (s *Service) checkConnectionInventoryForWorkspace(ctx context.Context, scope workspacescope.Scope, current bool, siteID string) (ScopedCheckResult, error) {
	// Bound local reads as well as the explicit remote and save budgets.
	evidenceCtx, cancel := context.WithTimeout(ctx, 48*time.Second)
	defer cancel()
	repo, ok := s.connRepository.(InventoryConnectionStatusRepository)
	if !ok {
		return ScopedCheckResult{}, scopedReadFailure("主站账号核对入口", nil)
	}
	if err := repo.ValidateInventoryWorkspace(evidenceCtx, scope, current); err != nil {
		if errors.Is(err, workspacescope.ErrChanged) {
			return ScopedCheckResult{}, scopedWorkspaceMismatch()
		}
		var known *scopedRequestError
		if errors.As(err, &known) {
			return ScopedCheckResult{}, err
		}
		return ScopedCheckResult{}, scopedReadFailure("当前Sub2API工作区资料", err)
	}
	key := [2]string{scope.UserID, scope.AdminAccountID}
	s.inventoryMutex.Lock()
	if s.inventoryInFlight[key] {
		s.inventoryMutex.Unlock()
		return ScopedCheckResult{}, &scopedRequestError{Status: http.StatusConflict, Message: "这个工作区正在核对主站账号，本次没有再次请求主站", Detail: "另一轮主站账号核对正在进行，未修改主站", Next: "请等本轮结束后重试"}
	}
	if s.inventoryInFlight == nil {
		s.inventoryInFlight = make(map[[2]string]bool)
	}
	s.inventoryInFlight[key] = true
	s.inventoryMutex.Unlock()
	defer func() { s.inventoryMutex.Lock(); delete(s.inventoryInFlight, key); s.inventoryMutex.Unlock() }()
	return s.checkScopedForWorkspaceWithCleanup(evidenceCtx, ctx, scope.UserID, scope.AdminAccountID, ScopedCheckRequest{Mode: "inventory", WorkspaceAdminAccountID: scope.AdminAccountID, WorkspaceWide: siteID == "", SiteID: siteID}, &scope, current)
}

func (s *Service) checkScopedForWorkspace(ctx context.Context, userID, workspace string, req ScopedCheckRequest, inventoryScope *workspacescope.Scope, current bool) (ScopedCheckResult, error) {
	return s.checkScopedForWorkspaceWithCleanup(ctx, ctx, userID, workspace, req, inventoryScope, current)
}

func (s *Service) checkScopedForWorkspaceWithCleanup(ctx, cleanupParent context.Context, userID, workspace string, req ScopedCheckRequest, inventoryScope *workspacescope.Scope, current bool) (ScopedCheckResult, error) {
	refs, err := normalizeScopedRefs(req.GroupRefs)
	if err != nil {
		return ScopedCheckResult{}, err
	}
	repo, ok := s.connRepository.(ScopedConnectionStatusRepository)
	if !ok {
		return ScopedCheckResult{}, scopedReadFailure("本批账号对接资料", nil)
	}
	scope := ScopedConnectionScope{WorkspaceAdminAccountID: workspace, SiteID: req.SiteID, GroupRefs: refs, WorkspaceWide: req.WorkspaceWide}
	var snapshots []ScopedConnectionSnapshot
	var groupBindings map[string]InventoryGroupBindingMetadata
	if groupReader, ok := repo.(inventoryGroupBindingReader); inventoryScope != nil && s.groupObservations != nil && ok {
		snapshots, groupBindings, err = groupReader.ReadInventoryConnectionSnapshots(ctx, userID, workspace, scope)
	} else {
		snapshots, err = repo.ReadScopedConnectionSnapshots(ctx, userID, workspace, scope)
	}
	if err != nil {
		var known *scopedRequestError
		if errors.As(err, &known) {
			return ScopedCheckResult{}, err
		}
		return ScopedCheckResult{}, scopedReadFailure("本批账号对接资料", err)
	}
	result := newScopedCheckResult(workspace, len(snapshots))
	categories := make(map[string]string, len(snapshots))
	accounts := make(map[string][]ScopedConnectionSnapshot)
	accountOrder := make([]string, 0)
	for _, row := range snapshots {
		categories[row.ID] = "unconfirmed"
		if !scopedApplicable(row) || (inventoryScope != nil && row.Status != "" && row.Status != ConnectionStatusActive && row.Status != ConnectionStatusMissing) {
			categories[row.ID] = "skipped"
			detail := "这条记录没有主站账号ID，或使用其他主站平台，本次保持原状态"
			if inventoryScope != nil && scopedApplicable(row) {
				detail = "这条对接状态不适用于本次核对，本次保持原状态"
			}
			result.Issues = append(result.Issues, scopedConnectionIssue(row, ScopedCheckIssue{Step: "scope", Detail: detail, Next: "请沿原对接入口处理；本次未修改主站账号", RetryAllowed: false}))
			continue
		}
		if !validScopedAccountID(row.AdminAccountID) {
			result.Issues = append(result.Issues, scopedConnectionIssue(row, ScopedCheckIssue{Step: "account_id", Detail: "这条记录的主站账号ID格式不正确，当前仍保留上次状态", Next: "请检查对接资料中的账号ID后再刷新", RetryAllowed: false}))
			continue
		}
		if _, exists := accounts[row.AdminAccountID]; !exists {
			accountOrder = append(accountOrder, row.AdminAccountID)
		}
		accounts[row.AdminAccountID] = append(accounts[row.AdminAccountID], row)
	}
	finish := func() {
		result.ConfirmedConnectionIDs = []string{}
		result.UnconfirmedConnectionIDs = []string{}
		result.SkippedConnectionIDs = []string{}
		result.ChangedConnectionIDs = []string{}
		for _, row := range snapshots {
			switch categories[row.ID] {
			case "confirmed":
				result.ConfirmedConnectionIDs = append(result.ConfirmedConnectionIDs, row.ID)
			case "skipped":
				result.SkippedConnectionIDs = append(result.SkippedConnectionIDs, row.ID)
			case "changed":
				result.ChangedConnectionIDs = append(result.ChangedConnectionIDs, row.ID)
			default:
				result.UnconfirmedConnectionIDs = append(result.UnconfirmedConnectionIDs, row.ID)
			}
		}
	}
	if len(accountOrder) == 0 {
		finish()
		return result, nil
	}
	totalLimit, itemLimit := scopedCheckLimits(req.Mode)
	batchCtx, cancel := context.WithTimeout(ctx, totalLimit)
	defer cancel()
	session, available, readErr := s.StoredSession(batchCtx, userID, workspace)
	// StoredSession intentionally omits unauthenticated credentials. A narrow
	// fallback reads only the existing platform to preserve other-platform skips.
	if readErr == nil && !available {
		stored, err := s.repository.Get(batchCtx, userID, workspace)
		if err != nil {
			readErr = err
		} else if stored != nil && stored.Session.Platform != upstream.PlatformSub2API {
			session.Platform = stored.Session.Platform
		}
	}
	if readErr == nil && session.Platform != "" && session.Platform != upstream.PlatformSub2API {
		for _, row := range snapshots {
			categories[row.ID] = "skipped"
		}
		result.Issues = append(result.Issues, ScopedCheckIssue{Step: "session", Detail: "当前主站使用其他平台，本次没有检查或更新这些账号的本地状态", Next: "请沿原主站管理和对接入口处理，本次未修改主站账号", RetryAllowed: false})
		finish()
		return result, nil
	}
	if readErr != nil || !available || s.platformService == nil {
		detail := "已有主站登录资料不可用，本次未更新这些账号的本地状态"
		if readErr != nil {
			detail = "Hub未能读取已有主站登录资料，具体存储原因无法安全确认；本次未更新账号状态"
		}
		result.Issues = append(result.Issues, ScopedCheckIssue{Step: "session", Detail: detail, Next: "请到主站管理更新登录后再刷新；仍失败时请查看Hub后端读取记录", RetryAllowed: true})
		finish()
		return result, nil
	}
	if err := s.platformService.VerifyAdminContext(batchCtx, session); err != nil {
		detail, status := scopedRemoteCause(err, session)
		result.Issues = append(result.Issues, ScopedCheckIssue{Step: "verify", Detail: "已有主站登录资料未通过验证：" + detail + "；本次未更新这些账号的本地状态", Next: "请到主站管理更新登录后再刷新", RetryAllowed: true, HTTPStatus: status})
		finish()
		return result, nil
	}
	determined := make(map[string]string)
	cleanupRepo, capable := repo.(confirmedMissingRepository)
	evidence := confirmedMissingEvidence{mainSession: session, rows: make(map[string]ScopedConnectionSnapshot)}
	token := fullAdminDeletionEvidence(session)
	noVisibility := 0
	// Both traversal orders converge here only for a detail 404 and absence from a complete list.
	confirmAbsent := func(accountID string, listVisible bool, observed scopedAccountObservation) {
		if !token && (!listVisible || !observed.visible) {
			noVisibility += len(accounts[accountID])
			return
		}
		for _, row := range accounts[accountID] {
			if !token && !capable {
				result.Issues = append(result.Issues, scopedConnectionIssue(row, ScopedCheckIssue{Step: "save", Detail: "Hub 无法在保存时复核本轮主站账号和登录资料，已保留这条对接。", Next: "请维护人员检查后端清理配置后重新核对", RetryAllowed: true}))
				continue
			}
			evidence.rows[row.ID] = row
			determined[row.ID] = ConnectionStatusMissing
		}
	}
	var groupInventory map[string]upstream.Sub2APIAccountGroupObservation
	if inventoryScope != nil {
		ids, groups, listVisible, listErr := s.platformService.ListSub2APIAdminAccountsForCleanupContext(batchCtx, session, groupBindings != nil)
		groupInventory = groups
		if listErr == nil {
			listErr = batchCtx.Err()
		}
		if listErr != nil {
			detail, status := scopedRemoteCause(listErr, session)
			result.Issues = append(result.Issues, ScopedCheckIssue{Step: "inventory", Detail: "完整主站账号名单未能读取完成：" + detail + "；本次未更新账号状态", Next: "请稍后手动核对，并检查主站的账号列表是否能正常打开", RetryAllowed: true, HTTPStatus: status})
			finish()
			return result, nil
		}
		pendingMissing := make([]string, 0)
		for _, accountID := range accountOrder {
			if _, exists := ids[accountID]; exists {
				for _, row := range accounts[accountID] {
					determined[row.ID] = ConnectionStatusActive
				}
			} else if token || listVisible {
				pendingMissing = append(pendingMissing, accountID)
			} else {
				noVisibility += len(accounts[accountID])
			}
		}
		observations := s.observeScopedAccounts(batchCtx, session, pendingMissing, itemLimit, true)
		for _, accountID := range pendingMissing {
			observation, completed := observations[accountID]
			if completed && scopedAccountNotFound(observation.err) {
				confirmAbsent(accountID, listVisible, observation)
				continue
			}
			detail, status := scopedRemoteCause(observation.err, session)
			if completed && observation.found && observation.err == nil {
				detail = "完整名单没有这个账号，但主站账号详情仍能读取，两个检查结果不一致"
			} else if !completed {
				detail, status = scopedRemoteCause(context.DeadlineExceeded, session)
			}
			for _, row := range accounts[accountID] {
				result.Issues = append(result.Issues, scopedConnectionIssue(row, ScopedCheckIssue{Step: "detail", Detail: "本次没有确认这个账号已删除，原对接保留。" + detail, Next: "请检查主站管理员登录和账号列表后重新核对", RetryAllowed: true, HTTPStatus: status}))
			}
		}
	} else {
		observations := s.observeScopedAccounts(batchCtx, session, accountOrder, itemLimit, req.Mode == "manual")
		pendingMissing := make([]string, 0)
		for _, accountID := range accountOrder {
			observed, completed := observations[accountID]
			if completed && observed.err == nil && observed.found {
				for _, row := range accounts[accountID] {
					determined[row.ID] = ConnectionStatusActive
				}
				continue
			}
			if completed && scopedAccountNotFound(observed.err) {
				if req.Mode == "manual" {
					pendingMissing = append(pendingMissing, accountID)
				} else {
					for _, row := range accounts[accountID] {
						result.Issues = append(result.Issues, scopedConnectionIssue(row, ScopedCheckIssue{Step: "detail", Detail: "主站暂时查不到这个账号，尚不能确认是否已删除，当前仍保留上次状态", Next: "请点击刷新进一步核对；本次未创建或删除账号", RetryAllowed: true, HTTPStatus: http.StatusNotFound}))
					}
				}
				continue
			}
			cause := observed.err
			if !completed {
				cause = batchCtx.Err()
				if cause == nil {
					cause = context.DeadlineExceeded
				}
			}
			detail, status := scopedRemoteCause(cause, session)
			for _, row := range accounts[accountID] {
				result.Issues = append(result.Issues, scopedConnectionIssue(row, ScopedCheckIssue{Step: "detail", Detail: "读取主站账号时未能确认：" + detail + "；仍保留上次状态", Next: "请稍后刷新，并检查主站账号详情是否能正常打开", RetryAllowed: true, HTTPStatus: status}))
			}
		}
		if len(pendingMissing) > 0 {
			ids, _, listVisible, listErr := s.platformService.ListSub2APIAdminAccountsForCleanupContext(batchCtx, session, false)
			if listErr == nil {
				listErr = batchCtx.Err()
			}
			for _, accountID := range pendingMissing {
				if listErr == nil {
					if _, exists := ids[accountID]; !exists {
						confirmAbsent(accountID, listVisible, observations[accountID])
						continue
					}
					for _, row := range accounts[accountID] {
						determined[row.ID] = ConnectionStatusActive
					}
				} else {
					detail, status := scopedRemoteCause(listErr, session)
					for _, row := range accounts[accountID] {
						result.Issues = append(result.Issues, scopedConnectionIssue(row, ScopedCheckIssue{Step: "inventory", Detail: "进一步核对这个账号是否已删除时，完整账号列表未能读取完成：" + detail + "；删除状态未更新", Next: "请稍后刷新，并检查主站的账号列表是否能正常打开", RetryAllowed: true, HTTPStatus: status}))
					}
				}
			}
		}
	}
	if noVisibility > 0 {
		result.Issues = append(result.Issues, ScopedCheckIssue{Step: "inventory", Detail: "主站没有提供完整的账号可见范围证明，已保留 " + strconv.Itoa(noVisibility) + " 条对接。", Next: "请维护人员检查主站版本和代理设置，下次核对会重试。", RetryAllowed: true})
	}
	// The batch deadline can retain established results; a canceled client cannot.
	if ctx.Err() != nil || len(determined) == 0 {
		if inventoryScope != nil && ctx.Err() != nil {
			result.Issues = append(result.Issues, ScopedCheckIssue{Step: "save", Detail: "本次核对已取消或超时，尚未开始保存账号状态", Next: "请重新读取本地对接并手动核对", RetryAllowed: true})
		}
		finish()
		return result, nil
	}
	saveCtx, saveCancel := context.WithTimeout(ctx, 3*time.Second)
	defer saveCancel()
	var applied ScopedStatusApplyResult
	var saveErr error
	cleanupScope := inventoryScope
	if len(evidence.rows) > 0 && capable {
		if cleanupScope == nil {
			evidence.scope, saveErr = cleanupRepo.CaptureCleanupWorkspace(saveCtx, userID, workspace)
			evidence.current = true
			cleanupScope = &evidence.scope
		} else {
			evidence.scope, evidence.current = *cleanupScope, current
		}
		if saveErr == nil {
			applied, saveErr = cleanupRepo.ApplyConfirmedMissingStatuses(saveCtx, evidence, snapshots, determined)
		}
	} else if inventoryScope != nil {
		applied, saveErr = repo.(InventoryConnectionStatusRepository).ApplyInventoryConnectionStatuses(saveCtx, *inventoryScope, current, snapshots, determined)
	} else {
		applied, saveErr = repo.ApplyScopedConnectionStatuses(saveCtx, snapshots, determined)
	}
	saveCancel()
	for _, id := range applied.ChangedConnectionIDs {
		categories[id] = "changed"
		for _, row := range snapshots {
			if row.ID == id {
				result.Issues = append(result.Issues, scopedConnectionIssue(row, ScopedCheckIssue{Step: "changed", Detail: "账号的关联资料在检查期间发生变化，本次结果没有覆盖它", Next: "请刷新查看最新记录", RetryAllowed: true}))
				break
			}
		}
	}
	if saveErr != nil {
		if cleanupScope != nil && errors.Is(saveErr, workspacescope.ErrChanged) {
			finish()
			return result, scopedWorkspaceMismatch()
		}
		var storage *ScopedStorageError
		uncertain := errors.As(saveErr, &storage) && storage.Uncertain
		result.StorageUncertain = uncertain
		message := "主站检查已返回，但Hub保存本地账号状态失败并已回滚"
		detail := "具体数据库原因无法安全确认，旧状态保持；本次未修改主站账号"
		next := "请查看Hub后端保存记录，确认数据库恢复后再刷新重试"
		status := http.StatusInternalServerError
		if uncertain {
			message = "主站检查已返回，但Hub保存本地账号状态结果尚未确认"
			detail = "提交后的实际保存结果无法安全确认，本次未修改主站账号"
			next = "请先刷新读取本地记录，并查看Hub后端保存记录；不要自动重复检查"
			status = http.StatusServiceUnavailable
		}
		result.Issues = append(result.Issues, ScopedCheckIssue{Step: "save", Detail: message + "：" + detail, Next: next, RetryAllowed: !uncertain})
		finish()
		return result, &scopedRequestError{Status: status, Message: message, Detail: detail, Next: next, Cause: saveErr}
	}
	for _, id := range applied.ConfirmedConnectionIDs {
		categories[id] = "confirmed"
		result.ConfirmedStatuses[id] = determined[id]
	}
	if inventoryScope != nil && groupBindings != nil {
		// Only use this same inventory's rows confirmed by the original
		// successful xmin-checked state transaction. Retired, missing or
		// changed rows must not become notification candidates.
		var bindings []RealConnection
		for _, row := range snapshots {
			meta, ok := groupBindings[row.ID]
			if !ok || categories[row.ID] != "confirmed" || result.ConfirmedStatuses[row.ID] != ConnectionStatusActive ||
				(row.Status != "" && row.Status != ConnectionStatusActive) {
				continue
			}
			bindings = append(bindings, RealConnection{
				ID: row.ID, UserID: row.UserID, WorkspaceAdminAccountID: row.WorkspaceAdminAccountID,
				UpstreamSiteID: row.UpstreamSiteID, UpstreamKeyID: meta.UpstreamKeyID, UpstreamPlatform: meta.UpstreamPlatform,
				AdminAccountID: row.AdminAccountID, AdminPlatform: row.AdminPlatform, AdminAccountName: row.AdminAccountName, Status: ConnectionStatusActive,
			})
		}
		result.NewAPIGroupRegistration = s.NotifyNewAPIGroupRegistration(batchCtx, userID, workspace, session, bindings, groupInventory, nil)
	}
	if cleanupScope != nil && len(applied.ConfirmedMissingSnapshots) > 0 {
		s.cleanupConfirmedMissingConnections(cleanupParent, evidence, applied.ConfirmedMissingSnapshots, &result)
	}
	finish()
	return result, nil
}
func (h *Handler) checkScopedRealConnections(w http.ResponseWriter, r *http.Request) {
	userID, ok := authctx.UserID(r.Context())
	if !ok {
		httpjson.WriteError(w, http.StatusUnauthorized, "auth.errors.unauthorized")
		return
	}
	var req ScopedCheckRequest
	if err := decodeScopedBody(w, r, &req); err != nil {
		writeScopedError(w, err)
		return
	}
	result, err := h.service.CheckScopedRealConnections(r.Context(), userID, req)
	if err != nil {
		var known *scopedRequestError
		if errors.As(err, &known) && result.WorkspaceAdminAccountID != "" {
			httpjson.Write(w, known.Status, struct {
				ScopedCheckResult
				Message string `json:"message"`
				Detail  string `json:"detail"`
				Next    string `json:"next"`
			}{result, known.Message, known.Detail, known.Next})
			return
		}
		writeScopedError(w, err)
		return
	}
	httpjson.Write(w, http.StatusOK, result)
}
