package upstream

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"transithub/backend/internal/shared/modelcatalog"
)

type Platform string

const (
	PlatformAuto    Platform = "auto"
	PlatformNewAPI  Platform = "newapi"
	PlatformSub2API Platform = "sub2api"
)

type Status string

const (
	StatusConnecting Status = "connecting"
	StatusSyncing    Status = "syncing"
	StatusConnected  Status = "connected"
	StatusError      Status = "error"
)

const (
	ErrorNotFound        = "admin.upstream.errors.notFound"
	ErrorInvalidURL      = "admin.upstream.errors.invalidUrl"
	ErrorAuth            = "admin.upstream.errors.auth"
	ErrorNetwork         = "admin.upstream.errors.network"
	ErrorRequest         = "admin.upstream.errors.request"
	ErrorInvalidResponse = "admin.upstream.errors.invalidResponse"
	ErrorUnsupported     = "admin.upstream.errors.unsupported"
	ErrorDisabled        = "admin.upstream.errors.disabled"
	ErrorUnknown         = "admin.upstream.errors.unknown"
	// ErrorSub2APIBulkUpdateUnsupported 表示当前 Sub2API 站点没有字段级批量更新能力。
	// 调度优先级/状态更新遇到该能力缺失时必须要求升级，绝不回退到整对象回写。
	ErrorSub2APIBulkUpdateUnsupported = "admin.upstream.errors.sub2APIBulkUpdateUnsupported"
)

// SSE 同步流事件类型。
const (
	SyncEventSyncing  = "syncing"
	SyncEventDone     = "done"
	SyncEventError    = "error"
	SyncEventComplete = "complete"
)

// SyncEvent 是 SSE 同步流中每个 data: 行的 JSON 载荷。
// 前端通过 event 字段判断当前阶段并更新对应站点卡片的进度。
type SyncEvent struct {
	Event       string    `json:"event"`
	SiteID      string    `json:"siteId"`
	Attempt     int       `json:"attempt,omitempty"`
	MaxRetry    int       `json:"maxRetry,omitempty"`
	Site        *Response `json:"site,omitempty"`
	ErrorKey    string    `json:"errorKey,omitempty"`
	ErrorDetail string    `json:"errorDetail,omitempty"`
}

// SyncEventCallback 是 SSE 事件的推送回调，由 handler 注入，
// 负责将事件序列化并写入 ResponseWriter。
type SyncEventCallback func(SyncEvent)

// SyncSiteResult 是站点同步的安全终态，仅用于进程内刷新编排和页面结果。
// 它不包含上游响应体、URL 参数或任何凭据。
type GroupRatesWarning struct {
	Message string `json:"message"`
	Detail  string `json:"detail"`
	Next    string `json:"next"`
}

// GroupSnapshotAudit is limited to the current fetch and never enters either store.
type GroupSnapshotAudit struct {
	AllowUpdate  bool
	AllowCleanup bool
	Issue        string
}

type SyncSiteResult struct {
	GroupRatesWarning *GroupRatesWarning `json:"groupRatesWarning,omitempty"`
	SiteID            string             `json:"siteId"`
	Status            string             `json:"status"`
	ErrorKey          string             `json:"errorKey,omitempty"`
	ErrorDetail       string             `json:"errorDetail,omitempty"`
}

type AuthMode string

const (
	AuthModePassword AuthMode = "password"
	AuthModeToken    AuthMode = "token"
	AuthModeUserKey  AuthMode = "user_key"
)

type MetricValue struct {
	Value   *float64 `json:"value"`
	Display string   `json:"display"`
}

type GroupInfo struct {
	ID                string   `json:"id"`
	Name              string   `json:"name"`
	Platform          *string  `json:"platform"`
	Multiplier        *float64 `json:"multiplier"`
	MultiplierDisplay string   `json:"multiplierDisplay"`
	// TodayCost 是上游分组当天累计成本的核算金额。它只在响应组装时从 Redis
	// 短期样本合并，不写入上游平台分组配置。
	TodayCost           *float64   `json:"todayCost,omitempty"`
	CostMode            string     `json:"costMode,omitempty"`
	CostSource          string     `json:"costSource,omitempty"`
	CostReason          string     `json:"costReason,omitempty"`
	CostComplete        bool       `json:"costComplete"`
	CostObservedAt      *time.Time `json:"costObservedAt,omitempty"`
	SiteReportedCost    *float64   `json:"siteReportedCost,omitempty"`
	GroupAttributedCost *float64   `json:"groupAttributedCost,omitempty"`
	UnattributedCost    *float64   `json:"unattributedCost,omitempty"`
	MultiplierMode      string     `json:"multiplierMode,omitempty"`
	// 以下字段为 sub2api 专属倍率合并规则新增的向后兼容字段：/groups/available 默认倍率
	// 与 /groups/rates 专属倍率覆盖后，Multiplier 始终表示最终生效倍率；这些字段仅供前端
	// 展示"默认倍率 -> 专属倍率"提示，不参与业务计算。旧数据缺少这些字段时 omitempty 生效，
	// 前端按无专属倍率处理。
	DefaultMultiplier          *float64 `json:"defaultMultiplier,omitempty"`
	DefaultMultiplierDisplay   string   `json:"defaultMultiplierDisplay,omitempty"`
	DedicatedMultiplier        *float64 `json:"dedicatedMultiplier,omitempty"`
	DedicatedMultiplierDisplay string   `json:"dedicatedMultiplierDisplay,omitempty"`
	HasDedicatedMultiplier     bool     `json:"hasDedicatedMultiplier"`
	DetectedPlatforms          []string `json:"detectedPlatforms,omitempty"`
	ModelAvailability          string   `json:"modelAvailability,omitempty"`
}

func (g *GroupInfo) UnmarshalJSON(data []byte) error {
	type groupInfo GroupInfo
	raw := struct {
		*groupInfo
		DetectedPlatforms json.RawMessage `json:"detectedPlatforms"`
		ModelAvailability json.RawMessage `json:"modelAvailability"`
	}{groupInfo: (*groupInfo)(g)}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	if raw.DetectedPlatforms != nil {
		g.DetectedPlatforms = modelcatalog.DecodeCategories(raw.DetectedPlatforms)
	}
	if raw.ModelAvailability != nil {
		g.ModelAvailability = modelcatalog.DecodeAvailability(raw.ModelAvailability)
	}
	return nil
}

// SnapshotGroup and SnapshotWriter keep upstream decoupled from the group_rates
// module while still allowing successful metric refreshes to publish multiplier
// history. Any implementation can be injected by the HTTP server assembly layer.
type SnapshotGroup struct {
	MultiplierMode string
	ID             string
	Name           string
	Platform       *string
	Multiplier     *float64
}

type SnapshotWriter interface {
	SaveSiteSnapshot(ctx context.Context, userID string, adminAccountID string, siteID string, siteName string, sitePlatform Platform, groups []SnapshotGroup, lastSyncedAt int64, sourceRowVersion string, allowCleanup bool) error
}

type Metrics struct {
	DisplayCurrency       *DisplayCurrency       `json:"displayCurrency,omitempty"`
	GroupSnapshotAudit    *GroupSnapshotAudit    `json:"-"`
	RateNoticeObservation *RateNoticeObservation `json:"rateNoticeObservation,omitempty"`
	Balance               MetricValue            `json:"balance"`
	TodayConsume          MetricValue            `json:"todayConsume"`
	TodayNetConsume       *TodayNetConsume       `json:"todayNetConsume,omitempty"`
	todayConsumeDirect    bool
	TotalConsume          MetricValue `json:"totalConsume"`
	HistoryRecharge       MetricValue `json:"historyRecharge"`
	// SubscriptionExpireAt 是 New API 有效订阅中最近的到期时间；没有订阅时为空。
	SubscriptionExpireAt *time.Time  `json:"subscriptionExpireAt,omitempty"`
	Group                GroupInfo   `json:"group"`
	Groups               []GroupInfo `json:"groups"`
	// TodayConsumeDate 是 TodayConsume 对应的新加坡业务日期（"2006-01-02"）。
	// 同步时由上游同步入口统一写入，用于日期归属校验。空字符串表示尚未记录。
	TodayConsumeDate        string `json:"todayConsumeDate,omitempty"`
	TodayConsumeTimezone    string `json:"todayConsumeTimezone,omitempty"`
	TodayConsumeErrorDetail string `json:"todayConsumeErrorDetail,omitempty"`
	// TodayConsumeAt 是 TodayConsume 的实际采集时间，用于缓存时效校验。
	TodayConsumeAt *time.Time `json:"todayConsumeAt,omitempty"`
	// A missing status in legacy data means ok. Failed reads only store safe metadata.
	TodayConsumeStatus       string     `json:"todayConsumeStatus,omitempty"`
	TodayConsumeErrorKey     string     `json:"todayConsumeErrorKey,omitempty"`
	TodayConsumeUpstreamCode string     `json:"todayConsumeUpstreamCode,omitempty"`
	TodayConsumeHTTPStatus   int        `json:"todayConsumeHTTPStatus,omitempty"`
	TodayConsumeFailedAt     *time.Time `json:"todayConsumeFailedAt,omitempty"`
}

// CostFetchMeta 是 FetchCostForDate 的返回元数据，定义在 upstream 包中以避免循环依赖。
type CostFetchMeta struct {
	Source     string // "account_level" 或 "key_sum_best_effort"
	KeyCount   int    // 仅 key_sum_best_effort 时有值
	ObservedAt time.Time
}

type CreateRequest struct {
	VideoSite *bool `json:"videoSite,omitempty"`
	// ForceSave only stores an unverified Sub2API token site; it never logs in.
	ForceSave    bool     `json:"forceSave,omitempty"`
	Name         string   `json:"name"`
	SiteURL      string   `json:"siteUrl"`
	WebsiteURL   string   `json:"websiteUrl"`
	APIURL       string   `json:"apiUrl"`
	Platform     Platform `json:"platform"`
	AuthMode     AuthMode `json:"authMode"`
	Account      string   `json:"account"`
	Password     string   `json:"password"`
	AccessToken  string   `json:"accessToken"`
	RefreshToken string   `json:"refreshToken"`
	TokenType    string   `json:"tokenType"`
	UserID       string   `json:"userId"`
	Remark       string   `json:"remark"`
	RechargeRate float64  `json:"rechargeRate"`
	// Pinned 只在新增时可选提交；修改站点资料不带此字段，置顶走 /pinned。
	Pinned bool `json:"pinned"`
}

type UpdateRequest struct {
	VideoSite              *bool    `json:"videoSite,omitempty"`
	ConfirmDomainMigration bool     `json:"confirmDomainMigration,omitempty"`
	Name                   string   `json:"name"`
	SiteURL                string   `json:"siteUrl"`
	WebsiteURL             *string  `json:"websiteUrl,omitempty"`
	APIURL                 *string  `json:"apiUrl,omitempty"`
	Platform               Platform `json:"platform"`
	AuthMode               AuthMode `json:"authMode"`
	Account                string   `json:"account"`
	Password               string   `json:"password"`
	AccessToken            string   `json:"accessToken"`
	RefreshToken           string   `json:"refreshToken"`
	TokenType              string   `json:"tokenType"`
	UserID                 string   `json:"userId"`
	Remark                 string   `json:"remark"`
	RechargeRate           float64  `json:"rechargeRate"`
}

type UpdateEnabledRequest struct {
	Enabled bool `json:"enabled"`
}

// UpdatePinnedRequest 只改变上游站点页的排列顺序，不影响刷新、统计或主站。
type UpdatePinnedRequest struct {
	Pinned bool `json:"pinned"`
}

// SiteSettings 保存站点视频选择和余额预警覆盖，nil 表示沿用原默认值。
type SiteSettings struct {
	PriceAdapter     string   `json:"priceAdapter,omitempty"`
	VideoSite        *bool    `json:"videoSite,omitempty"`
	BalanceThreshold *float64 `json:"balanceThreshold"`
}

type Site struct {
	ID                string       `json:"id"`
	UserID            string       `json:"-"`
	AdminAccountID    string       `json:"-"`
	Name              string       `json:"name"`
	BaseURL           string       `json:"baseUrl"`
	WebsiteURL        string       `json:"websiteUrl"`
	APIURL            string       `json:"apiUrl"`
	Platform          Platform     `json:"platform"`
	RequestedPlatform Platform     `json:"requestedPlatform"`
	Account           string       `json:"account"`
	Remark            string       `json:"remark"`
	RechargeRate      float64      `json:"rechargeRate"`
	Enabled           *bool        `json:"enabled"`
	Pinned            bool         `json:"pinned"`
	Status            Status       `json:"status"`
	ErrorKey          *string      `json:"errorKey"`
	Metrics           Metrics      `json:"metrics"`
	Settings          SiteSettings `json:"settings"`
	LastSyncedAt      *int64       `json:"lastSyncedAt"`
	Session           *Session     `json:"-"`
}

type SiteSyncRetry struct {
	Phase       string `json:"phase"`
	Attempted   int    `json:"attempted"`
	ErrorKey    string `json:"errorKey,omitempty"`
	ErrorDetail string `json:"errorDetail,omitempty"`
}

type Response struct {
	GroupRatesWarning *GroupRatesWarning `json:"groupRatesWarning,omitempty"`
	SyncRetry         *SiteSyncRetry     `json:"syncRetry,omitempty"`
	ID                string             `json:"id"`
	UserID            string             `json:"-"`
	AdminAccountID    string             `json:"-"`
	Name              string             `json:"name"`
	BaseURL           string             `json:"baseUrl"`
	WebsiteURL        string             `json:"websiteUrl"`
	APIURL            string             `json:"apiUrl"`
	Platform          Platform           `json:"platform"`
	RequestedPlatform Platform           `json:"requestedPlatform"`
	AuthMode          AuthMode           `json:"authMode"`
	Account           string             `json:"account"`
	Remark            string             `json:"remark"`
	RechargeRate      float64            `json:"rechargeRate"`
	Enabled           *bool              `json:"enabled"`
	Pinned            bool               `json:"pinned"`
	Status            Status             `json:"status"`
	ErrorKey          *string            `json:"errorKey"`
	Metrics           Metrics            `json:"metrics"`
	Settings          SiteSettings       `json:"settings"`
	LastSyncedAt      *int64             `json:"lastSyncedAt"`

	syncTimedOut         bool
	netCostSyncStartedAt time.Time
	netCostSummaryDirect bool
	netCostSession       *Session
}

func enabledOrDefault(enabled *bool) bool {
	return enabled == nil || *enabled
}

func (s *Site) IsEnabled() bool {
	return s != nil && enabledOrDefault(s.Enabled)
}

func (r Response) IsEnabled() bool {
	return enabledOrDefault(r.Enabled)
}

type Session struct {
	AuthMode AuthMode `json:",omitempty"`
	Platform Platform
	BaseURL  string
	Cookie   string
	UserID   string
	// UserIDConfirmed 表示用户编号来自已核实的上游响应，而非用户手填。
	UserIDConfirmed bool `json:",omitempty"`
	AccessToken     string
	// AdminAPIKey 是 Sub2API 管理路由使用的 Admin API Key，通过 x-api-key 发送。
	// 它与用户 JWT/AccessToken 分开保存，避免被误发到普通用户路由。
	AdminAPIKey  string `json:",omitempty"`
	RefreshToken string
	TokenType    string
	// ExpiresAt 是 access token 过期的毫秒时间戳，来自登录/刷新响应的 expires_in。
	// 临期时由 refreshIfNeeded 用 refresh token 自动换新（refresh token 本身无过期时间）。
	ExpiresAt *int64
	// QuotaPerUnit 是 new-api 的 quota 换算单位（来自 /api/status 的 quota_per_unit 字段）。
	// sub2api 不使用此字段。为 0 时回退到默认值 500000。
	QuotaPerUnit float64
}

// IsAuthenticated 按平台判断会话是否有效（已持有登录凭证）。
// sub2api 支持用户 AccessToken 或 Admin API Key；new-api 需要 UserID，
// 并支持 Cookie 会话或“个人设置 -> 系统访问令牌”生成的 Access Token。
func (s Session) IsAuthenticated() bool {
	switch s.Platform {
	case PlatformNewAPI:
		return strings.TrimSpace(s.UserID) != "" &&
			(strings.TrimSpace(s.Cookie) != "" || strings.TrimSpace(s.AccessToken) != "")
	case PlatformSub2API:
		return strings.TrimSpace(s.AccessToken) != "" || strings.TrimSpace(s.AdminAPIKey) != ""
	default:
		return strings.TrimSpace(s.AccessToken) != "" || strings.TrimSpace(s.AdminAPIKey) != "" ||
			(strings.TrimSpace(s.Cookie) != "" && strings.TrimSpace(s.UserID) != "")
	}
}

// Sub2APIKeyItem 表示从上游 Sub2API 站点获取的单个 API Key 信息。
// 用于手动绑定时展示 key 列表供用户选择。
type Sub2APIKeyItem struct {
	// Internal evidence from the same selective token read; nil means unknown,
	// while a non-nil empty value explicitly means no fixed group.
	NewAPIGroup       *string `json:"-"`
	NewAPIGroupSource string  `json:"-"`
	ID                string  `json:"id"`
	Key               string  `json:"key"`
	Name              string  `json:"name"`
	GroupID           string  `json:"groupId"`
	GroupName         string  `json:"groupName"`
	Status            string  `json:"status"`
}

type LoginResult struct {
	Platform Platform
	Session  Session
	Metrics  Metrics
	// MetricsError keeps the original whole-metrics failure for domain migration.
	// Same-address NewAPI password login retains its historical fallback behavior.
	MetricsError error
}

type GroupDailyStat struct {
	GroupID         string  `json:"groupId,omitempty"`
	GroupName       string  `json:"groupName"`
	TodayActualCost float64 `json:"todayActualCost"`
}

// AdminUsageStats 是管理员按账号/渠道和分组过滤后的用量统计。
// TotalActualCost 是主站用户实际扣费；TotalAccountCost 是主站账号口径成本，
// 两者都不等同于外部上游 Key 账单，调用方必须明确选择成本来源。
type AdminUsageStats struct {
	TotalActualCost  float64
	TotalAccountCost *float64
	TotalRequests    int64
}

type AdminSiteBalance struct {
	Balance float64 `json:"balance"`
}

// BalanceFilter 控制统计站点用户余额时的过滤条件。
// 由仪表盘模块创建，传递给 PlatformService 在分页遍历用户时应用。
type BalanceFilter struct {
	ExcludeAdmin    bool      // 是否排除 admin 角色用户
	ExcludeBalances []float64 // 需要排除的精确余额值（如 0、0.1、1 等）
}

// Sub2APIAdminUser 是 GET /api/v1/admin/users/:id 返回的用户详情中，工单模块"Sub2API 用户
// 资料"弹窗需要展示的只读字段。字段在远端响应中不存在或类型不匹配时保持零值/nil，
// 由调用方（tickets.Service）按需降级展示，不在这里伪造数据。
type Sub2APIAdminUser struct {
	ID            string
	Notes         string
	Email         string
	Username      string
	Role          string
	Status        string
	Balance       *float64
	FrozenBalance *float64
	Concurrency   *int
	RPMLimit      *int
	CreatedAt     *time.Time
	LastUsedAt    *time.Time
}

// Sub2APIAdminUsersQuery 是 Sub2API admin 用户分页列表的安全查询对象。
// 调用方只能通过这些显式字段影响远端查询，PlatformService 会继续做白名单和分页夹紧。
type Sub2APIAdminUsersQuery struct {
	IncludeSubscriptions *bool
	StrictPagination     bool
	Page                 int
	PageSize             int
	Status               string
	Role                 string
	Search               string
	SortBy               string
	SortOrder            string
	Timezone             string
}

type Sub2APIAdminUsersPage struct {
	Items    []Sub2APIAdminUser
	Total    int
	Page     int
	PageSize int
	Pages    int
	// TotalKnown/PagesKnown let batch jobs distinguish real upstream pagination
	// metadata from local fallbacks, so all-mode jobs never silently truncate an
	// unknown-length user stream.
	TotalKnown bool
	PagesKnown bool
}

// Sub2APIAdminRedeemCode 是 Sub2API 管理端兑换码列表的一条只读记录。User 仅来自
// 上游响应的关联用户，不额外逐用户查询，避免全量查询放大为 N+1 请求。
type Sub2APIAdminRedeemCode struct {
	ID     string
	Type   string
	Value  float64
	Status string
	UsedBy string
	UsedAt *time.Time
	User   Sub2APIAdminUser
}

type Sub2APIAdminRedeemCodesQuery struct {
	Page      int
	PageSize  int
	Type      string
	Status    string
	SortBy    string
	SortOrder string
}

type Sub2APIAdminRedeemCodesPage struct {
	Items      []Sub2APIAdminRedeemCode
	Total      int
	Page       int
	PageSize   int
	Pages      int
	TotalKnown bool
	PagesKnown bool
}

// Sub2APIUserBreakdownQuery is the explicit contract for the Sub2API admin
// leaderboard source endpoint. The upstream end_date is exclusive.
type Sub2APIUserBreakdownQuery struct {
	StartDate string
	EndDate   string
	SortBy    string
	Limit     int
	Timezone  string
}

// Sub2APIUserBreakdownItem is one user row from
// /api/v1/admin/dashboard/user-breakdown. Optional token/cost fields stay at
// zero when older Sub2API deployments omit them.
type Sub2APIUserBreakdownItem struct {
	UserID       string
	Email        string
	Requests     int
	InputTokens  int64
	OutputTokens int64
	CacheTokens  int64
	TotalTokens  int64
	Cost         float64
	ActualCost   float64
}

type Sub2APIUserBreakdown struct {
	Users     []Sub2APIUserBreakdownItem
	StartDate string
	EndDate   string
}

// Sub2APIBalanceHistoryItem 是 Sub2API 用户余额/充值历史中的单条记录。
type Sub2APIBalanceHistoryItem struct {
	ID        string
	Type      string
	Amount    *float64
	Note      string
	CreatedAt *time.Time
}

// Sub2APIUserBalanceHistory 是 GET /api/v1/admin/users/:id/balance-history 的解析结果。
type Sub2APIUserBalanceHistory struct {
	Items          []Sub2APIBalanceHistoryItem
	Total          int
	TotalRecharged *float64
}

// KeyUsageTodayStat 是平台层返回的单个 key 今日消费统计（上游平台原始金额，未乘以站点 rechargeRate）。
type KeyUsageTodayStat struct {
	GroupID     string `json:",omitempty"`
	KeyIDs      []string
	Merged      bool
	KeyID       string
	KeyName     string
	GroupName   string
	TodayAmount float64
}

// KeyUsageTodayItem 是仪表盘「今日成本」下钻明细中单个 key 的聚合结果（已按站点 rechargeRate 换算）。
type KeyUsageTodayItem struct {
	KeyIDs       []string
	Merged       bool
	SiteID       string
	SiteName     string
	Platform     Platform
	KeyID        string
	KeyName      string
	GroupName    string
	TodayAmount  float64
	RawAmount    float64
	RechargeRate float64
}

type KeyUsageSiteResult struct {
	collectionTimeout time.Duration
	AttemptKeyGroups  map[string]string `json:"-"`
	Timezone          string            `json:"timezone,omitempty"`
	Status            string
	StartedAt         time.Time
	CollectedAt       *time.Time
	CoverageEnd       *time.Time
	SyncedRawCost     *float64
	CollectedRawCost  *float64
	ConsumeDate       string
	SiteID            string
	SiteName          string
	Platform          Platform
	RechargeRate      float64
	Complete          bool
	Error             string
	Items             []KeyUsageTodayItem
}

type KeyUsageForDateResult struct {
	AutoRefreshEnabled bool
	BusinessDate       string
	ExpectedSites      int
	CompletedSites     int
	Sites              []KeyUsageSiteResult
}

// KeyUsageCollectionError 表示跨多个上游站点采集 Key 用量时有站点失败。
// Items 仍由调用方通过正常返回值获得；FailedSites < TotalSites 时属于部分成功，
// 调用方可以展示已成功数据并明确标注缺失范围，而不必把失败站点静默当成零消费。
type KeyUsageCollectionError struct {
	FailedSites int
	TotalSites  int
	Cause       error
}

func (e *KeyUsageCollectionError) Error() string {
	if e == nil || e.Cause == nil {
		return ErrorRequest
	}
	return e.Cause.Error()
}

func (e *KeyUsageCollectionError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Cause
}

// BalanceBreakdownItem 是仪表盘「上游总余额」下钻明细中单个站点的余额展示数据。
// Balance/RawBalance 为 nil 表示该站点余额未知（未配置 rechargeRate 或尚未同步成功）。
type BalanceBreakdownItem struct {
	SiteID       string
	SiteName     string
	Platform     Platform
	Balance      *float64
	RawBalance   *float64
	RechargeRate float64
	LastSyncedAt *int64
	Status       Status
}

// SiteCostForDateResult 是单个上游站点按日成本查询的结果，由 FetchSiteCostsForDate 返回。
type SiteCostForDateResult struct {
	SiteID       string
	SiteName     string
	Platform     Platform
	RechargeRate float64
	RawCost      float64
	Meta         CostFetchMeta
	Err          error
}

// AccountGroupStat 是主站 dashboard/groups 接口返回的一行：某个分组在指定日期范围内的用量。
// GroupID 为 "0" 表示没有设置分组的用量。
type AccountGroupStat struct {
	GroupID      string
	GroupName    string
	ActualCost   float64 // actual_cost：用户实际扣费，即分组营收
	StandardCost float64 // cost：标准价，用于按比例分摊成本
	Requests     *int64  // 按账号读取的有效请求笔数；nil 表示未确认
}

// AccountGroupUsage is one non-duplicated account/group row of the main-site matrix.
type AccountGroupUsage struct {
	AccountID, GroupID, GroupName string
	ActualCost, StandardCost      float64
	Requests                      int64
}
