// @vitest-environment jsdom
import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { defineComponent } from 'vue'
import { useUpstreamSites } from '@/modules/admin/composables/useUpstreamSites'
import UpstreamView from '@/modules/admin/views/UpstreamView.vue'
import type { UpstreamSiteForm } from '@/modules/admin/types/upstream'

vi.mock('vue-router', () => ({ useRouter: () => ({ push: vi.fn() }) }))
vi.mock('@/modules/admin/api/settings', () => ({ getStrategySettings: async () => ({ enableRefreshInterval: false, refreshInterval: 60 }) }))
vi.mock('@/modules/admin/api/connectionHealth', () => ({ getConnectionHealthAdminGroups: async () => [] }))
vi.mock('@/modules/admin/api/mySites', () => ({ listRealConnections: async () => [] }))
const harness = vi.hoisted(() => ({ list: vi.fn(), sync: vi.fn(), stream: vi.fn(), all: vi.fn(), update: vi.fn() }))
vi.mock('@/modules/admin/api/upstream', () => ({ listUpstreamSites: harness.list, streamSyncAllUpstreamSites: harness.stream, syncAllUpstreamSites: harness.all, syncUpstreamSite: harness.sync, createUpstreamSite: vi.fn(), updateUpstreamSite: harness.update, updateUpstreamSiteEnabled: vi.fn(), updateSiteSettings: vi.fn(), removeUpstreamSite: vi.fn() }))

let wrapper: VueWrapper | undefined
const metric = { value: 3, display: '3.00' }
const groupFixture = (cost: number | null, complete: boolean, unassigned: number | null) => ({ id: '1', name: '原消费分组', platform: 'openai', multiplier: 1, multiplierDisplay: '1', todayCost: cost, costMode: cost === null ? 'unknown' : 'live', costSource: 'group_summary', costObservedAt: cost === null ? null : '2031-02-03T04:00:00Z', costReason: cost === null ? '读取分组费用时未收到完整数据；暂无可用费用，可同步这个站点重试' : '', costComplete: complete, siteReportedCost: cost === null ? null : 3, groupAttributedCost: cost, unattributedCost: unassigned })
const siteFixture = (group = groupFixture(null, false, null), detail = '') => ({ id: 'site', name: '验收-新加坡费用', baseUrl: 'http://fixture.invalid', platform: 'sub2api', requestedPlatform: 'sub2api', account: '原账号', rechargeRate: 1, enabled: true, remark: '', status: 'connected', errorKey: null, settings: { balanceThreshold: null }, lastSyncedAt: Date.parse('2031-02-03T04:00:00Z'), metrics: { balance: metric, todayConsume: metric, historyRecharge: metric, group, groups: [group], todayConsumeDate: '2031-02-03', todayConsumeAt: '2031-02-03T03:00:00Z', todayConsumeTimezone: 'Asia/Singapore', todayConsumeStatus: detail ? 'unreadable' : 'ok', todayConsumeErrorKey: detail ? 'admin.upstream.errors.invalidResponse' : '', todayConsumeErrorDetail: detail } })


beforeEach(() => { vi.useFakeTimers(); vi.setSystemTime(new Date('2031-02-03T04:05:06Z')); localStorage.clear(); harness.stream.mockReset().mockResolvedValue(undefined); harness.sync.mockReset() })
afterEach(() => { wrapper?.unmount(); wrapper = undefined; vi.clearAllTimers(); vi.useRealTimers(); localStorage.clear(); document.body.innerHTML = '' })
const mountSites = async () => {
 wrapper = mount(UpstreamView, { global: { stubs: { Teleport: true, Tooltip: { props: ['text'], template: '<span :data-tooltip="text"><slot /></span>' }, SiteSettingsModal: true } } })
 await flushPromises()
 return wrapper
}
const netSite = (value: number | null, checkedAt: number) => {
 const site = { ...siteFixture(), platform: 'newapi', baseUrl: 'https://suanliai.top' }
 Object.assign(site.metrics, { todayNetConsume: { date: '2031-02-03', checkedAt, value } })
 return site
}
const siteUpdateForm = (site: ReturnType<typeof netSite>, accessToken = ''): UpstreamSiteForm => ({
 name: site.name, siteUrl: site.baseUrl, platform: 'newapi', authMode: 'user_key',
 account: site.account, password: '', accessToken, refreshToken: '', tokenType: '', userId: '',
 rechargeRate: site.rechargeRate, remark: site.remark,
})
describe('Singapore site proofs and transient save outcomes', () => {
 it('shows converted amounts and the two-decimal net USD value for a video site in both layouts', async () => {
  const site = netSite(1.039702, Date.now())
  site.baseUrl = 'https://fit.fixture.invalid'
  Object.assign(site.settings, { videoSite: true })
  Object.assign(site.metrics, {
   balance: { value: 5.593874, display: '5.5939' }, totalConsume: { value: 1.255442, display: '1.2554' },
   historyRecharge: { value: 6.849316, display: '6.8493' },
   displayCurrency: { mode: 'CNY', rate: 7.3, attemptedAt: Date.now(), verifiedAt: Date.now() },
  })
  harness.list.mockResolvedValue([site])
  const w = await mountSites()
  for (const selector of ['div.group.bg-card', 'tbody tr']) {
   if (selector === 'tbody tr') {
    await w.get('button[aria-label="列表模式"]').trigger('click')
    await flushPromises()
   }
   const row = w.get(selector)
   const cells = selector === 'tbody tr' ? row.findAll('td').slice(3, 6) : row.findAll('.grid-cols-3 > div')
   expect(cells.map(cell => cell.findAll('span').slice(-2).map(span => span.text()))).toEqual([
    ['40.84', '5.5939 USD'], ['7.59', '1.04 USD'], ['50.00', '6.8493 USD'],
   ])
   expect(row.text()).not.toMatch(/¥|核算|1\.0397 USD/)
  }
 })
 it('offers the video switch inside the NewAPI form and leaves other platforms unchanged', async () => {
  harness.list.mockResolvedValue([])
  const w = await mountSites()
  await w.findAll('button').find(b => b.text().includes('新增站点'))!.trigger('click')
  const selector = '[role="switch"][aria-label="视频站"]'
  expect(w.find(selector).exists()).toBe(false)
  await w.get('#upstream-site-platform').setValue('newapi')
  expect(w.get(selector).attributes('aria-checked')).toBe('false')
  await w.get(selector).trigger('click')
  expect(w.get(selector).attributes('aria-checked')).toBe('true')
  await w.get('#upstream-site-platform').setValue('sub2api')
  expect(w.find(selector).exists()).toBe(false)
 })
 it('expires the net value and its sort position at midnight without fetching', async () => {
  vi.setSystemTime(new Date('2031-02-03T15:59:58Z'))
  const net = netSite(9.99, Date.now())
  harness.list.mockResolvedValue([net, { ...siteFixture(), id: 'regular', name: '普通站点' }])
  const w = await mountSites()
  expect(w.get('div.group.bg-card').text()).toContain('9.99')
  await w.get('button[aria-label="列表模式"]').trigger('click')
  expect(w.get('tbody tr').text()).toContain(net.name)
  const reads = harness.list.mock.calls.length
  await vi.advanceTimersByTimeAsync(2000)
  expect(w.get('tbody tr').text()).toContain('普通站点')
  expect(w.text()).not.toContain('9.99')
  await w.get('button[aria-label="卡片模式"]').trigger('click')
  expect(w.text()).not.toContain('9.99')
  expect(harness.list.mock.calls.length).toBe(reads)
 })
 it.each([true, false])('keeps the newer net when the edit finishes first = %s', async (editFirst) => {
  const before = netSite(3.96, Date.now() - 10000)
  const edited = { ...before, name: '已修改站点' }
  const newer = netSite(0, Date.now())
  harness.list.mockResolvedValue([before])
  let finishEdit!: () => void
  let finishStream!: () => void
  harness.update.mockImplementationOnce(() => new Promise(resolve => { finishEdit = () => resolve(edited) }))
  harness.stream.mockImplementationOnce((emit) => new Promise<void>(resolve => {
   finishStream = () => {
    emit({ event: 'done', siteId: before.id, site: newer })
    emit({ event: 'complete' })
    resolve()
   }
  }))
  let model!: ReturnType<typeof useUpstreamSites>
  wrapper = mount(defineComponent({ setup() { model = useUpstreamSites(); return () => null } }))
  await flushPromises()
  const sync = model.streamRefreshSites()
  const edit = model.updateSite(before.id, siteUpdateForm(edited))
  if (editFirst) {
   finishEdit()
   expect(await edit).toBe(true)
   finishStream()
   await sync
  } else {
   finishStream()
   await sync
   finishEdit()
   expect(await edit).toBe(true)
  }
  expect(model.sites.value[0]?.name).toBe('已修改站点')
  expect(model.sites.value[0]?.metrics.todayConsume.value).toBe(0)
 })
 it.each([true, false])('prefers the confirmed amount at the same sync time, failure first = %s', async (failureFirst) => {
  const confirmed = netSite(0, Date.now())
  const failure = netSite(null, Date.now())
  const first = failureFirst ? failure : confirmed
  const second = failureFirst ? confirmed : failure
  harness.list.mockResolvedValue([first])
  harness.update.mockResolvedValueOnce(first)
  let finishStream!: () => void
  harness.stream.mockImplementationOnce((emit) => new Promise<void>(resolve => {
   finishStream = () => {
    emit({ event: 'done', siteId: first.id, site: second })
    emit({ event: 'complete' })
    resolve()
   }
  }))
  let model!: ReturnType<typeof useUpstreamSites>
  wrapper = mount(defineComponent({ setup() { model = useUpstreamSites(); return () => null } }))
  await flushPromises()
  const sync = model.streamRefreshSites()
  expect(await model.updateSite(first.id, siteUpdateForm(first))).toBe(true)
  finishStream()
  await sync
  expect(model.sites.value[0]?.metrics.todayConsume.value).toBe(0)
  harness.list.mockResolvedValue([failure])
  await model.loadSites()
  expect(model.sites.value[0]?.metrics.todayConsume.value).toBe(0)
 })
 it.each([
  { mode: 'stream', keepAmount: true },
  { mode: 'stream', keepAmount: false },
  { mode: 'batch', keepAmount: true },
 ])('does not bring back a refusal from a superseded $mode sync, keep prior amount = $keepAmount', async ({ mode, keepAmount }) => {
  const refusal = '读取本站扣退款失败：上游未接受当前登录资料。请同步这个站点重试。'
  const waiting = '尚未取得今日扣退款，请同步这个站点确认净成本。'
  const failed = netSite(null, Date.now())
  Object.assign(failed.metrics, { todayNetConsume: { date: '2031-02-03', checkedAt: Date.now(), value: null, error: refusal } })
  const saved = keepAmount ? netSite(0, Date.now() - 10000) : netSite(null, 0)
  if (!keepAmount) Object.assign(saved.metrics, { todayNetConsume: { date: '2031-02-03', value: null, error: waiting } })
  harness.list.mockResolvedValue([keepAmount ? saved : failed])
  harness.update.mockResolvedValueOnce(saved)
  let finishSync!: () => void
  if (mode === 'stream') harness.stream.mockImplementationOnce((emit) => new Promise<void>(resolve => {
   finishSync = () => {
    emit({ event: 'done', siteId: saved.id, site: failed })
    emit({ event: 'complete' })
    resolve()
   }
  }))
  else harness.all.mockImplementationOnce(() => new Promise(resolve => { finishSync = () => resolve([failed]) }))
  let model!: ReturnType<typeof useUpstreamSites>
  wrapper = mount(defineComponent({ setup() { model = useUpstreamSites(); return () => null } }))
  await flushPromises()
  const sync = mode === 'stream' ? model.streamRefreshSites() : model.refreshSites()
  expect(await model.updateSite(saved.id, siteUpdateForm(saved, 'fixture-new'))).toBe(true)
  expect(model.sites.value[0]?.metrics.todayConsumeErrorDetail).not.toBe(refusal)
  finishSync()
  await sync
  expect(model.sites.value[0]?.metrics.todayConsume.value).toBe(keepAmount ? 0 : null)
  expect(model.sites.value[0]?.metrics.todayConsumeErrorDetail).toBe(keepAmount ? undefined : waiting)
 })
 it.each(['key save', 'list reload'])('shows the confirmed amount from a %s after a local cache write error', async (entry) => {
  const detail = '保存本站净成本失败：缓存暂时不可用。'
  const confirmed = netSite(0, Date.now() - 10000)
  const failed = netSite(null, Date.now())
  Object.assign(failed.metrics, { todayNetConsume: { date: '2031-02-03', checkedAt: Date.now(), value: null, error: detail } })
  harness.list.mockResolvedValue([confirmed])
  harness.sync.mockResolvedValueOnce(failed)
  let model!: ReturnType<typeof useUpstreamSites>
  wrapper = mount(defineComponent({ setup() { model = useUpstreamSites(); return () => null } }))
  await flushPromises()
  await model.syncSite(confirmed.id)
  expect(model.sites.value[0]?.metrics.todayConsume.value).toBeNull()
  expect(model.sites.value[0]?.metrics.todayConsumeErrorDetail).toBe(detail)
  if (entry === 'key save') {
   harness.update.mockResolvedValueOnce(confirmed)
   expect(await model.updateSite(confirmed.id, siteUpdateForm(confirmed, 'fixture-new'))).toBe(true)
  } else await model.loadSites()
  expect(model.sites.value[0]?.metrics.todayConsume.value).toBe(0)
  expect(model.sites.value[0]?.metrics.todayConsumeErrorDetail).toBeUndefined()
 })
 it('displays zero after a full suanliai refund in both site layouts', async () => {
  const site = siteFixture()
  Object.assign(site.metrics, {
   todayConsume: { value: 3.96, display: '3.96' },
   todayNetConsume: { date: '2031-02-03', value: 0 },
  })
  harness.list.mockResolvedValue([site])
  const w = await mountSites()
  const card = w.get('div.group.bg-card')
  expect(card.text()).toContain('0.00')
  expect(card.text()).not.toContain('3.96')
  await w.get('button[aria-label="列表模式"]').trigger('click')
  await flushPromises()
  expect(w.get('tbody tr').text()).toContain('0.00')
  expect(w.get('tbody tr').text()).not.toContain('3.96')
 })
 it('does not show gross cost as net when the refund read fails', async () => {
  const site = siteFixture()
  const detail = '读取本站扣退款失败：分页不完整。今日净成本暂无法确认，请同步这个站点重试。'
  Object.assign(site.metrics, {
   todayConsume: { value: 3.96, display: '3.96' },
   todayNetConsume: { date: '2031-02-03', error: detail },
  })
  harness.list.mockResolvedValue([site])
  const w = await mountSites()
  expect(w.get('div.group.bg-card').text()).toContain(detail)
  expect(w.get('div.group.bg-card').text()).not.toContain('3.96')
 })
 it('masks an old backend amount without timezone proof and retains its concrete prior refusal guidance', async () => {
  const site = siteFixture()
  Object.assign(site.metrics, { todayConsume: { value: 9, display: '9.00' }, todayConsumeTimezone: undefined, todayConsumeErrorKey: 'admin.upstream.errors.announcementAckRequired' })
  harness.list.mockResolvedValue([site])
  const w = await mountSites()
  const card = w.get('div.group.bg-card')
  expect(card.text()).toContain('旧费用尚未按新加坡日期重新读取，请同步这个站点；此操作不会修改主站。')
  expect(card.text()).toContain('上游要求先在网页上确认新公告')
  expect(card.text()).not.toContain('9.00')
  await w.get('button[aria-label="列表模式"]').trigger('click'); await flushPromises()
  expect(w.get('tbody tr').text()).not.toContain('9.00')
 })
 it('preserves the task save detail on a single-site failure while keeping the last certified amount', async () => {
  const detail = '本站资料已保存，当前运行数据未更新；刷新网页无法恢复，请联系维护人员检查存储连接后恢复服务，不会修改主站。'
  const error = Object.assign(new Error('admin.upstream.errors.request'), { failure: { stage: 'save', errorDetail: detail } })
  harness.list.mockResolvedValue([siteFixture()]); harness.sync.mockRejectedValue(error)
  const w = await mountSites()
  const card = w.get('div.group.bg-card')
  const sync = card.findAll('button').find(button => button.find('svg.lucide-refresh-cw').exists())
  expect(sync).toBeDefined(); await sync!.trigger('click'); await flushPromises()
  expect(card.text()).toContain(detail)
  expect(card.text()).toContain('3.00')
  await w.get('button[aria-label="列表模式"]').trigger('click'); await flushPromises()
  expect(w.get('tbody tr').text()).toContain(detail)
 })
 it('keeps an SSE save failure separate from the newer successful fee response', async () => {
  const detail = '数据库保存结果尚未确认，本轮没有更新费用；请维护人员核查实际结果后重试，不会修改主站。'
  harness.list.mockResolvedValue([siteFixture()])
  const w = await mountSites()
  harness.stream.mockImplementation(async (emit: (event: any) => void) => { emit({ event: 'error', siteId: 'site', errorKey: 'admin.upstream.errors.request', errorDetail: detail, site: siteFixture() }); emit({ event: 'complete' }) })
  const refresh = w.findAll('button').find(button => button.text().includes('刷新数据'))
  expect(refresh).toBeDefined(); await refresh!.trigger('click'); await flushPromises()
  expect(w.get('div.group.bg-card').text()).toContain(detail)
  expect(w.get('div.group.bg-card').text()).toContain('3.00')
 })
})
