package my_sites

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"transithub/backend/internal/modules/upstream"
)

// NewAPIGroupObservation is a copy of one recent, successful selective Key
// read. It contains no session or API Key and never leaves process memory.
type NewAPIGroupObservation struct {
	UserID, WorkspaceID, SiteID, KeyID string    `json:"-"`
	Group, BindingSignature, Source    string    `json:"-"`
	Generation                         uint64    `json:"-"`
	FetchedAt                          time.Time `json:"-"`
	SendBlocked                        bool      `json:"-"`
	UnavailableReason                  string    `json:"-"`
	// Distinguish consecutive successful reads even when a test clock (or
	// wall-clock resolution) produces the same fetchedAt timestamp.
	ReadIdentity *byte `json:"-"`
}

// GroupObservationReader only reads and guards the existing multiplier
// snapshot. It must never start a refresh or read either storage service.
type GroupObservationReader interface {
	PeekNewAPIGroupObservation(userID, workspaceID, siteID, keyID, accountID string) (NewAPIGroupObservation, bool)
	RecheckObservation(observation NewAPIGroupObservation, fullKeyIDs []string, accountID string, observationCap int) bool
	MarkObservationAttempted(observation NewAPIGroupObservation, accountID string)
}

func (s *Service) SetGroupObservationReader(reader GroupObservationReader) {
	s.groupObservations = reader
}

// newAPIGroupSource covers the actual site and session used by the read,
// including their original API addresses. Names, prices, expiry timestamps,
// and transient synchronization state are intentionally not identity fields.
func newAPIGroupSource(site *upstream.Site) string {
	if site == nil || site.Session == nil || site.Platform != upstream.PlatformNewAPI ||
		site.Session.Platform != upstream.PlatformNewAPI || !site.IsEnabled() ||
		!site.Session.IsAuthenticated() || upstream.SiteReadAuthError(site) != nil {
		return ""
	}
	// A routine synchronization may temporarily replace StatusError with
	// StatusSyncing while retaining the previous authentication rejection.
	// Do not use that in-flight state as proof of recovered credentials.
	if (site.Status == upstream.StatusError || site.Status == upstream.StatusSyncing) && site.ErrorKey != nil {
		switch *site.ErrorKey {
		case upstream.ErrorAuth, upstream.ErrorLoginRejected, upstream.ErrorLoginIncomplete, upstream.ErrorRefreshTokenRejected, upstream.ErrorAccessTokenRejected:
			return ""
		}
	}
	session := site.Session
	fields := []string{
		site.ID, site.UserID, site.AdminAccountID, string(site.Platform),
		strconv.FormatBool(site.IsEnabled()), site.BaseURL, site.ImportBaseURL(),
		string(session.Platform), session.BaseURL, session.UserID,
		string(session.AuthMode), session.Cookie, session.AccessToken,
		session.AdminAPIKey, session.RefreshToken, session.TokenType,
	}
	for _, value := range fields {
		if !utf8.ValidString(value) {
			return ""
		}
	}
	raw, err := json.Marshal(fields)
	if err != nil {
		return ""
	}
	hash := sha256.New()
	hash.Write([]byte("transithub/newapi-group-source/v1\x00"))
	hash.Write(raw)
	return hex.EncodeToString(hash.Sum(nil))
}

// newAPIGroupValue preserves a valid ordinary group byte for byte. Empty
// and exactly auto are the only values which denote no fixed group.
func newAPIGroupValue(raw string) (string, bool) {
	if raw == "" || raw == "auto" {
		return "", true
	}
	if !upstream.ValidNewAPIGroupValue(raw) {
		return "", false
	}
	return raw, true
}

func groupMainBinding(conn RealConnection, userID, workspaceID string) bool {
	return conn.ID != "" && conn.UserID == userID && conn.WorkspaceAdminAccountID == workspaceID &&
		isOperationalRealConnection(conn) && validScopedAccountID(conn.AdminAccountID) &&
		(conn.AdminPlatform == "" || strings.EqualFold(conn.AdminPlatform, string(upstream.PlatformSub2API)))
}

func groupSourceBinding(conn RealConnection) bool {
	return conn.UpstreamSiteID != "" && validScopedAccountID(conn.UpstreamKeyID) &&
		(conn.UpstreamPlatform == "" || conn.UpstreamPlatform == string(upstream.PlatformNewAPI))
}

func groupSameBinding(a, b RealConnection) bool {
	return a.UpstreamSiteID == b.UpstreamSiteID && a.UpstreamKeyID == b.UpstreamKeyID &&
		a.AdminAccountID == b.AdminAccountID && groupSourceBinding(a) && groupSourceBinding(b) &&
		(a.UpstreamKey == "" || b.UpstreamKey == "" || a.UpstreamKey == b.UpstreamKey)
}

type newAPIGroupCandidate struct {
	connection  RealConnection
	inventory   upstream.Sub2APIAccountGroupObservation
	observation NewAPIGroupObservation
	group       string
}

// A per-workspace nonblocking permit is acquired only after finding a real
// difference and released when this notification round completes. It is
// deliberately separate from the original inventory/refresh/scheduler locks.
func (s *Service) admitGroupRegistration(userID, workspaceID string) (func(), bool) {
	key := [2]string{userID, workspaceID}
	s.groupRegistrationMu.Lock()
	defer s.groupRegistrationMu.Unlock()
	if s.groupRegistrationInFlight[key] {
		return nil, false
	}
	if s.groupRegistrationInFlight == nil {
		s.groupRegistrationInFlight = make(map[[2]string]bool)
	}
	s.groupRegistrationInFlight[key] = true
	return func() {
		s.groupRegistrationMu.Lock()
		delete(s.groupRegistrationInFlight, key)
		s.groupRegistrationMu.Unlock()
	}, true
}

const groupRefreshNext = "计划开启时，下次执行会重新检查分组。"

func groupIssue(accountID, detail, next string) upstream.NewAPIGroupRegistrationIssue {
	// Display account IDs only. Names are not needed to identify a main-site
	// account and can include credentials/user-supplied text.
	return upstream.NewAPIGroupRegistrationIssue{AccountID: accountID, Detail: detail, Next: next}
}

func unsentGroupIssue(accountID, detail, next string) upstream.NewAPIGroupRegistrationIssue {
	return groupIssue(accountID, "未发送。"+detail, next)
}

func groupValidInventory(accountID string, info upstream.Sub2APIAccountGroupObservation) bool {
	if info.AccountID != accountID || strings.TrimSpace(info.BaseURL) == "" || info.Platform == "" {
		return false
	}
	if !utf8.ValidString(info.BaseURL) || strings.ContainsRune(info.BaseURL, utf8.RuneError) {
		return false
	}
	// The dedicated upstream inventory reader already validates account type,
	// platform, original JSON/ID, URL format and extra structure.
	return upstream.ValidNewAPIGroupValue(info.Group) && (info.GroupPresent || info.Group == "")
}

// groupCandidates only peeks already-completed in-process observations.
// It does not prove full binding signatures or current identity; those are
// checked after acquiring the round permit, on actual differences only.
func (s *Service) groupCandidates(userID, workspaceID string, connections []RealConnection, inventory map[string]upstream.Sub2APIAccountGroupObservation, run *scheduledGroupRun) ([]newAPIGroupCandidate, upstream.NewAPIGroupRegistrationSummary) {
	byAccount := make(map[string][]RealConnection)
	for _, conn := range connections {
		// Keep even ambiguous same-account bindings for the initial check.
		if isOperationalRealConnection(conn) && conn.AdminAccountID != "" {
			byAccount[conn.AdminAccountID] = append(byAccount[conn.AdminAccountID], conn)
		}
	}
	accountIDs := make([]string, 0, len(byAccount))
	for accountID := range byAccount {
		accountIDs = append(accountIDs, accountID)
	}
	sort.Strings(accountIDs)
	var summary upstream.NewAPIGroupRegistrationSummary
	var candidates []newAPIGroupCandidate
	for _, accountID := range accountIDs {
		bindings := byAccount[accountID]
		var candidate *newAPIGroupCandidate
		newAPI := run != nil && run.sources[accountID] != ""
		unavailableReason := ""
		for _, conn := range bindings {
			if !groupMainBinding(conn, userID, workspaceID) ||
				(conn.UpstreamPlatform != "" && conn.UpstreamPlatform != string(upstream.PlatformNewAPI)) {
				continue
			}
			if conn.UpstreamPlatform == string(upstream.PlatformNewAPI) {
				newAPI = true
			}
			if !groupSourceBinding(conn) {
				unavailableReason = "对接记录缺少可核对的上游站点或 Key 编号。未发送主站分组登记。"
				continue
			}
			observation, ok := s.groupObservations.PeekNewAPIGroupObservation(userID, workspaceID, conn.UpstreamSiteID, conn.UpstreamKeyID, accountID)
			group, validGroup := newAPIGroupValue(observation.Group)
			if !ok && observation.UnavailableReason != "" {
				unavailableReason = observation.UnavailableReason
			}
			if !ok || !validGroup || observation.UserID != userID || observation.WorkspaceID != workspaceID ||
				observation.SiteID != conn.UpstreamSiteID || observation.KeyID != conn.UpstreamKeyID || observation.Source == "" ||
				(run != nil && run.sources[accountID] != observation.Source) {
				continue
			}
			newAPI = true
			if candidate == nil {
				candidate = &newAPIGroupCandidate{connection: conn, inventory: inventory[accountID], observation: observation, group: group}
			}
		}
		if !newAPI {
			continue
		}
		detail := ""
		if candidate == nil {
			detail = unavailableReason
			if detail == "" {
				detail = "未确认这个 Key 的当前分组，本次没有修改主站分组信息。"
			}
		} else if !groupValidInventory(accountID, candidate.inventory) {
			detail = "本轮主站账号列表没有足够的账号、地址和分组资料，未发送登记请求。"
		} else {
			for _, conn := range bindings {
				if !groupMainBinding(conn, userID, workspaceID) || !groupSameBinding(conn, candidate.connection) {
					detail = "同一主站账号的对接资料不一致，未发送登记请求。"
					break
				}
			}
		}
		if detail != "" {
			summary.Unconfirmed++
			summary.Issues = append(summary.Issues, unsentGroupIssue(accountID, detail, groupRefreshNext))
			continue
		}
		if candidate.inventory.GroupPresent && candidate.inventory.Group == candidate.group {
			summary.Unchanged++
			continue
		}
		if candidate.observation.SendBlocked {
			summary.Unconfirmed++
			detail := candidate.observation.UnavailableReason
			if detail == "" {
				detail = "依据这次 Key 分组资料已尝试登记；本次不会再次发送。"
			}
			summary.Issues = append(summary.Issues, unsentGroupIssue(accountID, detail, groupRefreshNext))
			continue
		}
		candidates = append(candidates, *candidate)
	}
	return candidates, summary
}

// groupSiteBindingKeys implements the same site-scoped filter as the original
// multiplier preparation. A candidate site's current enabled state is checked
// using the one permitted site read; key IDs are deduplicated and sorted.
func groupSiteBindingKeys(connections []RealConnection, byAccount map[string][]RealConnection, userID, workspaceID, siteID string) ([]string, int) {
	keys, accounts := make(map[string]bool), make(map[string]bool)
	checked := make(map[string]bool)
	for _, conn := range connections {
		platform := strings.TrimSpace(conn.AdminPlatform)
		if strings.TrimSpace(conn.UpstreamSiteID) != siteID || strings.TrimSpace(conn.AdminAccountID) == "" ||
			(platform != "" && !strings.EqualFold(platform, string(upstream.PlatformSub2API))) {
			continue
		}
		keyID := strings.TrimSpace(conn.UpstreamKeyID)
		if keyID != "" {
			keys[keyID] = true
			if !checked[conn.AdminAccountID] && groupMainBinding(conn, userID, workspaceID) && groupSourceBinding(conn) {
				checked[conn.AdminAccountID] = true
				// Only currently valid, unambiguous accounts count toward the
				// initial marker ceiling, not every row in the binding signature.
				if _, valid := groupCurrentConnection(newAPIGroupCandidate{connection: conn}, byAccount[conn.AdminAccountID], userID, workspaceID); valid {
					accounts[conn.AdminAccountID] = true
				}
			}
		}
	}
	fullKeys := make([]string, 0, len(keys))
	for keyID := range keys {
		fullKeys = append(fullKeys, keyID)
	}
	sort.Strings(fullKeys)
	return fullKeys, len(accounts)
}

func groupCurrentConnection(candidate newAPIGroupCandidate, bindings []RealConnection, userID, workspaceID string) (RealConnection, bool) {
	var current RealConnection
	for _, conn := range bindings {
		if !groupMainBinding(conn, userID, workspaceID) || !groupSameBinding(candidate.connection, conn) ||
			strings.TrimSpace(conn.UpstreamKey) == "" || strings.Contains(conn.UpstreamKey, "****") {
			return RealConnection{}, false
		}
		if current.ID != "" && current.UpstreamKey != conn.UpstreamKey {
			return RealConnection{}, false
		}
		if conn.ID == candidate.connection.ID {
			if conn.AdminPlatform != candidate.connection.AdminPlatform || conn.UpstreamPlatform != candidate.connection.UpstreamPlatform {
				return RealConnection{}, false
			}
			current = conn
		}
	}
	if current.ID == "" {
		return RealConnection{}, false
	}
	// Check every duplicate's full key, including those found before the
	// original connection in the current account's list.
	for _, conn := range bindings {
		if conn.UpstreamKey != current.UpstreamKey {
			return RealConnection{}, false
		}
	}
	return current, true
}

// NotifyNewAPIGroupRegistration compares already available observations.
// The scheduler supplies the additional identity checks in the shared sender.
func (s *Service) NotifyNewAPIGroupRegistration(ctx context.Context, userID, workspaceID string, session upstream.Session, connections []RealConnection, inventory map[string]upstream.Sub2APIAccountGroupObservation, progress func(upstream.NewAPIGroupRegistrationSummary)) *upstream.NewAPIGroupRegistrationSummary {
	return s.notifyNewAPIGroupRegistration(ctx, userID, workspaceID, session, connections, inventory, progress, nil)
}

func (s *Service) notifyNewAPIGroupRegistration(ctx context.Context, userID, workspaceID string, session upstream.Session, connections []RealConnection, inventory map[string]upstream.Sub2APIAccountGroupObservation, progress func(upstream.NewAPIGroupRegistrationSummary), run *scheduledGroupRun) *upstream.NewAPIGroupRegistrationSummary {
	if s.groupObservations == nil || s.platformService == nil || s.upstreamLookup == nil ||
		s.connRepository == nil || session.Platform != upstream.PlatformSub2API || !session.IsAuthenticated() ||
		userID == "" || workspaceID == "" {
		return nil
	}
	candidates, summary := s.groupCandidates(userID, workspaceID, connections, inventory, run)
	var pending, successNotes []upstream.NewAPIGroupRegistrationIssue
	snapshot := func() *upstream.NewAPIGroupRegistrationSummary {
		out := summary.Clone()
		for _, issue := range pending {
			if issue.Detail != "" {
				out.Issues = append(out.Issues, issue)
			}
		}
		out.Issues = append(out.Issues, successNotes...)
		return out
	}
	emit := func() {
		if progress != nil {
			progress(*snapshot())
		}
	}
	result := func() *upstream.NewAPIGroupRegistrationSummary {
		if summary.Updated == 0 && summary.Unchanged == 0 && summary.Unconfirmed == 0 {
			return nil
		}
		emit()
		return snapshot()
	}
	addUnconfirmed := func(candidate newAPIGroupCandidate, detail, next string) {
		summary.Unconfirmed++
		summary.Issues = append(summary.Issues, unsentGroupIssue(candidate.connection.AdminAccountID, detail, next))
	}
	if len(candidates) == 0 {
		return result()
	}
	release, admitted := s.admitGroupRegistration(userID, workspaceID)
	if !admitted {
		for _, item := range candidates {
			addUnconfirmed(item, "另一轮正在登记主站上游分组。", groupRefreshNext)
		}
		return result()
	}
	defer release()
	// Another round may have completed between the first peek and admission.
	candidates, summary = s.groupCandidates(userID, workspaceID, connections, inventory, run)
	if len(candidates) == 0 {
		return result()
	}
	// Count every actual candidate before the first revalidation read. If
	// the run terminates in the middle of a PUT, the current attempt
	// remains unknown and the remaining accounts are visibly not yet sent.
	pending = make([]upstream.NewAPIGroupRegistrationIssue, len(candidates))
	summary.Unconfirmed += len(candidates)
	for i, item := range candidates {
		pending[i] = unsentGroupIssue(item.connection.AdminAccountID, "等待本轮复查；尚未发送分组登记请求。", groupRefreshNext)
	}
	updatePending := func(i int, detail, next string) {
		pending[i] = unsentGroupIssue(candidates[i].connection.AdminAccountID, detail, next)
	}
	emit()
	roundCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if roundCtx.Err() != nil {
		for i := range candidates {
			updatePending(i, "本次分组登记已取消或超时，剩余账号未发送更新。", groupRefreshNext)
		}
		return result()
	}
	currentConnections, err := s.ListRealConnectionsForWorkspace(roundCtx, userID, workspaceID)
	if err != nil {
		for i := range candidates {
			updatePending(i, "Hub无法复查当前对接资料，没有发送登记请求。", "请检查 Hub 后端对接资料读取记录。")
		}
		return result()
	}
	if run != nil {
		if reason := s.groupRegistrationIdentityFailure(roundCtx, run.scope, session); reason != "" {
			for i := range candidates {
				updatePending(i, reason, "请检查工作区及主站登录资料。")
			}
			return result()
		}
	}
	byAccount := make(map[string][]RealConnection)
	for _, conn := range currentConnections {
		byAccount[conn.AdminAccountID] = append(byAccount[conn.AdminAccountID], conn)
	}
	type siteCheck struct {
		source  string
		baseURL string
		keyIDs  []string
		cap     int
	}
	sites := make(map[string]siteCheck)
	for i, item := range candidates {
		if roundCtx.Err() != nil {
			updatePending(i, "本次分组登记已取消或超时，剩余账号未发送更新。", groupRefreshNext)
			continue
		}
		accountID := item.connection.AdminAccountID
		current, ok := groupCurrentConnection(item, byAccount[accountID], userID, workspaceID)
		if !ok {
			updatePending(i, "当前对接已变化、缺少完整 Key 或存在多个不同对接，没有发送登记请求。", groupRefreshNext)
			continue
		}
		siteID := current.UpstreamSiteID
		check, checked := sites[siteID]
		if !checked {
			site, siteErr := s.upstreamLookup.GetSite(roundCtx, siteID)
			if siteErr == nil && site != nil && site.ID == siteID && site.UserID == userID && site.AdminAccountID == workspaceID {
				check.source, check.baseURL = newAPIGroupSource(site), site.ImportBaseURL()
				check.keyIDs, check.cap = groupSiteBindingKeys(currentConnections, byAccount, userID, workspaceID, siteID)
			}
			sites[siteID] = check
		}
		if check.source == "" || check.source != item.observation.Source {
			updatePending(i, "当前上游网站、登录资料或启用状态与 Key 读取时不一致，没有发送登记请求。", groupRefreshNext)
			continue
		}
		if strings.TrimSpace(check.baseURL) == "" || strings.TrimSpace(check.baseURL) != strings.TrimSpace(item.inventory.BaseURL) {
			updatePending(i, "主站账号当前地址与对接的上游地址不一致，没有发送登记请求。", "请核对主站账号和 Hub 对接资料的当前地址。")
			continue
		}
		keySHA := sha256.Sum256([]byte(strings.TrimSpace(current.UpstreamKey)))
		// Publish the pending attempt before issuing any remote mutation.
		// If the run is cancelled during the call, its terminal report
		// must retain this unknown outcome instead of reporting zero attempts.
		pending[i] = groupIssue(accountID, "发送后结果未知。正在发送主站分组登记，尚未确认结果。", groupRefreshNext)
		emit()
		// Guard the snapshot immediately before the actual network request,
		// after computing the key digest and publishing the pending result.
		if roundCtx.Err() != nil {
			updatePending(i, "本次分组登记已取消或超时，剩余账号未发送更新。", groupRefreshNext)
			emit()
			continue
		}
		if !s.groupObservations.RecheckObservation(item.observation, check.keyIDs, accountID, check.cap) {
			updatePending(i, "最近的 Key 分组资料或对接已变化，或已达到本次资料的登记次数，没有发送登记请求。", groupRefreshNext)
			emit()
			continue
		}
		callCtx, callCancel := context.WithTimeout(roundCtx, 5*time.Second)
		changed, putErr := s.platformService.UpdateSub2APINewAPIGroupContext(callCtx, session, accountID, item.group, item.inventory.Group, item.inventory.BaseURL, hex.EncodeToString(keySHA[:]), current.UpstreamKey)
		callCancel()
		if upstream.RemoteMutationOutcome(putErr) != upstream.MutationNotSent {
			s.groupObservations.MarkObservationAttempted(item.observation, accountID)
		}
		if putErr == nil {
			summary.Unconfirmed--
			pending[i] = upstream.NewAPIGroupRegistrationIssue{}
			if changed {
				summary.Updated++
				detail := "已登记上游实际分组名称；公开倍率是否可查以主站显示为准。"
				if item.group == "" {
					detail = "这个 Key 当前未指定固定分组，已通知主站停止显示旧分组倍率；没有修改成本倍率。"
				}
				successNotes = append(successNotes, groupIssue(accountID, detail, "可在主站查看公开倍率显示。"))
			} else {
				summary.Unchanged++
			}
		} else {
			detail, next := groupRegistrationFailure(putErr, session, current.UpstreamKey)
			outcome := "发送后结果未知。"
			switch upstream.RemoteMutationOutcome(putErr) {
			case upstream.MutationNotSent:
				outcome = "未发送。"
			case upstream.MutationConfirmedRejected:
				outcome = "主站未接受。"
			}
			pending[i] = groupIssue(accountID, outcome+detail, next)
		}
		emit()
	}
	return result()
}

// The mutation client has already redacted request identifiers/addresses
// before producing its safe upstream message. Never include err.Error,
// raw Cause, a payload, URL, API Key or digest in this independent report.
func groupRegistrationFailure(err error, session upstream.Session, key string) (string, string) {
	outcome := upstream.RemoteMutationOutcome(err)
	if outcome != upstream.MutationNotSent {
		if errors.Is(err, context.Canceled) {
			return "本轮已取消；分组登记请求可能已发出，主站实际保存结果尚未确认。", groupRefreshNext
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return "分组登记请求超过等待时限；主站实际保存结果尚未确认。", groupRefreshNext
		}
	}
	var remote *upstream.RequestError
	if errors.As(err, &remote) {
		detail, status := scopedRemoteCause(err, session)
		next := groupRefreshNext
		if remote.MessageKey == upstream.ErrorAuth || status == http.StatusUnauthorized {
			next = "请在主站管理更新登录资料。"
		} else if remote.MessageKey == upstream.ErrorNetworkTimeout || remote.Reason == upstream.ErrorNetworkTimeout ||
			remote.Reason == upstream.ErrorNetworkUnreachable || remote.Reason == upstream.ErrorTLSFailed {
			next = "请检查 Hub 与主站的服务连接。"
		} else if status == http.StatusNotFound || status == http.StatusBadRequest || remote.MessageKey == upstream.ErrorInvalidResponse {
			next = "请核对主站账号是否仍存在并确认主站支持 New API 分组登记接口。"
		}
		if upstream.ImportDiagnosticHint(remote.UpstreamMessage) == "" {
			// The shared read helper's fallback refers to reading. In this
			// mutation path keep the same known category, but name the actual
			// failed write and avoid claiming any unverified remote outcome.
			switch remote.Reason {
			case upstream.ErrorNetworkTimeout:
				detail = "等待主站确认分组登记超时"
			case upstream.ErrorNetworkUnreachable:
				detail = "Hub暂时无法连接主站"
			case upstream.ErrorTLSFailed:
				detail = "主站安全连接未能建立"
			default:
				switch remote.MessageKey {
				case upstream.ErrorInvalidResponse:
					detail = "主站返回的分组登记结果格式不正确"
				case upstream.ErrorAuth:
					detail = "已有主站登录资料未通过管理员验证"
				case upstream.ErrorInvalidFields:
					detail = "核对到的账号或分组资料不符合登记接口要求"
				default:
					detail = "具体原因无法安全确认，请查看主站与Hub后端登记记录"
				}
			}
		}
		for _, value := range []string{key, strings.TrimSpace(key)} {
			if value != "" {
				detail = strings.ReplaceAll(detail, value, "[已遮盖]")
			}
		}
		if outcome == upstream.MutationNotSent {
			return "主站分组登记请求没有发送，当前登记结果未确认：" + detail, next
		}
		if status > 0 {
			detail += "（HTTP " + strconv.Itoa(status) + "）"
		}
		if status == http.StatusConflict {
			return "主站报告本次分组登记存在冲突，未确认分组更新：" + detail, "请核对主站账号与 Hub 对接资料。"
		}
		if outcome == upstream.MutationConfirmedRejected {
			return "主站已拒绝分组登记，本次未保存分组更新：" + detail, next
		}
		return "主站分组登记尚未确认：" + detail, next
	}
	if outcome == upstream.MutationNotSent {
		return "主站分组登记请求没有发送，当前登记结果未确认。", groupRefreshNext
	}
	return "主站分组登记请求可能已发出，但没有取得可确认的结果。", groupRefreshNext
}
