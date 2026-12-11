// @vitest-environment jsdom
import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { reactive } from 'vue'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import GroupRatesView from '@/modules/admin/views/GroupRatesView.vue'

const h = vi.hoisted(() => ({ route: null as any, calls: [] as { path: string; body: any }[], connections: [] as any[], rates: [] as any[], check: null as any, local: null as any, optionsFail: false, currentAccount: null as any }))
vi.mock('vue-router', () => ({ useRoute: () => h.route, useRouter: () => ({ push: vi.fn(), replace: vi.fn(async (value: any) => { h.route.query = value.query }) }) }))
vi.mock('@/modules/admin/composables/useAdminAccounts', async () => { const { ref } = await import('vue'); h.currentAccount = ref({ id: 'ws-scoped', platform: 'sub2api' }); return { useAdminAccounts: () => ({ currentAccount: h.currentAccount }) } })
vi.mock('@/modules/auth/api/auth', () => ({ getAccessToken: () => null, handleAuthExpired: vi.fn(), isUnauthorizedApiResponse: (status: number) => status === 401, authUnauthorizedErrorKey: 'auth.errors.unauthorized' }))
const json = (value: unknown, status = 200) => new Response(JSON.stringify(value), { status })
const deferred = <T>() => { let resolve!: (v: T) => void; const promise = new Promise<T>(r => { resolve = r }); return { promise, resolve } }
const rate = (id: string, name = id, site = 'site-a') => ({ siteId: site, siteName: site === 'site-a' ? '范围甲' : '范围乙', groupId: id, groupName: name, platform: 'sub2api', type: 'openai', mapped: true, pricingMapped: true, deleted: false, currentMultiplier: 1, delta: null, deltaPercent: null, updatedAt: '2026-10-12T00:00:00Z' })
const conn = (id: string, group = '1', name = group, status = 'active') => ({ id, upstreamSiteId: 'site-a', upstreamGroupId: group, upstreamGroupName: name, upstreamKeyId: 'key-' + id, adminAccountId: id, adminAccountName: id, ownGroupIds: ['10'], groupType: 'openai', status, adminPlatform: 'sub2api', pricingMappingEnabled: true, canDeleteRemote: status !== 'missing', createdAt: '2026-10-12T00:00:00Z' })
const result = (confirmed = h.connections) => ({ workspaceAdminAccountId: 'ws-scoped', total: h.connections.length, confirmedConnectionIds: confirmed.map(c => c.id), unconfirmedConnectionIds: h.connections.filter(c => !confirmed.includes(c)).map(c => c.id), skippedConnectionIds: [], changedConnectionIds: [], confirmedStatuses: Object.fromEntries(confirmed.map(c => [c.id, c.status || 'active'])), issues: [], storageUncertain: false })
const wrappers: VueWrapper[] = []
const open = async () => { const w = mount(GroupRatesView, { attachTo: document.body }); wrappers.push(w); await flushPromises(); return w }
const row = (w: VueWrapper, name = '分组甲') => w.findAll('tbody tr').find(r => r.text().includes(name))!
const button = (w: VueWrapper, label: string) => w.findAll('button').find(b => b.text().trim() === label)!
const checks = () => h.calls.filter(c => c.path.includes('/check'))
beforeEach(() => {
  h.currentAccount.value = { id: 'ws-scoped', platform: 'sub2api' }
  h.route = reactive({ query: {} }); h.calls = []; h.rates = [rate('1', '分组甲')]; h.connections = [conn('101', '1', '分组甲')]; h.optionsFail = false
  h.check = async () => json(result()); h.local = async () => json({ workspaceAdminAccountId: 'ws-scoped', items: h.connections })
  vi.stubGlobal('fetch', vi.fn(async (url: string, init: RequestInit = {}) => {
    if (String(url).includes('/my-sites/own-group-rates')) return json({ workspaceAdminAccountId: new URL(String(url), 'http://local').searchParams.get('workspaceAdminAccountId'), groups: [] })
    const path = String(url); const body = init.body ? JSON.parse(String(init.body)) : null; h.calls.push({ path, body })
    if (path.includes('/real-connections/check')) return h.check(body)
    if (path.includes('/real-connections/list-scoped')) return h.local(body)
    if (path.includes('/needs-attention')) {
      const query = new URL(path, 'http://local').searchParams
      const items = query.get('mode') === 'maintenance' ? h.connections.filter(c => c.status === 'missing').map(connection => ({
        connection, lastSyncedAt: null, reason: 'account_missing', detail: '上次核对时主站账号已不存在',
      })) : []
      return json({ workspaceAdminAccountId: 'ws-scoped', items, total: items.length, page: 1, pageSize: 30, totalPages: items.length ? 1 : 0 })
    }
    if (path.includes('/real-disconnect')) return json({ ok: true })
    if (path.endsWith('/real-connections')) return json(h.connections)
    if (path.includes('/upstream-sites/options')) return h.optionsFail ? json({ message: '网站名称缓存无法读取，请刷新重试' }, 500) : json({ workspaceAdminAccountId: 'ws-scoped', items: [{ id: 'site-a', name: '范围甲' }, { id: 'site-b', name: '范围乙' }] })
    if (path.includes('/upstream-sites')) return json([{ id: 'site-a', name: '范围甲' }, { id: 'site-b', name: '范围乙' }])
    if (path.includes('/group-rates?')) { const q = new URL(path, 'http://local').searchParams; return json({ workspaceAdminAccountId: 'ws-scoped', items: h.rates, total: 65, page: q.has('focusGroupId') ? 3 : Number(q.get('page') || 1), pageSize: 30, totalPages: 3, focusFound: q.has('focusGroupId') ? true : undefined, types: ['openai'], platforms: ['sub2api'], statusCounts: { all: 65, mapped: 1, unmapped: 64, deleted: 0 } }) }
    if (path.includes('/group-rates/type')) return json({ success: true })
    if (path.includes('/group-rates/history')) return json([])
    if (path.includes('mapping-options')) return json({ ownGroups: [], mappings: [] })
    if (path.includes('/dashboard')) return json({ platform: 'sub2api' })
    return json({})
  }))
})
afterEach(() => { for (const w of wrappers.splice(0)) w.unmount(); vi.useRealTimers(); vi.unstubAllGlobals(); document.body.innerHTML = '' })

describe('scoped group rates additional interaction evidence', () => {
  it('does not send local, option or check requests while no workspace is selected', async () => {
    h.currentAccount.value = null
    const w = await open()
    expect(w.text()).toContain('尚未选定当前工作区')
    expect(w.find('tbody tr').exists()).toBe(false)
    expect(h.calls).toHaveLength(0)
    await button(w, '刷新数据').trigger('click'); await flushPromises()
    const sort = w.findAll('select').find(s => s.find('option[value="groupNameAsc"]').exists())!
    await sort.setValue('groupNameAsc'); await flushPromises()
    h.route.query = { siteId: 'site-b' }; await flushPromises()
    expect(h.calls).toHaveLength(0)
    expect(checks()).toHaveLength(0)
  })
  it('clears the displayed workspace data after its workspace is lost', async () => {
    const w = await open()
    expect(row(w)).toBeDefined()
    const count = h.calls.length
    h.currentAccount.value = null
    await flushPromises()
    expect(w.find('tbody tr').exists()).toBe(false)
    expect(w.text()).toContain('尚未选定当前工作区')
    expect(w.findAll('option').some(option => option.text() === '范围甲')).toBe(false)
    expect(h.calls).toHaveLength(count)
  })

  it.each([false, true])('waits for the asynchronous initial workspace before reading the page (focus=%s)', async focus => {
    h.currentAccount.value = null
    if (focus) { h.route.query = { siteId: 'site-a', focusGroupId: '61', focusGroup: '目标分组' }; h.rates = [rate('61', '目标分组')] }
    const w = await open()
    await Promise.resolve()
    h.currentAccount.value = { id: 'ws-scoped', platform: 'sub2api' }
    await flushPromises()
    const lists = h.calls.filter(c => c.path.includes('/group-rates?'))
    expect(lists).toHaveLength(2)
    for (const list of lists) expect(new URL(list.path, 'http://local').searchParams.get('workspaceAdminAccountId')).toBe('ws-scoped')
    expect(checks()).toHaveLength(1)
    expect(row(w, focus ? '目标分组' : '分组甲')).toBeDefined()
  })

  it('counts website confirmations outside the current page without granting row confirmation', async () => {
    h.route.query = { siteId: 'site-a', focusGroupId: '61', focusGroup: '第3页分组' }
    h.rates = [rate('61', '第3页分组')]
    h.connections = []
    h.check = async () => json({ workspaceAdminAccountId: 'ws-scoped', total: 3, confirmedConnectionIds: ['101', '102', '103'], unconfirmedConnectionIds: [], skippedConnectionIds: [], changedConnectionIds: [], confirmedStatuses: { '101': 'active', '102': 'active', '103': 'active' }, issues: [], storageUncertain: false })
    const w = await open()
    expect(w.text()).toContain('本次确认3条账号对接记录，0条仍显示上次状态')
    expect(w.text()).not.toContain('关联资料在检查期间发生变化')
    expect(row(w, '第3页分组').text()).toContain('配置对接')
    h.connections = [conn('101', '61', '第3页分组')]
    const sort = w.findAll('select').find(s => s.find('option[value="groupNameAsc"]').exists())!
    await sort.setValue('groupNameAsc'); await flushPromises()
    expect(row(w, '第3页分组').findAll('button').find(b => b.text().includes('取消对接'))!.element).toHaveProperty('disabled', true)
    expect(checks()).toHaveLength(1)
  })

  it('manual refresh preserves the clicked page scope after a changed local reread', async () => {
    const w = await open()
    h.rates = [rate('2', '分组乙')]
    h.connections = [conn('202', '2', '分组乙')]
    await button(w, '刷新数据').trigger('click'); await flushPromises()
    const manual = checks().at(-1)!.body
    expect(manual.mode).toBe('manual')
    expect(manual.groupRefs).toEqual([{ siteId: 'site-a', groupId: '1', groupName: '分组甲' }])
    expect(checks()).toHaveLength(2)
  })
  it('keeps a newer automatic check summary when the initial daily list read finishes late', async () => {
    const readback = deferred<Response>()
    const originalFetch = fetch
    vi.stubGlobal('fetch', vi.fn((input: RequestInfo | URL, init?: RequestInit) =>
      String(input).includes('/needs-attention') ? readback.promise : originalFetch(input, init)))
    const w = await open()
    expect(w.text()).toContain('本次确认1条账号对接记录')
    readback.resolve(json({ workspaceAdminAccountId: 'ws-scoped', page: 1, pageSize: 30,
      total: 0, totalPages: 0, items: [] }))
    await flushPromises()
    expect(w.text()).toContain('本次确认1条账号对接记录')
  })
  it('a confirmed active duplicate keeps priority over an unconfirmed missing duplicate', async () => {
    h.connections.push(conn('102', '1', '分组甲', 'missing'))
    h.check = async () => json(result([h.connections[0]]))
    const w = await open()
    const disconnect = row(w).findAll('button').find(b => b.text().includes('取消对接'))!
    expect(disconnect.element).toHaveProperty('disabled', false)
    expect(row(w).text()).not.toContain('仅清理本地记录')
    await disconnect.trigger('click'); await flushPromises()
    expect(w.find('[role="dialog"]').exists()).toBe(true)
  })
  it('a status changed before the reread cannot inherit the old confirmation', async () => {
    h.check = async () => { const saved = result(); h.connections = [{ ...h.connections[0], status: 'missing' }]; return json(saved) }
    const w = await open()
    expect(row(w).text()).not.toMatch(/取消对接|清理本地失效对接/)
    expect(w.text()).toContain('关联资料在检查期间发生变化')
    h.check = async () => json(result([]))
    await button(w, '刷新数据').trigger('click'); await flushPromises()
    expect(checks().map(check => check.body.mode)).toEqual(['automatic', 'manual'])
    expect(w.find('[role="dialog"]').exists()).toBe(false)
  })
  it('does not describe a recovered account as missing or reread attention after the manual check', async () => {
    const w = await open()
    const records = h.calls.filter(c => c.path.includes('/needs-attention')).length
    h.check = async () => json({ ...result(), confirmedStatuses: { '101': 'missing' } })
    await button(w, '刷新数据').trigger('click'); await flushPromises()
    expect(w.text()).toContain('本次确认0条账号对接记录')
    expect(w.text()).not.toContain('已核对 1 条失效关联')
    expect(h.calls.filter(c => c.path.includes('/needs-attention'))).toHaveLength(records)
  })
  it('shows the new manual summary without rereading attention for a healthy connection', async () => {
    const w = await open()
    const reads = h.calls.filter(c => c.path.includes('/needs-attention')).length
    h.check = async () => json({ ...result(), cleanedConnectionIds: [], upstreamCleanupFailedCount: 0 })
    await button(w, '刷新数据').trigger('click'); await flushPromises()
    expect(w.text()).toContain('确认仍在 1 条，已清理本地对接 0 条，0 条待下次继续')
    expect(h.calls.filter(c => c.path.includes('/needs-attention'))).toHaveLength(reads)
  })
  it.each([false, true])('keeps the committed manual cleanup summary when attention reread fails=%s', async fail => {
    const w = await open()
    const reads = h.calls.filter(c => c.path.includes('/needs-attention')).length
    const originalFetch = fetch
    vi.stubGlobal('fetch', vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
      if (fail && String(input).includes('/needs-attention')) {
        h.calls.push({ path: String(input), body: null })
        return Promise.resolve(json({ message: '清理后的待处理列表读取失败' }, 503))
      }
      return originalFetch(input, init)
    }))
    h.check = async () => {
      h.connections = [{ ...h.connections[0], status: 'missing' }]
      const saved = { ...result(), cleanedConnectionIds: ['101'], upstreamCleanupFailedCount: 1 }
      h.connections = []
      return json(saved)
    }
    await button(w, '刷新数据').trigger('click'); await flushPromises()
    expect(w.text()).toContain('确认仍在 0 条，已清理本地对接 1 条，0 条待下次继续')
    expect(w.text()).toContain('上游 Key 清理异常 1 条')
    expect(h.calls.filter(c => c.path.includes('/needs-attention'))).toHaveLength(reads + 1)
    if (fail) expect(w.text()).toContain('清理后的待处理列表读取失败')
    else expect(w.text()).not.toContain('已有对接暂时无法读取')
  })
  it('keeps the pending cleanup summary and refreshes attention when no row has been deleted yet', async () => {
    const w = await open()
    const reads = h.calls.filter(c => c.path.includes('/needs-attention')).length
    h.check = async () => {
      h.connections = [{ ...h.connections[0], status: 'missing', canDeleteRemote: false }]
      return json({ ...result(), cleanedConnectionIds: [], upstreamCleanupFailedCount: 0 })
    }
    await button(w, '刷新数据').trigger('click'); await flushPromises()
    expect(w.text()).toContain('已清理本地对接 0 条，1 条待下次继续')
    expect(h.calls.filter(c => c.path.includes('/needs-attention'))).toHaveLength(reads + 1)
  })
  it('requires another account check before enabling actions on a row restored in the daily list', async () => {
    const active = h.connections[0]
    const w = await open()
    const response = deferred<Response>()
    const originalFetch = fetch
    vi.stubGlobal('fetch', vi.fn((input: RequestInfo | URL, init?: RequestInit) =>
      String(input).includes('/needs-attention') ? response.promise : originalFetch(input, init)))
    h.check = async () => {
      h.connections = [{ ...active, status: 'missing', canDeleteRemote: false }]
      return json(result())
    }
    await button(w, '刷新数据').trigger('click'); await flushPromises()
    expect(button(row(w), '配置对接')).toBeUndefined()
    expect(button(row(w), '重新对接')).toBeUndefined()
    response.resolve(json({ workspaceAdminAccountId: 'ws-scoped', page: 1, pageSize: 30, total: 1, totalPages: 1, items: [
      { connection: active, reason: 'group_not_found', detail: '当地目录没有分组', lastSyncedAt: null },
    ] }))
    await flushPromises()
    expect(w.text()).not.toContain('已核对 1 条失效关联')
    expect(w.text()).toContain('旧结果没有确认最新资料')
    expect(w.text()).not.toContain('本次确认1条账号对接记录')
    h.check = async () => {
      h.connections = [active]
      return json(result())
    }
    await button(w, '刷新数据').trigger('click'); await flushPromises()
    expect(checks().map(check => check.body.mode)).toEqual(['automatic', 'manual', 'manual'])
    expect(w.find('[role="dialog"]').exists()).toBe(false)
    expect(row(w).text()).toContain('已对接')
    expect(button(row(w), '配置对接')).toBeUndefined()
  })
  it('does not reuse the missing confirmation after a failed daily read and a successful retry', async () => {
    const active = h.connections[0]
    const w = await open()
    const originalFetch = fetch
    let failed = false
    const readback = deferred<Response>()
    vi.stubGlobal('fetch', vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
      if (!String(input).includes('/needs-attention')) return originalFetch(input, init)
      if (!failed) {
        failed = true
        return Promise.resolve(json({ message: '首次日常读取失败' }, 503))
      }
      return readback.promise
    }))
    h.check = async () => {
      h.connections = [{ ...active, status: 'missing', canDeleteRemote: false }]
      return json(result())
    }
    await button(w, '刷新数据').trigger('click'); await flushPromises()
    expect(w.text()).toContain('首次日常读取失败')
    expect(w.text()).not.toContain('本次确认1条账号对接记录')
    expect(w.text()).not.toContain('已核对 1 条失效关联')
    await button(w, '重试读取已有对接').trigger('click'); await flushPromises()
    expect(button(row(w), '配置对接')).toBeUndefined()
    readback.resolve(json({ workspaceAdminAccountId: 'ws-scoped', page: 1, pageSize: 30, total: 1, totalPages: 1, items: [
      { connection: active, reason: 'group_not_found', detail: '本次读回了恢复的记录', lastSyncedAt: null },
    ] }))
    await flushPromises()
    expect(w.text()).not.toContain('首次日常读取失败')
    expect(w.text()).not.toContain('已核对 1 条失效关联')
    expect(w.text()).not.toContain('本次确认1条账号对接记录')
    h.check = async () => {
      h.connections = [active]
      return json(result())
    }
    await button(w, '刷新数据').trigger('click'); await flushPromises()
    expect(checks().map(check => check.body.mode)).toEqual(['automatic', 'manual', 'manual'])
    expect(w.find('[role="dialog"]').exists()).toBe(false)
  })
  it.each([500, 503])('HTTP %s keeps buttons blocked and performs one local reread', async status => {
    h.check = async () => json({ ...result([]), storageUncertain: status === 503, message: status === 503 ? '保存结果尚未确认' : '保存失败并已回滚', detail: '本次未修改主站', next: '请刷新核对' }, status)
    const w = await open()
    expect(row(w).findAll('button').find(b => b.text().includes('取消对接'))!.element).toHaveProperty('disabled', true)
    expect(h.calls.filter(c => c.path.includes('/list-scoped'))).toHaveLength(2)
    expect(checks()).toHaveLength(1)
    expect(w.text()).toContain(status === 503 ? '保存结果尚未确认' : '保存失败并已回滚')
  })
  it('an old site result does not overwrite a new site after browser navigation', async () => {
    const pending = deferred<Response>()
    const old = result()
    h.check = () => pending.promise
    const w = await open()
    h.rates = [rate('2', '分组乙', 'site-b')]
    h.connections = [{ ...conn('202', '2', '分组乙'), upstreamSiteId: 'site-b' }]
    h.check = async () => json(result())
    h.route.query = { siteId: 'site-b' }; await flushPromises()
    pending.resolve(json({ ...old, issues: [{ step: 'verify', detail: '旧网站错误不可显示', next: '旧提示', retryAllowed: true }] })); await flushPromises()
    expect(row(w, '分组乙')).toBeDefined()
    expect(w.text()).not.toContain('旧网站错误不可显示')
    expect(w.text()).not.toContain('分组甲')
    expect(checks()).toHaveLength(2)
  })
  it('classification editing stays available during checking and only saves local data', async () => {
    const pending = deferred<Response>(); h.check = () => pending.promise
    const w = await open()
    await row(w).get('button[aria-label*="修改分组甲的保存分类"]').trigger('click'); await flushPromises()
    const edit = w.get('[role="dialog"]')
    expect(edit.get('#group-rate-edit-title').text()).toBe('修改 范围甲 · 分组甲 的保存分类')
    expect(button(w, '刷新数据').element).toHaveProperty('disabled', true)
    await edit.get('select').setValue('openai')
    const save = edit.get('button[type="submit"]')
    expect(save.text()).toBe('保存分类')
    await save.trigger('click'); await flushPromises()
    expect(h.calls.filter(c => c.path.includes('/group-rates/type'))).toHaveLength(1)
    expect(checks()).toHaveLength(1)
    pending.resolve(json(result())); await flushPromises()
    expect(checks()).toHaveLength(1)
  })
})

describe('Review1 scoped regression from actual page entrances', () => {
  it.each(['account', 'platform', 'status'])('revokes prior confirmation after a later local reread changes %s', async field => {
    const w = await open()
    expect(row(w).findAll('button').find(b => b.text().includes('取消对接'))!.element).toHaveProperty('disabled', false)
    h.connections = [{ ...h.connections[0], ...(field === 'account' ? { adminAccountId: '909' } : field === 'platform' ? { adminPlatform: 'newapi' } : { status: 'missing' }) }]
    const sort = w.findAll('select').find(s => s.find('option[value="groupNameAsc"]').exists())!
    await sort.setValue('groupNameAsc'); await flushPromises()
    const operation = row(w).findAll('button').find(b => b.text().includes('取消对接'))
    if (field === 'status') {
      expect(operation).toBeUndefined()
      expect(button(row(w), '配置对接')).toBeUndefined()
    } else {
      expect(operation!.element).toHaveProperty('disabled', true)
    }
    expect(w.text()).toContain('关联资料')
    expect(checks()).toHaveLength(1)
  })

  it('revokes skipped permission when an empty account becomes a valid bound account on local reread', async () => {
    h.connections = [{ ...conn('101', '1', '分组甲'), adminAccountId: '' }]
    h.check = async () => json({ ...result([]), unconfirmedConnectionIds: [], skippedConnectionIds: ['101'] })
    const w = await open()
    expect(row(w).findAll('button').find(b => b.text().includes('取消对接'))!.element).toHaveProperty('disabled', false)
    h.connections = [{ ...h.connections[0], adminAccountId: '909' }]
    const sort = w.findAll('select').find(s => s.find('option[value="groupNameAsc"]').exists())!
    await sort.setValue('groupNameAsc'); await flushPromises()
    expect(row(w).findAll('button').find(b => b.text().includes('取消对接'))!.element).toHaveProperty('disabled', true)
    expect(checks()).toHaveLength(1)
  })

  it('does not reopen old website actions when the next website list fails', async () => {
    h.connections = [conn('101', '1', '分组甲', 'missing')]
    h.check = async () => json(result([]))
    const w = await open()
    expect(row(w).text()).not.toMatch(/取消对接|清理本地失效对接/)
    expect(button(row(w), '配置对接')).toBeUndefined()
    const original = fetch
    vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => String(input).includes('/group-rates?') ? json({ message: '范围乙倍率暂时无法读取', detail: '数据库读取中断，未取得新范围资料', next: '请查看Hub后端倍率读取记录' }, 500) : original(input, init)))
    h.route.query = { siteId: 'site-b' }; await flushPromises()
    for (const operation of w.findAll('tbody button').filter(b => /取消对接|清理|配置对接|重新对接/.test(b.text()))) expect(operation.element).toHaveProperty('disabled', true)
    expect(w.text()).toContain('范围乙倍率暂时无法读取')
    expect(checks()).toHaveLength(1)
  })

  it('freezes maintenance unlink identity and options while a queued search expires', async () => {
    vi.useFakeTimers()
    h.connections = [conn('101', '1', '分组甲', 'missing')]
    const w = await open()
    await button(w, '查看已有对接').trigger('click'); await flushPromises()
    await w.get('input[type="text"]').setValue('不存在的分组')
    await button(w.get('[data-attention-connection-id="101"]'), '处理对接').trigger('click'); await flushPromises()
    const dialog = w.get('[role="dialog"]')
    expect(dialog.text()).toContain('仅解除本地对接')
    await dialog.get('input[type="checkbox"]').setValue(false)
    h.rates = []; h.connections = []
    await vi.advanceTimersByTimeAsync(300); await flushPromises()
    expect(dialog.text()).toContain('仅解除本地对接')
    expect(dialog.text()).not.toContain('删除账号和 Key')
    expect(dialog.find('input[value="full"]').exists()).toBe(false)
    expect((dialog.get('input[type="checkbox"]').element as HTMLInputElement).checked).toBe(false)
    await dialog.findAll('button').find(b => b.text().trim() === '确定')!.trigger('click'); await flushPromises()
    expect(h.calls.filter(c => c.path.includes('/real-disconnect')).map(c => c.body)).toEqual([{
      connectionId: '101', mode: 'unlink', removePricingMapping: false,
      expectedConnection: expect.objectContaining({ workspaceAdminAccountId: 'ws-scoped', id: '101', upstreamSiteId: 'site-a',
        upstreamGroupId: '1', upstreamKeyId: 'key-101', adminAccountId: '101', status: 'missing', pricingMappingEnabled: true }),
    }])
    expect(checks()).toHaveLength(1)
  })

  it('highlights only the exact ID when two same-name groups share the target page', async () => {
    h.route.query = { siteId: 'site-a', focusGroupId: '61', focusGroup: '同名分组' }
    h.rates = [rate('61', '同名分组'), rate('62', '同名分组')]
    h.connections = []
    const w = await open()
    const highlighted = w.findAll('tbody tr').filter(r => r.classes().includes('outline-primary/50'))
    expect(highlighted).toHaveLength(1)
    expect(highlighted[0].element).toBe(w.findAll('tbody tr')[0].element)
    expect(checks()).toHaveLength(1)
  })

  it.each(['rates', 'options'])('shows safe local %s error cause and the exact next step', async target => {
    const original = fetch
    vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const path = String(input)
      if (target === 'rates' ? path.includes('/group-rates?') : path.includes('/upstream-sites/options')) return json({ message: '本地资料暂时无法读取', detail: '读取步骤连接中断，本次没有修改主站 token=fixture-secret', next: '请查看Hub后端本地读取记录后刷新' }, 500)
      return original(input, init)
    }))
    const w = await open()
    expect(w.text()).toContain('读取步骤连接中断，本次没有修改主站')
    expect(w.text()).toContain('请查看Hub后端本地读取记录后刷新')
    expect(w.text()).not.toContain('fixture-secret')
  })
})

describe('Review2 completed import and paused search', () => {
  it.each(['successful old mapping read', 'late failed old mapping read'])('shows the successfully resumed search without a false refresh failure or another import/check: %s', async mapping => {
    vi.useFakeTimers()
    h.connections = []
    const lateMapping = deferred<Response>()
    const original = fetch
    vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const path = String(input)
      if (path.includes('/my-sites/mapping-options')) {
        if (mapping === 'late failed old mapping read' && h.calls.some(c => c.path.endsWith('/my-sites/real-connect'))) return lateMapping.promise
        return json({ ownGroups: [{ id: '10', groupName: '主代理分组', platform: 'openai', multiplier: 1 }], mappings: [] })
      }
      if (path.endsWith('/my-sites/real-connect')) {
        const req = JSON.parse(String(init?.body)); h.calls.push({ path, body: req })
        h.rates = [rate('1', '搜索后分组')]
        return json({ workspaceAdminAccountId: 'ws-scoped', configurationStatus: 'confirmed', connection: { id: 'c'.repeat(32), upstreamSiteId: req.upstreamSiteId, upstreamGroupId: req.upstreamGroupId, upstreamGroupName: req.upstreamGroupName, adminAccountId: '101', adminAccountName: '已创建账号', upstreamKeyId: '207', ownGroupIds: req.ownGroupIds, groupType: req.groupType, adminPlatform: 'sub2api', status: 'active', createdAt: '2026-10-13T00:00:00Z', ownGroupNames: ['主代理分组'], pricingMappingEnabled: true, canDeleteRemote: true, provisioningMode: 'managed' }, configuration: { observation: 'creation', adminAccountId: '101', name: '已创建账号', platform: req.groupType, priority: 100, concurrency: 50, passthrough: false, poolMode: true, upstreamBillingProbeEnabled: true, ownGroups: [{ id: '10', name: '主代理分组' }], modelState: 'synced', models: ['verified-model'] } })
      }
      return original(input, init)
    }))
    const w = await open()
    await w.get('input[name="groupRateSearch"]').setValue('搜索后分组')
    await row(w).findAll('button').find(b => b.text().includes('配置对接'))!.trigger('click'); await flushPromises()
    const dialog = w.get('[role="dialog"]')
    await dialog.findAll('label').find(label => label.text().includes('主代理分组'))!.get('input[type="checkbox"]').setValue(true)
    await dialog.get('form').trigger('submit'); await flushPromises()
    await vi.advanceTimersByTimeAsync(300); await flushPromises()
    if (mapping === 'late failed old mapping read') { lateMapping.resolve(json({ message: '旧读取在新列表完成后失败' }, 500)); await flushPromises() }
    expect(w.find('[role="dialog"]').exists()).toBe(false)
    expect(row(w, '搜索后分组')).toBeDefined()
    expect(h.calls.filter(c => c.path.includes('/my-sites/real-connect') && !c.path.includes('/real-connections'))).toHaveLength(1)
    expect(checks()).toHaveLength(1)
    expect(w.text()).not.toContain('列表刷新失败')
    expect(w.text()).not.toContain('真实对接创建失败')
    const lastList = h.calls.filter(c => c.path.includes('/group-rates?')).at(-1)!
    expect(new URL(lastList.path, 'http://local').searchParams.get('search')).toBe('搜索后分组')
  })
})


describe('retained skipped operation identity after Review1 fix', () => {
  it.each(['empty', 'other'])('keeps an unchanged %s-platform skipped record usable after ordinary rereads', async variant => {
    h.connections = [{ ...conn('101', '1', '分组甲'), ...(variant === 'empty' ? { adminAccountId: '' } : { adminPlatform: 'newapi' }) }]
    h.check = async () => json({ ...result([]), unconfirmedConnectionIds: [], skippedConnectionIds: ['101'] })
    const w = await open()
    const sort = w.findAll('select').find(s => s.find('option[value="groupNameAsc"]').exists())!
    await sort.setValue('groupNameAsc'); await flushPromises()
    expect(row(w).findAll('button').find(b => b.text().includes('取消对接'))!.element).toHaveProperty('disabled', false)
    expect(checks()).toHaveLength(1)
  })
  it('revokes a skipped other-platform record after it becomes a Sub2API account', async () => {
    h.connections = [{ ...conn('101', '1', '分组甲'), adminPlatform: 'newapi' }]
    h.check = async () => json({ ...result([]), unconfirmedConnectionIds: [], skippedConnectionIds: ['101'] })
    const w = await open()
    h.connections = [{ ...h.connections[0], adminPlatform: 'sub2api' }]
    const sort = w.findAll('select').find(s => s.find('option[value="groupNameAsc"]').exists())!
    await sort.setValue('groupNameAsc'); await flushPromises()
    expect(row(w).findAll('button').find(b => b.text().includes('取消对接'))!.element).toHaveProperty('disabled', true)
    expect(checks()).toHaveLength(1)
  })
})

const installCompletedImportFixture = (afterCreate: () => void, readFailure = false) => {
  const original = fetch
  let completed = false
  vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const path = String(input)
    if (path.includes('/my-sites/mapping-options')) return json({ ownGroups: [{ id: '10', groupName: '保留分组', platform: 'openai', multiplier: 1 }], mappings: [] })
    if (completed && readFailure && path.includes('/group-rates?')) return json({ message: '倍率本地读取失败', detail: '本次没有取得新列表', next: '请刷新重试' }, 500)
    if (path.endsWith('/my-sites/real-connect')) {
      const req = JSON.parse(String(init?.body)); h.calls.push({ path, body: req })
      completed = true
      afterCreate()
      return json({ workspaceAdminAccountId: 'ws-scoped', configurationStatus: 'confirmed', connection: {
        id: 'd'.repeat(32), upstreamSiteId: req.upstreamSiteId, upstreamGroupId: req.upstreamGroupId, upstreamGroupName: req.upstreamGroupName,
        adminAccountId: '101', adminAccountName: '已创建账号', upstreamKeyId: '207', ownGroupIds: req.ownGroupIds,
        groupType: req.groupType, adminPlatform: 'sub2api', status: 'active', createdAt: '2026-10-13T00:00:00Z', ownGroupNames: ['保留分组'], pricingMappingEnabled: true, canDeleteRemote: true, provisioningMode: 'managed',
      }, configuration: { observation: 'creation', adminAccountId: '101', name: '已创建账号', platform: req.groupType, priority: 100, concurrency: 50,
        passthrough: false, poolMode: true, upstreamBillingProbeEnabled: true, ownGroups: [{ id: '10', name: '保留分组' }], modelState: 'synced', models: ['verified-model'] } })
    }
    return original(input, init)
  }))
}
const openCompletedImport = async (w: VueWrapper) => {
  await row(w).findAll('button').find(b => b.text().includes('配置对接'))!.trigger('click'); await flushPromises()
  const dialog = w.get('[role="dialog"]')
  await dialog.findAll('label').find(label => label.text().includes('保留分组'))!.get('input[type="checkbox"]').setValue(true)
  return dialog
}
describe('Review2 retained new-range and real-failure boundaries', () => {
  it('enters the deferred new website and performs its automatic check after completed import closes', async () => {
    h.connections = []
    installCompletedImportFixture(() => { h.rates = [rate('2', '范围乙分组', 'site-b')] })
    const w = await open()
    const dialog = await openCompletedImport(w)
    h.route.query = { siteId: 'site-b' }; await flushPromises()
    expect(w.find('[role="dialog"]').exists()).toBe(true)
    await dialog.get('form').trigger('submit'); await flushPromises()
    expect(row(w, '范围乙分组')).toBeDefined()
    expect(checks()).toHaveLength(2)
    expect(checks().at(-1)!.body).toMatchObject({ siteId: 'site-b', mode: 'automatic' })
    expect(w.text()).not.toContain('列表刷新失败')
    expect(h.calls.filter(c => c.path.endsWith('/my-sites/real-connect'))).toHaveLength(1)
  })
  it('preserves the completed-import refresh warning for a real failure in the same page generation', async () => {
    h.connections = []
    installCompletedImportFixture(() => undefined, true)
    const w = await open()
    const dialog = await openCompletedImport(w)
    await dialog.get('form').trigger('submit'); await flushPromises()
    expect(w.find('[role="dialog"]').exists()).toBe(false)
    expect(w.text()).toContain('导入结果已返回，但列表刷新失败')
    expect(w.text()).toContain('不要因此再次导入')
    expect(w.text()).not.toContain('真实对接创建失败')
    expect(checks()).toHaveLength(1)
    expect(h.calls.filter(c => c.path.endsWith('/my-sites/real-connect'))).toHaveLength(1)
  })
})

describe('account name identity and asynchronous boundaries',()=>{
  it('cannot publish old account names after workspace switching',async()=>{
    const pending=deferred<Response>()
    h.check=()=>pending.promise
    const w=await open()
    h.connections=[{...conn('101','2','新工作区分组'),adminAccountName:'新工作区账号'}]
    h.rates=[rate('2','新工作区分组')]
    const originalFetch=fetch
    vi.stubGlobal('fetch',vi.fn(async(input:RequestInfo|URL,init?:RequestInit)=>{
      const response=await originalFetch(input,init)
      if(String(input).includes('/group-rates?')&&new URL(String(input),'http://local').searchParams.get('workspaceAdminAccountId')==='ws-new')return json({...await response.json(),workspaceAdminAccountId:'ws-new'})
      return response
    }))
    h.check=async()=>json({...result(),workspaceAdminAccountId:'ws-new'})
    h.local=async()=>json({workspaceAdminAccountId:'ws-new',items:h.connections})
    h.currentAccount.value={id:'ws-new',platform:'sub2api'};await flushPromises()
    pending.resolve(json({...result([]),issues:[{connectionId:'101',accountId:'101',accountName:'旧工作区不应出现',step:'detail',detail:'读取未完成',next:'请刷新',retryAllowed:true}]}));await flushPromises()
    expect(w.text()).not.toContain('旧工作区不应出现')
    expect(row(w,'新工作区分组')).toBeDefined()
    expect(row(w,'新工作区分组').findAll('button').find(b=>b.text().includes('取消对接'))!.element).toHaveProperty('disabled',false)
    expect(checks()).toHaveLength(2)
  })
  it('keeps batch-wide errors unlabelled even if they carry an empty or accidental name',async()=>{
    h.check=async()=>json({...result([]),issues:[{accountName:'不能借给全批次的账号',step:'verify',detail:'主站验证未完成',next:'请更新主站登录',retryAllowed:true}]})
    const w=await open();expect(w.text()).toContain('主站验证未完成。请更新主站登录')
    expect(w.text()).not.toContain('不能借给全批次的账号')
    expect(w.text()).not.toContain('账号（名称暂未读到）：')
  })
  it('uses the frozen legacy name even if local rereading fails and keeps operations disabled',async()=>{
    h.connections=[{...conn('213','1','分组甲'),adminAccountName:'检查前冻结完整名称'}]
    let reads=0
    h.local=async()=>++reads===1?json({workspaceAdminAccountId:'ws-scoped',items:h.connections}):json({message:'保存对接重新读取失败',detail:'查询中断，旧值仍保留',next:'请刷新重试'},500)
    h.check=async()=>json({...result([]),issues:[{connectionId:'213',accountId:'213',step:'detail',detail:'读取主站账号213时未能确认：维护 363',next:'请刷新',retryAllowed:true}]})
    const w=await open();expect(w.text()).toContain('账号「检查前冻结完整名称」：')
    expect(w.text()).toContain('维护 363');expect(w.text()).not.toContain('账号213')
    expect(row(w).findAll('button').some(b=>/取消对接|配置对接|清理本地/.test(b.text()))).toBe(false)
    expect(w.text()).toContain('本页对接资料暂时无法读取')
    expect(checks()).toHaveLength(1);expect(reads).toBe(2)
  })
})
