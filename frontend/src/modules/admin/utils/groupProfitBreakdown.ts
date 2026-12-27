import { t } from '@/locales'
import { formatAmount } from './dashboard'
import type {
  GroupProfitAccount,
  GroupProfitIssue,
  GroupProfitIssueKind,
  GroupProfitReconciliation,
  GroupProfitTodayResponse,
} from '../api/dashboardAdmin'

/** 图里单独列出的分组数；其余合并成一根“其余分组”。 */
export const GROUP_PROFIT_CHART_TOP = 5

interface GroupProfitAccountRow extends GroupProfitAccount {
  profit: number
  margin: number | null
  flagged: boolean
}

export interface GroupProfitRow {
  groupId: string
  groupName: string
  revenue: number
  cost: number
  profit: number
  /** 毛利率 = 利润 ÷ 营收；营收不大于 0 时没有意义，为 null。 */
  margin: number | null
  accounts: GroupProfitAccountRow[]
  flaggedAccountCount: number
  otherRevenue: number
  pending: boolean
  estimated: boolean
}

export type GroupProfitBarKind = 'group' | 'others'

export interface GroupProfitBar {
  kind: GroupProfitBarKind
  name: string
  value: number
  provisional?: boolean
  /** 只有分组柱有营收、成本；tooltip 显示营收、分摊成本、利润。 */
  revenue?: number
  cost?: number
}

export interface GroupProfitView {
  rows: GroupProfitRow[]
  bars: GroupProfitBar[]
  reconciliation: GroupProfitReconciliation
  ungrouped: GroupProfitRow | undefined
  issues: GroupProfitIssue[]
}

// 提醒的显示顺序（PLAN A6）：T10、T11、T11b、T12、T14、T13b、T13c、T16、T13、T17a。
const ISSUE_ORDER: GroupProfitIssueKind[] = [
  'unlinked_key_cost',
  'duplicate_connection',
  'duplicate_connection_same_group',
  'cost_without_usage',
  'site_unsplittable',
  'site_cost_missing',
  'group_cost_pending',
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

const profitMargin = (profit: number, revenue: number): number | null => revenue > 0 ? profit / revenue : null
const LOW_ACCOUNT_MARGIN_GAP = 0.10
const accountAlertMinimum = 1

/** 没有分组的用量在主站里是 0 号分组，页面显示为“未设置分组”；有编号但没有名称的分组显示为“分组 编号”，不能混进“未设置分组”。 */
export const groupProfitDisplayName = (groupId: string, groupName: string): string => {
  if (groupId === '0') return t('admin.dashboard.groups.ungroupedName')
  if (!groupName.trim()) return t('admin.dashboard.groups.unnamedGroup', { id: groupId })
  return groupName
}

/** 只对真实分组排序和绘制柱子。0 号分组的用量单独展示。 */
export const buildGroupProfitView = (response: GroupProfitTodayResponse): GroupProfitView => {
  const allRows: GroupProfitRow[] = (response.groups ?? [])
    .map((group) => {
      const revenue = finite(group.revenue) ? group.revenue : 0
      const cost = finite(group.cost) ? group.cost : 0
      const profit = finite(group.profit) ? group.profit : revenue - cost
      const otherRevenue = finite(group.otherRevenue) ? group.otherRevenue : 0
      const pending = Math.abs(otherRevenue) > 1e-9
      const estimated = (group.accounts ?? []).some(account => account.estimated)
      const margin = pending ? null : profitMargin(profit, revenue)
      const accounts = (group.accounts ?? []).map(account => {
        const accountProfit = account.revenue - account.cost
        const accountMargin = profitMargin(accountProfit, account.revenue)
        // 用毛利率原始差值比较，去掉浮点尾差。
        const lowMargin = !estimated && margin !== null && accountMargin !== null
          && Number((margin - accountMargin).toFixed(10)) >= LOW_ACCOUNT_MARGIN_GAP
        const largerAmount = Math.max(Math.abs(account.revenue), Math.abs(account.cost))
        const flagged = !account.estimated && (lowMargin || account.revenue < 0 || accountProfit < 0)
          && largerAmount > accountAlertMinimum
          && formatAmount(largerAmount) !== formatAmount(accountAlertMinimum)
        return { ...account, profit: accountProfit, margin: accountMargin, flagged }
      })
      return {
        groupId: group.groupId,
        groupName: groupProfitDisplayName(group.groupId, group.groupName ?? ''),
        revenue,
        cost,
        profit,
        margin,
        accounts,
        flaggedAccountCount: accounts.filter(account => account.flagged).length,
        otherRevenue,
        pending,
        estimated,
      }
    })
  const ungrouped = allRows.find(row => row.groupId === '0')
  const rows = allRows.filter(row => row.groupId !== '0')
    .map((row, index) => ({ row, index }))
    .sort((a, b) => b.row.profit - a.row.profit || a.index - b.index)
    .map(({ row }) => row)

  const chartLabel = (name: string, pending: boolean, estimated: boolean) => {
    if (pending) return `${name}（${t('admin.dashboard.groups.profit.pending')}）`
    if (estimated) return `${name}（${t('admin.dashboard.groups.profit.estimated')}）`
    return name
  }
  const bars: GroupProfitBar[] = rows.slice(0, GROUP_PROFIT_CHART_TOP).map((row) => ({
    kind: 'group', name: chartLabel(row.groupName, row.pending, row.estimated),
    value: row.profit, revenue: row.revenue, cost: row.cost, provisional: row.pending || row.estimated,
  }))
  const rest = rows.slice(GROUP_PROFIT_CHART_TOP)
  if (rest.length > 0) {
    bars.push({
      kind: 'others',
      name: chartLabel(t('admin.dashboard.groups.othersBar'), rest.some(row => row.pending), rest.some(row => row.estimated)),
      value: rest.reduce((sum, row) => sum + row.profit, 0),
      revenue: rest.reduce((sum, row) => sum + row.revenue, 0),
      cost: rest.reduce((sum, row) => sum + row.cost, 0),
    })
  }

  const reconciliation: GroupProfitReconciliation = response.reconciliation ?? { checkable: false }
  return { rows, bars, reconciliation, ungrouped, issues: sortGroupProfitIssues(response.issues ?? []) }
}
