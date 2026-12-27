package dashboard

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"log"
	"math"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"transithub/backend/internal/modules/my_sites"
	"transithub/backend/internal/modules/upstream"
	"transithub/backend/internal/shared/businesstime"
)

// UpstreamLister 抽象上游站点列表读取，由 upstream.Service 实现。
// 首页与下钻只读已同步的数据；账号统计刷新通过独立接口显式触发同步。
// List 用于用户请求路径（自动使用当前工作区），
// ListForAccount 用于后台调度等需要显式指定工作区的内部流程。
type UpstreamLister interface {
	List(ctx context.Context, userID string) []upstream.Response
	ListForAccount(ctx context.Context, userID, adminAccountID string) []upstream.Response
	// ListSitesForWorkspace 与 List 读法相同，但工作区由调用方显式传入，读取失败时返回错误。
	// 首页和分组利润用它区分“工作区里没有站点”和“站点列表没有读到”。
	ListSitesForWorkspace(ctx context.Context, userID, adminAccountID string) ([]upstream.Response, error)
	// KeyUsageToday 和 BalanceBreakdown 是「今日成本」「上游总余额」下钻弹窗的数据源，
	// 由 upstream.Service 实现（持有 session/cache，能校验站点归属和当前工作区）。
	KeyUsageToday(ctx context.Context, userID string) ([]upstream.KeyUsageTodayItem, error)
	KeyUsageTodayIncludingZeroForDate(ctx context.Context, userID, date string) ([]upstream.KeyUsageTodayItem, error)
	BalanceBreakdown(ctx context.Context, userID string) ([]upstream.BalanceBreakdownItem, error)
	// FetchSiteCostsForDate 用各站点自己的 session 查询指定日期的原始成本，
	// 不依赖仪表盘 admin 账户 session，与 KeyUsageToday 同一模式。
	FetchSiteCostsForDate(ctx context.Context, userID, adminAccountID, date string) ([]upstream.SiteCostForDateResult, error)
}

// RealConnectionReader only supplies existing local bindings for the optional
// direct-profit view. Dashboard reads never reconcile or modify a connection.
type RealConnectionReader interface {
	ListRealConnectionsForWorkspace(ctx context.Context, userID, adminAccountID string) ([]my_sites.RealConnection, error)
}

type ProfitConnectionReader interface {
	RealConnectionReader
	ListRealConnectionMetadataForWorkspace(context.Context, string, string) ([]my_sites.RealConnection, error)
}
type metricsStore interface {
	Upsert(ctx context.Context, snapshot DailySnapshot) error
	ListRange(ctx context.Context, userID, adminAccountID string, days int, businessDate string) ([]DailySnapshot, error)
	GetBalanceFilter(ctx context.Context, userID, adminAccountID string) (BalanceFilterConfig, error)
	SaveBalanceFilter(ctx context.Context, config BalanceFilterConfig) error
	UpsertSiteCost(ctx context.Context, cost SiteDailyCost) error
	ListSiteCosts(ctx context.Context, userID, adminAccountID string, date string) ([]SiteDailyCost, error)
	ListLatestSiteCosts(ctx context.Context, userID, adminAccountID, date string) ([]SiteDailyCost, error)
	LatestDashboardSnapshot(ctx context.Context, userID, adminAccountID, date string) (*DailySnapshot, error)
	SaveGroupMetricCache(ctx context.Context, userID, adminAccountID string, items []GroupMetricCacheItem) error
	ListGroupMetricCache(ctx context.Context, userID, adminAccountID, metricType string) ([]GroupMetricCacheItem, error)
	ListDailyStats(ctx context.Context, userID, adminAccountID string, from, to string) ([]DailySnapshot, error)
	// LatestCompleteKeyCostsBySite 取范围内每个站点最新一份完整逐 Key 记录的明细，分组利润用它估算 Key 比例。
	LatestCompleteKeyCostsBySite(ctx context.Context, userID, adminAccountID, from, to string, siteIDs []string) ([]SiteKeyDayCost, error)
}

type dailySnapshotFinalizer interface {
	FinalizeDailySnapshot(ctx context.Context, snapshot DailySnapshot, attempts []SiteDailyCost) (DailySnapshot, error)
}

type dailySnapshotAccountFinalizer interface {
	FinalizeDailySnapshotWithKeyRuns(ctx context.Context, snapshot DailySnapshot, attempts []SiteDailyCost, keyRuns []UpstreamKeyCostRun) (DailySnapshot, error)
}

type accountCostComponentRepository interface {
	AccountCostComponentsForSnapshotRun(ctx context.Context, userID, adminAccountID, date, snapshotRunID string, currentDates ...string) (AccountCostComponents, error)
}

type accountLiveCostComponentRepository interface {
	AccountCostComponentsFromKeySnapshot(ctx context.Context, userID, adminAccountID, date string, keys upstream.KeyUsageForDateResult) (AccountCostComponents, error)
}

type upstreamKeySnapshotReader interface {
	CachedKeyUsageForDate(ctx context.Context, userID, adminAccountID, date string) (upstream.KeyUsageForDateResult, error)
}

type upstreamKeyRecordedTotalsReader interface {
	UpstreamKeyRecordedTotals(ctx context.Context, userID, adminAccountID string) ([]UpstreamKeyRecordedTotalItem, error)
}

type upstreamSyncKeySnapshotReader interface {
	SyncAndCollectKeyUsage(ctx context.Context, userID, adminAccountID, date string, startedAt time.Time) (upstream.KeyUsageForDateResult, error)
}

type accountSubstateRecoveryRepository interface {
	LatestCompleteAccountKeyCostRuns(ctx context.Context, userID, adminAccountID, date string, currentDates ...string) (string, []UpstreamKeyCostRun, error)
}

type accountSnapshotRunRepository interface {
	AccountKeyCostRunsForSnapshot(ctx context.Context, userID, adminAccountID, date, snapshotRunID string, currentDates ...string) ([]UpstreamKeyCostRun, error)
}

// MetricsService 负责仪表盘指标的实时计算、历史快照存储与午夜调度。
// 与同包的 Service（admin 会话管理）职责分离，共享 SessionStore 和 PlatformClient。
type MetricsService struct {
	store               SessionStore
	platform            PlatformClient
	upstreams           UpstreamLister
	metricsRepo         metricsStore
	accounts            AdminAccountService
	realConnections     ProfitConnectionReader
	sessionSync         MySiteStateSync
	refreshInterval     time.Duration // 用于推导 maxStaleness；0 表示使用默认值 2h
	additionalCosts     AdditionalCostRepository
	accountCosts        accountCostComponentRepository
	accountAssets       *AccountAssetService
	keyUsageForDate     upstreamKeyUsageForDateReader
	keyCostRuns         accountKeyCostRunRepository
	accountStats        automaticAccountStatsRepository
	now                 func() time.Time
	accountRefreshWait  time.Duration
	accountRefreshMu    sync.Mutex
	accountRefreshJobs  map[string]*accountRefreshJob
	costRecoveryMu      sync.Mutex
	costRecoveryJobs    map[costRecoveryWorkspace]*costRecoveryJob
	finalizationMu      sync.Mutex
	finalizationLocks   map[costFinalizationKey]*costFinalizationLock
	marginTimeout       time.Duration       // 利润率对比读取主站的总时限；零值使用默认值，测试可缩短
	groupProfitTimeouts groupProfitTimeouts // 分组利润读取的时限；零值使用默认值，测试可缩短
}

func (s *MetricsService) currentTime() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

// SetRefreshInterval 注入上游站点同步间隔，用于推导缓存时效阈值。
// 由 httpserver 装配层在初始化后调用；未调用时 maxStaleness 使用默认值 2h。
func (s *MetricsService) SetRefreshInterval(d time.Duration) {
	s.refreshInterval = d
}

// maxStaleness 返回缓存时效阈值：refreshInterval × 3，最小 2h。
func (s *MetricsService) maxStaleness() time.Duration {
	if s.refreshInterval > 0 {
		v := s.refreshInterval * 3
		if v < 2*time.Hour {
			return 2 * time.Hour
		}
		return v
	}
	return 2 * time.Hour
}

func (s *MetricsService) SetMySiteSync(sync MySiteStateSync) {
	s.sessionSync = sync
}

func (s *MetricsService) SetRealConnectionReader(reader ProfitConnectionReader) {
	s.realConnections = reader
	if s.accountAssets != nil {
		s.accountAssets.connections = reader
	}
}

func (s *MetricsService) freshAdminSession(ctx context.Context, userID string, adminAccountID string, record *AdminSession) (upstream.Session, error) {
	if s.sessionSync != nil {
		stored, exists, err := s.sessionSync.StoredSession(ctx, userID, adminAccountID)
		if err != nil {
			return upstream.Session{}, err
		}
		if !exists || sessionAppearsNewer(record.Session, stored) {
			if err := s.sessionSync.SyncAdminSession(ctx, userID, adminAccountID, record.Session, record.Identity); err != nil {
				return upstream.Session{}, err
			}
		}
		canonical, err := s.sessionSync.RequireSession(ctx, userID, adminAccountID)
		if err != nil {
			return upstream.Session{}, err
		}
		if !sessionEqual(canonical, record.Session) {
			record.Session = canonical
			record.LastRefreshedAt = nowMillis()
			if err := s.store.Save(ctx, userID, adminAccountID, *record); err != nil {
				return upstream.Session{}, err
			}
		}
		return canonical, nil
	}

	refreshed, err := s.platform.RefreshSession(record.Session)
	if err != nil {
		return upstream.Session{}, err
	}
	if !sessionEqual(refreshed, record.Session) {
		record.Session = refreshed
		record.LastRefreshedAt = nowMillis()
		if err := s.store.Save(ctx, userID, adminAccountID, *record); err != nil {
			return upstream.Session{}, err
		}
	}
	return refreshed, nil
}

func NewMetricsService(store SessionStore, platform PlatformClient, upstreams UpstreamLister, metricsRepo metricsStore, accounts AdminAccountService) *MetricsService {
	service := &MetricsService{store: store, platform: platform, upstreams: upstreams, metricsRepo: metricsRepo, accounts: accounts}
	if repo, ok := metricsRepo.(AdditionalCostRepository); ok {
		service.additionalCosts = repo
	}
	if repo, ok := metricsRepo.(accountCostComponentRepository); ok {
		service.accountCosts = repo
	}
	if repo, ok := metricsRepo.(AccountAssetRepository); ok {
		service.accountAssets = NewAccountAssetService(repo, accounts, nil)
	}
	if reader, ok := upstreams.(upstreamKeyUsageForDateReader); ok {
		service.keyUsageForDate = reader
	}
	if repo, ok := metricsRepo.(accountKeyCostRunRepository); ok {
		service.keyCostRuns = repo
	}
	if repo, ok := metricsRepo.(automaticAccountStatsRepository); ok {
		service.accountStats = repo
	}
	return service
}

func (s *MetricsService) AdditionalCostRepository() AdditionalCostRepository {
	return s.additionalCosts
}

func (s *MetricsService) GetRechargeFeeRate(ctx context.Context, userID, date string) (RechargeFeeRate, error) {
	if _, err := time.ParseInLocation("2006-01-02", date, businesstime.Location()); err != nil {
		return RechargeFeeRate{}, ErrAdditionalCostInvalidDate
	}
	if s.additionalCosts == nil {
		return RechargeFeeRate{Rate: defaultRechargeFeeRate, EffectiveDate: date}, nil
	}
	adminAccountID, err := s.requireCurrentAdminAccount(ctx, userID)
	if err != nil {
		return RechargeFeeRate{}, err
	}
	return s.additionalCosts.GetRechargeFeeRate(ctx, userID, adminAccountID, date)
}

func (s *MetricsService) ListRechargeFeeRates(ctx context.Context, userID string) ([]RechargeFeeRate, error) {
	repository, ok := s.additionalCosts.(rechargeFeeRateHistoryRepository)
	if !ok {
		return nil, errors.New("dashboard.additionalCost.errors.unavailable")
	}
	adminAccountID, err := s.requireCurrentAdminAccount(ctx, userID)
	if err != nil {
		return nil, err
	}
	items, err := repository.ListRechargeFeeRates(ctx, userID, adminAccountID)
	if err != nil {
		return nil, err
	}
	if items == nil {
		items = make([]RechargeFeeRate, 0)
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].EffectiveDate != items[j].EffectiveDate {
			return items[i].EffectiveDate > items[j].EffectiveDate
		}
		if !items[i].CreatedAt.Equal(items[j].CreatedAt) {
			return items[i].CreatedAt.After(items[j].CreatedAt)
		}
		return items[i].ID > items[j].ID
	})
	return items, nil
}

func (s *MetricsService) SaveRechargeFeeRate(ctx context.Context, userID string, input RechargeFeeRateInput) (RechargeFeeRate, error) {
	if s.additionalCosts == nil {
		return RechargeFeeRate{}, errors.New("dashboard.additionalCost.errors.unavailable")
	}
	adminAccountID, err := s.requireCurrentAdminAccount(ctx, userID)
	if err != nil {
		return RechargeFeeRate{}, err
	}
	if input.Rate < 0 || input.Rate > 1 || math.IsNaN(input.Rate) || math.IsInf(input.Rate, 0) {
		return RechargeFeeRate{}, ErrAdditionalCostInvalidRate
	}
	if _, err := time.ParseInLocation("2006-01-02", input.EffectiveDate, businesstime.Location()); err != nil {
		return RechargeFeeRate{}, ErrAdditionalCostInvalidDate
	}
	rate := RechargeFeeRate{ID: mustMetricsID(), UserID: userID, AdminAccountID: adminAccountID, EffectiveDate: input.EffectiveDate, Rate: input.Rate, CreatedAt: time.Now()}
	if err := s.additionalCosts.SaveRechargeFeeRate(ctx, rate); err != nil {
		return RechargeFeeRate{}, err
	}
	return rate, nil
}

func (s *MetricsService) CreateAdditionalCost(ctx context.Context, userID string, input AdditionalCostInput) ([]AdditionalCostRecord, error) {
	if s.additionalCosts == nil {
		return nil, errors.New("dashboard.additionalCost.errors.unavailable")
	}
	if strings.TrimSpace(input.Type) == AdditionalCostPromotion {
		return nil, ErrAdditionalCostPromotionRetired
	}
	adminAccountID, err := s.requireCurrentAdminAccount(ctx, userID)
	if err != nil {
		return nil, err
	}
	records, err := buildAdditionalCostRecords(userID, adminAccountID, input, mustMetricsID())
	if err != nil {
		return nil, err
	}
	if err := s.additionalCosts.InsertAdditionalCosts(ctx, records); err != nil {
		return nil, err
	}
	return records, nil
}

// UpdateAdditionalCost 用完整的原始输入替换一笔手工成本。sourceID 是稳定的根来源 ID，
// 不接受 account_purchase/account_refund 等系统成本的编辑。
func (s *MetricsService) UpdateAdditionalCost(ctx context.Context, userID, sourceID string, input AdditionalCostInput) ([]AdditionalCostRecord, error) {
	if s.additionalCosts == nil {
		return nil, errors.New("dashboard.additionalCost.errors.unavailable")
	}
	adminAccountID, err := s.requireCurrentAdminAccount(ctx, userID)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(sourceID) == "" {
		return nil, ErrAdditionalCostNotFound
	}
	if strings.TrimSpace(input.Type) == AdditionalCostPromotion {
		existing, err := s.additionalCosts.GetAdditionalCost(ctx, userID, adminAccountID, sourceID)
		if err != nil {
			return nil, err
		}
		if len(existing) == 0 || existing[0].Type != AdditionalCostPromotion {
			return nil, ErrAdditionalCostPromotionRetired
		}
	}
	return s.additionalCosts.ReplaceAdditionalCost(ctx, userID, adminAccountID, sourceID, input)
}

func (s *MetricsService) GetAdditionalCost(ctx context.Context, userID, sourceID string) ([]AdditionalCostRecord, error) {
	if s.additionalCosts == nil {
		return nil, errors.New("dashboard.additionalCost.errors.unavailable")
	}
	adminAccountID, err := s.requireCurrentAdminAccount(ctx, userID)
	if err != nil {
		return nil, err
	}
	return s.additionalCosts.GetAdditionalCost(ctx, userID, adminAccountID, sourceID)
}

func (s *MetricsService) DeleteAdditionalCost(ctx context.Context, userID, sourceID string) error {
	adminAccountID, err := s.requireCurrentAdminAccount(ctx, userID)
	if err != nil {
		return err
	}
	if strings.TrimSpace(sourceID) == "" {
		return ErrAdditionalCostNotFound
	}
	repository, ok := s.additionalCosts.(additionalCostDeleteRepository)
	if !ok {
		return errors.New("dashboard.additionalCost.errors.unavailable")
	}
	return repository.DeleteAdditionalCost(ctx, userID, adminAccountID, sourceID)
}

func (s *MetricsService) ListAdditionalCosts(ctx context.Context, userID, from, to string) ([]AdditionalCostRecord, error) {
	if s.additionalCosts == nil {
		return []AdditionalCostRecord{}, nil
	}
	fromDate, err := time.ParseInLocation("2006-01-02", from, businesstime.Location())
	if err != nil {
		return nil, ErrAdditionalCostInvalidDate
	}
	toDate, err := time.ParseInLocation("2006-01-02", to, businesstime.Location())
	if err != nil || toDate.Before(fromDate) {
		return nil, ErrAdditionalCostInvalidDate
	}
	adminAccountID, err := s.requireCurrentAdminAccount(ctx, userID)
	if err != nil {
		return nil, err
	}
	return s.additionalCosts.ListAdditionalCosts(ctx, userID, adminAccountID, from, to)
}

func (s *MetricsService) additionalCostSummary(ctx context.Context, userID, adminAccountID, date string, revenue *float64, discount revenueDiscountSource) *AdditionalCostSummary {
	if s.additionalCosts == nil {
		return nil
	}
	// 先确定营收折扣：后面任何一步失败提前返回时，折扣也已经是“已扣/没有规则/读取失败”之一。
	// 快照模式用快照已存的折扣，不查规则。
	var rule *RevenueDiscountRate
	var discountErr error
	if revenue != nil && discount.snapshot == nil {
		rule, discountErr = s.revenueDiscountRule(ctx, userID, adminAccountID, date)
	}
	applyRule := func(summary *AdditionalCostSummary) {
		markFailed := func(reason string, ledgerFailed bool) {
			summary.RechargeFee = nil
			summary.Available = false
			summary.UnavailableReason = reason
			summary.revenueDiscountReadFailed = true
			if ledgerFailed {
				// 后面的账号检查可能覆盖 UnavailableReason，单独客户原因另存一份。
				summary.revenueDiscountReason = reason
			}
		}
		switch {
		case discount.snapshot != nil:
			detail, detailErr := parseRevenueDiscountDetail(discount.snapshot.RevenueDiscountDetail)
			if detailErr != nil {
				markFailed(giftLedgerUnavailableText(date+" 已结算的单独客户明细无法读取（数据格式不对），请联系开发者检查这一天的数据"), true)
				return
			}
			applySnapshotRevenueDiscount(summary, *discount.snapshot)
			if summary.RevenueDiscount != nil {
				summary.RevenueDiscountDetail = detail
			}
		case discountErr != nil:
			markFailed(revenueDiscountUnavailableReason, false)
		case revenue == nil:
			// 营收为空不扣折扣（现有行为）。
		case discount.ledgerErr != nil:
			markFailed(giftLedgerUnavailableText(giftLedgerErrorReason(discount.ledgerErr, date)), true)
		case discount.ledger != nil:
			if reason := applyRevenueDiscountWithLedger(summary, revenue, rule, discount.ledger, discount.strict, date); reason != "" {
				markFailed(giftLedgerUnavailableText(reason), true)
			}
		case rule != nil:
			total := rule.TotalRate
			applyRevenueDiscount(summary, revenue, &total)
			summary.RevenueDiscountRule = rule
		}
	}
	items, err := s.additionalCosts.ListAdditionalCosts(ctx, userID, adminAccountID, date, date)
	if err != nil {
		summary := &AdditionalCostSummary{Available: false, UnavailableReason: err.Error()}
		applyRule(summary)
		return summary
	}
	base := summarizeAdditionalCostRecords(items)
	summary := &base
	applyRule(summary)
	if revenue == nil {
		summary.RechargeFee = nil
		summary.Available = false
		summary.UnavailableReason = "revenue_unavailable"
	} else if !summary.revenueDiscountReadFailed {
		rate, rateErr := s.additionalCosts.GetRechargeFeeRate(ctx, userID, adminAccountID, date)
		if rateErr != nil {
			summary.Available = false
			summary.UnavailableReason = rateErr.Error()
		} else {
			fee := math.Round(feeRevenueBase(summary, *revenue)*rate.Rate*100) / 100
			summary.RechargeFee = &fee
			summary.FeeRate = &rate.Rate
		}
	}
	if date == businesstime.DateAt(s.currentTime()) {
		if repo, ok := s.metricsRepo.(interface {
			UnconfirmedQuotaRecognitionAssets(context.Context, string, string, string, string) (map[string]bool, error)
		}); ok {
			invalid, readErr := repo.UnconfirmedQuotaRecognitionAssets(ctx, userID, adminAccountID, date, date)
			if readErr != nil {
				summary.Available = false
				summary.Total = nil
				summary.AccountQuality = KeyCostQualityMissing
				summary.UnavailableReason = "无法核查当前账号费用是否按新加坡日期确认，请检查存储连接后刷新账号统计；不会修改主站。"
			} else if len(invalid) > 0 {
				summary.Available = false
				summary.Total = nil
				summary.AccountQuality = KeyCostQualityMissing
				summary.UnavailableReason = maskedAutomaticAccountGuidance()
				for i := range summary.Records {
					if invalid[summary.Records[i].AccountAssetID] {
						summary.Records[i].Note += " 这笔金额保留为原记录，尚未按新加坡日期重新确认。"
					}
				}
			}
		}
	}
	if summary.Available {
		total := summary.Promotion + summary.Fixed + summary.Adjustment + summary.AccountPurchase + summary.AccountRefund
		if summary.RechargeFee != nil {
			total += *summary.RechargeFee
		}
		summary.Total = &total
	}
	return summary
}

// summarizeCachedUpstreamCosts 汇总已同步的上游站点缓存（简化版，供日结路径使用）。
// failedOrUnavailable 为 true 时表示不能把结果当作完整日数据写入快照；
// 只有全部目标站点都不可用时才返回 err。
func summarizeCachedUpstreamCosts(sites []upstream.Response) (total float64, complete bool, err error) {
	targets := 0
	available := 0
	var firstErr error
	for _, site := range sites {
		if !site.IsEnabled() || site.RechargeRate <= 0 {
			continue
		}
		targets++
		if site.Status == upstream.StatusError || site.Metrics.TodayConsume.Value == nil {
			if firstErr == nil {
				if site.ErrorKey != nil && strings.TrimSpace(*site.ErrorKey) != "" {
					firstErr = errors.New(*site.ErrorKey)
				} else {
					firstErr = errors.New(upstream.ErrorRequest)
				}
			}
			continue
		}
		available++
		total += *site.Metrics.TodayConsume.Value * site.RechargeRate
	}
	if targets == 0 {
		return total, true, nil
	}
	if available == 0 {
		return 0, false, firstErr
	}
	return total, available == targets, nil
}

// summarizeCachedUpstreamCostsWithQuality 汇总缓存成本并返回 CostQuality 结构。
// businessDate：当次请求的新加坡业务日期（"2006-01-02"）。
// maxStaleness：缓存最大有效时长；0 表示不检查时效。
func summarizeCachedUpstreamCostsWithQuality(sites []upstream.Response, businessDate string, maxStaleness time.Duration) (total float64, quality *CostQuality) {
	return summarizeCachedUpstreamCostsWithHistory(sites, businessDate, maxStaleness, nil)
}

// summarizeCachedUpstreamCostsWithHistory prefers a current cache value and
// falls back to the site's latest successful persisted cost when necessary.
func summarizeCachedUpstreamCostsWithHistory(sites []upstream.Response, businessDate string, maxStaleness time.Duration, history map[string]SiteDailyCost) (total float64, quality *CostQuality) {
	return summarizeCachedUpstreamCostsWithHistoryAt(sites, businessDate, maxStaleness, history, time.Now())
}

func summarizeCachedUpstreamCostsWithHistoryAt(sites []upstream.Response, businessDate string, maxStaleness time.Duration, history map[string]SiteDailyCost, now time.Time) (total float64, quality *CostQuality) {
	total, quality, _ = summarizeCachedUpstreamCostsBySiteAt(sites, businessDate, maxStaleness, history, now)
	return total, quality
}

// 站点今日成本的状态：完整、沿用（同日读取失败后保留的最后成功值）、回退（历史记录）、缺失、未计入。
const (
	siteCostFresh    = "fresh"
	siteCostRetained = "retained"
	siteCostFallback = "fallback"
	siteCostMissing  = "missing"
	siteCostSkipped  = "skipped"
)

// siteCostUse 是首页“今日成本”汇总时，每个站点实际计入的金额。分组利润用它得到每个站点的成本。
// Amount 已乘充值比例，与计入首页合计的金额相同；缺失和未计入的站点没有金额。
type siteCostUse struct {
	SiteID    string
	SiteName  string
	Amount    *float64
	State     string
	aimoniker *upstream.Response
}

// summarizeCachedUpstreamCostsBySiteAt 与 summarizeCachedUpstreamCostsWithHistoryAt 的汇总逻辑完全相同，
// 额外按站点返回计入的金额和状态。
func summarizeCachedUpstreamCostsBySiteAt(sites []upstream.Response, businessDate string, maxStaleness time.Duration, history map[string]SiteDailyCost, now time.Time) (total float64, quality *CostQuality, perSite []siteCostUse) {
	quality = &CostQuality{
		BusinessDate: businessDate,
		ObservedAt:   &now,
	}
	perSite = make([]siteCostUse, 0, len(sites))

	for _, site := range sites {
		if !site.IsEnabled() || site.RechargeRate <= 0 {
			perSite = append(perSite, siteCostUse{SiteID: site.ID, SiteName: site.Name, State: siteCostSkipped})
			continue
		}
		quality.ExpectedSites++
		metric := site.Metrics.TodayConsume
		currentDateOK := upstream.UsableSingaporeTodayCost(site.Metrics, businessDate)
		stale := metric.Value != nil && maxStaleness > 0 && site.Metrics.TodayConsumeAt != nil &&
			now.Sub(*site.Metrics.TodayConsumeAt) > maxStaleness
		retainedCache := site.Status == upstream.StatusError || site.Metrics.TodayConsumeStatus == "unreadable"
		needsFallback := metric.Value == nil || !currentDateOK || retainedCache || stale

		if !needsFallback {
			quality.CollectedSites++
			quality.FreshSites++
			quality.ConfirmedCost += *metric.Value * site.RechargeRate
			perSite = append(perSite, siteCostUse{SiteID: site.ID, SiteName: site.Name, Amount: ptrF64(*metric.Value * site.RechargeRate), State: siteCostFresh})
			continue
		}

		if previous, ok := history[site.ID]; ok && previous.AdjustedCost != nil && businessDate != businesstime.DateAt(now) {
			quality.CollectedSites++
			quality.RetainedSites++
			quality.FallbackSites++
			quality.ConfirmedCost += *previous.AdjustedCost
			perSite = append(perSite, siteCostUse{SiteID: site.ID, SiteName: site.Name, Amount: ptrF64(*previous.AdjustedCost), State: siteCostFallback})
			if previous.ObservedAt != nil && (quality.FallbackAt == nil || previous.ObservedAt.Before(*quality.FallbackAt)) {
				observedAt := *previous.ObservedAt
				quality.FallbackAt = &observedAt
			}
			continue
		}

		// 同日同步或今日成本读取失败时，缓存保留当天最后一次成功值用于展示。
		// 无日期或跨日缓存不能进入当天成本，避免把昨天的值带到今天。
		if currentDateOK && metric.Value != nil && retainedCache {
			quality.CollectedSites++
			quality.RetainedSites++
			quality.FallbackSites++
			quality.ConfirmedCost += *metric.Value * site.RechargeRate
			perSite = append(perSite, siteCostUse{SiteID: site.ID, SiteName: site.Name, Amount: ptrF64(*metric.Value * site.RechargeRate), State: siteCostRetained})
			if site.Metrics.TodayConsumeAt != nil && (quality.FallbackAt == nil || site.Metrics.TodayConsumeAt.Before(*quality.FallbackAt)) {
				fallbackAt := *site.Metrics.TodayConsumeAt
				quality.FallbackAt = &fallbackAt
			}
			continue
		}

		quality.FailedSites++
		quality.MissingSites++
		perSite = append(perSite, siteCostUse{SiteID: site.ID, SiteName: site.Name, State: siteCostMissing})
		reason := "fetch_error"
		if !currentDateOK {
			reason = "date_mismatch"
			if site.Metrics.TodayConsumeTimezone != businesstime.Timezone {
				reason = "旧费用尚未按新加坡日期重新读取，请同步这个站点；此操作不会修改主站。"
			}
		} else if stale {
			reason = "stale"
		}
		quality.Failures = append(quality.Failures, SiteCostFault{SiteName: site.Name, Reason: reason, ErrorDetail: site.Metrics.TodayConsumeErrorDetail})
	}

	if quality.ExpectedSites == 0 {
		quality.Complete = true
		quality.Mode = "exact"
	} else if quality.MissingSites > 0 && quality.CollectedSites == 0 {
		quality.Mode = "unavailable"
	} else if quality.MissingSites > 0 {
		quality.Mode = "partial"
	} else if quality.RetainedSites > 0 {
		quality.Complete = true
		quality.Mode = "retained"
	} else {
		quality.Complete = true
		quality.Mode = "exact"
	}
	return quality.ConfirmedCost, quality, perSite
}

// costModeSiteListUnavailable 表示首页读取站点列表本身失败。正常的“不可用”模式一定有站点数量（ExpectedSites > 0），
// 所以“不可用且没有站点数量”只会在站点列表没读到时出现。
const costModeSiteListUnavailable = "unavailable"

func costQualitySiteListUnavailable(quality *CostQuality) bool {
	return quality != nil && quality.Mode == costModeSiteListUnavailable && quality.ExpectedSites == 0
}

func cachedUpstreamCostSiteCounts(sites []upstream.Response) (totalSites, failedSites int) {
	for _, site := range sites {
		if !site.IsEnabled() || site.RechargeRate <= 0 {
			continue
		}
		totalSites++
		if site.Status == upstream.StatusError || site.Metrics.TodayConsume.Value == nil {
			failedSites++
		}
	}
	return totalSites, failedSites
}

// LiveMetrics 实时计算五项核心指标并返回。
// 同时将当天的指标作为快照 upsert 到数据库，确保趋势图数据持续积累。
//
// 计算逻辑：
//   - todayProfit:     管理员站点今日总实际消费，通过 sub2api /api/v1/admin/usage/stats 获取
//   - siteBalance:     管理员站点所有非 admin 用户余额之和，通过 sub2api /api/v1/admin/users 分页求和
//   - todayPurchase:   所有上游站点当前值或最后成功值 × 站点倍率之和
//   - upstreamBalance: 所有上游站点余额 × 站点倍率之和（复用已同步的内存数据）
//   - netProfit:       todayProfit - todayPurchase；只有完全没有成本值时才为 nil
func (s *MetricsService) LiveMetrics(ctx context.Context, userID string) (MetricsResponse, error) {
	ctx = withAccountCurrentDate(ctx, businesstime.DateAt(s.currentTime()))
	// 获取并校验 admin 会话（平台感知：sub2api 检查 AccessToken，new-api 检查 Cookie+UserID）。
	adminAccountID, err := s.requireCurrentAdminAccount(ctx, userID)
	if err != nil {
		return MetricsResponse{}, err
	}
	record, err := s.store.Get(ctx, userID, adminAccountID)
	if err != nil {
		return MetricsResponse{}, err
	}
	if record == nil || !record.Session.IsAuthenticated() {
		return MetricsResponse{}, requestError(ErrorAdminOnly)
	}

	// 如有必要先刷新令牌（new-api 不使用 refresh token，RefreshSession 会直接返回原会话）。
	session, err := s.freshAdminSession(ctx, userID, adminAccountID, record)
	if err != nil {
		return MetricsResponse{}, requestError(ErrorAdminOnly)
	}

	// 校验 admin 角色（平台中性）。
	if err := s.platform.VerifyAdmin(session); err != nil {
		return MetricsResponse{}, requestError(ErrorAdminOnly)
	}

	// 并行获取四项独立数据：今日盈利、站点余额、分组数量、上游指标。
	// 营收或成本失败时保留其他指标，用 metricErrors 标注失败项且不写快照。
	// 余额和分组数量保持原有零值降级行为。
	today := businesstime.DateAt(s.currentTime())
	var (
		todayProfitVal  float64
		todayProfitErr  error
		siteBalance     float64
		siteBalanceErr  error
		groupCount      int
		groupCountErr   error
		upstreamBalance float64
		knownBalances   int
		costQuality     *CostQuality
		wg              sync.WaitGroup
	)

	// goroutine 1: 今日盈利额度（平台中性）。
	wg.Add(1)
	go func() {
		defer wg.Done()
		profit, err := s.platform.FetchAdminUsageStats(session, today, today)
		if err != nil {
			log.Printf("dashboard metrics: fetch usage stats failed user_id=%s err=%v", userID, err)
			todayProfitErr = err
			return
		}
		todayProfitVal = profit
	}()

	// goroutine 2: 站点用户总余额（平台中性）。
	wg.Add(1)
	go func() {
		defer wg.Done()
		filterConfig, err := s.metricsRepo.GetBalanceFilter(ctx, userID, adminAccountID)
		if err != nil {
			log.Printf("dashboard metrics: load balance filter failed user_id=%s err=%v, using defaults", userID, err)
			filterConfig = BalanceFilterConfig{ExcludeAdmin: true, ExcludeBalances: []float64{}}
		}
		balanceResult, err := s.platform.FetchAdminSiteBalanceFiltered(session, upstream.BalanceFilter{
			ExcludeAdmin:    filterConfig.ExcludeAdmin,
			ExcludeBalances: filterConfig.ExcludeBalances,
		})
		if err != nil {
			log.Printf("dashboard metrics: fetch site balance failed user_id=%s err=%v", userID, err)
			siteBalanceErr = err
			return
		}
		siteBalance = balanceResult.Balance
	}()

	// goroutine 3: 管理员站点分组数量（平台中性）。
	wg.Add(1)
	go func() {
		defer wg.Done()
		groups, err := s.platform.FetchAdminAllGroups(session)
		if err != nil {
			log.Printf("dashboard metrics: fetch admin groups failed user_id=%s err=%v", userID, err)
			groupCountErr = err
			return
		}
		for _, group := range groups {
			if group.ID != "0" {
				groupCount++
			}
		}
	}()

	// goroutine 4: 读取上游站点已同步缓存中的今日进货额度和总余额，不触发上游请求。
	// 使用 List（用户请求路径，自动过滤当前工作区站点）。
	wg.Add(1)
	go func() {
		defer wg.Done()
		// 使用上面已经解析好的工作区读取站点，不再让 List 重新解析一次，
		// 避免读取期间切换工作区时把另一个工作区的成本写进当前工作区。
		sites, listErr := s.upstreams.ListSitesForWorkspace(ctx, userID, adminAccountID)
		if listErr != nil {
			// 站点列表没读到时，成本不可用；不能把它当成“0 个站点、成本 0、完整”。
			log.Printf("dashboard metrics: list sites failed user_id=%s err=%v", userID, listErr)
			observedAt := s.currentTime()
			costQuality = &CostQuality{BusinessDate: today, Mode: costModeSiteListUnavailable, ObservedAt: &observedAt}
			return
		}

		total, cq := summarizeCachedUpstreamCostsWithHistoryAt(sites, today, s.maxStaleness(), nil, s.currentTime())
		costQuality = cq
		targetSites := 0
		allTargetsErrored := true
		for _, site := range sites {
			if !site.IsEnabled() || site.RechargeRate <= 0 {
				continue
			}
			targetSites++
			if site.Status != upstream.StatusError {
				allTargetsErrored = false
			}
			if site.Metrics.Balance.Value != nil {
				upstreamBalance += *site.Metrics.Balance.Value * site.RechargeRate
				knownBalances++
			}
		}
		_ = targetSites
		_ = allTargetsErrored
		_ = total // total 在 costQuality.ConfirmedCost 中
	}()

	wg.Wait()
	var latestSnapshot *DailySnapshot
	if s.metricsRepo != nil {
		latestSnapshot, _ = s.metricsRepo.LatestDashboardSnapshot(ctx, userID, adminAccountID, today)
	}
	if todayProfitErr != nil && latestSnapshot != nil && latestSnapshot.TodayProfit != nil {
		todayProfitVal = *latestSnapshot.TodayProfit
	}
	if siteBalanceErr != nil && latestSnapshot != nil && latestSnapshot.SiteBalance != nil {
		siteBalance = *latestSnapshot.SiteBalance
	}
	if knownBalances == 0 && latestSnapshot != nil && latestSnapshot.UpstreamBalance != nil {
		upstreamBalance = *latestSnapshot.UpstreamBalance
	}
	if groupCountErr != nil && s.metricsRepo != nil {
		if cachedGroups, cacheErr := s.metricsRepo.ListGroupMetricCache(ctx, userID, adminAccountID, "revenue"); cacheErr == nil {
			for _, group := range cachedGroups {
				if group.GroupID != "0" {
					groupCount++
				}
			}
		}
	}

	// 构建响应：使用指针类型区分"不可用"和"0"。
	var todayProfit *float64
	if todayProfitErr == nil || latestSnapshot != nil && latestSnapshot.TodayProfit != nil {
		todayProfit = ptrF64(todayProfitVal)
	}
	var confirmedCost *float64
	var netProfitCeiling *float64
	settlementStatus := SettlementStatusUnavailable
	if costQuality != nil {
		if costQuality.Mode == "exact" || costQuality.Mode == "retained" || costQuality.Mode == "fallback" {
			confirmedCost = ptrF64(costQuality.ConfirmedCost)
		} else if costQuality.CollectedSites > 0 {
			confirmedCost = ptrF64(costQuality.ConfirmedCost)
		}
		if costQuality.Mode == "partial" && todayProfit != nil && confirmedCost != nil {
			ceiling := *todayProfit - *confirmedCost
			netProfitCeiling = &ceiling
		}
	}
	var todayPurchase *float64
	if costQuality != nil && (costQuality.CollectedSites > 0 || (costQuality.ExpectedSites == 0 && !costQualitySiteListUnavailable(costQuality))) {
		todayPurchase = ptrF64(costQuality.ConfirmedCost)

	}
	var netProfit *float64
	if todayProfit != nil && todayPurchase != nil {
		np := *todayProfit - costQuality.ConfirmedCost
		netProfit = &np
		switch costQuality.Mode {
		case "exact":
			settlementStatus = SettlementStatusFinal
		case "retained", "fallback":
			settlementStatus = SettlementStatusFallback
		case "partial":
			const minSettlementCoverage = 0.90
			if costQuality.ExpectedSites > 0 && float64(costQuality.CollectedSites)/float64(costQuality.ExpectedSites) >= minSettlementCoverage {
				settlementStatus = SettlementStatusPartialHigh
			} else {
				settlementStatus = SettlementStatusPartial
			}
		default:
			settlementStatus = SettlementStatusPartial
		}
	} else if costQuality != nil && costQuality.Mode == "partial" {
		// 部分成本：检查覆盖率决定 partial_high 还是 partial
		const minSettlementCoverage = 0.90
		if costQuality.ExpectedSites > 0 && float64(costQuality.CollectedSites)/float64(costQuality.ExpectedSites) >= minSettlementCoverage {
			settlementStatus = SettlementStatusPartialHigh
		} else {
			settlementStatus = SettlementStatusPartial
		}
	} else if confirmedCost != nil || todayProfit != nil {
		settlementStatus = SettlementStatusPartial
	}
	discountSource := s.liveRevenueDiscountSource(ctx, session, userID, adminAccountID, today, todayProfit, todayProfitErr, latestSnapshot)
	additionalCosts := s.additionalCostSummary(ctx, userID, adminAccountID, today, todayProfit, discountSource)
	// 折扣率读取失败或单独客户赠送未知时实收营收未知：营收按不可用显示并说明原因（沿用营收读取失败的显示），不写快照。
	discountUnknown := revenueDiscountReadFailed(additionalCosts)
	if discountUnknown {
		todayProfit = nil
	}
	var components AccountCostComponents
	var componentErr error
	accountSnapshotRunID := ""
	if s.accountCosts != nil {
		if latestSnapshot != nil && latestSnapshot.AccountStatsQuality == KeyCostQualityComplete {
			accountSnapshotRunID = s.certifiedAccountSnapshotRunID(ctx, userID, adminAccountID, today, latestSnapshot.AccountSnapshotRunID)
		}
		if repo, ok := s.metricsRepo.(accountLiveCostComponentRepository); ok {
			var keys upstream.KeyUsageForDateResult
			var readErr error
			if reader, ok := s.upstreams.(upstreamKeySnapshotReader); ok {
				keys, readErr = reader.CachedKeyUsageForDate(ctx, userID, adminAccountID, today)
			} else {
				readErr = requestError(ErrorUpstreamKeyUsageUnavailable)
			}
			components, componentErr = repo.AccountCostComponentsFromKeySnapshot(ctx, userID, adminAccountID, today, keys)
			if componentErr == nil && components.RequiresReplacementDeduction && readErr != nil {
				componentErr = readErr
			}
			components.SnapshotRunID = accountSnapshotRunID
		} else {
			components, componentErr = s.accountCosts.AccountCostComponentsForSnapshotRun(ctx, userID, adminAccountID, today, accountSnapshotRunID, today)
			if components.RequiresReplacementDeduction {
				components.ReplacementDeductionCents = nil
			}
			if componentErr == nil && components.SnapshotRunID == "" && !components.RequiresReplacementDeduction {
				components.SnapshotRunID = accountSnapshotRunID
			}
		}
	}
	operatingCost, adjustedNetProfit, adjustedProfitMargin := projectOperatingCost(todayPurchase, todayProfit, additionalCosts, components, componentErr)
	marginQuality := "exact"
	if adjustedProfitMargin == nil || costQuality == nil || costQuality.Mode == "unavailable" {
		marginQuality = "unavailable"
	} else if costQuality.ExpectedSites > 0 && float64(costQuality.CollectedSites)/float64(costQuality.ExpectedSites) < 0.90 {
		marginQuality = "ceiling"
	}
	var accountPurchaseCost, replacementDeduction *float64
	accountStatsQuality := ""
	var accountExpectedCount, accountCompletedCount *int
	if latestSnapshot != nil && components.SnapshotRunID != "" && latestSnapshot.AccountSnapshotRunID == components.SnapshotRunID {
		accountStatsQuality = latestSnapshot.AccountStatsQuality
		accountExpectedCount = latestSnapshot.AccountExpectedCount
		accountCompletedCount = latestSnapshot.AccountCompletedCount
	}
	if additionalCosts != nil {
		purchase := float64(components.AccountPurchaseCostCents) / 100
		accountPurchaseCost = &purchase
		replacementDeduction = additionalCosts.ReplacementDeduction
		if additionalCosts.AccountQuality != "" {
			accountStatsQuality = additionalCosts.AccountQuality
		}
	}

	result := MetricsResponse{
		Date:                        today,
		Timezone:                    businesstime.Timezone,
		TodayProfit:                 todayProfit,
		SiteBalance:                 siteBalance,
		TodayPurchase:               todayPurchase,
		NetProfit:                   netProfit,
		ConfirmedCost:               confirmedCost,
		NetProfitCeiling:            netProfitCeiling,
		SettlementStatus:            settlementStatus,
		UpstreamBalance:             upstreamBalance,
		GroupCount:                  groupCount,
		CostQuality:                 costQuality,
		AdditionalCosts:             additionalCosts,
		OperatingCost:               operatingCost,
		AdjustedNetProfit:           adjustedNetProfit,
		AdjustedProfitMargin:        adjustedProfitMargin,
		AdjustedProfitMarginQuality: marginQuality,
		AccountSnapshotRunID:        components.SnapshotRunID,
		AccountExpectedCount:        accountExpectedCount,
		AccountCompletedCount:       accountCompletedCount,
		AccountStatsQuality:         accountStatsQuality,
		AccountPurchaseCost:         accountPurchaseCost,
		ReplacementDeduction:        replacementDeduction,
	}

	if discountUnknown && additionalCosts.revenueDiscountReason != "" {
		// 单独客户原因优先：包括主站总营收失败、改用快照营收但还没有单独客户结果的情况。
		result.MetricErrors = map[string]string{"todayProfit": additionalCosts.revenueDiscountReason}
	} else if todayProfitErr != nil {
		result.MetricErrors = map[string]string{
			"todayProfit": todayProfitErr.Error(),
		}
	} else if discountUnknown {
		result.MetricErrors = map[string]string{"todayProfit": revenueDiscountUnavailableReason}
	}

	// 营收与成本独立保存；成本不完整时仍保留可用营收（live_cache 不覆盖 final 行）。
	if todayProfitErr == nil && todayProfit != nil {
		s.upsertSnapshot(ctx, userID, adminAccountID, today, result)
	}

	return result, nil
}

// Trends 查询历史趋势数据，返回最近 days 天的每日快照（不含当天）。
// 当天的数据由前端通过 LiveMetrics 获取后追加到序列末尾。
func (s *MetricsService) Trends(ctx context.Context, userID string, days int) (TrendResponse, error) {
	if days != 7 && days != 30 {
		days = 7
	}
	// 按当前工作区过滤趋势数据。
	adminAccountID, err := s.requireCurrentAdminAccount(ctx, userID)
	if err != nil {
		return TrendResponse{}, err
	}
	today := businesstime.DateAt(s.currentTime())
	snapshots, err := s.metricsRepo.ListRange(ctx, userID, adminAccountID, days, today)
	if err != nil {
		return TrendResponse{}, err
	}
	points := make([]TrendPoint, 0, len(snapshots))
	for _, snap := range snapshots {
		status := snap.SettlementStatus
		if status == "" {
			status = SettlementStatusFinal
		}
		todayPurchase := snap.TodayPurchase
		netProfit := snap.NetProfit
		var confirmedCost *float64
		var netProfitCeiling *float64
		if status == SettlementStatusPartial || status == SettlementStatusPartialHigh || status == SettlementStatusProvisional {
			confirmedCost = snap.TodayPurchase
			todayPurchase = nil
			netProfitCeiling = snap.NetProfit
			netProfit = nil
			if status != SettlementStatusPartialHigh {
				confirmedCost = snap.OperatingCost
				netProfitCeiling = snap.AdjustedNetProfit
			}
		}
		points = append(points, TrendPoint{
			Date:               snap.Date.Format("2006-01-02"),
			TodayProfit:        snap.TodayProfit, // 保留 *float64，NULL 表示该天未采集
			SiteBalance:        derefF64(snap.SiteBalance),
			TodayPurchase:      todayPurchase, // 部分/临时结算不作为正式成本值
			NetProfit:          netProfit,     // 部分/临时结算不作为正式利润值
			ConfirmedCost:      confirmedCost,
			NetProfitCeiling:   netProfitCeiling,
			SettlementStatus:   status,
			CostExpectedCount:  snap.CostExpectedCount,
			CostCollectedCount: snap.CostCollectedCount,
			CostFreshCount:     snap.CostFreshCount,
			CostRetainedCount:  snap.CostRetainedCount,
			CostMissingCount:   snap.CostMissingCount,
			CostQualityMode:    snap.CostQualityMode,
			UpstreamBalance:    derefF64(snap.UpstreamBalance),
			AdditionalCost:     snap.AdditionalCost,
			OperatingCost:      snap.OperatingCost,
			AdjustedNetProfit:  snap.AdjustedNetProfit,
			RevenueDiscount:    snap.RevenueDiscount,
		})
	}
	return TrendResponse{Points: points}, nil
}

// StartScheduler 启动午夜快照调度协程（00:05/00:15/00:30 三次触发）和启动补结扫描。
// 每天三次触发确保即使用户当天未访问仪表盘，趋势图也不会出现空缺。
func (s *MetricsService) StartScheduler(ctx context.Context) {
	// 启动时执行一次恢复扫描（补结 SETTLEMENT_BASELINE_DATE 到昨日的缺口）。
	go s.startupRecovery(ctx)

	go func() {
		loc := businesstime.Location()
		// 每天午夜后依次触发：00:05、00:15、00:30。
		retryMinutes := []int{5, 15, 30}

		for {
			now := s.currentTime().In(loc)
			nextDay := time.Date(now.Year(), now.Month(), now.Day()+1, 0, 0, 0, 0, loc)

			for _, minute := range retryMinutes {
				fireAt := nextDay.Add(time.Duration(minute) * time.Minute)
				timer := time.NewTimer(time.Until(fireAt))
				select {
				case <-ctx.Done():
					timer.Stop()
					return
				case <-timer.C:
					s.snapshotAll(ctx)
				}
			}
		}
	}()
}

// snapshotAll 遍历所有活跃 admin 用户，对昨天的日期执行精确日结。
// 按 SPEC 4.3：调用 finalizeBusinessDate，营收和成本都精确按日期查询，不再读取缓存。
func (s *MetricsService) snapshotAll(ctx context.Context) {
	defer func() {
		if r := recover(); r != nil {
			log.Printf("dashboard scheduler panic recovered: %v", r)
		}
	}()

	refs, err := s.store.ActiveSessions(ctx)
	if err != nil {
		log.Printf("dashboard scheduler: list active users failed: %v", err)
		return
	}

	loc := businesstime.Location()
	yesterday := businesstime.DateAt(s.currentTime().In(loc).AddDate(0, 0, -1))

	for _, ref := range refs {
		if err := s.finalizeBusinessDate(ctx, ref, yesterday, SnapshotSourceDatedQuery); err != nil {
			log.Printf("dashboard scheduler: finalize failed user_id=%s date=%s err=%v",
				ref.UserID, yesterday, err)
		}
	}
}

// upsertSnapshot 将实时指标写入 dashboard_daily_stats 表（live_cache 来源）。
// 冲突时更新已有行，但不覆盖 final 行（由 repository 层的 Upsert 保护）。
func (s *MetricsService) upsertSnapshot(ctx context.Context, userID, adminAccountID, date string, metrics MetricsResponse) {
	parsedDate, err := time.ParseInLocation("2006-01-02", date, businesstime.Location())
	if err != nil {
		log.Printf("dashboard metrics: invalid date %s: %v", date, err)
		return
	}
	id, err := metricsRandomID()
	if err != nil {
		log.Printf("dashboard metrics: generate id failed: %v", err)
		return
	}
	now := s.currentTime()
	snapshotStatus := SettlementStatusProvisional
	if metrics.SettlementStatus == SettlementStatusFallback {
		snapshotStatus = SettlementStatusFallback
	}
	var additionalCost *float64
	var rechargeFee *float64
	var rechargeFeeRate *float64
	var promotionCost *float64
	var fixedCost *float64
	var adjustmentCost *float64
	var revenueDiscount, revenueDiscountRate *float64
	var revenueDiscountDetail []byte
	if revenueDiscountReadFailed(metrics.AdditionalCosts) {
		// 折扣未知时保留已存快照，不把折扣写成空值；下一轮刷新再写。
		log.Printf("dashboard metrics: skip snapshot, revenue discount unavailable user_id=%s date=%s", userID, date)
		return
	}
	if metrics.AdditionalCosts != nil {
		additionalCost = metrics.AdditionalCosts.Total
		rechargeFee, rechargeFeeRate = rechargeFeeSummary(metrics.AdditionalCosts)
		promotionCost, fixedCost, adjustmentCost = additionalCostCategorySummary(metrics.AdditionalCosts)
		revenueDiscount, revenueDiscountRate, revenueDiscountDetail = revenueDiscountSummary(metrics.AdditionalCosts)
	}
	snapshotTodayPurchase := metrics.TodayPurchase
	snapshotNetProfit := metrics.NetProfit
	snapshotOperatingCost := metrics.OperatingCost
	snapshotAdjustedNetProfit := metrics.AdjustedNetProfit
	if metrics.CostQuality != nil && metrics.CostQuality.ExpectedSites > 0 &&
		metrics.CostQuality.CollectedSites == 0 && metrics.CostQuality.MissingSites > 0 {
		// 临时按 0 只用于首页实时展示，不能写成当天已确认的历史成本或利润。
		snapshotTodayPurchase = nil
		snapshotNetProfit = nil
		snapshotOperatingCost = nil
		snapshotAdjustedNetProfit = nil
	}
	snapshot := DailySnapshot{
		ID:                    id,
		UserID:                userID,
		AdminAccountID:        adminAccountID,
		Date:                  parsedDate,
		TodayProfit:           metrics.TodayProfit,
		SiteBalance:           ptrF64(metrics.SiteBalance),
		TodayPurchase:         snapshotTodayPurchase,
		NetProfit:             snapshotNetProfit,
		UpstreamBalance:       ptrF64(metrics.UpstreamBalance),
		CreatedAt:             now,
		SettlementStatus:      snapshotStatus,
		SnapshotSource:        SnapshotSourceLiveCache,
		ObservedAt:            &now,
		AdditionalCost:        additionalCost,
		RechargeFee:           rechargeFee,
		RechargeFeeRate:       rechargeFeeRate,
		PromotionCost:         promotionCost,
		FixedCost:             fixedCost,
		AdjustmentCost:        adjustmentCost,
		RevenueDiscount:       revenueDiscount,
		RevenueDiscountRate:   revenueDiscountRate,
		RevenueDiscountDetail: revenueDiscountDetail,
		AdditionalCostRecords: additionalCostRecords(metrics.AdditionalCosts),
		OperatingCost:         snapshotOperatingCost,
		AdjustedNetProfit:     snapshotAdjustedNetProfit,
		AccountSnapshotRunID:  metrics.AccountSnapshotRunID,
		AccountExpectedCount:  metrics.AccountExpectedCount,
		AccountCompletedCount: metrics.AccountCompletedCount,
		AccountStatsQuality:   metrics.AccountStatsQuality,
		AccountPurchaseCost:   metrics.AccountPurchaseCost,
		ReplacementDeduction:  metrics.ReplacementDeduction,
	}
	if costQualitySiteListUnavailable(metrics.CostQuality) {
		// 站点列表没读到：站点数量未知，只保存模式，计数留空（不写成 0/0）。
		snapshot.CostQualityMode = metrics.CostQuality.Mode
	} else if metrics.CostQuality != nil {
		snapshot.CostExpectedCount = intPtr(metrics.CostQuality.ExpectedSites)
		snapshot.CostCollectedCount = intPtr(metrics.CostQuality.CollectedSites)
		snapshot.CostFreshCount = intPtr(metrics.CostQuality.FreshSites)
		snapshot.CostRetainedCount = intPtr(metrics.CostQuality.RetainedSites)
		snapshot.CostMissingCount = intPtr(metrics.CostQuality.MissingSites)
		snapshot.CostQualityMode = metrics.CostQuality.Mode
	}
	if err := s.metricsRepo.Upsert(ctx, snapshot); err != nil {
		log.Printf("dashboard metrics: upsert snapshot failed user_id=%s date=%s err=%v", userID, date, err)
	}
}

// AdminGroups 获取管理员站点的所有分组列表（平台中性）。
func (s *MetricsService) AdminGroups(ctx context.Context, userID string) (AdminGroupsResponse, error) {
	adminAccountID, err := s.requireCurrentAdminAccount(ctx, userID)
	if err != nil {
		return AdminGroupsResponse{}, err
	}
	record, err := s.store.Get(ctx, userID, adminAccountID)
	if err != nil {
		return AdminGroupsResponse{}, err
	}
	if record == nil || !record.Session.IsAuthenticated() {
		return AdminGroupsResponse{}, requestError(ErrorAdminOnly)
	}

	session, err := s.freshAdminSession(ctx, userID, adminAccountID, record)
	if err != nil {
		return AdminGroupsResponse{}, requestError(ErrorAdminOnly)
	}

	groups, err := s.platform.FetchAdminGroups(session)
	if err != nil {
		return AdminGroupsResponse{}, err
	}

	items := make([]AdminGroupItem, 0, len(groups))
	for _, g := range groups {
		platform := ""
		if g.Platform != nil {
			platform = *g.Platform
		}
		items = append(items, AdminGroupItem{
			ID:         g.ID,
			Name:       g.Name,
			Platform:   platform,
			Multiplier: g.MultiplierDisplay,
		})
	}
	return AdminGroupsResponse{Count: len(items), Groups: items}, nil
}

// GroupUsageToday 获取主站按 group_id 汇总的今日营收。成本和净利润由 LiveMetrics
// 按全站点总账计算；它只读已有连接补充可直接归属的利润，绝不修改连接。
func (s *MetricsService) GroupUsageToday(ctx context.Context, userID string) (GroupUsageTodayResponse, error) {
	adminAccountID, err := s.requireCurrentAdminAccount(ctx, userID)
	if err != nil {
		return GroupUsageTodayResponse{}, err
	}
	record, err := s.store.Get(ctx, userID, adminAccountID)
	if err != nil {
		return GroupUsageTodayResponse{}, err
	}
	if record == nil || !record.Session.IsAuthenticated() {
		return GroupUsageTodayResponse{}, requestError(ErrorAdminOnly)
	}

	session, err := s.freshAdminSession(ctx, userID, adminAccountID, record)
	if err != nil {
		return GroupUsageTodayResponse{}, requestError(ErrorAdminOnly)
	}

	if err := s.platform.VerifyAdmin(session); err != nil {
		return GroupUsageTodayResponse{}, requestError(ErrorAdminOnly)
	}

	date := businesstime.DateAt(s.currentTime())
	return s.realGroupUsageToday(ctx, userID, adminAccountID, session, date)
}

// UpstreamKeyUsageToday 获取当前工作区所有上游站点中，今天有消费的 key 明细（仪表盘「今日成本」下钻）。
// 数据在首页运营区和成本明细弹窗按需请求，不参与 LiveMetrics 的批量指标计算。
// 同日逐 Key 快照由上游同步后采集；这里仅整理缓存并按金额降序返回。
func (s *MetricsService) UpstreamKeyUsageToday(ctx context.Context, userID string) (UpstreamKeyUsageTodayResponse, error) {
	return s.upstreamKeyUsageTodayForDate(ctx, userID, businesstime.DateAt(s.currentTime()), false)
}

// UpstreamKeyUsageTodayIncludingZero also keeps collected zero amounts so callers
// can distinguish a zero-cost Key from a Key that has not been collected.
func (s *MetricsService) UpstreamKeyUsageTodayIncludingZero(ctx context.Context, userID string) (UpstreamKeyUsageTodayResponse, error) {
	return s.upstreamKeyUsageTodayForDate(ctx, userID, businesstime.DateAt(s.currentTime()), true)
}

func (s *MetricsService) UpstreamKeyRecordedTotals(ctx context.Context, userID string) (UpstreamKeyRecordedTotalsResponse, error) {
	adminAccountID := ""
	if s.accounts != nil {
		var err error
		adminAccountID, err = s.accounts.RequireCurrentID(ctx, userID)
		if err != nil {
			return UpstreamKeyRecordedTotalsResponse{}, err
		}
	}
	reader, ok := s.metricsRepo.(upstreamKeyRecordedTotalsReader)
	if !ok {
		return UpstreamKeyRecordedTotalsResponse{}, requestError(ErrorUpstreamKeyRecordedTotalsUnavailable)
	}
	items, err := reader.UpstreamKeyRecordedTotals(ctx, userID, adminAccountID)
	if err != nil {
		return UpstreamKeyRecordedTotalsResponse{}, requestError(ErrorUpstreamKeyRecordedTotalsUnavailable)
	}
	if items == nil {
		items = []UpstreamKeyRecordedTotalItem{}
	}
	return UpstreamKeyRecordedTotalsResponse{WorkspaceAdminAccountID: adminAccountID, Items: items}, nil
}

func (s *MetricsService) upstreamKeyUsageTodayForDate(ctx context.Context, userID, date string, includeZero bool) (UpstreamKeyUsageTodayResponse, error) {
	reader, ok := s.upstreams.(upstreamKeySnapshotReader)
	if !ok {
		return UpstreamKeyUsageTodayResponse{}, requestError(ErrorUpstreamKeyUsageUnavailable)
	}
	adminAccountID := ""
	if s.accounts != nil {
		var err error
		adminAccountID, err = s.accounts.RequireCurrentID(ctx, userID)
		if err != nil {
			return UpstreamKeyUsageTodayResponse{}, err
		}
	}
	result, err := reader.CachedKeyUsageForDate(ctx, userID, adminAccountID, date)
	if err != nil {
		return UpstreamKeyUsageTodayResponse{}, requestError(ErrorUpstreamKeyUsageUnavailable)
	}
	response := UpstreamKeyUsageTodayResponse{WorkspaceAdminAccountID: adminAccountID, Date: date, Keys: []UpstreamKeyUsageTodayItem{}, Sites: []UpstreamKeyUsageSite{}, TotalSites: result.ExpectedSites, AutoRefreshEnabled: result.AutoRefreshEnabled}
	for _, site := range result.Sites {
		status := site.Status
		if !site.Complete || site.Timezone != businesstime.Timezone || site.ConsumeDate != date || result.BusinessDate != date {
			status = "missing"
		} else if status == "" {
			status = "ok"
		}
		item := UpstreamKeyUsageSite{SiteID: site.SiteID, SiteName: site.SiteName, Status: status, CollectedAt: site.CollectedAt, ErrorKey: site.Error}
		if status != "missing" {
			item.CoverageEnd = site.CoverageEnd
		}
		response.Sites = append(response.Sites, item)
		if status == "missing" {
			response.FailedSites++
			continue
		}
		for _, item := range site.Items {
			if !includeZero && item.TodayAmount == 0 {
				continue
			}
			ids := item.KeyIDs
			if len(ids) == 0 {
				ids = []string{item.KeyID}
			}
			response.Keys = append(response.Keys, UpstreamKeyUsageTodayItem{SiteID: item.SiteID, SiteName: item.SiteName, Platform: string(item.Platform), KeyID: item.KeyID, KeyIDs: ids, Merged: item.Merged, KeyName: item.KeyName, GroupName: item.GroupName, TodayAmount: item.TodayAmount, RawAmount: item.RawAmount, RechargeRate: item.RechargeRate})
			response.Total += item.TodayAmount
		}
	}
	sort.SliceStable(response.Keys, func(i, j int) bool { return response.Keys[i].TodayAmount > response.Keys[j].TodayAmount })
	return response, nil
}

// UpstreamBalanceBreakdown 获取当前工作区所有上游站点的余额明细（仪表盘「上游总余额」下钻）。
// 直接复用已同步缓存数据，不触发外部平台请求；未知余额（rechargeRate 未配置或尚未同步成功）的站点排在列表最后，
// total 只对已知余额求和，与 LiveMetrics 中 upstreamBalance 的计算口径一致。
func (s *MetricsService) UpstreamBalanceBreakdown(ctx context.Context, userID string) (UpstreamBalanceBreakdownResponse, error) {
	items, err := s.upstreams.BalanceBreakdown(ctx, userID)
	if err != nil {
		return UpstreamBalanceBreakdownResponse{}, err
	}

	sort.SliceStable(items, func(i, j int) bool {
		if items[i].Balance == nil || items[j].Balance == nil {
			return items[i].Balance != nil
		}
		return *items[i].Balance > *items[j].Balance
	})

	responseItems := make([]UpstreamBalanceBreakdownItem, 0, len(items))
	var total float64
	for _, item := range items {
		responseItems = append(responseItems, UpstreamBalanceBreakdownItem{
			SiteID:       item.SiteID,
			SiteName:     item.SiteName,
			Platform:     string(item.Platform),
			Balance:      item.Balance,
			RawBalance:   item.RawBalance,
			RechargeRate: item.RechargeRate,
			LastSyncedAt: item.LastSyncedAt,
			Status:       string(item.Status),
		})
		if item.Balance != nil {
			total += *item.Balance
		}
	}

	return UpstreamBalanceBreakdownResponse{
		Total: total,
		Sites: responseItems,
	}, nil
}

// GetBalanceFilter 读取当前用户当前工作区的余额筛选配置。
func (s *MetricsService) GetBalanceFilter(ctx context.Context, userID string) (BalanceFilterConfig, error) {
	// 按当前工作区隔离筛选配置。
	adminAccountID, err := s.requireCurrentAdminAccount(ctx, userID)
	if err != nil {
		return BalanceFilterConfig{}, err
	}
	return s.metricsRepo.GetBalanceFilter(ctx, userID, adminAccountID)
}

// SaveBalanceFilter 保存用户当前工作区的余额筛选配置。
func (s *MetricsService) SaveBalanceFilter(ctx context.Context, userID string, config BalanceFilterConfig) error {
	// 按当前工作区隔离筛选配置。
	adminAccountID, err := s.requireCurrentAdminAccount(ctx, userID)
	if err != nil {
		return err
	}
	config.UserID = userID
	config.AdminAccountID = adminAccountID
	return s.metricsRepo.SaveBalanceFilter(ctx, config)
}

func (s *MetricsService) requireCurrentAdminAccount(ctx context.Context, userID string) (string, error) {
	if s.accounts == nil {
		return "", requestError(ErrorAdminOnly)
	}
	return s.accounts.RequireCurrentID(ctx, userID)
}

func metricsRandomID() (string, error) {
	bytes := make([]byte, 16)
	if _, err := rand.Read(bytes); err != nil {
		return "", err
	}
	bytes[6] = (bytes[6] & 0x0f) | 0x40
	bytes[8] = (bytes[8] & 0x3f) | 0x80
	encoded := hex.EncodeToString(bytes)
	return encoded[0:8] + "-" + encoded[8:12] + "-" + encoded[12:16] + "-" + encoded[16:20] + "-" + encoded[20:32], nil
}

// derefF64 安全解引用 *float64，nil 时返回 0。
func derefF64(v *float64) float64 {
	if v == nil {
		return 0
	}
	return *v
}

// ptrF64 将 float64 转为 *float64。
func ptrF64(v float64) *float64 {
	return &v
}

func intPtr(v int) *int {
	return &v
}

func additionalCostTotal(summary *AdditionalCostSummary) *float64 {
	if summary == nil {
		return nil
	}
	return summary.Total
}

func rechargeFeeSummary(summary *AdditionalCostSummary) (*float64, *float64) {
	if summary == nil {
		return nil, nil
	}
	return summary.RechargeFee, summary.FeeRate
}

func additionalCostCategorySummary(summary *AdditionalCostSummary) (*float64, *float64, *float64) {
	if summary == nil {
		return nil, nil, nil
	}
	return ptrF64(summary.Promotion), ptrF64(summary.Fixed), ptrF64(summary.Adjustment)
}

func additionalCostRecords(summary *AdditionalCostSummary) []AdditionalCostRecord {
	if summary == nil {
		return nil
	}
	return summary.Records
}

// finalizeBusinessDate 对指定 SessionRef 的指定新加坡业务日期执行精确日结。
// date 由调用方传入（"2006-01-02"），函数内部禁止用 time.Now() 推导业务日期。
// 记录 finalized_at、observed_at 使用 time.Now() 是合法的。
func (s *MetricsService) finalizeBusinessDate(ctx context.Context, ref ActiveSessionRef, date string, snapshotSource string) error {
	ctx = withAccountCurrentDate(ctx, businesstime.DateAt(s.currentTime()))
	release, err := s.acquireCostFinalization(ctx, ref, date)
	if err != nil {
		return err
	}
	defer release()
	userID := ref.UserID
	adminAccountID := ref.AdminAccountID
	record, err := s.store.Get(ctx, userID, adminAccountID)
	if err != nil || record == nil || !record.Session.IsAuthenticated() {
		return errors.New("no authenticated session")
	}
	session, err := s.freshAdminSession(ctx, userID, adminAccountID, record)
	if err != nil {
		return err
	}

	parsedDate, err := time.ParseInLocation("2006-01-02", date, businesstime.Location())
	if err != nil {
		return err
	}

	// 营收查询（精确按日期查询，不使用 TodayConsume 缓存）。
	revenue, revenueErr := s.platform.FetchAdminUsageStats(session, date, date)

	// 逐站点成本查询：用各站点自己的 session（不使用仪表盘 admin 账户 session）。
	siteCostResults, fetchErr := s.upstreams.FetchSiteCostsForDate(ctx, userID, adminAccountID, date)
	if fetchErr != nil {
		log.Printf("dashboard finalize: fetch site costs failed user_id=%s date=%s err=%v", userID, date, fetchErr)
		return fetchErr
	}
	if len(siteCostResults) == 0 {
		err := errors.New("no upstream site cost targets")
		log.Printf("dashboard finalize: no upstream site cost targets user_id=%s admin_account_id=%s date=%s", userID, adminAccountID, date)
		return err
	}
	now := s.currentTime().UTC()
	attemptRunID, idErr := metricsRandomID()
	if idErr != nil {
		return idErr
	}
	var keyRuns []UpstreamKeyCostRun
	if s.keyUsageForDate != nil {
		keyResult, keyErr := s.keyUsageForDate.KeyUsageForDate(ctx, userID, adminAccountID, date)
		if keyErr != nil {
			log.Printf("dashboard finalize: account key snapshot unavailable user_id=%s date=%s err=%v", userID, date, keyErr)
		} else {
			keyRuns = buildAccountKeyCostRuns(userID, adminAccountID, attemptRunID, date, siteCostResults, keyResult, now, businesstime.DateAt(s.currentTime()))
		}
	}
	attempts := make([]SiteDailyCost, 0, len(siteCostResults))
	for _, r := range siteCostResults {
		siteCostID, idErr := metricsRandomID()
		if idErr != nil {
			log.Printf("dashboard finalize: generate site cost id failed err=%v, skipping site %s", idErr, r.SiteID)
			continue
		}
		attemptAt := r.Meta.ObservedAt
		if attemptAt.IsZero() {
			attemptAt = now
		}
		siteCost := SiteDailyCost{
			ID:                siteCostID,
			UserID:            userID,
			AdminAccountID:    adminAccountID,
			Date:              parsedDate,
			SiteID:            r.SiteID,
			SiteName:          r.SiteName,
			Platform:          string(r.Platform),
			RechargeRate:      r.RechargeRate,
			Status:            "missing",
			Source:            "none",
			LastAttemptStatus: "failed",
			LastAttemptAt:     &attemptAt,
			LastAttemptRunID:  attemptRunID,
		}
		if r.Err != nil {
			siteCost.LastAttemptError = r.Err.Error()
		} else {
			adjusted := r.RawCost * r.RechargeRate
			siteCost.RawCost = &r.RawCost
			siteCost.AdjustedCost = &adjusted
			if r.Meta.Source == "key_sum_best_effort" {
				siteCost.Status = "partial"
				siteCost.Source = "best_effort"
			} else {
				siteCost.Status = "ok"
				siteCost.Source = snapshotSource
			}
			siteCost.ObservedAt = &attemptAt
			siteCost.LastAttemptStatus = siteCost.Status
		}
		attempts = append(attempts, siteCost)
	}

	// 先记录站点尝试；营收失败时不写快照，等待下一轮重试。
	if revenueErr != nil {
		for _, attempt := range attempts {
			if upsertErr := s.metricsRepo.UpsertSiteCost(ctx, attempt); upsertErr != nil {
				log.Printf("dashboard finalize: upsert site attempt failed user_id=%s site_id=%s date=%s err=%v", userID, attempt.SiteID, date, upsertErr)
			}
		}
		log.Printf("dashboard finalize: revenue failed user_id=%s date=%s err=%v", userID, date, revenueErr)
		return revenueErr
	}

	snapshotID, idErr := metricsRandomID()
	if idErr != nil {
		log.Printf("dashboard finalize: generate snapshot id failed err=%v", idErr)
		return idErr
	}
	// 单独客户部分排队：固定日期键让同一工作区所有日期依次计算，持有到本函数返回（覆盖下面三个写入分支）。
	// 加锁顺序固定为先日期键、再固定键。进入排队后再取“今天”，晚于上面的快照写入时间。
	releaseLedger, lockErr := s.acquireCostFinalization(ctx, ref, giftLedgerSettlementLockDate)
	if lockErr != nil {
		return lockErr
	}
	defer releaseLedger()
	ledgerToday := businesstime.DateAt(s.currentTime())
	discountSource, sourceErr := s.settlementRevenueDiscountSource(ctx, session, userID, adminAccountID, date, ledgerToday)
	if sourceErr != nil {
		for _, attempt := range attempts {
			if upsertErr := s.metricsRepo.UpsertSiteCost(ctx, attempt); upsertErr != nil {
				log.Printf("dashboard finalize: upsert site attempt failed user_id=%s site_id=%s date=%s err=%v", userID, attempt.SiteID, date, upsertErr)
			}
		}
		log.Printf("dashboard finalize: read settled snapshot failed user_id=%s date=%s err=%v", userID, date, sourceErr)
		return sourceErr
	}
	additionalCosts := s.additionalCostSummary(ctx, userID, adminAccountID, date, ptrF64(revenue), discountSource)
	if revenueDiscountReadFailed(additionalCosts) {
		// 折扣未知时不写快照（与营收读取失败相同），等待下一轮重试。
		for _, attempt := range attempts {
			if upsertErr := s.metricsRepo.UpsertSiteCost(ctx, attempt); upsertErr != nil {
				log.Printf("dashboard finalize: upsert site attempt failed user_id=%s site_id=%s date=%s err=%v", userID, attempt.SiteID, date, upsertErr)
			}
		}
		log.Printf("dashboard finalize: revenue discount unavailable user_id=%s date=%s", userID, date)
		return revenueDiscountFailure(additionalCosts)
	}
	rechargeFee, rechargeFeeRate := rechargeFeeSummary(additionalCosts)
	promotionCost, fixedCost, adjustmentCost := additionalCostCategorySummary(additionalCosts)
	revenueDiscount, revenueDiscountRate, revenueDiscountDetail := revenueDiscountSummary(additionalCosts)
	snapshot := DailySnapshot{
		ID:                    snapshotID,
		UserID:                userID,
		AdminAccountID:        adminAccountID,
		Date:                  parsedDate,
		TodayProfit:           ptrF64(revenue),
		SiteBalance:           nil,
		TodayPurchase:         nil,
		NetProfit:             nil,
		UpstreamBalance:       nil,
		CreatedAt:             now,
		SettlementStatus:      SettlementStatusPartial,
		SnapshotSource:        snapshotSource,
		ObservedAt:            &now,
		FinalizedAt:           nil,
		AdditionalCost:        additionalCostTotal(additionalCosts),
		RechargeFee:           rechargeFee,
		RechargeFeeRate:       rechargeFeeRate,
		PromotionCost:         promotionCost,
		FixedCost:             fixedCost,
		AdjustmentCost:        adjustmentCost,
		RevenueDiscount:       revenueDiscount,
		RevenueDiscountRate:   revenueDiscountRate,
		RevenueDiscountDetail: revenueDiscountDetail,
		AdditionalCostRecords: additionalCostRecords(additionalCosts),
	}
	if finalizer, ok := s.metricsRepo.(dailySnapshotAccountFinalizer); ok {
		finalized, finalizeErr := finalizer.FinalizeDailySnapshotWithKeyRuns(ctx, snapshot, attempts, keyRuns)
		if finalizeErr != nil {
			log.Printf("dashboard finalize: finalize daily snapshot failed user_id=%s date=%s err=%v", userID, date, finalizeErr)
			return finalizeErr
		}
		if s.accountStats != nil {
			if accountErr := s.finalizeAutomaticAccountSubstate(ctx, finalized, attemptRunID, date, keyRuns, session); accountErr != nil {
				log.Printf("dashboard finalize: account substate incomplete user_id=%s date=%s err=%v", userID, date, accountErr)
				return accountErr
			}
		}
		log.Printf("dashboard finalize: done user_id=%s date=%s status=%s", userID, date, finalized.SettlementStatus)
		return nil
	}
	if finalizer, ok := s.metricsRepo.(dailySnapshotFinalizer); ok {
		finalized, finalizeErr := finalizer.FinalizeDailySnapshot(ctx, snapshot, attempts)
		if finalizeErr != nil {
			log.Printf("dashboard finalize: finalize daily snapshot failed user_id=%s date=%s err=%v", userID, date, finalizeErr)
			return finalizeErr
		}
		log.Printf("dashboard finalize: done user_id=%s date=%s status=%s", userID, date, finalized.SettlementStatus)
		return nil
	}

	// 非 PostgreSQL fake/替身保留旧的逐行行为，仅用于不带事务数据库的单元测试。
	collectedCount := 0
	for _, attempt := range attempts {
		if err := s.metricsRepo.UpsertSiteCost(ctx, attempt); err != nil {
			log.Printf("dashboard finalize: upsert site attempt failed user_id=%s site_id=%s date=%s err=%v", userID, attempt.SiteID, date, err)
			continue
		}
		if attempt.LastAttemptStatus == "ok" || attempt.LastAttemptStatus == "partial" {
			collectedCount++
		}
	}
	if len(attempts) > 0 && collectedCount == 0 {
		return errors.New("all upstream sites failed")
	}
	var totalCost float64
	allAccountLevel := true
	for _, attempt := range attempts {
		if attempt.AdjustedCost != nil {
			totalCost += *attempt.AdjustedCost
			if attempt.Status == "partial" {
				allAccountLevel = false
			}
		}
	}
	if len(attempts) > 0 && collectedCount == len(attempts) && allAccountLevel {
		snapshot.SettlementStatus = SettlementStatusFinal
		snapshot.FinalizedAt = &now
	} else if len(attempts) > 0 && float64(collectedCount)/float64(len(attempts)) >= 0.90 {
		snapshot.SettlementStatus = SettlementStatusPartialHigh
	}
	snapshot.TodayPurchase = ptrF64(totalCost)
	netProfit := revenue - totalCost
	snapshot.NetProfit = &netProfit
	snapshot.CostExpectedCount = intPtr(len(attempts))
	snapshot.CostCollectedCount = intPtr(collectedCount)
	if err := s.metricsRepo.Upsert(ctx, snapshot); err != nil {
		log.Printf("dashboard finalize: upsert snapshot failed user_id=%s date=%s err=%v", userID, date, err)
		return err
	}
	log.Printf("dashboard finalize: done user_id=%s date=%s status=%s", userID, date, snapshot.SettlementStatus)
	return nil
}

const startupRecoveryRecentDays = 7

// startupRecovery 扫描从 SETTLEMENT_BASELINE_DATE 到昨日的缺口，逐日补结算。
// 未配置 SETTLEMENT_BASELINE_DATE 时，只重试最近窗口内已有的非 final 快照，并保留昨日缺口补结。
// 不处理扫描窗口之前的日期。
func (s *MetricsService) startupRecovery(ctx context.Context) {
	loc := businesstime.Location()
	yesterday := businesstime.DateAt(s.currentTime().In(loc).AddDate(0, 0, -1))

	baselineStr := os.Getenv("SETTLEMENT_BASELINE_DATE")
	explicitBaseline := baselineStr != ""
	if !explicitBaseline {
		yesterdayTime, _ := time.ParseInLocation("2006-01-02", yesterday, loc)
		baselineStr = businesstime.DateAt(yesterdayTime.AddDate(0, 0, -(startupRecoveryRecentDays - 1)))
	}
	baseline, err := time.ParseInLocation("2006-01-02", baselineStr, loc)
	if err != nil {
		log.Printf("dashboard startup recovery: invalid SETTLEMENT_BASELINE_DATE=%s", baselineStr)
		return
	}
	yesterdayTime, _ := time.ParseInLocation("2006-01-02", yesterday, loc)

	if baseline.After(yesterdayTime) {
		log.Printf("dashboard startup recovery: baseline=%s is after yesterday=%s, skipping", baselineStr, yesterday)
		return
	}

	refs, err := s.store.ActiveSessions(ctx)
	if err != nil {
		log.Printf("dashboard startup recovery: list sessions failed: %v", err)
		return
	}

	log.Printf("dashboard startup recovery: scanning %s to %s for %d sessions", baselineStr, yesterday, len(refs))

	for _, ref := range refs {
		// 获取该 session 的现有快照，找出缺口。
		existing, err := s.metricsRepo.ListDailyStats(ctx, ref.UserID, ref.AdminAccountID, baselineStr, yesterday)
		if err != nil {
			log.Printf("dashboard startup recovery: list stats failed user_id=%s err=%v", ref.UserID, err)
			continue
		}
		existingMap := make(map[string]DailySnapshot)
		for _, snap := range existing {
			existingMap[snap.Date.Format("2006-01-02")] = snap
		}

		// 逐日检查，补结未 final 的日期。
		current := baseline
		for !current.After(yesterdayTime) {
			d := current.Format("2006-01-02")
			current = current.AddDate(0, 0, 1)
			snapshot, exists := existingMap[d]
			if exists && snapshot.SettlementStatus == SettlementStatusFinal &&
				(s.accountStats == nil || snapshot.AccountStatsQuality == KeyCostQualityComplete) {
				continue // 已结算，跳过
			}
			if !explicitBaseline && !exists && d != yesterday {
				continue
			}
			if exists && snapshot.SettlementStatus == SettlementStatusFinal && s.accountStats != nil {
				if err := s.retryAutomaticAccountSubstate(ctx, ref, snapshot); err != nil {
					log.Printf("dashboard startup recovery: account retry failed user_id=%s date=%s err=%v", ref.UserID, d, err)
				}
				continue
			}
			if err := s.finalizeBusinessDate(ctx, ref, d, SnapshotSourceDatedQuery); err != nil {
				log.Printf("dashboard startup recovery: finalize failed user_id=%s date=%s err=%v", ref.UserID, d, err)
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(500 * time.Millisecond):
			}
		}
	}
	log.Printf("dashboard startup recovery: completed")
}

func (s *MetricsService) retryAutomaticAccountSubstate(ctx context.Context, ref ActiveSessionRef, snapshot DailySnapshot) error {
	ctx = withAccountCurrentDate(ctx, businesstime.DateAt(s.currentTime()))
	repository, ok := s.metricsRepo.(accountSnapshotRunRepository)
	if !ok || s.accountStats == nil {
		return errors.New("account substate recovery is unavailable")
	}
	date := snapshot.Date.Format("2006-01-02")
	runID := snapshot.AccountSnapshotRunID
	if runID == "" {
		return errors.New("frozen account key snapshot is unavailable")
	}
	runs, err := repository.AccountKeyCostRunsForSnapshot(ctx, ref.UserID, ref.AdminAccountID, date, runID, businesstime.DateAt(s.currentTime()))
	if err != nil {
		return err
	}
	if !usableAccountRunForDate(runs, ref.UserID, ref.AdminAccountID, date, businesstime.DateAt(s.currentTime())) {
		return errors.New("这份账号费用尚未按新加坡日期重新核对，请点击“刷新账号统计”；旧历史记录保留，不会修改主站。")
	}
	record, err := s.store.Get(ctx, ref.UserID, ref.AdminAccountID)
	if err != nil || record == nil || !record.Session.IsAuthenticated() {
		return errors.New("no authenticated session")
	}
	session, err := s.freshAdminSession(ctx, ref.UserID, ref.AdminAccountID, record)
	if err != nil {
		return err
	}
	return s.finalizeAutomaticAccountSubstate(ctx, snapshot, runID, date, runs, session)
}

// DailyStats 查询指定日期范围内每天的结算状态，缺失日期返回 missing 占位。
// page 从 1 开始，pageSize 默认 31，最大 90。
func (s *MetricsService) DailyStats(ctx context.Context, userID string, from, to string, page, pageSize int, expand bool) ([]DailyStatItem, error) {
	ctx = withAccountCurrentDate(ctx, businesstime.DateAt(s.currentTime()))
	adminAccountID, err := s.requireCurrentAdminAccount(ctx, userID)
	if err != nil {
		return nil, err
	}

	loc := businesstime.Location()
	fromTime, err := time.ParseInLocation("2006-01-02", from, loc)
	if err != nil {
		return nil, requestError("dashboard.errors.invalidDate")
	}
	toTime, err := time.ParseInLocation("2006-01-02", to, loc)
	if err != nil {
		return nil, requestError("dashboard.errors.invalidDate")
	}
	if fromTime.After(toTime) {
		return nil, requestError("dashboard.errors.fromAfterTo")
	}
	totalDays := int(toTime.Sub(fromTime).Hours()/24) + 1
	if totalDays > 90 {
		return nil, requestError("dashboard.errors.rangeTooLarge")
	}

	if pageSize <= 0 || pageSize > 90 {
		pageSize = 31
	}
	if page < 1 {
		page = 1
	}

	snapshots, err := s.metricsRepo.ListDailyStats(ctx, userID, adminAccountID, from, to)
	if err != nil {
		return nil, err
	}
	snapMap := make(map[string]DailySnapshot)
	for _, snap := range snapshots {
		snapMap[snap.Date.Format("2006-01-02")] = snap
	}

	now := s.currentTime()
	currentDate := businesstime.DateAt(now)
	var currentSites []upstream.Response
	// 生成完整日期序列。
	items := make([]DailyStatItem, 0, totalDays)
	for d := fromTime; !d.After(toTime); d = d.AddDate(0, 0, 1) {
		dateStr := d.Format("2006-01-02")
		if snap, ok := snapMap[dateStr]; ok {
			item := DailyStatItem{
				Date:                  dateStr,
				SettlementStatus:      snap.SettlementStatus,
				SnapshotSource:        snap.SnapshotSource,
				TodayProfit:           snap.TodayProfit,
				CostExpectedCount:     snap.CostExpectedCount,
				CostCollectedCount:    snap.CostCollectedCount,
				CostFreshCount:        snap.CostFreshCount,
				CostRetainedCount:     snap.CostRetainedCount,
				CostMissingCount:      snap.CostMissingCount,
				CostQualityMode:       snap.CostQualityMode,
				AccountSnapshotRunID:  snap.AccountSnapshotRunID,
				AccountExpectedCount:  snap.AccountExpectedCount,
				AccountCompletedCount: snap.AccountCompletedCount,
				AccountStatsQuality:   snap.AccountStatsQuality,
				AccountPurchaseCost:   snap.AccountPurchaseCost,
				ReplacementDeduction:  snap.ReplacementDeduction,
				RevenueDiscount:       snap.RevenueDiscount,
				RevenueDiscountRate:   snap.RevenueDiscountRate,
			}
			// 历史行直接取快照已存的单独客户明细；明细损坏时不显示拆分，营收折扣合计照常显示。
			if detail, detailErr := parseRevenueDiscountDetail(snap.RevenueDiscountDetail); detailErr == nil {
				item.RevenueDiscountDetail = detail
			}
			if snap.TodayPurchase != nil {
				item.ConfirmedCost = snap.TodayPurchase
			}
			if snap.TodayProfit != nil && snap.TodayPurchase != nil {
				ceiling := *snap.TodayProfit - *snap.TodayPurchase
				item.NetProfitCeiling = &ceiling
				if *snap.TodayProfit > 0 {
					margin := ceiling / *snap.TodayProfit * 100
					item.MarginCeiling = &margin
				}
			}
			item.OperatingCost = snap.OperatingCost
			item.AdjustedNetProfit = snap.AdjustedNetProfit
			if snap.AdditionalCost != nil {
				summary := summarizeAdditionalCostRecords(snap.AdditionalCostRecords)
				summary.Available = true
				summary.Total = snap.AdditionalCost
				summary.RechargeFee = snap.RechargeFee
				summary.FeeRate = snap.RechargeFeeRate
				if snap.PromotionCost != nil {
					summary.Promotion = *snap.PromotionCost
				}
				if snap.FixedCost != nil {
					summary.Fixed = *snap.FixedCost
				}
				if snap.AdjustmentCost != nil {
					summary.Adjustment = *snap.AdjustmentCost
				}
				summary.Records = snap.AdditionalCostRecords
				applySnapshotRevenueDiscount(&summary, snap)
				if summary.RevenueDiscount != nil {
					summary.RevenueDiscountDetail = item.RevenueDiscountDetail
				}
				item.AdditionalCosts = &summary
			}
			if dateStr == currentDate {
				currentSites = s.upstreams.List(ctx, userID)
				_, quality := summarizeCachedUpstreamCostsWithHistoryAt(currentSites, dateStr, s.maxStaleness(), nil, now)
				item.ConfirmedCost = nil
				item.NetProfitCeiling = nil
				item.MarginCeiling = nil
				item.OperatingCost = nil
				item.AdjustedNetProfit = nil
				if quality.CollectedSites > 0 || quality.ExpectedSites == 0 {
					item.ConfirmedCost = ptrF64(quality.ConfirmedCost)
					if item.TodayProfit != nil {
						value := *item.TodayProfit - quality.ConfirmedCost
						item.NetProfitCeiling = &value
						if *item.TodayProfit > 0 {
							margin := value / *item.TodayProfit * 100
							item.MarginCeiling = &margin
						}
					}
				}
				item.CostQualityMode = quality.Mode
				item.CostExpectedCount = intPtr(quality.ExpectedSites)
				item.CostCollectedCount = intPtr(quality.CollectedSites)
				item.CostFreshCount = intPtr(quality.FreshSites)
				item.CostRetainedCount = intPtr(quality.RetainedSites)
				item.CostMissingCount = intPtr(quality.MissingSites)
				id := s.certifiedAccountSnapshotRunID(ctx, userID, adminAccountID, dateStr, snap.AccountSnapshotRunID)
				if id == "" {
					item.AccountSnapshotRunID = ""
					item.AccountStatsQuality = KeyCostQualityMissing
					item.AccountExpectedCount = nil
					item.AccountCompletedCount = nil
					item.ReplacementDeduction = nil
				}
				item.AdditionalCosts = s.additionalCostSummary(ctx, userID, adminAccountID, dateStr, item.TodayProfit, storedRevenueDiscountSource(snap))
				item.RevenueDiscount, item.RevenueDiscountRate, _ = revenueDiscountSummary(item.AdditionalCosts)
				item.RevenueDiscountDetail = nil
				if item.AdditionalCosts != nil {
					item.RevenueDiscountDetail = item.AdditionalCosts.RevenueDiscountDetail
				}
				if revenueDiscountReadFailed(item.AdditionalCosts) {
					// 折扣未知时当天实收营收未知，不按主站消费原值显示。
					item.TodayProfit = nil
				}
				if s.accountCosts != nil {
					components, err := s.accountCosts.AccountCostComponentsForSnapshotRun(ctx, userID, adminAccountID, dateStr, id, currentDate)
					item.OperatingCost, item.AdjustedNetProfit, _ = projectOperatingCost(item.ConfirmedCost, item.TodayProfit, item.AdditionalCosts, components, err)
				}
			}

			if snap.FinalizedAt != nil {
				ts := snap.FinalizedAt.Format(time.RFC3339)
				item.FinalizedAt = &ts
			}
			if expand && dateStr == currentDate {
				item.SiteCosts = []SiteCostDetail{}
				for _, site := range currentSites {
					if !site.IsEnabled() || site.RechargeRate <= 0 {
						continue
					}
					detail := SiteCostDetail{SiteID: site.ID, SiteName: site.Name, Platform: string(site.Platform), RechargeRate: site.RechargeRate, Status: "missing", Source: SnapshotSourceLiveCache}
					_, siteQuality := summarizeCachedUpstreamCostsWithHistoryAt([]upstream.Response{site}, currentDate, s.maxStaleness(), nil, now)
					if siteQuality.CollectedSites > 0 {
						detail.RawCost = site.Metrics.TodayConsume.Value
						value := *detail.RawCost * site.RechargeRate
						detail.AdjustedCost = &value
						detail.Status = "ok"
						if site.Metrics.TodayConsumeAt != nil {
							detail.ObservedAt = site.Metrics.TodayConsumeAt.Format(time.RFC3339)
						}
						if siteQuality.RetainedSites > 0 {
							detail.LastAttemptStatus = "failed"
							detail.LastAttemptError = site.Metrics.TodayConsumeErrorDetail
							if detail.LastAttemptError == "" {
								detail.LastAttemptError = "本站同步或费用读取失败，具体原因尚未确认；可同步这个站点重试，不会修改主站。"
							}
							if site.Metrics.TodayConsumeFailedAt != nil {
								detail.LastAttemptAt = site.Metrics.TodayConsumeFailedAt.Format(time.RFC3339)
							}
						}
					} else {
						detail.ErrorReason = site.Metrics.TodayConsumeErrorDetail
						if len(siteQuality.Failures) > 0 {
							switch siteQuality.Failures[0].Reason {
							case "stale":
								detail.ErrorReason = "最近的费用记录已经过期，请同步这个站点重新读取；不会修改主站。"
							case "date_mismatch":
								detail.ErrorReason = "这份费用不属于新加坡今天，请同步这个站点重新读取；不会修改主站。"
							case "fetch_error":
								if detail.ErrorReason == "" {
									detail.ErrorReason = "今日费用暂无法读取，具体原因尚未确认，请同步这个站点重试；不会修改主站。"
								}
							default:
								detail.ErrorReason = siteQuality.Failures[0].Reason
							}
						}
					}
					item.SiteCosts = append(item.SiteCosts, detail)
				}
			}

			if expand && dateStr != currentDate {
				siteCosts, scErr := s.metricsRepo.ListSiteCosts(ctx, userID, adminAccountID, dateStr)
				if scErr != nil {
					log.Printf("dashboard daily-stats: list site costs failed date=%s err=%v", dateStr, scErr)
					item.SiteCostsLoadError = true
				} else {
					item.SiteCosts = make([]SiteCostDetail, 0, len(siteCosts))
					for _, sc := range siteCosts {
						item.SiteCosts = append(item.SiteCosts, SiteCostDetail{
							SiteID:            sc.SiteID,
							SiteName:          sc.SiteName,
							Platform:          sc.Platform,
							RawCost:           sc.RawCost,
							RechargeRate:      sc.RechargeRate,
							AdjustedCost:      sc.AdjustedCost,
							Status:            sc.Status,
							Source:            sc.Source,
							ErrorReason:       sc.ErrorReason,
							LastAttemptStatus: sc.LastAttemptStatus,
							LastAttemptError:  sc.LastAttemptError,
							LastAttemptRunID:  sc.LastAttemptRunID,
						})
						if sc.ObservedAt != nil {
							item.SiteCosts[len(item.SiteCosts)-1].ObservedAt = sc.ObservedAt.Format(time.RFC3339)
						}
						if sc.LastAttemptAt != nil {
							item.SiteCosts[len(item.SiteCosts)-1].LastAttemptAt = sc.LastAttemptAt.Format(time.RFC3339)
						}
					}
				}
			}
			items = append(items, item)
		} else {
			items = append(items, DailyStatItem{
				Date:             dateStr,
				SettlementStatus: SettlementStatusMissing,
			})
		}
	}

	// 分页。
	start := (page - 1) * pageSize
	if start >= len(items) {
		return []DailyStatItem{}, nil
	}
	end := start + pageSize
	if end > len(items) {
		end = len(items)
	}
	return items[start:end], nil
}

// BackfillRequest 是 POST /api/dashboard/backfill 的请求体。
type BackfillRequest struct {
	From   string `json:"from"`
	To     string `json:"to"`
	DryRun bool   `json:"dryRun"`
	Force  bool   `json:"force"`
}

// BackfillDayResult 是回填操作单天的结果。
type BackfillDayResult struct {
	Date      string   `json:"date"`
	Status    string   `json:"status"` // "updated"/"skipped"/"failed"
	Reason    string   `json:"reason,omitempty"`
	OldProfit *float64 `json:"oldProfit,omitempty"`
	NewProfit *float64 `json:"newProfit,omitempty"`
	OldCost   *float64 `json:"oldCost,omitempty"`
	NewCost   *float64 `json:"newCost,omitempty"`
}

// BackfillResponse 是 POST /api/dashboard/backfill 的响应体。
type BackfillResponse struct {
	DryRun  bool                `json:"dryRun"`
	Results []BackfillDayResult `json:"results"`
}

// ErrorBackfillPastOnly：回填只接受昨天及以前的日期。
const ErrorBackfillPastOnly = "dashboard.errors.backfillPastOnly"

// Backfill 受控回填指定日期范围的历史数据（仅管理员可调用）。
// dryRun=true 时只返回预览，不写库；force=true 时允许覆盖 final 行并写审计日志。
func (s *MetricsService) Backfill(ctx context.Context, userID string, req BackfillRequest) (BackfillResponse, error) {
	adminAccountID, err := s.requireCurrentAdminAccount(ctx, userID)
	if err != nil {
		return BackfillResponse{}, err
	}

	// 显式校验 admin 角色，不仅仅检查 session 是否存在。
	record, err := s.store.Get(ctx, userID, adminAccountID)
	if err != nil || record == nil || !record.Session.IsAuthenticated() {
		return BackfillResponse{}, requestError(ErrorAdminOnly)
	}
	session, err := s.freshAdminSession(ctx, userID, adminAccountID, record)
	if err != nil {
		return BackfillResponse{}, requestError(ErrorAdminOnly)
	}
	if err := s.platform.VerifyAdmin(session); err != nil {
		return BackfillResponse{}, requestError(ErrorAdminOnly)
	}

	loc := businesstime.Location()
	fromTime, err := time.ParseInLocation("2006-01-02", req.From, loc)
	if err != nil {
		return BackfillResponse{}, requestError("dashboard.errors.invalidDate")
	}
	toTime, err := time.ParseInLocation("2006-01-02", req.To, loc)
	if err != nil {
		return BackfillResponse{}, requestError("dashboard.errors.invalidDate")
	}
	if fromTime.After(toTime) {
		return BackfillResponse{}, requestError("dashboard.errors.fromAfterTo")
	}
	totalDays := int(toTime.Sub(fromTime).Hours()/24) + 1
	if totalDays > 90 {
		return BackfillResponse{}, requestError("dashboard.errors.rangeTooLarge")
	}
	// 今天和以后尚未结束：回填成最终结果后实时刷新不再更新它，营收折扣率也可能在零点边界改变。
	if toTime.Format("2006-01-02") >= businesstime.DateAt(s.currentTime()) {
		return BackfillResponse{}, requestError(ErrorBackfillPastOnly)
	}

	results := make([]BackfillDayResult, 0)

	for d := fromTime; !d.After(toTime); d = d.AddDate(0, 0, 1) {
		dateStr := d.Format("2006-01-02")
		result := BackfillDayResult{Date: dateStr}

		// 检查现有快照。
		existing, _ := s.metricsRepo.ListDailyStats(ctx, userID, adminAccountID, dateStr, dateStr)
		var existingSnap *DailySnapshot
		if len(existing) > 0 {
			snap := existing[0]
			existingSnap = &snap
		}

		// 处理保护规则：force=false 时跳过已 final 且非 backfill 的行。
		if !req.Force && existingSnap != nil &&
			existingSnap.SettlementStatus == SettlementStatusFinal &&
			(s.accountStats == nil || existingSnap.AccountStatsQuality == KeyCostQualityComplete) &&
			existingSnap.SnapshotSource != SnapshotSourceBackfill {
			result.Status = "skipped"
			result.Reason = "final_row_protected"
			if existingSnap.TodayProfit != nil {
				result.OldProfit = existingSnap.TodayProfit
			}
			if existingSnap.TodayPurchase != nil {
				result.OldCost = existingSnap.TodayPurchase
			}
			results = append(results, result)
			continue
		}

		accountOnlyRetry := !req.Force && existingSnap != nil && existingSnap.SettlementStatus == SettlementStatusFinal &&
			s.accountStats != nil && existingSnap.AccountStatsQuality != KeyCostQualityComplete
		if accountOnlyRetry && req.DryRun {
			result.Status = "pending"
			result.Reason = "account_substate_only"
		} else if accountOnlyRetry {
			ref := ActiveSessionRef{UserID: userID, AdminAccountID: adminAccountID}
			if err := s.retryAutomaticAccountSubstate(ctx, ref, *existingSnap); err != nil {
				result.Status = "failed"
				result.Reason = err.Error()
				results = append(results, result)
				continue
			}
		} else if req.DryRun {
			// dryRun：查询上游数据以计算预览值，不写库。
			// 错误必须传播：查询失败不能返回伪造的零值预览。
			rec, recErr := s.store.Get(ctx, userID, adminAccountID)
			if recErr != nil || rec == nil || !rec.Session.IsAuthenticated() {
				result.Status = "failed"
				result.Reason = "no_admin_session"
			} else if sess, sessErr := s.freshAdminSession(ctx, userID, adminAccountID, rec); sessErr != nil {
				result.Status = "failed"
				result.Reason = "session_error: " + sessErr.Error()
			} else {
				newRevenue, revErr := s.platform.FetchAdminUsageStats(sess, dateStr, dateStr)
				siteCostResults, costErr := s.upstreams.FetchSiteCostsForDate(ctx, userID, adminAccountID, dateStr)
				if revErr != nil {
					result.Status = "failed"
					result.Reason = "revenue_query_failed: " + revErr.Error()
				} else if costErr != nil {
					result.Status = "failed"
					result.Reason = "cost_query_failed: " + costErr.Error()
				} else {
					var newCost float64
					for _, r := range siteCostResults {
						if r.Err == nil {
							newCost += r.RawCost * r.RechargeRate
						}
					}
					result.NewProfit = ptrF64(newRevenue)
					result.NewCost = ptrF64(newCost)
				}
			}
		} else {
			// 写审计日志（force=true 覆盖 final 行时）。
			if req.Force && existingSnap != nil && existingSnap.SettlementStatus == SettlementStatusFinal {
				log.Printf("dashboard backfill force-overwrite: date=%s old_profit=%v old_cost=%v user_id=%s",
					dateStr, existingSnap.TodayProfit, existingSnap.TodayPurchase, userID)
			}
			ref := ActiveSessionRef{UserID: userID, AdminAccountID: adminAccountID}
			if err := s.finalizeBusinessDate(ctx, ref, dateStr, SnapshotSourceBackfill); err != nil {
				result.Status = "failed"
				result.Reason = err.Error()
				results = append(results, result)
				// 限流：支持取消，避免请求取消后仍阻塞。
				select {
				case <-ctx.Done():
					return BackfillResponse{DryRun: req.DryRun, Results: results}, ctx.Err()
				case <-time.After(500 * time.Millisecond):
				}
				continue
			}
		}

		// 读取最新结果（dryRun 时读取预期值）。
		result.Status = "updated"
		if existingSnap != nil {
			result.OldProfit = existingSnap.TodayProfit
			result.OldCost = existingSnap.TodayPurchase
		}
		results = append(results, result)

		// 限流：每次间隔 500ms。
		if !req.DryRun {
			select {
			case <-ctx.Done():
				return BackfillResponse{DryRun: req.DryRun, Results: results}, nil
			case <-time.After(500 * time.Millisecond):
			}
		}
	}

	return BackfillResponse{DryRun: req.DryRun, Results: results}, nil
}
