// @vitest-environment jsdom

import { flushPromises } from '@vue/test-utils'
import { createMemoryHistory, createRouter } from 'vue-router'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { reopenPageAfterUpdate } from '@/lib/reopenPageAfterUpdate'
import { clearRouteError, routeErrorKey } from '@/lib/routeError'

const page = { template: '<div />' }
const openPage = vi.fn()

// 与 Vite 生产包一致：页面文件加载失败时先发出 vite:preloadError，再把同一个错误抛给路由。
const missingChunk = async () => {
  const error = new TypeError('Failed to fetch dynamically imported module')
  window.dispatchEvent(Object.assign(new Event('vite:preloadError', { cancelable: true }), { payload: error }))
  throw error
}

const setup = () => {
  const router = createRouter({
    history: createMemoryHistory(),
    routes: [
      { path: '/', component: page },
      { path: '/old-page', component: missingChunk },
      { path: '/broken', component: async () => { throw new Error('page code failed') } },
    ],
  })
  reopenPageAfterUpdate(router, openPage)
  return router
}

beforeEach(() => {
  openPage.mockClear()
  clearRouteError()
  vi.spyOn(console, 'error').mockImplementation(() => {})
})
afterEach(() => { vi.unstubAllGlobals(); vi.restoreAllMocks() })

describe('系统更新后旧页面打开别的菜单', () => {
  it('旧页面文件已不存在时，重新打开要去的页面并保留查询条件', async () => {
    vi.stubGlobal('fetch', vi.fn(async () => new Response('<!doctype html>')))
    const router = setup()
    await router.push('/')
    await router.push('/old-page?tab=2#row').catch(() => {})
    await flushPromises()
    expect(openPage).toHaveBeenCalledExactlyOnceWith('/old-page?tab=2#row')
    expect(routeErrorKey.value).toBe('')
  })

  it.each([
    ['网络中断', async () => { throw new TypeError('offline') }],
    ['服务正在重启', async () => new Response('', { status: 502 })],
  ])('%s时留在当前页面并提示', async (_name, fetchPage) => {
    vi.stubGlobal('fetch', vi.fn(fetchPage))
    const router = setup()
    await router.push('/')
    await router.push('/old-page').catch(() => {})
    await flushPromises()
    expect(openPage).not.toHaveBeenCalled()
    expect(router.currentRoute.value.path).toBe('/')
    expect(routeErrorKey.value).toBe('admin.system.errors.pageLoad')
  })

  it('刚打开页面就加载失败时只提示，不反复刷新', async () => {
    vi.stubGlobal('fetch', vi.fn(async () => new Response('<!doctype html>')))
    const router = setup()
    await router.push('/old-page').catch(() => {})
    await flushPromises()
    expect(openPage).not.toHaveBeenCalled()
    expect(routeErrorKey.value).toBe('admin.system.errors.pageLoad')
  })

  it('页面自身的其他错误不触发重新打开', async () => {
    vi.stubGlobal('fetch', vi.fn(async () => new Response('<!doctype html>')))
    const router = setup()
    await router.push('/')
    await router.push('/broken').catch(() => {})
    await flushPromises()
    expect(openPage).not.toHaveBeenCalled()
    expect(routeErrorKey.value).toBe('')
  })
})
