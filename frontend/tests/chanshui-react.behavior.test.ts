// @vitest-environment jsdom
import { createRequire } from 'node:module'
import path from 'node:path'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import HubSettings from '../../chanshui/web/components/HubSettings'
import HubApp, { HubItemCard } from '../../chanshui/web/components/HubApp'
import { HubProbeEvidence, HubReportSummary } from '../../chanshui/web/components/ProbeEvidence'
import { HUB_KINDS } from '../../chanshui/web/lib/hub-policy'
import { HUB_SCORING_VERSION } from '../../chanshui/web/lib/report-view'
import type { HubPhase, HubQuestion } from '../../chanshui/web/lib/hub-types'
import { flushPromises, mount } from '@vue/test-utils'
import ChanshuiHost from '../src/modules/admin/components/chanshui/ChanshuiHost.vue'
import { chanshuiOpenEvent } from '../src/modules/admin/composables/useChanshuiLauncher'
import { authTokenStorageKey } from '../src/modules/auth/api/auth'
import { approveFixtureStart, cleanupWarning, resultResponse } from './fixtures/chanshui-transfer'

vi.mock('../../chanshui/web/components/Select', () => ({ default: (props: { value: string; onChange: unknown; disabled?: boolean; children: unknown }) => (globalThis as unknown as { React: { createElement: (...args: unknown[]) => unknown } }).React.createElement('select', { value: props.value, onChange: props.onChange, disabled: props.disabled }, props.children) }))
const require = createRequire(path.resolve(process.cwd(), '../chanshui/web/package.json'))
const React = require('react'), { createRoot } = require('react-dom/client')
let root: ReturnType<typeof createRoot>, container: HTMLDivElement, cleanup: (() => void) | undefined
const settings = { timeoutSeconds: 120, totalTimeoutSeconds: 600, concurrency: 2, maxOutputTokens: 4096, retries: 0, maxAttempts: 128, memoryLimitMiB: 256, revision: 1 }
const judgeSummary = { verdict: { scoring_version: HUB_SCORING_VERSION } }
const identityAnswer = (answer: string) => ({
  itemId: 'identity', sectionId: 'iq', status: 'done', prompt: '核对模型身份', expected: '',
  definition: { id: 'identity', title: '模型身份核对', kind: 'iq', maxScore: 0, judge: { type: 'model_identity' } },
  result: { answer, judgment: { status: 'unknown' } },
})
const cacheAnswer = {
  itemId: 'cache', sectionId: 'cache', status: 'done', prompt: '', expected: '',
  definition: { id: 'cache', title: '缓存读写验证', kind: 'cache', maxScore: 0, judge: { type: 'manual' } },
  result: { judgment: { status: 'unknown' }, evidence: { samples: Array.from({ length: 6 }, (_, index) => ({ index: index + 1, read: 0, write: 0, total: 200 })) } },
}
const run = async (work: () => unknown) => { await React.act(async () => { await work(); await new Promise(resolve => setTimeout(resolve, 0)); }) }
const tick = async () => { await run(() => undefined); await run(() => undefined) }
const click = async (text: string, within: ParentNode = container) => { const button = Array.from(within.querySelectorAll('button')).find(b => b.textContent?.trim() === text); if (!button) throw new Error(`Missing button ${text}`); await run(() => button.click()); await tick() }
const fill = async (label: string, value: string) => {
  const field = Array.from(container.querySelectorAll('label')).find(l => l.firstChild?.textContent?.includes(label))
  const input = field?.querySelector('input,textarea') as HTMLInputElement | HTMLTextAreaElement | undefined
  if (!input) throw new Error(`Missing field ${label}`)
  await run(() => { const proto = input.tagName === 'TEXTAREA' ? window.HTMLTextAreaElement.prototype : window.HTMLInputElement.prototype; Object.getOwnPropertyDescriptor(proto, 'value')!.set!.call(input, value); input.dispatchEvent(new Event('input', { bubbles: true })); })
}
beforeEach(() => { vi.stubGlobal('React', React); vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true); vi.spyOn(window, 'confirm').mockReturnValue(true); container = document.createElement('div'); document.body.appendChild(container); root = createRoot(container) })
afterEach(async () => { await run(() => root.unmount()); cleanup?.(); cleanup = undefined; container.remove(); vi.restoreAllMocks(); vi.unstubAllGlobals() })

describe('父页真实HTTP到原检测页面的回收警告', () => {
  it('保存值经Host和实际bridge生效，清理警告可见且关闭时不误报未保存', async () => {
    localStorage.setItem(authTokenStorageKey, 'fixture-token')
    localStorage.setItem('transithub.chanshui.catalog.v1:workspace-a', JSON.stringify({ workspaceId: 'workspace-a', groups: [] }))
    const host = mount(ChanshuiHost, { attachTo: document.body, props: { workspaceId: 'workspace-a', isWorkspaceConfirmed: () => true }, global: { stubs: { Teleport: false } } })
    cleanup = () => { host.unmount(); localStorage.removeItem(authTokenStorageKey); localStorage.removeItem('transithub.chanshui.catalog.v1:workspace-a') }
    window.dispatchEvent(new CustomEvent(chanshuiOpenEvent, { detail: {} })); await flushPromises()
    const frame = document.querySelector('iframe')!, outgoing: Array<Record<string, any>> = [], incoming: Array<Record<string, any>> = []
    // Deliver each side with its real source identity. Neither origin/source nor
    // generation checks are weakened for the shared jsdom document.
    vi.spyOn(frame.contentWindow!, 'postMessage').mockImplementation(payload => { const m = structuredClone(payload); incoming.push(m); window.dispatchEvent(new MessageEvent('message', { data: m, source: window, origin: location.origin })) })
    vi.spyOn(window, 'postMessage').mockImplementation(payload => { const m = structuredClone(payload); outgoing.push(m); window.dispatchEvent(new MessageEvent('message', { data: m, source: frame.contentWindow, origin: location.origin })) })
    let saved = settings, partial = false
    const reportId = 'd'.repeat(32), report = { reportId, accountName: '已保存报告账号', model: 'first', status: 'done', processExited: true, createdAtMs: Date.now() }
    const fetch = vi.fn(async (url: string, init: RequestInit) => {
      expect(new Headers(init.headers).get('X-Chanshui-Workspace')).toBe('workspace-a')
      const path = new URL(url, location.origin).pathname
      if (path.endsWith('/runtime')) return new Response(JSON.stringify({ enabled: true, available: true, active: null }))
      if (path.endsWith('/targets')) return new Response(JSON.stringify({ items: [] }))
      if (path.endsWith('/bank-info')) return new Response('{}')
      if (path.endsWith('/settings') && init.method === 'PUT') { saved = { ...JSON.parse(String(init.body)), revision: 2 }; return resultResponse(saved, 'application/json', { error: cleanupWarning }) }
      if (path.endsWith('/settings')) return resultResponse(saved)
      if (path.endsWith(`/reports/${reportId}`)) return new Response(JSON.stringify(report))
      if (path.endsWith(`/reports/${reportId}/items`)) return resultResponse({ items: [{ itemId: 'custom:1', status: 'done', definition: { id: 'custom:1', title: '已经读出的题目', kind: 'iq', maxScore: 0, judge: { type: 'manual' } }, prompt: '原题', expected: '', result: { answer: '已经完整读出的回答' } }] }, 'application/json', partial ? { complete: false, error: { message: '本次页面返回值不完整，请重新读取。' } } : {})
      if (path.endsWith('/reports')) return resultResponse({ items: [report] })
      if (path.endsWith('/batches')) return resultResponse({ items: [] })
      if (path.endsWith('/questions')) return resultResponse({ items: [] })
      throw new Error(`Unexpected fixture route ${path}`)
    })
    vi.stubGlobal('fetch', fetch)
    await run(() => root.render(React.createElement(HubApp))); for (let i = 0; i < 6; i++) await tick()
    await click('设置与全部题目'); await tick()
    await fill('检测任务内存上限', '384')
    expect(outgoing.filter(m => m.kind === 'chanshui.DIRTY').at(-1)?.dirty).toBe(true)
    await click('保存运行设置'); await tick()
    expect(container.querySelector('[role="alert"]')?.textContent).toContain(cleanupWarning.message)
    expect(container.querySelector('[role="alert"]')?.textContent).toContain(cleanupWarning.detail)
    expect(container.textContent).toContain('运行设置已保存，仅供新任务使用')
    const memory = Array.from(container.querySelectorAll('label')).find(l => l.firstChild?.textContent?.startsWith('检测任务内存上限'))!.querySelector('input')!
    expect(memory.value).toBe('384')
    expect(Array.from(container.querySelectorAll('button')).find(b => b.textContent === '保存运行设置')?.disabled).toBe(true)
    expect(outgoing.filter(m => m.kind === 'chanshui.DIRTY').at(-1)?.dirty).toBe(false)
    expect(incoming.some(m => m.kind === 'chanshui.response' && m.ok && m.value?.revision === 2 && m.warning?.message === cleanupWarning.message)).toBe(true)
    expect(fetch.mock.calls.filter(([, init]) => init.method === 'PUT')).toHaveLength(1)
    expect(outgoing.some(m => m.op === 'start' || m.op === 'models')).toBe(false)
    await run(() => (container.querySelector('.sidebar-list button[data-report-id]') as HTMLButtonElement).click()); for (let i = 0; i < 5; i++) await tick()
    expect(container.textContent).toContain('已经完整读出的回答')
    partial = true
    await click('核查运行状态'); await tick()
    expect(container.querySelector('[role="alert"]')?.textContent).toContain('本次页面返回值不完整')
    expect(container.textContent).toContain('已经完整读出的回答')
    expect(outgoing.some(m => m.op === 'start' || m.op === 'models')).toBe(false)
    await run(() => (document.querySelector('[aria-label="关闭检测页"]') as HTMLButtonElement).click()); await flushPromises()
    expect(window.confirm).not.toHaveBeenCalled(); expect(document.querySelector('iframe')).toBeNull()
  })

  it.each(['ended', 'running', 'failed', 'stopping'] as const)('慢明细页释放后，普通状态响应先于后续分页应用（%s）', async nextStatus => {
    vi.stubGlobal('matchMedia', () => ({ matches: true, addEventListener() {}, removeEventListener() {} }))
    const workspaceId = 'workspace-a'
    const catalogKey = `transithub.chanshui.catalog.v1:${workspaceId}`
    localStorage.setItem(authTokenStorageKey, 'fixture-token')
    localStorage.setItem(catalogKey, JSON.stringify({ workspaceId, groups: [] }))
    const host = mount(ChanshuiHost, { attachTo: document.body, props: { workspaceId, isWorkspaceConfirmed: () => true }, global: { stubs: { Teleport: false } } })
    cleanup = () => { host.unmount(); localStorage.removeItem(authTokenStorageKey); localStorage.removeItem(catalogKey) }
    window.dispatchEvent(new CustomEvent(chanshuiOpenEvent, { detail: {} })); await flushPromises()
    const frame = document.querySelector('iframe')!
    const outbound: Array<{ kind: string; op?: string; afterStop?: boolean }> = []
    const statusReadError = '隔离状态读取错误，请继续核查'
    let deliverState: (() => void) | undefined
    vi.spyOn(frame.contentWindow!, 'postMessage').mockImplementation(payload => {
      const deliver = () => window.dispatchEvent(new MessageEvent('message', { data: structuredClone(payload), source: window, origin: location.origin }))
      // The parent can finish the HTTP request before the iframe consumes its postMessage.
      if (payload.kind === 'chanshui.response' && (payload.value?.updatedAtMs || payload.error?.message === statusReadError)) { deliverState = deliver; return }
      deliver()
    })
    vi.spyOn(window, 'postMessage').mockImplementation(payload => {
      const message = structuredClone(payload)
      outbound.push(message)
      window.dispatchEvent(new MessageEvent('message', { data: message, source: frame.contentWindow, origin: location.origin }))
    })
    const realTimeout = globalThis.setTimeout.bind(globalThis), realClearTimeout = globalThis.clearTimeout.bind(globalThis)
    const polls = new Map<number, () => void>()
    let nextPollId = 0
    vi.spyOn(globalThis, 'setTimeout').mockImplementation((fn, delay, ...args) => {
      if (delay === 2000 && typeof fn === 'function') {
        const id = --nextPollId
        polls.set(id, () => { polls.delete(id); fn(...args) })
        return id as unknown as ReturnType<typeof setTimeout>
      }
      return realTimeout(fn, delay, ...args)
    })
    vi.spyOn(globalThis, 'clearTimeout').mockImplementation(id => {
      if (!polls.delete(id as unknown as number)) realClearTimeout(id)
    })
    const reportId = 'e'.repeat(32)
    const createdAtMs = Date.now()
    const running = { reportId, accountName: '隔离分页报告', model: 'first', status: 'running', executionPhase: 'running', finishConfirmed: false, createdAtMs, itemCounts: { done: 7, queued: 58 }, summary: judgeSummary }
    const finished = { ...running, status: 'partial', executionPhase: 'ended', finishConfirmed: true, processExited: true, updatedAtMs: createdAtMs + 1, itemCounts: { done: 64, error: 1 } }
    const items = [identityAnswer('最终身份回答'), ...Array.from({ length: 64 }, (_, index) => ({
      itemId: `final-${index + 1}`, sectionId: 'iq', status: index === 63 ? 'error' : 'done', prompt: '隔离题面', expected: '',
      definition: { id: `final-${index + 1}`, title: `最终第${index + 2}项`, kind: 'iq', maxScore: 0, judge: { type: 'manual' } },
      result: index === 63 ? { error: '最终最后一项具体失败' } : { answer: `最终逐题回答 ${index + 2}` },
    }))]
    const reads: string[] = []
    let inFlight = 0, highestInFlight = 0, reportReads = 0
    let openPage: (() => void) | undefined
    let openLastPage: (() => void) | undefined
    const fetch = vi.fn(async (url: string) => {
      const { pathname, searchParams } = new URL(url, location.origin)
      if (pathname.endsWith('/runtime')) return resultResponse({ enabled: true, available: true })
      if (pathname.endsWith('/settings')) return resultResponse(settings)
      if (pathname.endsWith('/reports')) return resultResponse({ items: [running] })
      if (!pathname.includes(`/reports/${reportId}`)) return resultResponse({ items: [] })
      highestInFlight = Math.max(highestInFlight, ++inFlight)
      try {
        if (pathname.endsWith(`/reports/${reportId}`)) {
          reads.push('report')
          if (++reportReads === 1) return resultResponse(running)
          if (nextStatus === 'failed') return new Response(JSON.stringify({ message: statusReadError }), { status: 500 })
          return resultResponse(nextStatus === 'ended' ? finished : { ...running, executionPhase: nextStatus, updatedAtMs: createdAtMs + 1 })
        }
        const cursor = searchParams.get('cursor') || ''
        reads.push(`items:${cursor}`)
        if (!openPage) {
          await new Promise<void>(resolve => { openPage = resolve })
          return resultResponse({ items: [identityAnswer('旧版身份回答')], nextCursor: 'old-page-two' })
        }
        if (cursor === 'old-page-two') return resultResponse({ items: [identityAnswer('本次运行第二页回答')] })
        const offset = Number(cursor || '0')
        if (offset === 60) await new Promise<void>(resolve => { openLastPage = resolve })
        return resultResponse({ items: items.slice(offset, offset + 5), nextCursor: offset === 60 ? '' : String(offset + 5) })
      } finally { inFlight-- }
    })
    vi.stubGlobal('fetch', fetch)
    try {
      await run(() => root.render(React.createElement(HubApp))); await tick()
      await run(() => container.querySelector<HTMLButtonElement>(`[data-report-id="${reportId}"]`)!.click()); await tick()
      expect(reads).toEqual(['report', 'items:'])
      expect(container.querySelector('.progress-count')?.textContent).toContain('65')
      expect(polls.size).toBe(1)
      await run(() => polls.values().next().value?.()); await tick()
      expect(outbound.filter(message => message.op === 'report').map(message => Boolean(message.afterStop))).toEqual([false, false])
      expect(reads).toEqual(['report', 'items:'])
      await run(() => openPage?.())
      for (let i = 0; i < 8 && !deliverState; i++) await tick()
      expect(deliverState).toBeDefined()
      expect(reads).toEqual(['report', 'items:', 'report'])
      expect(outbound.filter(message => message.op === 'items')).toHaveLength(1)
      await run(() => deliverState?.())
      if (nextStatus !== 'ended') {
        await tick()
        if (nextStatus === 'stopping') {
          expect(reads).toEqual(['report', 'items:', 'report'])
          expect(container.textContent).toContain('正在确认程序结束')
          expect(container.textContent).not.toContain('本次运行第二页回答')
        } else {
          expect(reads).toEqual(['report', 'items:', 'report', 'items:old-page-two'])
          expect(container.textContent).toContain('本次运行第二页回答')
          if (nextStatus === 'failed') expect(container.textContent).toContain(statusReadError)
        }
        expect(highestInFlight).toBe(1)
        expect(outbound.some(message => ['start', 'retry', 'judge-item'].includes(message.op ?? ''))).toBe(false)
        return
      }
      for (let i = 0; i < 8 && !openLastPage; i++) await tick()
      expect(reads.slice(0, 3)).toEqual(['report', 'items:', 'report'])
      expect(reads.slice(3)).toEqual(['items:', ...Array.from({ length: 12 }, (_, index) => `items:${(index + 1) * 5}`)])
      expect(highestInFlight).toBe(1)
      expect(container.textContent).toContain('报告已生成，部分请求失败')
      expect(container.textContent).not.toContain('正在收集证据')
      const button = (pattern: RegExp) => Array.from(container.querySelectorAll('button')).find(node => pattern.test(node.textContent?.trim() ?? ''))!
      const judge = () => button(/^人工判为通过$/)
      const retry = () => button(/^补测失败项/)
      expect(openLastPage).toBeDefined()
      expect(judge()?.disabled).toBe(true)
      expect(retry()?.disabled).toBe(true)
      await run(() => { judge()?.click(); retry()?.click() })
      expect(container.textContent).not.toContain('本次回答已读完')
      expect(container.textContent).not.toContain('最终最后一项具体失败')
      await run(() => openLastPage?.()); await tick()
      expect(container.textContent).toContain('已读取65项回答；本次回答已读完')
      expect(container.textContent).toContain('最终身份回答')
      expect(container.textContent).toContain('最终最后一项具体失败')
      expect(container.textContent).not.toContain('旧版身份回答')
      expect(judge()?.disabled).toBe(false)
      expect(retry()?.disabled).toBe(false)
      expect(outbound.some(message => ['start', 'retry', 'judge-item'].includes(message.op ?? ''))).toBe(false)
    } finally { await run(() => { openPage?.(); deliverState?.(); openLastPage?.() }) }
  })
})

describe('检测设置实际读写和预设删除', () => {
  it('展开检测设置时显示安装包现有来源与影响说明', async () => {
    const call = vi.fn(async (op: string) => {
      if (op === 'bank-info') return { upstream_sha: '5322846049ec9c41f93c42f069223a2b73a85281', generated_at: '2026-12-09T00:00:00Z' }
      if (op === 'settings') return settings
      return { items: [] }
    })
    await run(() => root.render(React.createElement(HubSettings, { call, onDirtyChange: () => undefined })))
    await tick()
    const label = [...container.querySelectorAll('summary')]
      .find(summary => summary.textContent === '当前安装包的预设与指纹参考版本')!
    await run(() => label.click())
    const detail = label.closest('details')
    expect(detail?.open).toBe(true)
    expect(detail?.textContent).toContain('上游版本：5322846049ec')
    expect(detail?.textContent).toContain('这是检测工具的内嵌版本。主站账号和调度设置不会因此更改。')
    expect(call.mock.calls.map(([op]) => op)).not.toContain('save-settings')
  })

  it('可保存100并发及7200秒，超出并发范围时保留草稿且不发送保存', async () => {
    const call = vi.fn(async (op: string, params: Record<string, unknown> = {}) => op === 'settings' ? settings : op === 'save-settings' ? { ...params, revision: 2 } : { items: [] })
    await run(() => root.render(React.createElement(HubSettings, { call, onDirtyChange: () => undefined }))); await tick()
    await fill('上游并发', '100'); await fill('任务总时长', '7200')
    await click('保存运行设置')
    expect(call.mock.calls.find(([op]) => op === 'save-settings')?.[1]).toMatchObject({ concurrency: 100, totalTimeoutSeconds: 7200 })
    expect(container.textContent).toContain('运行设置已保存，仅供新任务使用')
    await fill('上游并发', '101'); await click('保存运行设置')
    expect(container.textContent).toContain('上游并发必须为1～100的整数')
    expect(call.mock.calls.filter(([op]) => op === 'save-settings')).toHaveLength(1)
  })
  it('所有分类可展开、预设可删除，新增题保存后出现在回答配置列表', async () => {
    const defs = HUB_KINDS.map((kind, index): HubQuestion => ({ id: kind.value === 'iq' ? 'Q1' : kind.value, title: `${kind.label}预设`, kind: kind.value, enabled: true, order: index * 100, maxScore: kind.value === 'iq' ? 6 : 0, template: '原题正文', parameters: { generator: 'static' }, judge: { type: kind.value === 'iq' ? 'legacy' : 'manual', expectedText: '不叫醒' }, revision: 1 }))
    const presetDefinitions = structuredClone(defs)
    const call = vi.fn(async (op: string, p: Record<string, any> = {}) => {
      if (op === 'bank-info') return { preset_definitions: presetDefinitions, preset_summaries: presetDefinitions.map(({ id, title, kind }) => ({ id, title, kind })) }
      if (op === 'settings') return settings
      if (op === 'questions') return { items: defs.filter(q => q.kind === p.kind).map(({ id, title, kind, enabled, order, revision }) => ({ id, title, kind, enabled, order, revision })) }
      if (op === 'question') return structuredClone(defs.find(q => q.id === p.id))
      if (op === 'delete-question') { const index = defs.findIndex(q => q.id === p.id && q.revision === p.revision); if (index < 0) throw new Error('题目已变化，请重新读取'); defs.splice(index, 1); return { deleted: true } }
      if (op === 'create-question') { defs.push({ ...p.definition, revision: 1 }); return defs[defs.length - 1] }
      if (op === 'save-question') { const index = defs.findIndex(q => q.id === p.definition.id); defs[index] = { ...p.definition, revision: defs[index].revision! + 1 }; return defs[index] }
      return {}
    })
    await run(() => root.render(React.createElement(HubSettings, { call, onDirtyChange: () => undefined })))
    await tick()
    for (const kind of HUB_KINDS) {
      const details = Array.from(container.querySelectorAll<HTMLDetailsElement>('details.hub-category')).find(d => d.querySelector('summary')?.textContent?.startsWith(kind.label))!
      await run(() => { details.open = true; details.dispatchEvent(new Event('toggle')) }); await tick()
      expect(details.textContent).toContain(`${kind.label}预设`)
      const row = details.querySelector('[data-question-id]')!
      await click('删除', row)
      expect(details.textContent).not.toContain(`${kind.label}预设`)
    }
    expect(call.mock.calls.filter(([op]) => op === 'delete-question')).toHaveLength(HUB_KINDS.length)
    expect(defs).toHaveLength(0)
    const presetSelect = () => Array.from(container.querySelectorAll('label')).find(l => l.firstChild?.textContent?.startsWith('安装包预设'))!.querySelector('select')!
    await run(() => { presetSelect().value = 'tools'; presetSelect().dispatchEvent(new Event('change', { bubbles: true })) })
    await click('新增所选预设副本'); await click('保存题目')
    expect(defs[0]).toMatchObject({ id: expect.stringMatching(/^custom:[0-9a-f]{32}$/), kind: 'tools', title: '工具调用预设（副本）' })
    expect(defs.some(q => q.id === 'tools')).toBe(false)
    await run(() => { presetSelect().value = 'Q1'; presetSelect().dispatchEvent(new Event('change', { bubbles: true })) })
    await click('新增所选预设副本'); await click('保存题目')
    expect(defs.find(q => q.title === '推理题预设（副本）')).toMatchObject({ id: expect.stringMatching(/^custom:[0-9a-f]{32}$/), maxScore: 0, judge: { type: 'manual' } })
    expect(defs.some(q => q.id === 'Q1')).toBe(false)
    await click('新增普通题')
    await fill('题目名称', '新建人工题')
    await fill('题干／提示模板', '请回答本次新增问题')
    await click('保存题目')
    const created = call.mock.calls.find(([op, p]) => op === 'create-question' && p?.definition.title === '新建人工题')![1]!.definition
    expect(created).toMatchObject({ id: expect.stringMatching(/^custom:[0-9a-f]{32}$/), title: '新建人工题', template: '请回答本次新增问题', maxScore: 0, judge: { type: 'manual' } })
    expect(container.textContent).toContain('新建人工题')
  })
  it('编辑原题题干自动改人工查看，保存冲突保留稿件并显示具体原因', async () => {
    const q: HubQuestion = { id: 'Q1', kind: 'iq', title: '原安眠药', enabled: true, order: 100, maxScore: 6, template: '原题正文', parameters: { generator: 'static' }, judge: { type: 'legacy', expectedText: '不叫醒' }, revision: 3 }
    const call = vi.fn(async (op: string, p: Record<string, any> = {}) => {
      if (op === 'settings') return settings
      if (op === 'questions') return { items: p.kind === 'iq' ? [q] : [] }
      if (op === 'question') return q
      if (op === 'save-question') throw new Error('这道题已被其他页面修改，请重新读取最新题目再保存；本次没有覆盖原值。')
      return {}
    })
    await run(() => root.render(React.createElement(HubSettings, { call, onDirtyChange: () => undefined }))); await tick()
    await click('编辑')
    expect(container.textContent).toContain('零分时可能将参考答案发给被测模型自评')
    expect(container.textContent).not.toContain('参考答案不会发给被测模型自评')
    const max = Array.from(container.querySelectorAll('label')).find(l => l.textContent?.startsWith('满分'))!.querySelector('input')!
    expect(max.disabled).toBe(true); expect(max.value).toBe('6')
    await fill('题干／提示模板', '改过的新题正文')
    await click('保存题目')
    expect(call.mock.calls.find(([op]) => op === 'save-question')![1]!.definition).toMatchObject({ template: '改过的新题正文', maxScore: 0, judge: { type: 'manual' } })
    expect(container.textContent).toContain('本次没有覆盖原值')
    expect((container.querySelector('[data-testid="hub-question-editor"] textarea') as HTMLTextAreaElement).value).toBe('改过的新题正文')
  })
})

describe('账号预填、模型下拉和实际回答列表', () => {
  it('开页向上游读取所选账号的模型，GPT和Claude采用实际默认ID，显式开始才发检测，0分历史不隐藏', async () => {
    const calls: { op: string; params: Record<string, any> }[] = []
    let persisted = {...settings}; let dropSaveReply = true;
    const now = Date.now(), reportId = 'a'.repeat(32)
    const saved = { reportId, targetId: 'b', accountName: '账号B', groupName: '克劳德', model: 'claude-opus-5-5', status: 'done', processExited: true, createdAtMs: now, summary: { score: 0 } }
    const respond = (data: unknown) => window.dispatchEvent(new MessageEvent('message', { data, source: window, origin: location.origin }))
    const catalog = { workspaceId: 'w', groups: [
      { id: 'gpt', name: 'GPT', accounts: [{ targetId: 'a', accountId: '1', accountName: '账号A', models: 'first,gpt-6.1-sol', protocol: 'chat' }] },
      { id: 'claude', name: '克劳德', accounts: [{ targetId: 'b', accountId: '2', accountName: '账号B', models: 'other,claude-opus-5-5', protocol: 'anthropic' }] },
    ] }
    const server = async (event: MessageEvent) => {
      const m = event.data
      if (m?.kind === 'chanshui.READY') { respond({ kind: 'chanshui.BOOT', v: 1, generation: 1, workspaceId: 'w', visible: true, target: { targetId: 'a', groupId: 'gpt' }, catalog }); return }
      if (m?.kind !== 'chanshui.request') return
      if (!approveFixtureStart(m)) return
      const p = m.params ?? {}; calls.push({ op: m.op, params: p }); let value: unknown = {}
      if (m.op === 'runtime') value = { enabled: true, available: true }
      if (m.op === 'settings') value = persisted
      if (m.op === 'save-settings') {
        expect(p.revision).toBe(persisted.revision)
        persisted = {...p,revision:p.revision+1} as typeof settings
        if (dropSaveReply) {
          dropSaveReply=false
          respond({kind:'chanshui.response',v:1,generation:m.generation,id:m.id,ok:false,error:{message:'夹具模拟写入之后的连接中断'}})
          return
        }
        value=persisted
      }
      if (m.op === 'reports') value = { items: [{ ...saved, accountName: '零分历史账号' }, { ...saved, reportId: 'b'.repeat(32), createdAtMs: now - 3 * 86400000, accountName: '三天前账号' }] }
      if (m.op === 'context') {
        const context = { workspaceId: 'w', targetId: p.targetId, groupId: p.groupId, baseURL: 'https://safe.invalid', protocol: p.targetId === 'a' ? 'chat' : 'anthropic' }
        value = { ...context, accountName: p.targetId === 'a' ? '账号A' : '账号B', groupName: p.targetId === 'a' ? 'GPT' : '克劳德', canRun: true, expectedContext: context }
      }
      // 账号的模型由上游读取回答；名单里的 models 文本不再作为候选。
      if (m.op === 'models') value = { models: p.targetId === 'a' ? ['first', 'gpt-6.1-sol'] : ['other', { id: 'claude-opus-5-5' }] }
      if (m.op === 'start') value = { reportId: p.reportId, accepted: true }
      if (m.op === 'report') value = { ...saved, reportId: p.reportId }
      if (m.op === 'items') value = { items: [{ itemId: 'custom:1', sectionId: 'iq', definition: { id: 'custom:1', title: '本次新增题', kind: 'iq', maxScore: 0, judge: { type: 'manual' } }, prompt: '新增题实际题干', expected: '人工核对', status: 'done', result: { answer: '模型的实际回答', judgment: 'unreviewed' } }] }
      respond({ kind: 'chanshui.response', v: 1, generation: m.generation, id: m.id, ok: true, value })
    }
    window.addEventListener('message', server); cleanup = () => window.removeEventListener('message', server)
    await run(() => root.render(React.createElement(HubApp))); for (let i = 0; i < 6; i++) await tick()
    const modelSelect = () => container.querySelector<HTMLInputElement>('#model')
    expect(modelSelect()?.value).toBe('gpt-6.1-sol')
    expect(calls.some(c => c.op === 'start')).toBe(false)
    expect(container.textContent).toContain('零分历史账号'); expect(container.textContent).not.toContain('三天前账号')
    await run(() => respond({ kind: 'chanshui.OPEN_TARGET', v: 1, generation: 1, target: { targetId: 'b', groupId: 'claude' } })); for (let i = 0; i < 4; i++) await tick()
    expect(modelSelect()?.value).toBe('claude-opus-5-5')
    expect(calls.filter(c => ['targets', 'context', 'models', 'start'].includes(c.op)).map(c => `${c.op}:${c.params.targetId}`)).toEqual(['context:a', 'models:a', 'context:b', 'models:b'])
    const startButton = () => Array.from(container.querySelectorAll('button')).find(b=>b.textContent==='开始检测')!
    const concurrency = () => container.querySelector<HTMLInputElement>('#hub-start-concurrency')!
    expect(concurrency().value).toBe(String(settings.concurrency))
    expect(startButton().disabled).toBe(false)
    await fill('上游并发', '101')
    expect(startButton().disabled).toBe(true)
    expect(Array.from(container.querySelectorAll('button')).find(b=>b.textContent==='保存并发')?.disabled).toBe(true)
    await fill('上游并发','100')
    expect(startButton().disabled).toBe(true)
    await click('保存并发')
    expect(calls.filter(c=>c.op==='save-settings')).toHaveLength(1)
    expect(calls.find(c=>c.op==='save-settings')?.params).toEqual({...settings,concurrency:100})
    expect(container.textContent).toContain('已核对工作区当前并发与本次填写一致')
    expect(startButton().disabled).toBe(false)
    expect(calls.some(c=>c.op==='start')).toBe(false)
    await fill('上游并发','50'); await click('保存并发')
    expect(calls.filter(c=>c.op==='save-settings')).toHaveLength(2)
    expect(calls.filter(c=>c.op==='save-settings')[1].params).toEqual({...settings,concurrency:50,revision:2})
    expect(startButton().disabled).toBe(false)
    await click('开始检测'); for (let i = 0; i < 5; i++) await tick()
    expect(calls.filter(c => c.op === 'start')).toHaveLength(1)
    expect(calls.find(c => c.op === 'start')?.params).toMatchObject({ targetId: 'b', model: 'claude-opus-5-5' })
    expect(container.textContent).toContain('本次新增题'); expect(container.textContent).toContain('模型的实际回答')
    expect(container.textContent).toContain('服务器不再保留这次检测进程')
    expect(calls.filter(c => c.op === 'report').length).toBeLessThanOrEqual(3)
  })
})


describe('原结果卡片的白话展示和未知边界', () => {
  it.each(['unknown', 'contradiction'])('知识%s不显示上下界为有效范围', async status => {
    await run(() => root.render(React.createElement(HubReportSummary, { summary: { knowledge: { status, lower: '2026-01-01', upper: '2026-06-01', observations: [{ date: '2026-01-01', kind: 'know' }], note: '观测记录仍可逐题查看' } } })))
    expect(container.textContent).toContain('无法确认日期范围')
    expect(container.textContent).not.toContain('已知覆盖下界')
    expect(container.textContent).not.toContain('未知或错误上界')
  })
  it('知识range仍显示已确认的观测上下界', async () => {
    await run(() => root.render(React.createElement(HubReportSummary, { summary: { knowledge: { status: 'range', lower: '2026-01-01', upper: '2026-06-01' } } })))
    expect(container.textContent).toContain('已知覆盖下界：2026-01-01')
    expect(container.textContent).toContain('未知或错误上界：2026-06-01')
    expect(container.textContent).not.toContain('无法确认日期范围')
  })
  it('工具、缓存、思维、知识和指纹主要结论无需读取JSON，缺字段不伪造0', async () => {
    const make = (kind: string, evidence: unknown) => ({ itemId: kind, status: 'done', definition: { kind }, result: { evidence } })
    const items = [
      make('tools', { pass: false, reason: '没有确认工具调用结果往返', evidence: { calls: [], roundtrip: false } }),
      make('cache', { pass: null, reason: '上游没有提供缓存读取字段', samples: [{ index: 1, read: 0, read_reported: false, write: 4, input: 7, output: 2 }] }),
      make('thinking', { pass: true, reason: '思维摘要正常回传', think_len: 23, sig_len: 40, thinking_tokens: 80 }),
      make('knowledge', { kind: 'know', reason: '最终答案与正确选项一致' }),
      make('fingerprint_numeric', { compatible: false, usedOutputs: 4, note: '模板已修改，原参考样本不再适用', attribution: { topModel: '不应归因', topProb: 1 } }),
    ]
    await run(() => root.render(React.createElement('div', null, ...items.map(item => React.createElement(HubProbeEvidence, { key: item.itemId, item })))))
    expect(container.textContent).toContain('未通过'); expect(container.textContent).toContain('未经验证')
    expect(container.textContent).toContain('思维摘要正常回传'); expect(container.textContent).toContain('23')
    expect(container.textContent).toContain('知道'); expect(container.textContent).toContain('参考不适用')
    expect(container.textContent).not.toContain('不应归因')
    expect(container.querySelector('table tbody tr')?.children[1].textContent).toBe('—')
    expect(container.textContent).not.toContain('"pass"')
  })
  it('未知适用项显示尚未完成，确认全部为零时可以正确显示0分', async () => {
    const part = { label: '推理表现', applicable: true, known: false, points: 0, max_points: 100, contribution: 0, coefficient: 100 }
    await run(() => root.render(React.createElement(HubReportSummary, { summary: { total: { score: null, max: 100, complete: false, parts: [part] } } })))
    expect(container.textContent).toContain('尚未完成'); expect(container.textContent).toContain('尚未计分')
    expect(container.textContent).not.toContain('0 / 100')
    await run(() => root.render(React.createElement(HubReportSummary, { summary: { total: { score: 0, max: 100, complete: true, parts: [{ ...part, known: true }] } } })))
    expect(container.querySelector('.metric-line strong')?.textContent).toBe('0')
    expect(container.textContent).not.toContain('尚未完成')
  })
})


describe('不适用和未抽到的题目', () => {
  it('活动报告仍显示真实等待状态，旧数据中的字符串跳过结果也不会误显示等待', async () => {
    const base = { itemId: 'tools', definition: { title: '工具检测', kind: 'tools', maxScore: 0, judge: { type: 'manual' } }, prompt: '', expected: '' }
    for (const [status, label] of [['queued', '等待中'], ['running', '检测中']]) {
      await run(() => root.render(React.createElement(HubItemCard, { item: { ...base, status }, reportId: 'a'.repeat(32), reportStatus: 'running', call: async () => ({}) })))
      expect(container.querySelector('details.question > summary')?.textContent).toContain(label)
      expect(container.querySelector('details.question > summary')?.textContent).not.toContain('未完成')
    }
    for (const [judgment, label] of [['not_asked', '本次未提问'], ['not_applicable', '不适用']]) {
      await run(() => root.render(React.createElement(HubItemCard, { item: { ...base, status: 'running', result: { judgment } }, reportId: 'a'.repeat(32), reportStatus: 'interrupted', call: async () => ({}) })))
      expect(container.querySelector('details.question > summary')?.textContent).toContain(label)
      expect(container.textContent).not.toContain('本项正在检测')
    }
  })
  it.each(['cancelled', 'partial', 'interrupted', 'done'])('报告%s后区分未执行和未完成，保留已完成和跳过结果', async reportStatus => {
    const make = (status: string, judgment?: Record<string, unknown>) => ({ itemId: status, definition: { title: '检测项', kind: 'tools', maxScore: 0, judge: { type: 'manual' } }, prompt: '', expected: '', status, result: judgment ? { judgment } : undefined })
    for (const status of ['queued', 'running']) {
      await run(() => root.render(React.createElement(HubItemCard, { item: make(status), reportId: 'a'.repeat(32), reportStatus, call: async () => ({}) })))
      expect(container.querySelector('details.question > summary')?.textContent).toContain(status === 'queued' ? '本次未执行' : '未完成')
      expect(container.textContent).not.toContain('准备中')
      expect(container.textContent).not.toContain('正在检测')
      expect(container.textContent).toContain(status === 'queued' ? '此项未执行' : '此项未完成')
      if (status === 'running') expect(container.textContent).toContain('可能已计费')
    }
    await run(() => root.render(React.createElement(HubItemCard, { item: make('done', { status: 'known' }), reportId: 'a'.repeat(32), reportStatus, call: async () => ({}) })))
    expect(container.querySelector('details.question > summary')?.textContent).toContain('完成')
    expect(container.querySelector('details.question > summary')?.textContent).not.toContain('未完成')
    await run(() => root.render(React.createElement(HubItemCard, { item: { ...make('error'), result: { error: '已保存的具体上游错误' } }, reportId: 'a'.repeat(32), reportStatus, call: async () => ({}) })))
    expect(container.querySelector('details.question > summary')?.textContent).toContain('失败')
    expect(container.textContent).toContain('已保存的具体上游错误')
    for (const [status, label] of [['not_asked', '本次未提问'], ['not_applicable', '不适用']]) {
      await run(() => root.render(React.createElement(HubItemCard, { item: make('queued', { status }), reportId: 'a'.repeat(32), reportStatus, call: async () => ({}) })))
      expect(container.querySelector('details.question > summary')?.textContent).toContain(label)
      expect(container.querySelector('details.question > summary')?.textContent).not.toContain('未完成')
    }
  })
  it('已结束报告的补测题保留上次回答，并且不再显示正在补测', async () => {
    const old = { ...identityAnswer('上一轮已经保存的答案'), status: 'queued' }
    await run(() => root.render(React.createElement(HubItemCard, { item: old, reportId: 'a'.repeat(32), reportStatus: 'running', previous: true, call: async () => ({}) })))
    expect(container.textContent).toContain('正在补测')
    await run(() => root.render(React.createElement(HubItemCard, { item: old, reportId: 'a'.repeat(32), reportStatus: 'interrupted', previous: true, call: async () => ({}) })))
    expect(container.textContent).toContain('上一轮已经保存的答案')
    expect(container.textContent).toContain('下面保留的是上次回答')
    expect(container.textContent).not.toContain('正在补测')
  })
  it('不把不适用/未提问显示成完成检测，也不制造缺证据错误或人工总分', async () => {
    const item = { itemId: 'thinking', definition: { title: '思维摘要', kind: 'thinking', maxScore: 0, judge: { type: 'manual' } }, prompt: '', expected: '', status: 'done', result: { judgment: { status: 'not_applicable', reason: '此项仅适用Claude，本次没有发送请求' } } }
    await run(() => root.render(React.createElement(HubItemCard, { item, reportId: 'a'.repeat(32), call: async () => ({}) })))
    expect(container.querySelector('details.question > summary')?.textContent).toContain('不适用')
    expect(container.textContent).not.toContain('尚无可确认的检测证据')
    const skipped = { ...item, definition: { ...item.definition, kind: 'knowledge' }, result: { judgment: { status: 'not_asked', reason: '本次事件题未抽到，不作为答错' } } }
    await run(() => root.render(React.createElement(HubItemCard, { item: skipped, reportId: 'a'.repeat(32), call: async () => ({}) })))
    expect(container.querySelector('details.question > summary')?.textContent).toContain('本次未提问')
    expect(container.textContent).not.toContain('尚无可确认的检测证据')
    await run(() => root.render(React.createElement(HubReportSummary, { summary: { total: { score: null, complete: true, parts: [{ label: '推理', applicable: false, known: false }] } } })))
    expect(container.querySelector('.metric-line')?.textContent).toContain('本次不计总分')
    expect(container.querySelector('.metric-line')?.textContent).not.toContain('尚未完成')
  })
})

describe('手动运行状态核查', () => {
  const setup = async (initialAvailable = true, initialBusy = false, judgmentKind?: 'cache' | 'identity' | 'custom', withRetryItems = false) => {
    const pendingPolls: Array<{ id: number; run: () => void }> = []
    const realSetTimeout = globalThis.setTimeout.bind(globalThis)
    const realClearTimeout = globalThis.clearTimeout.bind(globalThis)
    let nextTimerId = 0
    vi.spyOn(globalThis, 'setTimeout').mockImplementation((callback, delay, ...args) => {
      if (delay === 2000 && typeof callback === 'function') {
        const id = --nextTimerId
        pendingPolls.push({ id, run: () => callback(...args) })
        return id as unknown as ReturnType<typeof setTimeout>
      }
      return realSetTimeout(callback, delay, ...args)
    })
    vi.spyOn(globalThis, 'clearTimeout').mockImplementation(id => {
      const index = pendingPolls.findIndex(timer => timer.id === id)
      if (index >= 0) pendingPolls.splice(index, 1)
      else realClearTimeout(id)
    })
    let now = Date.now()
    vi.spyOn(Date, 'now').mockImplementation(() => now)
    const state = { phase: judgmentKind ? 'recovered' : 'running', available: initialAvailable, busy: initialBusy, holdNextReport: false, holdNextItems: false, holdCancel: false, holdRuntime: false, retryId: '', dropNextRetry: false }
    let executionPhase: HubPhase | undefined
    const heldReports: Array<(error?: string) => void> = []
    const heldItems: Array<(error?: string) => void> = []
    const heldControls: (() => void)[] = []
    const calls: { op: string; params: Record<string, any> }[] = []
    const acceptedRetries: Record<string, unknown>[] = []
    const aborted: string[] = []
    const heldItemIds: string[] = []
    const base = { reportId: 'c'.repeat(32), targetId: 'a', accountName: '核查账号', groupName: 'GPT', model: 'gpt-6.1-sol', status: 'running', processExited: false, createdAtMs: now }
    if (judgmentKind) vi.stubGlobal('matchMedia', () => ({ matches: true, addEventListener() {}, removeEventListener() {} }))
    const respond = (data: unknown) => window.dispatchEvent(new MessageEvent('message', { data, source: window, origin: location.origin }))
    const catalog = { workspaceId: 'w', groups: [{ id: 'gpt', name: 'GPT', accounts: [{ targetId: 'a', accountId: '1', accountName: '核查账号', models: 'gpt-6.1-sol', protocol: 'chat' }] }] }
    // Replies stay in one React interaction batch, as cached/fast IPC replies
    // can in the browser. A manual check must not rely on pollId changing.
    vi.spyOn(window, 'postMessage').mockImplementation(m => {
      if (m?.kind === 'chanshui.READY') { respond({ kind: 'chanshui.BOOT', v: 1, generation: 1, workspaceId: 'w', visible: true, target: { targetId: 'a', groupId: 'gpt' }, catalog }); return }
      if (m?.kind === 'chanshui.abort') aborted.push(m.id)
      if (m?.kind !== 'chanshui.request') return
      const p = m.params ?? {}; calls.push({ op: m.op, params: p }); let value: unknown = {}
      if (m.op === 'runtime') value = { enabled: true, available: state.available, busy: state.busy, reason: state.available ? '' : '运行状态暂时无法确认，请手动核查', active: state.busy || state.phase === 'recovered' ? null : base }
      if (m.op === 'settings') value = settings
      if (m.op === 'reports') value = { items: [] }
      if (m.op === 'context') { const context = { workspaceId: 'w', targetId: p.targetId, groupId: p.groupId, baseURL: 'https://safe.invalid', protocol: 'chat' }; value = { ...context, canRun: true, expectedContext: context } }
      if (m.op === 'models') value = { models: ['gpt-6.1-sol'] }
      if (m.op === 'items') value = { items: [{ itemId: p.cursor ? 'page-two' : 'page-one', sectionId: 'iq', definition: { title: p.cursor ? '第二页题' : '第一页题', kind: 'iq', maxScore: 0, judge: { type: 'manual' } }, prompt: p.cursor ? '第二页实际题干' : '第一页实际题干', expected: '', status: 'done', result: { answer: (p.reportId !== base.reportId ? '旧报告' : '当前任务') + (p.cursor ? '第二页回答' : '第一页回答'), judgment: 'unreviewed' } }], nextCursor: p.cursor ? '' : 'page-two' }
      if (m.op === 'items' && judgmentKind && p.reportId === base.reportId) value = { items: [judgmentKind === 'cache' ? cacheAnswer : identityAnswer(state.retryId ? '这一轮的身份回答' : '原轮身份回答')] }
      if (m.op === 'items' && withRetryItems && p.reportId === base.reportId) value = { items: [
        identityAnswer('保留的待判定身份回答'),
        { itemId: 'failed-second', sectionId: 'iq', status: 'error', definition: { title: '另一道失败题', kind: 'iq', maxScore: 0, judge: { type: 'manual' } }, prompt: '失败题题干', expected: '', result: { judgment: 'unknown' } },
        { itemId: 'passed', sectionId: 'iq', status: 'done', definition: { title: '已经成功的题', kind: 'iq', maxScore: 0, judge: { type: 'manual' } }, prompt: '成功题题干', expected: '', result: { answer: '保留的成功答案', judgment: 'known' } },
      ] }
      if (m.op === 'report') {
        if (state.phase === 'failed') { respond({ kind: 'chanshui.response', v: 1, generation: m.generation, id: m.id, ok: false, error: { message: '夹具模拟状态读取中断，请重试读取' } }); return }
        const oldReport = p.reportId !== base.reportId
        value = { ...base, reportId: p.reportId, accountName: oldReport ? '已结束旧报告' : base.accountName, status: oldReport || state.phase !== 'running' ? 'done' : 'running', processExited: oldReport || state.phase === 'recovered', executionPhase: oldReport ? undefined : executionPhase, ...(!oldReport && judgmentKind && { retryId: state.retryId, summary: judgmentKind === 'custom' ? { verdict: { ...judgeSummary.verdict, iq: { per_question: [] } } } : judgeSummary }) }
      }
      const reply = { kind: 'chanshui.response', v: 1, generation: m.generation, id: m.id, ok: true, value }
      if (m.op === 'retry') {
        if (state.dropNextRetry) {
          state.dropNextRetry = false
          respond({ ...reply, ok: false, error: { message: '补测请求连接在到达检测服务前断开' } })
          return
        }
        acceptedRetries.push(p)
        state.retryId = p.retryId
      }
      if (m.op === 'report' && state.holdNextReport) { state.holdNextReport = false; heldReports.push(error => respond(error ? { ...reply, ok: false, error: { message: error } } : reply)); return }
      if (m.op === 'items' && state.holdNextItems) { state.holdNextItems = false; heldItemIds.push(m.id); heldItems.push(error => respond(error ? { ...reply, ok: false, error: { message: error } } : reply)); return }
      if (m.op === 'judge-item' || m.op === 'cancel' && state.holdCancel || m.op === 'runtime' && state.holdRuntime) { heldControls.push(() => respond(reply)); return }
      respond(reply)
    })
    await run(() => root.render(React.createElement(HubApp))); await tick()
    const poll = async (elapsed: number) => {
      now += elapsed
      const next = pendingPolls.shift()
      if (!next) throw new Error('Expected one pending report poll')
      await run(next.run); await tick()
    }
    return { reportId: base.reportId, state, calls, acceptedRetries, pendingPolls, poll, respond, heldReports, heldItems, heldItemIds, heldControls, aborted, setExecutionPhase: (phase: HubPhase) => { executionPhase = phase } }
  }

  it.each(['cache', 'identity', 'custom'] as const)('原%s人工判定迟到成功不切回旧报告或重读已经切换的轮次', async kind => {
    const { reportId, state, calls, heldControls } = await setup(true, false, kind)
    const open = async (id: string) => {
      await click('查找更早记录')
      await fill('按报告编号查找', id)
      await click('打开此报告')
    }
    await open(reportId)
    const judge = Array.from(container.querySelectorAll('button')).find(button => button.textContent === '人工判为通过')
    expect(judge?.disabled).toBe(false)
    await click('人工判为通过')
    expect(calls.filter(call => call.op === 'judge-item')).toHaveLength(1)
    expect(heldControls).toHaveLength(1)
    const selected = kind === 'identity' ? 'd'.repeat(32) : reportId
    if (selected !== reportId) await open(selected)
    else { state.retryId = 'next-round'; await click('核查运行状态') }
    const before = calls.length
    await run(heldControls[0]); await tick()
    expect(calls.slice(before).filter(call => call.op === 'report' || call.op === 'items')).toEqual([])
    expect(container.textContent).toContain(selected !== reportId ? '已结束旧报告' : '本站检测报告')
    if (kind === 'custom') expect(container.textContent).toContain('这一轮的身份回答')
  })

  it.each(['收起后重新展开', '重新打开同号报告'])('%s时保留旧回答，但在当前状态及明细确认前禁止人工判定', async entry => {
    const { reportId, state, calls, respond, heldReports, heldItems } = await setup(true, false, 'identity')
    const message = { v: 1, generation: 1 }
    const judge = () => Array.from(container.querySelectorAll('button')).find(button => button.textContent === '人工判为通过')!
    const judgments = () => calls.filter(call => call.op === 'judge-item')
    const readCalls = () => calls.filter(call => call.op === 'report' || call.op === 'items')
    await run(() => respond({ ...message, kind: 'chanshui.OPEN_TARGET', target: { reportId } })); await tick()
    expect(container.textContent).toContain('原轮身份回答')
    const oldButton = judge()
    expect(oldButton.disabled).toBe(false)
    const before = readCalls().length
    if (entry === '收起后重新展开') {
      await run(() => respond({ ...message, kind: 'chanshui.VISIBILITY', visible: false })); await tick()
      expect(readCalls()).toHaveLength(before)
    }
    // Another tab has finished the next round, but this iframe has not seen it.
    state.retryId = 'next-round'
    state.holdNextReport = true
    state.holdNextItems = true
    await run(() => {
      respond(entry === '收起后重新展开'
        ? { ...message, kind: 'chanshui.VISIBILITY', visible: true }
        : { ...message, kind: 'chanshui.OPEN_TARGET', target: { reportId } })
      oldButton.click()
    }); await tick()
    expect(heldReports).toHaveLength(1)
    expect(readCalls().slice(before).map(call => call.op)).toEqual(['report'])
    expect(container.textContent).toContain('原轮身份回答')
    await run(() => judge().click()); await tick()
    expect(judgments()).toEqual([])
    expect(judge().disabled).toBe(true)

    await run(heldReports[0]); await tick()
    expect(heldItems).toHaveLength(1)
    expect(readCalls().slice(before).map(call => call.op)).toEqual(['report', 'items'])
    expect(container.textContent).toContain('原轮身份回答')
    expect(judge().disabled).toBe(true)
    await run(() => judge().click()); await tick()
    expect(judgments()).toEqual([])

    await run(heldItems[0]); await tick()
    expect(container.textContent).toContain('这一轮的身份回答')
    expect(container.textContent).not.toContain('原轮身份回答')
    expect(judge().disabled).toBe(false)
    await run(() => judge().click()); await tick()
    expect(judgments()).toEqual([{ op: 'judge-item', params: { reportId, itemId: 'identity', verdict: 'pass' } }])
  })

  it('重新展开后首次状态读取失败，旧续读入口不能用上次状态读取明细', async () => {
    const { reportId, state, calls, respond, heldReports, heldItems } = await setup(true, false, 'identity')
    const message = { v: 1, generation: 1 }
    const open = () => respond({ ...message, kind: 'chanshui.OPEN_TARGET', target: { reportId } })
    const resume = () => Array.from(container.querySelectorAll('button')).find(button => button.textContent?.trim() === '继续读取回答')!
    await run(open); await tick()
    state.holdNextItems = true
    await run(open); await tick()
    await run(() => heldItems[0]('上次回答读取错误')); await tick()
    expect(resume().disabled).toBe(false)
    const oldResume = resume()
    await run(() => respond({ ...message, kind: 'chanshui.VISIBILITY', visible: false })); await tick()
    state.holdNextReport = true
    const before = calls.length
    await run(() => { respond({ ...message, kind: 'chanshui.VISIBILITY', visible: true }); oldResume.click() }); await tick()
    await run(() => resume().click()); await tick()
    expect(heldReports).toHaveLength(1)
    await run(() => heldReports[0]('当前运行状态读取错误')); await tick()
    expect(calls.slice(before).filter(call => call.op === 'items' || call.op === 'judge-item')).toEqual([])
    expect(container.textContent).toContain('原轮身份回答')
    expect(container.textContent).toContain('当前运行状态读取错误')
    expect(resume().disabled).toBe(true)
    await click('核查运行状态')
    expect(calls.slice(before).filter(call => call.op === 'items').map(call => call.params.reportId)).toEqual([reportId])
    expect(Array.from(container.querySelectorAll('button')).find(button => button.textContent === '人工判为通过')?.disabled).toBe(false)
  })

  const setupRetry = async () => {
    const fixture = await setup(true, false, 'identity', true)
    const { reportId, state, calls, respond } = fixture
    const open = () => respond({ kind: 'chanshui.OPEN_TARGET', v: 1, generation: 1, target: { reportId } })
    const retries = () => calls.filter(call => call.op === 'retry').map(call => call.params)
    const button = (label: string) => {
      const found = Array.from(container.querySelectorAll('button')).find(button => button.textContent?.trim() === label)
      if (!found) throw new Error(`Missing button ${label}`)
      return found
    }
    state.retryId = 'a'.repeat(32)
    await run(open); await tick()
    return { ...fixture, open, retries, button }
  }
  const retainClick = (button: HTMLButtonElement) => {
    // Keep the actual rendered callback, even if React updates the DOM node's handler in place.
    const key = Object.keys(button).find(key => key.startsWith('__reactProps$'))
    const handler = key && (button as unknown as Record<string, { onClick?: () => void }>)[key]?.onClick
    if (!handler) throw new Error('Missing rendered React click handler')
    return handler
  }
  const retryEntries = [
    ['补测此项', ['identity']],
    ['补测失败项（2）', ['identity', 'failed-second']],
  ] as const

  it.each(retryEntries)('同号同版本重读时，旧「%s」回调在等待和读齐后均不能补测', async (label, itemIds) => {
    const { reportId, state, heldReports, heldItems, open, button, retries, acceptedRetries } = await setupRetry()
    const expectedRetryId = state.retryId
    expect(button(label).disabled).toBe(false)
    const oldClick = retainClick(button(label))
    state.holdNextReport = true
    state.holdNextItems = true
    await run(open); await tick()
    expect(heldReports).toHaveLength(1)
    expect(button(label).disabled).toBe(true)
    await run(oldClick); await tick()
    expect(retries()).toEqual([])
    await run(heldReports[0]); await tick()
    expect(heldItems).toHaveLength(1)
    await run(oldClick); await tick()
    expect(retries()).toEqual([])
    await run(heldItems[0]); await tick()
    expect(button(label).disabled).toBe(false)
    await run(oldClick); await tick()
    expect(retries()).toEqual([])
    await click(label)
    expect(retries()).toEqual([{ reportId, retryId: expect.stringMatching(/^[0-9a-f]{32}$/), expectedRetryId, itemIds }])
    expect(acceptedRetries).toEqual(retries())
    expect(container.textContent).toContain('保留的成功答案')
  })

  it.each(retryEntries)('首次请求到达服务前断开，旧「%s」不能确认待确认补测', async (label) => {
    const { reportId, state, heldReports, open, button, retries, acceptedRetries } = await setupRetry()
    const confirmLabel = '用原操作确认补测受理'
    const expectedRetryId = state.retryId
    const oldClick = retainClick(button(label))
    state.dropNextRetry = true
    await click('补测此项')
    expect(container.textContent).toContain('补测请求连接在到达检测服务前断开')
    const [original] = retries()
    expect(retries()).toEqual([{ reportId, retryId: expect.stringMatching(/^[0-9a-f]{32}$/), expectedRetryId, itemIds: ['identity'] }])
    expect(acceptedRetries).toEqual([])
    expect(button('补测此项').disabled).toBe(true)
    expect(button(confirmLabel).disabled).toBe(false)
    await run(oldClick); await tick()
    expect(retries()).toEqual([original])
    expect(acceptedRetries).toEqual([])

    const oldConfirm = retainClick(button(confirmLabel))
    state.holdNextReport = true
    await run(open); await tick()
    expect(heldReports).toHaveLength(1)
    await run(oldConfirm); await tick()
    expect(retries()).toEqual([original])
    await run(heldReports[0]); await tick()
    await run(oldConfirm); await tick()
    expect(retries()).toEqual([original])
    expect(acceptedRetries).toEqual([])
    await click(confirmLabel)
    expect(retries()).toEqual([original, original])
    expect(acceptedRetries).toEqual([original])
  })

  it.each(['停止', '运行核查'])('%s尚无结果时，不能通过当前或刚渲染过的继续读取入口发新页', async action => {
    const { state, calls, heldItems, heldControls } = await setup()
    state.holdNextItems = true
    await click('查看该任务')
    await run(() => heldItems[0]('隔离晚页读取中断')); await tick()
    const buttons = Array.from(container.querySelectorAll('button'))
    const resume = buttons.find(button => button.textContent?.trim() === '继续读取回答')!
    const control = buttons.find(button => button.textContent?.trim() === (action === '停止' ? '停止检测' : '核查运行状态'))!
    expect(resume.disabled).toBe(false)
    if (action === '停止') state.holdCancel = true
    else state.holdRuntime = true
    const before = calls.length
    await run(() => { control.click(); resume.click() }); await tick()
    expect(heldControls).toHaveLength(1)
    expect(calls.slice(before).filter(call => call.op === 'items')).toEqual([])
    expect(resume.disabled).toBe(true)
    await run(heldControls[0]); await tick()
  })

  it.each(['exit-timeout', 'read-errors'])('自动核查因%s停止后，手动核查立即清掉旧阻塞和矛盾提示', async reason => {
    const { state, calls, pendingPolls, poll } = await setup()
    await click('查看该任务')
    if (reason === 'exit-timeout') {
      state.phase = 'waiting'
      await poll(2000)
      await poll(16001)
      expect(container.textContent).toContain('无法确认检测程序已退出')
    } else {
      state.phase = 'failed'
      await poll(2000); await poll(2000); await poll(2000)
      expect(container.textContent).toContain('已停止自动读取')
    }
    expect(pendingPolls).toHaveLength(0)
    const before = calls.length
    state.phase = 'recovered'
    await click('核查运行状态')
    expect(container.textContent).toContain('本次检测程序已结束，服务器不再保留这次检测进程')
    expect(container.textContent).not.toContain('无法确认检测程序已退出')
    expect(container.textContent).not.toContain('连续三次无法读取')
    expect(container.textContent).not.toContain('当前任务：')
    expect(calls.slice(before).filter(c => c.op === 'report')).toHaveLength(1)
    expect(pendingPolls).toHaveLength(1) // 已结束的报告只保留顶部runtime循环
    await click('新建检测')
    expect(Array.from(container.querySelectorAll('button')).find(b => b.textContent?.trim() === '开始检测')?.disabled).toBe(false)
    expect(calls.some(c => c.op === 'start')).toBe(false)
  })
  it('其他工作区任务执行中可提交等待，核查结束后恢复直接开始且不重复调用模型', async () => {
    const { state, calls, pendingPolls } = await setup(true, true)
    expect(container.textContent).toContain('当前已有检测正在执行')
    expect(Array.from(container.querySelectorAll('button')).find(b => b.textContent?.trim() === '加入等待队列')?.disabled).toBe(false)
    expect(pendingPolls).toHaveLength(1)
    state.busy = false; state.phase = 'recovered'
    await click('核查运行状态')
    expect(container.textContent).not.toContain('当前已有检测正在执行')
    expect(Array.from(container.querySelectorAll('button')).find(b => b.textContent?.trim() === '开始检测')?.disabled).toBe(false)
    expect(pendingPolls).toHaveLength(1) // 一个静态页runtime循环，不再轮询结束报告
    expect(calls.some(c => c.op === 'start')).toBe(false)
  })

  it('只有runtime返回active=null、没有选中报告时，也清除旧任务而不再调用模型', async () => {
    const { state, calls, respond } = await setup(false)
    expect(container.textContent).toContain('当前任务：')
    await run(() => respond({ kind: 'chanshui.VISIBILITY', v: 1, generation: 1, visible: false }))
    const before = calls.length
    state.phase = 'recovered'; state.available = true
    // 收起时不发状态请求；重开恢复唯一 runtime 循环。
    await click('核查运行状态')
    expect(calls).toHaveLength(before)
    await run(() => respond({ kind: 'chanshui.VISIBILITY', v: 1, generation: 1, visible: true })); await tick()
    expect(container.textContent).not.toContain('当前任务：')
    expect(Array.from(container.querySelectorAll('button')).find(b => b.textContent?.trim() === '开始检测')?.disabled).toBe(false)
    expect(calls.slice(before).filter(c => c.op === 'runtime')).toHaveLength(1)
    expect(calls.slice(before).some(c => c.op === 'report' || c.op === 'start' || c.op === 'models')).toBe(false)
    expect(calls.some(c => c.op === 'start')).toBe(false)
  })

  it('查看已结束旧报告不会清除另一个仍在执行的任务', async () => {
    const { calls } = await setup()
    await click('查找更早记录')
    await fill('按报告编号查找', 'd'.repeat(32))
    await click('打开此报告')
    expect(container.textContent).toContain('已结束旧报告')
    expect(container.textContent).toContain('当前任务：核查账号')
    await click('新建检测')
    expect(Array.from(container.querySelectorAll('button')).find(b => b.textContent?.trim() === '加入等待队列')?.disabled).toBe(false)
    expect(calls.some(c => c.op === 'start')).toBe(false)
  })

  it('手动确认退出后，较早的轮询迟到回复不能恢复旧任务或重新启动自动读取', async () => {
    const { state, calls, pendingPolls, poll, heldReports } = await setup()
    await click('查看该任务')
    state.holdNextReport = true
    await poll(2000)
    expect(heldReports).toHaveLength(1)
    state.phase = 'recovered'
    await click('核查运行状态')
    expect(container.textContent).toContain('服务器不再保留这次检测进程')
    await run(heldReports[0]); await tick()
    expect(container.textContent).toContain('服务器不再保留这次检测进程')
    expect(container.textContent).not.toContain('当前任务：')
    expect(pendingPolls).toHaveLength(1) // 一个静态页runtime循环，不再轮询结束报告
    expect(calls.some(c => c.op === 'start')).toBe(false)
  })

  it('连续读取自动覆盖全部批次，换报告后旧任务迟到成功不能写回新报告', async () => {
    const { state, heldItems } = await setup()
    state.holdNextItems = true
    await click('查看该任务')
    expect(heldItems).toHaveLength(1)
    await click('查找更早记录')
    await fill('按报告编号查找', 'd'.repeat(32))
    await click('打开此报告')
    expect(container.textContent).toContain('旧报告第一页回答')
    expect(container.textContent).toContain('旧报告第二页回答')
    expect(container.textContent).not.toContain('下一页回答')
    await run(() => heldItems[0]()); await tick()
    expect(container.textContent).toContain('旧报告第二页回答')
    expect(container.textContent).not.toContain('当前任务第一页回答')
  })

  it.each(['saving_end', 'saving_cancel', 'stopping', 'paused', 'unknown'] as const)('状态进入 %s 后取消本报告明细，不接收迟到页或继续翻页', async phase => {
    const { state, poll, setExecutionPhase, heldItems, heldItemIds, aborted, calls } = await setup()
    state.holdNextItems = true
    await click('查看该任务')
    expect(heldItems).toHaveLength(1)
    setExecutionPhase(phase)
    await poll(2000)
    expect(aborted).toContain(heldItemIds[0])
    await run(() => heldItems[0]()); await tick()
    expect(calls.filter(call => call.op === 'report')).toHaveLength(2)
    expect(calls.filter(call => call.op === 'items')).toHaveLength(1)
    expect(calls.some(call => ['cancel', 'start', 'retry'].includes(call.op))).toBe(false)
    expect(container.textContent).not.toContain('当前任务第一页回答')
    expect(container.textContent).not.toContain('正在读取本次报告的题目与回答')
    expect(container.textContent).not.toContain('正在收集证据')
  })

  it('换报告后旧任务迟到错误和finally不能污染新报告或提前结束加载', async () => {
    const { state, heldItems } = await setup()
    state.holdNextItems = true
    await click('查看该任务')
    await click('查找更早记录')
    await fill('按报告编号查找', 'd'.repeat(32))
    state.holdNextItems = true
    await click('打开此报告')
    expect(heldItems).toHaveLength(2)
    expect(container.textContent).toContain('正在读取本次报告的题目与回答')
    await run(() => heldItems[0]('旧任务读取失败，不应显示在新报告')); await tick()
    expect(container.textContent).not.toContain('旧任务读取失败')
    expect(container.textContent).toContain('正在读取本次报告的题目与回答')
    await run(() => heldItems[1]()); await tick()
    expect(container.textContent).toContain('旧报告第二页回答')
    expect(container.textContent).not.toContain('正在读取本次报告的题目与回答')
  })
})
