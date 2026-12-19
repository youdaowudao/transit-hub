// @vitest-environment jsdom
import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import UpstreamView from '@/modules/admin/views/UpstreamView.vue'

vi.mock('vue-router', () => ({ useRouter: () => ({ push: vi.fn() }) }))
vi.mock('@/modules/admin/api/settings', () => ({ getStrategySettings: async () => ({ enableRefreshInterval: false, refreshInterval: 300 }) }))
vi.mock('@/modules/admin/api/connectionHealth', () => ({ getConnectionHealthAdminGroups: async () => [] }))
vi.mock('@/modules/admin/api/mySites', () => ({ listRealConnections: async () => [] }))

let wrapper: VueWrapper | undefined
let deleteStatus: number
const metric = { value: 1, display: '1.00' }
const site = { id: 'fixture-site', name: '验收-删除守卫', baseUrl: 'http://fixture.invalid', platform: 'sub2api', requestedPlatform: 'sub2api', account: 'fixture-account', rechargeRate: 1, enabled: true, remark: '', status: 'connected', errorKey: null, metrics: { balance: metric, todayConsume: metric, historyRecharge: metric, group: { id: '', name: '-', platform: null, multiplier: null, multiplierDisplay: '-' }, groups: [] }, settings: { balanceThreshold: null }, lastSyncedAt: null }
const openDelete = async (mode: 'card' | 'list') => {
 wrapper = mount(UpstreamView, { global: { stubs: { Teleport: true, Tooltip: { template: '<span><slot /></span>' }, SiteSettingsModal: true } } })
 await flushPromises()
 if (mode === 'list') await wrapper.get('button[aria-label="列表模式"]').trigger('click')
 const entry = wrapper.get(mode === 'card' ? 'div.group.bg-card' : 'tbody tr')
 await entry.findAll('button').at(-1)!.trigger('click')
 const confirm = wrapper.get('[role="alertdialog"]').findAll('button').find(button => button.text().includes('确认删除'))
 if (!confirm) throw new Error('delete confirmation entry missing')
 await confirm.trigger('click'); await flushPromises()
 return wrapper
}
beforeEach(() => {
 deleteStatus = 503
 vi.stubGlobal('fetch', vi.fn(async (url: string, options: RequestInit = {}) => {
  if (url.endsWith('/sync-stream')) return new Response('', { status: 200 })
  if (options.method === 'DELETE') return new Response(JSON.stringify(deleteStatus === 200 ? { success: true } : { message: 'admin.upstream.errors.request', failure: { step: '保存本站及本地关联删除', reason: '数据库连接中断', result: '数据库中的原站点及本地关联保留', next: '请恢复 Hub 存储连接后在本窗口重试。' }, success: false, remoteIssues: [{resource:'main_account',resourceId:'101',reason:'主站最后可用账号保护',result:'未删除',next:'请核对主站账号'}], deletedAccounts: 0, deletedKeys: 0 }), { status: deleteStatus })
  return new Response(JSON.stringify([site]), { status: 200 })
 }))
})
afterEach(() => { wrapper?.unmount(); wrapper = undefined; vi.unstubAllGlobals(); localStorage.clear(); document.body.innerHTML = '' })

describe('upstream site deletion results', () => {
 it.each(['card', 'list'] as const)('local missing-site removal in %s mode avoids upstream 404 guidance', async mode => {
  vi.stubGlobal('fetch', vi.fn(async (url: string, options: RequestInit = {}) => {
   if (url.endsWith('/sync-stream')) return new Response('', { status: 200 })
   if (options.method === 'DELETE') return new Response(JSON.stringify({ message: 'admin.upstream.errors.notFound' }), { status: 404 })
   return new Response(JSON.stringify([site]), { status: 200 })
  }))
  const view = await openDelete(mode)
  const dialog = view.get('[role="alertdialog"]')
  expect(dialog.text()).toContain('站点不存在')
  expect(dialog.text()).toContain('请刷新站点列表')
  expect(dialog.text()).not.toContain('本地删除未完成或结果尚未确认')
  expect(dialog.text()).not.toContain('上游接口不存在')
  expect(dialog.text()).not.toContain('检查站点地址和平台类型')
  expect(view.get(mode === 'card' ? 'div.group.bg-card' : 'tbody tr').text()).toContain('验收-删除守卫')
 })
 it.each(['card', 'list'] as const)('keeps the %s confirmation after local failure and reports remote results', async mode => {
  const view = await openDelete(mode)
  const dialog = view.get('[role="alertdialog"]')
  expect(dialog.text()).toContain('数据库连接中断')
  expect(dialog.text()).toContain('原站点及本地关联保留')
  expect(dialog.text()).toContain('101')
  expect(dialog.text()).toContain('主站最后可用账号保护')
  expect(dialog.text()).not.toContain('请先在“分组倍率”解除对接')
  expect(view.get(mode === 'card' ? 'div.group.bg-card' : 'tbody tr').text()).toContain('验收-删除守卫')
  deleteStatus = 200
  await dialog.findAll('button').find(button => button.text().includes('确认删除'))!.trigger('click')
  await flushPromises()
  expect(view.find('[role="alertdialog"]').exists()).toBe(false)
  expect(view.text()).toContain('已删除「验收-删除守卫」')
 })
 it.each(['card', 'list'] as const)('preserves unreferenced successful removal in %s mode', async mode => {
  deleteStatus = 200
  const view = await openDelete(mode)
  expect(view.find('[role="alertdialog"]').exists()).toBe(false)
  expect(view.findAll(mode === 'card' ? 'div.group.bg-card' : 'tbody tr').some(entry => entry.text().includes('验收-删除守卫'))).toBe(false)
  expect(view.text()).toContain('已删除「验收-删除守卫」')
 })
})
