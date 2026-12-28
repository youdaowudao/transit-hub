package my_sites

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"time"

	"transithub/backend/internal/modules/upstream"
)

const errorImportCredentialMismatch = "admin.mySites.errors.importCredentialMismatch"

// Credential replacement is an explicit main-site operation protected by the
// same account/workspace lease as other health-driven main-site writes.
type ManagedAccountCredentialChanger interface {
	ChangeManagedSub2APIAccountCredential(context.Context, string, string, upstream.Session, upstream.Sub2APIImportConfiguration, upstream.ProbeCredential, upstream.ProbeCredential, func(context.Context) error) (ManagedAccountCredentialChangeResult, error)
}

// ManagedCredentialChangeError carries only a predetermined safe description
// from the main-site mutation guard. It never contains either credential.
type ManagedCredentialChangeError struct{ Detail string }

func (e *ManagedCredentialChangeError) Error() string {
	return "main-site credential change not confirmed"
}
func (e *ManagedCredentialChangeError) SafeImportDetail() string { return e.Detail }

type ManagedAccountCredentialChangeResult struct {
	Configuration     upstream.Sub2APIImportConfiguration
	Confirmed         bool
	OriginalUnchanged bool // only a proven no-send/rejection and exact original readback
}

func (s *Service) SetManagedAccountCredentialChanger(changer ManagedAccountCredentialChanger) {
	s.managedCredentialChanger = changer
}

func (req *RealConnectRequest) normalizeReuse() {
	req.UpstreamKeyID = strings.TrimSpace(req.UpstreamKeyID)
	req.AdminGroupID = strings.TrimSpace(req.AdminGroupID)
	req.AdminResourceID = strings.TrimSpace(req.AdminResourceID)
}
func (req RealConnectRequest) reusesKey() bool     { return req.UpstreamKeyID != "" }
func (req RealConnectRequest) reusesAccount() bool { return req.AdminResourceID != "" }
func (req RealConnectRequest) provisioningMode() string {
	switch {
	case req.VerifyByRequest, req.reusesKey() && req.reusesAccount():
		return ProvisioningModeExisting
	case req.reusesKey():
		return ProvisioningModeManagedAccount
	case req.reusesAccount():
		return ProvisioningModeManagedKey
	default:
		return ProvisioningModeManaged
	}
}

func (s *Service) checkReusableAccountFree(ctx context.Context, user, workspace, id string) error {
	// An unresolved/missing record remains an association until it is
	// actually removed. In particular don't infer ownership from names.
	if s.connRepository == nil {
		return importInvalid(ErrorRequest, "Hub 无法读取已有对接，请查看 Hub 后端记录。")
	}
	read := s.connRepository.ListRealConnections
	if r, ok := s.connRepository.(*Repository); ok {
		read = r.ListRealConnectionMetadata
	}
	connections, err := read(ctx, user, workspace)
	if err != nil {
		return importInvalid(ErrorRequest, "Hub 未能确认主站账号的已有对接，请刷新对接列表并查看 Hub 后端读取记录。")
	}
	for _, conn := range connections {
		if conn.AdminAccountID == id {
			return importInvalid(ErrorConnectionExists, "所选主站账号已被另一条对接登记（含旧待清理记录）。请核对已有登记，仅解除确认不再使用的本地对接。")
		}
	}
	return nil
}

// Read the exact selected group on the same import session used by the
// selection list. NewAPI's full value comes from its ID-specific endpoint.
func (s *Service) readReusableImportKey(ctx context.Context, c connectionContext, groupID, id string) (string, error) {
	session, opts := c.importCredentialSession()
	if session.Platform == upstream.PlatformSub2API {
		item, err := s.platformService.ReadImportSub2APIKeyContext(ctx, session, id, opts)
		if err != nil {
			return "", reusableSelectionFailure(err, "upstream", "读取上游 Key 完整内容时失败", "本次未创建或修改资源。请核对所选 Key 编号、分组及读取完整 Key 的权限，然后刷新重新选择。", http.StatusBadRequest)
		}
		if item.GroupID != groupID {
			return "", importInvalid(ErrorRequest, "所选上游 Key 当前不属于这个分组；请核对上游 Key 分组后刷新重新选择")
		}
		return item.Key, nil
	}
	if session.Platform != upstream.PlatformNewAPI {
		return "", requestError(ErrorRequest)
	}
	keys, err := s.platformService.ListImportUpstreamCredentialsContext(ctx, session, opts)
	if err != nil {
		return "", reusableSelectionFailure(err, "upstream", "读取上游 Key 列表时失败", "本次未创建或修改资源。请核对上游登录及列表查询权限，然后刷新重新选择。", http.StatusBadRequest)
	}
	matches := 0
	for _, item := range keys {
		if item.ID == id {
			matches++
			if item.GroupID != groupID {
				return "", importInvalid(ErrorRequest, "所选上游 Key 在导入 API 地址中不属当前分组，请核对 API 地址和上游 Key 后刷新重新选择")
			}
		}
	}
	if matches != 1 {
		return "", importInvalid(ErrorRequest, "导入 API 地址中无法确认所选 Key 编号唯一存在；请核对 API 地址并刷新重新选择")
	}
	value, err := s.platformService.ReadImportUpstreamCredentialContext(ctx, session, id, opts)
	if err != nil {
		return "", reusableSelectionFailure(err, "upstream", "读取上游 Key 完整内容时失败", "本次未创建或修改资源。请核对所选 Key 编号及读取完整 Key 的权限，然后刷新重新选择。", http.StatusBadRequest)
	}
	return value, nil
}

func reusableSelectionFailure(err error, target, step, detail string, status int) error {
	var existing *ImportFailure
	if errors.As(err, &existing) {
		return existing
	}
	var remote *upstream.RequestError
	if !errors.As(err, &remote) && !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	message := ErrorImportConfigurationUnavailable
	if target == "upstream" {
		message = ErrorImportUpstreamKeyFailed
	}
	if remote == nil {
		if errors.Is(err, context.Canceled) {
			step += "。请求已取消"
		} else {
			step += "。请求等待超时"
		}
	}
	failure := importFailure(message, "validation", target, "not_needed", status, err)
	failure.Diagnostics[0] = newImportDiagnostic("validation", target, message, err, step+"。"+reuseDiagnosticDetail(err, detail))
	return failure
}

func (s *Service) lockReusableImportKey(ctx context.Context, user string, c connectionContext, req RealConnectRequest) (upstream.ImportCredential, func(), error) {
	value, err := s.readReusableImportKey(ctx, c, req.UpstreamGroupID, req.UpstreamKeyID)
	if err != nil {
		return upstream.ImportCredential{}, nil, err
	}
	release, err := s.tryBeginConnectionKeyUse(user, value)
	if err != nil {
		return upstream.ImportCredential{}, nil, err
	}
	rechecked, err := s.readReusableImportKey(ctx, c, req.UpstreamGroupID, req.UpstreamKeyID)
	if err != nil || rechecked != value {
		release()
		if err == nil {
			err = importInvalid(ErrorRequest, "所选 Key 在本次核对期间已经变化，本次未创建或修改任何资源；请刷新后重新选择")
		}
		return upstream.ImportCredential{}, nil, err
	}
	return upstream.ImportCredential{ID: req.UpstreamKeyID, Key: value}, release, nil
}

// Full export references the actual selected account, with no fallback to
// an old directory URL or a masked credential field.
func (s *Service) readReusableAccount(ctx context.Context, c connectionContext, req RealConnectRequest) (upstream.Sub2APIImportConfiguration, upstream.ProbeCredential, error) {
	_, _, _, err := s.resolveExistingAdminResource(ctx, c.state, req.AdminGroupID, req.AdminResourceID)
	if err != nil {
		diagnosed := reusableSelectionFailure(err, "main", "读取主站已有账号及分组时失败", "本次未创建资源。请检查主站管理员分组与账号列表权限后重新选择。", http.StatusBadRequest)
		var failure *ImportFailure
		if errors.As(diagnosed, &failure) {
			return upstream.Sub2APIImportConfiguration{}, upstream.ProbeCredential{}, failure
		}
		return upstream.Sub2APIImportConfiguration{}, upstream.ProbeCredential{}, importInvalid(ErrorRequest, "主站所选账号不在当前已读分组，或无法确认实际归属；请刷新主站账号列表并重新选择")
	}
	observed, err := s.platformService.ReadSub2APIImportConfigurationContext(ctx, c.state.Session, req.AdminResourceID)
	if err != nil {
		return observed, upstream.ProbeCredential{}, reusableSelectionFailure(err, "main", "读取主站已有账号配置时失败", "本次未创建或修改资源。请检查主站选中账号详情后重新选择。", http.StatusBadRequest)
	}
	if observed.ID != req.AdminResourceID || observed.Type != "apikey" || (c.groupType != "" && observed.Platform != c.groupType) {
		return observed, upstream.ProbeCredential{}, importInvalid(ErrorRequest, "所选账号不是同平台 API Key 账号；本次未修改任何账号，请重新选择")
	}
	matched := false
	for _, g := range observed.Groups {
		if g.ID == req.AdminGroupID {
			matched = true
		}
	}
	if !matched {
		return observed, upstream.ProbeCredential{}, importInvalid(ErrorRequest, "主站账号实际分组与所选分组不同；请刷新后重新选择")
	}
	original, err := s.platformService.ReadSub2APIImportAccountCredentialContext(ctx, c.state.Session, observed)
	if err != nil {
		failure := importFailure(ErrorImportConfigurationUnavailable, "validation", "main", "not_needed", http.StatusBadRequest, err)
		failure.Diagnostics[0] = newImportDiagnostic("validation", "main", failure.Message, err, reusableAccountCredentialDetail(err)+"本次未创建或修改资源。")
		return observed, original, failure
	}
	return observed, original, nil
}

func reusableAccountCredentialDetail(err error) string {
	switch upstream.ProbeCredentialReason(err) {
	case upstream.ReasonExportUnavailable:
		return "主站账号单项导出接口未取得可用响应，具体原因未确认。请核对主站是否支持该接口、管理员导出权限及请求记录。"
	case upstream.ReasonCredentialsRedacted:
		return "主站导出的 Key 缺失或仍为脱敏内容。请检查主站管理员导出权限。"
	case upstream.ReasonBaseURLUnavailable:
		return "所选主站账号导出缺少实际的上游地址。请核对主站账号的上游地址。"
	default:
		return "主站未能确认已有账号的身份、完整上游地址和 Key。请检查主站账号详情及管理员导出权限。"
	}
}

func sameImportCredential(a, b upstream.ProbeCredential) bool {
	return a.BaseURL == b.BaseURL && a.Key == b.Key
}

func importCredentialMismatchDetail(original, selected upstream.ProbeCredential, accountID, keyID string, keysMatch bool) string {
	address := "API 地址一致（" + importComparisonAddress(original.BaseURL, original.Key, selected.Key) + "）。"
	next := "请核对账号正在使用的 Key 后重新选择。"
	if original.BaseURL != selected.BaseURL {
		mainAddress := importComparisonAddress(original.BaseURL, original.Key, selected.Key)
		selectedAddress := importComparisonAddress(selected.BaseURL, original.Key, selected.Key)
		address = "API 地址不同。主站 " + mainAddress + "，所选上游 " + selectedAddress + "。"
		if mainAddress == selectedAddress {
			address += "完整地址的写法不同。"
		}
		next = "请到主站账号和上游站点的编辑页核对实际 API 地址后重新选择。"
	}
	keyStatus := "Key 内容不同。"
	if original.Key == selected.Key {
		keyStatus = "Key 内容一致。"
	} else if keysMatch {
		keyStatus = "Key 仅有 sk- 前缀差异。"
	}
	return fmt.Sprintf("%s主站账号 #%s 的 Key %s。所选上游 Key #%s %s。%s主站账号和上游 Key 均未修改。%s",
		address, accountID, importComparisonKeyPreview(original.Key), keyID, importComparisonKeyPreview(selected.Key), keyStatus, next)
}

func importComparisonAddress(value string, keys ...string) string {
	parsed, err := url.Parse(value)
	if err != nil || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return "（地址已隐藏）"
	}
	address := parsed.Scheme + "://" + parsed.Host
	if len(address) > 96 {
		return "（地址已隐藏）"
	}
	for _, key := range keys {
		if key != "" && strings.Contains(address, key) {
			return "（地址已隐藏）"
		}
	}
	return address
}

func importComparisonKeyPreview(key string) string {
	prefix := "无 sk- 前缀"
	if strings.HasPrefix(key, "sk-") {
		prefix = "有 sk- 前缀"
	}
	preview := "****"
	if strings.IndexFunc(key, func(r rune) bool { return r < '!' || r > '~' }) < 0 {
		preview = safeCredentialPreview(key)
	}
	return "（脱敏，" + prefix + "）" + preview
}

// Reuse doesn't accept a changed workspace/login or site after selection.
func (s *Service) verifyReuseSource(ctx context.Context, user, workspace string, c connectionContext, req RealConnectRequest, sourceURL string) error {
	current, err := s.currentAdminAccountID(ctx, user)
	if err != nil {
		return importInvalid(ErrorRequest, "Hub 无法读取当前工作区。本次关联未继续，请查看 Hub 后端读取记录并重新打开导入窗口。")
	}
	if current != workspace {
		return importInvalid(ErrorRequest, "当前工作区已变化。本次关联未继续，请重新打开导入窗口核对实际资源。")
	}
	live, available, err := s.StoredSession(ctx, user, workspace)
	if err != nil || !available {
		return importInvalid(ErrorRequest, "主站登录资料无法读取。本次关联未继续，请重新打开导入窗口核对实际资源。")
	}
	if !reflect.DeepEqual(live, c.state.Session) {
		return importInvalid(ErrorRequest, "主站登录资料已变化。本次关联未继续，请重新打开导入窗口核对实际资源。")
	}
	site, err := s.upstreamLookup.GetSite(ctx, req.UpstreamSiteID)
	if err != nil || site == nil {
		return importInvalid(ErrorRequest, "Hub 无法读取当前上游站点资料。本次关联未继续，请刷新上游并查看 Hub 后端读取记录。")
	}
	if site.UserID != user || site.AdminAccountID != workspace || site.Session == nil || site.Platform != c.upstreamSite.Platform || site.ImportBaseURL() != sourceURL || !reflect.DeepEqual(*site.Session, c.upstreamSession) {
		return importInvalid(ErrorRequest, "上游站点地址、登录资料或所属工作区已变化；本次关联未继续，请刷新上游并核对实际资源")
	}
	if _, err := resolveImportSourceGroup(site, req.UpstreamGroupID); err != nil {
		return err
	}
	return nil
}

func (s *Service) connectReusedAccount(ctx context.Context, user, workspace string, c connectionContext, req RealConnectRequest, operationID, connID, resourceName, sourceURL string) (RealConnectResponse, error) {
	releaseAccount, err := s.tryBeginConnectionAdminUse(user, workspace, req.AdminResourceID)
	if err != nil {
		return RealConnectResponse{}, err
	}
	defer releaseAccount()
	if err = s.checkReusableAccountFree(ctx, user, workspace, req.AdminResourceID); err != nil {
		return RealConnectResponse{}, importValidationFailure(importInvalid(err.Error(), reuseDiagnosticDetail(err, "本次未创建或修改资源。请按具体原因处理后重试。")))
	}
	observed, original, err := s.readReusableAccount(ctx, c, req)
	if err != nil {
		return RealConnectResponse{}, importValidationFailure(err)
	}
	c.groupType = observed.Platform
	if _, _, err = s.resolveAdminGroups(ctx, c.state, importedGroupIDs(observed)); err != nil {
		diagnosed := reusableSelectionFailure(err, "main", "读取主站账号所属分组时失败", "本次未创建或修改资源。请刷新主站账号列表并检查权限后重试。", http.StatusBadRequest)
		var failure *ImportFailure
		if errors.As(diagnosed, &failure) {
			return RealConnectResponse{}, failure
		}
		return RealConnectResponse{}, importValidationFailure(importInvalid(ErrorRequest, "所选主站账号的真实分组无法确认，本次未创建或修改资源。请刷新主站账号列表后重试。"))
	}
	if !req.reusesKey() && !req.ReplaceAdminCredential {
		return RealConnectResponse{}, importValidationFailure(importInvalid(ErrorRequest, "新建 Key 并沿用已有账号会替换该账号的上游地址和 Key；请确认后再提交，本次未创建资源或修改主站"))
	}
	if !req.reusesKey() && s.managedCredentialChanger == nil {
		return RealConnectResponse{}, importValidationFailure(importInvalid(ErrorRequest, "Hub 当前未接入已有账号凭据修改功能；本次未创建资源，请联系维护者检查启动配置"))
	}
	if err = s.verifyReuseSource(ctx, user, workspace, c, req, sourceURL); err != nil {
		return RealConnectResponse{}, importValidationFailure(err)
	}

	var credential upstream.ImportCredential
	if req.reusesKey() {
		var release func()
		credential, release, err = s.lockReusableImportKey(ctx, user, c, req)
		if err != nil {
			return RealConnectResponse{}, importValidationFailure(err)
		}
		defer release()
	} else {
		credential, err = s.createManagedImportCredential(ctx, c, resourceName, req.UpstreamGroupID)
		if err != nil {
			return RealConnectResponse{}, err
		}
	}
	replacement := upstream.ProbeCredential{BaseURL: sourceURL, Key: credential.Key}
	keysMatch := original.Key == replacement.Key
	if req.reusesKey() && c.upstreamSite.Platform == upstream.PlatformNewAPI && c.upstreamSession.Platform == upstream.PlatformNewAPI {
		// New API copies the visible Key with sk- prepended. Its Key endpoint returns the stored value.
		unpadded, copied := strings.CutPrefix(original.Key, "sk-")
		keysMatch = keysMatch || (copied && unpadded != "" && !strings.HasPrefix(replacement.Key, "sk-") && unpadded == replacement.Key)
	}
	changed := original.BaseURL != replacement.BaseURL || !keysMatch
	pending := func(cause error, message, stage, target, detail string) *ImportFailure {
		f := importFailure(message, stage, target, "retained", http.StatusConflict, cause)
		f.AdminResourceID, f.UpstreamKeyID, f.UpstreamResourceName = req.AdminResourceID, credential.ID, resourceName
		f.Diagnostics[0] = newImportDiagnostic(stage, target, f.Message, cause, reuseDiagnosticDetail(cause, detail, original.Key, replacement.Key))
		return f
	}
	guard := func(cctx context.Context) error {
		if err := s.verifyReuseSource(cctx, user, workspace, c, req, sourceURL); err != nil {
			return err
		}
		return s.checkReusableAccountFree(cctx, user, workspace, req.AdminResourceID)
	}
	if changed {
		if !req.ReplaceAdminCredential {
			detail := importCredentialMismatchDetail(original, replacement, observed.ID, credential.ID, keysMatch)
			return RealConnectResponse{}, importValidationFailure(importInvalid(errorImportCredentialMismatch, detail))
		}
		if s.managedCredentialChanger == nil {
			return RealConnectResponse{}, importValidationFailure(importInvalid(ErrorRequest, "Hub 当前未接入已有账号凭据修改功能；本次未修改资源，请联系维护者检查启动配置"))
		}
		result, changeErr := s.managedCredentialChanger.ChangeManagedSub2APIAccountCredential(ctx, user, workspace, c.state.Session, observed, original, replacement, guard)
		if changeErr != nil || !result.Confirmed {
			message, stage, target := ErrorImportConfigurationUnavailable, "configuration_check", "main"
			var local *importValidationError
			if errors.As(changeErr, &local) {
				message, stage, target = ErrorRequest, "validation", "local"
			}
			f := pending(changeErr, message, stage, target, "主站已有账号的上游地址与 Key 修改未确认。账号和 Key 均保留，本地关联未保存。请在主站核对实际地址与 Key 后使用已有资源绑定，不要重复新建或自动恢复旧凭据。")
			if result.OriginalUnchanged {
				f.Diagnostics[0] = newImportDiagnostic(stage, target, f.Message, changeErr, reuseDiagnosticDetail(changeErr, "本次凭据更换未完成，原账号保留，已确认本次没有修改原凭据。请按具体原因处理。", original.Key, replacement.Key))
				if !req.reusesKey() {
					s.cleanupImportKey(ctx, c, credential.ID, f)
				} else {
					f.Cleanup = "not_needed"
					f.RetryAllowed = true
					f.StatusCode = http.StatusBadGateway
					f.AdminResourceID, f.UpstreamKeyID, f.UpstreamResourceName = "", "", ""
				}
			}
			return RealConnectResponse{}, f
		}
		observed = result.Configuration
	} else {
		// The original account may have changed during Key selection. Reconfirm
		// the exact account and credentials without issuing any write.
		latest, err := s.platformService.ReadSub2APIImportConfigurationContext(ctx, c.state.Session, req.AdminResourceID)
		if err != nil {
			return RealConnectResponse{}, pending(err, ErrorImportConfigurationUnavailable, "configuration_check", "main", "主站账号的实际配置无法重新确认。本次未修改已有资源，关联未保存，请刷新后再选择。")
		}
		currentCred, err := s.platformService.ReadSub2APIImportAccountCredentialContext(ctx, c.state.Session, latest)
		if err != nil {
			return RealConnectResponse{}, pending(err, ErrorImportConfigurationUnavailable, "configuration_check", "main", reusableAccountCredentialDetail(err)+"本次未修改已有资源，关联未保存，请核对后再选择。")
		}
		if !sameImportCredential(currentCred, original) || latest.Type != "apikey" || latest.Platform != observed.Platform || !equalImportIDSets(importedGroupIDs(latest), importedGroupIDs(observed)) {
			return RealConnectResponse{}, pending(nil, ErrorImportConfigurationUnavailable, "configuration_check", "main", "主站账号凭据、类型、平台或所属分组在核对时已变化，未保存关联。请刷新后再选择。")
		}
		observed = latest
	}
	// Once the remote change is confirmed, a new scheduler registration can
	// describe that exact change. Resolve it under the transaction's account lock.
	finalGuard := guard
	if _, pg := s.connRepository.(*Repository); pg {
		finalGuard = func(ctx context.Context) error { return s.verifyReuseSource(ctx, user, workspace, c, req, sourceURL) }
	}
	if err = finalGuard(ctx); err != nil {
		return RealConnectResponse{}, pending(err, ErrorImportPersistenceFailed, "persistence", "local", "保存关联前的核对未通过。账号和 Key 保留，关联未保存，请核对已有资源。")
	}
	ids, names, err := s.resolveAdminGroups(ctx, c.state, importedGroupIDs(observed))
	if err != nil {
		return RealConnectResponse{}, pending(err, ErrorImportConfigurationUnavailable, "configuration_check", "main", "无法确认已有主站账号的真实分组。账号和 Key 保留，关联未保存，请核对主站分组后使用已有资源绑定。")
	}
	// Recheck the source group name for the local mapping (no old cached
	// ownership assumptions are reused).
	site, readErr := s.upstreamLookup.GetSite(ctx, req.UpstreamSiteID)
	if readErr != nil || site == nil {
		return RealConnectResponse{}, pending(readErr, ErrorImportPersistenceFailed, "persistence", "local", "Hub 未读到上游分组资料，关联未保存。账号和 Key 保留，请刷新并核对已有资源。")
	}
	group, err := resolveImportSourceGroup(site, req.UpstreamGroupID)
	if err != nil {
		return RealConnectResponse{}, pending(err, ErrorImportPersistenceFailed, "persistence", "local", "上游分组未能确认，关联未保存。账号和 Key 保留，请刷新并核对已有资源。")
	}
	conn := RealConnection{ID: connID, UserID: user, WorkspaceAdminAccountID: workspace, UpstreamSiteID: req.UpstreamSiteID, UpstreamGroupID: req.UpstreamGroupID, UpstreamGroupName: group.Name, UpstreamKeyID: credential.ID, UpstreamKey: credential.Key, AdminAccountID: observed.ID, AdminAccountName: observed.Name, OwnGroupIDs: ids, OwnGroupNames: names, GroupType: observed.Platform, ProvisioningMode: req.provisioningMode(), Status: ConnectionStatusActive, UpstreamPlatform: string(c.upstreamSession.Platform), AdminPlatform: string(c.state.Session.Platform), PricingMappingEnabled: addToPricingMapping(req.AddToPricingMapping), OperationID: operationID, CreatedAt: time.Now().Format(time.RFC3339)}
	if err = s.persistImportedConnection(ctx, &conn); err != nil {
		f := importFailure(ErrorImportPersistencePending, "persistence", "local", "retained", http.StatusConflict, err)
		f.AdminResourceID, f.UpstreamKeyID, f.UpstreamResourceName = observed.ID, credential.ID, resourceName
		f.Diagnostics[0] = newImportDiagnostic("persistence", "local", f.Message, err, "本地关联保存未确认；已有主站账号和 Key 保留，请核对本地对接及主站实际凭据后，使用已有资源绑定，不要重复新建")
		if errors.Is(err, requestError(ErrorConnectionExists)) {
			f.Diagnostics[0].Detail = "该主站账号已有不同的对接，已保留账号和 Key，请核对已登记的上游站点和 Key 编号。"
		}
		return RealConnectResponse{}, f
	}
	configuration := configurationSummary(observed, "current")
	return RealConnectResponse{Connection: publicRealConnection(conn), WorkspaceAdminAccountID: workspace, ConfigurationStatus: "confirmed", Configuration: &configuration}, nil
}

func reuseDiagnosticDetail(cause error, detail string, secrets ...string) string {
	var remote *upstream.RequestError
	if errors.As(cause, &remote) {
		hint := upstream.ImportDiagnosticHint(remote.UpstreamMessage)
		for _, secret := range secrets {
			if secret != "" {
				hint = strings.ReplaceAll(hint, secret, "[已遮盖]")
			}
		}
		if hint != "" {
			return hint + "；" + detail
		}
		if remote.MessageKey == upstream.ErrorSub2APIBulkUpdateUnsupported {
			return "主站当前接口不支持字段级凭据更新；" + detail
		}
	}
	var safe interface{ SafeImportDetail() string }
	if errors.As(cause, &safe) && safe.SafeImportDetail() != "" {
		return safe.SafeImportDetail() + "；" + detail
	}
	return detail
}

func importedGroupIDs(observed upstream.Sub2APIImportConfiguration) []string {
	ids := make([]string, 0, len(observed.Groups))
	for _, group := range observed.Groups {
		ids = append(ids, group.ID)
	}
	return ids
}

// Common creation failure handling preserves the original C5 diagnostics and
// compensates only an ID known to have been created by this request.
func (s *Service) createManagedImportCredential(ctx context.Context, c connectionContext, name, groupID string) (upstream.ImportCredential, error) {
	session, opts := c.importCredentialSession()
	credential, err := s.platformService.CreateImportUpstreamCredentialContext(ctx, session, name, groupID, opts)
	if err == nil {
		return credential, nil
	}
	failure := importFailure(ErrorImportUpstreamKeyFailed, "upstream_key", "upstream", "pending", http.StatusBadGateway, err)
	failure.UpstreamKeyID, failure.UpstreamResourceName = credential.ID, name
	switch credential.Outcome {
	case upstream.ImportCredentialNotSent, upstream.ImportCredentialRejected:
		if credential.ID == "" {
			failure.Cleanup, failure.RetryAllowed, failure.StatusCode = "not_needed", true, http.StatusBadGateway
		}
	case upstream.ImportCredentialKnownID:
		s.cleanupImportKey(ctx, c, credential.ID, failure)
	case upstream.ImportCredentialUnknownID:
		failure.Cleanup = "retained"
	}
	return credential, failure
}

func (s *Service) cleanupCreatedKeyOnly(ctx context.Context, c connectionContext, req RealConnectRequest, keyID string, f *ImportFailure) {
	if !req.reusesKey() {
		s.cleanupImportKey(ctx, c, keyID, f)
		return
	}
	// A reused Key is not a compensating resource. If no account was created,
	// the failed request has nothing to clean up and can safely retry.
	f.Cleanup, f.RetryAllowed, f.StatusCode = "not_needed", true, http.StatusBadGateway
	f.AdminResourceID, f.UpstreamKeyID, f.UpstreamResourceName = "", "", ""
}

// Provisioning can race a committed registration even before readback
// finishes. Include unresolved records. Never load credentials to check ownership.
func (s *Service) retainBoundImport(ctx context.Context, c connectionContext, accountID, keyID string, f *ImportFailure) bool {
	repo, ok := s.connRepository.(*Repository)
	if !ok {
		return false
	}
	used, err := repo.importReferenced(ctx, c.state.UserID, c.adminAccountID, accountID, c.upstreamSite.ID, keyID)
	if err == nil && !used {
		return false
	}
	detail := "主站账号或上游 Key 已有对接引用，已保留远端资源，请先核对已有登记。"
	if err != nil {
		detail = "未能确认账号或上游 Key 是否已有对接引用，已保留远端资源，请核对对接列表。"
	}
	f.Cleanup, f.RetryAllowed, f.StatusCode = "retained", false, http.StatusConflict
	diagnostic := newImportDiagnostic("persistence", "local", ErrorConnectionExists, nil, detail)
	if f.Stage == "persistence" && len(f.Diagnostics) > 0 {
		f.Diagnostics[0] = diagnostic
	} else {
		f.Diagnostics = append(f.Diagnostics, diagnostic)
	}
	return true
}

func (s *Service) compensateCreatedAccount(ctx context.Context, user string, c connectionContext, req RealConnectRequest, accountID, keyID string, f *ImportFailure) {
	if !req.reusesKey() {
		s.compensateImport(ctx, user, c, accountID, keyID, f)
		return
	}
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	if s.retainBoundImport(cleanupCtx, c, accountID, "", f) {
		return
	}
	if err := s.safeDeleteAdminResource(cleanupCtx, user, c.adminAccountID, c.state.Session, accountID, "compensate_delete"); err != nil {
		f.Diagnostics = append(f.Diagnostics, newImportDiagnostic("account_cleanup", "main", "admin.mySites.errors.compensationPendingVerification", err, "本次新建账号未确认清理；已有 Key 保留，请在主站核对账号后使用已有资源绑定"))
		f.Message = "admin.mySites.errors.compensationPendingVerification"
		f.Cleanup, f.RetryAllowed, f.StatusCode = "retained", false, http.StatusConflict
		if upstream.RemoteMutationOutcome(err) == upstream.MutationUncertain {
			f.Cleanup = "pending"
		}
		f.Cause = errors.Join(f.Cause, err)
		return
	}
	f.Cleanup, f.RetryAllowed, f.StatusCode = "confirmed", true, http.StatusBadGateway
}
