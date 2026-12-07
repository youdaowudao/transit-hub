import type { MarginChangeResponse, MarginPeriod } from '@/modules/admin/types/marginChange'

export const marginScope = { workspaceAdminAccountId: 'workspace-a', workspaceCreatedAt: '2026-01-01T00:00:00Z' }

export const marginPeriod = (overrides: Partial<MarginPeriod> = {}): MarginPeriod => ({
  from: '2026-12-06', to: '2026-12-06', validDates: ['2026-12-06'], notSettledDates: [], incompleteDates: [], partialDates: [],
  revenue: 1000, discount: 100, upstream: 400, operating: 500,
  upstreamShare: 0.4, otherShare: 0.1, discountShare: 0.1, margin: 0.5556,
  ...overrides,
})

export const marginResponse = (overrides: Partial<MarginChangeResponse> = {}): MarginChangeResponse => ({
  ...marginScope,
  mode: 'today_vs_7d',
  current: marginPeriod(),
  previous: marginPeriod({ from: '2026-11-29', to: '2026-12-05', revenue: 7000, upstreamShare: 0.3, otherShare: 0.1, discountShare: 0.1, margin: 0.6667 }),
  effects: { upstream: -0.1, other: 0, discount: 0, total: -0.111 },
  groups: [
    { groupId: '1', groupName: '低毛利分组', currentShare: 0.6, previousShare: 0.4, change: 0.2 },
    { groupId: '2', groupName: '高毛利分组', currentShare: 0.4, previousShare: 0.6, change: -0.2 },
  ],
  observedAt: '2026-12-06T04:00:00Z',
  ...overrides,
})
