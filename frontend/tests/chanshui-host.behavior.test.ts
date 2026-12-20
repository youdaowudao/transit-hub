// @vitest-environment jsdom
import { DOMWrapper, flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import ChanshuiHost from '../src/modules/admin/components/chanshui/ChanshuiHost.vue'
import { signOutWithChanshui } from '../src/modules/admin/api/chanshui'
import { clearChanshuiCatalogForSession } from '../src/modules/admin/composables/chanshuiCatalog'
import { openChanshui } from '../src/modules/admin/composables/useChanshuiLauncher'
import { authTokenStorageKey } from '../src/modules/auth/api/auth'
import { connectChanshuiFrame } from './fixtures/chanshui-frame'

const workspaceId = 'fixture-workspace', groupId = 'g'
const accountA = { targetId: `sub2api:${workspaceId}:1`, accountId: '1', accountName: '账号甲' }
const accountB = { targetId: `sub2api:${workspaceId}:2`, accountId: '2', accountName: '账号乙' }
const previous = 'a'.repeat(32), next = 'b'.repeat(32), pendingReport = 'c'.repeat(32)
const batch = { id: 'batch', groupId, model: 'first', stopped: false, done: false, items: [
  { ...accountA, state: 'running' }, { ...accountB, state: 'waiting' },
] }
const json = (value: unknown, status = 200) => new Response(JSON.stringify(value), { status })
let wrapper: VueWrapper | undefined
const portal = () => new DOMWrapper(document.body)
const transport = vi.fn<(path: string, init: RequestInit) => Promise<Response>>()
let saved = true
beforeEach(() => {
  clearChanshuiCatalogForSession()
  localStorage.setItem(authTokenStorageKey, 'fixture-token')
  saved = true
  transport.mockReset().mockImplementation(async (path, init) => {
    if (path.endsWith('/session')) return new Response(null, { status: 204 })
    if (path.endsWith('?catalog=1')) return json({ catalog: { workspaceId, groups: [{ id: groupId, name: '第一组', accounts: [accountA, accountB] }] } })
    if (path.includes('/context?groupId=g')) return json({ canRun: true, expectedContext: { workspaceId, groupId } })
    if (path.endsWith('/models')) return json({ models: [{ id: 'first' }, { id: 'second' }] })
    if (path.endsWith('/detect')) return json({ reportId: saved ? next : pendingReport, saved, ...(saved ? {} : { message: '检测已提交，但未能记录原账号' }) }, 202)
    if (path.endsWith('/retry')) return json({}, 202)
    if (path.endsWith('/ask')) return json({ Answer: 'fixture' })
    if (path.endsWith('/batches')) return json(batch, 202)
    if (path.endsWith('/stop')) return json({ ...batch, stopped: true, items: [batch.items[0], { ...accountB, state: 'not_submitted', message: '已停止批量' }] })
    throw new Error(`unexpected fixture request: ${init.method} ${path}`)
  })
  vi.stubGlobal('fetch', transport)
})
afterEach(() => {
  wrapper?.unmount(); wrapper = undefined
  clearChanshuiCatalogForSession(); localStorage.clear(); vi.unstubAllGlobals(); vi.restoreAllMocks(); document.body.innerHTML = ''
})
const launch = async () => {
  wrapper = mount(ChanshuiHost, { attachTo: document.body, props: { workspaceId, isWorkspaceConfirmed: () => true } })
  openChanshui({ groupId, ...accountA })
  await flushPromises()
  return connectChanshuiFrame()
}
const calls = (suffix: string) => transport.mock.calls.filter(([path]) => path.endsWith(suffix))

it('原窗口只保留外壳，页内预选与模型读取不自动提交，完整原生选项和当前报告编号转发', async () => {
  const initial = await launch()
  expect(initial.snapshot().target.targetId).toBe(accountA.targetId)
  expect(initial.snapshot().catalog.groups[0].accounts).toEqual([accountA, accountB])
  expect(portal().text()).toContain('已开始的检测不能中途停止。')
  expect(portal().findAll('select, input')).toHaveLength(0)
  expect(calls('/reports')).toHaveLength(0)
  await portal().get('button[aria-label="收起检测页"]').trigger('click')
  expect(portal().find('[data-testid="chanshui-minimized"]').exists()).toBe(true)
  openChanshui({ groupId, ...accountB }); await flushPromises()
  const bridge = await connectChanshuiFrame()
  expect(bridge.snapshot().target.targetId).toBe(accountB.targetId)
  expect(bridge.frame).not.toBe(initial.frame)
  expect(portal().find('[data-testid="chanshui-minimized"]').exists()).toBe(false)
  const context = await bridge.request('context', { targetId: accountB.targetId, groupId })
  const models = await bridge.request('models', { targetId: accountB.targetId, groupId, expectedContext: context.value.expectedContext })
  expect(models.value.models).toHaveLength(2)
  expect(calls('/detect')).toHaveLength(0)
  const result = await bridge.request('detect', { targetId: accountB.targetId, groupId, model: 'first', preset: 'deep', protocol: 'openai', concurrency: 64, expectedContext: context.value.expectedContext })
  expect(result).toMatchObject({ ok: true, value: { reportId: next, saved: true } })
  expect(JSON.parse(String(calls('/detect')[0]![1].body))).toMatchObject({ targetId: accountB.targetId, groupId, model: 'first', preset: 'deep', protocol: 'openai', concurrency: 64 })
  await bridge.request('retry', { reportId: previous })
  expect(calls('/retry').map(([path]) => path)).toEqual([`/api/chanshui/reports/${previous}/retry`])
  expect(calls('/reports')).toHaveLength(0)
})

it('受理后关联记录失败仍把新编号和具体原因传给原页，不增加报告查询', async () => {
  const bridge = await launch()
  saved = false
  const result = await bridge.request('detect', { targetId: accountA.targetId, groupId, model: 'first' })
  expect(result).toMatchObject({ ok: true, value: { reportId: pendingReport, saved: false, message: '检测已提交，但未能记录原账号' } })
  expect(calls('/reports')).toHaveLength(0)
  expect(calls('/retry')).toHaveLength(0)
})

it('批量只转发明确账号，活动批次拒绝重复开始，停止保留已经运行的账号', async () => {
  const bridge = await launch()
  const input = { groupId, model: 'first', preset: 'deep', targetIds: [accountA.targetId] }
  expect(await bridge.request('start-batch', input)).toMatchObject({ ok: true })
  expect(JSON.parse(String(calls('/batches')[0]![1].body)).targetIds).toEqual([accountA.targetId])
  expect(bridge.snapshot().batch.items[0].state).toBe('running')
  expect(await bridge.request('start-batch', input)).toMatchObject({ ok: false })
  expect(calls('/batches')).toHaveLength(1)
  await bridge.request('stop-batch', { batchId: batch.id })
  expect(bridge.snapshot().batch.stopped).toBe(true)
  expect(bridge.snapshot().batch.items[0].state).toBe('running')
  expect(bridge.snapshot().batch.items[1].state).toBe('not_submitted')
})

it('拒绝其他来源、非当前 iframe 和旧窗口调用', async () => {
  const bridge = await launch()
  const data = { kind: 'chanshui.request', windowId: bridge.snapshot().windowId, id: 'forged', op: 'detect', params: {} }
  bridge.dispatch(data, 'https://other.invalid')
  bridge.dispatch(data, window.location.origin, window)
  bridge.dispatch({ ...data, windowId: data.windowId - 1 })
  await flushPromises()
  expect(calls('/detect')).toHaveLength(0)
  await bridge.request('ask', { targetId: accountA.targetId, groupId, prompt: 'fixture' })
  expect(calls('/ask')).toHaveLength(1)
})

it('操作拒绝向页内返回原具体错误，不切换或重载报告', async () => {
  const bridge = await launch()
  const reason = '原报告的账号、分组、地址或协议已变化，请新建检测；原报告没有修改。'
  transport.mockResolvedValueOnce(json({ message: reason }, 409))
  expect(await bridge.request('retry', { reportId: previous })).toMatchObject({ ok: false, message: reason })
  expect(document.querySelector('iframe')).toBe(bridge.frame)
})

it.each([204, 503])('退出时先清会话且无需工作区，HTTP %s 仍清本地登录', async status => {
  let tokenAtClear: string | null = null
  transport.mockImplementationOnce(async () => {
    tokenAtClear = localStorage.getItem(authTokenStorageKey)
    return new Response(null, { status })
  })
  await signOutWithChanshui()
  expect(transport).toHaveBeenCalledExactlyOnceWith('/api/chanshui/session/clear', expect.objectContaining({ method: 'POST', headers: { Authorization: 'Bearer fixture-token' } }))
  expect(tokenAtClear).toBe('fixture-token')
  expect(localStorage.getItem(authTokenStorageKey)).toBeNull()
})
