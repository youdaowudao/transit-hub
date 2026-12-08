// @vitest-environment jsdom
import { createRequire } from 'node:module'
import path from 'node:path'
import { afterEach, expect, it, vi } from 'vitest'
import HubSpecialCards from '../../chanshui/web/components/HubSpecialCards'
import { I18nProvider } from '../../chanshui/web/lib/i18n'
import { isWritableHubReport } from '../../chanshui/web/lib/hub-report-view'
import type { HubReport } from '../../chanshui/web/lib/hub-types'

const require = createRequire(path.resolve(process.cwd(), '../chanshui/web/package.json'))
const React = require('react')
const { createRoot } = require('react-dom/client')

afterEach(() => vi.unstubAllGlobals())

it.each([
  { status: 200, pass: true, detail: '上游按零输出要求返回空内容，检查通过。', display: '通过', opposite: '已拒绝' },
  { status: 200, pass: false, detail: '要求输出 0 token 时，上游仍返回了 1 个内容块，检查未通过。请核查上游是否改写了输出上限。', display: '未通过 200', opposite: '未拒绝' },
  { status: 200, pass: false, skipped: true, detail: '上游返回 HTTP 200，但缺少有效的内容数组，无法确认是否遵守零输出要求。请核查上游响应后补测。', display: '跳过', opposite: '未通过' },
  { status: 400, pass: true, detail: '', display: '已拒绝', opposite: '跳过' },
])('零输出协议报告的状态为 $display', async ({ status, pass, skipped, detail, display, opposite }) => {
  vi.stubGlobal('React', React)
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
  vi.stubGlobal('matchMedia', () => ({ matches: false, addEventListener() {}, removeEventListener() {} }))
  const container = document.createElement('div')
  document.body.append(container)
  const root = createRoot(container)
  const check = { name: 'zero_max_tokens', title: 'max_tokens=0', status, pass, skipped, detail }
  const verdict = { thinking: { strictness: [check] } }
  try {
    await React.act(() => root.render(React.createElement(I18nProvider, { fixedLang: 'zh' },
      React.createElement(HubSpecialCards, { model: 'claude-haiku-5-5', verdict }))))
    const row = container.querySelector('.strict-check-rows .check-row')
    expect(row?.querySelector('b')?.textContent).toBe(display)
    expect(row?.textContent).not.toContain(opposite)
    if (detail) {
      const details = [...container.querySelectorAll('details')].find(fold => fold.querySelector('summary')?.textContent === '查看逐项依据')
      expect(details).toBeTruthy()
      details!.open = true
      expect(details?.textContent).toContain(`[${display}]: ${detail}`)
      expect(details?.textContent).not.toContain(`[${opposite}]`)
    }
    const hint = container.querySelector('button[aria-label="协议校验说明"]') as HTMLButtonElement
    expect(hint).toBeTruthy()
    await React.act(() => hint.click())
    expect(document.body.textContent).toContain('上游按要求返回空内容并标明达到输出上限')
    expect(document.body.textContent).toContain('检查不修改主站')
  } finally {
    await React.act(() => root.unmount())
    container.remove()
  }
})

it.each([
  ['2023b9ea39b9b10f965d32f236d8a8d461164956', true],
  ['360b505a4f4e35473288371e04592206db391d22', true],
  ['older', false],
  [undefined, false],
])('单问补测识别完整上游版本 %s', (upstreamVersion, writable) => {
  const report = { summary: { singleAsk: true, upstreamVersion } } as HubReport
  expect(isWritableHubReport(report)).toBe(writable)
  expect(isWritableHubReport({ ...report, summary: { ...report.summary, blacklist: { domain: 'fixture.invalid' } } })).toBe(false)
})

it('在英语报告中翻译新增的动态证据并保留数值', async () => {
  vi.stubGlobal('React', React)
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
  vi.stubGlobal('matchMedia', () => ({ matches: false, addEventListener() {}, removeEventListener() {} }))
  const container = document.createElement('div')
  document.body.append(container)
  const root = createRoot(container)
  const verdict = {
    thinking: { strictness: [
      { name: 'zero_max_tokens', title: 'max_tokens=0', status: 200, pass: false, detail: '要求输出 0 token 时，上游仍返回了 3 个内容块，检查未通过。请核查上游是否改写了输出上限。' },
      { name: 'beta_docs_link', title: '报错文档链接', status: 400, pass: false, detail: '报错里没有可确认的官方文档链接，请核查上游错误响应后补测。 The server did not identify a documentation URL.' },
      { name: 'missing_max_tokens', title: '缺 max_tokens', status: 401, pass: false, detail: 'HTTP 401 上游未提供可读取的错误说明，请核查上游响应后补测。' },
    ] },
    claude_deep: { checks: [
      { name: 'effort_scaling', title: 'effort 实效校验', status: 200, pass: true, detail: 'low=100 high=100 tokens（思考 1→100 字），effort 档位生效' },
      { name: 'effort_truncated_fixture', title: 'effort 实效校验', status: 200, pass: false, skipped: true, detail: '高低档都达到输出上限，暂时无法确认档位是否生效。请核查输出预算后补测。' },
    ] },
  }
  try {
    await React.act(() => root.render(React.createElement(I18nProvider, { fixedLang: 'en' },
      React.createElement(HubSpecialCards, { model: 'claude-haiku-5-5', verdict }))))
    expect(container.textContent).toContain('returned 3 content blocks')
    expect(container.textContent).toContain('thinking 1→100 characters')
    expect(container.textContent).toContain('Both effort levels hit the output limit')
    expect(container.textContent).toContain('No official documentation link could be verified')
    expect(container.textContent).toContain('The server did not identify a documentation URL.')
    expect(container.textContent).toContain('HTTP 401 The upstream did not provide a readable error message')
    expect(container.textContent).not.toContain('档位')
  } finally {
    await React.act(() => root.unmount())
    container.remove()
  }
})
