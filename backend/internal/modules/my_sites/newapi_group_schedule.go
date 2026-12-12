package my_sites

import (
	"context"
	"reflect"
	"sort"
	"time"

	"transithub/backend/internal/modules/upstream"
	"transithub/backend/internal/shared/workspacescope"
)

type newAPIGroupReadKey struct{}

// WithNewAPIGroupRead restricts a selective multiplier job to New API even if
// the site or session switches platforms after the job has been queued.
func WithNewAPIGroupRead(ctx context.Context) context.Context {
	return context.WithValue(ctx, newAPIGroupReadKey{}, true)
}

func IsNewAPIGroupRead(ctx context.Context) bool {
	return ctx.Value(newAPIGroupReadKey{}) == true
}

type scheduledGroupObservationReader interface {
	GroupObservationReader
	PrepareNewAPIGroupObservation(context.Context, string, string, string, []string) bool
}

type scheduledGroupRun struct {
	scope workspacescope.Scope
	// Indexed by main account, including legacy bindings with no platform.
	sources map[string]string
}

func (s *Service) groupRegistrationIdentityFailure(ctx context.Context, scope workspacescope.Scope, session upstream.Session) string {
	repo, ok := s.connRepository.(InventoryConnectionStatusRepository)
	if !ok || repo.ValidateInventoryWorkspace(ctx, scope, false) != nil {
		return "无法确认工作区仍为本轮读取时的 Sub2API 工作区，本轮停止登记。"
	}
	current, available, err := s.StoredSession(ctx, scope.UserID, scope.AdminAccountID)
	if err != nil || !available || !reflect.DeepEqual(current, session) {
		return "无法确认主站登录资料与本轮读取账号时一致，本轮停止登记。"
	}
	return ""
}

// RunScheduledNewAPIGroupRegistration reads inventory without changing any
// connection state. Only the conditional sender can modify a main account.
func (s *Service) RunScheduledNewAPIGroupRegistration(ctx context.Context, scope workspacescope.Scope) (*upstream.NewAPIGroupRegistrationSummary, string, string) {
	ctx, stop := context.WithTimeout(ctx, 90*time.Second)
	defer stop()
	readCtx, stopRead := context.WithTimeout(ctx, 75*time.Second)
	defer stopRead()
	userID, workspaceID := scope.UserID, scope.AdminAccountID
	repo, ok := s.connRepository.(inventoryGroupBindingReader)
	if !ok || userID == "" || workspaceID == "" || scope.CreatedAt == "" || s.upstreamLookup == nil {
		return nil, "未发送。无法读取当前工作区的对接和上游资料。", "请检查工作区及 Hub 后端服务。"
	}
	rows, metadata, err := repo.ReadInventoryConnectionSnapshots(readCtx, userID, workspaceID, ScopedConnectionScope{
		WorkspaceWide: true, WorkspaceAdminAccountID: workspaceID,
	})
	if err != nil {
		return nil, "未发送。读取本工作区的对接记录失败。", "请检查 Hub 数据库连接及后端读取记录。"
	}
	var connections []RealConnection
	byAccount := make(map[string][]RealConnection)
	var accounts []string
	for _, row := range rows {
		meta := metadata[row.ID]
		conn := RealConnection{ID: row.ID, UserID: row.UserID, WorkspaceAdminAccountID: row.WorkspaceAdminAccountID,
			UpstreamSiteID: row.UpstreamSiteID, UpstreamKeyID: meta.UpstreamKeyID, UpstreamPlatform: meta.UpstreamPlatform,
			AdminAccountID: row.AdminAccountID, AdminPlatform: row.AdminPlatform, Status: row.Status}
		if !isOperationalRealConnection(conn) {
			continue
		}
		connections = append(connections, conn)
		if len(byAccount[conn.AdminAccountID]) == 0 {
			accounts = append(accounts, conn.AdminAccountID)
		}
		byAccount[conn.AdminAccountID] = append(byAccount[conn.AdminAccountID], conn)
	}
	sort.Strings(accounts)
	var excluded upstream.NewAPIGroupRegistrationSummary
	exclude := func(reason string) {
		excluded.Unconfirmed++
		if len(excluded.Issues) == 0 {
			excluded.Issues = []upstream.NewAPIGroupRegistrationIssue{unsentGroupIssue("", reason, groupRefreshNext)}
		}
	}
	run := &scheduledGroupRun{scope: scope, sources: make(map[string]string)}
	type siteProof struct {
		newAPI  bool
		enabled bool
		source  string
	}
	sites := make(map[string]siteProof)
	for _, id := range accounts {
		for _, conn := range byAccount[id] {
			if !groupMainBinding(conn, userID, workspaceID) ||
				(conn.UpstreamPlatform != "" && conn.UpstreamPlatform != string(upstream.PlatformNewAPI)) {
				continue
			}
			proof, seen := sites[conn.UpstreamSiteID]
			if !seen && conn.UpstreamSiteID != "" {
				site, err := s.upstreamLookup.GetSite(readCtx, conn.UpstreamSiteID)
				if err == nil && site != nil && site.ID == conn.UpstreamSiteID && site.UserID == userID && site.AdminAccountID == workspaceID {
					proof = siteProof{site.Platform == upstream.PlatformNewAPI, site.IsEnabled(), newAPIGroupSource(site)}
				}
				sites[conn.UpstreamSiteID] = proof
			}
			// Identify legacy rows from the actual site before validating the Key ID.
			if conn.UpstreamPlatform == "" && !proof.newAPI {
				continue
			}
			switch {
			case !proof.newAPI:
				exclude("无法核实对接的 New API 站点和工作区归属。")
			case !proof.enabled:
				exclude("对接的 New API 站点已停用。")
			case proof.source == "":
				exclude("上游站点没有可用的 New API 登录资料。")
			case !groupSourceBinding(conn):
				exclude("对接记录缺少可核对的上游 Key 编号。")
			default:
				run.sources[id] = proof.source
				for _, other := range byAccount[id] {
					if !groupMainBinding(other, userID, workspaceID) || !groupSameBinding(conn, other) {
						delete(run.sources, id)
						exclude("同一主站账号的对接资料不一致。")
						break
					}
				}
			}
			break
		}
	}
	if readCtx.Err() != nil {
		return nil, "未发送。读取对接资料时已取消或超时。", groupRefreshNext
	}
	if len(run.sources) == 0 {
		return &excluded, "", ""
	}
	reader, ok := s.groupObservations.(scheduledGroupObservationReader)
	if !ok || s.repository == nil || s.platformService == nil {
		return nil, "未发送。主站登录或上游分组读取服务不可用。", "请检查 Hub 后端服务。"
	}
	session, available, err := s.StoredSession(readCtx, userID, workspaceID)
	if err != nil || !available || session.Platform != upstream.PlatformSub2API {
		return nil, "未发送。无法取得当前工作区的 Sub2API 登录资料。", "请在主站管理检查登录状态。"
	}
	if err := s.platformService.VerifyAdminContext(readCtx, session); err != nil {
		detail, _ := scopedRemoteCause(err, session)
		return nil, "未发送。主站管理员验证失败，" + detail, "请在主站管理检查登录和管理员权限。"
	}
	present, inventory, err := s.platformService.ListSub2APIAdminAccountsGroupObservationStrictContext(readCtx, session)
	if err != nil {
		detail, _ := scopedRemoteCause(err, session)
		return nil, "未发送。未取得完整的主站账号名单，" + detail, "请检查主站账号列表接口和连接。"
	}

	// Keep the full site signature, even for rows absent from the main list.
	// Only surviving accounts can use a prepared observation in this round.
	prepared := make(map[string]bool)
	var eligible []RealConnection
	for _, id := range accounts {
		if run.sources[id] == "" {
			continue
		}
		if _, found := present[id]; !found || !groupValidInventory(id, inventory[id]) {
			exclude("主站名单中没有对应账号或缺少可确认的地址和分组资料。")
			delete(run.sources, id)
			continue
		}
		siteID := byAccount[id][0].UpstreamSiteID
		if _, done := prepared[siteID]; !done && readCtx.Err() == nil {
			keys, _ := groupSiteBindingKeys(connections, byAccount, userID, workspaceID, siteID)
			prepared[siteID] = reader.PrepareNewAPIGroupObservation(readCtx, userID, workspaceID, siteID, keys)
		}
		if !prepared[siteID] {
			exclude("本轮未能完成上游 Key 分组资料读取。")
			delete(run.sources, id)
			continue
		}
		eligible = append(eligible, byAccount[id]...)
	}
	stopRead()
	if len(eligible) == 0 {
		return &excluded, "", ""
	}
	var latest *upstream.NewAPIGroupRegistrationSummary
	progress := func(snapshot upstream.NewAPIGroupRegistrationSummary) {
		latest = snapshot.ScheduledSummary()
		latest.Unconfirmed += excluded.Unconfirmed
		if len(excluded.Issues) != 0 {
			latest.Issues = excluded.Issues
		}
	}
	s.notifyNewAPIGroupRegistration(ctx, userID, workspaceID, session, eligible, inventory, progress, run)
	if latest == nil || latest.Updated+latest.Unchanged+latest.Unconfirmed != len(run.sources)+excluded.Unconfirmed {
		return nil, "本轮未能取得完整的分组登记结果。", "请查看 Hub 后端和主站的登记记录。"
	}
	return latest, "", ""
}
