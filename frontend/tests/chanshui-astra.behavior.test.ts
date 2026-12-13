// @vitest-environment jsdom
import { afterEach, expect, it } from 'vitest'
import { gptDates, knowledgeDateComparison } from '../../chanshui/web/lib/knowledge-dates'
import { HUB_KINDS } from '../../chanshui/web/lib/hub-policy'
import { readSections, sectionsStorageKey } from '../../chanshui/web/lib/hub-draft'
import { isWritableHubReport } from '../../chanshui/web/lib/hub-report-view'
import type { HubReport } from '../../chanshui/web/lib/hub-types'

const workspace = 'astra-upgrade-fixture'
const key = sectionsStorageKey(workspace)
afterEach(() => localStorage.removeItem(key))

it('6.3 与 6.2 Astra 的公开截止日期一致，跨年结果只对照所选型号', () => {
  for (const version of ['6.2', '6.3']) {
    const title = 'GPT-' + version + ' Astra'
    expect(gptDates).toContainEqual([title, '2026-05-18'])
    const result = knowledgeDateComparison('openai/gpt-' + version + '-astra', {
      status: 'unknown', reason: '', protocol: 'openai',
      boundary_review: { method: 'cross_year', status: 'unconfirmed', reason: 'no_anchor' },
    })
    expect(result).toContain(title + ' 的公开知识截止日期为 2026-05-18')
    expect(result).not.toMatch(/训练完成于|推算出训练|本轮答对了多道/)
  }
})

it('GPT 协议核对只随明确勾选恢复，旧选择和默认选择不会静默增加请求', () => {
  const probe = 'gpt_official'
  expect(HUB_KINDS.map(k => k.value)).toContain(probe)
  expect(readSections(workspace).sections).not.toContain(probe)
  localStorage.setItem(key, '{')
  expect(readSections(workspace).sections).not.toContain(probe)
  for (const explicit of [['iq'], [], [probe], ['iq', probe]]) {
    localStorage.setItem(key, JSON.stringify(explicit))
    expect(readSections(workspace).sections.sort()).toEqual([...explicit].sort())
  }
})

it('V15 和新版单问沿用历史补测入口，旧报告和只读边界不变', () => {
  const writable = (summary: object) => isWritableHubReport({ summary } as HubReport)
  for (const scoring_version of ['2026-12-10-v14-hub', '2026-12-13-v15-hub']) {
    expect(writable({ verdict: { scoring_version } })).toBe(true)
    expect(writable({ verdict: { scoring_version }, blacklist: { reason: 'fixture' } })).toBe(false)
  }
  for (const upstreamVersion of ['5322846049ec9c41f93c42f069223a2b73a85281', 'e24ff8b01c1aa16863575766c8fceb5e36c8406e']) {
    expect(writable({ singleAsk: true, upstreamVersion })).toBe(true)
  }
  expect(writable({ singleAsk: true, upstreamVersion: 'unknown' })).toBe(false)
  expect(writable({ verdict: { scoring_version: 'unknown' } })).toBe(false)
})
