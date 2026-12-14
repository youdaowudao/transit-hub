// @vitest-environment jsdom
import { amountSites } from './fixtures/upstream-amounts'
import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { defineComponent, ref } from 'vue'
import UpstreamView from '@/modules/admin/views/UpstreamView.vue'
import { useUpstreamSites } from '@/modules/admin/composables/useUpstreamSites'
import type { UpstreamSiteForm, UpstreamSiteResponse } from '@/modules/admin/types/upstream'

const workspace = ref({ id: 'first' })
vi.mock('@/modules/admin/composables/useAdminAccounts', () => ({ useAdminAccounts: () => ({ currentAccount: workspace }) }))
vi.mock('vue-router', () => ({ useRouter: () => ({ push: vi.fn() }) }))
vi.mock('@/modules/admin/api/settings', () => ({ getStrategySettings: async () => ({ enableRefreshInterval: false }) }))
vi.mock('@/modules/admin/api/connectionHealth', () => ({ getConnectionHealthAdminGroups: async () => [] }))
vi.mock('@/modules/admin/api/mySites', () => ({ listRealConnections: async () => [] }))

const metric = (value: number) => ({ value, display: value.toFixed(4) })
const day = '2031-02-03'
const fixture = (id = 'main'): UpstreamSiteResponse => ({
  id, name: `验证-${id}`, baseUrl: 'https://fixture.invalid', platform: 'newapi', requestedPlatform: 'auto',
  account: 'fixture', enabled: true, status: 'connected', errorKey: null, rechargeRate: 2, remark: '',
  settings: { balanceThreshold: 5, videoSite: true }, lastSyncedAt: Date.now(),
  metrics: {
    balance: metric(5.593874), totalConsume: metric(1.255442), historyRecharge: metric(6.849316),
    todayConsume: metric(9), todayConsumeDate: day, todayConsumeTimezone: 'Asia/Singapore',
    todayNetConsume: { date: day, checkedAt: Date.now(), gross: 2, value: 1.039702 },
    displayCurrency: { mode: 'CNY', rate: 7.3, attemptedAt: Date.now(), verifiedAt: Date.now() },
    group: { id: '', name: '', platform: null, multiplier: null, multiplierDisplay: '-' }, groups: [],
  },
})
const video = '[aria-label="视频站"][role="switch"]'
const card = 'div.group.bg-card'
const http = vi.fn()
let sites: UpstreamSiteResponse[]
let view: VueWrapper
const openPage = async () => {
  view = mount(UpstreamView, { global: { stubs: { Teleport: true, Tooltip: { template: '<span><slot /></span>' } } } })
  await flushPromises()
  return view
}
const stats = () => view.get(card).findAll('.grid-cols-3 > div').map(cell => cell.findAll('span').map(span => span.text()))
const requestBody = () => JSON.parse(http.mock.calls.at(-1)![1].body)
const submit = async () => { await view.get('form').trigger('submit'); await flushPromises() }
const openEdit = () => view.get(card).findAll('button')[2]!.trigger('click')
beforeEach(() => {
  vi.useFakeTimers()
  vi.setSystemTime(new Date(day + 'T15:59:58Z'))
  workspace.value = { id: 'first' }
  sites = [fixture()]
  http.mockReset().mockImplementation(async (url: string) => url.endsWith('/sync-stream') ? new Response('') : Response.json(sites))
  vi.stubGlobal('fetch', http)
})
afterEach(() => {
  view?.unmount()
  vi.unstubAllGlobals()
  vi.clearAllTimers()
  vi.useRealTimers()
  localStorage.clear()
})

describe('上游站点金额与视频站', () => {
  it.each(['auto', 'sub2api', 'newapi', 'newapi-off'])('新增平台 %s 仅对手动选择的 New-API 提交开关', async platform => {
    sites = []
    const w = await openPage()
    await w.findAll('button').find(b => b.text().includes('新增站点'))!.trigger('click')
    const select = w.get('#upstream-site-platform')
    await select.setValue('newapi')
    await w.get(video).trigger('click')
    await select.setValue('auto')
    expect(w.find(video).exists()).toBe(false)
    await select.setValue(platform.split('-')[0])
    if (platform.startsWith('newapi')) {
      expect(w.get(video).attributes('aria-checked')).toBe('true')
      if (platform.endsWith('off')) await w.get(video).trigger('click')
    }
    http.mockResolvedValueOnce(Response.json(fixture()))
    await submit()
    if (platform.startsWith('newapi')) expect(requestBody().videoSite).toBe(platform === 'newapi')
    else expect(requestBody()).not.toHaveProperty('videoSite')
  })

  it('编辑取消不生效，未改不提交，失败留草稿，重试后关闭并恢复原消费', async () => {
    const w = await openPage()
    await openEdit()
    expect(w.get('[role="dialog"]').text()).not.toContain('人民币 ×7.3')
    const reads = http.mock.calls.length
    await w.get(video).trigger('click')
    await w.get('button[aria-label="取消"]').trigger('click')
    expect(http.mock.calls).toHaveLength(reads)
    await openEdit()
    expect(w.get(video).attributes('aria-checked')).toBe('true')
    http.mockResolvedValueOnce(Response.json(fixture()))
    await submit()
    expect(requestBody()).not.toHaveProperty('videoSite')
    await openEdit()
    await w.get(video).trigger('click')
    const problem = '视频站设置刚被修改，本次未保存。请重新打开站点核对后再保存，不会修改主站。'
    http.mockResolvedValueOnce(Response.json({ message: 'admin.upstream.errors.request', failure: { stage: 'save', upstreamMessage: problem } }, { status: 409 }))
    await submit()
    expect(w.get('[role="alert"]').text()).toContain(problem)
    expect(w.get(video).attributes('aria-checked')).toBe('false')
    expect(stats()[1]).toEqual(['今日消费', '15.18', '1.04 USD'])
    const closed = fixture()
    closed.settings.videoSite = false
    http.mockResolvedValueOnce(Response.json(closed))
    await submit()
    expect(requestBody().videoSite).toBe(false)
    expect(stats()[1]).toEqual(['今日消费', '131.40', '9.0000 USD'])
    expect(w.get(card).text()).not.toContain('今日净消费')
    await openEdit()
    expect(w.get(video).attributes('aria-checked')).toBe('false')
  })

  it('切换布局后跨日不再显示昨晚净额，不发起请求', async () => {
    sites.push(fixture('second'))
    const w = await openPage()
    const reads = http.mock.calls.length
    expect(stats()[1]).toEqual(['今日消费', '15.18', '1.04 USD'])
    expect(w.text()).not.toContain('已匹配退款')
    await w.get('[aria-label="列表模式"][type="button"]').trigger('click')
    const today = () => w.get('tbody tr').findAll('td')[4]!.findAll('span').map(span => span.text())
    expect(today()).toEqual(['15.18', '1.04 USD'])
    await vi.advanceTimersByTimeAsync(2000)
    expect(today()).toEqual(['- USD'])
    expect(w.text()).not.toContain('15.18')
    expect(w.text()).toContain('尚未取得今日扣费和退款')
    expect(http.mock.calls).toHaveLength(reads)
  })

  it.each([
    ['USD', 1, '$'], ['CUSTOM', 2, '<i>'], ['TOKENS', 500000, ''],
  ] as const)('%s 使用充值倍率并保留已返回的历史充值', async (mode, rate, symbol) => {
    const { metrics } = sites[0]!
    Object.assign(metrics.displayCurrency!, { mode, rate, symbol })
    delete metrics.totalConsume
    delete metrics.todayNetConsume!.gross
    const w = await openPage()
    expect(stats()[0]).toEqual(['余额', '11.19', '5.5939 USD'])
    expect(stats()[2]).toEqual(['历史充值', '13.70', '6.8493 USD'])
    expect(w.find('i').exists()).toBe(false)
    expect(w.text()).not.toContain('已匹配退款')
  })

  it('失败时仅沿用已成功的换算，刷新恢复换算，切换工作区关闭编辑', async () => {
    const { metrics } = sites[0]!
    metrics.displayCurrency!.error = '读取超时 token=mock-marker'
    const w = await openPage()
    expect(w.text()).not.toContain('mock-marker')
    expect(stats()[0]).toEqual(['余额', '81.67', '5.5939 USD'])
    const refresh = () => w.get(card).findAll('button')[0]!.trigger('click')
    const next = fixture()
    next.metrics.displayCurrency = { attemptedAt: metrics.displayCurrency!.attemptedAt, error: '单位不兼容' }
    http.mockResolvedValueOnce(Response.json(next))
    await refresh()
    await flushPromises()
    expect(stats()[0]).toEqual(['余额', '11.19', '5.5939 USD'])
    http.mockResolvedValueOnce(Response.json(fixture()))
    await refresh()
    await flushPromises()
    expect(stats()[0]).toEqual(['余额', '81.67', '5.5939 USD'])
    await openEdit()
    workspace.value = { id: 'second' }
    await flushPromises()
    expect(w.find(video).exists()).toBe(false)
    expect(w.find('[role="dialog"]').exists()).toBe(false)
  })

  it('全额退款不重复扣余额，跨日清除分组提示，原分组金额不变', async () => {
    const { metrics } = sites[0]!
    metrics.todayNetConsume!.value = 0
    metrics.groups = [{ ...metrics.group, id: 'test', name: '测试组', todayCost: 8, costObservedAt: new Date().toISOString() }]
    const w = await openPage()
    expect(stats()[1]).toEqual(['今日消费', '0.00', '0.00 USD'])
    expect(stats()[0]).toEqual(['余额', '81.67', '5.5939 USD'])
    await w.findAll('button').find(button => button.text().includes('查看可用分组'))!.trigger('click')
    await flushPromises()
    expect(w.get('[role="dialog"]').text()).toContain('分组费用仍按原消费统计')
    expect(w.get('[role="dialog"]').text()).toContain('今日费用 8.00')
    await vi.advanceTimersByTimeAsync(2000)
    expect(w.get('[role="dialog"]').text()).not.toContain('分组费用仍按原消费统计')
  })

  it('停用清掉已有扣退，重新启用要刷新后才展示新结果', async () => {
    const w = await openPage()
    expect(stats()[1]).toEqual(['今日消费', '15.18', '1.04 USD'])
    await openEdit()
    const enabled = '[role="switch"][aria-label="启用站点"]'
    const toggle = async (value: boolean) => {
      const next = fixture()
      next.enabled = value
      delete next.metrics.todayNetConsume
      http.mockResolvedValueOnce(Response.json(next))
      await w.get(enabled).trigger('click')
      await flushPromises()
      expect(w.get(enabled).attributes('aria-checked')).toBe(String(value))
      expect(w.get(video).attributes('aria-checked')).toBe('true')
      expect(stats()[1]).toEqual(['今日消费', '- USD'])
      expect(w.get(card).text()).not.toContain('15.18')
      expect(w.get(card).text()).not.toContain('131.40')
    }
    await toggle(false)
    await toggle(true)
    await w.get('button[aria-label="取消"]').trigger('click')
    expect(stats()[1]).toEqual(['今日消费', '- USD'])
    expect(w.get(card).text()).toContain('尚未取得今日扣费和退款')
    http.mockResolvedValueOnce(Response.json(fixture()))
    await w.get(card).findAll('button')[0]!.trigger('click')
    await flushPromises()
    expect(stats()[1]).toEqual(['今日消费', '15.18', '1.04 USD'])
  })

  it.each(['停用前', '停用中', '重新启用后'])('编辑在%s返回时保留新名称，不恢复失效的扣退', async order => {
    let model!: ReturnType<typeof useUpstreamSites>
    view = mount(defineComponent({ setup() { model = useUpstreamSites(); return () => null } }))
    await flushPromises()
    const saved = { ...fixture(), name: '已改名' }
    let reply!: () => void
    http.mockImplementationOnce(() => new Promise(resolve => { reply = () => resolve(Response.json(saved)) }))
    const edit = model.updateSite('main', { name: saved.name, password: '', accessToken: '', refreshToken: '' } as UpstreamSiteForm)
    const finish = async () => {
      reply()
      expect(await edit).toBe(true)
      expect(model.sites.value[0]!.name).toBe(saved.name)
    }
    if (order === '停用前') {
      await finish()
      expect(model.sites.value[0]!.metrics.todayConsume.value).toBe(1.039702)
    }
    for (const enabled of [false, true]) {
      const next = fixture()
      next.enabled = enabled
      delete next.metrics.todayNetConsume
      http.mockResolvedValueOnce(Response.json(next))
      await model.setSiteEnabled('main', enabled)
      if (!enabled && order === '停用中') await finish()
      expect(model.sites.value[0]!.enabled).toBe(enabled)
      expect(model.sites.value[0]!.metrics.todayConsume.value).toBeNull()
    }
    if (order === '重新启用后') await finish()
    const site = model.sites.value[0]!
    expect(site.name).toBe(saved.name)
    expect(site.enabled).toBe(true)
    expect(site.settings.videoSite).toBe(true)
    expect(site.metrics.todayConsume.value).toBeNull()
    expect(site.metrics.todayNetConsume?.gross).toBeUndefined()
    expect(site.metrics.todayConsumeErrorDetail).toContain('尚未取得今日扣费和退款')
    expect(site.metrics.balance.value).toBe(5.593874)
    const fresh = { ...saved, metrics: { ...saved.metrics, todayNetConsume: { ...saved.metrics.todayNetConsume!, value: 0 } } }
    http.mockResolvedValueOnce(Response.json(fresh))
    await model.refreshSingleSite('main')
    expect(model.sites.value[0]!.metrics.todayConsume.value).toBe(0)
    expect(model.sites.value[0]!.metrics.todayNetConsume?.gross).toBe(2)
  })

  it.each([true, false])('停用再启用后旧流式结果不能带回之前的退款，期间普通保存 %s', async save => {
    let model!: ReturnType<typeof useUpstreamSites>
    view = mount(defineComponent({ setup() { model = useUpstreamSites(); return () => null } }))
    await flushPromises()
    let finish!: () => void
    http.mockImplementationOnce(() => new Promise(resolve => { finish = () => resolve(new Response('data: ' + JSON.stringify({ event: 'done', siteId: 'main', site: fixture() }) + '\n\n')) }))
    const stream = model.streamRefreshSites()
    for (const enabled of [false, true]) {
      const next = fixture()
      next.enabled = enabled
      delete next.metrics.todayNetConsume
      http.mockResolvedValueOnce(Response.json(next))
      await model.setSiteEnabled('main', enabled)
    }
    if (save) {
      const edited = fixture()
      edited.metrics.todayNetConsume = { date: day, error: '尚未取得今日扣费和退款' }
      http.mockResolvedValueOnce(Response.json(edited))
      expect(await model.updateSite('main', { password: '', accessToken: '', refreshToken: '' } as UpstreamSiteForm)).toBe(true)
    }
    finish()
    await stream
    const site = model.sites.value[0]!
    expect(site.enabled).toBe(true)
    expect(site.settings.videoSite).toBe(true)
    if (save) expect(site.metrics.todayNetConsume?.error).toContain('尚未取得今日扣费和退款')
    else expect(site.metrics.todayNetConsume).toBeUndefined()
    expect(site.metrics.todayConsume.value).toBeNull()
  })

  it.each([false, true])('先返回阈值 = %s，保存关闭后旧流式、旧版列表不能恢复净额', async thresholdFirst => {
    let model!: ReturnType<typeof useUpstreamSites>
    view = mount(defineComponent({ setup() { model = useUpstreamSites(); return () => null } }))
    await flushPromises()
    let finishStream!: () => void
    let finishThreshold!: () => void
    let finishEdit!: () => void
    const closed = fixture()
    closed.settings.videoSite = false
    http.mockImplementationOnce(() => new Promise(resolve => { finishStream = () => resolve(new Response('data: ' + JSON.stringify({ event: 'done', siteId: 'main', site: fixture() }) + '\n\n')) }))
    http.mockImplementationOnce(() => new Promise(resolve => { finishThreshold = () => resolve(Response.json(fixture())) }))
    http.mockImplementationOnce(() => new Promise(resolve => { finishEdit = () => resolve(Response.json(closed)) }))
    const stream = model.streamRefreshSites()
    const threshold = model.saveSiteSettings('main', { balanceThreshold: null, videoSite: true })
    expect(requestBody()).toEqual({ balanceThreshold: null })
    const edit = model.updateSite('main', { videoSite: false, password: '', accessToken: '', refreshToken: '' } as UpstreamSiteForm)
    if (thresholdFirst) { finishThreshold(); await threshold; finishEdit(); await edit }
    else { finishEdit(); await edit; finishThreshold(); await threshold }
    finishStream()
    await stream
    expect(model.sites.value[0]!.settings).toEqual({ balanceThreshold: null, videoSite: false })
    expect(model.sites.value[0]!.metrics.todayNetConsume).toBeUndefined()
    delete sites[0]!.settings.videoSite
    await model.loadSites()
    expect(model.sites.value[0]!.settings.videoSite).toBe(false)
    expect(model.sites.value[0]!.metrics.todayConsume.value).toBe(9)
  })
})

describe('上游卡片与表格金额', () => {
  const titles = ['余额', '今日消费', '历史充值']
  const layouts = [card, 'tbody tr']
  const samples = () => amountSites(day, Date.now())
  const showList = () => view.get('button[aria-label="列表模式"]').trigger('click')
  const findSite = (selector: string, site: UpstreamSiteResponse) =>
    view.findAll(selector).find(row => row.get('a').text() === site.name)!
  const cells = (selector: string, site: UpstreamSiteResponse) => {
    const row = findSite(selector, site)
    return selector === card ? row.findAll('.grid-cols-3 > div') : row.findAll('td').slice(3, 6)
  }
  const check = (selector: string, site: UpstreamSiteResponse, amounts: string[], usd: string[]) => {
    const row = findSite(selector, site)
    const lines = cells(selector, site).map(cell => cell.findAll('span').map(span => span.text()))
    expect(lines, site.name).toEqual(amounts.map((value, i) =>
      [...(selector === card ? [titles[i]] : []), value, usd[i] + ' USD']))
    expect(row.text()).not.toMatch(/¥|人民币|金额说明|核算|累计获得额度|今日净消费|当日净额|估算|视频站/)
  }
  const normal = ['18.89', '3.00', '25.00']
  const raw = ['18.8927', '3', '25']

  it.each(layouts)('R1 %s 人民币换算与站点身份无关，沿用已核实的旧汇率', async selector => {
    const { a, b, retained } = samples()
    sites = [a, b, retained]
    await openPage()
    if (selector !== card) await showList()
    check(selector, a, ['40.84', '7.59', '50.00'], ['5.5939', '1.0397', '6.8493'])
    check(selector, b, ['275.83', '43.80', '365.00'], raw)
    check(selector, retained, ['137.92', '21.90', '182.50'], raw)
  })

  it.each(layouts)('R2 %s 保留原有标题、两行金额和站名', async selector => {
    const { sub, tenth, yuan, usd, custom, unchecked, failed } = samples()
    sites = [sub, tenth, yuan, usd, custom, unchecked, failed]
    await openPage()
    if (selector !== card) {
      await showList()
      expect(view.findAll('thead button').map(button => button.text())).toEqual(titles)
    }
    for (const site of sites) check(selector, site, site === tenth ? ['1.89', '0.30', '2.50'] : normal, raw)
    expect(view.text()).not.toContain('金额说明')
  })

  it.each([0, 1, 2])('R3 第 %i 列升降序均按换算值排列', async index => {
    const { a, usd } = samples()
    sites = [a, usd]
    await openPage()
    await showList()
    const header = view.findAll('th[aria-sort]')[index]!
    for (let n = 0; n < 2; n++) {
      await header.get('button').trigger('click')
      const descending = index === 1 ? n === 1 : n === 0
      expect(header.attributes('aria-sort')).toBe(descending ? 'descending' : 'ascending')
      expect(view.findAll('tbody tr').map(row => row.get('a').text())).toEqual(descending ? [a.name, usd.name] : [usd.name, a.name])
    }
  })

  it.each([{ rate: undefined }, { rate: 0 }, { rate: -1 }, { verifiedAt: 0 }, { mode: 'CUSTOM' }, { mode: 'TOKENS' }, { platform: 'sub2api' }])('R4 %j 不使用上游汇率', async change => {
    const { b } = samples()
    if ('platform' in change) b.platform = 'sub2api'
    else Object.assign(b.metrics.displayCurrency!, change)
    sites = [b]
    await openPage()
    check(card, b, ['37.79', '6.00', '50.00'], raw)
  })

  it('R5 默认视频站显示当日净额，保留开关保存，移除额外说明', async () => {
    const { video: sample } = samples()
    sites = [sample]
    await openPage()
    check(card, sample, ['18.89', '1.04', '25.00'], ['18.8927', '1.04', '25'])
    await view.get(card).findAll('.border-t button')[2]!.trigger('click')
    expect(view.get(video).attributes('aria-checked')).toBe('true')
    expect(view.get('[role="dialog"]').text()).not.toMatch(/上游按|核对时间|金额说明/)
    await view.get(video).trigger('click')
    http.mockResolvedValueOnce(Response.json({ ...sample, settings: { ...sample.settings, videoSite: false } }))
    await submit()
    expect(requestBody().videoSite).toBe(false)
    await showList()
    check('tbody tr', sample, normal, raw)
  })

  it.each(['balance', 'totalConsume'] as const)('R6 缺少 %s 时仍显示并排序后端返回的历史充值', async field => {
    const { usd, sub } = samples()
    usd.metrics[field] = { value: null, display: '-' }
    sub.metrics.historyRecharge = metric(10)
    sites = [usd, sub]
    await openPage()
    for (const selector of layouts) {
      if (selector !== card) await showList()
      expect(cells(selector, usd)[2]!.text()).toContain('25.0025 USD')
    }
    const sort = view.findAll('thead button')[2]!
    await sort.trigger('click')
    expect(view.get('tbody tr a').text()).toBe(usd.name)
    await sort.trigger('click')
    expect(view.get('tbody tr a').text()).toBe(sub.name)
  })

  it('R7 同步错误和退款错误在两种视图中均保留', async () => {
    const { failure } = samples()
    sites = [failure]
    await openPage()
    for (const selector of layouts) {
      if (selector !== card) await showList()
      const alert = findSite(selector, failure).get('[role="alert"]').text()
      expect(alert).toContain('上游返回内容无法解析。')
      expect(alert).toContain('松涛 的今日净消费无法确认，读取退款超时 余额不受影响。请检查上游账单后点「刷新」重试，不会修改主站。')
    }
  })
})
