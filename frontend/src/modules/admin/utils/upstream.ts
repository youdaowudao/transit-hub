import { t } from '@/locales'
import type { DisplayCurrency, SiteSyncState, UpstreamGroupInfo, UpstreamMetricValue, UpstreamSite, UpstreamSiteResponse } from '../types/upstream'

export const upstreamRefreshRejectedKey = 'admin.upstream.errors.refreshTokenRejected'
export const upstreamAuthPauseHelp = '上次延长登录有效期时被上游拒绝，本站已暂停自动访问。请点“编辑站点”，用原账号重新登录；原资料和历史费用保留，不会直接修改主站账号。'

export const upstreamSiteAuthPaused = (site: Pick<UpstreamSite, 'platform' | 'status' | 'errorKey'>): boolean => (
  site.platform === 'sub2api' && site.status === 'error' && site.errorKey === upstreamRefreshRejectedKey
)

export const upstreamSiteAuthUnconfirmed = (site: Pick<UpstreamSite, 'platform' | 'status' | 'errorKey'>, state?: SiteSyncState): boolean => (
  site.platform === 'sub2api' && !upstreamSiteAuthPaused(site) && state?.phase === 'error' && state.errorKey === upstreamRefreshRejectedKey
)

export interface UpstreamLink {
  href: string
  host: string
  disabledReason: string
}

// Browser links only. Never use a website fallback for an API request/session.
export const parseUpstreamLink = (value?: string): UpstreamLink => {
  const href = value?.trim() ?? ''
  try {
    if (!/^https?:\/\//i.test(href) || /[\s\u0000-\u001f\u007f]/u.test(href)) throw new Error('invalid link')
    const parsed = new URL(href)
    if (!parsed.hostname || parsed.username || parsed.password) throw new Error('invalid link')
    return { href, host: parsed.host, disabledReason: '' }
  } catch {
    return { href: '', host: '', disabledReason: '请先填写有效的网站地址，再打开网站获取登录信息。' }
  }
}

export const upstreamWebsiteLink = (site: { websiteUrl?: string; baseUrl?: string }): UpstreamLink => {
  const website = site.websiteUrl?.trim() ?? ''
  const result = parseUpstreamLink(website || site.baseUrl)
  if (!result.disabledReason) return result
  return { ...result, disabledReason: website
    ? '这个站点以前单独保存的网站链接格式不对，暂时无法打开，不会修改主站；请联系维护人员清除这个旧链接。'
    : '这个站点保存的网站地址为空或格式不对，暂时无法打开；请到上游站点编辑网站地址后重试，不会修改主站。' }
}

// Only legacy responses use a net object in place of the explicit setting.
export const isVideoSite = (site: UpstreamSiteResponse): boolean =>
  site.settings?.videoSite ?? (site.metrics?.todayNetConsume != null)

export const verifiedCurrency = (currency?: DisplayCurrency) => {
  if (!currency?.verifiedAt || currency.verifiedAt < 0 || !Number.isFinite(new Date(currency.verifiedAt).getTime()) ||
      !currency.rate || !Number.isFinite(currency.rate) || currency.rate <= 0) return
  const { mode, rate, symbol } = currency
  if (mode === 'USD' && rate === 1) return { mode, rate, label: '美元' }
  if (mode === 'CNY') return { mode, rate, label: `人民币 ×${rate}`, symbol: '¥' }
  if (mode === 'CUSTOM' && symbol?.trim()) return { mode, rate, label: `自定义单位 ×${rate}`, symbol }
  if (mode === 'TOKENS') return { mode, rate, label: '额度' }
}

export const amountMetricDisplay = (site: UpstreamSite, metric: UpstreamMetricValue): string | null => {
  if (metric.value == null || site.rechargeRate <= 0) return null
  const amount = metric.value * site.rechargeRate
  return Number.isFinite(amount) ? t('admin.upstream.currency.amountValue', { amount: amount.toFixed(2) }) : null
}

export const usdMetricDisplay = (metric: UpstreamMetricValue): string => {
  if (metric.display.toUpperCase().includes('USD')) return metric.display
  return t('admin.upstream.currency.usdValue', { amount: metric.display })
}

export const formatUpstreamAmount = (currency: ReturnType<typeof verifiedCurrency>, value?: number | null, usd?: string): string => {
  if (!currency || value == null || !Number.isFinite(value)) return '—'
  const amount = value * currency.rate
  if (!Number.isFinite(amount)) return '—'
  if (currency.mode === 'USD') return usd ?? `${value.toFixed(4)} USD`
  if (currency.mode === 'TOKENS') return `${Math.round(amount)} 点`
  return `${currency.symbol}${amount.toFixed(2)}`
}

export type UpstreamSortField = 'balance' | 'todayConsume' | 'historyRecharge'
export type UpstreamSortDirection = 'asc' | 'desc'

const metricAmountValue = (site: UpstreamSite, field: UpstreamSortField): number | null => {
  const metric = site.metrics[field]
  if (metric.value === null || !Number.isFinite(metric.value) || site.rechargeRate <= 0 || !Number.isFinite(site.rechargeRate)) return null
  const value = metric.value * site.rechargeRate
  return Number.isFinite(value) ? value : null
}

const compareSitesByName = (first: UpstreamSite, second: UpstreamSite): number => {
  const nameDiff = first.name.localeCompare(second.name)
  if (nameDiff !== 0) return nameDiff
  return first.id.localeCompare(second.id)
}

export function sortUpstreamSites(
  sites: UpstreamSite[],
  field: UpstreamSortField,
  direction: UpstreamSortDirection,
): UpstreamSite[] {
  return [...sites].sort((first, second) => {
    if (first.enabled !== second.enabled) return first.enabled ? -1 : 1
    if (!first.enabled) return compareSitesByName(first, second)
    // 启用站点中置顶的排最前；两组内部仍按当前排序字段和方向。
    const firstPinned = first.pinned === true
    if (firstPinned !== (second.pinned === true)) return firstPinned ? -1 : 1

    const firstValue = metricAmountValue(first, field)
    const secondValue = metricAmountValue(second, field)
    if (firstValue === null || secondValue === null) {
      if (firstValue === null && secondValue === null) return compareSitesByName(first, second)
      return firstValue === null ? 1 : -1
    }

    const diff = direction === 'asc' ? firstValue - secondValue : secondValue - firstValue
    if (diff !== 0) return diff
    return compareSitesByName(first, second)
  })
}

export const costFailureText = (reason?: string): string => {
  if (!reason) return ''
  if (/^(?:admin|auth|dashboard)\.[A-Za-z0-9_.]+$/.test(reason)) return t(reason)
  const known: Record<string, string> = {
    shared_source: '成本来源被多个分组共享，暂不归属',
    unresolved_source: '上游来源无法唯一确认',
    sample_decode_failed: '费用记录无法读取，请同步这个站点重试；不会修改主站。',
    retained_sample: '沿用最近一次已确认费用，可同步这个站点重新读取；不会修改主站。',
    auth_401: '上游未接受登录资料，请核查上游登录后同步这个站点重试；不会修改主站。',
    auth_403: '上游拒绝费用读取，具体原因尚未确认，请到上游核查当天消费记录后重试；不会修改主站。',
    network: '费用读取时无法连接上游，请检查连接后同步这个站点重试；不会修改主站。',
    invalid_response: '上游返回的费用字段或日期不完整，费用未更新；请到上游核查当天消费记录后同步这个站点重试；不会修改主站。',
    sample_unavailable: '今日费用暂无法读取，可同步这个站点重试；不会修改主站。',
    date_mismatch: '这份费用不属于新加坡今天，请同步这个站点重新读取；不会修改主站。',
    stale: '最近的费用记录已经过期，请同步这个站点重新读取；不会修改主站。',
    fetch_error: '今日费用暂无法读取，具体原因尚未确认，请到上游核查当天消费记录后同步这个站点重试；不会修改主站。',
  }
  return known[reason] ?? reason
}

export const singaporeDay = (time: number): string => new Intl.DateTimeFormat('sv-SE', {
  timeZone: 'Asia/Singapore', year: 'numeric', month: '2-digit', day: '2-digit',
}).format(time)

export const groupCostObservedTime = (value?: string | number | null): string => {
  const time = typeof value === 'number' ? new Date(value).getTime() : value ? Date.parse(value) : NaN
  return Number.isFinite(time) ? new Intl.DateTimeFormat('sv-SE', {
    timeZone: 'Asia/Singapore', year: 'numeric', month: '2-digit', day: '2-digit',
    hour: '2-digit', minute: '2-digit', second: '2-digit', hourCycle: 'h23',
  }).format(time) : '时间无法确认'
}

// Display-only guard for an open modal. Never change shared list/cache data.
export const groupCostForDisplay = (group: UpstreamGroupInfo, now = Date.now()): UpstreamGroupInfo => {
  const observed = group.costObservedAt ? Date.parse(group.costObservedAt) : NaN
  let unavailable = ''
  if (!Number.isFinite(observed)) unavailable = '上次读取时间无法确认'
  else if (observed > now) unavailable = `上次读取时间 ${groupCostObservedTime(group.costObservedAt)} 晚于当前时间，时间无法确认`
  else if (singaporeDay(observed) !== singaporeDay(now)) unavailable = `上次读取于 ${groupCostObservedTime(group.costObservedAt)}，不属于新加坡今天`
  else if (now - observed > 90 * 60_000) unavailable = `上次读取于 ${groupCostObservedTime(group.costObservedAt)}，记录已超过九十分钟`
  else if (group.todayCost == null || !Number.isFinite(group.todayCost) || group.todayCost < 0 || group.costMode === 'unknown') unavailable = '今天尚未取得可用的分组费用'
  if (unavailable) {
    const reason = costFailureText(group.costReason)
    const expired = Number.isFinite(observed) && observed <= now && (singaporeDay(observed) !== singaporeDay(now) || now - observed > 90 * 60_000)
    return {
      ...group, todayCost: null, costMode: 'unknown', unattributedCost: null,
      costReason: `当前没有可用的今日费用；${unavailable}。${reason ? `${expired ? '历史说明：' : ''}${reason}。` : ''}请关闭弹窗后同步这个站点；不会修改主站。`,
    }
  }
  return { ...group, costMode: group.costMode === 'retained' || now - observed > 15 * 60_000 ? 'retained' : group.costMode }
}

export const nextSingaporeMidnight = (now: number): number =>
  Date.parse(`${singaporeDay(now)}T00:00:00+08:00`) + 24 * 60 * 60_000

export const nextGroupCostDisplayBoundary = (groups: UpstreamGroupInfo[], now = Date.now()): number => {
  let next = nextSingaporeMidnight(now)
  for (const group of groups) {
    const observed = group.costObservedAt ? Date.parse(group.costObservedAt) : NaN
    if (!Number.isFinite(observed) || observed > now) continue
    for (const minutes of [15, 90]) {
      // The backend uses <=: recompute one millisecond beyond the boundary.
      const boundary = observed + minutes * 60_000 + 1
      if (boundary > now) next = Math.min(next, boundary)
    }
  }
  return next
}
