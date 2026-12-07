import { readFileSync } from 'node:fs'
import { describe, expect, it } from 'vitest'

const dashboardSource = readFileSync(
  new URL('../src/modules/admin/views/DashboardView.vue', import.meta.url),
  'utf8',
)
const breakdownSource = readFileSync(
  new URL('../src/modules/admin/components/dashboard/GroupProfitBreakdown.vue', import.meta.url),
  'utf8',
)

describe('dashboard group contribution display', () => {
  // 原断言：保留营收模式并新增利润模式。含义不变；利润金额的标签改由利润组件使用 admin.dashboard.groups.profit.* 文案。
  it('keeps the original revenue mode and adds a profit mode', () => {
    expect(dashboardSource).toContain("type GroupMetricMode = 'profit' | 'revenue'")
    expect(dashboardSource).toContain("const groupMetricModes: GroupMetricMode[] = ['profit', 'revenue']")
    expect(dashboardSource).toContain("t('admin.dashboard.groups.revenueAmount')")
    expect(breakdownSource).toContain("t('admin.dashboard.groups.profitAmount')")
  })

  // 原断言：营收来自主站分组营收，利润只显示可归属部分，差额单独保留（“未纳入分组利润核算”）。
  // 新规则：营收和成本都来自后端按分组算好的金额，没分进分组的部分在表下用 4 项明确列出，页面不再有“未纳入分组利润核算”这一项。
  it('keeps authoritative group revenue and lists every part that is not in a group as an explicit reconciliation item', () => {
    expect(dashboardSource).toContain('const groupRevenueTotal = computed(() => groupUsage.value?.totalRevenue ?? groupUsage.value?.total ?? 0)')
    expect(dashboardSource).not.toContain('未纳入分组利润核算')
    expect(dashboardSource).not.toContain('unallocatedProfit')
    expect(dashboardSource).not.toContain('contributionKind')
    expect(breakdownSource).toContain("'admin.dashboard.groups.profit.unassignedCostLabel'")
    expect(breakdownSource).toContain("'admin.dashboard.groups.profit.ungroupedRevenueLabel'")
    expect(breakdownSource).toContain("'admin.dashboard.groups.profit.discountLabel'")
    expect(breakdownSource).toContain("'admin.dashboard.groups.profit.otherCostLabel'")
  })

  // 原断言：不使用连接覆盖率、Key 归属或未绑定成本等前端自己拼出来的数据。新规则下前端同样不重新计算 4 项，也不读取这些字段。
  it('does not recompute reconciliation items or use connection coverage, key attribution, or unbound cost', () => {
    expect(dashboardSource).not.toContain('groupProfitIssues')
    expect(dashboardSource).not.toContain('unbound_upstream_cost')
    expect(dashboardSource).not.toContain('displayedAdjustedNetProfit.value - directProfit')
    expect(dashboardSource).not.toContain('profitFallback')
    expect(dashboardSource).not.toContain('profitUnavailableGroups')
    expect(breakdownSource).not.toContain('adjustedNetProfit')
  })

  // 原断言：分组营收先于其他运行数据显示，分组利润独立加载。新规则：利润有自己的读取函数，运行数据的汇总阶段不再改写利润状态。
  it('publishes group revenue before unrelated operational reads settle and keeps profit reads separate', () => {
    expect(dashboardSource).toContain('const groupRequest = getGroupUsageToday()')
    expect(dashboardSource).toContain('groupUsage.value = value')
    expect(dashboardSource).toContain('const groupRevenueLoading = ref(false)')
    expect(dashboardSource).toContain('const groupProfitLoading = ref(false)')
    expect(dashboardSource).toContain('activeGroupLoadError.value && activeGroupData.value')
    expect(dashboardSource).toContain('const balanceRequest = getUpstreamBalanceBreakdown()')
    expect(dashboardSource).toContain('const loadGroupProfit = async () => {')
    expect(dashboardSource).toContain('getGroupProfitToday(controller.signal)')
    expect(dashboardSource).not.toContain('const groupProfitRequest')
    expect(dashboardSource).not.toContain('groupProfitLoadError')
  })

  it('only trusts the latest profit read and discards stale or cross-workspace results', () => {
    expect(dashboardSource).toContain('let profitReadSeq = 0')
    expect(dashboardSource).toContain('profitController?.abort()')
    expect(dashboardSource).toContain('if (seq !== profitReadSeq || startWorkspaceID !== workspaceID.value) return')
    expect(dashboardSource).toContain('outcome.response.workspaceAdminAccountId !== workspaceID.value')
    expect(dashboardSource).toContain("snapshot.groupProfit.date === snapshot.live.date")
  })
})
