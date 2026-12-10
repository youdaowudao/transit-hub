// @vitest-environment jsdom
import { createRequire } from 'node:module'
import path from 'node:path'
import { afterEach, expect, it, vi } from 'vitest'
import HubSpecialCards from '../../chanshui/web/components/HubSpecialCards'
import ScoreHero from '../../chanshui/web/components/ScoreHero'
import { I18nProvider } from '../../chanshui/web/lib/i18n'
import { isVerifiedHubReport, isWritableHubReport } from '../../chanshui/web/lib/hub-report-view'
import type { HubReport } from '../../chanshui/web/lib/hub-types'
import { HUB_SCORING_VERSION, HUB_SCORING_VERSION_V12 } from '../../chanshui/web/lib/report-view'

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
  ['5322846049ec9c41f93c42f069223a2b73a85281', true],
  ['5322846049ec', false],
  ['older', false],
  [undefined, false],
])('单问补测识别完整上游版本 %s', (upstreamVersion, writable) => {
  const report = { summary: { singleAsk: true, upstreamVersion } } as HubReport
  expect(isWritableHubReport(report)).toBe(writable)
  expect(isWritableHubReport({ ...report, summary: { ...report.summary, blacklist: { domain: 'fixture.invalid' } } })).toBe(false)
})

it.each([
  [HUB_SCORING_VERSION, '指纹在 99.9% 以上置信度下指向另一个模型，总分已扣掉指纹分。'],
  [HUB_SCORING_VERSION_V12, '已记录回包异常。展开可查看依据，分数以报告中保存的结果为准。'],
])('%s 高置信归因的首屏说明按保存版本展示', async (scoring_version, lede) => {
  vi.stubGlobal('React', React)
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
  vi.stubGlobal('matchMedia', () => ({ matches: true, addEventListener() {}, removeEventListener() {} }))
  const container = document.createElement('div')
  document.body.append(container)
  const root = createRoot(container)
  const verdict = { scoring_version, total: { score: 70, max: 100, complete: true, reason: '', parts: [] } }
  try {
    await React.act(() => root.render(React.createElement(ScoreHero, { verdict, fp: 'fake', claude: false, loading: false })))
    expect(container.querySelector('.sh-lede')?.textContent).toBe(lede)
    expect(container.querySelector('.sh-score .sr-only')?.textContent).toBe('70')
  } finally {
    await React.act(() => root.unmount())
    container.remove()
  }
})

it.each([
  ['缓存读写尚未确认，总分暂不公布；详情见下方「缓存读写验证」，确认后总分会更新。', 'Cache reads and writes are unconfirmed, so the total score is withheld.'],
  ['缓存尚未确认。可以展开本项查看缺少的回包字段或未完成的轮次，本次报告的总分也暂未确认。', 'The cache check is unconfirmed, and so is the total score.'],
  ['模型自报检查尚未确认，请展开查看回答，点「人工判为通过」或「人工判为不通过」，也可以补测此项；其他题的已保存分数保留，暂不公布推理分和总分。', 'The model self-report is unconfirmed.'],
])('V12 待确认首屏翻译保存原因 %s', async (reason, expected) => {
  vi.stubGlobal('React', React)
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
  const container = document.createElement('div')
  document.body.append(container)
  const root = createRoot(container)
  const verdict = { scoring_version: HUB_SCORING_VERSION_V12, total: { score: null, max: 100, complete: false, reason, parts: [] } }
  try {
    await React.act(() => root.render(React.createElement(I18nProvider, { fixedLang: 'en' },
      React.createElement(ScoreHero, { verdict, fp: 'match', claude: false, loading: false }))))
    expect(container.querySelector('.score-hero .muted')?.textContent).toContain(expected)
    expect(container.querySelector('.score-hero .muted')?.textContent).not.toContain(reason)
    expect(container.querySelector('.score-hero .hint')).toBeNull()
  } finally {
    await React.act(() => root.unmount())
    container.remove()
  }
})

it.each([
  { label: 'fail', detail: '响应缺失 system_fingerprint，请核对上游回包后补测。' },
  { label: 'fail', detail: 'system_fingerprint 格式无效，应为 32 位十六进制或 fp_*_prod*。实测 fp_zz_prod1，请核对上游回包后补测。' },
  { label: 'Ref', pass: true, soft: true, detail: '收到符合 fp_*_prod* 格式的系统指纹 fp_1a2b3c4d_prod1。该型号暂无静态快照。' },
  { label: 'Ref', pass: true, soft: true, detail: '收到符合 32 位十六进制格式的系统指纹 0123456789abcdef0123456789abcdef。该型号暂无静态快照。' },
  { label: 'Ref', soft: true, detail: '偏离官方快照基线（实测 a ≠ 快照 b，作佐证参考）' },
  { label: 'pass', pass: true, detail: '命中官方现网指纹基线：0123456789abcdef0123456789abcdef' },
  { label: 'skipped', skipped: true, detail: '无有效响应提取 system_fingerprint，标不定' },
  { label: 'pass', pass: true, soft: true, scoringVersion: HUB_SCORING_VERSION, detail: '符合官方 32 位 hex 格式（0123456789abcdef0123456789abcdef，该型号暂无静态快照）' },
])('DeepSeek 英语界面的系统指纹明细保留已存中文证据和 $label 状态', async ({ label, detail, pass = false, soft, skipped, scoringVersion = HUB_SCORING_VERSION_V12 }) => {
  vi.stubGlobal('React', React)
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
  const container = document.createElement('div')
  document.body.append(container)
  const root = createRoot(container)
  const verdict = { scoring_version: scoringVersion, deepseek_official: { status: 'unknown',
    checks: [{ name: 'system_fingerprint', title: '系统指纹基线', pass, soft, skipped, detail }] } }
  try {
    await React.act(() => root.render(React.createElement(I18nProvider, { fixedLang: 'en' },
      React.createElement(HubSpecialCards, { model: 'deepseek-v4-pro', verdict }))))
    const fold = [...container.querySelectorAll('details')].find(details => details.querySelector('summary')?.textContent === 'View official audit details')!
    expect(fold?.open).toBe(false)
    await React.act(() => fold.querySelector('summary')!.click())
    expect(fold.open).toBe(true)
    expect(fold.querySelector('pre')?.textContent).toContain(`[${label}]: ${detail}`)
    expect(container.querySelector('.check-item')?.getAttribute('title')).toBe(detail)
    expect(container.querySelector('.check-item b')?.textContent).toBe(label)
  } finally {
    await React.act(() => root.unmount())
    container.remove()
  }
})

it.each([
  ['2026-12-05-v11-hub', true],
  ['2026-12-09-v12-hub', true],
  ['2026-10-02-v6-total', false],
])('普通报告的前端计分和操作资格一致 %s', (scoring_version, supported) => {
  const report = { summary: { verdict: { scoring_version } } } as HubReport
  expect(isVerifiedHubReport(report)).toBe(supported)
  expect(isWritableHubReport(report)).toBe(supported)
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
