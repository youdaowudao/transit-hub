import type { GroupProfitIssue, GroupProfitTodayResponse } from '@/modules/admin/api/dashboardAdmin'

/** 一份可核对、没有提醒的分组利润响应：两个分组，合计与首页净利润一致。 */
export const profitResponse = (overrides: Partial<GroupProfitTodayResponse> = {}): GroupProfitTodayResponse => ({
  workspaceAdminAccountId: 'workspace-a',
  date: '2026-08-22',
  groups: [
    {
      groupId: '1', groupName: '分组一', revenue: 100, cost: 60, profit: 40, otherRevenue: 40,
      accounts: [{ accountId: '10', accountName: '账号十', revenue: 60, cost: 60 }],
    },
    { groupId: '2', groupName: '分组二', revenue: 40, cost: 0, profit: 40, otherRevenue: 40, accounts: [] },
  ],
  attributedRevenue: 140,
  attributedCost: 60,
  reconciliation: {
    checkable: true, liveObservedAt: '2026-10-05T03:00:00Z', costMode: 'exact',
    discount: -5, otherCost: -10, ungroupedRevenue: 10, unassignedCost: -40, total: 35, netProfit: 35, matched: true,
  },
  issues: [],
  collectedAt: '2026-10-05T03:04:00Z',
  ...overrides,
})

export const profitIssue = (overrides: Partial<GroupProfitIssue> & Pick<GroupProfitIssue, 'kind'>): GroupProfitIssue => ({ ...overrides })
