// @vitest-environment jsdom

import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import DashboardView from '@/modules/admin/views/DashboardView.vue'
import { ReadFailure } from '@/modules/admin/api/timedRead'
import { authUnauthorizedErrorKey } from '@/modules/auth/api/auth'
import { t } from '@/locales'
import { profitIssue, profitResponse } from './fixtures/groupProfit'

const harness = vi.hoisted(() => ({
  getDashboardMetrics: vi.fn(),
  getDashboardTrends: vi.fn(),
  getGroupProfitToday: vi.fn(),
  getGroupUsageToday: vi.fn(),
  getUpstreamBalanceBreakdown: vi.fn(),
  getConnectionHealthStoredSummary: vi.fn(),
  account: undefined as undefined | { value: { id: string; displayName: string } | null },
  snapshot: vi.fn(),
  saveSnapshot: vi.fn(),
  updateSnapshot: vi.fn(),
  checkStatus: vi.fn(),
}))

vi.mock('vue-router', () => ({ useRouter: () => ({ push: vi.fn() }) }))
vi.mock('@vueuse/core', async () => {
  const { ref } = await import('vue')
  return { useMediaQuery: () => ref(false) }
})
vi.mock('@/modules/admin/composables/useDashboardAdmin', async () => {
  const { ref } = await import('vue')
  return {
    useDashboardAdmin: () => ({
      status: ref({ authenticated: true, identity: 'admin@example.com', authMethod: 'admin_key' }),
      isModalOpen: ref(false), isSubmitting: ref(false), isRefreshingCredentials: ref(false), errorKey: ref(null),
      checkStatus: harness.checkStatus, submitLogin: vi.fn(), updateAdminCredentials: vi.fn(), openModal: vi.fn(), closeModal: vi.fn(),
    }),
  }
})
vi.mock('@/modules/admin/composables/useAdminAccounts', async () => {
  const { ref } = await import('vue')
  harness.account = ref({ id: 'workspace-a', displayName: '工作区 A' })
  return { useAdminAccounts: () => ({ currentAccount: harness.account, isSwitching: ref(false) }) }
})
vi.mock('@/modules/admin/composables/useDashboardMetrics', async () => {
  const { ref } = await import('vue')
  return {
    useDashboardMetrics: () => {
      const metrics = ref<Array<Record<string, unknown>>>([])
      const liveData = ref<Record<string, any> | null>(null)
      const applyRawData = (live: Record<string, any>) => {
        liveData.value = live
        const points = (previous: number | null, current: number | null) => ({
          week: [{ label: '8/21', value: previous, date: '2026-08-21' }, { label: '8/22', value: current, date: '2026-08-22' }],
          month: [{ label: '8/21', value: previous, date: '2026-08-21' }, { label: '8/22', value: current, date: '2026-08-22' }],
        })
        metrics.value = [
          { key: 'todayProfit', color: 'primary', current: live.todayProfit, series: points(100, live.todayProfit) },
          { key: 'siteBalance', color: 'accent', current: live.siteBalance, series: points(490, live.siteBalance) },
          { key: 'todayPurchase', color: 'warning', current: live.operatingCost, series: points(45, live.operatingCost) },
          { key: 'netProfit', color: 'signal', current: live.adjustedNetProfit, series: points(55, live.adjustedNetProfit) },
          { key: 'upstreamBalance', color: 'primary', current: live.upstreamBalance, series: points(190, live.upstreamBalance) },
        ]
      }
      return { metrics, liveData, applyRawData }
    },
  }
})
vi.mock('@/modules/admin/composables/useDashboardChartTheme', async () => {
  const { ref } = await import('vue')
  return { useDashboardChartTheme: () => ({ theme: ref({ foreground: '#111', muted: '#666', border: '#ddd', card: '#fff', primary: '#25a', signal: '#284', warning: '#a70', destructive: '#a22' }) }) }
})
vi.mock('@/modules/admin/composables/useDashboardDataCache', () => ({
  getDashboardDataSnapshot: harness.snapshot,
  saveDashboardDataSnapshot: harness.saveSnapshot,
  updateDashboardOperationalSnapshot: harness.updateSnapshot,
}))
vi.mock('@/modules/admin/api/dashboardAdmin', () => ({
  getDashboardMetrics: harness.getDashboardMetrics,
  getDashboardTrends: harness.getDashboardTrends,
  getGroupProfitToday: harness.getGroupProfitToday,
  getGroupUsageToday: harness.getGroupUsageToday,
  getUpstreamBalanceBreakdown: harness.getUpstreamBalanceBreakdown,
  refreshAccountStats: vi.fn(),
  createAccountBatch: vi.fn(), createAccountEvent: vi.fn(), createAdditionalCost: vi.fn(), getAdditionalCost: vi.fn(), updateAdditionalCost: vi.fn(), getAccountAsset: vi.fn(),
  getRechargeFeeRate: vi.fn(async () => ({ id: 'rate', effectiveDate: '2026-08-22', rate: 0, createdAt: '2026-08-22T00:00:00Z' })),
  listRechargeFeeRateHistory: vi.fn(async () => ({ items: [] })), listRevenueDiscountRates: vi.fn(async () => ({ items: [] })),
  getGiftLedger: vi.fn(async () => ({ supported: true, statusAvailable: true, statusError: '', today: '2026-08-22', customers: [] })),
  listAccountAssets: vi.fn(async () => ({ items: [] })), listAccountCostLedger: vi.fn(async () => ({ items: [] })), replaceAccountLink: vi.fn(), saveRechargeFeeRate: vi.fn(),
}))
vi.mock('@/modules/admin/api/mySites', () => ({ listRealConnections: vi.fn(async () => ({ items: [] })) }))
vi.mock('@/modules/admin/api/connectionHealth', () => ({ getConnectionHealthStoredSummary: harness.getConnectionHealthStoredSummary }))

const liveMetrics = {
  date: '2026-08-22', timezone: 'Asia/Singapore', todayProfit: 120, siteBalance: 500, todayPurchase: 40, netProfit: 80, upstreamBalance: 200, groupCount: 2,
  operatingCost: 50, adjustedNetProfit: 70, adjustedProfitMargin: 58.333,
  costQuality: { mode: 'exact', complete: true, confirmedCost: 40, expectedSites: 1, collectedSites: 1, failedSites: 0 },
  additionalCosts: { rechargeFee: 2, accountPurchase: 10, accountRefund: -2, replacementDeduction: 5, promotion: 1, fixed: 3, adjustment: 1, total: 15, available: true },
}

interface Deferred<T> { promise: Promise<T>; resolve: (value: T) => void; reject: (error: unknown) => void }
const deferred = <T,>(): Deferred<T> => {
  let resolve!: (value: T) => void
  let reject!: (error: unknown) => void
  const promise = new Promise<T>((res, rej) => { resolve = res; reject = rej })
  return { promise, resolve, reject }
}

const mounted: VueWrapper[] = []
const mountDashboard = async () => {
  const wrapper = mount(DashboardView, {
    global: { stubs: { Teleport: true, AdminLoginModal: true, BalanceFilterModal: true, DashboardEChart: true, GroupUsageTodayModal: true, UpstreamBalanceBreakdownModal: true, UpstreamKeyUsageTodayModal: true, DailyStatsPanel: true, AccountCostWorkspace: true } },
  })
  mounted.push(wrapper)
  await flushPromises()
  return wrapper
}
const refreshProfit = async (wrapper: VueWrapper) => {
  await wrapper.get(`button[aria-label="${t('admin.dashboard.attention.refresh')}"]`).trigger('click')
  await flushPromises()
}
const clickRetry = async (wrapper: VueWrapper) => {
  await wrapper.get('[data-testid="group-profit-retry"]').trigger('click')
  await flushPromises()
}
const groupIds = (wrapper: VueWrapper) => wrapper.findAll('tr[data-group-id]').map(row => row.attributes('data-group-id'))
const oneGroup = (id: string, revenue: number) => profitResponse({
  groups: [{ groupId: id, groupName: `分组${id}`, revenue, cost: 0, profit: revenue, accounts: [], otherRevenue: revenue }], issues: [],
})

beforeEach(() => {
  vi.clearAllMocks()
  window.localStorage.clear()
  harness.account!.value = { id: 'workspace-a', displayName: '工作区 A' }
  harness.snapshot.mockReturnValue(null)
  harness.checkStatus.mockReset().mockResolvedValue(undefined)
  harness.getDashboardMetrics.mockReset().mockResolvedValue(liveMetrics)
  harness.getDashboardTrends.mockReset().mockResolvedValue({ points: [] })
  harness.getGroupProfitToday.mockReset().mockResolvedValue(profitResponse())
  harness.getGroupUsageToday.mockReset().mockResolvedValue({ groups: [] })
  harness.getUpstreamBalanceBreakdown.mockReset().mockResolvedValue({ sites: [] })
  harness.getConnectionHealthStoredSummary.mockReset().mockResolvedValue(null)
})
afterEach(() => {
  for (const wrapper of mounted.splice(0)) wrapper.unmount()
  document.body.innerHTML = ''
})

describe('group profit table on the dashboard', () => {
  it('puts performance and capital first, and switches the one group chart without hiding the profit detail or refetching', async () => {
    harness.getGroupProfitToday.mockResolvedValue(profitResponse({
      groups: [{ groupId: '1', groupName: '利润分组', revenue: 100, cost: 60, profit: 40, otherRevenue: 25, accounts: [{ accountId: '10', accountName: '账号十', revenue: 75, cost: 60 }] }],
    }))
    harness.getGroupUsageToday.mockResolvedValue({
      groups: [{ groupName: '营收分组', todayRevenue: 200 }],
      totalRevenue: 200,
    })
    const wrapper = await mountDashboard()
    const titles = wrapper.findAll('h2').map(heading => heading.text())
    expect(titles.indexOf('经营表现')).toBeGreaterThanOrEqual(0)
    expect(titles.indexOf('经营表现')).toBeLessThan(titles.indexOf('资金安全'))
    expect(titles.indexOf('资金安全')).toBeLessThan(titles.indexOf('今日分组利润明细'))
    expect(titles.indexOf('今日分组利润明细')).toBeLessThan(titles.indexOf('分组贡献'))
    expect(titles.indexOf('需要关注')).toBeGreaterThan(titles.indexOf('分组贡献'))
    expect(titles.indexOf('登记提醒（0）')).toBeGreaterThan(titles.indexOf('需要关注'))
    expect(titles.indexOf('利润率为什么变了')).toBeGreaterThan(titles.indexOf('登记提醒（0）'))
    const right = wrapper.get('[data-testid="dashboard-right-column"]')
    expect(Array.from(right.element.children).map(el => el.getAttribute('data-testid') ?? el.id)).toEqual([
      'dashboard-group-chart', 'dashboard-attention', 'group-profit-issues',
    ])
    expect(wrapper.get('[data-testid="dashboard-profit-panel"]').find('[data-testid="group-profit-issues"]').exists()).toBe(false)


    const details = wrapper.get('[data-testid="dashboard-profit-panel"]')
    const panel = wrapper.get('[data-testid="dashboard-group-chart"]')
    const chart = () => panel.findAllComponents({ name: 'DashboardEChart' })
    const profit = panel.get('button[data-mode="profit"]')
    const revenue = panel.get('button[data-mode="revenue"]')
    expect(profit.attributes('aria-pressed')).toBe('true')
    expect(revenue.attributes('aria-pressed')).toBe('false')
    expect(chart()).toHaveLength(1)
    expect(chart()[0].props('accessibleLabel')).toBe(t('admin.dashboard.groups.chartAriaProfit'))
    expect(chart()[0].props('option').yAxis.data).toEqual(['利润分组（待核）'])
    expect(chart()[0].props('option').xAxis.axisLabel.formatter(-0.02)).toBe('-0.02')
    expect(chart()[0].props('option').xAxis.axisLabel.formatter(0.03)).toBe('0.03')
    expect(panel.text()).not.toContain('前三分组营收占比')
    await details.get('[data-group-id="1"] button').trigger('click')

    await revenue.trigger('click')
    expect(profit.attributes('aria-pressed')).toBe('false')
    expect(revenue.attributes('aria-pressed')).toBe('true')
    expect(chart()).toHaveLength(1)
    expect(chart()[0].props('accessibleLabel')).toBe(t('admin.dashboard.groups.chartAriaRevenue'))
    expect(chart()[0].props('option').yAxis.data).toEqual(['营收分组'])
    expect(chart()[0].props('option').xAxis.axisLabel.formatter(1.23)).toBe('1.2')
    expect(panel.text()).toContain('前三分组营收占比')
    expect(details.get('[data-testid="group-profit-account"]').text()).toContain('账号十')

    await profit.trigger('click')
    expect(profit.attributes('aria-pressed')).toBe('true')
    expect(chart()).toHaveLength(1)
    expect(chart()[0].props('option').yAxis.data).toEqual(['利润分组（待核）'])
    expect(harness.getGroupProfitToday).toHaveBeenCalledTimes(1)
    expect(harness.getGroupUsageToday).toHaveBeenCalledTimes(1)
  })

  it('lists every group with revenue, allocated cost, profit and margin, and passes an abort signal', async () => {
    const wrapper = await mountDashboard()
    expect(harness.getGroupProfitToday).toHaveBeenCalledWith(expect.any(AbortSignal))
    expect(groupIds(wrapper)).toEqual(['1', '2']) // 按利润从高到低；利润相同时保持后端顺序
    const second = wrapper.get('[data-group-id="2"]').text()
    expect(second).toContain('分组二')
    expect(second).toContain('40.00')
    expect(second).toContain('待核')
    expect(second).not.toContain('100.0%')
    expect(wrapper.get('[data-testid="group-profit-table"]').text()).toContain('分摊成本')
    expect(wrapper.text()).not.toContain('未纳入分组利润核算')
  })

  it('expands a group to show the accounts that got cost and a signed "other accounts" row, which may be negative', async () => {
    harness.getGroupProfitToday.mockResolvedValue(profitResponse({
      groups: [{ groupId: '1', groupName: '分组一', revenue: 100, cost: 60, profit: 40, otherRevenue: -12.5, accounts: [{ accountId: '10', accountName: '账号十', revenue: 112.5, cost: 60 }] }],
    }))
    const wrapper = await mountDashboard()
    expect(wrapper.find('[data-testid="group-profit-account"]').exists()).toBe(false)
    await wrapper.get('[data-group-id="1"] button').trigger('click')
    expect(wrapper.get('[data-testid="group-profit-account"]').text()).toContain('账号十')
    const other = wrapper.get('[data-testid="group-profit-other-accounts"]')
    expect(other.text()).toContain('其他账号')
    expect(other.text()).toContain('-12.50')
    expect(other.get('td:nth-child(2)').classes()).toContain('text-destructive')
    expect(other.findAll('td').slice(2).map(cell => cell.text())).toEqual(['', '', ''])
    expect(wrapper.text()).toContain('可能是负数')
    await wrapper.get('[data-group-id="1"] button').trigger('click')
    expect(wrapper.find('[data-testid="group-profit-account"]').exists()).toBe(false)
  })

  it('does not flag estimated costs or compare an account to revenue without a cost', async () => {
    harness.getGroupProfitToday.mockResolvedValue(profitResponse({
      issues: [profitIssue({ kind: 'group_cost_pending', siteName: 'aimoniker', amount: 68.59254, reason: '上游分组有多把 Key' })],
      groups: [
        {
          groupId: '1', groupName: '特惠', revenue: 1.961205264, cost: 6.830411954, profit: -4.86920669,
          otherRevenue: 0, accounts: [
            { accountId: '10', accountName: '估算账号', revenue: 1.961205264, cost: 6.830411954, estimated: true },
          ],
        },
        {
          groupId: '2', groupName: 'Astra', revenue: 140.723192523, cost: 9.808822468, profit: 130.914370055,
          otherRevenue: 114.326774198, accounts: [
            { accountId: '11', accountName: '已分配账号', revenue: 24.213664524, cost: 8.889774861 },
            { accountId: '12', accountName: '另一账号', revenue: 2.182753801, cost: 0.919047607 },
          ],
        },
      ],
    }))
    const wrapper = await mountDashboard()
    await wrapper.get('[data-testid="group-profit-toggle-all"]').trigger('click')
    const rows = wrapper.findAll('[data-testid="group-profit-account"]')
    expect(rows).toHaveLength(3)
    expect(rows.every(row => !row.classes().includes('text-destructive'))).toBe(true)
    expect(wrapper.get('[data-group-id="1"]').text()).toContain('估算')
    expect(rows.find(row => row.text().includes('估算账号'))?.text()).toContain('估算账号 估算')
    expect(wrapper.get('[data-group-id="1"] td:nth-child(4)').classes()).not.toContain('text-destructive')
    expect(wrapper.get('[data-issue-kind="group_cost_pending"]').text()).toContain('68.59')
    expect(wrapper.get('[data-group-id="2"]').text()).toContain('待核')
    expect(wrapper.get('[data-group-id="2"] td:last-child').text()).toBe('—')
  })

  it('shows account profit and margin, highlighting a margin at least ten points below its group and negative amounts', async () => {
    const accounts = [
      { accountId: '1', accountName: '偏低', revenue: 100, cost: 80 },
      { accountId: '2', accountName: '正好达线', revenue: 100, cost: 46 },
      { accountId: '3', accountName: '略高于线', revenue: 100, cost: 45.99 },
      { accountId: '4', accountName: '负营收', revenue: -5, cost: 4 },
      { accountId: '5', accountName: '零营收', revenue: 0, cost: 5 },
      { accountId: '6', accountName: '完整成本', revenue: 307.75, cost: 36 },
    ]
    harness.getGroupProfitToday.mockResolvedValue(profitResponse({
      groups: [{ groupId: '1', groupName: '分组一', revenue: 602.75, cost: 216.99, profit: 385.76, otherRevenue: 0, accounts }],
    }))
    const wrapper = await mountDashboard()
    await wrapper.get('[data-group-id="1"] button').trigger('click')
    const rows = wrapper.findAll('[data-testid="group-profit-account"]')
    expect(rows.map(row => row.findAll('td').map(cell => cell.text()))).toEqual([
      ['偏低', '100.00', '80.00', '20.00', '20.0%'],
      ['正好达线', '100.00', '46.00', '54.00', '54.0%'],
      ['略高于线', '100.00', '45.99', '54.01', '54.0%'],
      ['负营收', '-5.00', '4.00', '-9.00', '—'],
      ['零营收', '0.00', '5.00', '-5.00', '—'],
      ['完整成本', '307.75', '36.00', '271.75', '88.3%'],
    ])
    expect(rows.map(row => row.classes().includes('text-destructive'))).toEqual([true, true, false, true, true, false])
    const group = wrapper.get('[data-group-id="1"]')
    expect(group.get('button').classes()).toContain('text-destructive')
    expect(group.get('button').text()).toContain('4 个账号需关注')
    expect(group.get('td:nth-child(4)').classes()).not.toContain('text-destructive')
    expect(wrapper.text()).toContain('低至少 10 个百分点')
  })

  it.each([
    { revenue: 50, costA: 164, costB: 154, boundaryLabel: '-228.0%', aboveLabel: '-208.0%' },
    { revenue: 10, costA: 41, costB: 39, boundaryLabel: '-310.0%', aboveLabel: '-290.0%' },
  ])('includes the ten-point boundary at $boundaryLabel for a group with negative margin', async ({ revenue, costA, costB, boundaryLabel, aboveLabel }) => {
    const accounts = [
      { accountId: '1', accountName: '刚好达线', revenue, cost: costA },
      { accountId: '2', accountName: '高于线', revenue, cost: costB },
    ]
    const groupRevenue = revenue * 2
    const groupCost = costA + costB
    harness.getGroupProfitToday.mockResolvedValue(profitResponse({
      groups: [{ groupId: '1', groupName: '亏损分组', revenue: groupRevenue, cost: groupCost, profit: groupRevenue - groupCost, otherRevenue: 0, accounts }],
    }))
    const wrapper = await mountDashboard()
    await wrapper.get('[data-group-id="1"] button').trigger('click')
    const [atThreshold, aboveThreshold] = wrapper.findAll('[data-testid="group-profit-account"]')
    expect(atThreshold.get('td:last-child').text()).toBe(boundaryLabel)
    expect(atThreshold.classes()).toContain('text-destructive')
    expect(aboveThreshold.get('td:last-child').text()).toBe(aboveLabel)
    expect(aboveThreshold.classes()).toContain('text-destructive') // 虽然高于低毛利线，但亏损金额仍触发整行提醒。
  })

  it('uses the amounts as displayed for the alert minimum and suppresses small negative amounts', async () => {
    const accounts = [
      { accountId: '1', accountName: '小额亏损', revenue: 0.1, cost: 0.41 },
      { accountId: '2', accountName: '显示一块', revenue: -0.4, cost: 1.004 },
      { accountId: '3', accountName: '显示一块零一分', revenue: 0.2, cost: 1.005 },
      { accountId: '4', accountName: '负营收超过一块', revenue: -1.01, cost: 0.3 },
    ]
    harness.getGroupProfitToday.mockResolvedValue(profitResponse({
      groups: [{ groupId: '1', groupName: '分组一', revenue: 100, cost: 36, profit: 64, otherRevenue: 101.11, accounts }],
    }))
    const wrapper = await mountDashboard()
    await wrapper.get('[data-group-id="1"] button').trigger('click')
    const rows = wrapper.findAll('[data-testid="group-profit-account"]')
    expect(rows.map(row => row.classes().includes('text-destructive'))).toEqual([false, false, true, true])
    expect(rows[0].text()).toContain('-310.0%')
    expect(rows[1].get('td:nth-child(3)').text()).toBe('1.00')
    expect(rows[1].find('.text-destructive').exists()).toBe(false)
    expect(rows[2].get('td:nth-child(3)').text()).toBe('1.01')
    expect(wrapper.get('[data-group-id="1"] button').text()).toContain('2 个账号需关注')
  })

  it('remembers the bulk choice per workspace, keeping individual overrides during a same-page refresh', async () => {
    const account = { accountId: '10', accountName: '账号十', revenue: 20, cost: 5 }
    const group = (groupId: string) => ({ groupId, groupName: `分组${groupId}`, revenue: 20, cost: 5, profit: 15, otherRevenue: 0, accounts: [account] })
    harness.getGroupProfitToday.mockResolvedValue(profitResponse({ groups: [group('1'), group('0')] }))
    const wrapper = await mountDashboard()
    const toggleAll = '[data-testid="group-profit-toggle-all"]'
    const accountRows = '[data-testid="group-profit-account"]'
    expect(wrapper.findAll(accountRows)).toHaveLength(0)
    await wrapper.get(toggleAll).trigger('click')
    expect(wrapper.findAll(accountRows)).toHaveLength(2)
    expect(wrapper.get(toggleAll).text()).toBe('全部收起')
    await wrapper.get('[data-group-id="1"] button').trigger('click')
    harness.getGroupProfitToday.mockResolvedValue(profitResponse({ groups: [group('1'), group('2'), group('0')] }))
    await refreshProfit(wrapper)
    expect(wrapper.get('[data-group-id="1"] button').attributes('aria-expanded')).toBe('false')
    expect(wrapper.get('[data-group-id="2"] button').attributes('aria-expanded')).toBe('true')
    expect(wrapper.findAll(accountRows)).toHaveLength(2)
    wrapper.unmount()
    const reopened = await mountDashboard()
    expect(reopened.findAll(accountRows)).toHaveLength(3)

    harness.getGroupProfitToday.mockResolvedValue(profitResponse({ workspaceAdminAccountId: 'workspace-b', groups: [group('1')] }))
    harness.account!.value = { id: 'workspace-b', displayName: '工作区 B' }
    await flushPromises()
    expect(reopened.findAll(accountRows)).toHaveLength(0)
    harness.getGroupProfitToday.mockResolvedValue(profitResponse({ groups: [group('1'), group('0')] }))
    harness.account!.value = { id: 'workspace-a', displayName: '工作区 A' }
    await flushPromises()
    expect(reopened.findAll(accountRows)).toHaveLength(2)
    await reopened.get(toggleAll).trigger('click')
    const collapsed = await mountDashboard()
    expect(collapsed.findAll(accountRows)).toHaveLength(0)
  })

  it('can expand and collapse when browser storage is unavailable', async () => {
    const read = vi.spyOn(Storage.prototype, 'getItem').mockImplementation(() => { throw new Error('storage unavailable') })
    const write = vi.spyOn(Storage.prototype, 'setItem').mockImplementation(() => { throw new Error('storage unavailable') })
    try {
      const wrapper = await mountDashboard()
      const toggleAll = wrapper.get('[data-testid="group-profit-toggle-all"]')
      expect(toggleAll.text()).toBe('全部展开')
      await toggleAll.trigger('click')
      expect(toggleAll.text()).toBe('全部收起')
      expect(wrapper.get('[data-group-id="1"] button').attributes('aria-expanded')).toBe('true')
      await toggleAll.trigger('click')
      expect(wrapper.get('[data-group-id="1"] button').attributes('aria-expanded')).toBe('false')
    } finally {
      read.mockRestore()
      write.mockRestore()
    }
  })

  it('keeps site failure details and separates dashboard refresh from operational refresh', async () => {
    harness.getDashboardMetrics.mockResolvedValue({ ...liveMetrics, costQuality: { ...liveMetrics.costQuality, failures: [
      { siteName: '费用测试站', reason: 'fetch_error', errorDetail: '逐 Key 费用读取超时，请刷新仪表盘重试。' },
    ] } })
    harness.getConnectionHealthStoredSummary.mockResolvedValue({ attentionTargets: 2, suspendedTargets: 0, recentFailureEvents: 0 })
    harness.getUpstreamBalanceBreakdown.mockRejectedValue(new Error('unavailable'))
    const wrapper = await mountDashboard()
    expect(wrapper.get('a[href="#dashboard-attention"]').text()).toContain('有 1 个站点的费用未能读全')
    const attention = wrapper.get('#dashboard-attention')
    expect(attention.text()).toContain('目标健康状态异常')
    expect(attention.text()).toContain('部分运行数据加载失败')
    expect(attention.text()).not.toContain('当前没有明确异常')
    expect(wrapper.text()).not.toContain('费用按新加坡日期统计')
    const siteFailures = attention.get('[data-testid="dashboard-cost-failures"]')
    expect(siteFailures.text()).toContain('费用测试站：逐 Key 费用读取超时')
    const initialMetricReads = harness.getDashboardMetrics.mock.calls.length
    await refreshProfit(wrapper)
    expect(harness.getDashboardMetrics).toHaveBeenCalledTimes(initialMetricReads)
    await siteFailures.get('button').trigger('click')
    await flushPromises()
    expect(harness.getDashboardMetrics).toHaveBeenCalledTimes(initialMetricReads + 1)
  })

  it('shows a group that has an id but no name as "分组 编号", not as "未设置分组"', async () => {
    harness.getGroupProfitToday.mockResolvedValue(profitResponse({ groups: [
      { groupId: '42', groupName: '', revenue: 40, cost: 0, profit: 40, accounts: [], otherRevenue: 40 },
      { groupId: '0', groupName: '', revenue: 60, cost: 0, profit: 60, accounts: [], otherRevenue: 60 },
    ] }))
    const wrapper = await mountDashboard()
    expect(wrapper.get('[data-group-id="42"]').text()).toContain('分组 42')
    expect(wrapper.get('[data-group-id="42"]').text()).not.toContain('未设置分组')
    expect(wrapper.get('[data-group-id="0"]').text()).toContain('未设置分组')
  })

  it('shows ungrouped usage and its account expansion even without a checkable total', async () => {
    const account = { accountId: '41', accountName: '无分组账号', revenue: 20, cost: 16 }
    harness.getGroupProfitToday.mockResolvedValue(profitResponse({
      reconciliation: { checkable: false, reason: '首页未读全' },
      groups: [{ groupId: '0', groupName: '', revenue: 100, cost: 70, profit: 30, accounts: [account], otherRevenue: 80 }],
    }))
    const wrapper = await mountDashboard()
    expect(wrapper.find('[data-testid="group-profit-table"]').exists()).toBe(false)
    expect(wrapper.text()).toContain('2 个分组')
    const ungrouped = wrapper.get('[data-testid="group-profit-ungrouped"]')
    expect(ungrouped.text()).toContain('未设置分组')
    expect(ungrouped.text()).toContain('30.00')
    await ungrouped.get('button[aria-expanded="false"]').trigger('click')
    const cells = ungrouped.get('[data-testid="group-profit-account"]').findAll('td')
    expect(cells.map(cell => cell.text())).toEqual(['无分组账号', '20.00', '16.00', '4.00', '20.0%'])
    expect(ungrouped.text()).toContain('待核')
    expect(ungrouped.get('[data-testid="group-profit-account"]').classes()).not.toContain('text-destructive')
  })

  it('shows the known fee as part of other costs and keeps the server total', async () => {
    harness.getGroupProfitToday.mockResolvedValue(profitResponse({ reconciliation: {
      ...profitResponse().reconciliation, rechargeFee: 3,
    } }))
    const wrapper = await mountDashboard()
    const otherCost = wrapper.get('[data-reconciliation-item="otherCost"]').text()
    expect(otherCost).toContain('其中充值手续费 3.00，已包含在这一行的成本合计中。')
    expect(otherCost).toContain('-10.00')
    expect(wrapper.get('[data-testid="group-profit-total"]').text()).toBe('35.00')
  })

  it('shows the four reconciliation items, the total and a matched explanation', async () => {
    const wrapper = await mountDashboard()
    const block = wrapper.get('[data-testid="group-profit-reconciliation"]').text()
    for (const label of ['真实分组利润合计', '营收折扣', '其他成本与买号调整', '营收读取时间差', '没分到分组的上游成本']) expect(block).toContain(label)
    expect(wrapper.get('[data-reconciliation-item="discount"]').text()).toContain('-5.00')
    expect(wrapper.get('[data-reconciliation-item="unassignedCost"]').text()).toContain('-40.00')
    expect(wrapper.get('[data-testid="group-profit-total"]').text()).toBe('35.00')
    expect(wrapper.get('[data-testid="group-profit-reconciliation-text"]').text()).toContain('以上合计 35.00，与 2026/10/05 11:00 记录的首页今日净利润 35.00 一致')
  })

  it('with no real groups, shows the empty chart state and the global adjustments', async () => {
    harness.getGroupProfitToday.mockResolvedValue(profitResponse({
      groups: [], attributedRevenue: 0, attributedCost: 0, issues: [],
      reconciliation: { checkable: true, liveObservedAt: '2026-10-05T03:00:00Z', costMode: 'exact', discount: 0, otherCost: -50, ungroupedRevenue: 0, unassignedCost: -50, total: -100, netProfit: -100, matched: true },
    }))
    const wrapper = await mountDashboard()
    const chart = wrapper.get('[data-testid="dashboard-group-chart"]').findComponent({ name: 'DashboardEChart' })
    expect(chart.exists()).toBe(false)
    expect(wrapper.find('[data-testid="group-profit-table"]').exists()).toBe(false)
    expect(wrapper.get('[data-testid="group-profit-no-rows"]').text()).toBe(t('admin.dashboard.groups.profit.empty'))
    expect(wrapper.get('[data-testid="group-profit-total"]').text()).toBe('-100.00')
  })

  it('says so when the total does not match, with the difference', async () => {
    harness.getGroupProfitToday.mockResolvedValue(profitResponse({ reconciliation: { ...profitResponse().reconciliation, total: 35, netProfit: 34.5, matched: false } }))
    const wrapper = await mountDashboard()
    const text = wrapper.get('[data-testid="group-profit-reconciliation-text"]')
    expect(text.text()).toContain('相差 0.50')
    expect(text.text()).toContain('请保留截图并反馈')
    expect(text.classes()).toContain('text-destructive')
  })

  it('does not say "consistent with the home page" when a fallback cost also mismatches', async () => {
    harness.getGroupProfitToday.mockResolvedValue(profitResponse({
      reconciliation: { checkable: true, liveObservedAt: '2026-10-05T03:00:00Z', costMode: 'fallback', discount: -5, otherCost: -10, ungroupedRevenue: 10, unassignedCost: -40, total: 35, netProfit: 34.5, matched: false },
    }))
    const wrapper = await mountDashboard()
    expect(wrapper.get('[data-testid="group-profit-reconciliation-text"]').text()).toContain('相差 0.50')
    expect(wrapper.text()).not.toContain(t('admin.dashboard.groups.profit.includesFallback'))
  })

  it('notes retained or fallback values in the home cost', async () => {
    harness.getGroupProfitToday.mockResolvedValue(profitResponse({ reconciliation: { ...profitResponse().reconciliation, costMode: 'fallback' } }))
    const wrapper = await mountDashboard()
    expect(wrapper.text()).toContain('首页今日成本含有沿用或回退的值，这里与首页一致')
  })

  it.each([
    ['首页数据读取失败（读取超过允许的时间）'],
    ['首页今天还没有保存过实时数据'],
    ['首页今日成本没有读全：站点列表没有读到'],
    ['首页数据里的“经营成本”还没有读到'],
    ['首页今日成本还有 2 个站点没读到（共 5 个）'],
    ['首页今日成本没有读全：站点列表或站点成本没有读到'],
  ])('when the total cannot be checked, shows "%s" and only the group list', async (reason) => {
    harness.getGroupProfitToday.mockResolvedValue(profitResponse({ reconciliation: { checkable: false, reason } }))
    const wrapper = await mountDashboard()
    expect(wrapper.get('[data-testid="group-profit-reconciliation-text"]').text()).toBe(`${reason}，所以先不核对合计，下面只列出各分组。等首页数据读全后，点“刷新仪表盘数据”。`)
    expect(wrapper.find('[data-testid="group-profit-reconciliation"]').exists()).toBe(false)
    expect(groupIds(wrapper)).toEqual(['1', '2'])
  })

  it('lists registration issues in the agreed order with their count, and has no retry button for a successful read', async () => {
    harness.getGroupProfitToday.mockResolvedValue(profitResponse({ issues: [
      profitIssue({ kind: 'multi_key_pool', accountName: '账号十', count: 3 }),
      profitIssue({ kind: 'share_estimated', siteName: '站点甲', basis: '2026-08-21' }),
      profitIssue({ kind: 'unlinked_key_cost', siteName: '站点乙', keyName: 'Key乙', amount: 3 }),
    ] }))
    const wrapper = await mountDashboard()
    const issues = wrapper.get('[data-testid="group-profit-issues"]')
    expect(issues.text()).toContain('登记提醒（3）')
    expect(issues.findAll('li').map(li => li.attributes('data-issue-kind'))).toEqual(['unlinked_key_cost', 'share_estimated', 'multi_key_pool'])
    expect(wrapper.find('[data-testid="group-profit-retry"]').exists()).toBe(false)
  })

  it('keeps both same-key reminders and small costs with their identities and safe guidance', async () => {
    harness.getGroupProfitToday.mockResolvedValue(profitResponse({ issues: [
      profitIssue({ kind: 'duplicate_connection', accountName: '老六', siteName: '站点甲', keyName: '同名 Key（416）', count: 3, upstreamGroups: ['上游组一', '上游组二'] }),
      profitIssue({ kind: 'duplicate_connection_same_group', accountName: '老六', siteName: '站点甲', keyName: '同名 Key（416）', count: 2, upstreamGroups: ['上游组一'] }),
      profitIssue({ kind: 'unlinked_key_cost', siteName: '站点甲', keyName: 'Key甲', amount: 0.0000000008 }),
      profitIssue({ kind: 'unlinked_key_cost', siteName: '站点乙', keyName: 'Key乙', amount: 0.0054 }),
      profitIssue({ kind: 'cost_without_usage', sites: ['站点甲'], keys: ['站点甲 / Key甲'], accounts: ['账号乙'], amount: 0.0025, requestEvidence: 'no_requests' }),
      profitIssue({ kind: 'cost_without_usage', sites: ['站点乙'], keys: ['站点乙 / Key乙'], accounts: ['账号丙'], amount: 0.0075, requestEvidence: 'has_requests' }),
    ] }))
    const wrapper = await mountDashboard()
    const issues = wrapper.get('[data-testid="group-profit-issues"]')
    const across = issues.get('[data-issue-kind="duplicate_connection"]').text()
    const within = issues.get('[data-issue-kind="duplicate_connection_same_group"]').text()
    const duplicateAdvice = '这把 Key 只计一次费用。要清理时先核对每条登记是否还用于调价，分组倍率行无法指定解除哪一条。'
    expect(across).toBe('主站账号「老六」在站点甲的 Key「同名 Key（416）」有 3 条登记，涉及 “上游组一”、“上游组二”。' + duplicateAdvice)
    expect(within).toBe('主站账号「老六」在站点甲的 Key「同名 Key（416）」在上游分组「上游组一」有 2 条登记。' + duplicateAdvice)
    for (const text of ['仅取消关联', '同时移除调价数据源', '在另一个上游分组那一行', '先点', '按上面重复记录']) expect(issues.text()).not.toContain(text)
    expect(issues.text()).toContain('登记提醒（6）')
    const unlinked = issues.get('[data-issue-kind="unlinked_key_cost"]')
    const costWithoutUsage = issues.get('[data-issue-kind="cost_without_usage"]')
    expect(unlinked.text()).toContain('有 2 条缺少关联的小额提醒。每条少于 0.01，仍计入上游总成本。')
    expect(costWithoutUsage.text()).toContain('有 2 条有费用但标准价为零的小额提醒。每条少于 0.01，仍计入上游总成本。')
    expect(issues.text()).not.toContain('站点乙')
    expect(unlinked.get('button').text()).toBe('查看小额提醒')
    await unlinked.get('button[aria-expanded="false"]').trigger('click')
    expect(unlinked.get('button').text()).toBe('收起小额提醒')
    expect(unlinked.text()).toContain('小于 0.00000001')
    expect(unlinked.text()).toContain('站点乙')
    expect(unlinked.text()).toContain('0.0054')
    expect(costWithoutUsage.text()).not.toContain('0.0025')
    await costWithoutUsage.get('button[aria-expanded="false"]').trigger('click')
    const details = costWithoutUsage.findAll('li')
    const noRequests = details.find(detail => detail.text().includes('站点甲'))?.text()
    const hasRequests = details.find(detail => detail.text().includes('站点乙'))?.text()
    expect(noRequests).toContain('“站点甲 / Key甲”对应 0.0025 上游成本')
    expect(noRequests).toContain('“账号乙” 今天没有用量记录')
    expect(noRequests).not.toContain('中有账号今天有请求')
    expect(hasRequests).toContain('“站点乙 / Key乙”对应 0.0075 上游成本')
    expect(hasRequests).toContain('“账号丙” 中有账号今天有请求')
    expect(hasRequests).not.toContain('今天没有用量记录')
    await costWithoutUsage.get('button[aria-expanded="true"]').trigger('click')
    expect(costWithoutUsage.text()).not.toContain('0.0075')
    harness.getGroupProfitToday.mockResolvedValue(profitResponse({
      date: '2026-10-06',
      issues: [profitIssue({ kind: 'unlinked_key_cost', siteName: '站点乙', keyName: 'Key乙', amount: 0.0054 })],
    }))
    await refreshProfit(wrapper)
    expect(issues.get('button').attributes('aria-expanded')).toBe('false')
  })

  it.each([
    [profitIssue({ kind: 'unlinked_key_cost', siteName: '站点甲', keyName: 'Key甲', amount: 3.5 }),
      ['按现有用量比例，站点甲的 Key「Key甲」对应 3.50 上游成本。这把 Key 目前没有在用登记，费用已计入上游总成本，暂未分到分组。先核对实际使用的主站账号，再到分组倍率查看已有对接。有旧登记时可在维护列表中核对。']],
    [profitIssue({ kind: 'share_estimated', siteName: '站点甲', basis: '2026-08-21' }),
      ['站点“站点甲”今天没有读到最新的逐 Key 成本，按 2026-08-21 的各 Key 比例分摊', '不需要操作']],
    [profitIssue({ kind: 'site_unsplittable', siteName: '站点甲', amount: 4 }),
      ['站点“站点甲”今天有 4.00 成本，但没有可用的各 Key 比例', '这部分成本没有分到任何分组', '“今日成本”明细里查看这个站点逐 Key 读取失败的原因']],
    // 近 7 天记录没读到：原因里写明历史读取失败，不能只让用户去“今日成本”明细里找原因；今天的逐 Key 记录可能是合计为 0，也可能是没读到，所以只说“没有可用的”。
    [profitIssue({ kind: 'site_unsplittable', siteName: '站点甲', amount: 4, reason: '近 7 天的逐 Key 记录读取失败' }),
      ['站点“站点甲”今天有 4.00 成本', '今天没有可用的逐 Key 记录', '没能读到近 7 天的记录（近 7 天的逐 Key 记录读取失败）', '这部分成本没有分到任何分组', '刷新仪表盘数据', '“今日成本”明细里查看这个站点逐 Key 的读取情况']],
    [profitIssue({ kind: 'site_cost_missing', siteName: '站点甲' }),
      ['站点“站点甲”今天的成本现在读不到', '上游管理', '刷新仪表盘数据']],
    [profitIssue({ kind: 'merged_key_unsplittable', siteName: '站点甲', keyName: '同名Key', amount: 2 }),
      ['站点“站点甲”有多把名为“同名Key”的 Key', '2.00', '改成不同的名字']],
    [profitIssue({ kind: 'multi_key_pool', accountName: '账号乙', count: 3 }),
      ['主站账号“账号乙”同时用着 3 把上游 Key', '按标准价比例估算的', '不需要操作']],
  ])('writes the registration reminder for %j in plain language with the next step', async (issue, phrases) => {
    harness.getGroupProfitToday.mockResolvedValue(profitResponse({ issues: [issue] }))
    const wrapper = await mountDashboard()
    const text = wrapper.get(`[data-issue-kind="${issue.kind}"]`).text()
    for (const phrase of phrases) expect(text).toContain(phrase)
    expect(text).not.toMatch(/\{[a-z]+\}/) // 没有残留的占位符
  })

  it.each([
    ['no_requests', '登记的主站账号 “账号乙” 今天没有用量记录。请核对这些账号的用量，以及调度站检测或其他直接使用 Key 的记录。'],
    ['has_requests', '登记的主站账号 “账号乙” 中有账号今天有请求，但标准价合计为 0。请在主站核对请求的模型和计费记录。'],
    [undefined, '登记的主站账号 “账号乙” 标准价合计为 0，当前无法确认请求笔数。请在主站核实这些账号的用量。'],
  ] as const)('says only what is known about request volume (%s)', async (requestEvidence, explanation) => {
    harness.getGroupProfitToday.mockResolvedValue(profitResponse({ issues: [
      profitIssue({ kind: 'cost_without_usage', keys: ['站点甲 / Key甲', '站点乙 / Key乙'], accounts: ['账号乙'], amount: 9, requestEvidence }),
    ] }))
    const wrapper = await mountDashboard()
    const text = wrapper.get('[data-issue-kind="cost_without_usage"]').text()
    expect(text).toBe('按现有用量比例，“站点甲 / Key甲”、“站点乙 / Key乙”对应 9.00 上游成本。这笔钱已计入总成本，暂未分到主站分组。' + explanation)
  })

  it('says no issues were found when there are none', async () => {
    const wrapper = await mountDashboard()
    expect(wrapper.get('[data-testid="group-profit-issues"]').text()).toContain('没有发现登记问题。这里只检查今天有成本的 Key。')
  })
})

describe('group profit read failures', () => {
  it('first failure: shows the reason and a retry button; retry reads again and clears the failure', async () => {
    harness.getGroupProfitToday.mockReset()
      .mockRejectedValueOnce(new ReadFailure('server', '读取主站分组清单失败，对象 主站，原因：主站返回的数据格式不正确'))
      .mockResolvedValueOnce(profitResponse())
    const wrapper = await mountDashboard()
    // T8d 的整句：后端给的原因接在“没有读出来：”后面，下一步只出现一次，没有重复的句号。
    const text = wrapper.get('[data-testid="group-profit-failure"]').text()
    expect(text).toContain('分组利润这次没有读出来：读取主站分组清单失败，对象 主站，原因：主站返回的数据格式不正确。读取不会修改主站，可以点“重试”再读一次。')
    expect(text).not.toContain('。。')
    expect(text.match(/可以点/g)).toHaveLength(1)
    expect(groupIds(wrapper)).toEqual([])
    expect(wrapper.find('[data-testid="group-profit-issues"]').exists()).toBe(false)
    const panel = wrapper.get('[data-testid="dashboard-group-chart"]')
    expect(panel.text()).toContain('分组利润读取失败，请在利润明细里查看原因或重试。')
    expect(panel.findComponent({ name: 'DashboardEChart' }).exists()).toBe(false)
    await panel.get('button[data-mode="revenue"]').trigger('click')
    expect(panel.text()).not.toContain('分组利润读取失败')
    expect(wrapper.findAll('button').some(button => button.text() === '2 个分组')).toBe(true)
    expect(wrapper.text()).not.toContain('今日 2 个分组')
    await clickRetry(wrapper)
    expect(harness.getGroupProfitToday).toHaveBeenCalledTimes(2)
    expect(wrapper.find('[data-testid="group-profit-failure"]').exists()).toBe(false)
    expect(groupIds(wrapper)).toEqual(['1', '2'])
  })

  it('later failure: keeps showing the previous result with the failure reason and its time', async () => {
    const wrapper = await mountDashboard()
    harness.getGroupProfitToday.mockRejectedValueOnce(new ReadFailure('network', '没有连上本站服务'))
    await refreshProfit(wrapper)
    const banner = wrapper.get('[data-testid="group-profit-failure"]').text()
    expect(banner).toContain('这次没有读到分组利润（没有连上本站服务），下面是 2026/10/05 11:04 的结果。可以点“重试”再读一次。')
    expect(banner).not.toContain('。。')
    expect(groupIds(wrapper)).toEqual(['1', '2'])
    expect(wrapper.find('[data-testid="group-profit-retry"]').exists()).toBe(true)
    const issues = wrapper.get('[data-testid="group-profit-issues"]')
    expect(issues.text()).toContain('这次未能更新登记提醒：没有连上本站服务。以下是 2026/10/05 11:04 的结果')
    expect(wrapper.findAll('[data-testid="group-profit-retry"]')).toHaveLength(1)
    const panel = wrapper.get('[data-testid="dashboard-group-chart"]')
    expect(panel.text()).toContain('本轮刷新失败，继续显示上一次成功数据。')
    expect(panel.findComponent({ name: 'DashboardEChart' }).props('accessibleLabel')).toBe(t('admin.dashboard.groups.chartAriaProfit'))
    await clickRetry(wrapper)
    expect(issues.text()).not.toContain('这次未能更新登记提醒')
    expect(issues.text()).toContain('没有发现登记问题')
  })

  it.each([
    ['timeout', '读取超过 30 秒，已停止等待'],
    ['network', '没有连上本站服务'],
    ['server', '本站服务返回了无法识别的内容'],
  ] as const)('shows the %s reason', async (kind, reason) => {
    harness.getGroupProfitToday.mockReset().mockRejectedValue(new ReadFailure(kind, reason))
    const wrapper = await mountDashboard()
    expect(wrapper.get('[data-testid="group-profit-failure"]').text()).toContain(reason)
  })

  it('shows nothing for a cancelled read, and leaves loading', async () => {
    harness.getGroupProfitToday.mockReset().mockRejectedValue(new ReadFailure('cancelled', ''))
    const wrapper = await mountDashboard()
    expect(wrapper.find('[data-testid="group-profit-failure"]').exists()).toBe(false)
    expect(wrapper.text()).not.toContain('正在读取分组利润')
  })

  it('leaves login expiry to the existing handler and shows no extra failure text', async () => {
    harness.getGroupProfitToday.mockReset().mockRejectedValue(new Error(authUnauthorizedErrorKey))
    const wrapper = await mountDashboard()
    expect(wrapper.find('[data-testid="group-profit-failure"]').exists()).toBe(false)
  })

  it('treats an unexpected error as an unrecognised server reply', async () => {
    harness.getGroupProfitToday.mockReset().mockRejectedValue(new TypeError('boom'))
    const wrapper = await mountDashboard()
    expect(wrapper.get('[data-testid="group-profit-failure"]').text()).toContain('本站服务返回了无法识别的内容')
  })
})

describe('group profit only trusts the latest read', () => {
  it('two ordinary refreshes: the older read finishing last is discarded, whether it succeeds or fails', async () => {
    const first = deferred<ReturnType<typeof profitResponse>>()
    const second = deferred<ReturnType<typeof profitResponse>>()
    harness.getGroupProfitToday.mockReset().mockImplementationOnce(() => first.promise).mockImplementationOnce(() => second.promise)
    const wrapper = await mountDashboard()
    await refreshProfit(wrapper)
    expect(harness.getGroupProfitToday).toHaveBeenCalledTimes(2)
    const firstSignal = harness.getGroupProfitToday.mock.calls[0][0] as AbortSignal
    expect(firstSignal.aborted).toBe(true)
    second.resolve(oneGroup('new', 77))
    await flushPromises()
    expect(groupIds(wrapper)).toEqual(['new'])
    first.resolve(oneGroup('old', 11))
    await flushPromises()
    expect(groupIds(wrapper)).toEqual(['new'])
    expect(wrapper.find('[data-testid="group-profit-failure"]').exists()).toBe(false)

    // 旧读取随后失败：同样丢弃。
    const third = deferred<ReturnType<typeof profitResponse>>()
    const fourth = deferred<ReturnType<typeof profitResponse>>()
    harness.getGroupProfitToday.mockReset().mockImplementationOnce(() => third.promise).mockImplementationOnce(() => fourth.promise)
    await refreshProfit(wrapper)
    await refreshProfit(wrapper)
    fourth.resolve(oneGroup('newer', 5))
    await flushPromises()
    third.reject(new ReadFailure('server', '旧读取的错误'))
    await flushPromises()
    expect(groupIds(wrapper)).toEqual(['newer'])
    expect(wrapper.text()).not.toContain('旧读取的错误')
  })

  it('switching A to B before B has sent its request: A\'s late result or error is discarded and loading is cleared', async () => {
    const pendingA = deferred<ReturnType<typeof profitResponse>>()
    harness.getGroupProfitToday.mockReset().mockImplementationOnce(() => pendingA.promise).mockImplementation(() => new Promise(() => undefined))
    harness.getDashboardMetrics.mockReset().mockResolvedValueOnce(liveMetrics).mockImplementation(() => new Promise(() => undefined))
    const wrapper = await mountDashboard()
    expect(wrapper.text()).toContain('正在读取分组利润')
    harness.account!.value = { id: 'workspace-b', displayName: '工作区 B' }
    await flushPromises()
    expect(wrapper.text()).not.toContain('正在读取分组利润') // 切换时“读取中”一并清除
    expect((harness.getGroupProfitToday.mock.calls[0][0] as AbortSignal).aborted).toBe(true)
    pendingA.resolve(profitResponse({ workspaceAdminAccountId: 'workspace-a' }))
    await flushPromises()
    expect(groupIds(wrapper)).toEqual([])
    expect(harness.updateSnapshot).not.toHaveBeenCalledWith('workspace-b', expect.objectContaining({ groupProfit: expect.anything() }))
  })

  it('switching A to B: A\'s late error is discarded too', async () => {
    const rejectedA = deferred<ReturnType<typeof profitResponse>>()
    harness.getGroupProfitToday.mockReset().mockImplementationOnce(() => rejectedA.promise).mockImplementation(() => new Promise(() => undefined))
    const wrapper = await mountDashboard()
    harness.account!.value = { id: 'workspace-b', displayName: '工作区 B' }
    await flushPromises()
    rejectedA.reject(new ReadFailure('server', 'A 的迟到错误'))
    await flushPromises()
    expect(wrapper.text()).not.toContain('A 的迟到错误')
    expect(wrapper.find('[data-testid="group-profit-failure"]').exists()).toBe(false)
  })

  it('A to B to A: the read started in the first A is discarded even though the workspace is A again', async () => {
    const firstA = deferred<ReturnType<typeof profitResponse>>()
    const secondA = deferred<ReturnType<typeof profitResponse>>()
    harness.getGroupProfitToday.mockReset().mockImplementationOnce(() => firstA.promise).mockImplementation(() => secondA.promise)
    const wrapper = await mountDashboard()
    harness.account!.value = { id: 'workspace-b', displayName: '工作区 B' }
    await flushPromises()
    harness.account!.value = { id: 'workspace-a', displayName: '工作区 A' }
    await flushPromises()
    firstA.resolve(oneGroup('stale', 1))
    await flushPromises()
    expect(groupIds(wrapper)).toEqual([])
    secondA.resolve(oneGroup('fresh', 2))
    await flushPromises()
    expect(groupIds(wrapper)).toEqual(['fresh'])
  })

  it('leaving the dashboard cancels the read that is still running', async () => {
    harness.getGroupProfitToday.mockReset().mockImplementation(() => new Promise(() => undefined))
    const wrapper = await mountDashboard()
    const signal = harness.getGroupProfitToday.mock.calls[0][0] as AbortSignal
    expect(signal.aborted).toBe(false)
    wrapper.unmount()
    expect(signal.aborted).toBe(true)
  })

  it('a core-metrics read that returns after leaving the dashboard does not start a profit read', async () => {
    const metrics = deferred<typeof liveMetrics>()
    harness.getDashboardMetrics.mockReset().mockImplementation(() => metrics.promise)
    const wrapper = await mountDashboard()
    expect(harness.getGroupProfitToday).not.toHaveBeenCalled()
    wrapper.unmount()
    metrics.resolve(liveMetrics)
    await flushPromises()
    expect(harness.getGroupProfitToday).not.toHaveBeenCalled()
  })

  it('a core-metrics read that returns after leaving the dashboard does not write the shared cache', async () => {
    const metrics = deferred<typeof liveMetrics>()
    harness.getDashboardMetrics.mockReset().mockImplementation(() => metrics.promise)
    const wrapper = await mountDashboard()
    wrapper.unmount()
    harness.saveSnapshot.mockClear()
    harness.updateSnapshot.mockClear()
    metrics.resolve({ ...liveMetrics, date: '2026-08-21' })
    await flushPromises()
    expect(harness.saveSnapshot).not.toHaveBeenCalled()
    expect(harness.updateSnapshot).not.toHaveBeenCalled()
  })

  it('a read queued by an account-cost update does not start after leaving the dashboard', async () => {
    const metrics = deferred<typeof liveMetrics>()
    harness.getDashboardMetrics.mockReset().mockImplementation(() => metrics.promise)
    const wrapper = await mountDashboard()
    expect(harness.getDashboardMetrics).toHaveBeenCalledTimes(1)
    wrapper.findComponent({ name: 'AccountCostWorkspace' }).vm.$emit('updated')
    wrapper.unmount()
    metrics.resolve(liveMetrics)
    await flushPromises()
    expect(harness.getDashboardMetrics).toHaveBeenCalledTimes(1)
  })

  it('a read queued by switching workspace does not ask for the admin status after leaving the dashboard', async () => {
    const metrics = deferred<typeof liveMetrics>()
    harness.getDashboardMetrics.mockReset().mockImplementation(() => metrics.promise)
    const wrapper = await mountDashboard()
    expect(harness.checkStatus).toHaveBeenCalledTimes(1)
    harness.account!.value = { id: 'workspace-b', displayName: '工作区 B' }
    await flushPromises()
    wrapper.unmount()
    metrics.resolve(liveMetrics)
    await flushPromises()
    expect(harness.checkStatus).toHaveBeenCalledTimes(1)
    expect(harness.getDashboardMetrics).toHaveBeenCalledTimes(1)
  })

  it('switching to "no workspace" clears the loading state and any result', async () => {
    harness.getGroupProfitToday.mockReset().mockImplementation(() => new Promise(() => undefined))
    const wrapper = await mountDashboard()
    expect(wrapper.text()).toContain('正在读取分组利润')
    harness.account!.value = null
    await flushPromises()
    expect(wrapper.text()).not.toContain('正在读取分组利润')
    expect((harness.getGroupProfitToday.mock.calls[0][0] as AbortSignal).aborted).toBe(true)
  })

  it('discards a successful result that belongs to another workspace', async () => {
    harness.getGroupProfitToday.mockReset().mockResolvedValue(profitResponse({ workspaceAdminAccountId: 'workspace-other' }))
    const wrapper = await mountDashboard()
    expect(groupIds(wrapper)).toEqual([])
    expect(wrapper.text()).not.toContain('正在读取分组利润')
    expect(harness.updateSnapshot).not.toHaveBeenCalledWith(expect.anything(), expect.objectContaining({ groupProfit: expect.anything() }))
    // 数字不显示，但页面要说明原因并给出重试入口，不能留一块空白。
    expect(wrapper.get('[data-testid="group-profit-failure"]').text()).toContain('本站当前使用的主站账号已经切换，和这个页面不一致')
    expect(wrapper.find('[data-testid="group-profit-retry"]').exists()).toBe(true)
  })

  it('saves a successful result to the dashboard cache under the workspace it was read for', async () => {
    const response = profitResponse()
    harness.getGroupProfitToday.mockReset().mockResolvedValue(response)
    await mountDashboard()
    expect(harness.updateSnapshot).toHaveBeenCalledWith('workspace-a', { groupProfit: response })
  })
})

describe('group profit cache restore', () => {
  const snapshotWith = (groupProfit: unknown) => ({
    adminStatus: { authenticated: true, identity: 'admin@example.com' }, live: liveMetrics, trends: { points: [] }, updatedAt: Date.now(), groupProfit,
  })
  it('shows a same-day cached result with its time while the fresh read is running', async () => {
    harness.snapshot.mockReturnValue(snapshotWith(profitResponse({ date: liveMetrics.date, groups: oneGroup('cached', 9).groups })))
    harness.getGroupProfitToday.mockReset().mockImplementation(() => new Promise(() => undefined))
    harness.getDashboardMetrics.mockReset().mockImplementation(() => new Promise(() => undefined))
    const wrapper = await mountDashboard()
    expect(groupIds(wrapper)).toEqual(['cached'])
    expect(wrapper.text()).toContain('2026/10/05 11:04')
    expect(wrapper.text()).not.toContain('今日 1 个分组')
  })
  it('does not write an older refresh back when its trends arrive after a newer refresh finished', async () => {
    const lateTrends = deferred<{ points: never[] }>()
    harness.snapshot.mockReturnValue(snapshotWith(profitResponse({ date: '2026-08-23', groups: oneGroup('today', 5).groups })))
    harness.getDashboardTrends.mockReset().mockImplementationOnce(() => lateTrends.promise).mockResolvedValue({ points: [] })
    harness.getDashboardMetrics.mockReset().mockResolvedValueOnce({ ...liveMetrics, date: '2026-08-22' }).mockResolvedValue({ ...liveMetrics, date: '2026-08-23' })
    const wrapper = await mountDashboard()
    // 点“刷新仪表盘数据”不会让工作区的读取版本加一：旧的趋势读取靠“是不是最新一次读取”来识别。
    await wrapper.get(`button[aria-label="${t('admin.dashboard.dataStatus.refresh')}"]`).trigger('click')
    await flushPromises()
    expect(harness.getDashboardMetrics).toHaveBeenCalledTimes(2)
    harness.saveSnapshot.mockClear()
    lateTrends.resolve({ points: [] })
    await flushPromises()
    expect(harness.saveSnapshot).not.toHaveBeenCalled()
  })

  it('keeps a profit result for a newer business day when an older core-metrics read returns late', async () => {
    const lateMetrics = deferred<typeof liveMetrics>()
    harness.getDashboardMetrics.mockReset().mockResolvedValueOnce({ ...liveMetrics, date: '2026-08-23' }).mockImplementation(() => lateMetrics.promise)
    harness.getGroupProfitToday.mockReset().mockResolvedValueOnce(profitResponse({ date: '2026-08-23', groups: oneGroup('today', 5).groups })).mockImplementation(() => new Promise(() => undefined))
    const wrapper = await mountDashboard()
    expect(groupIds(wrapper)).toEqual(['today'])
    wrapper.findComponent({ name: 'AccountCostWorkspace' }).vm.$emit('updated')
    await flushPromises()
    lateMetrics.resolve(liveMetrics)
    await flushPromises()
    expect(groupIds(wrapper)).toEqual(['today'])
    expect(wrapper.text()).not.toContain('今日 1 个分组')
  })

  it('does not remove a cached profit of a newer business day when an older core-metrics read is saved', async () => {
    harness.snapshot.mockReturnValue(snapshotWith(profitResponse({ date: '2026-08-23', groups: oneGroup('today', 5).groups })))
    harness.getGroupProfitToday.mockReset().mockImplementation(() => new Promise(() => undefined))
    await mountDashboard()
    expect(harness.saveSnapshot).toHaveBeenCalled()
    // 第一次保存是核心指标回来后写的；之后趋势回填会基于缓存里的快照重写，不能用来判断。
    const saved = harness.saveSnapshot.mock.calls[0][1] as { groupProfit?: { date: string } }
    expect(saved.groupProfit?.date).toBe('2026-08-23')
  })

  it('restores a cached profit of the new business day once the home page data reaches that day, so a failed read keeps it', async () => {
    harness.snapshot.mockReturnValue(snapshotWith(profitResponse({ date: '2026-08-23', groups: oneGroup('cached', 9).groups })))
    harness.getDashboardMetrics.mockReset().mockResolvedValue({ ...liveMetrics, date: '2026-08-23' })
    harness.getGroupProfitToday.mockReset().mockRejectedValue(new ReadFailure('network', '没有连上本站服务'))
    const wrapper = await mountDashboard()
    expect(groupIds(wrapper)).toEqual(['cached'])
    expect(wrapper.text()).toContain('没有连上本站服务')
  })

  it('drops the shown result when the home page then reads a newer business day, even if the new profit read fails', async () => {
    harness.snapshot.mockReturnValue(snapshotWith(profitResponse({ date: liveMetrics.date, groups: oneGroup('yesterday', 9).groups })))
    harness.getDashboardMetrics.mockReset().mockResolvedValue({ ...liveMetrics, date: '2026-08-23' })
    harness.getGroupProfitToday.mockReset().mockRejectedValue(new ReadFailure('network', '没有连上本站服务'))
    const wrapper = await mountDashboard()
    expect(groupIds(wrapper)).toEqual([])
    expect(wrapper.text()).toContain('没有连上本站服务')
  })
  it('drops a cached result from another business day', async () => {
    harness.snapshot.mockReturnValue(snapshotWith(profitResponse({ date: '2026-08-21', groups: oneGroup('yesterday', 9).groups })))
    harness.getGroupProfitToday.mockReset().mockImplementation(() => new Promise(() => undefined))
    harness.getDashboardMetrics.mockReset().mockImplementation(() => new Promise(() => undefined))
    const wrapper = await mountDashboard()
    expect(groupIds(wrapper)).toEqual([])
  })
})
