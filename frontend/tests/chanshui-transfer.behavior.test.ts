// @vitest-environment jsdom
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { requestChanshui } from '../src/modules/admin/api/chanshui'
import { authTokenStorageKey } from '../src/modules/auth/api/auth'

const serve = (response: Response) => vi.stubGlobal('fetch', vi.fn().mockResolvedValue(response))
beforeEach(() => { localStorage.setItem(authTokenStorageKey, 'fixture-token') })
afterEach(() => { localStorage.removeItem(authTokenStorageKey); vi.unstubAllGlobals() })

it('保留路由及前置错误继续兼容原平面 JSON', async () => {
  const reports = [{ reportId: 'a'.repeat(32), model: 'fixture-model', accountName: '测试账号' }]
  serve(new Response(JSON.stringify({ reports }), { headers: { 'Content-Type': 'application/json' } }))
  await expect(requestChanshui('reports', {}, 'w')).resolves.toEqual({ reports })
  serve(new Response(JSON.stringify({ message: '账号地址已变化，本次没有提交，请重新选择账号。', step: 'context' }), { status: 409 }))
  const error = await requestChanshui('detect', {}, 'w').catch(e => e)
  expect(error.message).toContain('本次没有提交')
  expect(error.details.step).toBe('context')
})

it('单问响应读取失败时说明问题可能已发送及费用，不指向报告', async () => {
  const fetch = vi.fn(async () => new Response('invalid response', { status: 200 }))
  vi.stubGlobal('fetch', fetch)
  const error = await requestChanshui('ask', { targetId: 'fixture-account', prompt: 'hello' }, 'w').catch(e => e)
  expect(fetch).toHaveBeenCalledTimes(1)
  expect(fetch.mock.calls[0]![0]).toBe('/api/chanshui/ask')
  expect(error.message).toContain('产生费用')
  expect(error.message).toContain('避免重复发送')
  expect(error.message).not.toContain('报告')
  expect(error.details.operationResult).toBe('unknown')
})
