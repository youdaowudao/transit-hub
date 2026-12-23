// @vitest-environment jsdom

import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { defineComponent } from 'vue'
import { createMemoryHistory, createRouter } from 'vue-router'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import AdminLayout from '@/modules/admin/layout/AdminLayout.vue'
import { getSystemVersion } from '@/modules/admin/api/system'
import { getAccessToken, storeAccessToken } from '@/modules/auth/api/auth'

vi.mock('@/modules/admin/composables/useAdminAccounts', async () => {
  const { ref } = await import('vue')
  return {
    useAdminAccounts: () => ({
      currentAccount: ref(null),
      isCurrentAccountSession: () => false,
      isSwitching: ref(false),
      noticeKey: ref(''),
      loadCurrentAccount: vi.fn(async () => true),
    }),
  }
})
vi.mock('@/modules/admin/api/system', () => ({ getSystemVersion: vi.fn() }))

// 空业务页面避免启动业务请求或轮询。
const EmptyPage = defineComponent({ template: '<div />' })
const wrappers: VueWrapper[] = []
const githubRepoUrl = 'https://github.com/youdaowudao/transit-hub'

async function mountLayout() {
  const router = createRouter({
    history: createMemoryHistory(),
    routes: [
      { path: '/admin', component: EmptyPage },
      { path: '/admin/accounts', name: 'AdminAccounts', component: EmptyPage },
      { path: '/admin/group-rates', component: EmptyPage },
      ...['upstream', 'group-associations', 'connection-health', 'settings'].map(path => ({
        path: `/admin/${path}`, component: EmptyPage,
      })),
    ],
  })
  await router.push('/admin')
  await router.isReady()
  const wrapper = mount(AdminLayout, { global: { plugins: [router] } })
  wrappers.push(wrapper)
  await flushPromises()
  return { wrapper, router }
}

beforeEach(() => vi.clearAllMocks())
afterEach(() => {
  wrappers.splice(0).forEach(wrapper => wrapper.unmount())
  localStorage.clear()
})

describe('页头新版本提醒', () => {
  it('主站侧栏从当前页面直接空上下文打开检测，移动菜单随点击收起', async () => {
    vi.mocked(getSystemVersion).mockResolvedValue({ version: 'V3.1.16', newVersion: '' })
    const targets: unknown[] = []
    const capture = (event: Event) => targets.push((event as CustomEvent).detail)
    window.addEventListener('transithub:open-chanshui', capture)
    try {
      const { wrapper, router } = await mountLayout()
      await wrapper.get('[aria-controls="admin-mobile-sidebar"]').trigger('click')
      expect(wrapper.get('[aria-controls="admin-mobile-sidebar"]').attributes('aria-expanded')).toBe('true')
      await wrapper.get('[data-testid="chanshui-sidebar-entry"]').trigger('click')
      expect(targets).toEqual([{}])
      expect(router.currentRoute.value.path).toBe('/admin')
      expect(wrapper.get('[aria-controls="admin-mobile-sidebar"]').attributes('aria-expanded')).toBe('false')
      await router.push('/admin/accounts'); await flushPromises()
      expect(wrapper.find('[data-testid="chanshui-sidebar-entry"]').exists()).toBe(false)
    } finally { window.removeEventListener('transithub:open-chanshui', capture) }
  })
  it('有新版本时在原版本号旁显示具体版本号，手机上也显示', async () => {
    vi.mocked(getSystemVersion).mockResolvedValue({ version: 'V2.9.11', newVersion: 'V2.10.0' })
    const { wrapper, router } = await mountLayout()
    const header = wrapper.get('header')
    const notice = header.get('[data-testid="admin-new-version"]')
    expect(notice.text()).toBe('有新版本 V2.10.0')
    expect(notice.element.closest('a, button')).toBeNull()
    expect(notice.classes()).toEqual(expect.arrayContaining(['hidden', 'sm:inline']))
    // 窄屏放在页面标题下方，不和标题争宽度。
    const mobileNotice = header.get('[data-testid="admin-new-version-mobile"]')
    expect(mobileNotice.text()).toBe('有新版本 V2.10.0')
    expect(mobileNotice.classes()).toContain('sm:hidden')
    expect(mobileNotice.element.previousElementSibling).toBe(header.get('h1').element)
    expect(header.text().match(/v2\.9\.11/g)).toHaveLength(1)
    const links = header.findAll(`a[href="${githubRepoUrl}"]`)
    expect(links).toHaveLength(2)
    expect(links[0]?.text()).toBe('v2.9.11')
    for (const link of links) expect(link.attributes('target')).toBe('_blank')
    await notice.trigger('click')
    expect(router.currentRoute.value.path).toBe('/admin')
  })

  it('没有新版本时只显示当前版本号', async () => {
    vi.mocked(getSystemVersion).mockResolvedValue({ version: 'V2.9.11', newVersion: '' })
    const { wrapper } = await mountLayout()
    expect(wrapper.get('header').text()).toContain('v2.9.11')
    expect(wrapper.get('header').text()).not.toContain('有新版本')
    expect(wrapper.find('[data-testid^="admin-new-version"]').exists()).toBe(false)
  })

  it('版本请求失败时页面正常显示，不显示版本号或提醒', async () => {
    vi.mocked(getSystemVersion).mockRejectedValue(new Error('offline'))
    const { wrapper } = await mountLayout()
    expect(wrapper.get('header h1').text()).toBe('仪表盘')
    expect(wrapper.get('nav').text()).toContain('分组倍率')
    expect(wrapper.get('header').text()).not.toContain('有新版本')
    expect(wrapper.get('header').text()).not.toMatch(/v\d+\.\d+\.\d+/)
    expect(wrapper.find('[data-testid="admin-new-version"]').exists()).toBe(false)
    expect(wrapper.get('header').findAll(`a[href="${githubRepoUrl}"]`)).toHaveLength(1)
  })

  it('页面一直开着时每 10 分钟更新提示，读取失败保留上次结果，离开后停止', async () => {
    vi.useFakeTimers()
    try {
      const read = vi.mocked(getSystemVersion)
      read.mockResolvedValue({ version: 'V2.9.11', newVersion: '' })
      const { wrapper, router } = await mountLayout()
      const notice = () => wrapper.find('[data-testid="admin-new-version"]')
      await router.push('/admin/group-rates')
      await flushPromises()
      expect(read).toHaveBeenCalledTimes(1)
      expect(notice().exists()).toBe(false)

      read.mockResolvedValue({ version: 'V2.9.11', newVersion: 'V2.9.12' })
      await vi.advanceTimersByTimeAsync(10 * 60_000 - 1)
      expect(read).toHaveBeenCalledTimes(1)
      await vi.advanceTimersByTimeAsync(1)
      expect(read).toHaveBeenCalledTimes(2)
      expect(notice().text()).toBe('有新版本 V2.9.12')

      read.mockRejectedValue(new Error('offline'))
      await vi.advanceTimersByTimeAsync(10 * 60_000)
      expect(read).toHaveBeenCalledTimes(3)
      expect(notice().text()).toBe('有新版本 V2.9.12')

      read.mockResolvedValue({ version: 'V2.9.12', newVersion: '' })
      await vi.advanceTimersByTimeAsync(10 * 60_000)
      expect(notice().exists()).toBe(false)
      expect(wrapper.get('header').text()).toContain('v2.9.12')

      wrapper.unmount()
      wrappers.splice(wrappers.indexOf(wrapper), 1)
      await vi.advanceTimersByTimeAsync(60 * 60_000)
      expect(read).toHaveBeenCalledTimes(4)
    } finally {
      vi.useRealTimers()
    }
  })

  it('后台自动换了版本后，旧页面提醒刷新；点击后重新载入，后台恢复原版本则提醒消失', async () => {
    vi.useFakeTimers()
    const reload = vi.fn()
    vi.stubGlobal('location', { ...window.location, reload })
    try {
      const read = vi.mocked(getSystemVersion)
      read.mockResolvedValue({ version: 'V3.3.19', newVersion: 'V3.3.20' })
      const { wrapper } = await mountLayout()
      const updated = () => wrapper.findAll('[data-testid^="admin-updated-version"]')
      expect(updated()).toHaveLength(0)

      read.mockResolvedValue({ version: 'V3.3.20', newVersion: 'V3.3.21' })
      await vi.advanceTimersByTimeAsync(10 * 60_000)
      expect(updated().map(item => item.text())).toEqual(['已更新到 V3.3.20，点击刷新页面', '已更新到 V3.3.20，点击刷新页面'])
      expect(wrapper.find('[data-testid^="admin-new-version"]').exists()).toBe(false)
      expect(reload).not.toHaveBeenCalled()
      await updated()[1]!.trigger('click')
      expect(reload).toHaveBeenCalledOnce()

      read.mockResolvedValue({ version: 'V3.3.19', newVersion: 'V3.3.20' })
      await vi.advanceTimersByTimeAsync(10 * 60_000)
      expect(updated()).toHaveLength(0)
      expect(wrapper.get('[data-testid="admin-new-version"]').text()).toBe('有新版本 V3.3.20')
    } finally {
      vi.unstubAllGlobals()
      vi.useRealTimers()
    }
  })

  it('较早的读取很晚才返回时，不覆盖后一次读到的结果', async () => {
    vi.useFakeTimers()
    try {
      const read = vi.mocked(getSystemVersion)
      let resolveFirst!: (value: { version: string; newVersion: string }) => void
      read.mockReturnValueOnce(new Promise(resolve => { resolveFirst = resolve }))
      read.mockResolvedValue({ version: 'V2.9.12', newVersion: '' })
      const { wrapper } = await mountLayout()
      await vi.advanceTimersByTimeAsync(10 * 60_000)
      expect(wrapper.get('header').text()).toContain('v2.9.12')

      resolveFirst({ version: 'V2.9.11', newVersion: 'V2.9.12' })
      await flushPromises()
      expect(wrapper.get('header').text()).toContain('v2.9.12')
      expect(wrapper.find('[data-testid="admin-new-version"]').exists()).toBe(false)
    } finally {
      vi.useRealTimers()
    }
  })

  it('先发出的读取晚返回且后一次失败时，仍显示唯一成功的结果', async () => {
    vi.useFakeTimers()
    try {
      const read = vi.mocked(getSystemVersion)
      let resolveFirst!: (value: { version: string; newVersion: string }) => void
      read.mockReturnValueOnce(new Promise(resolve => { resolveFirst = resolve }))
      read.mockRejectedValue(new Error('offline'))
      const { wrapper } = await mountLayout()
      await vi.advanceTimersByTimeAsync(10 * 60_000)
      resolveFirst({ version: 'V2.9.11', newVersion: 'V2.9.12' })
      await flushPromises()
      expect(wrapper.get('[data-testid="admin-new-version"]').text()).toBe('有新版本 V2.9.12')
    } finally {
      vi.useRealTimers()
    }
  })

  it('自动更新遇到 401 不清除登录状态，打开页面时的读取仍按原方式处理', async () => {
    const actual = await vi.importActual<typeof import('@/modules/admin/api/system')>('@/modules/admin/api/system')
    vi.mocked(getSystemVersion).mockImplementation(actual.getSystemVersion)
    const ok = () => new Response(JSON.stringify({ version: 'V2.9.11', newVersion: '' }), { status: 200 })
    const unauthorized = () => new Response(JSON.stringify({ message: 'auth.errors.unauthorized' }), { status: 401 })
    const fetchMock = vi.fn(async () => ok())
    vi.stubGlobal('fetch', fetchMock)
    vi.useFakeTimers()
    try {
      storeAccessToken('fixture-session')
      const { wrapper } = await mountLayout()
      expect(wrapper.get('header').text()).toContain('v2.9.11')
      fetchMock.mockImplementation(async () => unauthorized())
      await vi.advanceTimersByTimeAsync(10 * 60_000)
      expect(fetchMock).toHaveBeenCalledTimes(2)
      expect(getAccessToken()).toBe('fixture-session')
      expect(wrapper.get('header').text()).toContain('v2.9.11')

      await expect(actual.getSystemVersion()).rejects.toThrow('auth.errors.unauthorized')
      expect(getAccessToken()).toBeFalsy()
    } finally {
      vi.useRealTimers()
      vi.unstubAllGlobals()
    }
  })
})
