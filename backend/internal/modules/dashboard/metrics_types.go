package dashboard

import "time"

// 结算状态常量。
const (
	SettlementStatusProvisional = "provisional"  // 首页访问写入的临时快照
	SettlementStatusFallback    = "fallback"     // 首页使用同一业务日旧成本写入的可展示快照
	SettlementStatusPartialHigh = "partial_high" // 高质量部分结算（覆盖率≥90%）
	SettlementStatusPartial     = "partial"      // 低质量部分结算（覆盖率<90%）
	SettlementStatusFinal       = "final"        // 所有站点成功的完整日结结果
	SettlementStatusMissing     = "missing"      // 占位：该日期无任何记录
	SettlementStatusUnavailable = "unavailable"  // 当前日没有可用于展示的成本/利润值
)

// CostQualityModeUnknown 表示历史快照没有记录成本质量元数据；它不表示金额字段不可用。
const CostQualityModeUnknown = "unknown"

// 数据来源常量。
const (
	SnapshotSourceLiveCache  = "live_cache"  // 首页请求时从内存缓存写入
	SnapshotSourceDatedQuery = "dated_query" // 日结任务按日期精确查询写入
	SnapshotSourceBackfill   = "backfill"    // 受控回填操作写入
)

// MetricsResponse 是 GET /api/dashboard/metrics 返回的实时指标数据。
// 所有金额均为核算金额，上游指标已乘以站点的 rechargeRate。
// TodayProfit/TodayPurchase/NetProfit 为 *float64，nil 表示该指标不可用。
type MetricsResponse struct {
	Date                        string                 `json:"date"`                       // 指标所属的固定新加坡业务日
	Timezone                    string                 `json:"timezone"`                   // 业务日时区，固定为 Asia/Singapore
	TodayProfit                 *float64               `json:"todayProfit"`                // 今日盈利额度；nil 表示营收不可用
	SiteBalance                 float64                `json:"siteBalance"`                // 站点用户总余额：所有非 admin 用户余额之和
	TodayPurchase               *float64               `json:"todayPurchase"`              // 今日进货额度；nil 表示成本不完整
	NetProfit                   *float64               `json:"netProfit"`                  // 今日净利润；任一分项为 nil 时为 nil
	ConfirmedCost               *float64               `json:"confirmedCost,omitempty"`    // 部分成本时的已确认成本下限
	NetProfitCeiling            *float64               `json:"netProfitCeiling,omitempty"` // 部分成本时的暂估净利润上限
	SettlementStatus            string                 `json:"settlementStatus,omitempty"` // final/fallback/partial/provisional/unavailable
	UpstreamBalance             float64                `json:"upstreamBalance"`            // 上游总余额：所有上游站点余额（核算金额）之和
	GroupCount                  int                    `json:"groupCount"`                 // 管理员站点分组总数，省去前端单独请求
	MetricErrors                map[string]string      `json:"metricErrors,omitempty"`     // 局部指标拉取失败原因
	CostQuality                 *CostQuality           `json:"costQuality,omitempty"`      // 成本质量信息，成本不完整时必须存在
	AdditionalCosts             *AdditionalCostSummary `json:"additionalCosts,omitempty"`
	OperatingCost               *float64               `json:"operatingCost,omitempty"`
	AdjustedNetProfit           *float64               `json:"adjustedNetProfit,omitempty"`
	AdjustedProfitMargin        *float64               `json:"adjustedProfitMargin,omitempty"`
	AdjustedProfitMarginQuality string                 `json:"adjustedProfitMarginQuality"` // exact/ceiling/unavailable
	AccountSnapshotRunID        string                 `json:"accountSnapshotRunId,omitempty"`
	AccountExpectedCount        *int                   `json:"accountExpectedCount,omitempty"`
	AccountCompletedCount       *int                   `json:"accountCompletedCount,omitempty"`
	AccountStatsQuality         string                 `json:"accountStatsQuality,omitempty"`
	AccountPurchaseCost         *float64               `json:"accountPurchaseCost,omitempty"`
	ReplacementDeduction        *float64               `json:"replacementDeduction,omitempty"`
}

// CostQuality 描述本次成本采集的完整性与质量信息，前端根据此字段分级展示。
type CostQuality struct {
	BusinessDate   string  `json:"businessDate"`
	Mode           string  `json:"mode"`          // exact/retained/fallback/partial/unavailable
	ConfirmedCost  float64 `json:"confirmedCost"` // exact/retained 时为可展示成本，partial 时为已确认下限
	Complete       bool    `json:"complete"`      // 所有目标站点都有同日确认成本时为 true
	ExpectedSites  int     `json:"expectedSites"`
	CollectedSites int     `json:"collectedSites"`
	FreshSites     int     `json:"freshSites"`
	RetainedSites  int     `json:"retainedSites"`
	MissingSites   int     `json:"missingSites"`
	// FallbackSites/FallbackAt 保留给已存的 fallback 响应和旧客户端。
	FallbackSites int             `json:"fallbackSites"`
	FallbackAt    *time.Time      `json:"fallbackAt,omitempty"` // fallback 站点中最早的最后成功采集时间
	FailedSites   int             `json:"failedSites"`
	ObservedAt    *time.Time      `json:"observedAt,omitempty"`
	Failures      []SiteCostFault `json:"failures,omitempty"` // 失败站点脱敏原因
}

// SiteCostFault 记录单个站点的成本采集失败原因。
type SiteCostFault struct {
	ErrorDetail string `json:"errorDetail,omitempty"`
	SiteName    string `json:"siteName"`
	Reason      string `json:"reason"` // "date_mismatch" / "stale" / "fetch_error"
}

// TrendResponse 是 GET /api/dashboard/trends 返回的历史趋势数据。
type TrendResponse struct {
	Points []TrendPoint `json:"points"`
}

// TrendPoint 代表一天的指标快照，用于趋势图渲染。
// 成本/营收/净利润允许 NULL：NULL 表示该天数据未采集，前端渲染断点而非伪零。
type TrendPoint struct {
	Date               string   `json:"date"`        // 日期，格式 "2006-01-02"
	TodayProfit        *float64 `json:"todayProfit"` // nil 表示该天营收未采集
	SiteBalance        float64  `json:"siteBalance"`
	TodayPurchase      *float64 `json:"todayPurchase"`              // nil 表示该天成本未采集
	NetProfit          *float64 `json:"netProfit"`                  // nil 表示该天净利润不可用
	ConfirmedCost      *float64 `json:"confirmedCost,omitempty"`    // 部分结算日的成本下限
	NetProfitCeiling   *float64 `json:"netProfitCeiling,omitempty"` // 部分结算日的利润上限
	SettlementStatus   string   `json:"settlementStatus,omitempty"` // final/fallback/partial/provisional/missing
	CostExpectedCount  *int     `json:"costExpectedCount,omitempty"`
	CostCollectedCount *int     `json:"costCollectedCount,omitempty"`
	CostFreshCount     *int     `json:"costFreshCount,omitempty"`
	CostRetainedCount  *int     `json:"costRetainedCount,omitempty"`
	CostMissingCount   *int     `json:"costMissingCount,omitempty"`
	CostQualityMode    string   `json:"costQualityMode,omitempty"`
	UpstreamBalance    float64  `json:"upstreamBalance"`
	AdditionalCost     *float64 `json:"additionalCost,omitempty"`
	OperatingCost      *float64 `json:"operatingCost,omitempty"`
	AdjustedNetProfit  *float64 `json:"adjustedNetProfit,omitempty"`
	RevenueDiscount    *float64 `json:"revenueDiscount,omitempty"` // 已从营收扣除的营收折扣；空表示这天没有扣
}

// DailySnapshot 是 dashboard_daily_stats 表的行结构。
// 每天至多一行（user_id + admin_account_id + date 唯一）。
// 金额字段允许 NULL：nil 表示该指标未采集到数据，0.0 表示真实零值。
type DailySnapshot struct {
	ID                  string
	UserID              string
	AdminAccountID      string
	Date                time.Time
	TodayProfit         *float64
	SiteBalance         *float64
	TodayPurchase       *float64
	NetProfit           *float64
	UpstreamBalance     *float64
	CreatedAt           time.Time
	SettlementStatus    string     // provisional/fallback/partial/final
	SnapshotSource      string     // live_cache/dated_query/backfill
	ObservedAt          *time.Time // 数据实际采集时间
	FinalizedAt         *time.Time // 日结成功写入时间，仅 final 行有值
	CostExpectedCount   *int       // 应包含的上游站点数
	CostCollectedCount  *int       // 有同日确认成本的站点数
	CostFreshCount      *int       // 本次尝试新确认的站点数
	CostRetainedCount   *int       // 本次失败但沿用同日确认值的站点数
	CostMissingCount    *int       // 没有同日确认值的站点数
	CostQualityMode     string     // exact/retained/partial/unavailable/unknown
	BalanceObservedAt   *time.Time // 余额观测时间
	AdditionalCost      *float64
	RechargeFee         *float64
	RechargeFeeRate     *float64
	PromotionCost       *float64
	FixedCost           *float64
	AdjustmentCost      *float64
	RevenueDiscount     *float64 // 营收折扣金额；NULL 表示这天没有扣折扣
	RevenueDiscountRate *float64 // 计算当天使用的合计折扣率
	// RevenueDiscountDetail 是 revenue_discount_detail 原始 JSON：当天有单独客户时保存拆分和每位客户的结果，否则为空。
	RevenueDiscountDetail []byte
	AdditionalCostRecords []AdditionalCostRecord
	OperatingCost         *float64
	AdjustedNetProfit     *float64
	AccountSnapshotRunID  string
	AccountExpectedCount  *int
	AccountCompletedCount *int
	AccountStatsQuality   string
	AccountPurchaseCost   *float64
	ReplacementDeduction  *float64
}

// SiteDailyCost 是 upstream_site_daily_costs 表的行结构。
// 记录每个上游站点每天的成本明细，由日结任务和回填任务写入。
type SiteDailyCost struct {
	ID             string
	UserID         string
	AdminAccountID string
	Date           time.Time
	SiteID         string
	SiteName       string // 冗余快照，站点删除后历史仍可读
	Platform       string
	RawCost        *float64 // 上游原始成本（允许 NULL）
	RechargeRate   float64
	AdjustedCost   *float64 // raw_cost × recharge_rate（允许 NULL）
	// 下列确认字段只表示最近一次同日成功确认；失败不会覆盖它们。
	Status      string     // ok/partial/missing
	Source      string     // dated_query/backfill/best_effort/none
	ErrorReason string     // 仅说明已确认 partial 成本的口径
	ObservedAt  *time.Time // 最近一次成功确认时间；missing 时为 nil

	LastAttemptStatus string     // ok/partial/failed
	LastAttemptError  string     // 脱敏后的最近失败原因
	LastAttemptAt     *time.Time // 最近尝试时间
	LastAttemptRunID  string
}

// DailyStatItem 是 GET /api/dashboard/daily-stats 返回的单日数据。
type DailyStatItem struct {
	Date               string                 `json:"date"`
	SettlementStatus   string                 `json:"settlementStatus"` // missing/provisional/fallback/partial/final
	SnapshotSource     string                 `json:"snapshotSource,omitempty"`
	TodayProfit        *float64               `json:"todayProfit,omitempty"`
	ConfirmedCost      *float64               `json:"confirmedCost,omitempty"`    // 成本下限
	NetProfitCeiling   *float64               `json:"netProfitCeiling,omitempty"` // 暂估上限：todayProfit - confirmedCost
	MarginCeiling      *float64               `json:"marginCeiling,omitempty"`
	CostExpectedCount  *int                   `json:"costExpectedCount,omitempty"`
	CostCollectedCount *int                   `json:"costCollectedCount,omitempty"`
	CostFreshCount     *int                   `json:"costFreshCount,omitempty"`
	CostRetainedCount  *int                   `json:"costRetainedCount,omitempty"`
	CostMissingCount   *int                   `json:"costMissingCount,omitempty"`
	CostQualityMode    string                 `json:"costQualityMode,omitempty"`
	FinalizedAt        *string                `json:"finalizedAt,omitempty"`
	SiteCosts          []SiteCostDetail       `json:"siteCosts,omitempty"`          // expand=true 时填充
	SiteCostsLoadError bool                   `json:"siteCostsLoadError,omitempty"` // expand=true 但查询失败
	AdditionalCosts    *AdditionalCostSummary `json:"additionalCosts,omitempty"`
	// RevenueDiscount 与趋势一样直接取快照已存折扣（今天取实时汇总），不依赖费用是否可用。
	RevenueDiscount     *float64 `json:"revenueDiscount,omitempty"`
	RevenueDiscountRate *float64 `json:"revenueDiscountRate,omitempty"`
	// RevenueDiscountDetail 与 RevenueDiscount 同源：历史行取快照，今天取汇总。
	RevenueDiscountDetail *RevenueDiscountDetail `json:"revenueDiscountDetail,omitempty"`
	OperatingCost         *float64               `json:"operatingCost,omitempty"`
	AdjustedNetProfit     *float64               `json:"adjustedNetProfit,omitempty"`
	AccountSnapshotRunID  string                 `json:"accountSnapshotRunId,omitempty"`
	AccountExpectedCount  *int                   `json:"accountExpectedCount,omitempty"`
	AccountCompletedCount *int                   `json:"accountCompletedCount,omitempty"`
	AccountStatsQuality   string                 `json:"accountStatsQuality,omitempty"`
	AccountPurchaseCost   *float64               `json:"accountPurchaseCost,omitempty"`
	ReplacementDeduction  *float64               `json:"replacementDeduction,omitempty"`
}

// SiteCostDetail 是逐日明细中单个站点的成本展示数据。
type SiteCostDetail struct {
	SiteID            string   `json:"siteId"`
	SiteName          string   `json:"siteName"`
	Platform          string   `json:"platform"`
	RawCost           *float64 `json:"rawCost,omitempty"`
	RechargeRate      float64  `json:"rechargeRate"`
	AdjustedCost      *float64 `json:"adjustedCost,omitempty"` // rawCost × rechargeRate
	Status            string   `json:"status"`                 // ok/partial/missing
	Source            string   `json:"source"`
	ErrorReason       string   `json:"errorReason,omitempty"`
	ObservedAt        string   `json:"observedAt,omitempty"`
	LastAttemptStatus string   `json:"lastAttemptStatus,omitempty"`
	LastAttemptError  string   `json:"lastAttemptError,omitempty"`
	LastAttemptAt     string   `json:"lastAttemptAt,omitempty"`
	LastAttemptRunID  string   `json:"lastAttemptRunId,omitempty"`
}

// AdminGroupsResponse 是 GET /api/dashboard/groups 返回的管理员站点分组数据。
type AdminGroupsResponse struct {
	Count  int              `json:"count"`
	Groups []AdminGroupItem `json:"groups"`
}

// AdminGroupItem 是管理员站点中单个分组的展示数据。
type AdminGroupItem struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Platform   string `json:"platform"`
	Multiplier string `json:"multiplier"`
}

// GroupUsageTodayResponse 是 GET /api/dashboard/group-usage-today 返回的主站分组今日营收明细。
type GroupUsageTodayResponse struct {
	Date         string                `json:"date"`
	Total        float64               `json:"total"` // 兼容字段：今日营收
	TotalRevenue float64               `json:"totalRevenue"`
	Groups       []GroupUsageTodayItem `json:"groups"`
	Fallback     bool                  `json:"fallback,omitempty"`
	FallbackAt   *time.Time            `json:"fallbackAt,omitempty"`
}

// GroupProfitTodayResponse 是独立于分组营收的真实利润响应。
// 某些分组本轮读取失败时会保留最后成功值并通过 FallbackGroups 提示。
// GroupProfitTodayResponse 是首页“分组利润”的完整结果：每个分组的营收、分摊成本、利润，
// 以及与首页今日净利润核对的 4 项和合计，和需要处理的登记问题。
type GroupProfitTodayResponse struct {
	WorkspaceAdminAccountID string                    `json:"workspaceAdminAccountId"`
	Date                    string                    `json:"date"`
	Groups                  []GroupProfitItem         `json:"groups"`
	AttributedRevenue       float64                   `json:"attributedRevenue"` // A：各分组营收合计
	AttributedCost          float64                   `json:"attributedCost"`    // C：已分到分组的成本合计
	Reconciliation          GroupProfitReconciliation `json:"reconciliation"`
	Issues                  []GroupProfitIssue        `json:"issues"`
	CollectedAt             time.Time                 `json:"collectedAt"`
}

// GroupProfitReconciliation 是与首页实时数据的核对。Checkable 为 false 时只有 Reason，4 项和合计都不返回。
type GroupProfitReconciliation struct {
	Checkable        bool       `json:"checkable"`
	Reason           string     `json:"reason,omitempty"`
	LiveObservedAt   *time.Time `json:"liveObservedAt,omitempty"`
	CostMode         string     `json:"costMode,omitempty"`
	Discount         *float64   `json:"discount,omitempty"`         // −D
	OtherCost        *float64   `json:"otherCost,omitempty"`        // −(O−U)
	RechargeFee      *float64   `json:"rechargeFee,omitempty"`      // 已计入 OtherCost
	UngroupedRevenue *float64   `json:"ungroupedRevenue,omitempty"` // R−A
	UnassignedCost   *float64   `json:"unassignedCost,omitempty"`   // −(U−C)
	Total            *float64   `json:"total,omitempty"`
	NetProfit        *float64   `json:"netProfit,omitempty"` // N
	Matched          *bool      `json:"matched,omitempty"`
}

type GroupProfitItem struct {
	GroupID      string               `json:"groupId"`
	GroupName    string               `json:"groupName"`
	Revenue      float64              `json:"revenue"`
	Cost         float64              `json:"cost"`
	Profit       float64              `json:"profit"`
	Accounts     []GroupProfitAccount `json:"accounts"`
	OtherRevenue float64              `json:"otherRevenue"` // 分组营收减去上面各账号营收，可能为负
}

type GroupProfitAccount struct {
	AccountID   string  `json:"accountId"`
	AccountName string  `json:"accountName"`
	Revenue     float64 `json:"revenue"`
	Cost        float64 `json:"cost"`
	Estimated   bool    `json:"estimated,omitempty"`
}

// GroupProfitIssue 是需要用户处理或知晓的登记问题，页面按 Kind 显示对应的白话文字（SPEC 6.1 的 T10–T17a）。
type GroupProfitIssue struct {
	// Kind: unlinked_key_cost | duplicate_connection | duplicate_connection_same_group |
	// cost_without_usage | share_estimated | site_unsplittable | site_cost_missing |
	// merged_key_unsplittable | multi_key_pool | group_cost_pending
	Kind            string   `json:"kind"`
	SiteName        string   `json:"siteName,omitempty"`
	KeyName         string   `json:"keyName,omitempty"`
	AccountName     string   `json:"accountName,omitempty"`
	Sites           []string `json:"sites,omitempty"`           // T12：池内全部站点
	Keys            []string `json:"keys,omitempty"`            // T12：池内全部 Key，每项写成“站点 / Key 名”，多个站点时也能分清
	Accounts        []string `json:"accounts,omitempty"`        // T12：池内全部账号
	RequestEvidence string   `json:"requestEvidence,omitempty"` // T12：no_requests 或 has_requests，无法确认时省略
	UpstreamGroups  []string `json:"upstreamGroups,omitempty"`
	Amount          float64  `json:"amount,omitempty"`
	Count           int      `json:"count,omitempty"`
	Basis           string   `json:"basis,omitempty"` // T13：沿用的比例来自哪个时间或日期
	Reason          string   `json:"reason,omitempty"`
}

type GroupMetricCacheItem struct {
	MetricType    string
	GroupID       string
	GroupName     string
	TodayRevenue  *float64
	DirectRevenue *float64
	DirectCost    *float64
	TodayProfit   *float64
	ObservedAt    time.Time
}

type GroupUsageTodayItem struct {
	GroupID      string  `json:"groupId,omitempty"`
	GroupName    string  `json:"groupName"`
	TodayAmount  float64 `json:"todayAmount"` // 兼容字段：今日营收
	TodayRevenue float64 `json:"todayRevenue"`
}

// UpstreamKeyUsageTodayResponse 是 GET /api/dashboard/upstream-key-usage-today 返回的
// 「今日成本」下钻明细：当前工作区所有上游站点中，今天有消费的 key 列表。
type UpstreamKeyUsageTodayResponse struct {
	WorkspaceAdminAccountID string                      `json:"workspaceAdminAccountId,omitempty"`
	Date                    string                      `json:"date"`
	Total                   float64                     `json:"total"`
	Keys                    []UpstreamKeyUsageTodayItem `json:"keys"`
	FailedSites             int                         `json:"failedSites,omitempty"` // 按首页缓存成本口径统计的不可用站点数
	TotalSites              int                         `json:"totalSites,omitempty"`  // 按首页缓存成本口径统计的目标站点数
	Sites                   []UpstreamKeyUsageSite      `json:"sites"`
	AutoRefreshEnabled      bool                        `json:"autoRefreshEnabled"`
}

type UpstreamKeyRecordedTotalsResponse struct {
	WorkspaceAdminAccountID string                         `json:"workspaceAdminAccountId"`
	Items                   []UpstreamKeyRecordedTotalItem `json:"items"`
}

// UpstreamKeyRecordedTotalItem sums only locally saved Singapore daily costs.
// A merged row makes every account on that site unsuitable for individual totals.
type UpstreamKeyRecordedTotalItem struct {
	SiteID         string  `json:"siteId"`
	KeyID          string  `json:"keyId"`
	TotalAmount    float64 `json:"totalAmount"`
	Days           int     `json:"days"`
	FirstDate      string  `json:"firstDate"`
	LastDate       string  `json:"lastDate"`
	SiteMergedDays int     `json:"siteMergedDays"`
}

type UpstreamKeyUsageSite struct {
	SiteID      string     `json:"siteId"`
	SiteName    string     `json:"siteName"`
	Status      string     `json:"status"`
	CollectedAt *time.Time `json:"collectedAt,omitempty"`
	CoverageEnd *time.Time `json:"coverageEnd,omitempty"`
	ErrorKey    string     `json:"errorKey,omitempty"`
}

// UpstreamKeyUsageTodayItem 是单个 key 的今日消费明细。
// TodayAmount 已乘以所属站点的 rechargeRate，口径与仪表盘「今日成本」卡片一致；RawAmount 为上游平台原始金额。
type UpstreamKeyUsageTodayItem struct {
	SiteID       string   `json:"siteId"`
	SiteName     string   `json:"siteName"`
	Platform     string   `json:"platform"`
	KeyID        string   `json:"keyId"`
	KeyIDs       []string `json:"keyIds"`
	Merged       bool     `json:"merged"`
	KeyName      string   `json:"keyName"`
	GroupName    string   `json:"groupName"`
	TodayAmount  float64  `json:"todayAmount"`
	RawAmount    float64  `json:"rawAmount"`
	RechargeRate float64  `json:"rechargeRate"`
}

// UpstreamBalanceBreakdownResponse 是 GET /api/dashboard/upstream-balance-breakdown 返回的
// 「上游总余额」下钻明细：当前工作区所有上游站点的缓存余额列表。
type UpstreamBalanceBreakdownResponse struct {
	Total float64                        `json:"total"`
	Sites []UpstreamBalanceBreakdownItem `json:"sites"`
}

// UpstreamBalanceBreakdownItem 是单个上游站点的余额明细。
// Balance/RawBalance 为 null 表示该站点余额尚未同步或未配置 rechargeRate。
type UpstreamBalanceBreakdownItem struct {
	SiteID       string   `json:"siteId"`
	SiteName     string   `json:"siteName"`
	Platform     string   `json:"platform"`
	Balance      *float64 `json:"balance"`
	RawBalance   *float64 `json:"rawBalance"`
	RechargeRate float64  `json:"rechargeRate"`
	LastSyncedAt *int64   `json:"lastSyncedAt"`
	Status       string   `json:"status"`
}

// BalanceFilterConfig 是用户自定义的站点用户余额筛选条件，持久化在 dashboard_balance_filter 表中。
// 每个 (user_id, admin_account_id) 最多一行配置，控制 LiveMetrics 计算 siteBalance 时的过滤行为。
type BalanceFilterConfig struct {
	UserID          string    `json:"-"`
	AdminAccountID  string    `json:"-"`
	ExcludeAdmin    bool      `json:"excludeAdmin"`    // 是否排除 admin 角色用户（默认 true）
	ExcludeBalances []float64 `json:"excludeBalances"` // 需要排除的精确余额值列表
}
