// @vitest-environment jsdom
import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { ReadFailure } from '@/modules/admin/api/timedRead'
import UpstreamView from '@/modules/admin/views/UpstreamView.vue'
import type { UpstreamSiteResponse, SyncStreamEvent } from '@/modules/admin/types/upstream'

const h = vi.hoisted(() => ({ list: vi.fn(), stream: vi.fn(), navigate: vi.fn(), health: vi.fn(), connections: vi.fn(), cached: vi.fn(), profit: vi.fn(), currentAccount: null as any }))
vi.mock('vue-router', () => ({ useRouter: () => ({ push: h.navigate }) }))
vi.mock('@/modules/admin/api/settings', () => ({ getStrategySettings: async () => ({ enableRefreshInterval: false, refreshInterval: 60 }) }))
vi.mock('@/modules/admin/api/connectionHealth', () => ({ getConnectionHealthAdminGroups: h.health }))
vi.mock('@/modules/admin/api/mySites', () => ({ listRealConnections: h.connections }))
vi.mock('@/modules/admin/api/dashboardAdmin', () => ({ getGroupProfitToday: h.profit }))
vi.mock('@/modules/admin/composables/useDashboardDataCache', () => ({ getDashboardDataSnapshot: h.cached }))
vi.mock('@/modules/admin/api/upstream', () => ({ listUpstreamSites: h.list, streamSyncAllUpstreamSites: h.stream, syncAllUpstreamSites: vi.fn(), syncUpstreamSite: vi.fn(), createUpstreamSite: vi.fn(), updateUpstreamSite: vi.fn(), updateUpstreamSiteEnabled: vi.fn(), updateSiteSettings: vi.fn(), removeUpstreamSite: vi.fn() }))
vi.mock('@/modules/admin/composables/useAdminAccounts', async () => {
  const { ref } = await import('vue')
  h.currentAccount = ref(null)
  return { useAdminAccounts: () => ({ currentAccount: h.currentAccount }) }
})

const site = (id = 'a', amount: number | null = null, groupName = '原分组'): UpstreamSiteResponse => {
  const group = { id: '1', name: groupName, platform: 'openai', multiplier: 1, multiplierDisplay: '1', todayCost: amount, costMode: amount === null ? 'unknown' : 'exact', costSource: 'group_summary', costComplete: true, costObservedAt: amount === null ? null : '2031-02-03T04:00:00Z' }
  return { id, name: `站点${id}`, baseUrl: 'https://fixture.invalid', platform: 'sub2api', requestedPlatform: 'sub2api', account: 'fixture', rechargeRate: 1, enabled: true, remark: '', status: 'connected', errorKey: null, settings: { balanceThreshold: null }, lastSyncedAt: Date.parse('2031-02-03T03:59:00Z'), metrics: { balance: { value: 10, display: '10' }, todayConsume: { value: 0, display: '0' }, historyRecharge: { value: 10, display: '10' }, group, groups: [group], todayConsumeDate: '2031-02-03', todayConsumeTimezone: 'Asia/Singapore', todayConsumeStatus: 'ok' } }
}
let w: VueWrapper | undefined
beforeEach(() => { vi.useFakeTimers(); vi.setSystemTime(new Date('2031-02-03T04:05:00Z')); localStorage.clear(); vi.resetAllMocks(); h.currentAccount.value = null; h.connections.mockResolvedValue([]); h.health.mockResolvedValue([]); h.stream.mockResolvedValue(undefined) })
afterEach(() => { w?.unmount(); w = undefined; vi.clearAllTimers(); vi.useRealTimers(); localStorage.clear(); document.body.innerHTML = '' })
const mountView = async () => { w = mount(UpstreamView, { global: { stubs: { Teleport: true, Tooltip: { template: '<span><slot /></span>' } } } }); await flushPromises(); return w }
const open = async (view: VueWrapper, index = 0) => { const buttons = view.findAll('button').filter(b => b.text().includes('可用分组')); expect(buttons[index]).toBeDefined(); await buttons[index]!.trigger('click'); await flushPromises() }
const deferred = <T,>() => { let resolve!: (value: T) => void; const promise = new Promise<T>(r => { resolve = r }); return { promise, resolve } }

// 主代理冻结关键组件业务期望，实现代理不得修改断言以适配实现。
describe('分组费用后台采样后的页面关键回归', () => {
  it('打开时未知，缓存随后有样本便自动显示金额，同一同步时间也接受', async () => {
    h.list.mockResolvedValueOnce([site()]).mockResolvedValue([site('a', 3.25)])
    const view = await mountView(); await open(view)
    await vi.advanceTimersByTimeAsync(5_000); await flushPromises()
    const dialog = view.get('[role="dialog"]')
    expect(dialog.text()).toContain('今日费用 3.25')
    expect(dialog.text()).not.toContain('今日费用暂无法读取')
    expect(h.list.mock.calls.length).toBeGreaterThan(1)
  })
  it('弹窗已打开时SSE替换列表，名称与费用切换到当前对象', async () => {
    let emit!: (event: SyncStreamEvent) => void
    const stream = deferred<void>()
    // Keep the reader active until its terminal event, as the real SSE API does.
    h.stream.mockImplementation((callback: typeof emit) => { emit = callback; return stream.promise })
    h.list.mockResolvedValue([site()])
    const view = await mountView(); await open(view)
    const fresh = site('a', 4.5, '新分组')
    h.list.mockResolvedValue([fresh])
    emit({ event: 'done', siteId: 'a', site: fresh }); await flushPromises()
    const dialog = view.get('[role="dialog"]')
    expect(dialog.text()).toContain('新分组')
    expect(dialog.text()).toContain('今日费用 4.50')
    expect(dialog.text()).not.toContain('原分组')
    expect(dialog.text()).not.toContain('今日费用暂无法读取')
    emit({ event: 'complete', siteId: '' }); stream.resolve(); await flushPromises()
  })
  it('A站补读迟到时已关闭并打开B，不得把A结果写入B弹窗', async () => {
    const late = deferred<UpstreamSiteResponse[]>()
    h.list.mockResolvedValueOnce([site(), site('b')]).mockImplementationOnce(() => late.promise).mockResolvedValue([site('b', 8)])
    const view = await mountView(); await open(view)
    const close = view.get('[role="dialog"]').findAll('button').find(b => b.text() === '关闭')!
    await close.trigger('click'); await open(view, 1)
    late.resolve([site('a', 99, '迟到A')]); await flushPromises()
    const dialog = view.get('[role="dialog"]')
    expect(dialog.text()).toContain('今日费用 8.00')
    expect(dialog.text()).not.toContain('99.00')
    expect(dialog.text()).not.toContain('迟到A')
  })
})

describe('NewAPI 分组模型目录', () => {
  it.each(['sub2api', 'newapi'])('只在 Sub2API 主站提示自动导入受限，保留所有分组（%s）', async platform => {
    h.currentAccount.value = { id: 'workspace-catalog', platform }
    const upstream = site()
    upstream.platform = 'newapi'
    const group = upstream.metrics.groups[0]!
    upstream.metrics.groups = [
      { ...group, id: 'g1', name: 'Claude 示例', detectedPlatforms: ['anthropic'], modelAvailability: 'available' },
      { ...group, id: 'g2', name: '兼容两类', detectedPlatforms: ['anthropic', 'openai'], modelAvailability: 'available' },
      { ...group, id: 'g3', name: '模型厂商待核对', detectedPlatforms: ['unknown'], modelAvailability: 'available' },
      { ...group, id: 'g4', name: '有倍率暂无模型', modelAvailability: 'unavailable' },
      { ...group, id: 'g5', name: 'auto' },
      { ...group, id: 'g6', name: '旧目录示例' },
      { ...group, id: 'g7', name: '特殊厂商名称', detectedPlatforms: ['constructor'], modelAvailability: 'available' },
    ]
    h.list.mockResolvedValue([upstream])
    const view = await mountView()
    await open(view)
    const dialog = view.get('[role="dialog"]')
    const labels = dialog.findAll('h4').map(heading => heading.text())
    expect(labels).toEqual(expect.arrayContaining(['Claude', '多类模型', '类别未确认', '当前未列出模型', '自动分组', 'constructor']))
    for (const row of upstream.metrics.groups) {
      expect(dialog.findAll('button').filter(card => card.text().includes(row.name))).toHaveLength(1)
    }
    const unknown = dialog.findAll('button').find(card => card.text().includes('模型厂商待核对'))!
    expect(unknown.text()).toContain('上游模型类别暂未识别')
    expect(unknown.text()).not.toContain('最近一次同步没有完整确认该分组的模型目录')
    expect(dialog.text()).toContain('上次完整目录没有列出这个分组的模型')
    expect(dialog.text().includes('暂不能自动导入')).toBe(platform === 'sub2api')
  })
})

describe('可用分组毛利气泡', () => {
  const sale = (id: string, name: string, multiplier: number, status = 'active') => ({
    id, name, multiplier, status, platform: 'openai', accounts: [{ id: 'a' }, { id: 'b' }],
  })
  const upstream = () => {
    const data = site('a', 7)
    data.rechargeRate = 0.1
    const group = { ...data.metrics.groups[0]!, multiplier: 0.6, hasDedicatedMultiplier: true, dedicatedMultiplierDisplay: '0.6x', defaultMultiplierDisplay: '1x' }
    data.metrics.groups = [group, { ...group, id: '2', name: '第二分组', multiplier: 1.2 }]
    return data
  }
  const profit = () => ({
    workspaceAdminAccountId: 'ws-margin', date: '2031-02-03', collectedAt: '2031-02-03T04:00:00Z',
    groups: [
      ...Array.from({ length: 5 }, (_, i) => ({ groupId: 'other-' + i, revenue: 250, profit: 222 })),
      { groupId: 'sale-1', revenue: 100, profit: 32.1 }, { groupId: 'sale-2', revenue: 0, profit: 0 },
    ],
    issues: [{ kind: 'site_cost_missing' }],
  })
  const card = (view: VueWrapper, name = '原分组') => view.get('[role="dialog"]').findAll('button').find(b => b.text().includes(name))!
  const popover = (view: VueWrapper) => view.get('[aria-label="分组毛利"]')
  const show = async (view: VueWrapper, name = '原分组') => {
    await card(view, name).trigger('mouseenter')
    await flushPromises()
    return popover(view).text()
  }
  const linked = (adminAccountId: string) => ({ adminAccountId, upstreamSiteId: 'a', upstreamGroupId: '1', upstreamGroupName: '旧名称', ownGroupIds: ['old'], status: 'active' })
  beforeEach(() => {
    h.currentAccount.value = { id: 'ws-margin', platform: 'sub2api' }
    h.list.mockResolvedValue([upstream()])
    h.health.mockResolvedValue([sale('sale-1', 'GPT 特惠', 0.095), sale('sale-2', 'GPT 混合', 0.145, 'disabled')])
    h.connections.mockResolvedValue([linked('a'), linked('b')])
  })

  it('按当前成员去重，复用首页第六组、保留费用和原点击跳转', async () => {
    h.cached.mockReturnValue({ groupProfit: profit() })
    const view = await mountView(); await open(view)
    const text = await show(view)
    for (const part of ['已接入 · 2 个销售组', 'GPT 特惠', '已停用', '预估 36.84%', '预估 58.62%', '全组今日 32.10%', '今日暂无可比营收', '今日数据截至 12:00', '今日分摊有待核实项']) expect(text).toContain(part)
    expect(card(view).text()).toContain('今日费用 7.00')
    expect(card(view).text()).toContain('1x -> 0.6x')
    expect(view.get('[role="dialog"]').findAll('button').some(b => b.text() === '读取今日毛利')).toBe(false)
    expect(h.profit).not.toHaveBeenCalled()
    await card(view).trigger('click'); await flushPromises()
    expect(h.navigate).toHaveBeenCalledWith(expect.objectContaining({ name: 'AdminConnectionHealth', query: expect.objectContaining({ focusGroupId: 'sale-1', focusAccountIds: 'a,b' }) }))
  })

  it('在上游分组气泡里区分估算毛利和待核成本', async () => {
    h.cached.mockReturnValue({ groupProfit: {
      ...profit(),
      groups: [
        { groupId: 'sale-1', revenue: 100, profit: 32.1, cost: 67.9, otherRevenue: 0, accounts: [{ revenue: 100, cost: 67.9, estimated: true }] },
        { groupId: 'sale-2', revenue: 100, profit: 90, cost: 10, otherRevenue: 80, accounts: [{ revenue: 20, cost: 10 }] },
      ],
    } })
    const view = await mountView(); await open(view)
    const text = await show(view)
    expect(text).toContain('全组今日估算 32.10%')
    expect(text).toContain('全组今日成本待核')
    expect(text).not.toContain('全组今日 90.00%')
  })

  it('键盘、鼠标和触屏共用一个气泡，Esc 先关气泡，候选只试同平台启用组', async () => {
    const view = await mountView(); await open(view)
    await card(view).trigger('focus')
    expect(popover(view).text()).toContain('已接入')
    await card(view).trigger('mouseleave')
    await popover(view).trigger('mouseenter')
    await vi.advanceTimersByTimeAsync(500)
    expect(popover(view).text()).toContain('已接入')
    document.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }))
    await flushPromises()
    expect(view.find('[aria-label="分组毛利"]').exists()).toBe(false)
    expect(view.find('[role="dialog"]').exists()).toBe(true)
    const icon = view.get('button[aria-label="看毛利 · 第二分组"]')
    expect(icon.element.parentElement?.closest('button')).toBeNull()
    await icon.trigger('click')
    expect(popover(view).text()).toContain('尚未接入')
    expect(popover(view).text()).toContain('预估 -26.32%')
    expect(popover(view).text()).not.toContain('GPT 混合')
    expect(h.navigate).not.toHaveBeenCalled()
    await card(view, '第二分组').trigger('click'); await flushPromises()
    expect(h.navigate).toHaveBeenCalledWith(expect.objectContaining({ name: 'AdminGroupRates' }))
  })

  it('整批手读单飞，失败后可重试，跨卡共用且过新加坡午夜移除', async () => {
    vi.setSystemTime(new Date('2031-02-03T15:59:59Z'))
    const pending = deferred<ReturnType<typeof profit>>()
    h.profit.mockRejectedValueOnce(new ReadFailure('network', '没有连上本站服务')).mockReturnValueOnce(pending.promise)
    const view = await mountView(); await open(view)
    const read = () => card(view, '读取今日毛利')
    expect(await show(view)).toContain('今日尚未读取')
    await read().trigger('click'); await flushPromises()
    expect(view.text()).toContain('没有连上本站服务')
    expect(await show(view)).toContain('预估 36.84%')
    await read().trigger('click')
    expect(read().attributes('disabled')).toBeDefined()
    await read().trigger('click')
    pending.resolve(profit()); await flushPromises()
    expect(await show(view, '第二分组')).toContain('全组今日 32.10%')
    expect(h.profit).toHaveBeenCalledTimes(2)
    await vi.advanceTimersByTimeAsync(1000)
    expect(popover(view).text()).not.toContain('32.10%')
    expect(popover(view).text()).toContain('今日尚未读取')
  })

  it('关闭或切换工作区丢弃迟到结果，不显示过期或异工作区的快照', async () => {
    h.cached.mockReturnValue({ groupProfit: { ...profit(), date: '2031-02-02' } })
    const late = deferred<ReturnType<typeof profit>>()
    h.profit.mockReturnValueOnce(late.promise).mockResolvedValue(profit())
    const view = await mountView(); await open(view)
    await card(view, '读取今日毛利').trigger('click')
    await card(view, '关闭').trigger('click')
    expect(h.profit.mock.calls[0]![0].aborted).toBe(true)
    await open(view)
    late.resolve(profit()); await flushPromises()
    expect(await show(view)).not.toContain('32.10%')
    await card(view, '读取今日毛利').trigger('click'); await flushPromises()
    expect(await show(view)).toContain('32.10%')
    h.currentAccount.value = { id: 'other', platform: 'sub2api' }
    h.cached.mockReturnValue({ groupProfit: profit() })
    await flushPromises(); await open(view)
    expect(await show(view)).not.toContain('32.10%')
  })

  it.each(['missing', 'connections', 'health', 'partial'])('资料不足不改判未接入，保留能确认的组 %s', async mode => {
    if (mode === 'missing') h.connections.mockResolvedValue([{ ...linked('a'), status: 'missing' }])
    if (mode === 'connections') h.connections.mockRejectedValue(new Error('对接读取中断'))
    if (mode === 'health') h.health.mockRejectedValue(new Error('分组读取中断'))
    if (mode === 'partial') h.health.mockResolvedValue([sale('sale-1', 'GPT 特惠', 0.095), { ...sale('sale-2', 'GPT 混合', 0.145), accountsError: '中断' }])
    const view = await mountView(); await open(view)
    const text = await show(view)
    expect(text).not.toContain('尚未接入')
    expect(text).not.toContain('GPT 混合')
    expect(text.includes('GPT 特惠')).toBe(mode === 'partial')
    if (mode === 'partial' || mode === 'health') expect(text).toContain('部分主站成员未读到')
  })

  it('NewAPI 仅按已确认且有模型的平台分段，排除自动、不可识别、无模型和停用组', async () => {
    const site = upstream()
    site.platform = 'newapi'
    const group = { ...site.metrics.groups[0]!, modelAvailability: 'available' as const, detectedPlatforms: ['openai'] }
    site.metrics.groups = [
      { ...group, name: '单一模型' },
      { ...group, id: '2', name: '兼容模型', detectedPlatforms: ['openai', 'anthropic', 'antigravity'] },
      { ...group, id: '3', name: '无模型组', modelAvailability: 'unavailable' },
      { ...group, id: '4', name: 'auto' },
      { ...group, id: '5', name: '待确认组', detectedPlatforms: ['unknown', 'openai'] },
      { ...group, id: '6', name: '全停用', detectedPlatforms: ['gemini'] },
    ]
    h.connections.mockResolvedValue([])
    h.health.mockResolvedValue([
      sale('1', 'GPT 特惠', 0.095), { ...sale('2', 'Claude 优选', 0.145), platform: 'anthropic' },
      { ...sale('3', '不支持目录导入', 1), platform: 'antigravity' }, { ...sale('4', '已关组', 1, 'disabled'), platform: 'gemini' },
    ])
    h.list.mockResolvedValue([site])
    const view = await mountView(); await open(view)
    const single = await show(view, '单一模型')
    expect(single).toContain('GPT 特惠')
    expect(single).not.toContain('Claude 优选')
    const multi = await show(view, '兼容模型')
    expect(multi).toContain('GPT 特惠')
    expect(multi).toContain('Claude 优选')
    expect(multi).not.toContain('不支持目录导入')
    for (const name of ['无模型组', 'auto', '待确认组']) {
      const text = await show(view, name)
      expect(text).toContain('没有确认可用平台')
      expect(text).not.toContain('GPT 特惠')
    }
    expect(await show(view, '全停用')).toContain('该平台暂无启用的销售组')
    expect(h.profit).not.toHaveBeenCalled()
    expect(h.connections).toHaveBeenCalledTimes(2)
  })

  it('不借排序用倍率，零成本可算，自动与未知不算，售价不可用仍展示今日营收对应的真实毛利', async () => {
    const site = upstream()
    const group = site.metrics.groups[0]!
    site.metrics.groups = [
      { ...group, name: '零成本', multiplier: 0 },
      { ...group, id: '2', name: '自动计价', multiplierMode: 'auto' },
      { ...group, id: '3', name: '旧成本未知', multiplierMode: 'unknown' },
      { ...group, id: '4', name: '成本待同步', multiplier: null },
    ]
    h.connections.mockResolvedValue([])
    h.cached.mockReturnValue({ groupProfit: profit() })
    h.health.mockResolvedValue([{ ...sale('sale-1', '无售价', 0), probeSortFallbackMultiplier: 0.095 }, sale('sale-2', '有售价', 0.145)])
    h.list.mockResolvedValue([site])
    const view = await mountView(); await open(view)
    const text = await show(view, '零成本')
    expect(text).toContain('预估 100.00%')
    expect(text).toContain('售价不可用，请核对主站售价')
    expect(text).not.toContain('0.095')
    expect(text).toContain('全组今日 32.10%')
    expect(await show(view, '自动计价')).toContain('自动倍率无法按固定价格试算')
    for (const name of ['旧成本未知', '成本待同步']) {
      const unknown = await show(view, name)
      expect(unknown).toContain('成本未知，请同步本站倍率')
      expect(unknown).not.toContain('58.62%')
    }
  })
})
