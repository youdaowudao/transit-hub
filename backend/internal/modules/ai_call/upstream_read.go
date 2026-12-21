package ai_call

import (
	"container/list"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"transithub/backend/internal/modules/chanshui"
	"transithub/backend/internal/modules/upstream"
	"transithub/backend/internal/shared/businesstime"
	"transithub/backend/internal/shared/modelcatalog"
)

type storedSessions interface {
	StoredSession(context.Context, string, string) (upstream.Session, bool, error)
}
type scopedPlatform interface {
	FetchAdminAllGroupsContext(context.Context, upstream.Session) ([]upstream.AdminGroupInfo, error)
	ListAdminGroupAccountsContext(context.Context, upstream.Session, upstream.AdminGroupInfo) ([]upstream.AdminGroupAccountInfo, error)
	AIReadGET(context.Context, *upstream.Site, string, url.Values, bool) (map[string]any, error)
}
type scopedSites interface {
	GetAIReadSite(context.Context, string, string, string) (*upstream.Site, error)
}
type safeBinding struct {
	ID, AccountID, SiteID, GroupID, GroupName, Status, AdminPlatform string
}
type bindingReader interface {
	scopedBindings(context.Context, chanshui.Owner, []string) ([]safeBinding, error)
	siteVersion(context.Context, chanshui.Owner, string) (time.Time, error)
}
type priceBindingRepository struct{ db *pgxpool.Pool }

func (r priceBindingRepository) scopedBindings(ctx context.Context, owner chanshui.Owner, ids []string) ([]safeBinding, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	rows, err := r.db.Query(ctx, `SELECT id,admin_account_id,upstream_site_id,upstream_group_id,upstream_group_name,status,admin_platform
 FROM real_connections WHERE user_id=$1 AND workspace_admin_account_id=$2 AND admin_account_id=ANY($3) ORDER BY id`, owner.UserID, owner.WorkspaceID, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []safeBinding
	for rows.Next() {
		var b safeBinding
		if err := rows.Scan(&b.ID, &b.AccountID, &b.SiteID, &b.GroupID, &b.GroupName, &b.Status, &b.AdminPlatform); err != nil {
			return nil, err
		}
		result = append(result, b)
	}
	return result, rows.Err()
}

func (r priceBindingRepository) siteVersion(ctx context.Context, owner chanshui.Owner, id string) (time.Time, error) {
	var version time.Time
	err := r.db.QueryRow(ctx, `SELECT updated_at FROM upstream_sites WHERE user_id=$1 AND admin_account_id=$2 AND id=$3`, owner.UserID, owner.WorkspaceID, id).Scan(&version)
	return version, err
}

type upstreamReadService struct {
	sessions    storedSessions
	platform    scopedPlatform
	sites       scopedSites
	bindings    bindingReader
	rateHistory groupRateHistoryReader
	slots       chan struct{}
	mu          sync.Mutex
	inflight    map[chanshui.Owner]bool
	cache       priceCache
}

func (s *Service) SetUpstreamRead(db *pgxpool.Pool, sessions storedSessions, platform scopedPlatform, sites scopedSites) {
	s.upstreamRead = &upstreamReadService{sessions: sessions, platform: platform, sites: sites, bindings: priceBindingRepository{db}, slots: make(chan struct{}, 4), inflight: make(map[chanshui.Owner]bool)}
}

func (u *upstreamReadService) begin(owner chanshui.Owner) bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.inflight[owner] {
		return false
	}
	u.inflight[owner] = true
	return true
}
func (u *upstreamReadService) end(owner chanshui.Owner) {
	u.mu.Lock()
	defer u.mu.Unlock()
	delete(u.inflight, owner)
}

type cacheEntry struct {
	key     string
	expires time.Time
	raw     []byte
}
type priceCache struct {
	mu    sync.Mutex
	items map[string]*list.Element
	order list.List
	bytes int
}

func (c *priceCache) get(key string, dst any) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	item := c.items[key]
	if item == nil {
		return false
	}
	value := item.Value.(cacheEntry)
	if !time.Now().Before(value.expires) {
		c.remove(item)
		return false
	}
	c.order.MoveToFront(item)
	return json.Unmarshal(value.raw, dst) == nil
}
func (c *priceCache) remove(item *list.Element) {
	entry := item.Value.(cacheEntry)
	delete(c.items, entry.key)
	c.order.Remove(item)
	c.bytes -= len(entry.raw) + len(entry.key)
}
func (c *priceCache) put(key string, value any, ttl time.Duration) {
	raw, err := json.Marshal(value)
	const maxBytes = 32 << 20
	if err != nil || len(raw)+len(key) > maxBytes {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.items == nil {
		c.items = make(map[string]*list.Element)
	}
	if old := c.items[key]; old != nil {
		c.remove(old)
	}
	c.items[key] = c.order.PushFront(cacheEntry{key, time.Now().Add(ttl), raw})
	c.bytes += len(raw) + len(key)
	for c.bytes > maxBytes || len(c.items) > 512 {
		c.remove(c.order.Back())
	}
}

type readGroup struct {
	ID               string `json:"id"`
	Name             string `json:"name"`
	Platform         string `json:"platform"`
	SubscriptionType string `json:"subscriptionType,omitempty"`
}
type readTarget struct {
	AccountID         string            `json:"accountId"`
	AccountName       string            `json:"accountName"`
	AccountPlatform   string            `json:"accountPlatform"`
	ModelMapping      map[string]string `json:"modelMapping,omitempty"`
	ModelMappingKnown bool              `json:"modelMappingKnown"`
	OpenAIPassthrough bool              `json:"openAIPassthrough,omitempty"`
	RequestedModel    string            `json:"requestedModel,omitempty"`
	UpstreamModel     string            `json:"upstreamModel,omitempty"`
	MappingStatus     string            `json:"mappingStatus,omitempty"`
	SiteID            string            `json:"siteId,omitempty"`
	SiteName          string            `json:"siteName,omitempty"`
	SitePlatform      upstream.Platform `json:"sitePlatform,omitempty"`
	SiteEnabled       *bool             `json:"siteEnabled,omitempty"`
	UpstreamGroupID   string            `json:"upstreamGroupId,omitempty"`
	UpstreamGroupName string            `json:"upstreamGroupName,omitempty"`
	PlatformSource    string            `json:"platformSource,omitempty"`
	UpstreamPlatform  string            `json:"upstreamPlatform,omitempty"`
	Status            string            `json:"status"`
	Reason            string            `json:"reason,omitempty"`
	Retryable         bool              `json:"retryable"`
}
type selectedSite struct {
	site    *upstream.Site
	version time.Time
}

func (u *upstreamReadService) groups(ctx context.Context, owner chanshui.Owner, allowed func(context.Context) bool) ([]upstream.AdminGroupInfo, upstream.Session, error) {
	session, exists, err := u.sessions.StoredSession(ctx, owner.UserID, owner.WorkspaceID)
	if err != nil || !exists || session.Platform != upstream.PlatformSub2API {
		return nil, session, errors.New("当前主站没有可用登录，请进入当前工作区重新登录主站")
	}
	groups, err := u.mainGroups(ctx, session, allowed)
	return groups, session, err
}

func (u *upstreamReadService) mainGroups(ctx context.Context, session upstream.Session, allowed func(context.Context) bool) ([]upstream.AdminGroupInfo, error) {
	scope, err := upstream.WithAIRead(ctx, session.BaseURL, true, allowed, u.slots)
	if err != nil {
		return nil, err
	}
	groups, err := u.platform.FetchAdminAllGroupsContext(scope, session)
	if err != nil {
		return nil, errors.New("主站分组读取失败：" + safeReadReason(err))
	}
	return groups, nil
}

func (u *upstreamReadService) targets(ctx context.Context, owner chanshui.Owner, groupID string, models, siteIDs []string, allowed func(context.Context) bool, station ...bool) ([]readTarget, map[string]selectedSite, error) {
	groups, session, err := u.groups(ctx, owner, allowed)
	if err != nil {
		return nil, nil, err
	}
	var group upstream.AdminGroupInfo
	for _, item := range groups {
		if item.ID == groupID {
			group = item
			break
		}
	}
	if group.ID == "" {
		return nil, nil, errReadGroup
	}
	scope, err := upstream.WithAIRead(ctx, session.BaseURL, true, allowed, u.slots)
	if err != nil {
		return nil, nil, err
	}
	roster, err := u.platform.ListAdminGroupAccountsContext(scope, session, group)
	if err != nil {
		return nil, nil, errors.New("主站选定分组的账号读取失败：" + safeReadReason(err))
	}
	return u.targetsFromRoster(ctx, owner, groupID, models, siteIDs, roster, len(station) > 0 && station[0])
}

// Project the selected models and their local bindings from the authorized
// group roster. Main-query can reuse the same roster for other views.
func (u *upstreamReadService) targetsFromRoster(ctx context.Context, owner chanshui.Owner, groupID string, models, siteIDs []string, roster []upstream.AdminGroupAccountInfo, stationRead bool) ([]readTarget, map[string]selectedSite, error) {
	ids := make([]string, 0, len(roster))
	for _, a := range roster {
		if len(a.GroupIDs) == 0 || slices.Contains(a.GroupIDs, groupID) {
			ids = append(ids, a.ID)
		}
	}
	bindings, err := u.bindings.scopedBindings(ctx, owner, ids)
	if err != nil {
		return nil, nil, errors.New("读取选定分组的上游绑定失败，请检查调度站数据库后重试")
	}
	byAccount := map[string][]safeBinding{}
	for _, b := range bindings {
		if b.AdminPlatform == "" || b.AdminPlatform == string(upstream.PlatformSub2API) {
			byAccount[b.AccountID] = append(byAccount[b.AccountID], b)
		}
	}
	sites := map[string]selectedSite{}
	targets := []readTarget{}
	for _, a := range roster {
		if len(a.GroupIDs) > 0 && !slices.Contains(a.GroupIDs, groupID) {
			continue
		}
		t := readTarget{AccountID: a.ID, AccountName: a.Name, AccountPlatform: a.Platform, ModelMapping: a.ModelMapping, ModelMappingKnown: a.ModelMappingKnown, OpenAIPassthrough: a.OpenAIPassthrough, Status: "not_mapped", Reason: "主站账号尚未绑定上游，请在调价映射中核对"}
		rows := byAccount[a.ID]
		switch {
		case len(rows) > 1:
			t.Reason = "主站账号存在多个上游绑定，请核对调价映射中的对应关系"
		case len(rows) == 1:
			b := rows[0]
			t.SiteID, t.UpstreamGroupID, t.UpstreamGroupName = b.SiteID, b.GroupID, b.GroupName
			if len(siteIDs) > 0 && !slices.Contains(siteIDs, b.SiteID) {
				continue
			}
			if b.Status != "" && b.Status != "active" {
				t.Reason = "上游绑定当前不可用，请核对调价映射"
				break
			}
			item, exists := sites[b.SiteID]
			if !exists {
				version, e := u.bindings.siteVersion(ctx, owner, b.SiteID)
				if e == nil {
					site, e := u.sites.GetAIReadSite(ctx, owner.UserID, owner.WorkspaceID, b.SiteID)
					currentVersion, versionErr := u.bindings.siteVersion(ctx, owner, b.SiteID)
					if e == nil && versionErr == nil && currentVersion.Equal(version) && site != nil && site.UserID == owner.UserID && site.AdminAccountID == owner.WorkspaceID {
						item = selectedSite{site, version}
					}
				}
				sites[b.SiteID] = item
			}
			if item.site == nil {
				t.Reason = "绑定的站点不存在或不属于当前工作区，请核对调价映射"
				break
			}
			site := item.site
			enabled := site.IsEnabled()
			t.SiteName, t.SitePlatform, t.SiteEnabled = site.Name, site.Platform, &enabled
			if !enabled || (!stationRead && site.Settings.PriceAdapter == "off") {
				t.Status, t.Reason = "disabled", "本站已停用或已停止价格读取，请在上游站点设置中核对"
				if stationRead {
					t.Reason = "本站已停用，请在上游站点设置中核对"
				}
				break
			}
			if !stationRead && b.GroupID == "" && (site.Platform != upstream.PlatformNewAPI || b.GroupName == "") {
				t.Reason = "绑定缺少可确认的上游组编号，请核对调价映射"
				break
			}
			if !stationRead && site.Platform == upstream.PlatformSub2API {
				if id, e := strconv.ParseInt(b.GroupID, 10, 64); e != nil || id <= 0 || strconv.FormatInt(id, 10) != b.GroupID {
					t.Reason = "绑定的 SUB 分组编号无效，请核对调价映射"
					break
				}
			}
			if upstream.SiteReadAuthError(site) != nil {
				t.Status, t.Reason = "not_authorized", "本站上次登录已被拒绝或尚未验证，请在上游站点编辑中重新登录"
				break
			}

			t.Status, t.Reason = "ok", ""
			if site.Platform == upstream.PlatformSub2API {
				for _, g := range site.Metrics.Groups {
					if g.ID == b.GroupID && g.Platform != nil {
						t.UpstreamPlatform = knownPricePlatform(*g.Platform)
						if stationRead && validReadText(*g.Platform, 128) && *g.Platform != "composite" && !strings.Contains(*g.Platform, ",") {
							t.UpstreamPlatform = *g.Platform
						}
						if t.UpstreamPlatform != "" {
							t.PlatformSource = "saved_group"
						}
						break
					}
				}
			}
		}
		if len(models) == 0 {
			targets = append(targets, t)
			continue
		}
		for _, name := range models {
			result := t
			result.RequestedModel, result.UpstreamModel = name, name
			result.MappingStatus = "name_only"
			if t.AccountPlatform == "openai" && t.OpenAIPassthrough {
				result.MappingStatus = "passthrough"
			} else if t.ModelMappingKnown {
				result.UpstreamModel = modelcatalog.MappedModel(t.ModelMapping, name)
				result.MappingStatus = "mapped"
				if len(t.ModelMapping) > 0 {
					_, matched := t.ModelMapping[name]
					for key := range t.ModelMapping {
						if strings.HasSuffix(key, "*") && strings.HasPrefix(name, strings.TrimSuffix(key, "*")) {
							matched = true
							break
						}
					}
					if !matched {
						result.MappingStatus = "not_mapped"
						if stationRead {
							result.UpstreamModel = name
							result.MappingStatus = "name_only"
						} else {
							result.Status, result.Reason = "not_mapped", "主站账号的已知模型映射不包含所选模型"
						}
					}
				}
			}
			if result.UpstreamModel == "" || !validReadText(result.UpstreamModel, 256) {
				if stationRead {
					result.UpstreamModel, result.MappingStatus = name, "name_only"
				} else {
					result.Status, result.Reason = "not_mapped", "实际模型名无法确定，请核对主站账号的模型映射"
				}
			}
			// The price result references only the selected model, not all unrelated mapping entries.
			result.ModelMapping = nil
			targets = append(targets, result)
		}
	}
	return targets, sites, nil
}

var errReadGroup = errors.New("当前工作区没有所选主站分组，请先查询上游分组目录")

func validReadText(value string, max int) bool {
	return len(value) <= max && modelcatalog.ValidText(value)
}
func knownPricePlatform(value string) string {
	switch value {
	case "openai", "anthropic", "gemini", "antigravity", "kimi", "zhipu", "deepseek", "minimax", "ollama", "qwen":
		return value
	default:
		return ""
	}
}

func (s *Service) readAuthorization(r *http.Request, owner chanshui.Owner) func(context.Context) bool {
	ips := sourceIP(r)
	return func(ctx context.Context) bool {
		list, err := s.store.workspaces(ctx, ips, owner.WorkspaceID, true)
		return err == nil && len(list) == 1 && list[0].Owner == owner
	}
}

func (s *Service) readContext(w http.ResponseWriter, r *http.Request) (chanshui.Owner, context.Context, func(context.Context) bool, func(), bool) {
	owner, ok := s.owner(w, r, r.URL.Query().Get("workspaceId"), true)
	if !ok {
		return owner, nil, nil, nil, false
	}
	if !s.upstreamRead.begin(owner) {
		fail(w, 429, makeProblem("read", "当前工作区已有上游读取，请等待这次查询结束后重试", "not_started", true))
		return owner, nil, nil, nil, false
	}
	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	done := func() { cancel(); s.upstreamRead.end(owner) }
	return owner, ctx, s.readAuthorization(r, owner), done, true
}

func readReply(w http.ResponseWriter, r *http.Request, allowed func(context.Context) bool, result any) {
	if !allowed(r.Context()) {
		fail(w, 403, makeProblem("permission", "上游数据读取许可或 IP 已变化，请检查 AI 调用设置后重试；未返回查询结果", "not_started", false))
		return
	}
	reply(w, 200, result)
}

func readFailure(w http.ResponseWriter, err error) {
	status := 503
	if errors.Is(err, errReadGroup) {
		status = 422
	}
	// Internal scope errors are deliberately user-facing constants.
	fail(w, status, makeProblem("upstream", err.Error(), "not_started", true))
}

func (s *Service) upstreamGroups(w http.ResponseWriter, r *http.Request) {
	owner, ctx, allowed, done, ok := s.readContext(w, r)
	if !ok {
		return
	}
	defer done()
	groups, _, err := s.upstreamRead.groups(ctx, owner, allowed)
	if err != nil {
		readFailure(w, err)
		return
	}
	out := make([]readGroup, 0, len(groups))
	for _, g := range groups {
		out = append(out, readGroup{g.ID, g.Name, g.Platform, g.SubscriptionType})
	}
	readReply(w, r, allowed, map[string]any{"workspaceId": owner.WorkspaceID, "groups": out})
}

func (s *Service) upstreamTargets(w http.ResponseWriter, r *http.Request) {
	group := r.URL.Query().Get("groupId")
	if !validReadText(group, 128) {
		fail(w, 422, makeProblem("group", "请指定有效的主站分组编号", "not_started", true))
		return
	}
	owner, ctx, allowed, done, ok := s.readContext(w, r)
	if !ok {
		return
	}
	defer done()
	targets, _, err := s.upstreamRead.targets(ctx, owner, group, nil, nil, allowed)
	if err != nil {
		readFailure(w, err)
		return
	}
	readReply(w, r, allowed, map[string]any{"workspaceId": owner.WorkspaceID, "groupId": group, "targets": targets})
}

type historyWindow struct {
	StartDate string    `json:"startDate"`
	EndDate   string    `json:"endDate"`
	Timezone  string    `json:"timezone"`
	From      time.Time `json:"from"`
	To        time.Time `json:"to"`
}

func parsePriceWindow(q url.Values, now time.Time) (historyWindow, error) {
	start, end := q.Get("historyStartDate"), q.Get("historyEndDate")
	today := businesstime.DateAt(now)
	if start == "" && end == "" {
		start, end = businesstime.DateAt(now.AddDate(0, 0, -6)), today
	}
	from, _, err := businesstime.Bounds(start)
	_, to, endErr := businesstime.Bounds(end)
	if err != nil || endErr != nil || start > end || end > today || start < businesstime.DateAt(now.AddDate(0, 0, -29)) || to.Sub(from) > 30*24*time.Hour {
		return historyWindow{}, errors.New("历史日期须同时指定，且在最近 30 个新加坡日历日内")
	}
	return historyWindow{start, end, businesstime.Timezone, from, to}, nil
}

func validReadList(list []string, max int) bool {
	if max > 0 && len(list) > max {
		return false
	}
	for _, value := range list {
		if !validReadText(value, 256) {
			return false
		}
	}
	return true
}

func uniqueReadList(values []string) []string {
	result := []string{}
	for _, value := range values {
		if !slices.Contains(result, value) {
			result = append(result, value)
		}
	}
	return result
}

func (s *Service) upstreamModelPrices(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	models, sites := uniqueReadList(q["model"]), uniqueReadList(q["siteId"])
	group := q.Get("groupId")
	now := time.Now().UTC()
	window, err := parsePriceWindow(q, now)
	if err != nil || !validReadText(group, 128) || len(models) == 0 || !validReadList(models, 20) || !validReadList(sites, 0) {
		fail(w, 422, makeProblem("input", "请选择主站分组、1至20个不同模型和合法的最近30日历史范围；未读取上游", "not_started", true))
		return
	}
	owner, ctx, allowed, done, ok := s.readContext(w, r)
	if !ok {
		return
	}
	defer done()
	targets, selected, err := s.upstreamRead.targets(ctx, owner, group, models, sites, allowed)
	if err != nil {
		readFailure(w, err)
		return
	}
	for _, id := range sites {
		found := false
		for _, target := range targets {
			if target.SiteID == id {
				found = true
				break
			}
		}
		if !found {
			fail(w, 422, makeProblem("site", "所选站点未绑定当前主站分组的账号，请先查询该组上游目标目录", "not_started", true))
			return
		}
	}

	prices := s.upstreamRead.prices(ctx, owner, targets, selected, window, allowed)
	readReply(w, r, allowed, map[string]any{"workspaceId": owner.WorkspaceID, "groupId": group, "requestedModels": models, "requestedSiteIds": sites, "queriedAt": now, "targets": targets, "prices": prices})
}

func priceKey(parts ...string) string {
	raw, _ := json.Marshal(parts)
	return string(raw)
}
func sitePriceKey(owner chanshui.Owner, item selectedSite) string {
	return priceKey(owner.UserID, owner.WorkspaceID, item.site.ID, item.version.UTC().Format(time.RFC3339Nano), item.site.BaseURL, string(item.site.Platform), item.site.Settings.PriceAdapter)
}

// A definite station rejection must not be reported as a transient network error.
func readErrorStatus(err error) (string, bool) {
	var response *upstream.RequestError
	if errors.As(err, &response) {
		switch response.StatusCode {
		case 401, 403:
			return "not_authorized", false
		case 404:
			return "not_supported", false
		}
	}
	return "network_error", true
}

func safeReadReason(err error) string {
	if err == nil {
		return ""
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return "读取时间已到，请减少模型或站点数量后重试"
	}
	var response *upstream.RequestError
	if errors.As(err, &response) {
		switch response.StatusCode {
		case 401, 403:
			return "站方拒绝读取，请核对本站登录及读取权限"
		case 404:
			return "本站未提供此目录或接口，请核对站点版本和设置"
		case 429:
			return "站方限制请求频率，请稍后重试"
		default:
			if response.StatusCode >= 300 && response.StatusCode < 400 {
				return "站方要求跳转，请核对保存的本站 API 地址"
			}
		}
		return "站方接口返回错误，请核对本站服务状态后重试"
	}
	// The restricted reader produces fixed local messages only.
	return strings.TrimSpace(err.Error())
}
