import { describe, expect, it } from 'vitest'

import { buildGroupProfitView, groupProfitDisplayName, sortGroupProfitIssues, GROUP_PROFIT_CHART_TOP } from '@/modules/admin/utils/groupProfitBreakdown'
import type { GroupProfitIssueKind } from '@/modules/admin/api/dashboardAdmin'
import { profitIssue, profitResponse } from './fixtures/groupProfit'

const group = (id: string, revenue: number, cost: number, name = `分组${id}`) => ({
  groupId: id, groupName: name, revenue, cost, profit: revenue - cost, accounts: [], otherRevenue: revenue,
})

describe('buildGroupProfitView', () => {
  it('sorts groups by profit, keeping the backend order for ties, and computes margin from revenue', () => {
    const view = buildGroupProfitView(profitResponse({ groups: [group('a', 10, 0), group('b', 100, 20), group('c', 10, 0), group('d', 0, 5)] }))
    expect(view.rows.map(row => row.groupId)).toEqual(['b', 'a', 'c', 'd'])
    expect(view.rows[0].margin).toBeCloseTo(0.8)
    expect(view.rows[3].margin).toBeNull() // 营收为 0 时没有毛利率
    expect(view.rows[3].profit).toBe(-5)
  })

  it('charts the top five groups and merges the rest into one "其余分组" bar', () => {
    const groups = Array.from({ length: 8 }, (_, i) => group(String(i + 1), 100 - i * 10, 0))
    const view = buildGroupProfitView(profitResponse({ groups }))
    const bars = view.bars.filter(bar => bar.kind !== 'unattributed')
    expect(bars).toHaveLength(GROUP_PROFIT_CHART_TOP + 1)
    expect(bars.slice(0, 5).every(bar => bar.kind === 'group')).toBe(true)
    const others = bars[5]
    expect(others.kind).toBe('others')
    expect(others.name).toBe('其余分组')
    expect(others.value).toBe(50 + 40 + 30) // 第 6、7、8 名的利润之和
    expect(others.revenue).toBe(120)
  })

  it('has no "其余分组" bar when there are five groups or fewer', () => {
    const view = buildGroupProfitView(profitResponse({ groups: [group('1', 5, 0), group('2', 4, 0)] }))
    expect(view.bars.some(bar => bar.kind === 'others')).toBe(false)
  })

  it('adds the "没算进分组的部分" bar as the sum of the four items only when the total can be checked', () => {
    const view = buildGroupProfitView(profitResponse())
    const last = view.bars[view.bars.length - 1]
    expect(last.kind).toBe('unattributed')
    expect(last.value).toBeCloseTo(-5 - 10 + 10 - 40)
    expect(view.unattributedTotal).toBeCloseTo(-45)
  })

  it('draws no "没算进分组的部分" bar when the total cannot be checked', () => {
    const view = buildGroupProfitView(profitResponse({ reconciliation: { checkable: false, reason: '首页今天还没有保存过实时数据' } }))
    expect(view.bars.some(bar => bar.kind === 'unattributed')).toBe(false)
    expect(view.unattributedTotal).toBeNull()
    expect(view.rows).toHaveLength(2)
  })

  it('draws no unattributed bar when a checkable response is missing an item', () => {
    const base = profitResponse().reconciliation
    const view = buildGroupProfitView(profitResponse({ reconciliation: { ...base, discount: undefined } }))
    expect(view.unattributedTotal).toBeNull()
  })

  it('treats missing lists and non-finite amounts as empty / zero rather than failing', () => {
    const view = buildGroupProfitView({ ...profitResponse(), groups: undefined as never, issues: undefined as never, reconciliation: undefined as never })
    expect(view.rows).toEqual([])
    expect(view.issues).toEqual([])
    expect(view.reconciliation).toEqual({ checkable: false })
    const odd = buildGroupProfitView(profitResponse({ groups: [{ ...group('x', Number.NaN, Number.POSITIVE_INFINITY), profit: Number.NaN }] }))
    expect(odd.rows[0]).toMatchObject({ revenue: 0, cost: 0, profit: 0, margin: null })
  })

  it('shows only group 0 as "未设置分组"; a group with an id but no name is "分组 编号"', () => {
    expect(groupProfitDisplayName('0', '')).toBe('未设置分组')
    expect(groupProfitDisplayName('0', '随便什么名字')).toBe('未设置分组')
    expect(groupProfitDisplayName('7', '  ')).toBe('分组 7')
    expect(groupProfitDisplayName('7', '正式分组')).toBe('正式分组')
  })
})

describe('sortGroupProfitIssues', () => {
  it('orders issues T10, T11, T11b, T12, T14, T13b, T13c, T16, T13, T17a and keeps the original order inside a kind', () => {
    const kinds: GroupProfitIssueKind[] = [
      'multi_key_pool', 'share_estimated', 'merged_key_unsplittable', 'site_cost_missing', 'site_unsplittable',
      'account_read_failed', 'cost_without_usage', 'duplicate_connection_same_group', 'duplicate_connection', 'unlinked_key_cost',
    ]
    const issues = [...kinds.map(kind => profitIssue({ kind })), profitIssue({ kind: 'unlinked_key_cost', keyName: 'second' })]
    const sorted = sortGroupProfitIssues(issues)
    expect(sorted.map(issue => issue.kind)).toEqual([
      'unlinked_key_cost', 'unlinked_key_cost', 'duplicate_connection', 'duplicate_connection_same_group', 'cost_without_usage',
      'account_read_failed', 'site_unsplittable', 'site_cost_missing', 'merged_key_unsplittable', 'share_estimated', 'multi_key_pool',
    ])
    expect(sorted[1].keyName).toBe('second')
  })

  it('puts an unknown kind after the known ones instead of dropping it', () => {
    const sorted = sortGroupProfitIssues([{ kind: 'future_kind' } as never, profitIssue({ kind: 'multi_key_pool' })])
    expect(sorted.map(issue => issue.kind)).toEqual(['multi_key_pool', 'future_kind'])
  })
})
