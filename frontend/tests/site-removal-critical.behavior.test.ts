// @vitest-environment jsdom
import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { afterEach, describe, expect, it, vi } from 'vitest'
import UpstreamView from '@/modules/admin/views/UpstreamView.vue'

vi.mock('vue-router', () => ({ useRouter: () => ({ push: vi.fn() }) }))
vi.mock('@/modules/admin/api/settings', () => ({ getStrategySettings: async () => ({ enableRefreshInterval: false, refreshInterval: 300 }) }))
vi.mock('@/modules/admin/api/connectionHealth', () => ({ getConnectionHealthAdminGroups: async () => [] }))
vi.mock('@/modules/admin/api/mySites', () => ({ listRealConnections: async () => [] }))

const metric = { value: 1, display: '1.00' }
const site = {
  id: 'fixture-site', name: '验收上游账号', baseUrl: 'https://fixture.invalid', platform: 'sub2api', requestedPlatform: 'sub2api', account: 'fixture-account', rechargeRate: 1, enabled: true, remark: '', status: 'connected', errorKey: null,
  metrics: { balance: metric, todayConsume: metric, historyRecharge: metric, group: { id: '', name: '-', platform: null, multiplier: null, multiplierDisplay: '-' }, groups: [] }, settings: { balanceThreshold: null }, lastSyncedAt: null,
}
let wrapper: VueWrapper | undefined

afterEach(() => {
  wrapper?.unmount()
  wrapper = undefined
  vi.unstubAllGlobals()
  localStorage.clear()
  document.body.innerHTML = ''
})

describe('one confirmation deletes the site and reports retained remote resources', () => {
  it.each(['card', 'list'] as const)('automatically cleans local data and explains a remote protection result in %s mode', async (mode) => {
    let resolveDelete!: (response: Response) => void
    const pendingDelete = new Promise<Response>(resolve => { resolveDelete = resolve })
    let deleted = false
    const fetchMock = vi.fn(async (url: string, options: RequestInit = {}) => {
      if (url.endsWith('/sync-stream')) return new Response('', { status: 200 })
      if (options.method === 'DELETE') return pendingDelete
      return new Response(JSON.stringify(deleted ? [] : [site]), { status: 200 })
    })
    vi.stubGlobal('fetch', fetchMock)
    wrapper = mount(UpstreamView, { global: { stubs: { Teleport: true, Tooltip: { template: '<span><slot /></span>' }, SiteSettingsModal: true } } })
    await flushPromises()
    if (mode === 'list') await wrapper.get('button[aria-label="列表模式"]').trigger('click')
    const entrySelector = mode === 'card' ? 'div.group.bg-card' : 'tbody tr'
    const clickDelete = async () => wrapper!.get(entrySelector).findAll('button').at(-1)!.trigger('click')
    await clickDelete()
    let dialog = wrapper.get('[role="alertdialog"]')
    expect(dialog.text()).toContain('调价')
    expect(dialog.find('input').exists()).toBe(false)
    await dialog.findAll('button').find(button => button.text().trim() === '取消')!.trigger('click')
    expect(fetchMock.mock.calls.filter(([, options]) => options?.method === 'DELETE')).toHaveLength(0)
    await clickDelete()
    dialog = wrapper.get('[role="alertdialog"]')
    const confirm = dialog.findAll('button').find(button => button.text().includes('确认删除'))!
    await confirm.trigger('click')
    await flushPromises()
    expect(confirm.attributes('disabled')).toBeDefined()
    await confirm.trigger('click')
    expect(fetchMock.mock.calls.filter(([, options]) => options?.method === 'DELETE')).toHaveLength(1)
    deleted = true
    resolveDelete(new Response(JSON.stringify({ success: true, remoteIssues: [{ resource: 'main_account', resourceId: '101', reason: '主站安全保护阻止了删除', result: '未删除', next: '请核对主站账号' }] }), { status: 200 }))
    await flushPromises()
    expect(wrapper.findAll(entrySelector).some(entry => entry.text().includes(site.name))).toBe(false)
    expect(wrapper.text()).toContain('本地')
    expect(wrapper.text()).toContain('已删除')
    expect(wrapper.text()).toContain('主站安全保护阻止了删除')
    expect(wrapper.text()).toContain('101')
    expect(wrapper.text()).not.toContain('请先在“分组倍率”解除对接')
  })
})
