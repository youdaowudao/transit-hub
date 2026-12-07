import { t } from '@/locales'
import type {
  GroupProfitAccount,
  GroupProfitIssue,
  GroupProfitIssueKind,
  GroupProfitReconciliation,
  GroupProfitTodayResponse,
} from '../api/dashboardAdmin'

/** 图里单独列出的分组数；其余合并成一根“其余分组”。 */
export const GROUP_PROFIT_CHART_TOP = 5

export interface GroupProfitRow {
  groupId: string
  groupName: string
  revenue: number
  cost: number
  profit: number
  /** 毛利率 = 利润 ÷ 营收；营收不大于 0 时没有意义，为 null。 */
  margin: number | null
  accounts: GroupProfitAccount[]
  otherRevenue: number
}

export type GroupProfitBarKind = 'group' | 'others' | 'unattributed'

export interface GroupProfitBar {
  kind: GroupProfitBarKind
  name: string
  value: number
  /** 只有分组柱有营收、成本；tooltip 显示营收、分摊成本、利润。 */
  revenue?: number
  cost?: number
}

export interface GroupProfitView {
  rows: GroupProfitRow[]
  bars: GroupProfitBar[]
  reconciliation: GroupProfitReconciliation
  /** 可核对时，4 项之和（没算进分组的部分）；不可核对时为 null。 */
  unattributedTotal: number | null
  issues: GroupProfitIssue[]
}

// 提醒的显示顺序（PLAN A6）：T10、T11、T11b、T12、T14、T13b、T13c、T16、T13、T17a。
const ISSUE_ORDER: GroupProfitIssueKind[] = [
  'unlinked_key_cost',
  'duplicate_connection',
  'duplicate_connection_same_group',
  'cost_without_usage',
  'account_read_failed',
  'site_unsplittable',
  'site_cost_missing',
  'merged_key_unsplittable',
  'share_estimated',
  'multi_key_pool',
]

export const sortGroupProfitIssues = (issues: readonly GroupProfitIssue[]): GroupProfitIssue[] => {
  const rank = (kind: string) => {
    const index = ISSUE_ORDER.indexOf(kind as GroupProfitIssueKind)
    return index < 0 ? ISSUE_ORDER.length : index
  }
  return issues
    .map((issue, index) => ({ issue, index }))
    .sort((a, b) => rank(a.issue.kind) - rank(b.issue.kind) || a.index - b.index)
    .map(({ issue }) => issue)
}

const finite = (value: number | null | undefined): value is number => value != null && Number.isFinite(value)

/** 没有分组的用量在主站里是 0 号分组，页面显示为“未设置分组”；有编号但没有名称的分组显示为“分组 编号”，不能混进“未设置分组”。 */
export const groupProfitDisplayName = (groupId: string, groupName: string): string => {
  if (groupId === '0') return t('admin.dashboard.groups.ungroupedName')
  if (!groupName.trim()) return t('admin.dashboard.groups.unnamedGroup', { id: groupId })
  return groupName
}

/**
 * 把后端返回的分组利润整理成页面要画的内容。所有金额直接来自后端，这里不重新计算 4 项和合计，
 * 只做排序、取前 5 名、合并其余分组，以及把可核对时的 4 项相加成图里的最后一根柱子。
 */
export const buildGroupProfitView = (response: GroupProfitTodayResponse): GroupProfitView => {
  const rows: GroupProfitRow[] = (response.groups ?? [])
    .map((group) => {
      const revenue = finite(group.revenue) ? group.revenue : 0
      const cost = finite(group.cost) ? group.cost : 0
      const profit = finite(group.profit) ? group.profit : revenue - cost
      return {
        groupId: group.groupId,
        groupName: groupProfitDisplayName(group.groupId, group.groupName ?? ''),
        revenue,
        cost,
        profit,
        margin: revenue > 0 ? profit / revenue : null,
        accounts: group.accounts ?? [],
        otherRevenue: finite(group.otherRevenue) ? group.otherRevenue : 0,
      }
    })
    .map((row, index) => ({ row, index }))
    .sort((a, b) => b.row.profit - a.row.profit || a.index - b.index)
    .map(({ row }) => row)

  const bars: GroupProfitBar[] = rows.slice(0, GROUP_PROFIT_CHART_TOP).map((row) => ({
    kind: 'group', name: row.groupName, value: row.profit, revenue: row.revenue, cost: row.cost,
  }))
  const rest = rows.slice(GROUP_PROFIT_CHART_TOP)
  if (rest.length > 0) {
    bars.push({
      kind: 'others',
      name: t('admin.dashboard.groups.othersBar'),
      value: rest.reduce((sum, row) => sum + row.profit, 0),
      revenue: rest.reduce((sum, row) => sum + row.revenue, 0),
      cost: rest.reduce((sum, row) => sum + row.cost, 0),
    })
  }

  const reconciliation: GroupProfitReconciliation = response.reconciliation ?? { checkable: false }
  let unattributedTotal: number | null = null
  if (reconciliation.checkable) {
    const items = [reconciliation.discount, reconciliation.otherCost, reconciliation.ungroupedRevenue, reconciliation.unassignedCost]
    if (items.every(finite)) {
      unattributedTotal = (items as number[]).reduce((sum, value) => sum + value, 0)
      bars.push({ kind: 'unattributed', name: t('admin.dashboard.groups.unattributedBar'), value: unattributedTotal })
    }
  }

  return { rows, bars, reconciliation, unattributedTotal, issues: sortGroupProfitIssues(response.issues ?? []) }
}
