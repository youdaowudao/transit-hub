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
