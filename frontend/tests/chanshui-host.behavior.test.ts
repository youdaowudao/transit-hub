// @vitest-environment jsdom
import { DOMWrapper, flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import ChanshuiHost from '../src/modules/admin/components/chanshui/ChanshuiHost.vue'
import { signOutWithChanshui } from '../src/modules/admin/api/chanshui'
import { clearChanshuiCatalogForSession } from '../src/modules/admin/composables/chanshuiCatalog'
import { openChanshui } from '../src/modules/admin/composables/useChanshuiLauncher'
import { authTokenStorageKey } from '../src/modules/auth/api/auth'

const workspaceId = 'fixture-workspace', groupId = 'g'
const accountA = { targetId: `sub2api:${workspaceId}:1`, accountId: '1', accountName: '账号甲' }
const accountB = { targetId: `sub2api:${workspaceId}:2`, accountId: '2', accountName: '账号乙' }
const previous = { reportId: 'a'.repeat(32), accountName: accountA.accountName, model: 'first' }
const next = 'b'.repeat(32)
const pendingReport = 'c'.repeat(32)
const batch = { id: 'batch', groupId, model: 'first', stopped: false, done: false, items: [
  { ...accountA, state: 'running' }, { ...accountB, state: 'waiting' },
] }
const json = (value: unknown, status = 200) => new Response(JSON.stringify(value), { status })
let wrapper: VueWrapper | undefined
const portal = () => new DOMWrapper(document.body)
const button = (text: string) => portal().findAll('button').find(item => item.text() === text)!
const reportSelect = () => portal().get('select[name="chanshui-my-report"]')
const frame = () => portal().get('iframe')
const transport = vi.fn<(path: string, init: RequestInit) => Promise<Response>>()
let saved = true, visibleReports: typeof previous[]
beforeEach(() => {
  clearChanshuiCatalogForSession()
  localStorage.setItem(authTokenStorageKey, 'fixture-token')
  saved = true; visibleReports = [previous]
  transport.mockReset().mockImplementation(async (path, init) => {
    if (path.endsWith('/session')) return new Response(null, { status: 204 })
    if (path.endsWith('?catalog=1')) return json({ catalog: { workspaceId, groups: [{ id: groupId, name: '第一组', accounts: [accountA, accountB] }] } })
    if (path.endsWith('/context')) throw new Error('预填必须保留分组')
    if (path.includes('/context?groupId=g')) return json({ canRun: true, expectedContext: { workspaceId, groupId } })
    if (path.endsWith('/models')) return json({ models: [{ id: 'first' }, { id: 'second' }] })
    if (path.endsWith('/reports')) return json({ reports: visibleReports })
    if (path.endsWith('/detect')) {
      if (saved) { visibleReports = [{ ...previous, reportId: next, accountName: accountB.accountName }, ...visibleReports]; return json({ reportId: next, saved }, 202) }
      return json({ reportId: pendingReport, saved }, 202)
    }
    if (path.endsWith('/retry')) return json({}, 202)
    if (path.endsWith('/batches')) return json(batch, 202)
    if (path.endsWith('/stop')) return json({ ...batch, stopped: true, items: [batch.items[0], { ...accountB, state: 'not_submitted', message: '已停止批量' }] })
    throw new Error(`unexpected fixture request: ${init.method} ${path}`)
  })
  vi.stubGlobal('fetch', transport)
})
afterEach(() => {
  wrapper?.unmount(); wrapper = undefined
  clearChanshuiCatalogForSession(); localStorage.clear(); vi.unstubAllGlobals(); document.body.innerHTML = ''
})
const launch = async () => {
  wrapper = mount(ChanshuiHost, { attachTo: document.body, props: { workspaceId, isWorkspaceConfirmed: () => true } })
  openChanshui({ groupId, ...accountA })
  await flushPromises()
}
const calls = (suffix: string) => transport.mock.calls.filter(([path]) => path.endsWith(suffix))

it('切换入口仅切换顶部账号；开始检测后选中新报告，重试只按我的报告所选编号', async () => {
  await launch()
  expect(frame().attributes('src')).toBe('/chanshui/')
  expect(portal().text()).toContain('用所选账号的地址和 Key 在本服务器上检测，不修改主站。')
  expect(portal().text()).toContain('已开始的检测不能中途停止。')
  expect(portal().text()).toContain('你在这里提交的报告。重试只对选中的这一份生效；在下方报告页里点到别的报告不会改变它。')
  expect(portal().text()).toContain('只重跑“我的报告”里选中那一份失败的项，用原账号；账号地址或协议变了就不能重试，请新建检测。')
  expect(reportSelect().findAll('option').map(option => option.attributes('value'))).toEqual(['', previous.reportId])
  expect(button('重试失败项').element.disabled).toBe(true)
  await portal().get('button[aria-label="收起检测页"]').trigger('click')
  expect(portal().find('[data-testid="chanshui-minimized"]').exists()).toBe(true)
  openChanshui({ groupId, ...accountB }); await flushPromises()
  expect(portal().find('[data-testid="chanshui-minimized"]').exists()).toBe(false)
  expect((portal().get('select[name="chanshui-account"]').element as HTMLSelectElement).value).toBe(accountB.targetId)
  expect(calls('/detect')).toHaveLength(0)
  await button('开始检测').trigger('click'); await flushPromises()
  expect(calls('/detect')).toHaveLength(1)
  expect(JSON.parse(String(calls('/detect')[0]![1].body))).toMatchObject({ targetId: accountB.targetId, groupId, model: 'first', preset: 'deep', protocol: '' })
  expect((reportSelect().element as HTMLSelectElement).value).toBe(next)
  await reportSelect().setValue(previous.reportId)
  expect(frame().attributes('src')).toBe(`/chanshui/history?id=${previous.reportId}`)
  const before = frame().element
  await button('重试失败项').trigger('click'); await flushPromises()
  expect(calls('/retry').map(([path]) => path)).toEqual([`/api/chanshui/reports/${previous.reportId}/retry`])
  expect(frame().element).not.toBe(before)
  expect(frame().attributes('src')).toBe(`/chanshui/history?id=${previous.reportId}`)
})

it('受理后未记入我的报告：打开新结果、保留旧列表、清空选择且不发重试', async () => {
  await launch(); saved = false
  await reportSelect().setValue(previous.reportId)
  await button('开始检测').trigger('click'); await flushPromises()
  expect(frame().attributes('src')).toBe(`/chanshui/history?id=${pendingReport}`)
  expect(portal().text()).toContain(`检测已提交（报告编号 ${pendingReport}），但没能记进“我的报告”，不能在这里重试；请不要重复提交。`)
  expect((reportSelect().element as HTMLSelectElement).value).toBe('')
  expect(reportSelect().findAll('option').map(option => option.attributes('value'))).toEqual(['', previous.reportId])
  expect(button('重试失败项').element.disabled).toBe(true)
  await button('重试失败项').trigger('click')
  expect(calls('/retry')).toHaveLength(0)
})

it('批量栏显示检测中与等待；停止仅令未提交项显示原因', async () => {
  await launch()
  expect(portal().text()).toContain('分组里的账号都测所选模型，一个测完再测下一个，不修改主站。')
  await button('批量检测分组').trigger('click'); await flushPromises()
  expect(portal().text()).toContain('不再提交还没开始的账号；已经开始的检测会继续到结束。')
  expect(portal().text()).toContain('第 1/2 个：检测中')
  expect(portal().text()).toContain('第 2/2 个：等待中')
  await button('停止批量').trigger('click'); await flushPromises()
  expect(portal().text()).toContain('第 1/2 个：检测中')
  expect(portal().text()).toContain('第 2/2 个：未提交（已停止批量）')
  expect(portal().text()).not.toContain('第 2/2 个：等待中')
  expect(button('停止批量').element.disabled).toBe(true)
})

it.each([
  ['开始检测', '/detect', 503, '检测程序没有启动成功，这次检测没有提交；请稍后重试。'],
  ['开始检测', '/detect', 503, '检测程序正在关闭，这次没有提交，请稍后重试。'],
  ['重试失败项', '/retry', 409, '原报告的账号、分组、地址或协议已变化，请新建检测；原报告没有修改。'],
])('操作拒绝时不切换报告：%s，%s', async (label, pathEnd, status, reason) => {
  await launch()
  await reportSelect().setValue(previous.reportId)
  const before = frame().element
  transport.mockResolvedValueOnce(json({ message: reason }, status))
  await button(label).trigger('click'); await flushPromises()
  expect(portal().get('[role="alert"]').text()).toBe(reason)
  expect(frame().element).toBe(before)
  expect(calls(pathEnd)).toHaveLength(1)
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

it('单次和批量检测均使用选择的协议与预设', async () => {
  await launch()
  expect((portal().get('select[name="chanshui-preset"]').element as HTMLSelectElement).value).toBe('deep')
  expect((portal().get('select[name="chanshui-protocol"]').element as HTMLSelectElement).value).toBe('')
  await portal().get('select[name="chanshui-protocol"]').setValue('chat')
  await portal().get('select[name="chanshui-preset"]').setValue('standard')
  await button('开始检测').trigger('click'); await flushPromises()
  expect(JSON.parse(String(calls('/detect')[0]![1].body))).toMatchObject({ protocol: 'chat', preset: 'standard' })
  await button('批量检测分组').trigger('click'); await flushPromises()
  expect(JSON.parse(String(calls('/batches')[0]![1].body))).toMatchObject({ protocol: 'chat', preset: 'standard' })
})
