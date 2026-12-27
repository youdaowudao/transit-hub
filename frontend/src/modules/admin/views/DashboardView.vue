<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch, type Component } from 'vue'
import { useMediaQuery } from '@vueuse/core'
import { useRouter } from 'vue-router'
import type { EChartsCoreOption } from 'echarts/core'
import {
  Activity,
  AlertTriangle,
  ArrowRight,
  CircleCheckBig,
  Clock3,
  Gauge,
  Landmark,
  Layers3,
  Loader2,
  Lock,
  PiggyBank,
  RefreshCw,
  ShieldCheck,
  ShoppingCart,
  TrendingUp,
  Wallet,
} from 'lucide-vue-next'
import AdminLoginModal from '../components/dashboard/AdminLoginModal.vue'
import BalanceFilterModal from '../components/dashboard/BalanceFilterModal.vue'
import DashboardEChart from '../components/dashboard/DashboardEChart.vue'
import GroupProfitBreakdown from '../components/dashboard/GroupProfitBreakdown.vue'
import GroupProfitIssues from '../components/dashboard/GroupProfitIssues.vue'
import GroupUsageTodayModal from '../components/dashboard/GroupUsageTodayModal.vue'
import StatCard from '../components/dashboard/StatCard.vue'
import UpstreamBalanceBreakdownModal from '../components/dashboard/UpstreamBalanceBreakdownModal.vue'
import UpstreamKeyUsageTodayModal from '../components/dashboard/UpstreamKeyUsageTodayModal.vue'
import DailyStatsPanel from '../components/dashboard/DailyStatsPanel.vue'
import MarginChange from '../components/dashboard/MarginChange.vue'
import OperatingInsights from '../components/dashboard/OperatingInsights.vue'
import AccountCostWorkspace from '../components/dashboard/AccountCostWorkspace.vue'
import {
  getDashboardMetrics,
  getDashboardTrends,
  getGroupProfitToday,
  getGroupUsageToday,
  getUpstreamBalanceBreakdown,
  type GroupUsageTodayResponse,
  type GroupProfitTodayResponse,
  type UpstreamBalanceBreakdownResponse,
} from '../api/dashboardAdmin'
import { getConnectionHealthStoredSummary } from '../api/connectionHealth'
import { GENERIC_SERVER_REASON, ReadFailure, WORKSPACE_MISMATCH_REASON } from '../api/timedRead'
import { authUnauthorizedErrorKey } from '@/modules/auth/api/auth'
import { useDashboardAdmin } from '../composables/useDashboardAdmin'
import { useDashboardChartTheme } from '../composables/useDashboardChartTheme'
import {
  getDashboardDataSnapshot,
  saveDashboardDataSnapshot,
  updateDashboardOperationalSnapshot,
  type DashboardDataSnapshot,
} from '../composables/useDashboardDataCache'
import { useDashboardMetrics } from '../composables/useDashboardMetrics'
import { costFailureText } from '../utils/upstream'
import { buildGroupProfitView, type GroupProfitBar } from '../utils/groupProfitBreakdown'
import { useAdminAccounts } from '../composables/useAdminAccounts'
import type { ConnectionHealthStoredSummary } from '../types/connectionHealth'
import type { DashboardColorToken, DashboardMetricData, DashboardMetricKey, DashboardPeriod } from '../types/dashboard'
import type { DashboardAdminPlatform, Sub2apiAuthMethod } from '../types/dashboardAdmin'
import {
  buildProfitMarginSeries,
  calculateProfitMargin,
  computeDelta,
  computeDashboardMetricDelta,
  formatAmount,
  netRevenueOf,
  formatDateTime,
} from '../utils/dashboard'

import { t, te, locale } from '@/locales'
const router = useRouter()
const { metrics, liveData, applyRawData } = useDashboardMetrics()
const { theme: chartTheme } = useDashboardChartTheme()
const isNarrowScreen = useMediaQuery('(max-width: 639px)')
const { currentAccount } = useAdminAccounts()
const workspaceID = computed(() => currentAccount.value?.id ?? '')

const {
  status: adminStatus,
  isModalOpen: adminModalOpen,
  isSubmitting: adminSubmitting,
  isRefreshingCredentials: adminRefreshingCredentials,
  errorKey: adminErrorKey,
  checkStatus: checkAdminStatus,
  submitLogin: submitAdminLogin,
  updateAdminCredentials,
  openModal: openAdminModal,
  closeModal: closeAdminModal,
} = useDashboardAdmin()

const adminIdentity = computed(() => adminStatus.value.identity || adminStatus.value.baseUrl || '')
const balanceFilterPlatform = computed<DashboardAdminPlatform>(() =>
  adminStatus.value.platform === 'newapi' ? 'newapi' : 'sub2api',
)
const adminLoginInitialValue = computed(() => ({
  platform: (adminStatus.value.platform as DashboardAdminPlatform) || 'sub2api',
  siteUrl: adminStatus.value.baseUrl || '',
  authMethod: (adminStatus.value.authMethod as Sub2apiAuthMethod) || 'password',
  email: adminStatus.value.identity || '',
}))

const balanceFilterOpen = ref(false)
const groupUsageTodayOpen = ref(false)
const upstreamKeyUsageTodayOpen = ref(false)
const upstreamBalanceBreakdownOpen = ref(false)
const dailyStatsPanelOpen = ref(false)
const accountCostWorkspaceOpen = ref(false)
const accountCostInitialTab = ref<'today' | 'assets' | 'ledger' | 'rules'>('today')
const accountCostOpenForm = ref(false)

const openBalanceFilter = () => { balanceFilterOpen.value = true }
const closeBalanceFilter = () => { balanceFilterOpen.value = false }
const onBalanceFilterSaved = () => { void loadAllData({ skipStatusCheck: true }) }
const openGroupUsageToday = () => { groupUsageTodayOpen.value = true }
const closeGroupUsageToday = () => { groupUsageTodayOpen.value = false }
const openUpstreamKeyUsageToday = () => { upstreamKeyUsageTodayOpen.value = true }
const closeUpstreamKeyUsageToday = () => { upstreamKeyUsageTodayOpen.value = false }
const openUpstreamBalanceBreakdown = () => { upstreamBalanceBreakdownOpen.value = true }
const closeUpstreamBalanceBreakdown = () => { upstreamBalanceBreakdownOpen.value = false }
const openDailyStatsPanel = () => { dailyStatsPanelOpen.value = true }
const closeDailyStatsPanel = () => { dailyStatsPanelOpen.value = false }
// 首页录入入口直接展开对应表单；点数字卡片进来只看结果。
const openAccountCostWorkspace = (tab: 'today' | 'assets' | 'ledger' | 'rules' = 'today', openForm = false) => {
	accountCostInitialTab.value = tab
	accountCostOpenForm.value = openForm
	accountCostWorkspaceOpen.value = true
}
const closeAccountCostWorkspace = () => { accountCostWorkspaceOpen.value = false }
const openUpstreamDetailsFromAccountCost = () => {
	closeAccountCostWorkspace()
	openUpstreamKeyUsageToday()
}
const openGroupList = () => { void router.push({ name: 'AdminGroupAssociations' }) }

const handleMetricCardClick = (key: string) => {
  switch (key) {
    case 'todayProfit':
      openGroupUsageToday()
      break
    case 'todayPurchase':
      openAccountCostWorkspace()
      break
		case 'netProfit':
		case 'profitMargin':
			openAccountCostWorkspace()
			break
    case 'upstreamBalance':
      openUpstreamBalanceBreakdown()
      break
    case 'siteBalance':
      openBalanceFilter()
      break
  }
}

const groupCount = ref<number | null>(null)
const groupUsage = ref<GroupUsageTodayResponse | null>(null)
const groupProfit = ref<GroupProfitTodayResponse | null>(null)
const balanceBreakdown = ref<UpstreamBalanceBreakdownResponse | null>(null)
const healthSummary = ref<ConnectionHealthStoredSummary | null>(null)
const operationalLoading = ref(false)
const operationalLoadError = ref(false)
const groupRevenueLoading = ref(false)
const groupProfitLoading = ref(false)
// 本次分组利润读取的失败原因；取消不算失败，不写这里。有值时，利润区上方显示原因和“重试”。
const groupProfitFailure = ref<string | null>(null)
const groupUsageLoadError = ref(false)
const balanceLoadError = ref(false)
const healthLoadError = ref(false)
const initialLoading = ref(true)
const isRefreshingData = ref(false)
const refreshDataFailed = ref(false)
const lastUpdatedAt = ref<number | null>(null)
const dashboardDataRevision = ref(0)
const pendingDashboardRead = ref<{ workspaceId: string; checkStatus: boolean } | null>(null)
// 每次 loadAllData 取一个序号：趋势读取比核心指标慢，回来时如果已经有更新的一次读取，就不能再把这次较早的首页数据写回页面和缓存。
let dashboardLoadSeq = 0

const hydrateSnapshot = (snapshot: DashboardDataSnapshot | null): boolean => {
  if (!snapshot) return false
  adminStatus.value = snapshot.adminStatus
  groupCount.value = snapshot.live.groupCount ?? null
  groupUsage.value = snapshot.groupUsage ?? null
  // 缓存的分组利润只在业务日与首页数据一致时恢复，跨日的数据直接丢弃。
  groupProfit.value = snapshot.groupProfit && snapshot.live.date && snapshot.groupProfit.date === snapshot.live.date ? snapshot.groupProfit : null
  groupProfitFailure.value = null
  balanceBreakdown.value = snapshot.balanceBreakdown ?? null
  healthSummary.value = snapshot.healthSummary ?? null
  applyRawData({ ...snapshot.live, todayPurchase: null, netProfit: null, operatingCost: null, adjustedNetProfit: null, adjustedProfitMargin: null,
    confirmedCost: null, netProfitCeiling: null, accountSnapshotRunId: '', accountStatsQuality: 'missing', accountExpectedCount: undefined, accountCompletedCount: undefined, replacementDeduction: null,
    additionalCosts: snapshot.live.additionalCosts ? { ...snapshot.live.additionalCosts, available: false, total: null, accountQuality: 'missing', replacementDeduction: null, unavailableReason: '当前费用等待最近一次同步结果，暂缺的费用不会计作零；可刷新账号统计，不会修改主站。' } : undefined,
 costQuality: { ...snapshot.live.costQuality, businessDate: snapshot.live.date, mode: 'unavailable', confirmedCost: 0, complete: false, expectedSites: snapshot.live.costQuality?.expectedSites ?? 0, collectedSites: 0, freshSites: 0, retainedSites: 0, missingSites: snapshot.live.costQuality?.expectedSites ?? 0, failedSites: snapshot.live.costQuality?.expectedSites ?? 0 },
  }, snapshot.trends)
  lastUpdatedAt.value = snapshot.updatedAt
  initialLoading.value = false
  return true
}

const initialSnapshot = getDashboardDataSnapshot(workspaceID.value)
hydrateSnapshot(initialSnapshot)

// 分组利润只认最新一次读取：每次读取（普通刷新、点“重试”）前编号加 1 并取消上一次；
// 切换工作区（包括切到没有工作区）时同样加 1、取消、清空。结果、错误、读取中状态和缓存写入，
// 都要求编号仍是最新的、当前工作区与发起时相同；成功的结果还要求返回的工作区与当前一致。
let profitReadSeq = 0
let profitController: AbortController | null = null
// 离开首页之后，还在飞的核心指标请求回来时仍会走到 loadOperationalData 和缓存写入；已卸载的页面不再算“当前读取”，
// 否则这次迟到的结果会把新首页刚写好的共享缓存改回旧值（甚至清掉最新的分组利润）。
let viewDisposed = false

const cancelGroupProfitRead = () => {
  profitReadSeq += 1
  profitController?.abort()
  profitController = null
}

const applyGroupProfitResult = (
  seq: number,
  startWorkspaceID: string,
  outcome: { ok: true; response: GroupProfitTodayResponse } | { ok: false; error: unknown },
) => {
  if (seq !== profitReadSeq || startWorkspaceID !== workspaceID.value) return
  groupProfitLoading.value = false
  if (outcome.ok) {
    if (outcome.response.workspaceAdminAccountId !== workspaceID.value) {
      groupProfitFailure.value = WORKSPACE_MISMATCH_REASON
      return
    }
    groupProfit.value = outcome.response
    groupProfitFailure.value = null
    updateDashboardOperationalSnapshot(startWorkspaceID, { groupProfit: outcome.response })
    return
  }
  const error = outcome.error
  if (error instanceof ReadFailure) {
    if (error.kind === 'cancelled') return
    groupProfitFailure.value = error.reason
    return
  }
  // 登录过期等由请求层处理；这里不再叠加提示。
  if (error instanceof Error && error.message === authUnauthorizedErrorKey) return
  groupProfitFailure.value = GENERIC_SERVER_REASON
}

const loadGroupProfit = async () => {
  const startWorkspaceID = workspaceID.value
  if (!startWorkspaceID || viewDisposed) return
  profitReadSeq += 1
  profitController?.abort()
  const controller = new AbortController()
  profitController = controller
  const seq = profitReadSeq
  groupProfitLoading.value = true
  groupProfitFailure.value = null
  try {
    const response = await getGroupProfitToday(controller.signal)
    applyGroupProfitResult(seq, startWorkspaceID, { ok: true, response })
  } catch (error) {
    applyGroupProfitResult(seq, startWorkspaceID, { ok: false, error })
  }
}

// 离开首页时取消还在进行的读取，后端随之停止读主站；之后也不再发起新的读取。
onBeforeUnmount(() => {
  viewDisposed = true
  cancelGroupProfitRead()
})

// 次要面板失败不阻断五项核心指标。几个请求都只读，其中健康摘要和余额明细只读本地缓存。
const loadOperationalData = async () => {
  operationalLoading.value = true
  operationalLoadError.value = false
  groupRevenueLoading.value = true
  groupUsageLoadError.value = false
  balanceLoadError.value = false
  healthLoadError.value = false

  // 分组利润有自己的读取规则（loadGroupProfit），这里只是同时发起。
  void loadGroupProfit()

  // Each panel publishes as soon as its own read completes. A slow balance or
  // health request must not keep authoritative group revenue in a spinner.
  const groupRequest = getGroupUsageToday()
    .then((value) => {
      groupUsage.value = value
      return value
    })
    .catch((error) => {
      groupUsageLoadError.value = true
      throw error
    })
    .finally(() => {
      groupRevenueLoading.value = false
    })
  const balanceRequest = getUpstreamBalanceBreakdown()
    .then((value) => {
      balanceBreakdown.value = value
      return value
    })
    .catch((error) => {
      balanceLoadError.value = true
      throw error
    })
  const healthRequest = getConnectionHealthStoredSummary()
    .then((value) => {
      healthSummary.value = value
      return value
    })
    .catch((error) => {
      healthLoadError.value = true
      throw error
    })
  const [groupResult, balanceResult, healthResult] = await Promise.allSettled([
    groupRequest,
    balanceRequest,
    healthRequest,
  ])
  groupUsageLoadError.value = groupResult.status === 'rejected'
  balanceLoadError.value = balanceResult.status === 'rejected'
  healthLoadError.value = healthResult.status === 'rejected'
  operationalLoadError.value = groupUsageLoadError.value || balanceLoadError.value || healthLoadError.value
  operationalLoading.value = false

  const key = workspaceID.value
  if (key) {
    updateDashboardOperationalSnapshot(key, {
      ...(groupResult.status === 'fulfilled' ? { groupUsage: groupResult.value } : {}),
      ...(balanceResult.status === 'fulfilled' ? { balanceBreakdown: balanceResult.value } : {}),
      ...(healthResult.status === 'fulfilled' ? { healthSummary: healthResult.value } : {}),
    })
  }
}

const loadAllData = async (options: { skipStatusCheck?: boolean } = {}) => {
  // 已卸载的页面不再发起读取：排队的重读（切换工作区后排的那一条）会先请求管理员状态，再检查是不是当前读取。
  if (isRefreshingData.value || viewDisposed) return
  const key = workspaceID.value
  if (!key) {
    initialLoading.value = false
    return
  }
  const revision = dashboardDataRevision.value
  const loadSeq = ++dashboardLoadSeq
  const isCurrentRead = () => !viewDisposed && revision === dashboardDataRevision.value && key === workspaceID.value
  if (pendingDashboardRead.value?.workspaceId === key) pendingDashboardRead.value = null
  isRefreshingData.value = true
  refreshDataFailed.value = false

  try {
    if (!options.skipStatusCheck) {
      await checkAdminStatus({ preserveAuthenticatedOnError: metrics.value.length > 0 })
    }
    if (!isCurrentRead() || !adminStatus.value.authenticated) return

    const trendsRequest = getDashboardTrends(30).catch(() => null)
    const live = await getDashboardMetrics()
    if (!isCurrentRead()) return
    const previous = getDashboardDataSnapshot(key)
    const cachedTrends = previous?.trends ?? { points: [] }
    groupCount.value = live.groupCount ?? null
    applyRawData(live, cachedTrends)
    // 首页读到了新的业务日（跨过午夜）：昨天的分组利润不能继续显示在“今日”下面，等新的读取回来再显示。
    // 只清比首页数据更早的利润；利润比这次首页读取还新（较早发起的首页读取迟到了），说明它已经是新业务日的结果，要保留。
    if (groupProfit.value && groupProfit.value.date < live.date) groupProfit.value = null
    // 缓存里有和这次首页数据同一业务日的利润（跨日后在别处读到并写进了缓存，恢复缓存时因日期不同没有显示）：日期对上了，恢复到页面，
    // 这样新的读取失败时仍能看到上一次成功的结果。
    if (!groupProfit.value && previous?.groupProfit && previous.groupProfit.date === live.date) groupProfit.value = previous.groupProfit
    const updatedAt = Date.now()
    lastUpdatedAt.value = updatedAt
    if (key) {
      saveDashboardDataSnapshot(key, {
        adminStatus: { ...adminStatus.value },
        live,
        trends: cachedTrends,
        updatedAt,
        groupUsage: previous?.groupUsage,
        groupProfit: previous?.groupProfit && previous.groupProfit.date >= live.date ? previous.groupProfit : undefined,
        balanceBreakdown: previous?.balanceBreakdown,
        healthSummary: previous?.healthSummary,
      })
    }
    void loadOperationalData()
    void trendsRequest.then((trends) => {
      if (!isCurrentRead() || loadSeq !== dashboardLoadSeq) return
      if (!trends) {
        refreshDataFailed.value = true
        return
      }
      applyRawData(live, trends)
      if (key) {
        const current = getDashboardDataSnapshot(key)
        if (current) saveDashboardDataSnapshot(key, { ...current, live, trends })
      }
    })
  } catch {
    if (isCurrentRead()) refreshDataFailed.value = true
  } finally {
    if (isCurrentRead()) initialLoading.value = false
    isRefreshingData.value = false
    const pending = pendingDashboardRead.value
    pendingDashboardRead.value = null
    if (pending?.workspaceId === workspaceID.value && pending.workspaceId) {
      void loadAllData({ skipStatusCheck: !pending.checkStatus })
    }
  }
}

const handleAccountCostUpdated = () => {
  dashboardDataRevision.value += 1
  const key = workspaceID.value
  if (!key) return
  if (isRefreshingData.value) {
    const checkStatus = pendingDashboardRead.value?.workspaceId === key && pendingDashboardRead.value.checkStatus
    pendingDashboardRead.value = { workspaceId: key, checkStatus }
    return
  }
  void loadAllData({ skipStatusCheck: true })
}

const adminExpiry = computed(() => {
  // Admin Key sessions may not expose an access-token expiry; unknown is not expired.
  if (adminStatus.value.authMethod === 'admin_key' && adminStatus.value.expiresAt == null) {
    return t('admin.dashboard.adminAuth.timeUnknown')
  }
  return formatDateTime(adminStatus.value.expiresAt, locale) ?? t('admin.dashboard.adminAuth.timeUnknown')
})

const lastUpdatedLabel = computed(() => {
  if (lastUpdatedAt.value == null) return t('admin.dashboard.dataStatus.waiting')
  return new Intl.DateTimeFormat(locale, {
    hour: '2-digit',
    minute: '2-digit',
    second: '2-digit',
    hour12: false,
  }).format(new Date(lastUpdatedAt.value))
})

onMounted(() => { void loadAllData() })

watch(() => adminStatus.value.authenticated, (authenticated) => {
  if (authenticated && !isRefreshingData.value) {
    if (metrics.value.length === 0) initialLoading.value = true
    void loadAllData({ skipStatusCheck: true })
  }
})

watch(workspaceID, (next, previous) => {
  if (next === previous) return
  dashboardDataRevision.value += 1
  pendingDashboardRead.value = null
  // 切换工作区：作废旧的分组利润读取，并清除它的结果、错误和“读取中”状态（包括切到没有工作区）。
  cancelGroupProfitRead()
  groupProfit.value = null
  groupProfitFailure.value = null
  groupProfitLoading.value = false
  groupUsage.value = null
  balanceBreakdown.value = null
  healthSummary.value = null
  groupCount.value = null
  metrics.value = []
  liveData.value = null
  lastUpdatedAt.value = null
  if (!next) {
    initialLoading.value = false
    return
  }
  const restored = hydrateSnapshot(getDashboardDataSnapshot(next))
  if (!restored) initialLoading.value = true
  if (isRefreshingData.value) {
    pendingDashboardRead.value = { workspaceId: next, checkStatus: true }
    return
  }
  void loadAllData()
})

const METRIC_META: Record<DashboardMetricKey, { icon: Component; labelKey: string; color: DashboardColorToken }> = {
  todayProfit: { icon: TrendingUp, labelKey: 'admin.dashboard.metrics.todayProfit', color: 'primary' },
  siteBalance: { icon: Wallet, labelKey: 'admin.dashboard.metrics.siteBalance', color: 'accent' },
  todayPurchase: { icon: ShoppingCart, labelKey: 'admin.dashboard.metrics.todayPurchase', color: 'warning' },
  netProfit: { icon: PiggyBank, labelKey: 'admin.dashboard.metrics.netProfit', color: 'signal' },
  upstreamBalance: { icon: Landmark, labelKey: 'admin.dashboard.metrics.upstreamBalance', color: 'primary' },
}

const metricMap = computed(() => new Map(metrics.value.map(metric => [metric.key, metric])))
const metric = (key: DashboardMetricKey): DashboardMetricData | undefined => metricMap.value.get(key)
const deltaCaption = computed(() => t('admin.dashboard.delta.vsPrev'))
const metricErrorText = (reason: string | undefined) => {
  if (!reason) return ''
  const detail = te(reason) ? t(reason) : reason
  return t('admin.dashboard.common.metricLoadError', { reason: detail })
}

const percentFormatter = computed(() => new Intl.NumberFormat(locale, {
  style: 'percent',
  maximumFractionDigits: 1,
}))
const numberFormatter = computed(() => new Intl.NumberFormat(locale, { maximumFractionDigits: 1 }))

const profitMarginState = computed(() => {
  const cq = liveData.value?.costQuality
	const adjustedQuality = liveData.value?.adjustedProfitMarginQuality
	if (adjustedQuality === 'unavailable') return { value: null, mode: 'unavailable' as const }
	if (liveData.value?.adjustedProfitMargin != null) {
		return { value: liveData.value.adjustedProfitMargin, mode: adjustedQuality === 'ceiling' ? 'ceiling' as const : 'exact' as const }
	}
  return calculateProfitMargin({
    revenue: metric('todayProfit')?.current,
    netProfit: liveData.value?.adjustedNetProfit ?? null,
    costComplete: cq?.complete,
    costMode: cq?.mode,
    confirmedCost: cq?.confirmedCost,
    collectedSites: cq?.collectedSites,
  })
})

const marginSeries = computed(() => {
  const revenue = metric('todayProfit')?.series.month ?? []
  const profit = metric('netProfit')?.series.month ?? []
  return buildProfitMarginSeries(revenue, profit)
})

interface DashboardCoreCard {
  key: string
  label: string
  icon: Component
  color: DashboardColorToken
  value: string
  deltaDirection: ReturnType<typeof computeDelta>['direction']
  deltaText: string
  statusText: string
  clickable: boolean
  negativeWhenUp: boolean
}

const cards = computed<DashboardCoreCard[]>(() => {
  const cq = liveData.value?.costQuality
  const costMode = cq?.mode ?? (cq?.complete ? 'exact' : 'partial')
  const costIncomplete = cq && (costMode === 'partial' || costMode === 'unavailable')
  const costFallback = costMode === 'fallback' || costMode === 'retained'
  const fallbackTime = cq?.fallbackAt
    ? formatDateTime(Date.parse(cq.fallbackAt), locale) ?? t('admin.dashboard.common.unavailable')
    : t('admin.dashboard.common.unavailable')
  const result: DashboardCoreCard[] = (['todayProfit', 'todayPurchase', 'netProfit'] as DashboardMetricKey[]).flatMap((key) => {
    const current = metric(key)
    if (!current) return []
    const delta = computeDashboardMetricDelta(key, current.series.month)

    const deltaUnavailable = delta.unavailable
    const fallbackStatus = costFallback && (key === 'todayPurchase' || key === 'netProfit')
      ? t('admin.dashboard.costQuality.fallback', {
          fallback: cq?.fallbackSites ?? 0,
          expected: cq?.expectedSites ?? 0,
          time: fallbackTime,
        })
      : ''
    const partialStatus = costIncomplete && (key === 'todayPurchase' || key === 'netProfit')
      ? (current.current == null
          ? t('admin.dashboard.costQuality.costUnavailable')
          : key === 'todayPurchase'
            ? costMode === 'unavailable' && (cq?.collectedSites ?? 0) === 0 && (cq?.missingSites ?? 0) > 0
              ? t('admin.dashboard.costQuality.temporaryZero', { missing: cq?.missingSites ?? 0 })
              : t('admin.dashboard.costQuality.partial', {
                  cost: formatAmount(current.current),
                  collected: cq?.collectedSites ?? 0,
                  expected: cq?.expectedSites ?? 0,
                })
            : t('admin.dashboard.costQuality.netProfitCeiling', { value: formatAmount(current.current) }))
      : ''
    const discount = liveData.value?.additionalCosts?.revenueDiscount
    const discountDetail = liveData.value?.additionalCosts?.revenueDiscountDetail
    const revenueDiscountStatus = key === 'todayProfit' && discount != null && liveData.value?.todayProfit != null
      ? discountDetail
        ? `已扣营收折扣 ${formatAmount(discount)}（整站 ${formatAmount(discountDetail.generalDiscount)} + 单独客户赠送 ${formatAmount(discountDetail.ledgerGift)}；主站消费 ${formatAmount(liveData.value.todayProfit)}）`
        : `已扣营收折扣 ${formatAmount(discount)}（主站消费 ${formatAmount(liveData.value.todayProfit)}）`
      : ''
    return [{
      key,
      label: t(METRIC_META[key].labelKey),
      icon: METRIC_META[key].icon,
      color: METRIC_META[key].color,
      value: formatAmount(current.current),
      deltaDirection: delta.direction,
      deltaText: deltaUnavailable ? '' : formatAmount(Math.abs(delta.amount)),
      statusText: metricErrorText(current.error)
        || fallbackStatus
        || partialStatus
        || revenueDiscountStatus
        || (deltaUnavailable ? t('admin.dashboard.costQuality.deltaUnsettled') : ''),
      clickable: key === 'todayProfit' || key === 'todayPurchase' || key === 'netProfit',
      negativeWhenUp: key === 'todayPurchase',
    }]
  })
  const marginState = profitMarginState.value
  const marginDelta = marginState.mode === 'exact'
    ? computeDelta(marginSeries.value)
    : { amount: 0, direction: 'flat' as const, unavailable: true }
  const marginError = metric('netProfit')?.error || metric('todayProfit')?.error
  const marginStatusText = metricErrorText(marginError)
    || (marginState.mode === 'fallback'
      ? t('admin.dashboard.costQuality.fallback', {
          fallback: cq?.fallbackSites ?? 0,
          expected: cq?.expectedSites ?? 0,
          time: fallbackTime,
        })
      : marginState.mode === 'ceiling' && marginState.value != null
      ? t('admin.dashboard.costQuality.marginCeiling', { value: numberFormatter.value.format(marginState.value) })
      : marginState.mode === 'unavailable'
        ? (costIncomplete
            ? t('admin.dashboard.costQuality.costUnavailable')
            : t('admin.dashboard.common.unavailable'))
        : marginDelta.unavailable
          ? t('admin.dashboard.costQuality.deltaUnsettled')
          : '')
  result.push({
    key: 'profitMargin',
    label: t('admin.dashboard.metrics.profitMargin'),
    icon: Gauge,
    color: 'accent',
    value: marginState.value == null
      ? t('admin.dashboard.common.unavailable')
      : percentFormatter.value.format(marginState.value / 100),
    deltaDirection: marginDelta.direction,
    deltaText: marginDelta.unavailable
      ? ''
      : t('admin.dashboard.delta.percentagePoints', { value: numberFormatter.value.format(Math.abs(marginDelta.amount)) }),
    statusText: marginStatusText,
    clickable: true,
    negativeWhenUp: false,
  })
  return result
})

// 实收营收 = 主站消费 - 营收折扣；未设置折扣时等于主站消费。
const displayedTodayRevenue = computed(() => netRevenueOf(liveData.value?.todayProfit, liveData.value?.additionalCosts?.revenueDiscount))
const displayedTodayCost = computed(() => {
  if (liveData.value?.todayPurchase != null) return liveData.value.todayPurchase
  const quality = liveData.value?.costQuality
  return quality && quality.collectedSites > 0 ? quality.confirmedCost : null
})
const displayedOperatingCost = computed(() => {
	return liveData.value?.operatingCost ?? null
})
const displayedAdjustedNetProfit = computed(() => liveData.value?.adjustedNetProfit ?? null)
const displayedNetUpstreamCost = computed(() => {
	const direct = displayedTodayCost.value
	if (direct == null) return null
	const summary = liveData.value?.additionalCosts
	if (summary?.replacementDeduction != null) return direct - summary.replacementDeduction
	return summary?.available && summary.accountQuality === 'complete' ? direct : null
})
const displayedNetAccountPurchase = computed(() => {
	const summary = liveData.value?.additionalCosts
	return summary == null ? null : summary.accountPurchase + summary.accountRefund
})
const homepageCostLines = computed(() => [
	{ label: '上游直接', value: displayedNetUpstreamCost.value },
	{ label: '买号确认', value: displayedNetAccountPurchase.value },
	{ label: '手续费', value: liveData.value?.additionalCosts?.rechargeFee ?? null },
	{ label: '活动', value: liveData.value?.additionalCosts?.promotion ?? null },
	{ label: '固定', value: liveData.value?.additionalCosts?.fixed ?? null },
	{ label: '调整', value: liveData.value?.additionalCosts?.adjustment ?? null },
])

type GroupContributionItem = GroupUsageTodayResponse['groups'][number]
type GroupMetricMode = 'profit' | 'revenue'

const groupMetricMode = ref<GroupMetricMode>('profit')
const groupMetricModes: GroupMetricMode[] = ['profit', 'revenue']
const showGroupProfit = computed(() => groupMetricMode.value === 'profit')
const groupProfitView = computed(() => groupProfit.value ? buildGroupProfitView(groupProfit.value) : null)
const groupRevenueTotal = computed(() => groupUsage.value?.totalRevenue ?? groupUsage.value?.total ?? 0)
const groupMetricLabel = computed(() => showGroupProfit.value
  ? t('admin.dashboard.groups.profitAmount')
  : t('admin.dashboard.groups.revenueAmount'))
const groupMetricValue = (item: GroupContributionItem): number | null => item.todayRevenue ?? item.todayAmount

const period = ref<DashboardPeriod>('week')
const periods: DashboardPeriod[] = ['week', 'month']
const selectedSeries = (key: DashboardMetricKey) => metric(key)?.series[period.value] ?? []
const sumSeries = (key: DashboardMetricKey): number | null => {
  const values = selectedSeries(key)
    .map(point => point.value)
    .filter((value): value is number => value != null && Number.isFinite(value))
  return values.length > 0 ? values.reduce((total, value) => total + value, 0) : null
}

const periodTotals = computed(() => ({
  revenue: sumSeries('todayProfit'),
  cost: sumSeries('todayPurchase'),
  profit: sumSeries('netProfit'),
}))
const periodCostLabel = computed(() => selectedSeries('todayPurchase').some(point => point.quality === 'confirmed')
  ? t('admin.dashboard.performance.periodConfirmedCost')
  : t('admin.dashboard.performance.periodCost'))
const periodProfitLabel = computed(() => selectedSeries('netProfit').some(point => point.quality === 'ceiling')
  ? t('admin.dashboard.performance.periodProfitCeiling')
  : t('admin.dashboard.performance.periodProfit'))

const compactCurrency = (value: number, useProfitScale = false) => {
  const absolute = Math.abs(value)
  const divisor = absolute >= 1_000_000 ? 1_000_000 : absolute >= 1_000 ? 1_000 : 1
  if (divisor === 1) return useProfitScale ? String(Math.round(value * 100) / 100) : numberFormatter.value.format(value)
  const scaled = value / divisor
  const label = useProfitScale ? scaled.toFixed(1) : numberFormatter.value.format(scaled)
  return label + (divisor === 1_000_000 ? 'M' : 'K')
}

const performanceChartOption = computed<EChartsCoreOption>(() => {
  const revenue = selectedSeries('todayProfit')
  const cost = selectedSeries('todayPurchase')
  const profit = selectedSeries('netProfit')
  const theme = chartTheme.value
  const costName = cost.some(point => point.quality === 'confirmed')
    ? t('admin.dashboard.costQuality.trendConfirmedCost')
    : t('admin.dashboard.metrics.todayPurchase')
  const profitName = profit.some(point => point.quality === 'ceiling')
    ? t('admin.dashboard.costQuality.trendProfitCeiling')
    : t('admin.dashboard.metrics.netProfit')
  const chartData = (points: typeof revenue) => points.map((point) => {
    if (point.value == null) return null
    return {
      value: point.value,
      quality: point.quality,
      expected: point.expected,
      collected: point.collected,
      itemStyle: point.quality === 'exact'
        ? undefined
        : { opacity: 0.58, borderType: 'dashed', borderWidth: 1 },
    }
  })
  const commonSeries = (name: string, points: typeof revenue, color: string) => ({
    name,
    data: chartData(points),
    itemStyle: { color },
    tooltip: { valueFormatter: (value: number | null) => formatAmount(value) },
  })
  return {
    animationDuration: 350,
    textStyle: { color: theme.muted, fontFamily: 'Segoe UI Variable, Segoe UI, sans-serif' },
    tooltip: {
      trigger: 'axis',
      confine: true,
      backgroundColor: theme.card,
      borderColor: theme.border,
      textStyle: { color: theme.foreground },
      axisPointer: { type: 'shadow', shadowStyle: { color: theme.border } },
      formatter: (params: unknown) => {
        const entries = (Array.isArray(params) ? params : [params]) as Array<{
          axisValue?: unknown
          seriesName?: unknown
          value?: unknown
          data?: { quality?: string; expected?: number | null; collected?: number | null }
        }>
        const axisValue = escapeTooltipHtml(String(entries[0]?.axisValue ?? ''))
        const rows = entries.map((entry) => {
          const quality = entry.data?.quality === 'fallback'
            ? t('admin.dashboard.costQuality.trendFallback')
            : entry.data?.quality === 'confirmed'
              ? t('admin.dashboard.costQuality.trendConfirmed')
              : entry.data?.quality === 'ceiling'
              ? t('admin.dashboard.costQuality.trendCeiling')
              : entry.data?.quality === 'unavailable'
                ? t('admin.dashboard.costQuality.trendUnavailable')
                : ''
          const label = quality
            ? `${quality} ${String(entry.seriesName ?? '')}`
            : String(entry.seriesName ?? '')
          const coverage = entry.data?.expected != null
            ? ` (${t('admin.dashboard.costQuality.trendCoverage', {
                collected: entry.data.collected ?? 0,
                expected: entry.data.expected,
              })})`
            : ''
          const amount = typeof entry.value === 'number' && Number.isFinite(entry.value)
            ? formatAmount(entry.value)
            : '—'
          return `${entry.seriesName ? '<span style="display:inline-block;margin-right:4px;border-radius:50%;width:8px;height:8px;background:currentColor"></span>' : ''}${escapeTooltipHtml(label)}${escapeTooltipHtml(coverage)}: ${amount}`
        }).join('<br/>')
        return `${axisValue}<br/>${rows}`
      },
    },
    legend: {
      top: 0,
      right: 0,
      itemWidth: 10,
      itemHeight: 10,
      textStyle: { color: theme.muted },
    },
    grid: { top: 42, right: 8, bottom: 8, left: 8, containLabel: true },
    xAxis: {
      type: 'category',
      data: revenue.map(point => point.label),
      axisLine: { lineStyle: { color: theme.border } },
      axisTick: { show: false },
      axisLabel: { color: theme.muted, hideOverlap: true },
    },
    yAxis: {
      type: 'value',
      axisLabel: { color: theme.muted, formatter: (value: number) => compactCurrency(value) },
      splitLine: { lineStyle: { color: theme.border, type: 'dashed' } },
    },
    dataZoom: period.value === 'month' ? [{ type: 'inside', start: 0, end: 100 }] : [],
    series: [
      { ...commonSeries(t('admin.dashboard.metrics.todayProfit'), revenue, theme.primary), type: 'bar', barMaxWidth: 18, itemStyle: { color: theme.primary, borderRadius: [3, 3, 0, 0] } },
      { ...commonSeries(costName, cost, theme.warning), type: 'bar', barMaxWidth: 18, itemStyle: { color: theme.warning, borderRadius: [3, 3, 0, 0] } },
      { ...commonSeries(profitName, profit, theme.signal), type: 'line', smooth: 0.22, symbol: 'circle', symbolSize: 5, lineStyle: { width: 2.5, color: theme.signal }, itemStyle: { color: theme.signal } },
    ],
  }
})

const displayGroups = computed<GroupContributionItem[]>(() => groupUsage.value?.groups ?? [])
const activeGroupLoading = computed(() => showGroupProfit.value ? groupProfitLoading.value : groupRevenueLoading.value)
const activeGroupLoadError = computed(() => showGroupProfit.value ? Boolean(groupProfitFailure.value) : groupUsageLoadError.value)
const activeGroupData = computed(() => showGroupProfit.value ? groupProfit.value : groupUsage.value)
const groupFallbackText = computed(() => {
  if (activeGroupLoadError.value && activeGroupData.value) {
    return t('admin.dashboard.groups.refreshFailedUsingExisting')
  }
  if (!showGroupProfit.value && groupUsage.value?.fallback) {
    return t('admin.dashboard.groups.revenueFallback', {
      time: groupUsage.value.fallbackAt
        ? formatDateTime(Date.parse(groupUsage.value.fallbackAt), locale) ?? t('admin.dashboard.common.unavailable')
        : t('admin.dashboard.common.unavailable'),
    })
  }
  return ''
})
const sortedGroups = computed(() => {
  return [...displayGroups.value]
    .filter((item) => groupMetricValue(item) != null)
    .sort((a, b) => (groupMetricValue(b) ?? 0) - (groupMetricValue(a) ?? 0))
})
const groupChartBars = computed<GroupProfitBar[]>(() => showGroupProfit.value
  ? groupProfitView.value?.bars ?? []
  : sortedGroups.value.slice(0, 6).map(item => ({ kind: 'group', name: item.groupName, value: groupMetricValue(item) ?? 0 })))
const groupConcentration = computed(() => {
  const total = groupRevenueTotal.value
  if (total <= 0) return null
  return sortedGroups.value.slice(0, 3).reduce((sum, item) => sum + (groupMetricValue(item) ?? 0), 0) / total
})

const escapeTooltipHtml = (value: string) => {
  const entities: Record<string, string> = {
    '&': '&amp;',
    '<': '&lt;',
    '>': '&gt;',
    '"': '&quot;',
    "'": '&#39;',
  }
  return value.replace(/[&<>"']/g, character => entities[character] ?? character)
}

const groupChartOption = computed<EChartsCoreOption>(() => {
  const theme = chartTheme.value
  const bars = groupChartBars.value
  const label = groupMetricLabel.value
  const profitMode = showGroupProfit.value
  const tooltipLine = (name: string, amount: number) =>
    `<div style="display:flex;min-width:160px;justify-content:space-between;gap:20px;color:${theme.muted}"><span>${escapeTooltipHtml(name)}</span><strong style="color:${theme.foreground}">${escapeTooltipHtml(formatAmount(amount))}</strong></div>`
  return {
    animationDuration: 350,
    textStyle: { color: theme.muted, fontFamily: 'Segoe UI Variable, Segoe UI, sans-serif' },
    tooltip: {
      trigger: 'item',
      confine: true,
      backgroundColor: theme.card,
      borderColor: theme.border,
      textStyle: { color: theme.foreground },
      formatter: (params: unknown) => {
        const bar = bars[(params as { dataIndex?: number }).dataIndex ?? -1]
        if (!bar) return ''
        const title = `<div style="margin-bottom:6px;color:${theme.foreground};font-weight:600">${escapeTooltipHtml(bar.name)}</div>`
        const breakdown = bar.revenue != null && bar.cost != null
          ? tooltipLine(t('admin.dashboard.groups.profit.colRevenue'), bar.revenue) + tooltipLine(t('admin.dashboard.groups.profit.colCost'), bar.cost)
          : ''
        return title + breakdown + tooltipLine(label, bar.value)
      },
    },
    grid: { top: 4, right: 14, bottom: 4, left: 8, containLabel: true },
    xAxis: {
      type: 'value',
      splitNumber: isNarrowScreen.value ? 3 : 5,
      axisLabel: { color: theme.muted, hideOverlap: true, formatter: (value: number) => compactCurrency(value, profitMode) },
      splitLine: { lineStyle: { color: theme.border, type: 'dashed' } },
    },
    yAxis: {
      type: 'category',
      inverse: true,
      data: bars.map(bar => bar.name),
      axisLine: { show: false },
      axisTick: { show: false },
      axisLabel: {
        color: theme.muted,
        width: 112,
        overflow: 'truncate',
      },
    },
    series: [{
      name: label,
      type: 'bar',
      data: bars.map(bar => {
        const color = bar.kind === 'others' || bar.provisional ? theme.muted : bar.value < 0 && profitMode ? theme.destructive : theme.primary
        return {
          value: bar.value,
          itemStyle: { color, borderRadius: bar.value < 0 ? [4, 0, 0, 4] : [0, 4, 4, 0] },
          emphasis: { itemStyle: { color, opacity: 0.88 } },
        }
      }),
      barMaxWidth: 20,
    }],
  }
})

const siteBalance = computed(() => metric('siteBalance')?.current ?? 0)
const upstreamBalance = computed(() => metric('upstreamBalance')?.current ?? 0)
const coverageRatio = computed(() => siteBalance.value > 0 ? (upstreamBalance.value / siteBalance.value) * 100 : null)
const averageDailyCost = computed(() => {
  const values = selectedSeries('todayPurchase')
    .map(point => point.value)
    .filter((v): v is number => v !== null)
  return values.length > 0 ? values.reduce((sum, value) => sum + value, 0) / values.length : 0
})
const runwayDays = computed(() => averageDailyCost.value > 0 ? upstreamBalance.value / averageDailyCost.value : null)
const coverageWidth = computed(() => `${Math.min(coverageRatio.value ?? 0, 100)}%`)
const coverageTone = computed(() => {
  if (coverageRatio.value == null) return 'bg-muted-foreground'
  if (coverageRatio.value >= 100) return 'bg-signal'
  if (coverageRatio.value >= 40) return 'bg-warning'
  return 'bg-destructive'
})

const upstreamIssueCount = computed(() => (balanceBreakdown.value?.sites ?? []).filter(
  site => site.balance == null || site.status === 'error',
).length)
const healthRiskCount = computed(() => (healthSummary.value?.attentionTargets ?? 0) + (healthSummary.value?.suspendedTargets ?? 0))
const attentionDataUnavailable = computed(() => healthLoadError.value || balanceLoadError.value)
const costFailures = computed(() => liveData.value?.costQuality?.failures ?? [])

const attentionItems = computed(() => {
  const items: Array<{
    key: string
    icon: Component
    title: string
    description: string
    count: number
    tone: string
    routeName: string
  }> = []
  if (healthRiskCount.value > 0) {
    items.push({
      key: 'health',
      icon: Activity,
      title: t('admin.dashboard.attention.healthTitle'),
      description: t('admin.dashboard.attention.healthDescription', {
        attention: healthSummary.value?.attentionTargets ?? 0,
        suspended: healthSummary.value?.suspendedTargets ?? 0,
      }),
      count: healthRiskCount.value,
      tone: 'text-warning bg-warning/10',
      routeName: 'AdminConnectionHealth',
    })
  }
  if ((healthSummary.value?.recentFailureEvents ?? 0) > 0) {
    items.push({
      key: 'events',
      icon: AlertTriangle,
      title: t('admin.dashboard.attention.failuresTitle'),
      description: t('admin.dashboard.attention.failuresDescription'),
      count: healthSummary.value?.recentFailureEvents ?? 0,
      tone: 'text-destructive bg-destructive/10',
      routeName: 'AdminConnectionHealth',
    })
  }
  if (upstreamIssueCount.value > 0) {
    items.push({
      key: 'upstream',
      icon: Landmark,
      title: t('admin.dashboard.attention.upstreamTitle'),
      description: t('admin.dashboard.attention.upstreamDescription'),
      count: upstreamIssueCount.value,
      tone: 'text-warning bg-warning/10',
      routeName: 'AdminUpstream',
    })
  }
  return items
})

const lastProbeLabel = computed(() => {
  const value = healthSummary.value?.lastProbeAt
  if (!value) return t('admin.dashboard.attention.neverProbed')
  return formatDateTime(Date.parse(value), locale) ?? t('admin.dashboard.attention.neverProbed')
})
</script>

<template>
  <div class="space-y-3 sm:space-y-4">
    <div
      v-if="adminStatus.authenticated"
      class="flex flex-wrap items-center justify-between gap-3 rounded-lg border border-border/60 bg-card px-3 py-2 shadow-sm"
    >
      <div class="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1 text-sm">
        <span class="inline-flex h-2 w-2 shrink-0 rounded-full bg-signal" />
        <span class="truncate text-muted-foreground">{{ t('admin.dashboard.adminAuth.loggedInAs', { identity: adminIdentity }) }}</span>
        <span class="text-xs text-muted-foreground">
          {{ t('admin.dashboard.adminAuth.expiresAt') }} {{ adminExpiry }}
        </span>
        <span
          v-if="metrics.length > 0"
          class="inline-flex items-center gap-1 text-xs"
          :class="refreshDataFailed ? 'text-destructive' : 'text-muted-foreground'"
        >
          <RefreshCw v-if="isRefreshingData" class="h-3 w-3 animate-spin" />
          {{ isRefreshingData
            ? t('admin.dashboard.dataStatus.refreshing')
            : refreshDataFailed
              ? t('admin.dashboard.dataStatus.failed')
              : t('admin.dashboard.dataStatus.updatedAt', { time: lastUpdatedLabel }) }}
        </span>
      </div>
      <div class="flex items-center gap-1">
        <button
          type="button"
          class="inline-flex h-8 w-8 items-center justify-center rounded-md text-muted-foreground transition-colors hover:bg-muted hover:text-foreground disabled:cursor-not-allowed disabled:opacity-60"
          :disabled="isRefreshingData"
          :title="t('admin.dashboard.dataStatus.refresh')"
          :aria-label="t('admin.dashboard.dataStatus.refresh')"
          @click="loadAllData()"
        >
          <RefreshCw class="h-3.5 w-3.5" :class="{ 'animate-spin': isRefreshingData }" />
        </button>
        <button
          type="button"
          class="inline-flex items-center gap-1.5 rounded-md px-2.5 py-1.5 text-xs font-medium text-muted-foreground transition-colors hover:bg-muted hover:text-foreground disabled:cursor-not-allowed disabled:opacity-60"
          :disabled="adminRefreshingCredentials"
          @click="updateAdminCredentials"
        >
          <ShieldCheck class="h-3.5 w-3.5" />
          {{ adminRefreshingCredentials ? t('admin.dashboard.adminAuth.updatingCredentials') : t('admin.dashboard.adminAuth.updateCredentials') }}
        </button>
        <button
          type="button"
          class="inline-flex items-center gap-1.5 rounded-md px-2.5 py-1.5 text-xs font-medium text-muted-foreground transition-colors hover:bg-muted hover:text-foreground"
          @click="openDailyStatsPanel"
        >
          <Activity class="h-3.5 w-3.5" />
          {{ t('admin.dashboard.dailyStats.title') }}
        </button>
      </div>
    </div>

    <div
      v-if="!adminStatus.authenticated && !initialLoading && !adminModalOpen"
      class="flex flex-wrap items-center justify-between gap-3 rounded-lg border border-warning/30 bg-warning/5 px-4 py-2.5"
    >
      <div class="flex items-center gap-2 text-sm text-muted-foreground">
        <span class="inline-flex h-2 w-2 rounded-full bg-warning" />
        {{ t('admin.dashboard.adminAuth.notLoggedIn') }}
      </div>
      <button
        type="button"
        class="inline-flex items-center gap-1.5 rounded-md bg-primary px-3 py-1.5 text-sm font-medium text-primary-foreground transition-colors hover:bg-primary/90"
        @click="openAdminModal"
      >
        <ShieldCheck class="h-4 w-4" />
        {{ t('admin.dashboard.adminAuth.login') }}
      </button>
    </div>

    <section
      v-if="initialLoading"
      class="space-y-4"
      role="status"
      :aria-label="t('admin.dashboard.loading')"
    >
      <div class="grid grid-cols-2 gap-3 xl:grid-cols-4">
        <div
          v-for="item in 4"
          :key="item"
          class="min-h-[106px] animate-pulse rounded-lg border border-border/60 bg-card p-3 sm:min-h-[112px] sm:p-4"
        >
          <div class="flex items-start justify-between gap-4">
            <div class="flex-1 space-y-3">
              <div class="h-3 w-20 rounded bg-muted" />
              <div class="h-7 w-28 max-w-full rounded bg-muted" />
            </div>
            <div class="h-9 w-9 rounded-lg bg-muted" />
          </div>
          <div class="mt-5 h-3 w-32 max-w-full rounded bg-muted" />
        </div>
      </div>
      <div class="grid gap-4 xl:grid-cols-12">
        <div class="h-[430px] animate-pulse rounded-lg border border-border/60 bg-card p-5 xl:col-span-8">
          <div class="h-4 w-28 rounded bg-muted" />
          <div class="mt-4 h-[350px] rounded bg-muted/60" />
        </div>
        <div class="h-[430px] animate-pulse rounded-lg border border-border/60 bg-card p-5 xl:col-span-4">
          <div class="h-4 w-24 rounded bg-muted" />
          <div class="mt-6 space-y-5">
            <div class="h-12 rounded bg-muted/60" />
            <div class="h-12 rounded bg-muted/60" />
            <div class="h-24 rounded bg-muted/60" />
          </div>
        </div>
      </div>
    </section>

    <template v-else-if="adminStatus.authenticated">
      <div
        v-if="metrics.length === 0"
        class="flex flex-col items-center justify-center gap-4 rounded-lg border border-dashed border-destructive/30 bg-destructive/5 px-6 py-16 text-center"
      >
        <p class="text-sm text-muted-foreground">{{ t('admin.dashboard.loadError') }}</p>
        <button
          type="button"
          class="inline-flex items-center gap-1.5 rounded-md bg-primary px-4 py-2 text-sm font-medium text-primary-foreground transition-colors hover:bg-primary/90"
          @click="loadAllData()"
        >
          <RefreshCw class="h-4 w-4" />
          {{ t('admin.dashboard.retry') }}
        </button>
      </div>

      <template v-else-if="metrics.length > 0">
        <section class="grid grid-cols-2 gap-3 xl:grid-cols-4">
          <StatCard
            v-for="card in cards"
            :key="card.key"
            :label="card.label"
            :value="card.value"
            :icon="card.icon"
            :color="card.color"
            :delta-direction="card.deltaDirection"
            :delta-text="card.deltaText"
            :delta-caption="deltaCaption"
            :status-text="card.statusText"
            :clickable="card.clickable"
            :negative-when-up="card.negativeWhenUp"
            @click="handleMetricCardClick(card.key)"
          />
        </section>

        <section class="space-y-1.5 border-y border-border/60 py-2">
          <div class="flex flex-col gap-2 sm:flex-row sm:items-center sm:justify-between">
            <div class="flex min-w-0 flex-wrap items-center gap-x-4 gap-y-1 text-sm">
              <span class="font-medium text-foreground">成本构成</span>
              <span v-for="line in homepageCostLines" :key="line.label" class="text-muted-foreground">{{ line.label }} {{ formatAmount(line.value) }}</span>
            </div>
            <div class="flex shrink-0 flex-col gap-1">
              <div class="flex flex-wrap gap-2">
                <button type="button" class="min-h-11 rounded-md border border-border px-3 text-sm font-medium hover:bg-surface-elevated sm:min-h-9" @click="openAccountCostWorkspace('today', true)">记一笔成本</button>
                <button type="button" class="min-h-11 rounded-md bg-primary px-3 text-sm font-medium text-primary-foreground hover:bg-primary/90 sm:min-h-9" @click="openAccountCostWorkspace('assets')">录入买号</button>
                <button type="button" class="min-h-11 rounded-md border border-border px-3 text-sm font-medium hover:bg-surface-elevated sm:min-h-9" @click="openAccountCostWorkspace('rules', true)">记客户赠送</button>
              </div>
              <p class="text-xs text-muted-foreground">记录客户实付和赠送，只影响本站统计，不会修改主站。</p>
            </div>
          </div>
          <a v-if="costFailures.length" href="#dashboard-attention" class="inline-block text-xs font-medium text-warning underline underline-offset-2">
            {{ t('admin.dashboard.attention.costFailuresLink', { count: costFailures.length }) }}
          </a>
        </section>

        <section class="grid gap-4 xl:grid-cols-12">
          <article class="min-w-0 xl:col-span-8 rounded-lg border border-border/60 bg-card p-4 shadow-sm sm:p-5">
            <div class="flex flex-wrap items-start justify-between gap-4">
              <div>
                <h2 class="text-base font-semibold text-foreground">{{ t('admin.dashboard.performance.title') }}</h2>
                <p class="mt-1 text-sm text-muted-foreground">{{ t('admin.dashboard.performance.subtitle') }}</p>
              </div>
              <div
                class="inline-flex items-center rounded-lg border border-border/60 bg-surface/50 p-1"
                role="group"
                :aria-label="t('admin.dashboard.period.label')"
              >
                <button
                  v-for="item in periods"
                  :key="item"
                  type="button"
                  :aria-pressed="period === item"
                  class="rounded-md px-3 py-1.5 text-xs font-medium transition-colors sm:text-sm"
                  :class="period === item ? 'bg-card text-foreground shadow-sm' : 'text-muted-foreground hover:text-foreground'"
                  @click="period = item"
                >
                  {{ t(`admin.dashboard.period.${item}`) }}
                </button>
              </div>
            </div>

            <dl class="mt-3 grid grid-cols-3 divide-x divide-border/60 border-y border-border/60 py-3">
              <div class="min-w-0 px-2 first:pl-0 sm:px-4">
                <dt class="truncate text-xs text-muted-foreground">{{ t('admin.dashboard.performance.periodRevenue') }}</dt>
                <dd class="mt-1 truncate text-sm font-semibold tabular-nums text-foreground sm:text-base">{{ formatAmount(periodTotals.revenue) }}</dd>
              </div>
              <div class="min-w-0 px-2 sm:px-4">
                <dt class="truncate text-xs text-muted-foreground">{{ periodCostLabel }}</dt>
                <dd class="mt-1 truncate text-sm font-semibold tabular-nums text-foreground sm:text-base">{{ formatAmount(periodTotals.cost) }}</dd>
              </div>
              <div class="min-w-0 px-2 pr-0 sm:px-4 sm:pr-0">
                <dt class="truncate text-xs text-muted-foreground">{{ periodProfitLabel }}</dt>
                <dd class="mt-1 truncate text-sm font-semibold tabular-nums text-signal sm:text-base">{{ formatAmount(periodTotals.profit) }}</dd>
              </div>
            </dl>

            <div class="mt-3 h-[270px] sm:h-[310px]">
              <DashboardEChart
                :option="performanceChartOption"
                :accessible-label="t('admin.dashboard.performance.chartAria')"
              />
            </div>
          </article>

          <aside class="min-w-0 xl:col-span-4 rounded-lg border border-border/60 bg-card p-4 shadow-sm sm:p-5">
            <div class="flex items-center justify-between gap-3">
              <div>
                <h2 class="text-base font-semibold text-foreground">{{ t('admin.dashboard.capital.title') }}</h2>
                <p class="mt-1 text-sm text-muted-foreground">{{ t('admin.dashboard.capital.subtitle') }}</p>
              </div>
              <Landmark class="h-5 w-5 shrink-0 text-primary" />
            </div>

            <div class="mt-4 divide-y divide-border/60 border-y border-border/60">
              <button type="button" class="flex w-full items-center justify-between gap-4 py-3 text-left" @click="openBalanceFilter">
                <span class="text-sm text-muted-foreground">{{ t('admin.dashboard.capital.siteBalance') }}</span>
                <span class="font-semibold tabular-nums text-foreground">{{ formatAmount(siteBalance) }}</span>
              </button>
              <button type="button" class="flex w-full items-center justify-between gap-4 py-3 text-left" @click="openUpstreamBalanceBreakdown">
                <span class="text-sm text-muted-foreground">{{ t('admin.dashboard.capital.upstreamBalance') }}</span>
                <span class="font-semibold tabular-nums text-foreground">{{ formatAmount(upstreamBalance) }}</span>
              </button>
            </div>

            <div class="mt-4">
              <div class="flex items-end justify-between gap-3">
                <span class="text-sm text-muted-foreground">{{ t('admin.dashboard.capital.coverage') }}</span>
                <span class="text-xl font-semibold tabular-nums text-foreground">
                  {{ coverageRatio == null ? t('admin.dashboard.common.unavailable') : percentFormatter.format(coverageRatio / 100) }}
                </span>
              </div>
              <div class="mt-2 h-2 overflow-hidden rounded-full bg-muted">
                <div class="h-full rounded-full transition-[width]" :class="coverageTone" :style="{ width: coverageWidth }" />
              </div>
              <p class="mt-2 text-xs leading-5 text-muted-foreground">{{ t('admin.dashboard.capital.coverageHint') }}</p>
            </div>

            <div class="mt-4 flex items-center justify-between border-t border-border/60 pt-3">
              <div>
                <p class="text-sm text-muted-foreground">{{ t('admin.dashboard.capital.runway') }}</p>
                <p class="mt-1 text-xs text-muted-foreground">{{ t('admin.dashboard.capital.runwayHint') }}</p>
              </div>
              <div class="flex items-center gap-2 text-foreground">
                <Clock3 class="h-4 w-4 text-muted-foreground" />
                <span class="text-xl font-semibold tabular-nums">
                  {{ runwayDays == null ? t('admin.dashboard.common.unavailable') : t('admin.dashboard.capital.runwayValue', { value: numberFormatter.format(runwayDays) }) }}
                </span>
              </div>
            </div>
          </aside>
        </section>

        <section class="dashboard-columns">
          <div class="dashboard-columns__grid">
            <article class="min-w-0 self-start rounded-lg border border-border/60 bg-card p-3 shadow-sm sm:p-3.5" data-testid="dashboard-profit-panel">
              <h2 class="text-base font-semibold text-foreground">{{ t('admin.dashboard.groups.profit.tableTitle') }}</h2>
              <GroupProfitBreakdown
                :workspace-id="workspaceID"
                :response="groupProfit"
                :view="groupProfitView"
                :failure-reason="groupProfitFailure"
                :loading="groupProfitLoading"
                @retry="loadGroupProfit"
              />
            </article>

            <div class="min-w-0 space-y-3 sm:space-y-4" data-testid="dashboard-right-column">
              <article class="min-w-0 rounded-lg border border-border/60 bg-card p-4 shadow-sm" data-testid="dashboard-group-chart">
                <header class="flex flex-wrap items-start justify-between gap-2">
                  <div>
                    <h2 class="text-base font-semibold text-foreground">{{ t('admin.dashboard.groups.title') }}</h2>
                    <p class="mt-1 text-xs text-muted-foreground">{{ t('admin.dashboard.groups.chartSwitchHelp') }}</p>
                  </div>
                  <div class="inline-flex items-center rounded-lg border border-border/60 bg-surface/50 p-1" role="group" :aria-label="t('admin.dashboard.groups.modeLabel')">
                    <button
                      v-for="mode in groupMetricModes"
                      :key="mode"
                      type="button"
                      :data-mode="mode"
                      :aria-pressed="groupMetricMode === mode"
                      class="rounded-md px-3 py-1.5 text-xs font-medium transition-colors sm:text-sm"
                      :class="groupMetricMode === mode ? 'bg-card text-foreground shadow-sm' : 'text-muted-foreground hover:text-foreground'"
                      @click="groupMetricMode = mode"
                    >
                      {{ mode === 'profit' ? t('admin.dashboard.groups.modeProfit') : t('admin.dashboard.groups.modeRevenue') }}
                    </button>
                  </div>
                </header>
                <div class="mt-1 flex flex-wrap items-center justify-between gap-x-2">
                  <p v-if="!showGroupProfit" class="text-xs text-muted-foreground">{{ t('admin.dashboard.groups.subtitleRevenue') }}</p>
                  <button
                    type="button"
                    class="ml-auto inline-flex items-center gap-1.5 rounded-md px-2.5 py-1.5 text-sm font-medium text-primary transition-colors hover:bg-primary/10"
                    @click="openGroupList"
                  >
                    <Layers3 class="h-4 w-4" />
                    {{ t('admin.dashboard.groups.total', { count: groupCount ?? 0 }) }}
                  </button>
                </div>

                <p v-if="groupFallbackText" class="mt-2 text-xs text-warning">{{ groupFallbackText }}</p>
                <div v-if="activeGroupLoading && !activeGroupData" class="flex h-[280px] items-center justify-center text-muted-foreground">
                  <Loader2 class="h-5 w-5 animate-spin" />
                </div>
                <div v-else-if="activeGroupLoadError && !activeGroupData" class="flex h-[280px] flex-col items-center justify-center gap-3 text-center text-sm text-muted-foreground">
                  <AlertTriangle class="h-5 w-5 text-warning" />
                  <span>{{ showGroupProfit ? t('admin.dashboard.groups.profitChartUnavailable') : t('admin.dashboard.groups.loadError') }}</span>
                  <button v-if="!showGroupProfit" type="button" class="font-medium text-primary hover:underline" @click="loadOperationalData">
                    {{ t('admin.dashboard.retry') }}
                  </button>
                </div>
                <div v-else-if="groupChartBars.length" class="mt-2 h-[280px]">
                  <DashboardEChart
                    :option="groupChartOption"
                    :accessible-label="showGroupProfit ? t('admin.dashboard.groups.chartAriaProfit') : t('admin.dashboard.groups.chartAriaRevenue')"
                  />
                </div>
                <div v-else class="flex h-[280px] items-center justify-center text-sm text-muted-foreground" :data-testid="showGroupProfit ? 'group-profit-no-rows' : undefined">
                  {{ showGroupProfit ? t('admin.dashboard.groups.profit.empty') : t('admin.dashboard.groups.empty') }}
                </div>
                <p v-if="showGroupProfit && groupChartBars.length" class="border-t border-border/60 pt-3 text-xs text-muted-foreground">
                  {{ t('admin.dashboard.groups.profit.chartNote') }}
                </p>
                <div v-else-if="!showGroupProfit" class="flex flex-wrap items-center justify-between gap-2 border-t border-border/60 pt-3 text-sm">
                  <span class="text-muted-foreground">{{ t('admin.dashboard.groups.topThreeRevenueShare') }}</span>
                  <span class="font-semibold tabular-nums text-foreground">
                    {{ groupConcentration == null ? t('admin.dashboard.common.unavailable') : percentFormatter.format(groupConcentration) }}
                  </span>
                </div>
              </article>

              <aside
                id="dashboard-attention"
                tabindex="-1"
                class="min-w-0 rounded-lg border border-border/60 bg-card p-3 shadow-sm sm:p-4"
              >
                <div class="flex items-start justify-between gap-3">
                  <div>
                    <h2 class="text-base font-semibold text-foreground">{{ t('admin.dashboard.attention.title') }}</h2>
                    <p class="mt-1 text-sm text-muted-foreground">{{ t('admin.dashboard.attention.subtitle') }}</p>
                  </div>
                  <button
                    type="button"
                    class="rounded-md p-2 text-muted-foreground transition-colors hover:bg-muted hover:text-foreground disabled:opacity-50"
                    :disabled="operationalLoading"
                    :title="t('admin.dashboard.attention.refresh')"
                    :aria-label="t('admin.dashboard.attention.refresh')"
                    @click="loadOperationalData"
                  >
                    <RefreshCw class="h-4 w-4" :class="{ 'animate-spin': operationalLoading }" />
                  </button>
                </div>

                <div v-if="operationalLoading && !healthSummary && !balanceBreakdown" class="flex min-h-12 items-center justify-center text-muted-foreground">
                  <Loader2 class="h-5 w-5 animate-spin" />
                </div>
                <div v-else-if="attentionItems.length > 0" class="mt-2 divide-y divide-border/60 border-y border-border/60">
                  <button
                    v-for="item in attentionItems"
                    :key="item.key"
                    type="button"
                    class="flex w-full items-center gap-3 py-2.5 text-left transition-colors hover:bg-muted/40"
                    @click="router.push({ name: item.routeName })"
                  >
                    <span :class="['flex h-9 w-9 shrink-0 items-center justify-center rounded-lg', item.tone]">
                      <component :is="item.icon" class="h-4 w-4" />
                    </span>
                    <span class="min-w-0 flex-1">
                      <span class="flex items-center gap-2">
                        <span class="truncate text-sm font-medium text-foreground">{{ item.title }}</span>
                        <span class="rounded-full bg-muted px-2 py-0.5 text-xs font-semibold tabular-nums text-foreground">{{ item.count }}</span>
                      </span>
                      <span class="mt-1 block text-xs leading-5 text-muted-foreground">{{ item.description }}</span>
                    </span>
                    <ArrowRight class="h-4 w-4 shrink-0 text-muted-foreground" />
                  </button>
                </div>
                <div v-else-if="attentionDataUnavailable" class="mt-2 flex items-start gap-2">
                  <AlertTriangle class="mt-0.5 h-4 w-4 shrink-0 text-warning" />
                  <div>
                    <h3 class="text-sm font-semibold">{{ t('admin.dashboard.attention.unavailableTitle') }}</h3>
                    <p class="mt-1 text-xs text-muted-foreground">{{ t('admin.dashboard.attention.unavailableDescription') }}</p>
                    <button type="button" class="mt-1 text-sm font-medium text-primary underline" @click="loadOperationalData">
                      {{ t('admin.dashboard.retry') }}
                    </button>
                  </div>
                </div>
                <p v-else-if="!costFailures.length && !operationalLoadError" class="mt-2 flex items-center gap-2 text-sm text-muted-foreground">
                  <CircleCheckBig class="h-4 w-4 text-signal" />
                  {{ t('admin.dashboard.attention.allClearTitle') }}
                </p>

                <div v-if="costFailures.length" class="mt-3 border-t border-border/60 pt-2" data-testid="dashboard-cost-failures">
                  <ul class="space-y-1 text-xs text-warning">
                    <li v-for="(failure, index) in costFailures" :key="index" class="break-words">
                      {{ failure.siteName }}：{{ failure.errorDetail || costFailureText(failure.reason) }}
                    </li>
                  </ul>
                  <button type="button" class="mt-1 text-xs font-medium text-primary underline" :disabled="isRefreshingData" @click="loadAllData()">
                    {{ t('admin.dashboard.dataStatus.refresh') }}
                  </button>
                </div>

                <div class="mt-2 flex flex-wrap items-center justify-between gap-2 border-t border-border/60 pt-2 text-xs text-muted-foreground">
                  <span>{{ t('admin.dashboard.attention.lastProbe', { time: lastProbeLabel }) }}</span>
                  <span v-if="operationalLoadError" class="text-destructive">{{ t('admin.dashboard.attention.partialLoadError') }}</span>
                </div>
              </aside>

              <GroupProfitIssues
                v-if="groupProfitView"
                :response="groupProfit"
                :view="groupProfitView"
                :failure-reason="groupProfitFailure"
              />
            </div>
          </div>
        </section>
      </template>
    </template>

    <div
      v-else-if="!adminModalOpen"
      class="flex flex-col items-center justify-center gap-4 rounded-lg border border-dashed border-border/60 bg-card/40 px-6 py-16 text-center"
    >
      <div class="flex h-14 w-14 items-center justify-center rounded-full bg-muted text-muted-foreground">
        <Lock class="h-6 w-6" />
      </div>
      <div class="space-y-1.5">
        <h2 class="text-lg font-semibold text-foreground">{{ t('admin.dashboard.adminAuth.dataLocked.title') }}</h2>
        <p class="max-w-md text-sm text-muted-foreground">{{ t('admin.dashboard.adminAuth.dataLocked.description') }}</p>
      </div>
      <button
        type="button"
        class="inline-flex items-center gap-1.5 rounded-md bg-primary px-4 py-2 text-sm font-medium text-primary-foreground transition-colors hover:bg-primary/90"
        @click="openAdminModal"
      >
        <ShieldCheck class="h-4 w-4" />
        {{ t('admin.dashboard.adminAuth.login') }}
      </button>
    </div>

    <MarginChange />

    <OperatingInsights />

    <AccountCostWorkspace
      :open="accountCostWorkspaceOpen"
      :business-date="liveData?.date ?? ''"
      :direct-cost="displayedTodayCost"
      :operating-cost="liveData?.operatingCost ?? null"
      :adjusted-net-profit="liveData?.adjustedNetProfit ?? null"
			:today-revenue="displayedTodayRevenue"
			:profit-margin="profitMarginState.mode === 'exact' ? profitMarginState.value : null"
      :summary="liveData?.additionalCosts"
      :initial-tab="accountCostInitialTab"
      :open-cost-form="accountCostOpenForm"
      :workspace-id="workspaceID"
      @close="closeAccountCostWorkspace"
			@open-upstream-details="openUpstreamDetailsFromAccountCost"
      @updated="handleAccountCostUpdated"
    />
    <AdminLoginModal
      :open="adminModalOpen"
      :submitting="adminSubmitting"
      :error-key="adminErrorKey"
      :initial-value="adminLoginInitialValue"
      @submit="submitAdminLogin"
      @close="closeAdminModal"
    />
    <BalanceFilterModal
      :open="balanceFilterOpen"
      :platform="balanceFilterPlatform"
      @close="closeBalanceFilter"
      @saved="onBalanceFilterSaved"
    />
    <GroupUsageTodayModal :open="groupUsageTodayOpen" @close="closeGroupUsageToday" />
    <UpstreamKeyUsageTodayModal :open="upstreamKeyUsageTodayOpen" @close="closeUpstreamKeyUsageToday" />
    <UpstreamBalanceBreakdownModal :open="upstreamBalanceBreakdownOpen" @close="closeUpstreamBalanceBreakdown" />
    <!-- 每日明细面板 -->
    <div
      v-if="dailyStatsPanelOpen"
      class="fixed inset-0 z-50 flex items-center justify-center bg-black/50"
      @click.self="closeDailyStatsPanel"
    >
      <div role="dialog" aria-modal="true" :aria-label="t('admin.dashboard.dailyStats.title')" class="bg-background rounded-xl shadow-2xl w-full max-w-4xl max-h-[85vh] overflow-hidden flex flex-col mx-4">
        <div class="flex items-center justify-between px-5 py-4 border-b border-border">
          <h2 class="text-base font-semibold">{{ t('admin.dashboard.dailyStats.title') }}</h2>
          <button class="text-muted-foreground hover:text-foreground" aria-label="关闭" @click="closeDailyStatsPanel">✕</button>
        </div>
        <div class="p-5 overflow-y-auto flex-1">
          <DailyStatsPanel />
        </div>
      </div>
    </div>
  </div>
</template>

<style scoped>
.dashboard-columns {
  container-type: inline-size;
}

.dashboard-columns__grid {
  display: grid;
  gap: 0.75rem;
  align-items: start;
}

@container (min-width: 960px) {
  .dashboard-columns__grid {
    grid-template-columns: minmax(550px, 1.08fr) minmax(0, 1fr);
    gap: 1rem;
  }
}
</style>
