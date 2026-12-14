import type { DisplayCurrency, UpstreamSiteResponse } from '@/modules/admin/types/upstream'

export function amountSites(day: string, now: number) {
  const metric = (value: number) => ({ value, display: String(+value.toFixed(4)) })
  const cny: DisplayCurrency = { mode: 'CNY', rate: 7.3, attemptedAt: now, verifiedAt: now }
  const site = (id: string, name: string, displayCurrency?: DisplayCurrency, rechargeRate = 1): UpstreamSiteResponse => {
    const platform = displayCurrency ? 'newapi' : 'sub2api'
    const group = { id: 'default', name: '默认分组', platform: 'openai', multiplier: 1, multiplierDisplay: '1x', todayCost: 8, costObservedAt: new Date(now).toISOString() }
    return {
      id, name, baseUrl: `https://${id}.fixture.invalid`, platform, requestedPlatform: platform,
      account: 'fixture', enabled: true, status: 'connected', errorKey: null, rechargeRate, remark: '',
      settings: { balanceThreshold: null }, lastSyncedAt: now,
      metrics: {
        balance: metric(18.8927), totalConsume: metric(6.1073), historyRecharge: metric(25),
        todayConsume: metric(3), todayConsumeDate: day, todayConsumeTimezone: 'Asia/Singapore',
        displayCurrency, group, groups: [group],
      },
    }
  }
  const a = site('alpha', '青山', cny)
  Object.assign(a.metrics, { balance: metric(5.593874), todayConsume: metric(1.039702), totalConsume: metric(1.255442), historyRecharge: metric(6.849316) })
  const video = site('video', '白鹭', { ...cny, rate: 1 })
  video.metrics.todayNetConsume = { date: day, checkedAt: now, gross: 3, value: 1.039702 }
  const failure = site('offline', '松涛', cny)
  failure.settings.videoSite = true
  failure.status = 'error'
  failure.errorKey = 'admin.upstream.errors.invalidResponse'
  failure.metrics.todayNetConsume = { date: day, checkedAt: now, error: '读取退款超时' }
  return {
    a, b: site('bravo', '远山', cny, 2),
    retained: site('cached', '雨林', { ...cny, verifiedAt: now - 86400000, error: '读取超时' }),
    sub: site('delta', '白云'), tenth: site('echo', '海风', undefined, 0.1),
    yuan: site('foxtrot', '溪流', { ...cny, rate: 1 }),
    usd: site('golf', '蓝天', { ...cny, mode: 'USD', rate: 1 }),
    custom: site('hotel', '江河', { ...cny, mode: 'CUSTOM', rate: 1, symbol: '星' }),
    unchecked: site('india', '山谷', { ...cny, verifiedAt: undefined }),
    failed: site('juliet', '晚霞', { attemptedAt: now, error: '读取超时' }),
    video, failure,
  }
}
