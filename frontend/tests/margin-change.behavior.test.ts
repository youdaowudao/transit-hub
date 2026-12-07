// @vitest-environment jsdom

import { readFileSync } from 'node:fs'
import { join } from 'node:path'
import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import MarginChange from '@/modules/admin/components/dashboard/MarginChange.vue'
import { MARGIN_GENERIC_REASON } from '@/modules/admin/api/marginChange'
import { ReadFailure } from '@/modules/admin/api/timedRead'
import { authUnauthorizedErrorKey } from '@/modules/auth/api/auth'
import { marginPeriod, marginResponse, marginScope } from './fixtures/marginChange'

const harness = vi.hoisted(() => ({
  getMarginChange: vi.fn(),
  account: undefined as undefined | { value: { id: string; displayName: string; createdAt: string } | null },
  switching: undefined as undefined | { value: boolean },
}))

vi.mock('@/modules/admin/api/marginChange', async (importOriginal) => ({
  ...(await importOriginal<typeof import('@/modules/admin/api/marginChange')>()),
  getMarginChange: harness.getMarginChange,
}))
vi.mock('@/modules/admin/composables/useAdminAccounts', async () => {
  const { ref } = await import('vue')
  harness.account = ref({ id: 'workspace-a', displayName: '工作区 A', createdAt: '2026-01-01T00:00:00Z' })
  harness.switching = ref(false)
  return { useAdminAccounts: () => ({ currentAccount: harness.account, isSwitching: harness.switching }) }
})

interface Deferred<T> { promise: Promise<T>; resolve: (value: T) => void; reject: (error: unknown) => void }
const deferred = <T,>(): Deferred<T> => {
  let resolve!: (value: T) => void
  let reject!: (error: unknown) => void
  const promise = new Promise<T>((res, rej) => { resolve = res; reject = rej })
  return { promise, resolve, reject }
}

const mounted: VueWrapper[] = []
const mountMargin = async () => {
  const wrapper = mount(MarginChange)
  mounted.push(wrapper)
  await flushPromises()
  return wrapper
}
const expand = async (wrapper: VueWrapper) => {
  await wrapper.get('[data-testid="margin-toggle"]').trigger('click')
  await flushPromises()
}
const row = (wrapper: VueWrapper, name: string) => wrapper.get(`[data-row="${name}"]`).findAll('td').map(cell => cell.text())

beforeEach(() => {
  harness.getMarginChange.mockReset().mockResolvedValue(marginResponse())
  harness.account!.value = { id: 'workspace-a', displayName: '工作区 A', createdAt: '2026-01-01T00:00:00Z' }
  harness.switching!.value = false
})
afterEach(() => {
  for (const wrapper of mounted.splice(0)) wrapper.unmount()
})

describe('margin change block', () => {
  it('is collapsed by default and reads nothing until expanded (T19)', async () => {
    const wrapper = await mountMargin()
    expect(wrapper.text()).toContain('利润率为什么变了')
    expect(wrapper.text()).toContain('只读取本站记录和主站用量，不会修改主站或上游。')
    expect(wrapper.get('[data-testid="margin-toggle"]').text()).toBe('展开并读取')
    expect(harness.getMarginChange).not.toHaveBeenCalled()
    expect(wrapper.find('#margin-change-content').exists()).toBe(false)
  })

  it('expands, reads once with the default mode and the workspace scope, and collapses without reading', async () => {
    const wrapper = await mountMargin()
    await expand(wrapper)
    expect(harness.getMarginChange).toHaveBeenCalledExactlyOnceWith('today_vs_7d', marginScope, expect.any(AbortSignal))
    expect(wrapper.get('[data-testid="margin-toggle"]').text()).toBe('折叠')
    await wrapper.get('[data-testid="margin-toggle"]').trigger('click')
    expect(wrapper.find('#margin-change-content').exists()).toBe(false)
    expect(harness.getMarginChange).toHaveBeenCalledTimes(1)
  })

  it('shows "请先选择管理员账号" and disables expanding when there is no workspace (T19)', async () => {
    harness.account!.value = null
    const wrapper = await mountMargin()
    expect(wrapper.get('[data-testid="margin-no-workspace"]').text()).toBe('请先选择管理员账号，再展开这个区块。')
    expect(wrapper.get('[data-testid="margin-toggle"]').attributes('disabled')).toBeDefined()
    expect(harness.getMarginChange).not.toHaveBeenCalled()
  })

  it('shows the loading text while reading (T20) and clears it afterwards', async () => {
    const pending = deferred<ReturnType<typeof marginResponse>>()
    harness.getMarginChange.mockReturnValueOnce(pending.promise)
    const wrapper = await mountMargin()
    await expand(wrapper)
    expect(wrapper.get('[data-testid="margin-loading"]').text()).toBe('正在读取本站记录和主站各分组用量……')
    pending.resolve(marginResponse())
    await flushPromises()
    expect(wrapper.find('[data-testid="margin-loading"]').exists()).toBe(false)
  })

  it('re-reads when the mode is switched and when "重新读取" is clicked', async () => {
    const wrapper = await mountMargin()
    await expand(wrapper)
    await wrapper.get('[data-testid="margin-mode-7d_vs_prev7d"]').trigger('click')
    await flushPromises()
    expect(harness.getMarginChange).toHaveBeenLastCalledWith('7d_vs_prev7d', marginScope, expect.any(AbortSignal))
    expect(wrapper.get('[data-testid="margin-mode-7d_vs_prev7d"]').attributes('aria-pressed')).toBe('true')
    await wrapper.get('[data-testid="margin-reread"]').trigger('click')
    await flushPromises()
    expect(harness.getMarginChange).toHaveBeenCalledTimes(3)
    // 再点已选中的方式不重复读取
    await wrapper.get('[data-testid="margin-mode-7d_vs_prev7d"]').trigger('click')
    await flushPromises()
    expect(harness.getMarginChange).toHaveBeenCalledTimes(3)
    expect(wrapper.text()).toContain('今天 对比 最近7天')
    expect(wrapper.text()).toContain('最近7天 对比 前7天')
  })
})

describe('margin change tables', () => {
  it('shows the overall breakdown with revenue, shares, margin and the three effects in percentage points (T21)', async () => {
    const wrapper = await mountMargin()
    await expand(wrapper)
    expect(wrapper.text()).toContain('整体拆解')
    expect(wrapper.text()).toContain('三项影响相加等于利润率的变化。计算时按“上游成本 → 其他成本 → 折扣”的顺序逐项替换，换个顺序，各项数字会略有不同。')
    expect(wrapper.text()).toContain('逐项相加可能和合计差 0.1')
    expect(row(wrapper, 'revenue')).toEqual(['主站消费', '1,000.00', '7,000.00', '-6,000.00'])
    expect(row(wrapper, 'upstreamShare')).toEqual(['上游成本占消费', '40.0%', '30.0%', '+10.0'])
    expect(row(wrapper, 'otherShare')).toEqual(['其他成本与买号调整占消费', '10.0%', '10.0%', '0.0'])
    expect(row(wrapper, 'discountShare')).toEqual(['折扣占消费', '10.0%', '10.0%', '0.0'])
    expect(row(wrapper, 'margin')).toEqual(['利润率', '55.6%', '66.7%', '-11.1'])
    expect(wrapper.text()).toContain('三项影响（单位：百分点）')
    expect(row(wrapper, 'effectUpstream').at(-1)).toBe('-10.0')
    expect(row(wrapper, 'effectOther').at(-1)).toBe('0.0')
    expect(row(wrapper, 'effectDiscount').at(-1)).toBe('0.0')
    expect(wrapper.get('[data-testid="margin-range-current"]').text()).toContain('2026-12-06 — 2026-12-06')
    expect(wrapper.get('[data-testid="margin-range-previous"]').text()).toContain('2026-11-29 — 2026-12-05')
  })

  it('shows the group revenue share table sorted as delivered, in percentage points (T22), without the range note when nothing was excluded', async () => {
    const wrapper = await mountMargin()
    await expand(wrapper)
    expect(wrapper.text()).toContain('各分组营收占比的变化')
    expect(wrapper.text()).toContain('低毛利分组的占比上升，会拉低整体利润率。各分组今天的毛利率，见上方“分组贡献”的利润明细。')
    const rows = wrapper.findAll('[data-testid="margin-groups"] tr[data-group-id]').map(item => item.findAll('td').map(cell => cell.text()))
    expect(rows).toEqual([['低毛利分组', '60.0%', '40.0%', '+20.0'], ['高毛利分组', '40.0%', '60.0%', '-20.0']])
    expect(wrapper.find('[data-testid="margin-range-note"]').exists()).toBe(false)
  })

  it('distinguishes null from zero: no valid dates show "—", a real zero shows 0.00 (T23d)', async () => {
    harness.getMarginChange.mockResolvedValue(marginResponse({
      current: marginPeriod({ validDates: [], revenue: null, discount: null, upstream: null, operating: null, upstreamShare: null, otherShare: null, discountShare: null, margin: null }),
      previous: marginPeriod({ revenue: 0, upstreamShare: null, otherShare: null, discountShare: null, margin: null }),
      effects: null,
      groups: [{ groupId: '1', groupName: '分组', currentShare: null, previousShare: 0, change: null }],
    }))
    const wrapper = await mountMargin()
    await expand(wrapper)
    expect(row(wrapper, 'revenue')).toEqual(['主站消费', '—', '0.00', '—'])
    expect(row(wrapper, 'margin')).toEqual(['利润率', '—', '—', '—'])
    expect(row(wrapper, 'effectUpstream').at(-1)).toBe('—')
    const notes = wrapper.findAll('[data-testid="margin-period-unavailable"]').map(item => item.text())
    expect(notes).toEqual([
      '本期没有可用的日期，或者主站消费扣除折扣后不大于 0，这一部分无法计算。',
      '上期没有可用的日期，或者主站消费扣除折扣后不大于 0，这一部分无法计算。',
    ])
    expect(wrapper.get('[data-group-id="1"]').findAll('td').map(cell => cell.text())).toEqual(['分组', '—', '0.0%', '—'])
  })

  it('names only the period that cannot be calculated', async () => {
    harness.getMarginChange.mockResolvedValue(marginResponse({
      previous: marginPeriod({ upstreamShare: null, otherShare: null, discountShare: null, margin: null }), effects: null,
    }))
    const wrapper = await mountMargin()
    await expand(wrapper)
    expect(wrapper.findAll('[data-testid="margin-period-unavailable"]').map(item => item.text())).toEqual([
      '上期没有可用的日期，或者主站消费扣除折扣后不大于 0，这一部分无法计算。',
    ])
  })

  it('lists not-settled (T23a), incomplete (T23b) and partial (T23e) dates, merged across both periods, plus the range note (T22c)', async () => {
    harness.getMarginChange.mockResolvedValue(marginResponse({
      current: marginPeriod({ notSettledDates: ['2026-12-05'], partialDates: ['2026-12-04'] }),
      previous: marginPeriod({ notSettledDates: ['2026-11-30', '2026-12-05'], incompleteDates: ['2026-11-29'] }),
    }))
    const wrapper = await mountMargin()
    await expand(wrapper)
    expect(wrapper.get('[data-testid="margin-not-settled"]').text()).toBe('这些日期还没有完成日结，没有计入：2026-11-30、2026-12-05。')
    expect(wrapper.get('[data-testid="margin-incomplete"]').text()).toBe('这些日期已日结，但金额不全，没有计入：2026-11-29。')
    expect(wrapper.get('[data-testid="margin-partial"]').text()).toBe('这些日期有站点的成本没有读到，与首页一样没有计入：2026-12-04。')
    expect(wrapper.get('[data-testid="margin-range-note"]').text()).toBe('占比按整段日期计算，包含上面没有计入整体拆解的日期。')
  })

  it('shows only the partial note, and no range note, when dates are only partial', async () => {
    harness.getMarginChange.mockResolvedValue(marginResponse({ current: marginPeriod({ partialDates: ['2026-12-04'] }) }))
    const wrapper = await mountMargin()
    await expand(wrapper)
    expect(wrapper.find('[data-testid="margin-partial"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="margin-range-note"]').exists()).toBe(false)
  })

  it('shows an empty-group line when neither period has group usage and "未设置分组" for group 0', async () => {
    harness.getMarginChange.mockResolvedValueOnce(marginResponse({ groups: [] }))
    const wrapper = await mountMargin()
    await expand(wrapper)
    expect(wrapper.get('[data-testid="margin-groups"]').text()).toContain('这两段时间都没有分组用量。')
    harness.getMarginChange.mockResolvedValueOnce(marginResponse({ groups: [{ groupId: '0', groupName: '', currentShare: 1, previousShare: 1, change: 0 }] }))
    await wrapper.get('[data-testid="margin-reread"]').trigger('click')
    await flushPromises()
    expect(wrapper.get('[data-group-id="0"]').text()).toContain('未设置分组')
  })
})

describe('margin change failures', () => {
  it('shows the backend sentence as-is when the backend already wrote the full reason (T25)', async () => {
    const sentence = '没有读完利润率对比：读取主站分组用量失败，对象 主站，原因：读取超过允许的时间。没有修改主站，可以点“重新读取”。'
    harness.getMarginChange.mockRejectedValue(new ReadFailure('server', sentence))
    const wrapper = await mountMargin()
    await expand(wrapper)
    expect(wrapper.get('[data-testid="margin-failure"]').text()).toBe(sentence)
    expect(wrapper.find('[data-testid="margin-overall"]').exists()).toBe(false)
  })

  it.each([
    ['timeout', '读取超过 30 秒，已停止等待'],
    ['network', '没有连上本站服务'],
  ] as const)('wraps a %s failure in the T25 sentence', async (kind, reason) => {
    harness.getMarginChange.mockRejectedValue(new ReadFailure(kind, reason))
    const wrapper = await mountMargin()
    await expand(wrapper)
    expect(wrapper.get('[data-testid="margin-failure"]').text()).toBe(`没有读完利润率对比：${reason}。没有修改主站，可以点“重新读取”。`)
  })

  it('wraps an unrecognised server reply and an unexpected error in the T25 sentence', async () => {
    harness.getMarginChange.mockRejectedValueOnce(new ReadFailure('server', MARGIN_GENERIC_REASON))
    const wrapper = await mountMargin()
    await expand(wrapper)
    expect(wrapper.get('[data-testid="margin-failure"]').text()).toBe('没有读完利润率对比：本站服务返回了无法识别的内容。没有修改主站，可以点“重新读取”。')
    harness.getMarginChange.mockRejectedValueOnce(new TypeError('boom'))
    await wrapper.get('[data-testid="margin-reread"]').trigger('click')
    await flushPromises()
    expect(wrapper.get('[data-testid="margin-failure"]').text()).toBe('没有读完利润率对比：本站服务返回了无法识别的内容。没有修改主站，可以点“重新读取”。')
  })

  it('shows the invalid-mode text (T25b) and the incomplete-today text (T23c) as given by the backend', async () => {
    harness.getMarginChange.mockRejectedValueOnce(new ReadFailure('server', '对比方式无效，请重新选择后再读取。'))
    const wrapper = await mountMargin()
    await expand(wrapper)
    expect(wrapper.get('[data-testid="margin-failure"]').text()).toBe('对比方式无效，请重新选择后再读取。')
    harness.getMarginChange.mockRejectedValueOnce(new ReadFailure('server', '今天的实时数据还不完整，暂时不能对比。请先点“刷新仪表盘数据”，再点“重新读取”。'))
    await wrapper.get('[data-testid="margin-reread"]').trigger('click')
    await flushPromises()
    expect(wrapper.get('[data-testid="margin-failure"]').text()).toBe('今天的实时数据还不完整，暂时不能对比。请先点“刷新仪表盘数据”，再点“重新读取”。')
  })

  it('shows nothing for a cancelled read and for login expiry', async () => {
    harness.getMarginChange.mockRejectedValueOnce(new ReadFailure('cancelled', ''))
    const wrapper = await mountMargin()
    await expand(wrapper)
    expect(wrapper.find('[data-testid="margin-failure"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="margin-loading"]').exists()).toBe(false)
    harness.getMarginChange.mockRejectedValueOnce(new Error(authUnauthorizedErrorKey))
    await wrapper.get('[data-testid="margin-reread"]').trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-testid="margin-failure"]').exists()).toBe(false)
  })

  it('clears an earlier failure when the next read succeeds', async () => {
    harness.getMarginChange.mockRejectedValueOnce(new ReadFailure('network', '没有连上本站服务'))
    const wrapper = await mountMargin()
    await expand(wrapper)
    expect(wrapper.find('[data-testid="margin-failure"]').exists()).toBe(true)
    await wrapper.get('[data-testid="margin-reread"]').trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-testid="margin-failure"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="margin-overall"]').exists()).toBe(true)
  })
})

describe('margin change keeps only the latest read for the current workspace', () => {
  it('discards an older read that finishes after a newer one (mode switch)', async () => {
    const first = deferred<ReturnType<typeof marginResponse>>()
    const second = deferred<ReturnType<typeof marginResponse>>()
    harness.getMarginChange.mockReset().mockImplementationOnce(() => first.promise).mockImplementationOnce(() => second.promise)
    const wrapper = await mountMargin()
    await expand(wrapper)
    await wrapper.get('[data-testid="margin-mode-7d_vs_prev7d"]').trigger('click')
    await flushPromises()
    expect((harness.getMarginChange.mock.calls[0][2] as AbortSignal).aborted).toBe(true)
    second.resolve(marginResponse({ mode: '7d_vs_prev7d', current: marginPeriod({ revenue: 222 }) }))
    await flushPromises()
    first.resolve(marginResponse({ current: marginPeriod({ revenue: 111 }) }))
    await flushPromises()
    expect(row(wrapper, 'revenue')[1]).toBe('222.00')
    // 旧读取随后失败也不显示
    const third = deferred<ReturnType<typeof marginResponse>>()
    harness.getMarginChange.mockReset().mockImplementationOnce(() => third.promise).mockResolvedValueOnce(marginResponse())
    await wrapper.get('[data-testid="margin-reread"]').trigger('click') // 第三次读取，还没返回
    await wrapper.get('[data-testid="margin-mode-today_vs_7d"]').trigger('click') // 换回另一种方式，发起更新的读取
    await flushPromises()
    expect(harness.getMarginChange).toHaveBeenCalledTimes(2)
    third.reject(new ReadFailure('server', '旧读取的错误'))
    await flushPromises()
    expect(wrapper.text()).not.toContain('旧读取的错误')
  })

  it('collapsing cancels the running read and shows nothing afterwards', async () => {
    const pending = deferred<ReturnType<typeof marginResponse>>()
    harness.getMarginChange.mockReset().mockImplementationOnce(() => pending.promise)
    const wrapper = await mountMargin()
    await expand(wrapper)
    await wrapper.get('[data-testid="margin-toggle"]').trigger('click')
    expect((harness.getMarginChange.mock.calls[0][2] as AbortSignal).aborted).toBe(true)
    pending.resolve(marginResponse())
    await flushPromises()
    expect(wrapper.find('#margin-change-content').exists()).toBe(false)
    expect(wrapper.find('[data-testid="margin-overall"]').exists()).toBe(false)
  })

  it('switching the workspace collapses the block, cancels the read, and a late result is discarded (also for A to B to A)', async () => {
    const pendingA = deferred<ReturnType<typeof marginResponse>>()
    harness.getMarginChange.mockReset().mockImplementationOnce(() => pendingA.promise)
    const wrapper = await mountMargin()
    await expand(wrapper)
    harness.account!.value = { id: 'workspace-b', displayName: '工作区 B', createdAt: '2026-02-02T00:00:00Z' }
    await flushPromises()
    expect(wrapper.find('#margin-change-content').exists()).toBe(false)
    expect((harness.getMarginChange.mock.calls[0][2] as AbortSignal).aborted).toBe(true)
    harness.account!.value = { id: 'workspace-a', displayName: '工作区 A', createdAt: '2026-01-01T00:00:00Z' }
    await flushPromises()
    pendingA.resolve(marginResponse())
    await flushPromises()
    expect(wrapper.find('#margin-change-content').exists()).toBe(false)
    expect(harness.getMarginChange).toHaveBeenCalledTimes(1) // 切换后不自动读取，需要重新展开
  })

  it('does not read while the workspace is being switched', async () => {
    const wrapper = await mountMargin()
    harness.switching!.value = true
    await flushPromises()
    expect(wrapper.get('[data-testid="margin-toggle"]').attributes('disabled')).toBeDefined()
    expect(harness.getMarginChange).not.toHaveBeenCalled()
  })
})

describe('margin change on the dashboard', () => {
  it('is placed above the operating insights block', () => {
    const source = readFileSync(join(process.cwd(), 'src/modules/admin/views/DashboardView.vue'), 'utf8')
    expect(source.indexOf('<MarginChange />')).toBeGreaterThan(-1)
    expect(source.indexOf('<MarginChange />')).toBeLessThan(source.indexOf('<OperatingInsights />'))
  })
})
