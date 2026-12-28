package my_sites

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"transithub/backend/internal/modules/upstream"
)

const manualProofSource = "manual_request"

var errRequestGroup = errors.New("账单对应的 Key 不在所选上游分组，请核对实际分组后再登记")

func verifiedResponse(c RealConnection) RealConnectResponse {
	return RealConnectResponse{WorkspaceAdminAccountID: c.WorkspaceAdminAccountID, Connection: publicRealConnection(c), ConfigurationStatus: "unavailable"}
}

// The operator selects a single billing authority. No main credential is read
// or replaced, even when the model gateway and billing site have different URLs.
func (s *Service) registerByRequest(ctx context.Context, user, ws string, session upstream.Session, req RealConnectRequest, operation string) (RealConnectResponse, error) {
	fail := func(reason string) (RealConnectResponse, error) {
		return RealConnectResponse{}, importValidationFailure(importInvalid(ErrorRequest, reason))
	}
	r, ok := s.connRepository.(*Repository)
	if !ok || !upstream.SafeAIBusinessID(req.AdminResourceID) || !upstream.SafeAIBusinessID(req.AdminGroupID) {
		return fail("读取本地对接或账号编号失败，请刷新页面重新选择账号。")
	}
	release, err := s.tryBeginConnectionAdminUse(user, ws, req.AdminResourceID)
	if err != nil {
		return RealConnectResponse{}, err
	}
	defer release()
	if err = s.checkReusableAccountFree(ctx, user, ws, req.AdminResourceID); err != nil {
		return RealConnectResponse{}, importValidationFailure(err)
	}
	directory, ok := s.upstreamLookup.(*upstream.Service)
	if !ok {
		return fail("上游查账服务未就绪，请检查调度站服务。")
	}
	sites, err := directory.ListSitesForWorkspace(ctx, user, ws)
	if err != nil {
		return fail("上游站点列表读取失败，请刷新后重试。")
	}
	selected := slices.IndexFunc(sites, func(item upstream.Response) bool { return item.ID == req.UpstreamSiteID })
	if selected < 0 || sites[selected].Status != upstream.StatusConnected || sites[selected].Enabled != nil && !*sites[selected].Enabled {
		return fail("所选上游站点未启用或登录已失效，请到上游管理核对后重试。")
	}
	accounts, err := s.platformService.ListSub2APIAdminAccountsForStatusCheck(ctx, session)
	if err != nil {
		return fail("读取主站账号失败，请核对管理员登录和账号读取权限。")
	}
	index := slices.IndexFunc(accounts, func(a upstream.AdminGroupAccountInfo) bool { return a.ID == req.AdminResourceID })
	if index < 0 {
		return fail("主站账号已变化，请刷新账号列表后重新选择。")
	}
	a := accounts[index]
	platform := strings.ToLower(strings.TrimSpace(a.Platform))
	if !isImportAccountPlatform(platform) || !strings.EqualFold(platform, strings.TrimSpace(req.GroupType)) ||
		a.Type != "apikey" || a.GroupIDsInvalid || !slices.Contains(a.GroupIDs, req.AdminGroupID) || strings.TrimSpace(a.Name) == "" {
		return fail("主站账号类型或所属分组已变化，请刷新账号列表再选择。")
	}
	a.Platform = platform
	groups, err := s.platformService.FetchAdminAllGroupsContext(ctx, session)
	if err != nil {
		return fail("主站分组读取失败，请核对主站登录和权限后重试。")
	}
	names := map[string]string{}
	for _, g := range groups {
		names[g.ID] = g.Name
	}
	for _, id := range a.GroupIDs {
		if strings.TrimSpace(names[id]) == "" {
			return fail("主站账号的分组资料不完整，请刷新主站分组后重试。")
		}
	}

	req.OperationID = operation
	var at time.Time
	err = s.followTraceCandidate(ctx, r, session, user, ws, a, names, followRow{}, sites[selected], 0, &at, &req)
	if err != nil {
		switch {
		case errors.Is(err, errMainRequestAbsent):
			return fail("最近一笔用量没有上游请求号。请用这个主站账号成功调用一次，再重试。")
		case errors.Is(err, errBillNotFound):
			return fail("所选站点找不到这笔消费。请等上游账单更新后再试，或核对站点。")
		case errors.Is(err, errRequestGroup):
			return fail(errRequestGroup.Error())
		case errors.Is(err, errFollowStale):
			return fail("核对期间站点或对接已变化，请刷新已有对接后再试。")
		case errors.Is(err, errSaveFollow):
			return RealConnectResponse{}, importFailure(ErrorImportPersistencePending, "persistence", "local", "pending", http.StatusConflict, err)
		default:
			return fail("按请求号核对失败，未登记。请检查主站用量、上游登录、账单完整性和分组资料后重试。")
		}
	}
	stored, err := s.idempotentConnection(ctx, user, ws, operation)
	if err != nil || stored == nil || stored.Status != ConnectionStatusActive || stored.AdminAccountID != a.ID || stored.UpstreamSiteID != req.UpstreamSiteID || stored.UpstreamGroupID != req.UpstreamGroupID {
		return RealConnectResponse{}, importFailure(ErrorImportPersistencePending, "persistence", "local", "pending", http.StatusConflict, err)
	}
	return verifiedResponse(*stored), nil
}
