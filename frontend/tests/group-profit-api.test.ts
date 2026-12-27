// @vitest-environment jsdom

import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import { getGroupProfitToday } from '@/modules/admin/api/dashboardAdmin'
import { GENERIC_SERVER_REASON, NETWORK_REASON, ReadFailure, TIMEOUT_REASON, timedRead } from '@/modules/admin/api/timedRead'
import { authUnauthorizedErrorKey, handleAuthExpired } from '@/modules/auth/api/auth'
import { profitResponse } from './fixtures/groupProfit'

vi.mock('@/modules/auth/api/auth', async (importOriginal) => ({
  ...(await importOriginal<typeof import('@/modules/auth/api/auth')>()),
  getAccessToken: () => 'fixture-token',
  handleAuthExpired: vi.fn(),
}))

const jsonResponse = (status: number, body: unknown) => new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } })
const textResponse = (status: number, body: string) => new Response(body, { status, headers: { 'Content-Type': 'text/html' } })

// 一个会响应中止信号的 fetch：永远等待，直到被中止。
const hangingFetch = () => vi.fn((_url: string, init?: RequestInit) => new Promise<Response>((_resolve, reject) => {
  const abort = () => reject(new DOMException('aborted', 'AbortError'))
  if (init?.signal?.aborted) abort() // 真实的 fetch 遇到已经中止的信号会立刻失败
  else init?.signal?.addEventListener('abort', abort)
}))

beforeEach(() => { vi.useFakeTimers(); vi.mocked(handleAuthExpired).mockClear() })
afterEach(() => { vi.useRealTimers(); vi.unstubAllGlobals() })

describe('getGroupProfitToday', () => {
  it('accepts estimated account costs and pending group fees', async () => {
    const response = profitResponse({ issues: [{ kind: 'group_cost_pending', amount: 0.87, siteName: 'aimoniker' }] })
    response.groups[0].accounts[0].estimated = true
    vi.stubGlobal('fetch', vi.fn().mockResolvedValue(jsonResponse(200, response)))
    expect(await getGroupProfitToday()).toEqual(response)
  })

  it('returns the response and sends an authorised GET to the group profit endpoint', async () => {
    const response = profitResponse()
    const fetchMock = vi.fn(async () => jsonResponse(200, response))
    vi.stubGlobal('fetch', fetchMock)
    await expect(getGroupProfitToday(new AbortController().signal)).resolves.toEqual(response)
    const [url, init] = fetchMock.mock.calls[0] as unknown as [string, RequestInit]
    expect(url).toMatch(/\/dashboard\/group-profit-today$/)
    expect((init.headers as Record<string, string>).Authorization).toBe('Bearer fixture-token')
  })

  it.each([
    ['no_requests', 'no_requests'],
    ['has_requests', 'has_requests'],
    ['future_value', undefined],
    [0, undefined],
    [null, undefined],
    [undefined, undefined],
  ])('accepts compatible profit responses with request evidence %s', async (requestEvidence, expected) => {
    const response = profitResponse()
    const issues = [{ kind: 'cost_without_usage', amount: 2, requestEvidence }]
    const fetchMock = vi.fn(async () => jsonResponse(200, { ...response, issues }))
    vi.stubGlobal('fetch', fetchMock)

    const result = await getGroupProfitToday()
    expect(result.issues).toEqual([{ kind: 'cost_without_usage', amount: 2, ...(expected ? { requestEvidence: expected } : {}) }])
    expect(result.attributedCost).toBe(response.attributedCost)
    expect(fetchMock).toHaveBeenCalledTimes(1)
  })

  it('reports a network failure when the connection drops while the response body is being downloaded', async () => {
    const brokenBody = { ok: true, status: 200, text: async () => { throw new TypeError('network error') } } as unknown as Response
    vi.stubGlobal('fetch', vi.fn(async () => brokenBody))
    await expect(getGroupProfitToday(new AbortController().signal)).rejects.toMatchObject({ kind: 'network', reason: NETWORK_REASON })
  })

  it.each([
    ['an empty object', {}],
    ['a group without amounts', { ...profitResponse(), groups: [{ groupId: '1', groupName: '甲' }] }],
    ['no workspace id', { ...profitResponse(), workspaceAdminAccountId: '' }],
    ['no reconciliation', { ...profitResponse(), reconciliation: undefined }],
    ['an issue kind the page does not know', { ...profitResponse(), issues: [{ kind: 'future_kind' }] }],
    ['a group name that is a number', { ...profitResponse(), groups: [{ ...profitResponse().groups[0], groupName: 123 }] }],
    ['an issue with a numeric site name', { ...profitResponse(), issues: [{ kind: 'site_cost_missing', siteName: 7 }] }],
    ['a null entry in issues', { ...profitResponse(), issues: [null, { kind: 'site_cost_missing' }] }],
    ['an issue whose list field is not an array', { ...profitResponse(), issues: [{ kind: 'cost_without_usage', sites: '站点甲' }] }],
    ['an account row without amounts', { ...profitResponse(), groups: [{ groupId: '1', groupName: '甲', revenue: 1, cost: 0, profit: 1, otherRevenue: 1, accounts: [{ accountId: '9' }] }] }],
    ['a non-boolean estimate flag', { ...profitResponse(), groups: [{ ...profitResponse().groups[0], accounts: [{ ...profitResponse().groups[0].accounts[0], estimated: 'false' }] }] }],
    ['a checkable reconciliation with a missing item', { ...profitResponse(), reconciliation: { ...profitResponse().reconciliation, discount: null } }],
    ['a checkable reconciliation without matched', { ...profitResponse(), reconciliation: { ...profitResponse().reconciliation, matched: undefined } }],
  ])('treats %s in a 200 reply as an unrecognised server reply instead of a success', async (_name, body) => {
    vi.stubGlobal('fetch', vi.fn(async () => jsonResponse(200, body)))
    await expect(getGroupProfitToday(new AbortController().signal)).rejects.toMatchObject({ kind: 'server', reason: GENERIC_SERVER_REASON })
  })

  it('reports a cancelled read when the caller aborts, even if the transport reports a network error', async () => {
    vi.stubGlobal('fetch', hangingFetch())
    const controller = new AbortController()
    const pending = getGroupProfitToday(controller.signal)
    controller.abort()
    await expect(pending).rejects.toMatchObject({ kind: 'cancelled' })
  })

  it('reports a cancelled read when the signal was already aborted before the call', async () => {
    vi.stubGlobal('fetch', hangingFetch())
    const controller = new AbortController()
    controller.abort()
    await expect(getGroupProfitToday(controller.signal)).rejects.toMatchObject({ kind: 'cancelled' })
  })

  it('stops waiting after 30 seconds and says so', async () => {
    vi.stubGlobal('fetch', hangingFetch())
    const pending = getGroupProfitToday(new AbortController().signal)
    const settled = pending.catch((error) => error)
    await vi.advanceTimersByTimeAsync(29_999)
    let early = false
    void settled.then(() => { early = true })
    await Promise.resolve()
    expect(early).toBe(false)
    await vi.advanceTimersByTimeAsync(1)
    const error = await settled
    expect(error).toBeInstanceOf(ReadFailure)
    expect(error).toMatchObject({ kind: 'timeout', reason: TIMEOUT_REASON })
    expect(TIMEOUT_REASON).toBe('读取超过 30 秒，已停止等待')
  })

  it('reports a network failure when the browser cannot reach the service', async () => {
    vi.stubGlobal('fetch', vi.fn(async () => { throw new TypeError('Failed to fetch') }))
    await expect(getGroupProfitToday()).rejects.toMatchObject({ kind: 'network', reason: NETWORK_REASON })
    expect(NETWORK_REASON).toBe('没有连上本站服务')
  })

  it('shows the backend reason for a server error', async () => {
    vi.stubGlobal('fetch', vi.fn(async () => jsonResponse(502, { message: 'admin.dashboard.groups.profitReadFailed', reason: '读取主站分组清单失败，对象 主站，原因：读取超过允许的时间' })))
    await expect(getGroupProfitToday()).rejects.toMatchObject({ kind: 'server', reason: expect.stringContaining('读取主站分组清单失败，对象 主站') })
  })

  it('uses the generic notice when the error body is not JSON (for example a gateway page)', async () => {
    vi.stubGlobal('fetch', vi.fn(async () => textResponse(502, '<html>Bad Gateway</html>')))
    await expect(getGroupProfitToday()).rejects.toMatchObject({ kind: 'server', reason: GENERIC_SERVER_REASON })
    expect(GENERIC_SERVER_REASON).toBe('本站服务返回了无法识别的内容')
  })

  it('uses the generic notice when a JSON error has no reason', async () => {
    vi.stubGlobal('fetch', vi.fn(async () => jsonResponse(500, { message: 'admin.dashboard.adminAuth.errors.unknown' })))
    await expect(getGroupProfitToday()).rejects.toMatchObject({ kind: 'server', reason: GENERIC_SERVER_REASON })
  })

  it('hands login expiry to the existing handler and rethrows the original error', async () => {
    vi.stubGlobal('fetch', vi.fn(async () => jsonResponse(401, { message: authUnauthorizedErrorKey })))
    const error = await getGroupProfitToday().catch((caught) => caught)
    expect(error).not.toBeInstanceOf(ReadFailure)
    expect(error.message).toBe(authUnauthorizedErrorKey)
    expect(handleAuthExpired).toHaveBeenCalledTimes(1)
  })

  it('shows the generic notice for a 401 whose body is an HTML gateway page', async () => {
    vi.stubGlobal('fetch', vi.fn(async () => textResponse(401, '<html>Unauthorized</html>')))
    await expect(getGroupProfitToday()).rejects.toMatchObject({ kind: 'server', reason: GENERIC_SERVER_REASON })
    expect(handleAuthExpired).not.toHaveBeenCalled()
  })
})

describe('timedRead', () => {
  it('clears its timer and listener when the read finishes', async () => {
    const external = new AbortController()
    const removeSpy = vi.spyOn(external.signal, 'removeEventListener')
    await expect(timedRead(async () => 'ok', external.signal)).resolves.toBe('ok')
    expect(removeSpy).toHaveBeenCalledWith('abort', expect.any(Function))
    expect(vi.getTimerCount()).toBe(0)
  })

  it('prefers "cancelled" over "timeout" when both apply', async () => {
    const external = new AbortController()
    const pending = timedRead(() => new Promise<never>((_resolve, reject) => { setTimeout(() => reject(new Error('x')), 40_000) }), external.signal, 1_000)
    const settled = pending.catch((error) => error)
    await vi.advanceTimersByTimeAsync(1_000)
    external.abort()
    await vi.advanceTimersByTimeAsync(40_000)
    expect(await settled).toMatchObject({ kind: 'cancelled' })
  })
})
