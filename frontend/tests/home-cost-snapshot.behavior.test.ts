// @vitest-environment jsdom
import { flushPromises, mount } from '@vue/test-utils'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import UpstreamKeyUsageTodayModal from '@/modules/admin/components/dashboard/UpstreamKeyUsageTodayModal.vue'

const harness = vi.hoisted(() => ({ read: vi.fn() }))
vi.mock('@/modules/admin/api/dashboardAdmin', () => ({ getUpstreamKeyUsageToday: harness.read }))
beforeEach(() => {
  harness.read.mockReset()
  vi.useFakeTimers({ toFake: ['Date'] })
  vi.setSystemTime(new Date('2026-10-05T04:00:00Z'))
})
afterEach(() => vi.useRealTimers())

const savedKey = { siteId: 'retained', siteName: '验收-保留', platform: 'newapi', keyId: '1', keyIds: ['1', '2'], merged: true, keyName: 'shared', groupName: 'vip', todayAmount: 9, rawAmount: 9, rechargeRate: 1 }
const mountModal = () => mount(UpstreamKeyUsageTodayModal, { props: { open: false }, global: { stubs: { Teleport: true } } })

describe('D2 saved cost snapshot presentation', () => {
  it('does not display a confirmed zero when every site snapshot is missing', async () => {
    harness.read.mockResolvedValue({ date: '2026-10-05', total: 0, keys: [], failedSites: 1, totalSites: 1, sites: [{ siteId: 'missing', siteName: '验收-全缺失', status: 'missing', collectedAt: null }] })
    const wrapper = mountModal()
    try {
      await wrapper.setProps({ open: true })
      await flushPromises()
      expect(wrapper.text()).toContain('合计 —')
      expect(wrapper.text()).not.toContain('合计 0.00')
      expect(wrapper.text()).not.toContain('暂无今日消费的 key。')
      expect(wrapper.text()).toContain('验收-全缺失')
    } finally { wrapper.unmount() }
  })
  it('shows all site states and collection times while excluding missing costs', async () => {
    harness.read.mockResolvedValue({ date: '2026-10-05', total: 9, failedSites: 1, totalSites: 3, autoRefreshEnabled: false,
      sites: [
        { siteId: 'ok', siteName: '验收-正常', status: 'ok', collectedAt: '2026-10-05T03:04:00Z' },
        { siteId: 'retained', siteName: '验收-保留', status: 'retained', collectedAt: '2026-10-05T02:04:00Z', coverageEnd: '2026-10-05T02:02:00Z', errorKey: 'admin.upstream.errors.network' },
        { siteId: 'missing', siteName: '验收-缺失', status: 'missing', collectedAt: null, errorKey: 'admin.upstream.errors.request' },
      ], keys: [savedKey] })
    const wrapper = mountModal()
    try {
      await wrapper.setProps({ open: true })
      await flushPromises()
      const text = wrapper.text()
      for (const value of ['验收-正常', '验收-保留', '验收-缺失', '读取完整', '保留', '不可用', '11:04', '10:04', '当前未开启自动刷新，数据来自最近一次手动刷新', '同名 Token 无法拆分', '以下站点没有读到今日逐 Key 用量，合计不含这些站点']) expect(text).toContain(value)
      const siteRows = wrapper.findAll('table').at(-1)!.findAll('tbody tr')
      expect(siteRows[0].text()).not.toContain('费用截至')
      expect(siteRows[1].text()).toContain('验收-保留这次未能读取逐 Key 费用。网络或 CORS 请求失败，请检查站点地址与跨域配置。暂用今天 2026/10/05 10:04 的金额。')
      expect(siteRows[1].text()).toContain('费用截至 2026/10/05 10:02')
      expect(siteRows[2].text()).toContain('今天暂无可用金额。')
      expect(siteRows[2].text()).not.toContain('费用截至')
      expect(text).toContain('可稍后到上游管理同步本站，不会修改主站。')
      expect(text).not.toContain('当前合计仅包含成功站点')
      expect(harness.read).toHaveBeenCalledTimes(1)
    } finally { wrapper.unmount() }
  })

  it.each([true, undefined])('shows a pending reason for retained and missing sites with auto refresh %s', async autoRefreshEnabled => {
    const errorKey = '上游还在统计今天各 Key 的费用'
    harness.read.mockResolvedValue({ date: '2026-10-05', total: 9, failedSites: 1, totalSites: 2, autoRefreshEnabled,
      sites: [
        { siteId: 'retained', siteName: '验收-保留', status: 'retained', collectedAt: '2026-10-05T02:04:00Z', coverageEnd: '2026-10-05T02:02:00Z', errorKey },
        { siteId: 'missing', siteName: '验收-缺失', status: 'missing', collectedAt: null, errorKey },
      ], keys: [savedKey] })
    const wrapper = mountModal()
    try {
      await wrapper.setProps({ open: true })
      await flushPromises()
      const siteRows = wrapper.findAll('table').at(-1)!.findAll('tbody tr')
      expect(siteRows[0].text()).toContain('验收-保留的上游还在统计今天各 Key 的费用。暂用今天 2026/10/05 10:04 核对过的金额。')
      expect(siteRows[0].text()).toContain('费用截至 2026/10/05 10:02')
      expect(siteRows[1].text()).toContain('验收-缺失的上游还在统计今天各 Key 的费用。今天暂无已核对的逐 Key 金额。')
      expect(siteRows[1].text()).not.toContain('费用截至')
      expect(wrapper.text()).toContain('合计 9.00')
      const autoHelp = '本站下次同步时会重新读取。'
      const manualHelp = '可稍后到上游管理同步本站，不会修改主站。'
      expect(wrapper.text()).toContain(autoRefreshEnabled ? autoHelp : manualHelp)
      expect(wrapper.text()).not.toContain(autoRefreshEnabled ? manualHelp : autoHelp)
    } finally { wrapper.unmount() }
  })

  it('expires saved amounts at Singapore midnight and only reads saved costs on retry', async () => {
    vi.useRealTimers()
    vi.useFakeTimers({ toFake: ['Date', 'setTimeout', 'clearTimeout'] })
    vi.setSystemTime(new Date('2026-10-05T15:59:59Z'))
    harness.read.mockResolvedValueOnce({ date: '2026-10-05', total: 9, failedSites: 0, totalSites: 1,
      sites: [{ siteId: 'retained', siteName: '验收-保留', status: 'ok', collectedAt: '2026-10-05T02:04:00Z', coverageEnd: '2026-10-05T02:02:00Z' }], keys: [savedKey] })
      .mockResolvedValueOnce({ date: '2026-10-06', total: 0, failedSites: 1, totalSites: 1,
        sites: [{ siteId: 'retained', siteName: '验收-保留', status: 'missing', collectedAt: null }], keys: [] })
    const wrapper = mountModal()
    try {
      await wrapper.setProps({ open: true })
      await flushPromises()
      expect(wrapper.text()).toContain('费用截至 2026/10/05 10:02')
      await vi.advanceTimersByTimeAsync(1000)
      expect(wrapper.text()).not.toContain('9.00')
      expect(wrapper.text()).not.toContain('费用截至')
      expect(wrapper.text()).toContain('新加坡日期已变更')
      expect(harness.read).toHaveBeenCalledTimes(1)
      await wrapper.findAll('button').find(button => button.text() === '重试')!.trigger('click')
      await flushPromises()
      expect(harness.read).toHaveBeenCalledTimes(2)
      expect(wrapper.text()).toContain('今天暂无可用金额')
      expect(wrapper.text()).not.toContain('费用截至')
      await wrapper.setProps({ open: false })
      expect(vi.getTimerCount()).toBe(0)
    } finally { wrapper.unmount() }
  })

  it('shows a failed saved read with a concrete cause and explains retry', async () => {
    harness.read.mockRejectedValue(new Error('admin.dashboard.adminAuth.errors.network'))
    const wrapper = mountModal()
    try {
      await wrapper.setProps({ open: true })
      await flushPromises()
      expect(wrapper.text()).toContain('未能连接调度站读取已保存的费用')
      expect(wrapper.text()).toContain('“重试”只重新查看已保存的费用。')
      await wrapper.findAll('button').find(button => button.text() === '重试')!.trigger('click')
      await flushPromises()
      expect(harness.read).toHaveBeenCalledTimes(2)
    } finally { wrapper.unmount() }
  })

  it('discards a previous-day response that finishes after Singapore midnight', async () => {
    vi.setSystemTime(new Date('2026-10-05T15:59:59Z'))
    let finishRead!: () => void
    harness.read.mockImplementationOnce(() => new Promise(resolve => {
      finishRead = () => resolve({ date: '2026-10-05', total: 9, keys: [savedKey] })
    }))
    const wrapper = mountModal()
    try {
      await wrapper.setProps({ open: true })
      vi.setSystemTime(new Date('2026-10-05T16:00:00Z'))
      finishRead()
      await flushPromises()
      expect(wrapper.text()).toContain('新加坡日期已变更')
      expect(wrapper.text()).not.toContain('9.00')
      expect(wrapper.text()).not.toContain(savedKey.keyName)
      expect(harness.read).toHaveBeenCalledTimes(1)
    } finally { wrapper.unmount() }
  })
})
