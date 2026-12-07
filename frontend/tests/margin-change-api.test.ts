// @vitest-environment jsdom

import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import { getMarginChange, MARGIN_GENERIC_REASON, MARGIN_MODE_MISMATCH_REASON, MARGIN_WORKSPACE_MISMATCH_REASON } from '@/modules/admin/api/marginChange'
import { TIMEOUT_REASON } from '@/modules/admin/api/timedRead'
import { authUnauthorizedErrorKey, handleAuthExpired } from '@/modules/auth/api/auth'
import { marginResponse, marginScope } from './fixtures/marginChange'

vi.mock('@/modules/auth/api/auth', async (importOriginal) => ({
  ...(await importOriginal<typeof import('@/modules/auth/api/auth')>()),
  getAccessToken: () => 'fixture-token',
  handleAuthExpired: vi.fn(),
}))

const jsonResponse = (status: number, body: unknown) => new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } })
const hangingFetch = () => vi.fn((_url: string, init?: RequestInit) => new Promise<Response>((_resolve, reject) => {
  const abort = () => reject(new DOMException('aborted', 'AbortError'))
  if (init?.signal?.aborted) abort()
  else init?.signal?.addEventListener('abort', abort)
}))

beforeEach(() => { vi.useFakeTimers(); vi.mocked(handleAuthExpired).mockClear() })
afterEach(() => { vi.useRealTimers(); vi.unstubAllGlobals() })

describe('getMarginChange', () => {
  it('discards a reply for a different comparison mode than the one asked for', async () => {
    vi.stubGlobal('fetch', vi.fn(async () => jsonResponse(200, marginResponse({ mode: '7d_vs_prev7d' }))))
    await expect(getMarginChange('today_vs_7d', marginScope)).rejects.toMatchObject({ kind: 'server', reason: MARGIN_MODE_MISMATCH_REASON })
  })

  it.each([
    ['only the workspace and mode', { workspaceAdminAccountId: 'workspace-a', workspaceCreatedAt: '2026-01-01T00:00:00Z', mode: '7d_vs_prev7d' }],
    ['no current period', { ...marginResponse({ mode: '7d_vs_prev7d' }), current: undefined }],
    ['groups that is not an array', { ...marginResponse({ mode: '7d_vs_prev7d' }), groups: null }],
    ['effects with a missing item', { ...marginResponse({ mode: '7d_vs_prev7d' }), effects: { upstream: 0.1 } }],
    ['an unknown mode', { ...marginResponse({ mode: '7d_vs_prev7d' }), mode: 'other' }],
  ])('treats %s in a 200 reply as an unrecognised server reply instead of a success', async (_name, body) => {
    vi.stubGlobal('fetch', vi.fn(async () => jsonResponse(200, body)))
    await expect(getMarginChange('7d_vs_prev7d', marginScope)).rejects.toMatchObject({ kind: 'server', reason: MARGIN_GENERIC_REASON })
  })

  it('sends the mode and workspace in the query of an authorised GET, and returns the response', async () => {
    const response = marginResponse({ mode: '7d_vs_prev7d' })
    const fetchMock = vi.fn(async () => jsonResponse(200, response))
    vi.stubGlobal('fetch', fetchMock)
    await expect(getMarginChange('7d_vs_prev7d', marginScope)).resolves.toEqual(response)
    const [url, init] = fetchMock.mock.calls[0] as unknown as [string, RequestInit]
    const query = new URL(url, 'http://localhost').searchParams
    expect(url).toMatch(/\/dashboard\/margin-change\?/)
    expect(query.get('mode')).toBe('7d_vs_prev7d')
    expect(query.get('workspaceAdminAccountId')).toBe('workspace-a')
    expect(query.get('workspaceCreatedAt')).toBe('2026-01-01T00:00:00Z')
    expect((init.headers as Record<string, string>).Authorization).toBe('Bearer fixture-token')
  })

  it('discards a response that belongs to another workspace', async () => {
    vi.stubGlobal('fetch', vi.fn(async () => jsonResponse(200, marginResponse({ workspaceAdminAccountId: 'workspace-other' }))))
    await expect(getMarginChange('today_vs_7d', marginScope)).rejects.toMatchObject({ kind: 'server', reason: MARGIN_WORKSPACE_MISMATCH_REASON })
    vi.stubGlobal('fetch', vi.fn(async () => jsonResponse(200, marginResponse({ workspaceCreatedAt: '2030-01-01T00:00:00Z' }))))
    await expect(getMarginChange('today_vs_7d', marginScope)).rejects.toMatchObject({ kind: 'server', reason: MARGIN_WORKSPACE_MISMATCH_REASON })
  })

  it('passes through the backend reason for 4xx and 5xx replies', async () => {
    vi.stubGlobal('fetch', vi.fn(async () => jsonResponse(400, { message: 'admin.dashboard.margin.invalidMode', reason: '对比方式无效，请重新选择后再读取。' })))
    await expect(getMarginChange('today_vs_7d', marginScope)).rejects.toMatchObject({ kind: 'server', reason: '对比方式无效，请重新选择后再读取。' })
    vi.stubGlobal('fetch', vi.fn(async () => jsonResponse(422, { message: 'admin.dashboard.margin.todayIncomplete', reason: '今天的实时数据还不完整，暂时不能对比。请先点“刷新仪表盘数据”，再点“重新读取”。' })))
    await expect(getMarginChange('today_vs_7d', marginScope)).rejects.toMatchObject({ kind: 'server', reason: expect.stringContaining('今天的实时数据还不完整') })
  })

  it('uses this block\'s own generic notice when the error body has no reason', async () => {
    vi.stubGlobal('fetch', vi.fn(async () => new Response('<html>Bad Gateway</html>', { status: 502 })))
    await expect(getMarginChange('today_vs_7d', marginScope)).rejects.toMatchObject({ kind: 'server', reason: MARGIN_GENERIC_REASON })
  })

  it('classifies cancel, timeout and network failures', async () => {
    vi.stubGlobal('fetch', hangingFetch())
    const controller = new AbortController()
    const cancelled = getMarginChange('today_vs_7d', marginScope, controller.signal)
    controller.abort()
    await expect(cancelled).rejects.toMatchObject({ kind: 'cancelled' })

    const timedOut = getMarginChange('today_vs_7d', marginScope).catch((error) => error)
    await vi.advanceTimersByTimeAsync(30_000)
    expect(await timedOut).toMatchObject({ kind: 'timeout', reason: TIMEOUT_REASON })

    vi.stubGlobal('fetch', vi.fn(async () => { throw new TypeError('Failed to fetch') }))
    await expect(getMarginChange('today_vs_7d', marginScope)).rejects.toMatchObject({ kind: 'network' })
  })

  it('hands login expiry to the existing handler', async () => {
    vi.stubGlobal('fetch', vi.fn(async () => jsonResponse(401, { message: authUnauthorizedErrorKey })))
    const error = await getMarginChange('today_vs_7d', marginScope).catch((caught) => caught)
    expect(error.message).toBe(authUnauthorizedErrorKey)
    expect(handleAuthExpired).toHaveBeenCalledTimes(1)
  })
})
