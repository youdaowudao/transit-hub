import type { AdminGroupHealth } from '../types/connectionHealth'
import type { UpstreamGroupInfo, UpstreamSite } from '../types/upstream'
import { groupCatalogCategoryLabel, readGroupCatalogMetadata } from './groupCatalog'
import { catalogImportPlatforms, isImportAccountPlatform } from './importPlatforms'

export const calculateEffectiveCostMultiplier = (
  multiplier: number | null | undefined,
  rechargeRate: number | null | undefined,
): number | null => {
  if (
    multiplier == null
    || rechargeRate == null
    || !Number.isFinite(multiplier)
    || !Number.isFinite(rechargeRate)
    || multiplier < 0
    || rechargeRate <= 0
  ) return null
  const cost = multiplier * rechargeRate
  return Number.isFinite(cost) ? cost : null
}

export const calculateProfitMargin = (
  saleMultiplier: number | null | undefined,
  costMultiplier: number | null,
): number | null => {
  if (
    saleMultiplier == null
    || costMultiplier == null
    || !Number.isFinite(saleMultiplier)
    || saleMultiplier <= 0
  ) return null
  return (saleMultiplier - costMultiplier) / saleMultiplier
}

export type GroupCardState = 'unconnected' | 'unscheduled' | 'scheduled' | 'missing' | 'uncertain'

const candidatePlatforms = (site: UpstreamSite, group: UpstreamGroupInfo) => {
  if (site.platform !== 'newapi') {
    const platform = group.platform?.trim().toLowerCase()
    return platform && isImportAccountPlatform(platform) ? [platform] : []
  }
  const catalog = readGroupCatalogMetadata(group)
  if (group.name.toLowerCase() === 'auto' || !catalog.categoryConfirmed || catalog.modelAvailability !== 'available') return []
  return catalog.detectedPlatforms.map(p => p.toLowerCase()).filter(p => catalogImportPlatforms.has(p) && isImportAccountPlatform(p))
}

const percent = (margin: number) => (margin * 100).toFixed(2) + '%'

export const buildMarginPreview = (
  site: UpstreamSite, group: UpstreamGroupInfo, state: GroupCardState,
  health: AdminGroupHealth[], healthReady: boolean, connected: AdminGroupHealth[],
  incomplete: boolean, margins?: ReadonlyMap<string, { margin: number | null; pending: boolean; estimated: boolean }>, healthError?: string,
) => {
  const auto = group.multiplierMode === 'auto' || (site.platform === 'newapi' && group.name.toLowerCase() === 'auto')
  const cost = auto || group.multiplierMode === 'unknown' ? null : calculateEffectiveCostMultiplier(group.multiplier, site.rechargeRate)
  const row = (sale: AdminGroupHealth) => {
    const price = sale.multiplier
    const estimate = calculateProfitMargin(price, cost)
    const actual = margins?.get(sale.id)
    return {
      id: sale.id, name: sale.name, stopped: sale.status !== 'active',
      price: price != null && Number.isFinite(price) && price > 0 ? '售价 ' + price + '×' : '售价不可用，请核对主站售价',
      estimate: auto ? '自动倍率无法按固定价格试算' : cost == null ? '成本未知，请同步本站倍率' : estimate == null ? '' : '预估 ' + percent(estimate),
      actual: !margins ? '今日尚未读取'
        : actual?.pending ? '全组今日成本待核'
        : actual?.margin == null ? '今日暂无可比营收'
        : (actual.estimated ? '全组今日估算 ' : '全组今日 ') + percent(actual.margin),
    }
  }
  const sections: { name: string; rows: ReturnType<typeof row>[] }[] = []
  const notes: string[] = []
  if (healthError) notes.push('读取主站分组失败，' + healthError + '。')
  if (!healthReady && !healthError) notes.push('正在读取主站分组，请稍候。')
  else if (healthError || health.some(g => g.accountsError)) notes.push('部分主站成员未读到，请重新打开核对。')
  let title = '接入情况待核对'
  if (state === 'missing') {
    notes.push('旧对接待清理，原记录不会用于日常调度。请稍后重新核对。')
  } else if (state === 'uncertain') {
    notes.push('暂时无法定位主站账号，请核对本站主站账号，或到分组倍率查看对接。')
  } else if (state === 'unconnected') {
    title = '尚未接入 · 按同平台售价试算'
    const platforms = candidatePlatforms(site, group)
    if (auto && !platforms.length) notes.push('自动倍率无法按固定价格试算。')
    if (!platforms.length) notes.push('没有确认可用平台，请到分组倍率核对模型和平台。')
    if (healthReady) {
      for (const platform of new Set(platforms)) {
        const candidates = health.filter(g => g.status === 'active' && g.platform?.trim().toLowerCase() === platform)
        sections.push({ name: groupCatalogCategoryLabel(platform), rows: candidates.map(row) })
      }
    }
    notes.push('仅试算，不会接入或改价。需要接入请点击原卡片。')
  } else {
    const sales = new Map(connected.map(sale => [sale.id, sale]))
    title = '已接入 · ' + sales.size + ' 个销售组'
    sections.push({ name: '', rows: [...sales.values()].map(row) })
    notes.push('按本站登记的上游分组试算。如果在上游换过组，请先核对对接。')
    if (incomplete) notes.push('部分登记的账号未确认所在分组，请核对本站主站账号。')
  }
  return { title, sections, notes }
}
