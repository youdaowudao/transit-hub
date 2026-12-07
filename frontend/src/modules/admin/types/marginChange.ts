import type { OperatingInsightsScope } from './operatingInsights'

/** 对比方式：今天对比最近 7 天，或最近 7 天对比前 7 天。 */
export type MarginChangeMode = 'today_vs_7d' | '7d_vs_prev7d'

export type MarginChangeScope = OperatingInsightsScope

/** 一段时间的整体数字；没有有效日期、或分母不大于 0 时对应字段为 null（与 0 区分）。 */
export interface MarginPeriod {
  from: string
  to: string
  validDates: string[]
  /** 还没有日结的日期（T23a）。 */
  notSettledDates: string[]
  /** 已日结但金额不全的日期（T23b）。 */
  incompleteDates: string[]
  /** 计入了、但有站点成本没读到的日期（T23e）。 */
  partialDates: string[]
  revenue: number | null
  discount: number | null
  upstream: number | null
  operating: number | null
  upstreamShare: number | null
  otherShare: number | null
  discountShare: number | null
  margin: number | null
  todayObservedAt?: string | null
}

/** 三项影响，单位是利润率的小数差（×100 为百分点），三项之和等于利润率的变化。 */
export interface MarginEffects {
  upstream: number
  other: number
  discount: number
  total: number
}

export interface MarginGroupShare {
  groupId: string
  groupName: string
  currentShare: number | null
  previousShare: number | null
  change: number | null
}

export interface MarginChangeResponse extends MarginChangeScope {
  mode: MarginChangeMode
  current: MarginPeriod
  previous: MarginPeriod
  effects: MarginEffects | null
  groups: MarginGroupShare[]
  observedAt: string
}
