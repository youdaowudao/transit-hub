// @vitest-environment jsdom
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
    expect(w.get('[role="dialog"]').text()).toContain('人民币 ×7.3')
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
    expect(w.get(card).text()).toContain('今日净消费')
    const closed = fixture()
    closed.settings.videoSite = false
    http.mockResolvedValueOnce(Response.json(closed))
    await submit()
    expect(requestBody().videoSite).toBe(false)
    expect(w.get(card).text()).toContain('¥65.70')
    expect(w.get(card).text()).not.toContain('今日净消费')
    await openEdit()
    expect(w.get(video).attributes('aria-checked')).toBe('false')
  })

  it('展开时只使用同批扣费，独立收展，切换布局后跨日不再显示昨晚扣退', async () => {
    sites.push(fixture('second'))
    const w = await openPage()
    const reads = http.mock.calls.length
    expect(w.text()).not.toContain('已匹配退款')
    await w.get('summary').trigger('click')
    expect(w.get(card).text()).toContain('今日扣费 ¥14.60，其中已匹配退款 ¥7.01，净消费 ¥7.59')
    expect(w.get(card).text()).toContain('累计消费 ¥9.16')
    expect(w.get(card).text()).not.toContain('¥65.70')
    expect(w.findAll(card)[1]!.text()).not.toContain('已匹配退款')
    await w.get('[aria-label="列表模式"][type="button"]').trigger('click')
    expect(w.get('tbody tr').text()).toContain('已匹配退款 ¥7.01')
    await vi.advanceTimersByTimeAsync(2000)
    expect(w.text()).not.toContain('已匹配退款')
    expect(w.text()).not.toContain('¥7.59')
    expect(w.text()).toContain('尚未取得今日扣费和退款')
    await w.get('summary').trigger('click')
    expect(w.text()).not.toContain('累计消费 ¥9.16')
    expect(http.mock.calls).toHaveLength(reads)
  })

  it.each([
    ['USD', 1, '$', '5.5939 USD'], ['CUSTOM', 2, '<i>', '<i>11.19'], ['TOKENS', 500000, '', '2796937 点'],
  ] as const)('%s 只改变上游展示，保留核算和原值，缺累计时不再显示估算', async (mode, rate, symbol, amount) => {
    const { metrics } = sites[0]!
    Object.assign(metrics.displayCurrency!, { mode, rate, symbol })
    delete metrics.totalConsume
    delete metrics.todayNetConsume!.gross
    const w = await openPage()
    expect(w.text()).toContain(amount)
    expect(w.text()).toContain('核算 11.19')
    expect(w.text()).not.toContain('6.8493 USD')
    expect(w.text()).not.toContain('核算 13.70')
    expect(w.find('i').exists()).toBe(false)
    await w.get('summary').trigger('click')
    expect(w.text()).toContain('缺少同次扣费记录')
    expect(w.text()).not.toContain('已匹配退款')
  })

  it('失败时仅沿用已成功的换算，刷新成功清除原因，切换工作区清空展开与编辑', async () => {
    const { metrics } = sites[0]!
    metrics.displayCurrency!.error = '读取超时 token=mock-marker'
    const w = await openPage()
    expect(w.text()).toContain('暂用 2031-02-03 23:59:58')
    expect(w.text()).not.toContain('mock-marker')
    expect(w.text()).toContain('¥40.84')
    const refresh = () => w.get(card).findAll('button')[0]!.trigger('click')
    const next = fixture()
    next.metrics.displayCurrency = { attemptedAt: metrics.displayCurrency!.attemptedAt, error: '单位不兼容' }
    http.mockResolvedValueOnce(Response.json(next))
    await refresh()
    await flushPromises()
    expect(w.text()).toContain('单位不兼容')
    expect(w.text()).not.toContain('¥40.84')
    expect(w.text()).toContain('核算 11.19')
    http.mockResolvedValueOnce(Response.json(fixture()))
    await refresh()
    await flushPromises()
    expect(w.text()).not.toContain('单位不兼容')
    expect(w.text()).toContain('¥40.84')
    await w.get('summary').trigger('click')
    await openEdit()
    workspace.value = { id: 'second' }
    await flushPromises()
    expect(w.find(video).exists()).toBe(false)
    expect(w.text()).not.toContain('已匹配退款')
  })

  it('排序只看核算，缺累计消费的估算无论升降序始终排最后', async () => {
    const other = fixture('second')
    other.rechargeRate = 1
    other.metrics.displayCurrency!.rate = 100
    delete sites[0]!.metrics.totalConsume
    sites.push(other)
    const w = await openPage()
    await w.get('button[aria-label="列表模式"]').trigger('click')
    expect(w.get('tbody tr a').text()).toBe('验证-main')
    const history = w.findAll('thead button')[2]!
    await history.trigger('click')
    expect(w.get('tbody tr a').text()).toBe('验证-second')
    await history.trigger('click')
    expect(w.get('tbody tr a').text()).toBe('验证-second')
  })

  it('全额退款不重复扣余额，跨日清除分组提示，原分组金额不变', async () => {
    const { metrics } = sites[0]!
    metrics.todayNetConsume!.value = 0
    metrics.groups = [{ ...metrics.group, id: 'test', name: '测试组', todayCost: 8, costObservedAt: new Date().toISOString() }]
    const w = await openPage()
    await w.get('summary').trigger('click')
    expect(w.text()).toContain('其中已匹配退款 ¥14.60，净消费 ¥0.00')
    expect(w.text()).toContain('¥40.84')
    await w.findAll('button').find(button => button.text().includes('查看可用分组'))!.trigger('click')
    await flushPromises()
    expect(w.get('[role="dialog"]').text()).toContain('分组费用仍按原消费统计')
    expect(w.get('[role="dialog"]').text()).toContain('今日费用 8.00')
    await vi.advanceTimersByTimeAsync(2000)
    expect(w.get('[role="dialog"]').text()).not.toContain('分组费用仍按原消费统计')
  })

  it('停用清掉已有扣退，重新启用要刷新后才展示新结果', async () => {
    const w = await openPage()
    await w.get('summary').trigger('click')
    expect(w.get(card).text()).toContain('已匹配退款 ¥7.01')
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
      expect(w.get(card).text()).not.toContain('¥7.59')
      expect(w.get(card).text()).not.toContain('已匹配退款')
      expect(w.get(card).text()).not.toContain('¥65.70')
    }
    await toggle(false)
    await toggle(true)
    await w.get('button[aria-label="取消"]').trigger('click')
    expect(w.get(card).text()).toContain('尚未取得今日扣费和退款')
    http.mockResolvedValueOnce(Response.json(fixture()))
    await w.get(card).findAll('button')[0]!.trigger('click')
    await flushPromises()
    expect(w.get(card).text()).toContain('已匹配退款 ¥7.01')
    expect(w.get(card).text()).toContain('¥7.59')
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
