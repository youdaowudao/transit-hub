// @vitest-environment jsdom
import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import Associations from '@/modules/admin/components/dashboard/GroupAssociationsPanel.vue'
const api = vi.hoisted(() => ({ getConnectionHealthAdminGroups: vi.fn(), getMySiteMappingOptions: vi.fn(), listRealConnections: vi.fn(), listAllGroupRates: vi.fn(), listUpstreamSites: vi.fn(), getNotificationChannelSettings: vi.fn(), currentAccount: null as any }))
vi.mock('@/modules/admin/api/connectionHealth', async original => ({ ...await original<typeof import('@/modules/admin/api/connectionHealth')>(), getConnectionHealthAdminGroups: api.getConnectionHealthAdminGroups }))
vi.mock('@/modules/admin/api/mySites', async original => ({ ...await original<typeof import('@/modules/admin/api/mySites')>(), getMySiteMappingOptions: api.getMySiteMappingOptions, listRealConnections: api.listRealConnections }))
vi.mock('@/modules/admin/api/groupRates', async original => ({ ...await original<typeof import('@/modules/admin/api/groupRates')>(), listAllGroupRates: api.listAllGroupRates }))
vi.mock('@/modules/admin/api/upstream', async original => ({ ...await original<typeof import('@/modules/admin/api/upstream')>(), listUpstreamSites: api.listUpstreamSites }))
vi.mock('@/modules/admin/api/settings', async original => ({ ...await original<typeof import('@/modules/admin/api/settings')>(), getNotificationChannelSettings: api.getNotificationChannelSettings }))
vi.mock('@/modules/admin/composables/useAdminAccounts', async () => {
  const { ref } = await import('vue')
  api.currentAccount = ref(null)
  return { useAdminAccounts: () => ({ currentAccount: api.currentAccount }) }
})
const stamp = '2031-01-01T00:00:00Z'
const conn = (id: string) => ({ id: 'connection-' + id, upstreamSiteId: 'site', upstreamGroupId: id, upstreamGroupName: '同名组', upstreamKeyId: 'key-' + id, adminAccountId: 'account-' + id, adminAccountName: '账号' + id, ownGroupIds: ['10'], ownGroupNames: ['自有组'], groupType: 'openai', status: 'active', createdAt: stamp })
const site = (id = 'B', multiplier = 9) => ({ id: 'site', name: '测试上游', platform: 'sub2api', status: 'connected', rechargeRate: 2, lastSyncedAt: Date.parse(stamp), metrics: { groups: [{ id, name: '同名组', multiplier, multiplierMode: 'fixed' }] } })
const rate = (id = 'B', multiplier = 9, updatedAt = stamp) => ({ siteId: 'site', siteName: '测试上游', groupId: id, groupName: '同名组', platform: 'sub2api', type: 'openai', deleted: false, mapped: true, upstreamMultiplier: multiplier, currentMultiplier: multiplier * 2, delta: 1, deltaPercent: 12.5, updatedAt })
const originalScrollIntoView = Object.getOwnPropertyDescriptor(HTMLElement.prototype, 'scrollIntoView')
const wrappers: VueWrapper[] = []
const open = async () => { const w = mount(Associations, { global: { stubs: { Teleport: true } } }); wrappers.push(w); await flushPromises(); return w }
const prices = (w: VueWrapper) => { const r = w.findAll('tbody tr').find(x => x.text().includes('同名组'))!; expect(r).toBeDefined(); return r.findAll('td').slice(4, 7).map(x => x.text()) }
beforeEach(() => {
  api.currentAccount.value = { id: 'ws-association-critical', platform: 'sub2api' }
  localStorage.clear(); vi.resetAllMocks(); Object.defineProperty(HTMLElement.prototype, 'scrollIntoView', { configurable: true, value: vi.fn() })
  api.getMySiteMappingOptions.mockResolvedValue({ storedOwnGroupNames: ['自有组'], ownGroups: [{ id: '10', groupName: '自有组', siteName: '主站', multiplier: 30, platform: 'openai', status: 'active', isExclusive: false, subscriptionType: '' }], mappings: [{ ownGroup: '自有组', upstreamTargets: [{ siteId: 'site', groupName: '同名组' }] }] })
  api.listRealConnections.mockResolvedValue([conn('A')]); api.listAllGroupRates.mockResolvedValue([rate()]); api.listUpstreamSites.mockResolvedValue([site()]); api.getConnectionHealthAdminGroups.mockResolvedValue([]); api.getNotificationChannelSettings.mockResolvedValue({ telegram: [] })
})
afterEach(() => { if (originalScrollIntoView) Object.defineProperty(HTMLElement.prototype, 'scrollIntoView', originalScrollIntoView); else Reflect.deleteProperty(HTMLElement.prototype, 'scrollIntoView'); for (const w of wrappers.splice(0)) w.unmount(); vi.restoreAllMocks(); vi.unstubAllGlobals(); document.body.innerHTML = ''; localStorage.clear() })
describe('association selection keeps same identity across every price display', () => {
  it('selected profit details cannot borrow same-name replacement prices', async () => {
    const w = await open()
    await w.get('button[aria-label="打开利润预算计算器"]').trigger('click'); await flushPromises()
    const dialog = w.get('[role="dialog"]')
    expect(dialog.text()).toContain('同名组')
    expect(dialog.text()).not.toContain('18x')
    expect(dialog.text()).not.toContain('40.00%')
  })
  it('one known ID with a uniquely matching legacy blank ID stays usable regardless of order', async () => {
    api.listRealConnections.mockResolvedValue([conn('B'), { ...conn('legacy'), upstreamGroupId: '' }])
    const first = prices(await open()); expect(first[0]).toContain('9x'); expect(first[1]).toBe('18x')
    api.listRealConnections.mockResolvedValue([{ ...conn('legacy'), upstreamGroupId: '' }, conn('B')])
    expect(prices(await open())).toEqual(first)
  })
  it('ambiguous current same-name groups cannot authorize legacy blank-ID or manual prices', async () => {
    api.listRealConnections.mockResolvedValue([{ ...conn('legacy'), upstreamGroupId: '' }])
    api.listUpstreamSites.mockResolvedValue([{ ...site(), metrics: { groups: [...site().metrics.groups, { id: 'C', name: '同名组', multiplier: 5, multiplierMode: 'fixed' }] } }])
    const values = prices(await open()); expect(values[1]).toBe('—'); expect(values[2]).toBe('—')
  })
  it('same-ID rename preserves the correct current source and its identity-matched rate', async () => {
    api.listRealConnections.mockResolvedValue([conn('B')])
    api.listUpstreamSites.mockResolvedValue([{ ...site(), metrics: { groups: [{ ...site().metrics.groups[0], name: '改名后组' }] } }])
    api.listAllGroupRates.mockResolvedValue([{ ...rate(), groupName: '改名后组' }])
    const values = prices(await open()); expect(values[0]).toContain('9x'); expect(values[1]).toBe('18x')
  })
  it('a confirmed auto group cannot borrow its last fixed rate', async () => {
    api.listRealConnections.mockResolvedValue([conn('B')])
    api.listUpstreamSites.mockResolvedValue([{ ...site(), metrics: { groups: [{ id: 'B', name: '同名组', multiplier: null, multiplierMode: 'auto' }] } }])
    const values = prices(await open()); expect(values[1]).toBe('—'); expect(values[2]).toBe('—'); expect(values[0]).not.toContain('9x')
  })
})

const associationButton = (w: VueWrapper, text: string) => w.findAll('button').find(b => b.text().trim() === text)!
const associationClick = async (w: VueWrapper, text: string) => { expect(associationButton(w,text)).toBeDefined();await associationButton(w,text).trigger('click');await flushPromises() }
const noAccountNumberAlias = (w: VueWrapper) => { expect(w.text()).not.toContain('账号213');expect(w.text()).not.toContain('账号363') }

describe('current mapping entrances keep groups, sources and errors without account-number aliases',()=>{
  it('renders list, detail and editable source labels with unchanged selections',async()=>{
    api.listRealConnections.mockResolvedValue([{...conn('B'),adminAccountId:'213',adminAccountName:'主站保存全名'}])
    const w=await open()
    expect(w.text()).toContain('自有组');expect(w.text()).toContain('同名组');expect(w.text()).toContain('测试上游')
    noAccountNumberAlias(w)
    await associationClick(w,'编辑数据源')
    const drawer=w.get('[role="dialog"][aria-label="自有组 · 编辑调价数据源"]')
    expect(drawer.text()).toContain('测试上游');expect(drawer.text()).toContain('同名组')
    expect(drawer.get('input[type="checkbox"][aria-label="测试上游 · 同名组"]').element).toHaveProperty('checked',true)
    noAccountNumberAlias(w)
    await drawer.get('button[aria-label="关闭数据源编辑"]').trigger('click');await flushPromises()
    expect(w.find('[role="dialog"]').exists()).toBe(false)
    expect(prices(w)[1]).toBe('18x')
  })
  it.each(['message','error'])('renders current load errors through requestJson payload.%s and recovers on retry',async field=>{
    const actual=await vi.importActual<typeof import('@/modules/admin/api/mySites')>('@/modules/admin/api/mySites')
    const normal=await api.getMySiteMappingOptions()
    api.getMySiteMappingOptions.mockImplementation(actual.getMySiteMappingOptions)
    const calls:string[]=[]
    vi.stubGlobal('fetch',vi.fn(async(input:RequestInfo|URL)=>{calls.push(String(input));return new Response(JSON.stringify({[field]:'admin.mySites.errors.unknown'}),{status:500})}))
    const w=await open()
    expect(w.text()).not.toContain('admin.mySites.errors.unknown')
    expect(w.text()).toContain('原因尚未确认')
    noAccountNumberAlias(w)
    api.getMySiteMappingOptions.mockResolvedValue(normal)
    await associationClick(w,'重试')
    expect(w.text()).not.toContain('admin.mySites.errors.unknown')
    expect(w.text()).toContain('自有组');expect(calls).toHaveLength(1)
    vi.unstubAllGlobals()
  })
  it.each(['save','remove','run'])('keeps the mapping and current specific error on %s failure',async operation=>{
    const original=await api.getMySiteMappingOptions()
    const mapping={...original.mappings[0],enableAutoPricing:true,autoPricingSource:'primary_upstream',primaryUpstreamSiteId:'site',primaryUpstreamGroupName:'同名组',autoPricingStrategy:'fixed',fixedIncrease:0.1,adjustThresholdPercent:10}
    api.getMySiteMappingOptions.mockResolvedValue({...original,mappings:[mapping],...(operation==='remove'?{ownGroups:[],staleOwnGroups:['自有组']}:{})})
    const writes:{path:string;method:string;body:any}[]=[]
    vi.stubGlobal('fetch',vi.fn(async(input:RequestInfo|URL,init:RequestInit={})=>{writes.push({path:String(input),method:init.method??'GET',body:init.body?JSON.parse(String(init.body)):null});return new Response(JSON.stringify({message:'admin.mySites.errors.invalidAutoPricingConfig'}),{status:400})}))
    const w=await open()
    if(operation==='save'){await associationClick(w,'编辑数据源');await associationClick(w,'保存数据源')}
    else if(operation==='remove'){await associationClick(w,'历史与待核对（1）');await associationClick(w,'清理失效配置');await associationClick(w,'确认清理')}
    else await associationClick(w,'立即执行')
    expect(w.text()).toContain('自动调价配置无效：主上游不在关联上游中，或最低倍率大于最高倍率。')
    expect(w.text()).toContain('自有组');expect(w.text()).toContain('同名组')
    noAccountNumberAlias(w)
    expect(writes).toHaveLength(1)
    expect(writes[0].method).toBe(operation==='save'?'PATCH':operation==='remove'?'DELETE':'POST')
    if(operation==='save')expect(writes[0].body.mapping.upstreamTargets).toEqual([{siteId:'site',groupName:'同名组'}])
    if(operation==='remove')expect(w.find('[role="alertdialog"]').exists()).toBe(true)
    if(operation==='run')expect(writes[0].body).toEqual({ownGroup:'自有组'})
    vi.unstubAllGlobals()
  })
})

describe('调价映射区分主站原名和历史配置', () => {
  const mapping = (ownGroup: string, enableAutoPricing = false) => ({
    ownGroup, enableAutoPricing, upstreamTargets: [{ siteId: 'site', groupName: '同名组' }],
  })
  const options = (names: string[], mappings: ReturnType<typeof mapping>[]) => ({
    ownGroups: names.map((groupName, index) => ({ id: String(index + 10), groupName, multiplier: 30, platform: 'openai' })),
    mappings, storedOwnGroupNames: mappings.map(item => item.ownGroup),
  })
  it.each(['GPT', 'GPT '])('当前原名为“%s”时只允许确认清理另一份，成功后只重读选项', async current => {
    const old = current === 'GPT' ? 'GPT ' : 'GPT'
    api.getMySiteMappingOptions.mockResolvedValueOnce(options([current], [mapping(current), mapping(old)]))
      .mockResolvedValue(options([current], [mapping(current)]))
    const write = vi.fn(async () => Response.json({ mappings: [mapping(current)] }))
    vi.stubGlobal('fetch', write)
    const w = await open()
    expect(api.getMySiteMappingOptions).toHaveBeenCalledWith({ exactNames: true })
    expect(w.get('nav').findAll('button')).toHaveLength(1)
    expect(w.text()).toContain('名称有冲突')
    expect(associationButton(w, '编辑数据源').attributes('disabled')).toBeDefined()
    expect(w.text()).not.toContain('清理失效配置')
    await associationClick(w, '历史与待核对（2）')
    expect(w.findAll('button').filter(b => b.text() === '清理失效配置')).toHaveLength(1)
    await associationClick(w, '清理失效配置')
    expect(w.get('[role="alertdialog"]').text()).toContain('尾部空格 ' + (old === 'GPT' ? 0 : 1))
    await associationClick(w, '取消')
    expect(write).not.toHaveBeenCalled()
    await associationClick(w, '清理失效配置')
    await associationClick(w, '确认清理')
    expect(write).toHaveBeenCalledTimes(1)
    expect(write).toHaveBeenCalledWith('/api/my-sites/mappings/' + encodeURIComponent(old), expect.objectContaining({ method: 'DELETE' }))
    expect(api.getMySiteMappingOptions).toHaveBeenCalledTimes(2)
    expect(api.listRealConnections).toHaveBeenCalledTimes(1)
    expect(w.text()).not.toContain('名称有冲突')
    expect(associationButton(w, '编辑数据源').attributes('disabled')).toBeUndefined()
  })
  it('重复主站组按 ID 分开，重复原名与会重新启用的策略不可清理，临时来源不算一份配置', async () => {
    const data = options(['A', 'A', 'B'], [mapping('A'), mapping('A'), mapping('旧'), mapping('旧 ', true)])
    data.mappings.push(mapping('B'))
    api.getMySiteMappingOptions.mockResolvedValue(data)
    const w = await open()
    expect(w.get('nav').findAll('button')).toHaveLength(3)
    expect(w.text()).toContain('名称有冲突')
    await associationClick(w, '历史与待核对（4）')
    expect(w.text()).toContain('清理后有旧策略可能恢复改价')
    await w.get('input[type="search"]').setValue('A')
    expect(w.text()).not.toContain('清理失效配置')
    expect(w.text()).not.toContain('旧策略可能恢复')
    await w.get('input[type="search"]').setValue('B')
    expect(w.get('nav').findAll('button')).toHaveLength(1)
    expect(w.text()).not.toContain('名称有冲突')
    expect(w.text()).toContain('同名组')
  })
  it('缺原名只读，不能发起编辑或执行', async () => {
    const { ownGroups, mappings } = options(['A'], [mapping('A', true)])
    api.getMySiteMappingOptions.mockResolvedValue({ ownGroups, mappings })
    const w = await open()
    expect(w.text()).toContain('未能取得主站原名')
    for (const label of ['编辑数据源', '立即执行']) expect(associationButton(w, label).attributes('disabled')).toBeDefined()
  })
  it('清理成功后刷新失败，不能再次删除', async () => {
    api.getMySiteMappingOptions.mockResolvedValueOnce(options([], [mapping('旧 ')]))
      .mockRejectedValueOnce(new Error('读取中断')).mockResolvedValue(options([], []))
    const write = vi.fn(async () => Response.json({ mappings: [] }))
    vi.stubGlobal('fetch', write)
    const w = await open()
    await associationClick(w, '历史与待核对（1）')
    await associationClick(w, '清理失效配置')
    await associationClick(w, '确认清理')
    expect(w.text()).toContain('清理已成功，列表刷新失败，请重新加载')
    expect(w.text()).not.toContain('清理失效配置')
    await associationClick(w, '重试')
    expect(write).toHaveBeenCalledTimes(1)
    expect(w.text()).not.toContain('列表刷新失败')
  })

  it('单个旧配置仅有尾部空格不同也算冲突，补源无清理权限', async () => {
    const data = options(['GPT'], [mapping('GPT ')])
    data.mappings.push(mapping('GPT'))
    api.getMySiteMappingOptions.mockResolvedValue(data)
    const w = await open()
    expect(w.text()).toContain('名称有冲突')
    expect(w.find('tbody').exists()).toBe(false)
    await associationClick(w, '历史与待核对（1）')
    expect(w.get('article').text()).toContain('尾部空格 1')
    expect(w.findAll('article')).toHaveLength(1)
    await associationClick(w, '清理失效配置')
    await associationClick(w, '刷新')
    expect(w.find('[role="alertdialog"]').exists()).toBe(false)
  })

  it('当前组保存和立即执行均使用原始名称，保留其他行临时补源，切换关闭抽屉', async () => {
    const data = options(['A ', 'B'], [mapping('A ', true)])
    data.mappings.push(mapping('B'))
    api.getMySiteMappingOptions.mockResolvedValue(data)
    const write = vi.fn()
      .mockResolvedValueOnce(Response.json({ mappings: [mapping('A ', true)] }))
      .mockResolvedValueOnce(Response.json({ mapping: { ...mapping('A ', true), lastAutoPricingRun: { status: 'applied', trigger: 'manual', ranAt: stamp } } }))
    vi.stubGlobal('fetch', write)
    const w = await open()
    await associationClick(w, '编辑数据源')
    await associationClick(w, '保存数据源')
    expect(JSON.parse(write.mock.calls[0]![1].body).mapping.ownGroup).toBe('A ')
    expect(w.find('[role="dialog"]').exists()).toBe(false)
    await associationClick(w, '立即执行')
    expect(JSON.parse(write.mock.calls[1]![1].body)).toEqual({ ownGroup: 'A ' })
    expect(w.text()).toContain('上次：成功')
    await associationClick(w, '编辑数据源')
    await w.get('nav').findAll('button')[1]!.trigger('click'); await flushPromises()
    expect(w.find('[role="dialog"]').exists()).toBe(false)
    expect(w.get('tbody').text()).toContain('同名组')
    expect(write).toHaveBeenCalledTimes(2)
    expect(api.getMySiteMappingOptions).toHaveBeenCalledTimes(1)
  })

  it('已改价后记录失败提示实际结果，并禁止直接重发', async () => {
    api.getMySiteMappingOptions.mockResolvedValue(options(['A'], [mapping('A', true)]))
    vi.stubGlobal('fetch', vi.fn(async () => Response.json({
      message: 'admin.mySites.errors.pricingRecordFailed', detail: '主站已改价，但运行记录保存失败，原配置已被清理',
      next: '请核对主站当前售价，不要重复运行',
    }, { status: 500 })))
    const w = await open()
    await associationClick(w, '立即执行')
    expect(w.text()).toContain('主站已改价，但运行记录保存失败，原配置已被清理')
    expect(w.text()).toContain('不要重复运行')
    expect(w.text()).not.toContain('未执行')
    expect(w.text()).not.toContain('admin.mySites.errors')
    expect(associationButton(w, '立即执行').attributes('disabled')).toBeDefined()
  })

  it('清理遇到后端重名冲突，保留原配置和具体原因，只能先重新加载', async () => {
    api.getMySiteMappingOptions.mockResolvedValue(options([], [mapping('旧名')]))
    const write = vi.fn(async () => Response.json({
      message: 'admin.mySites.errors.mappingConflict', detail: '有多份完全同名的配置，没有删除',
      next: '请刷新后核对主站分组和已保存的配置原名',
    }, { status: 409 }))
    vi.stubGlobal('fetch', write)
    const w = await open()
    await associationClick(w, '历史与待核对（1）')
    await associationClick(w, '清理失效配置')
    await associationClick(w, '确认清理')
    expect(w.get('[role="alertdialog"]').text()).toContain('有多份完全同名的配置，没有删除')
    expect(w.text()).not.toContain('admin.mySites.errors')
    expect(w.get('article').text()).toContain('旧名')
    expect(associationButton(w, '确认清理').attributes('disabled')).toBeDefined()
    expect(write).toHaveBeenCalledTimes(1)
  })

  it('登记 ID 优先于旧名，跨组的同一个账号仍在两组显示', async () => {
    api.getMySiteMappingOptions.mockResolvedValue(options(['A', 'B', 'C'], [mapping('A'), mapping('B'), mapping('C')]))
    api.listRealConnections.mockResolvedValue([{ ...conn('B'), ownGroupIds: ['10', '11'], ownGroupNames: ['C'] }])
    const w = await open()
    for (const [index, button] of w.get('nav').findAll('button').entries()) {
      await button.trigger('click'); await flushPromises()
      const status = w.get('tbody tr').findAll('td')[2]!.text()
      expect(status).toBe(index === 2 ? '未接入' : '未知')
    }
  })

  it('切换工作区后不会让迟到的确认结果回填或重新读取当前工作区', async () => {
    api.getMySiteMappingOptions.mockResolvedValueOnce(options([], [mapping('旧')])).mockResolvedValue(options(['新'], [mapping('新')]))
    let resolve!: (response: Response) => void
    const write = vi.fn(() => new Promise<Response>(done => { resolve = done }))
    vi.stubGlobal('fetch', write)
    const w = await open()
    await associationClick(w, '历史与待核对（1）')
    await associationClick(w, '清理失效配置')
    await associationClick(w, '确认清理')
    expect(associationButton(w, '确认清理').attributes('disabled')).toBeDefined()
    api.currentAccount.value = { id: 'other-workspace', platform: 'sub2api' }
    await flushPromises()
    resolve(Response.json({ mappings: [] })); await flushPromises()
    expect(w.find('[role="alertdialog"]').exists()).toBe(false)
    expect(w.get('nav').text()).toContain('新')
    expect(w.get('tbody').text()).toContain('同名组')
    expect(api.getMySiteMappingOptions).toHaveBeenCalledTimes(2)
    expect(write).toHaveBeenCalledTimes(1)
  })
})
