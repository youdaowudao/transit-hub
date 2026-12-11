// @vitest-environment jsdom
import { flushPromises, mount, type DOMWrapper, type VueWrapper } from '@vue/test-utils'
import { reactive, ref } from 'vue'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import GroupRatesView from '@/modules/admin/views/GroupRatesView.vue'
import type { ScopedCheckIssue } from '@/modules/admin/types/mySites'

const state = vi.hoisted(() => ({
  route: null as any,
  account: null as any,
  rendered: null as VueWrapper | null,
  calls: [] as { path: string; body: any }[],
  check: null as null | ((signal?: AbortSignal | null) => Promise<Response>),
  failRead: false,
}))
vi.mock('vue-router', () => ({ useRoute: () => state.route, useRouter: () => ({ push: vi.fn(), replace: vi.fn(async (next: any) => { state.route.query = next.query }) }) }))
vi.mock('@/modules/admin/composables/useAdminAccounts', () => ({ useAdminAccounts: () => state.account }))
vi.mock('@/modules/auth/api/auth', () => ({ getAccessToken: () => null, handleAuthExpired: vi.fn(), isUnauthorizedApiResponse: (status: number) => status === 401, authUnauthorizedErrorKey: 'auth.errors.unauthorized' }))

const json = (payload: unknown, status = 200) => new Response(JSON.stringify(payload), { status })
const checked = (confirmedStatuses: Record<string, 'active' | 'missing'>, issues: ScopedCheckIssue[] = [], workspace = 'ws-cleanup', extra: Record<string, unknown> = {}) => json({
  workspaceAdminAccountId: workspace, total: Object.keys(confirmedStatuses).length,
  confirmedConnectionIds: Object.keys(confirmedStatuses), confirmedStatuses, issues,
  unconfirmedConnectionIds: [], changedConnectionIds: [], skippedConnectionIds: [], storageUncertain: false,
  ...extra,
})
const namedButton = (wrapper: VueWrapper | DOMWrapper<Element>, text: string) => {
  const button = wrapper.findAll('button').find(item => item.text() === text)
  expect(button, `button ${text}`).toBeDefined()
  return button!
}
const mountPage = async () => {
  const wrapper = mount(GroupRatesView, { attachTo: document.body })
  state.rendered = wrapper
  await flushPromises()
  return wrapper
}
const openedCleanup = (wrapper: VueWrapper) => wrapper.get('[role="dialog"]')
const cleanupChecks = () => state.calls.filter(call => call.path === '/api/my-sites/real-connections/check-scoped' && call.body.mode === 'inventory')
const cleanupUnlinks = () => state.calls.filter(call => call.path === '/api/my-sites/real-disconnect')
const pendingResponse = () => {
  let finish!: (response: Response) => void
  const promise = new Promise<Response>(resolve => { finish = resolve })
  return { finish, promise }
}

beforeEach(() => {
  state.route = reactive({ query: {} as Record<string, string> })
  state.account = { currentAccount: ref({ id: 'ws-cleanup', platform: 'sub2api', createdAt: '2031-01-01T00:00:00Z' }) }
  state.calls = []
  state.check = null
  state.failRead = false
  vi.stubGlobal('fetch', vi.fn(async (url: string, init: RequestInit = {}) => {
    const { pathname: path, searchParams } = new URL(String(url), 'http://local')
    const body = init.body ? JSON.parse(String(init.body)) : null
    state.calls.push({ path, body })
    const workspace = state.account.currentAccount.value.id
    if (path.endsWith('/check-scoped')) return body.mode === 'inventory' && state.check ? state.check(init.signal) : checked({}, [], workspace)
    if (path.endsWith('/real-connections')) return json([])
    if (path.endsWith('/real-disconnect')) return json({ ok: true })
    if (path.endsWith('/own-group-rates')) return json({ workspaceAdminAccountId: workspace, groups: [] })
    if (path.endsWith('/list-scoped') && state.failRead) return json({ message: '本地对接读取失败', detail: '存储访问失败', next: '请重试' }, 500)
    if (path.endsWith('/list-scoped') || path.endsWith('/upstream-sites/options')) return json({ workspaceAdminAccountId: workspace, items: [] })
    if (path.endsWith('/needs-attention') || path.endsWith('/group-rates')) return json({
      workspaceAdminAccountId: workspace, items: [], total: 0, page: 1, pageSize: 30, totalPages: 0,
      types: [], platforms: [], statusCounts: { all: 0, mapped: 0, unmapped: 0 },
    })
    if (path.includes('/dashboard')) return json({ platform: state.account.currentAccount.value.platform, date: searchParams.get('date') })
    return json({})
  }))
})
afterEach(() => { state.rendered?.unmount(); state.rendered = null; vi.unstubAllGlobals(); document.body.innerHTML = '' })

describe('group rates stale connection cleanup', () => {
  it('one explicit whole-workspace request cleans even mapped rows, shows committed results and refreshes local lists', async () => {
    state.check = async () => checked({ mapped: 'missing', plain: 'missing', pending: 'missing', restored: 'active' }, [
      { connectionId: 'plain', accountName: '主站账号 plain', step: 'cleanup_key', detail: '上游 Key 未确认删除，本地对接已清理', next: '到上游 Key 管理核对', retryAllowed: false },
    ], 'ws-cleanup', { total: 6, cleanedConnectionIds: ['mapped', 'plain'], upstreamCleanupFailedCount: 1, unconfirmedConnectionIds: ['unsafe'], skippedConnectionIds: ['other'] })
    const page = await mountPage()
    const callsBefore = state.calls.length
    await namedButton(page, '清理失效对接').trigger('click')
    const dialog = openedCleanup(page)
    expect(dialog.text()).toContain('核对当前工作区全部主站账号')
    expect(dialog.text()).toContain('原对接对应调价来源会移除')
    expect(state.calls).toHaveLength(callsBefore)
    await namedButton(dialog, '开始核对并清理').trigger('click')
    await flushPromises()
    expect(cleanupChecks().map(call => call.body)).toEqual([{ workspaceAdminAccountId: 'ws-cleanup', workspaceCreatedAt: '2031-01-01T00:00:00Z', mode: 'inventory', workspaceWide: true }])
    expect(dialog.text()).toContain('确认仍在 1 条，已清理本地对接 2 条，1 条待下次继续，1 条未确认，1 条不适用')
    expect(dialog.text()).toContain('上游 Key 清理异常 1 条')
    expect(dialog.text()).toContain('到上游 Key 管理核对')
    expect(dialog.text()).not.toContain('需要逐条处理')
    expect(dialog.findAll('input[type="checkbox"]')).toHaveLength(0)
    expect(cleanupUnlinks()).toHaveLength(0)
    expect(state.calls.filter(call => call.path === '/api/my-sites/real-connections')).toHaveLength(0)
    expect(state.calls.filter(call => call.path === '/api/my-sites/real-connections/check')).toHaveLength(0)
    expect(state.calls.slice(state.calls.findIndex(call => call.path.endsWith('/check-scoped') && call.body.mode === 'inventory') + 1).map(call => call.path)).toEqual(expect.arrayContaining([
      '/api/group-rates', '/api/my-sites/real-connections/list-scoped', '/api/my-sites/real-connections/needs-attention',
    ]))
  })

  it('cancelling reports uncertain committed outcomes, rereads once and never sends individual deletes', async () => {
    state.check = async signal => new Promise((_, reject) => signal?.addEventListener('abort', () => reject(new DOMException('Aborted', 'AbortError')), { once: true }))
    const page = await mountPage()
    await namedButton(page, '清理失效对接').trigger('click')
    const dialog = openedCleanup(page)
    await namedButton(dialog, '开始核对并清理').trigger('click')
    await flushPromises()
    expect(dialog.text()).toContain('正在核对全部主站账号')
    await namedButton(dialog, '取消').trigger('click')
    await flushPromises()
    expect(cleanupChecks()).toHaveLength(1)
    expect(dialog.text()).toContain('已取消本次等待；部分清理可能已完成')
    expect(dialog.text()).not.toContain('已清理本地对接')
    expect(cleanupUnlinks()).toHaveLength(0)
  })

  it('opens the deep link in Sub2API without checking and omits cleanup in NewAPI', async () => {
    state.route.query = { cleanup: 'stale' }
    const page = await mountPage()
    expect(namedButton(openedCleanup(page), '开始核对并清理').exists()).toBe(true)
    expect(state.calls.some(call => call.path === '/api/my-sites/real-connections')).toBe(false)
    expect(cleanupChecks()).toHaveLength(0)
    state.account.currentAccount.value = { id: 'other', platform: 'newapi' }
    await flushPromises()
    expect(page.find('[role="dialog"]').exists()).toBe(false)
    expect(page.findAll('button').some(button => button.text() === '清理失效对接')).toBe(false)
    expect(cleanupChecks()).toHaveLength(0)
  })

  it('ignores late check results when the workspace changes', async () => {
    const previousCheck = pendingResponse()
    state.check = async () => previousCheck.promise
    const page = await mountPage()
    await namedButton(page, '清理失效对接').trigger('click')
    await namedButton(openedCleanup(page), '开始核对并清理').trigger('click')
    await flushPromises()
    expect(cleanupChecks()).toHaveLength(1)
    state.account.currentAccount.value = { id: 'another', platform: 'sub2api', createdAt: '2031-01-02T00:00:00Z' }
    await flushPromises()
    await namedButton(page, '清理失效对接').trigger('click')
    previousCheck.finish(checked({ old: 'missing' }, [], 'ws-cleanup', { cleanedConnectionIds: ['old'], upstreamCleanupFailedCount: 0 }))
    await flushPromises()
    const dialog = openedCleanup(page)
    expect(namedButton(dialog, '开始核对并清理').exists()).toBe(true)
    expect(dialog.text()).not.toContain('已清理本地对接')
    expect(cleanupChecks()).toHaveLength(1)
    expect(cleanupUnlinks()).toHaveLength(0)
  })

  it('retains a committed result when local reread fails and explains that the page must be refreshed', async () => {
    state.check = async () => {
      state.failRead = true
      return checked({ first: 'missing' }, [], 'ws-cleanup', { cleanedConnectionIds: ['first'], upstreamCleanupFailedCount: 0 })
    }
    const page = await mountPage()
    await namedButton(page, '清理失效对接').trigger('click')
    const dialog = openedCleanup(page)
    await namedButton(dialog, '开始核对并清理').trigger('click')
    await flushPromises()
    expect(dialog.text()).toContain('已清理本地对接 1 条')
    expect(dialog.text()).toContain('本次清理结果已保存，但页面未取得最新资料，请刷新。')
    expect(cleanupChecks()).toHaveLength(1)
    expect(cleanupUnlinks()).toHaveLength(0)
  })

  it.each([
    { cleanedConnectionIds: ['active'], upstreamCleanupFailedCount: 0 },
    { cleanedConnectionIds: ['dead', 'dead'], upstreamCleanupFailedCount: 0 },
    { cleanedConnectionIds: ['dead'], upstreamCleanupFailedCount: 2 },
    { cleanedConnectionIds: ['dead'] },
  ])('rejects invalid cleanup result %j and never claims success', async extra => {
    state.check = async () => checked({ active: 'active', dead: 'missing' }, [], 'ws-cleanup', extra)
    const page = await mountPage(); await namedButton(page, '清理失效对接').trigger('click')
    const dialog = openedCleanup(page); await namedButton(dialog, '开始核对并清理').trigger('click'); await flushPromises()
    expect(dialog.text()).toContain('账号检查结果无法确认')
    expect(dialog.text()).not.toContain('已清理本地对接')
    expect(cleanupUnlinks()).toHaveLength(0)
  })
})
