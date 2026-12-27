import type { DashboardAdminLoginForm, DashboardAdminStatus } from '../types/dashboardAdmin'
import type { DashboardMetricKey } from '../types/dashboard'
import { requestJson } from './adminRequest'
import { timedRead } from './timedRead'

export type { AdminRequestError } from './adminRequest'

/** 查询当前用户的仪表盘 admin 登录状态。 */
export const getDashboardAdminStatus = async (): Promise<DashboardAdminStatus> =>
  requestJson<DashboardAdminStatus>('/dashboard/admin/status')

/** 提交 admin 登录（三种 sub2api 方式之一）。 */
export const loginDashboardAdmin = async (form: DashboardAdminLoginForm): Promise<DashboardAdminStatus> =>
  requestJson<DashboardAdminStatus>('/dashboard/admin/login', {
    method: 'POST',
    body: JSON.stringify(form),
  })

/** 退出当前 admin 账户（仅清除仪表盘 admin 会话）。保留供旧调用方兼容，新代码不再使用。 */
export const logoutDashboardAdmin = async (): Promise<DashboardAdminStatus> =>
  requestJson<DashboardAdminStatus>('/dashboard/admin/logout', {
    method: 'POST',
  })

/** 主动刷新当前 admin session 并重新校验 admin 身份。 */
export const refreshDashboardAdminSession = async (): Promise<DashboardAdminStatus> =>
  requestJson<DashboardAdminStatus>('/dashboard/admin/refresh', {
    method: 'POST',
  })

// ─── 仪表盘指标数据 ────────────────────────────────────────

/** 五项核心指标的实时数据。
 * todayProfit/todayPurchase/netProfit 为 null 表示该指标不可用（非零）。 */
export interface DashboardMetricsResponse {
 accountSnapshotRunId?: string
 accountStatsQuality?: string
 accountExpectedCount?: number
 accountCompletedCount?: number
 accountPurchaseCost?: number | null
 replacementDeduction?: number | null
  date: string
  timezone: string
  todayProfit: number | null
  siteBalance: number
  todayPurchase: number | null
  netProfit: number | null
  confirmedCost?: number | null
  netProfitCeiling?: number | null
  settlementStatus?: 'final' | 'fallback' | 'partial' | 'provisional' | 'unavailable' | string
  upstreamBalance: number
  groupCount: number
  metricErrors?: Partial<Record<DashboardMetricKey, string>>
  costQuality?: CostQuality
  additionalCosts?: AdditionalCostSummary
  operatingCost?: number | null
  adjustedNetProfit?: number | null
  adjustedProfitMargin?: number | null
  adjustedProfitMarginQuality?: 'exact' | 'ceiling' | 'unavailable'
}

export interface AdditionalCostRecord {
  id: string
  type: 'recharge_fee' | 'promotion' | 'fixed' | 'adjustment' | 'account_purchase' | 'account_refund' | string
  name: string
  businessDate: string
  amount: number
  amountCents: number
  originalAmount?: number
  rate?: number
  usageRate?: number
  days?: number
  note?: string
  sourceId?: string
  batchId?: string
  accountAssetId?: string
  estimated: boolean
  createdAt: string
}

export interface AdditionalCostSummary {
  rechargeFee: number | null
  accountPurchase: number
  accountRefund: number
  replacementDeduction?: number | null
  accountQuality?: string
  promotion: number
  fixed: number
  adjustment: number
  total: number | null
  feeRate?: number
  /** 已从营收扣除的营收折扣；为空表示这天没有扣。营收折扣不计入 total。 */
  revenueDiscount?: number | null
  revenueDiscountRate?: number | null
  /** 只有按规则现算（今天）时才有三项明细。 */
  revenueDiscountRule?: RevenueDiscountRate | null
  /** 实收营收 = 主站消费 - 营收折扣。 */
  netRevenue?: number | null
  /** 有单独客户赠送记录时的拆分：整站部分 + 单独客户赠送。 */
  revenueDiscountDetail?: RevenueDiscountDetail | null
  available: boolean
  unavailableReason?: string
  records?: AdditionalCostRecord[]
}

export type AccountStatus = 'unactivated' | 'active' | 'exhausted' | 'dead' | 'closed'
export type AccountEventType = 'status' | 'restore' | 'refund' | 'quota_observation' | 'manual_observation' | 'link_change' | 'stats_mode_change' | 'metadata_correction'

export interface AccountPerformance {
  averageSaleMultiplier?: number | null
  costRecoveryMultiple?: number | null
  breakevenDifferenceCents?: number | null
  finalProfitCents?: number | null
  roi?: number | null
  missingFields?: string[]
}

export interface AccountBatchInput {
  batchName: string
  platform: string
  channel: string
  accountType: string
  purchaseDate: string
  purchaseUrl: string
  defaultUpstreamReferenceUrl: string
  quantity: number
  totalAmountCents: number
  identifiers: string[]
  accounts: Array<{
    identifier: string
    quotaTotalMicros?: number | null
    connectionId?: string
    upstreamReferenceUrl?: string
    linkEffectiveFrom?: string
    manualSameDaySplit?: boolean
  }>
  accountingMode: 'replace_upstream' | 'additive_upstream'
  recognitionMode: 'immediate' | 'daily' | 'quota'
  recognitionStartDate: string
  recognitionDays: number
  statsMode: 'automatic' | 'manual'
  note: string
}

export interface AccountAsset {
  id: string
  batchId: string
  identifier: string
  platform: string
  channel: string
  accountType: string
  purchaseCostCents: number
  quotaTotalMicros?: number | null
  accountingMode: string
  recognitionMode: string
  recognitionStartDate: string
  recognitionDays: number
  statsMode: string
  currentStatus: AccountStatus
  upstreamReferenceUrl?: string
  quotaUsedMicros?: number | null
  statsQuality?: string
  hasActiveLink: boolean
  performance?: AccountPerformance | null
  createdAt: string
  updatedAt: string
}

export interface AccountBatchResult {
  batch: { id: string; batchName: string; purchaseUrl?: string; quantity: number; totalAmountCents: number }
  assets: AccountAsset[]
}

export interface AccountEventInput {
  eventType: AccountEventType
  effectiveDate: string
  status?: AccountStatus
  quotaUsedMicros?: number
  revenueCents?: number
  refundCents?: number
  upstreamCostCents?: number
  statsMode?: 'automatic' | 'manual'
  identifier?: string
  platform?: string
  channel?: string
  accountType?: string
  purchaseUrl?: string
  upstreamReferenceUrl?: string
  note?: string
}

export interface AccountAssetDetail {
  asset: AccountAsset
  batch: AccountBatchResult['batch'] & { purchaseUrl?: string; defaultUpstreamReferenceUrl?: string; note?: string }
  links: Array<{ id: string; connectionId: string; connectionName: string; siteName: string; keyName: string; ownGroupName: string; upstreamReferenceUrl?: string; effectiveFrom: string; effectiveTo?: string | null }>
  events: Array<AccountEventInput & { id: string; createdAt: string }>
  dailyStats: Array<{ businessDate: string; source: string; quality: string; keyCostRunId?: string; rawQuotaUsedMicros?: number | null; revenueCents?: number | null; upstreamCostCents?: number | null; recognizedCostCents: number; replacementDeductionCents?: number | null }>
  performance: AccountPerformance
}

export const createAccountBatch = async (input: AccountBatchInput, idempotencyKey: string): Promise<AccountBatchResult> =>
  requestJson<AccountBatchResult>('/dashboard/account-batches', {
    method: 'POST', body: JSON.stringify(input), headers: { 'Idempotency-Key': idempotencyKey },
  })

export const listAccountAssets = async (filters: Record<string, string | number | undefined> = {}): Promise<{ items: AccountAsset[]; hasMore: boolean }> => {
  const params = new URLSearchParams()
  for (const [key, value] of Object.entries(filters)) if (value !== undefined && value !== '') params.set(key, String(value))
  return requestJson<{ items: AccountAsset[]; hasMore: boolean }>(`/dashboard/account-assets${params.size ? `?${params}` : ''}`)
}

export const getAccountAsset = async (assetId: string): Promise<AccountAssetDetail> =>
  requestJson<AccountAssetDetail>(`/dashboard/account-assets/${encodeURIComponent(assetId)}`)

export const createAccountEvent = async (assetId: string, input: AccountEventInput, idempotencyKey: string) =>
  requestJson(`/dashboard/account-assets/${encodeURIComponent(assetId)}/events`, {
    method: 'POST', body: JSON.stringify(input), headers: { 'Idempotency-Key': idempotencyKey },
  })

export const replaceAccountLink = async (assetId: string, input: {
  connectionId?: string
  upstreamReferenceUrl: string
  effectiveFrom: string
  manualSameDaySplit: boolean
  previousQuotaUsedMicros?: number
  previousRevenueCents?: number
  replacementQuotaUsedMicros?: number
  replacementRevenueCents?: number
  note?: string
}, idempotencyKey: string): Promise<AccountAssetDetail> =>
  requestJson<AccountAssetDetail>(`/dashboard/account-assets/${encodeURIComponent(assetId)}/link`, {
    method: 'PUT', body: JSON.stringify(input), headers: { 'Idempotency-Key': idempotencyKey },
  })

export const listAccountCostLedger = async (filters: Record<string, string | number | undefined> = {}): Promise<{ items: AdditionalCostRecord[]; hasMore: boolean }> => {
  const params = new URLSearchParams()
  for (const [key, value] of Object.entries(filters)) if (value !== undefined && value !== '') params.set(key, String(value))
  return requestJson<{ items: AdditionalCostRecord[]; hasMore: boolean }>(`/dashboard/cost-ledger${params.size ? `?${params}` : ''}`)
}

export const refreshAccountStats = async (date: string): Promise<{
  status?: 'in_progress'
  date: string
  snapshotRunId: string
  expectedSites: number
  completedSites: number
  quality: string
  expectedAccounts: number
  completedAccounts: number
}> =>
  requestJson('/dashboard/account-stats/refresh', {
	method: 'POST', body: JSON.stringify({ date }),
	headers: { 'Idempotency-Key': `account-refresh-${date}-${Date.now()}-${Math.random().toString(36).slice(2)}` },
  })

export interface RechargeFeeRate {
  id: string
  effectiveDate: string
  rate: number
  createdAt: string
}

/** 营收折扣拆分中一位单独客户当天的结果；金额字段为微单位（元 × 1,000,000）或分。 */
export interface RevenueDiscountCustomer {
  mainUserId: string
  email: string
  consumptionMicros: number
  coveredMicros: number
  uncoveredMicros: number
  giftCents: number
  lateProtected: boolean
}

/** 营收折扣拆分：整站折扣 = (主站消费 − 单独客户已记录部分) × 整站折扣率；另加单独客户赠送。 */
export interface RevenueDiscountDetail {
  version: number
  generalRate: number | null
  generalBase: number
  generalDiscount: number
  ledgerCovered: number
  ledgerGift: number
  customers: RevenueDiscountCustomer[]
}

/** 营收折扣率：三项都是占主站消费的比例（小数），totalRate 为合计。 */
export interface RevenueDiscountRate {
  id: string
  effectiveDate: string
  giftRate: number
  newUserRate: number
  referralRate: number
  totalRate: number
  createdAt: string
}

/** 成本质量信息，描述缓存成本的完整性。 */
export interface CostQuality {
  businessDate: string
  mode?: 'exact' | 'retained' | 'fallback' | 'partial' | 'unavailable' | string
  confirmedCost: number   // 已确认站点成本之和（真实下限）
  complete: boolean       // 所有目标站点均成功采集时为 true
  expectedSites: number
  collectedSites: number
  freshSites?: number
  fallbackSites?: number
  retainedSites?: number
  missingSites?: number
  fallbackAt?: string
  failedSites: number
  observedAt?: string
  failures?: SiteCostFault[]
}

/** 单个站点成本采集失败记录。 */
export interface SiteCostFault {
  siteName: string
  reason: 'date_mismatch' | 'stale' | 'fetch_error' | string
 errorDetail?: string
}

/** 历史趋势单日数据点。nullable 字段为 null 表示该天数据未采集，前端显示断点。 */
export interface DashboardTrendPoint {
  date: string
  todayProfit: number | null
  siteBalance: number
  todayPurchase: number | null
  netProfit: number | null
  confirmedCost?: number | null
  netProfitCeiling?: number | null
  settlementStatus?: 'final' | 'fallback' | 'partial' | 'provisional' | 'missing' | 'unavailable' | string
  costExpectedCount?: number | null
  costCollectedCount?: number | null
  costFreshCount?: number | null
  costRetainedCount?: number | null
  costMissingCount?: number | null
  costQualityMode?: string
  upstreamBalance: number
  additionalCost?: number | null
  operatingCost?: number | null
  adjustedNetProfit?: number | null
  revenueDiscount?: number | null
  accountSnapshotRunId?: string
  accountExpectedCount?: number | null
  accountCompletedCount?: number | null
  accountStatsQuality?: string
  accountPurchaseCost?: number | null
  replacementDeduction?: number | null
}

/** 历史趋势响应。 */
export interface DashboardTrendsResponse {
  points: DashboardTrendPoint[]
}

/** 站点用户余额筛选配置。 */
export interface BalanceFilterConfig {
  excludeAdmin: boolean
  excludeBalances: number[]
}

/** 获取当前用户的余额筛选配置。 */
export const getBalanceFilter = async (): Promise<BalanceFilterConfig> =>
  requestJson<BalanceFilterConfig>('/dashboard/balance-filter')

/** 保存余额筛选配置。 */
export const saveBalanceFilter = async (config: BalanceFilterConfig): Promise<BalanceFilterConfig> =>
  requestJson<BalanceFilterConfig>('/dashboard/balance-filter', {
    method: 'PUT',
    body: JSON.stringify(config),
  })

/** 管理员站点分组信息。 */
export interface AdminGroupItem {
  id: string
  name: string
  platform: string
  multiplier: string
}

/** 管理员站点分组列表响应。 */
export interface AdminGroupsResponse {
  count: number
  groups: AdminGroupItem[]
}

/** 获取管理员站点的分组列表。 */
export const getAdminGroups = async (): Promise<AdminGroupsResponse> =>
  requestJson<AdminGroupsResponse>('/dashboard/groups')

/** 获取五项核心指标的实时数据。 */
export const getDashboardMetrics = async (): Promise<DashboardMetricsResponse> =>
  requestJson<DashboardMetricsResponse>('/dashboard/metrics')

/** 获取历史趋势数据，days 支持 7（周）或 30（月）。 */
export const getDashboardTrends = async (days: number): Promise<DashboardTrendsResponse> =>
  requestJson<DashboardTrendsResponse>(`/dashboard/trends?days=${days}`)

export const getRechargeFeeRate = async (date?: string): Promise<RechargeFeeRate> =>
  requestJson<RechargeFeeRate>(`/dashboard/recharge-fee-rate${date ? `?date=${encodeURIComponent(date)}` : ''}`)

export const listRechargeFeeRateHistory = async (): Promise<{ items: RechargeFeeRate[] }> =>
  requestJson<{ items: RechargeFeeRate[] }>('/dashboard/recharge-fee-rates')

export const saveRechargeFeeRate = async (input: { effectiveDate: string; rate: number }): Promise<RechargeFeeRate> =>
  requestJson<RechargeFeeRate>('/dashboard/recharge-fee-rate', { method: 'PUT', body: JSON.stringify(input) })

export const deleteRechargeFeeRate = async (id: string): Promise<void> => {
  await requestJson(`/dashboard/recharge-fee-rates/${encodeURIComponent(id)}`, { method: 'DELETE' })
}

export const listRevenueDiscountRates = async (): Promise<{ items: RevenueDiscountRate[] }> =>
  requestJson<{ items: RevenueDiscountRate[] }>('/dashboard/revenue-discount-rates')

export const saveRevenueDiscountRate = async (input: { effectiveDate: string; giftRate: number; newUserRate: number; referralRate: number }): Promise<RevenueDiscountRate> =>
  requestJson<RevenueDiscountRate>('/dashboard/revenue-discount-rate', { method: 'PUT', body: JSON.stringify(input) })

export const deleteRevenueDiscountRate = async (id: string): Promise<void> => {
  await requestJson(`/dashboard/revenue-discount-rates/${encodeURIComponent(id)}`, { method: 'DELETE' })
}

export type GiftLedgerRecordState = 'unused' | 'using' | 'used_up' | ''

export interface GiftLedgerRecord {
  id: string
  mainUserId: string
  email: string
  rechargeDate: string
  paidAmount: number
  giftAmount: number
  creditAmount: number
  giftShare: number
  note: string
  usedAmount: number | null
  state: GiftLedgerRecordState
}

export interface GiftLedgerCustomer {
  mainUserId: string
  email: string
  creditedTotal: number
  usedTotal: number | null
  remaining: number | null
  todayConsumption: number | null
  todayCovered: number | null
  todayUncovered: number | null
  todayGift: number | null
  mainBalance: number | null
  records: GiftLedgerRecord[]
}

export interface GiftLedgerOverview {
  supported: boolean
  statusAvailable: boolean
  statusError: string
  today: string
  customers: GiftLedgerCustomer[]
}

export interface GiftLedgerCustomerCheck {
  mainUserId: string
  email: string
  balance: number | null
  todayConsumption: number
}

export interface GiftLedgerInput {
  mainUserId: string
  rechargeDate: string
  paidAmount: number
  giftAmount: number
  note: string
}

export const getGiftLedger = async (): Promise<GiftLedgerOverview> =>
  requestJson<GiftLedgerOverview>('/dashboard/gift-ledger')

export const checkGiftLedgerCustomer = async (mainUserId: string): Promise<GiftLedgerCustomerCheck> =>
  requestJson<GiftLedgerCustomerCheck>(`/dashboard/gift-ledger/customer?mainUserId=${encodeURIComponent(mainUserId)}`)

export const createGiftLedgerRecord = async (input: GiftLedgerInput): Promise<GiftLedgerRecord> =>
  requestJson<GiftLedgerRecord>('/dashboard/gift-ledger/records', { method: 'POST', body: JSON.stringify(input) })

export const updateGiftLedgerRecord = async (id: string, input: GiftLedgerInput): Promise<GiftLedgerRecord> =>
  requestJson<GiftLedgerRecord>(`/dashboard/gift-ledger/records/${encodeURIComponent(id)}`, { method: 'PUT', body: JSON.stringify(input) })

export const deleteGiftLedgerRecord = async (id: string): Promise<void> => {
  await requestJson(`/dashboard/gift-ledger/records/${encodeURIComponent(id)}`, { method: 'DELETE' })
}

export const listAdditionalCosts = async (from: string, to: string = from): Promise<{ items: AdditionalCostRecord[] }> =>
  requestJson<{ items: AdditionalCostRecord[] }>(`/dashboard/additional-costs?from=${encodeURIComponent(from)}&to=${encodeURIComponent(to)}`)

export const createAdditionalCost = async (input: {
  type: 'promotion' | 'fixed' | 'adjustment'
  name: string
  businessDate: string
  amount: number
  usageRate?: number
  days?: number
  note?: string
}): Promise<{ items: AdditionalCostRecord[] }> =>
  requestJson<{ items: AdditionalCostRecord[] }>('/dashboard/additional-costs', { method: 'POST', body: JSON.stringify(input) })

export const getAdditionalCost = async (sourceId: string): Promise<{ items: AdditionalCostRecord[] }> =>
  requestJson<{ items: AdditionalCostRecord[] }>(`/dashboard/additional-costs/${encodeURIComponent(sourceId)}`)

export const deleteAdditionalCost = async (sourceId: string): Promise<void> => {
  await requestJson(`/dashboard/additional-costs/${encodeURIComponent(sourceId)}`, { method: 'DELETE' })
}

export const updateAdditionalCost = async (sourceId: string, input: {
  type: 'promotion' | 'fixed' | 'adjustment'
  name: string
  businessDate: string
  amount: number
  usageRate?: number
  days?: number
  note?: string
}): Promise<{ items: AdditionalCostRecord[] }> =>
  requestJson<{ items: AdditionalCostRecord[] }>(`/dashboard/additional-costs/${encodeURIComponent(sourceId)}`, { method: 'PUT', body: JSON.stringify(input) })

/** 单个主站分组的今日营收。todayAmount 保留为兼容字段。 */
export interface GroupUsageTodayItem {
  groupName: string
  todayAmount: number
  todayRevenue: number
  groupId?: string
}

/** 主站返回的分组今日营收明细。 */
export interface GroupUsageTodayResponse {
  date: string
  total: number
  totalRevenue: number
  groups: GroupUsageTodayItem[]
  fallback?: boolean
  fallbackAt?: string | null
}

/** 分组利润里，某个分组下分到成本的主站账号。 */
export interface GroupProfitAccount {
  accountId: string
  accountName: string
  revenue: number
  cost: number
  estimated?: boolean
}

/** 分组利润表的一行，成本为已分到该组的上游费用。 */
export interface GroupProfitItem {
  groupId: string
  groupName: string
  revenue: number
  cost: number
  profit: number
  accounts: GroupProfitAccount[]
  /** 分组营收减去上面各账号的营收，可能为负。 */
  otherRevenue: number
}

/** 与首页实时数据的核对。checkable 为 false 时只有 reason，4 项和合计都不返回。 */
export interface GroupProfitReconciliation {
  checkable: boolean
  reason?: string
  liveObservedAt?: string | null
  costMode?: string
  discount?: number | null
  otherCost?: number | null
  rechargeFee?: number | null
  ungroupedRevenue?: number | null
  unassignedCost?: number | null
  total?: number | null
  netProfit?: number | null
  matched?: boolean | null
}

export type GroupProfitIssueKind =
  | 'unlinked_key_cost'
  | 'duplicate_connection'
  | 'duplicate_connection_same_group'
  | 'cost_without_usage'
  | 'share_estimated'
  | 'group_cost_pending'
  | 'site_unsplittable'
  | 'site_cost_missing'
  | 'merged_key_unsplittable'
  | 'multi_key_pool'

/** 页面认识的全部提醒类型；响应里出现这之外的类型时，不显示翻译键，整次按“无法识别”处理。 */
export const GROUP_PROFIT_ISSUE_KINDS: readonly GroupProfitIssueKind[] = [
  'unlinked_key_cost', 'duplicate_connection', 'duplicate_connection_same_group', 'cost_without_usage', 'share_estimated',
  'site_unsplittable', 'site_cost_missing', 'merged_key_unsplittable', 'multi_key_pool', 'group_cost_pending',
]

/** 需要用户处理或知晓的登记问题；页面按 kind 显示对应的白话文字。 */
export interface GroupProfitIssue {
  kind: GroupProfitIssueKind
  siteName?: string
  keyName?: string
  accountName?: string
  sites?: string[]
  keys?: string[]
  accounts?: string[]
  requestEvidence?: 'no_requests' | 'has_requests'
  upstreamGroups?: string[]
  amount?: number
  count?: number
  basis?: string
  reason?: string
}

export interface GroupProfitTodayResponse {
  workspaceAdminAccountId: string
  date: string
  groups: GroupProfitItem[]
  /** 各分组营收合计（A）与已分到分组的成本合计（C）。 */
  attributedRevenue: number
  attributedCost: number
  reconciliation: GroupProfitReconciliation
  issues: GroupProfitIssue[]
  collectedAt: string
}

/** 获取主站所有分组的今日营收。首页运营区和弹窗按需调用。 */
export const getGroupUsageToday = async (): Promise<GroupUsageTodayResponse> => {
  const controller = new AbortController()
  const timeout = globalThis.setTimeout(() => controller.abort(), 15_000)
  try {
    return await requestJson<GroupUsageTodayResponse>('/dashboard/group-usage-today', { signal: controller.signal })
  } finally {
    globalThis.clearTimeout(timeout)
  }
}

/**
 * 读取今天各分组的利润（营收、分摊成本、核对和登记提醒）。与分组营收独立加载。
 * 失败时抛出 ReadFailure：cancelled（被取消，不显示）、timeout、network、server；登录过期原样抛出。
 */
export const getGroupProfitToday = (signal?: AbortSignal): Promise<GroupProfitTodayResponse> =>
  timedRead(async (requestSignal) => {
    const response = await requestJson<GroupProfitTodayResponse>('/dashboard/group-profit-today', { signal: requestSignal })
    // 空正文或缺字段的 200 响应不能当成成功：否则页面会静默保留旧数据，或把缺失的金额显示成 0。
    if (!isGroupProfitResponse(response)) throw new Error('invalid group profit response')
    for (const issue of response.issues) {
      if (issue.kind !== 'cost_without_usage' || (issue.requestEvidence !== 'no_requests' && issue.requestEvidence !== 'has_requests')) {
        delete issue.requestEvidence
      }
    }
    return response
  }, signal)

const isFiniteNumber = (value: unknown): value is number => typeof value === 'number' && Number.isFinite(value)
const isGroupProfitResponse = (value: unknown): value is GroupProfitTodayResponse => {
  if (!value || typeof value !== 'object') return false
  const response = value as Partial<GroupProfitTodayResponse>
  if (typeof response.workspaceAdminAccountId !== 'string' || !response.workspaceAdminAccountId) return false
  if (typeof response.date !== 'string' || !response.date) return false
  if (typeof response.collectedAt !== 'string' || !isFiniteNumber(response.attributedRevenue) || !isFiniteNumber(response.attributedCost)) return false
  if (!Array.isArray(response.groups) || !Array.isArray(response.issues)) return false
  // 提醒的每一项都必须是带 kind 的对象；可选的列表字段若出现必须是字符串数组，页面排序和拼接文字时才不会出错。
  const isStringList = (value: unknown) => value === undefined || (Array.isArray(value) && value.every((item) => typeof item === 'string'))
  const issuesValid = response.issues.every((issue) => (
    !!issue && typeof issue === 'object' && (GROUP_PROFIT_ISSUE_KINDS as readonly string[]).includes(issue.kind)
    && [issue.sites, issue.keys, issue.accounts, issue.upstreamGroups].every(isStringList)
    && [issue.siteName, issue.keyName, issue.accountName, issue.basis, issue.reason].every((text) => text === undefined || typeof text === 'string')
    && [issue.amount, issue.count].every((number) => number === undefined || isFiniteNumber(number))
  ))
  if (!issuesValid) return false
  const reconciliation = response.reconciliation
  if (!reconciliation || typeof reconciliation !== 'object' || typeof reconciliation.checkable !== 'boolean') return false
  if (reconciliation.rechargeFee != null && !isFiniteNumber(reconciliation.rechargeFee)) return false
  // 可核对时 4 项、合计、首页净利润和是否一致都必须齐全；缺任何一项都不能显示成 0 或“一致”。
  if (reconciliation.checkable) {
    const complete = [reconciliation.discount, reconciliation.otherCost, reconciliation.ungroupedRevenue, reconciliation.unassignedCost, reconciliation.total, reconciliation.netProfit].every(isFiniteNumber)
    if (!complete || typeof reconciliation.matched !== 'boolean') return false
    if (typeof reconciliation.liveObservedAt !== 'string') return false
  }
  return response.groups.every((group) => (
    !!group && typeof group.groupId === 'string' && typeof group.groupName === 'string' && isFiniteNumber(group.revenue) && isFiniteNumber(group.cost) && isFiniteNumber(group.profit)
    && Array.isArray(group.accounts) && isFiniteNumber(group.otherRevenue)
    && group.accounts.every((account) => !!account && typeof account.accountId === 'string' && typeof account.accountName === 'string'
      && isFiniteNumber(account.revenue) && isFiniteNumber(account.cost)
      && (account.estimated === undefined || typeof account.estimated === 'boolean'))
  ))
}

/** 单个 key 的今日消费明细（「今日成本」下钻）。TodayAmount 已乘以站点 rechargeRate，RawAmount 为上游平台原始金额。 */
export interface UpstreamKeyUsageTodayItem {
  siteId: string
  siteName: string
  platform: string
  keyId: string
  keyName: string
  groupName: string
  todayAmount: number
  rawAmount: number
  rechargeRate: number
  keyIds?: string[]
  merged?: boolean
}

export interface UpstreamKeyUsageSnapshotSite {
  siteId: string
  siteName: string
  status: 'ok' | 'retained' | 'missing'
  collectedAt: string | null
  coverageEnd?: string | null
  errorKey?: string | null
}

/** 「今日成本」下钻响应：当前工作区所有上游站点中，今天有消费的 key 列表。 */
export interface UpstreamKeyUsageTodayResponse {
  workspaceAdminAccountId?: string
  date: string
  total: number
  keys: UpstreamKeyUsageTodayItem[]
  failedSites?: number
  totalSites?: number
  sites?: UpstreamKeyUsageSnapshotSite[]
  autoRefreshEnabled?: boolean
}

/** 获取当前工作区所有上游站点中，今天有消费的 key 明细。仅在弹窗打开时按需调用。 */
export const getUpstreamKeyUsageToday = async (options: { includeZero?: boolean; signal?: AbortSignal } = {}): Promise<UpstreamKeyUsageTodayResponse> =>
  requestJson<UpstreamKeyUsageTodayResponse>(`/dashboard/upstream-key-usage-today${options.includeZero ? '?includeZero=1' : ''}`, { signal: options.signal })

export interface UpstreamKeyRecordedTotal {
  siteId: string
  keyId: string
  totalAmount: number
  days: number
  firstDate: string
  lastDate: string
  siteMergedDays: number
}
export interface UpstreamKeyRecordedTotalsResponse {
  workspaceAdminAccountId: string
  items: UpstreamKeyRecordedTotal[]
}

/** Only reads the saved daily Key costs for the current workspace. */
export const getUpstreamKeyRecordedTotals = async (options: { signal?: AbortSignal } = {}): Promise<UpstreamKeyRecordedTotalsResponse> =>
  requestJson<UpstreamKeyRecordedTotalsResponse>('/dashboard/upstream-key-recorded-totals', { signal: options.signal })

/** 单个上游站点的余额明细（「上游总余额」下钻）。balance/rawBalance 为 null 表示该站点余额未知。 */
export interface UpstreamBalanceBreakdownItem {
  siteId: string
  siteName: string
  platform: string
  balance: number | null
  rawBalance: number | null
  rechargeRate: number
  lastSyncedAt: number | null
  status: string
}

/** 「上游总余额」下钻响应：当前工作区所有上游站点的缓存余额列表。 */
export interface UpstreamBalanceBreakdownResponse {
  total: number
  sites: UpstreamBalanceBreakdownItem[]
}

/** 获取当前工作区所有上游站点的缓存余额明细（不触发外部平台请求）。仅在弹窗打开时按需调用。 */
export const getUpstreamBalanceBreakdown = async (): Promise<UpstreamBalanceBreakdownResponse> =>
  requestJson<UpstreamBalanceBreakdownResponse>('/dashboard/upstream-balance-breakdown')

// ─── 每日明细 API ────────────────────────────────────────

/** 单个站点成本明细（expand=true 时返回）。 */
export interface SiteCostDetail {
  siteId: string
  siteName: string
  platform: string
  rawCost?: number | null
  rechargeRate: number
  adjustedCost?: number | null
  status: string
  source: string
  errorReason?: string
  observedAt?: string
  lastAttemptStatus?: string
  lastAttemptError?: string
  lastAttemptAt?: string
  lastAttemptRunId?: string
}

/** 单日结算数据。settlementStatus 为 "missing" 表示该日期无记录。 */
export interface DailyStatItem {
  date: string
  settlementStatus: 'missing' | 'provisional' | 'fallback' | 'partial_high' | 'partial' | 'final'
  snapshotSource?: string
  todayProfit?: number | null
  confirmedCost?: number | null
  netProfitCeiling?: number | null
  marginCeiling?: number | null
  costExpectedCount?: number | null
  costCollectedCount?: number | null
  costFreshCount?: number | null
  costRetainedCount?: number | null
  costMissingCount?: number | null
  costQualityMode?: string
  finalizedAt?: string | null
  siteCosts?: SiteCostDetail[]
  siteCostsLoadError?: boolean  // expand=true 但站点明细查询失败时为 true
  additionalCosts?: AdditionalCostSummary
  /** 快照已存的营收折扣（今天取实时汇总）；费用不可用时也有值，与趋势同一口径。 */
  revenueDiscount?: number | null
  revenueDiscountRate?: number | null
  revenueDiscountDetail?: RevenueDiscountDetail | null
  operatingCost?: number | null
  adjustedNetProfit?: number | null
  accountSnapshotRunId?: string
  accountExpectedCount?: number | null
  accountCompletedCount?: number | null
  accountStatsQuality?: string
  accountPurchaseCost?: number | null
  replacementDeduction?: number | null
}

/** 每日明细响应。 */
export interface DailyStatsResponse {
  items: DailyStatItem[]
}

/** 获取指定日期范围内每天的结算状态。缺失日期返回 missing 占位。 */
export const getDailyStats = async (
  from: string,
  to: string,
  options?: { page?: number; pageSize?: number; expand?: boolean },
): Promise<DailyStatsResponse> => {
  const params = new URLSearchParams({ from, to })
  if (options?.page) params.set('page', String(options.page))
  if (options?.pageSize) params.set('pageSize', String(options.pageSize))
  if (options?.expand) params.set('expand', 'true')
  return requestJson<DailyStatsResponse>(`/dashboard/daily-stats?${params.toString()}`)
}

// ─── 受控回填 API ────────────────────────────────────────

/** 回填请求。dryRun 默认 true（安全优先）。 */
export interface BackfillRequest {
  from: string
  to: string
  dryRun?: boolean
  force?: boolean
}

/** 单天回填结果。 */
export interface BackfillDayResult {
  date: string
  status: 'updated' | 'skipped' | 'failed'
  reason?: string
  oldProfit?: number | null
  newProfit?: number | null
  oldCost?: number | null
  newCost?: number | null
}

/** 回填响应。 */
export interface BackfillResponse {
  dryRun: boolean
  results: BackfillDayResult[]
}

/** 执行受控回填。dryRun=true（默认）时只返回预览，不写库。 */
export const postBackfill = async (req: BackfillRequest): Promise<BackfillResponse> =>
  requestJson<BackfillResponse>('/dashboard/backfill', {
    method: 'POST',
    body: JSON.stringify({ dryRun: true, force: false, ...req }),
  })
