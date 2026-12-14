// @vitest-environment jsdom
import { createRequire } from 'node:module'
import path from 'node:path'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import HubApp, { HubItemCard } from '../../chanshui/web/components/HubApp'
import {RetryPolicy} from '../../chanshui/web/components/HubUsage'
import HubReportContent from '../../chanshui/web/components/HubReportContent'
import { I18nProvider, translate, type Lang } from '../../chanshui/web/lib/i18n'
import { detailedRestorationItems, restorationItems, restorationReport, restorationSettings } from './fixtures/chanshui-report-restoration'
import type { HubItem, HubReport } from '../../chanshui/web/lib/hub-types'
import { hubReportView, newItemRead, readReportItems, reportError, reportVersion } from '../../chanshui/web/lib/hub-report-view'
import { HUB_SCORING_VERSION, HUB_SCORING_VERSION_V12, HUB_SCORING_VERSION_V13, HUB_SCORING_VERSION_V14 } from '../../chanshui/web/lib/report-view'

const require = createRequire(path.resolve(process.cwd(), '../chanshui/web/package.json'))
const React = require('react'), { createRoot } = require('react-dom/client')
let root: ReturnType<typeof createRoot>, container: HTMLDivElement, dispose: (() => void) | undefined
const act = async (fn: () => unknown = () => undefined) => { await React.act(async () => { await fn(); await new Promise(r => setTimeout(r, 0)) }) }
const settle = async () => { for (let i = 0; i < 8; i++) await act() }
const click = async (text: string) => {
  const button = [...container.querySelectorAll('button')].find(b => b.textContent?.includes(text))
  expect(button, `缺少按钮：${text}`).toBeTruthy(); await act(() => button!.click()); await settle()
}
beforeEach(() => {
  vi.stubGlobal('React', React); vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
  vi.stubGlobal('matchMedia', () => ({ matches: true, addEventListener() {}, removeEventListener() {} }))
  vi.stubGlobal('requestAnimationFrame', () => 0); vi.stubGlobal('cancelAnimationFrame', () => undefined)
  container = document.createElement('div'); document.body.append(container); root = createRoot(container)
})
afterEach(async () => { await act(() => root.unmount()); dispose?.(); dispose = undefined; container.remove(); vi.restoreAllMocks(); vi.unstubAllGlobals() })

async function openReport(report: HubReport = restorationReport(), items: HubItem[] = restorationItems(), failCursor = '', history: HubReport[] = [report], hold?: { cursor: string; used?: boolean; fail?: () => void }, retryFailure?: { once?: boolean; reply?: (params: Record<string, any>, send: (value?:unknown,error?:unknown) => void) => void }) {
  const calls: { op: string; params: Record<string, any> }[] = []
  let failed = false
  const respond = (data: unknown) => window.dispatchEvent(new MessageEvent('message', { data, source: window, origin: location.origin }))
  const server = (event: MessageEvent) => {
    const m = event.data
    if (m?.kind === 'chanshui.READY') { respond({ kind: 'chanshui.BOOT', v: 1, generation: 1, workspaceId: 'workspace-a', target: {}, visible: true }); return }
    if (m?.kind !== 'chanshui.request') return
    calls.push({ op: m.op, params: m.params }); let value: unknown = {}
    if (m.op === 'runtime') value = { enabled: true, available: true, active: null }
    if (m.op === 'settings') value = restorationSettings
    if (m.op === 'targets') value = { items: [] }
    if (m.op === 'reports') value = { items: history }
    if (m.op === 'report') value = report
    if (m.op === 'retry' && retryFailure?.reply) {
      retryFailure.reply(m.params, (value,error) => respond({kind:'chanshui.response', v:1,generation:1,id:m.id,ok:!error,value,error}))
      return
    }
    if (m.op === 'retry' && retryFailure?.once) {
      retryFailure.once = false; report.status = 'running'; report.processExited = false
      respond({ kind: 'chanshui.response', v: 1, generation: 1, id: m.id, ok: false, error: { status: 503, message: '受理返回丢失' } }); return
    }
    if (m.op === 'items') {
      if (hold && !hold.used && m.params.cursor === hold.cursor) {
        hold.used = true
        hold.fail = () => respond({ kind: 'chanshui.response', v: 1, generation: 1, id: m.id, ok: false, error: { message: '收起期间第2批读取失败，请重试读取。' } })
        return
      }
      if (failCursor && m.params.cursor === failCursor && !failed) {
        failed = true; respond({ kind: 'chanshui.response', v: 1, generation: 1, id: m.id, ok: false, error: { message: '磁盘查询暂时被占用，请重试读取' } }); return
      }
      const n = Number(m.params.cursor || 0)
      value = { items: items.slice(n, n + 5), ...(n + 5 < items.length ? { nextCursor: String(n + 5) } : {}) }
    }
    respond({ kind: 'chanshui.response', v: 1, generation: 1, id: m.id, ok: true, value })
  }
  window.addEventListener('message', server); dispose = () => window.removeEventListener('message', server)
  await act(() => root.render(React.createElement(HubApp))); await settle(); await click(report.accountName)
  return calls
}

describe('V15 保存结果和补测入口', () => {
  it.each([
    { score: 76, joint: 'pass', badge: /视频专项\s*2\s*\/\s*2/ },
    { score: null, joint: 'fail', badge: /视频专项\s*1\s*\/\s*2/ },
    { score: 76, joint: 'unknown', badge: /视频专项.*未确认/ },
  ])('视频独立显示在原分数旁并保留历史结论 ($score, $joint)', async ({ score, joint, badge }) => {
    const kind = 'astra_video'
    const astraVideo = { read: 'pass', joint }
    const parts = score === null ? [] : [{ key: 'iq', label: '推理', applicable: true, known: true, points: score, max_points: 100, coefficient: 100, contribution: score }]
    const total = { score, complete: true, max: 100, parts, reason: '' }
    const verdict = { scoring_version: '2026-12-13-v15-hub', total }
    const report = restorationReport({
      model: 'gpt-6.3-astra', status: joint === 'unknown' ? 'partial' : 'done', executionPhase: 'ended', finishConfirmed: true,
      summary: { totalScore: score, total, verdict, astraVideo },
    })
    const item: HubItem = {
      itemId: kind, sectionId: kind, status: joint === 'unknown' ? 'error' : 'done', attempts: 2,
      prompt: '按短音次数写出数字', expected: '72 19 38 46',
      definition: { ...restorationItems(1)[0].definition, id: kind, kind, title: '视频专项', maxScore: 0, judge: { type: kind } },
      result: { answer: joint === 'fail' ? '19 72 38 46' : '72 19 38 46',
        judgment: { status: joint === 'unknown' ? 'unknown' : 'reference' },
        evidence: { ...astraVideo, visualSegments: 4, audioSegments: joint === 'unknown' ? 2 : 4, reads: [] },
      },
    }
    const requests = await openReport(report, score === null ? [item] : [...restorationItems(1), item])
    const hero = container.querySelector('.score-hero')!
    expect(hero.textContent).toContain(score === null ? '本次不计总分' : '76/100')
    expect((score === null ? hero : hero.querySelector('.sh-body'))?.textContent).toMatch(badge)
    expect(container.querySelector('.hist-item[data-report-id]')?.textContent).toMatch(badge)
    if (joint === 'unknown') expect(hero.textContent).not.toMatch(/视频专项\s*\d\s*\/\s*2/)
    if (joint !== 'pass') expect(container.textContent).not.toContain('已读取的项目没有未通过或验证失败记录')
    expect(requests.some(({ op }) => ['start', 'retry', 'start-batch'].includes(op))).toBe(false)
  })

  async function render(kind: HubItem['definition']['kind'], evidence: Record<string, unknown>, options: {
    status?: string, judgment?: string, points?: number, max?: number, verdict?: Record<string, unknown>, attempts?: number, lang?: Lang,
  } = {}) {
    const {status='done', judgment='reference', points=1, max=1, attempts=1} = options
    const part = {key:kind === 'fingerprint_numeric' ? 'fingerprint' : kind,label:kind,known:judgment!=='unknown',applicable:true,
      points,max_points:max,coefficient:100,contribution:Math.round(points*100/max)}
    const unscored = kind === 'token_inflation' || judgment === 'not_applicable'
    const total = {score:unscored ? null : part.contribution, max:100, complete:part.known, parts:unscored ? [] : [part], reason:''}
    const verdict = {scoring_version:'2026-12-13-v15-hub',total,...options.verdict}
    const report = restorationReport({model:'gpt-6.3-astra',status,summary:{totalScore:total.score,total,verdict}})
    const item:HubItem = {itemId:kind,sectionId:kind,status:'done',attempts,prompt:'',expected:'',
      definition:{...restorationItems(1)[0].definition,id:kind,kind,title:kind,template:'{{sample}}'},
      result:{judgment:{status:judgment},evidence}}
    if (kind === 'injection') item.usableInjectionPoints = 2
    const onRetry = vi.fn()
    const content=React.createElement(HubReportContent,{report,items:[item],complete:true,itemsReadVersion:reportVersion(report),
      call:vi.fn().mockResolvedValue({}),onRetry,readHold:false,retryHold:false,onRefresh:vi.fn()})
    await act(()=>root.render(options.lang ? React.createElement(I18nProvider,{fixedLang:options.lang},content) : content))
    return onRetry
  }
  const gptChecks = () => [...container.querySelectorAll('.hub-special-results .check-item')].map(x=>x.textContent)
  const wire = {name:'responses_wire',title:'Responses 原生协议',status:200,pass:true}
  const strict = {name:'param_strictness',title:'参数边界校验',status:429,pass:false,skipped:true,detail:'HTTP 429，上游限流'}
  const effort = {name:'reasoning_effort',title:'推理参数支持',status:400,pass:true}
  const tier = {name:'service_tier',title:'服务档位回显',soft:true,pass:true}
  const encrypted = {name:'encrypted_reasoning',title:'加密推理块支持',soft:true,pass:false}
  it.each(['zh','zh-Hant','en','ko','ja','ru'] as const)('%s 显示已保存协议和诊断分，保留公开截止日期及限制', async lang => {
    await render('gpt_official',{status:'official',summary:'核心协议检查通过 3/3。符合 Responses 协议特征，通过也不能验明型号。',
      checks:[wire,{...strict,status:400,pass:true,skipped:false,detail:''},effort,tier,encrypted]}, {
      lang,points:3,max:3,verdict:{channel:{score:98,max:100},capability:{score:88,max:100},
        knowledge:{status:'unknown',rows:[],boundary_review:{method:'cross_year',status:'unconfirmed',reason:'no_anchor'}}},
    })
    const details=container.querySelector('.hub-special-results')?.textContent
    expect(details).toContain(translate(lang,'GPT 协议核对'))
    expect(details).toContain(translate(lang,'核心协议检查通过 {n}/{total}。',{n:3,total:3}))
    expect(gptChecks()[0]).toContain(translate(lang,'Responses 原生协议'))
    const channels=container.querySelector('.sh-channel')?.textContent
    expect(channels).toContain(translate(lang,'渠道表现')+'98 / 100')
    expect(channels).toContain(translate(lang,'能力实测')+'88 / 100')
    const date=container.querySelector('[data-testid="knowledge-date-comparison"]')?.textContent
    expect(date).toContain('GPT-6.3 Astra')
    expect(date).toContain('2026-05-18')
    expect(date).toContain(translate(lang,'6.3 和 6.2 Astra 公开知识截止日期相同。这些题反映本轮回答，无法据此区分两款型号或推算训练完成时间。'))
    expect([details,date,channels].join(' ')).not.toMatch(/\{(?:model|date|n|total)\}/)
    if (lang!=='zh') expect([details,date,channels].join(' ')).not.toMatch(/公开知识|渠道表现|核心协议检查通过|原生协议/)
  })
  it('保留已获分、五项协议结果与失败原因，补测只提交本项', async () => {
    const retry = await render('gpt_official',{checks:[wire,strict,effort,tier,encrypted],status:'unknown',
      summary:'核心协议检查通过 2/3。部分检查未完成，已保留通过项。请核对各项提示，可补测本项。'},
      {judgment:'unknown',points:2,max:3,status:'partial',verdict:{channel:{score:67,max:100}}})
    expect(gptChecks()).toEqual(['Responses 原生协议通过','参数边界校验验证失败','推理参数支持通过','服务档位回显仅供参考','加密推理块支持仅供参考'])
    expect(container.querySelector('.hub-special-results')?.textContent).toContain('2 / 3')
    expect(container.querySelector('.hub-special-results')?.textContent).toContain('HTTP 429，上游限流')
    expect(container.querySelector('.sh-channel')?.textContent).toContain('渠道表现67 / 100')
    const button = container.querySelector<HTMLButtonElement>('details[data-item-id="gpt_official"] button')!
    expect(button.textContent).toBe('补测此项')
    await act(()=>button.click())
    expect(retry).toHaveBeenCalledWith(['gpt_official'])
  })
  it('附加请求失败可补测，三项核心检查仍保留原得分', async () => {
    await render('gpt_official',{status:'official',summary:'核心协议检查通过 3/3。符合 Responses 协议特征，通过也不能验明型号。',
      checks:[wire,{...strict,status:400,pass:true,skipped:false,detail:''},effort,tier,{...encrypted,skipped:true,status:429,detail:'附加检查遇到 429'}]},
      {judgment:'unknown',points:3,max:3,status:'partial'})
    expect(gptChecks().at(-1)).toBe('加密推理块支持验证失败')
    const card=container.querySelector('.hub-special-results')
    expect(card?.textContent).toContain('3 / 3')
    expect(card?.textContent).toContain('部分附加请求未完成')
    expect(container.querySelector('[data-item-id="gpt_official"] button')?.textContent).toBe('补测此项')
  })
  it.each([404,405])('明确选 Responses 且 HTTP %i 只判主检查失败，其他项不适用', async code => {
    await render('gpt_official',{status:'unofficial',summary:'所选 Responses 接口未开放，主检查失败，其余依赖项未发送。请核对账号接口。',
      checks:[{...wire,status:code,pass:false},...[strict,effort,tier,encrypted].map(c=>({...c,pass:false,skipped:true,not_applicable:true}))]},
      {points:0,verdict:{channel:{score:0,max:100}}})
    expect(gptChecks()[0]).toBe('Responses 原生协议未通过')
    expect(gptChecks().filter(x=>x?.endsWith('不适用'))).toHaveLength(4)
    expect(container.querySelector('.hub-special-results')?.textContent).toContain('0 / 1')
    expect(container.querySelector('.sh-channel')?.textContent).toContain('渠道表现0 / 100')
    expect(container.querySelector('[data-item-id="gpt_official"] button')).toBeNull()
  })
  it('不适用时说明未发送，没有得分、通过或补测', async () => {
    await render('gpt_official',{status:'not_applicable',summary:'当前型号或协议不适用，没有发送这项请求。'},
      {judgment:'not_applicable',attempts:0})
    expect(container.querySelector('.hub-special-results')?.textContent).toContain('当前型号或协议不适用，没有发送这项请求。')
    expect(container.querySelector('.hub-special-results')?.textContent).not.toMatch(/本项得分|检查通过/)
    expect(container.querySelector('[data-item-id="gpt_official"] button')).toBeNull()
    expect(container.querySelector('.score-hero')?.textContent).toContain('本次不计总分')
    expect(container.querySelector('.timeline .probe-neutral')?.textContent).toContain('不适用')
    expect(container.querySelector('.timeline .probe-done')).toBeNull()
  })
  it('只有能力分时显示保存的低分提醒，停止后不发布诊断分', async () => {
    const verdict={capability:{score:29,max:100,low_alert:true}}
    await render('iq',{}, {points:29,max:100,verdict})
    expect(container.querySelector('.sh-channel')?.textContent).toContain('能力实测29 / 100')
    expect(container.querySelector('.sh-channel')?.textContent).not.toContain('渠道表现')
    expect(container.textContent).toContain('推理得分较低，数字指纹也未确认，请复测。')
    await render('iq',{}, {points:29,max:100,verdict,status:'cancelled'})
    expect(container.querySelector('.score-hero')?.textContent).toContain('本轮不公布最终分')
    expect(container.querySelector('.sh-channel')).toBeNull()
  })
  it('数字候选、异常组和行为参考分开展示，不给高概率偏离盖假章', async () => {
    const other='gpt-6.2-astra'
    await render('fingerprint_numeric',{basis:'numeric',match_state:'unconfirmed',top_model:other,top_prob:.9998,
      used_outputs:6,requests:7,groups:[{top_model:other,top_prob:.9998,valid:true},{valid:false,top_prob:null}],
      results:[{model:other,probability:.9998},{model:'gpt-6.3-astra',probability:.0002}],
      behavioral_top3:[{modelId:'behavior-name',similarity:.78}],note:'部分数字序列与库内语言模型的回答形态不符，异常组没有排名，本轮未确认。'},
      {judgment:'unknown',points:0,max:10})
    const card=container.querySelector('.model-claim')?.closest('section')!
    expect(card.textContent).toContain('所选型号gpt-6.3-astra首选候选gpt-6.2-astra')
    expect(card.textContent).toContain('型号未确认')
    expect(card.textContent).toContain('有效样本 6 / 9')
    expect(card.querySelectorAll('.candidate')).toHaveLength(2)
    expect(card.querySelector('tbody tr:last-child')?.textContent).toBe('第 2 组暂无有效排名—')
    expect(card.textContent).toContain('行为相似度只供参考，不参与数字排名和计分。')
    expect(card.textContent).toContain('behavior-name')
    expect(card.querySelector('.fake-seal')).toBeNull()
    expect(card.textContent).not.toMatch(/实际|NaN|100\.0%/)
  })
  it.each([
    [.89999, '<90%', 'unconfirmed'], [.9, '90.0%', 'match'],
    [.9986268097573046, '<99.9%', 'unconfirmed'], [.999, '99.9%', 'mismatch'],
    [.9998, '>99.9%', 'mismatch'],
  ] as const)('候选与分组的概率 %s 不舍入越过判定门槛', async (probability, label, state) => {
    const model = probability <= .9 ? 'gpt-6.3-astra' : 'gpt-6.2-astra'
    await render('fingerprint_numeric', {basis:'numeric', match_state:state, top_model:model, top_prob:probability,
      used_outputs:3, requests:3, groups:[{top_model:model, top_prob:probability, valid:true}],
      results:[{model, probability}]}, {judgment:state === 'unconfirmed' ? 'unknown' : 'known', points:state === 'match' ? 10 : 0, max:10})
    const card = container.querySelector('.model-claim')?.closest('section')!
    expect(card.querySelector('.candidate b')?.textContent).toBe(label)
    expect(card.querySelector('tbody tr td:last-child')?.textContent).toBe(label)
    expect(card.querySelector('.basis-chip')?.textContent).toBe(
      state === 'match' ? '数字指纹吻合' : state === 'mismatch' ? '数字指纹明显偏离' : '型号未确认')
  })
  it.each([4,5])('按实际 %i 轮显示未拆分思考和缺失用量，不套用旧三轮结论', async n => {
    const rounds=['anchor','generate','echo','payload','confirm'].slice(0,n).map((role,i)=>({
      role,index:i+1,reported_input:125,reported_output:45,input_reported:true,output_reported:i!==2,reasoning_unattributed:i===1,
      error:i===4?'复核未收到用量':'',
    }))
    await render('token_inflation',{method:'multiturn_conservation_v2',status:'normal',rounds,
      payload_status:'normal',echo_status:'unattributed_reasoning',payload_expected_input:80,payload_reported_delta:78,input_inflation_pct:-2.5})
    const card=container.querySelector('.inflation-card')!
    expect(card.querySelectorAll('tbody tr')).toHaveLength(n)
    expect(card.querySelector('tbody tr:nth-child(3) td:nth-child(4)')?.textContent).toBe('—')
    expect(card.textContent).toContain('含未拆分思考')
    expect(card.textContent).toContain('部分用量无法核实')
    expect(container.querySelector('.timeline .probe-neutral')?.textContent).toContain('需核实')
    expect(container.querySelector('[aria-label="未通过或需要核实的项目"]')?.textContent).not.toContain('没有未通过')
    expect(card.textContent).not.toMatch(/连续 3 轮|未发现掺水迹象/)
    if(n===5) expect(card.querySelector('tbody')?.textContent).toContain('复核未收到用量')
  })
  it.each([true,false])('GPT 门槛核对可靠性 %s 均保留两次原始测量与独立扫描点', async reliable => {
    await render('injection',{mode:reliable?'visible_injection':'',reliable:true,slope:.5,inj:reliable?2034:101,score:8,
      points:[{n:1,total:102,input:102},{n:1599,total:901,input:901}],
      threshold_probe:{reliable,note:reliable?'门槛结果':'本轮未命中缓存',points:[{n:50,input:2034,total:2034}]}})
    expect(container.textContent).toContain('GPT 缓存门槛核对')
    expect(container.textContent).toContain('两次请求明细与算式')
    expect(container.textContent).toContain('查看缓存门槛测量记录（1 个测量点）')
    expect(container.textContent).not.toMatch(/这是Claude专项|截距约 2,034/)
    expect(container.textContent).toContain(reliable?'原两次测量仍供前缀对照':'仍按原两次测量估算')
  })
})

describe('原版报告恢复的业务回归', () => {
  it.each([
    ['inflated', 488.6, 12.6, '高 488.6%', '高 12.6%'],
    ['normal', -60, 0, '低 60.0%', '与估算相同'],
    ['elevated', 23, null, '高 23.0%', '差异无法计算'],
  ] as const)('历史 Token 结果展示有符号差异，状态 %s 保留在原始证据', async (status, input, output, inputText, outputText) => {
    const [item] = restorationItems(1)
    const evidence = {
      status, reason: '存在明显 token 膨胀（暂不计分）。', formula: '不同分词器约有 ±15% 误差',
      total_reported_input: 17846, total_estimated_input: 3032,
      total_reported_output: 130, total_estimated_output: 100,
      input_inflation_pct: input, output_inflation_pct: output, delta_input_inflation_pct: 139.5,
      rounds: [{ index: 1, range: '10–100', estimated_input: 33, reported_input: 3048, input_reported: true,
        cache_read: 480, cache_write: 2567, input_inflation_pct: input, estimated_output: 10, reported_output: 13,
        output_reported: true, output_inflation_pct: output, thinking_tokens: 4, hidden_reasoning: true }],
    }
    item.itemId = 'token_inflation'
    item.definition = { ...item.definition, kind: 'token_inflation', title: 'Token 膨胀检测' }
    item.result = { evidence, judgment: { status: 'reference' } }
    const report = restorationReport()
    report.summary.verdict = { ...report.summary.verdict, token_inflation: evidence }
    const original = JSON.stringify({report, item})
    await openReport(report, [item])
    const card = container.querySelector('.inflation-card')!
    expect(card.querySelector('h3')?.textContent).toBe('Token 用量对比')
    expect(card.querySelector('.inflation-kpis')?.textContent).toContain('+139.5%')
    expect(card.querySelector('.inflation-kpis strong.bad, .inflation-pct.is-bad')).toBeNull()
    expect(card.textContent).toContain(inputText)
    expect(card.textContent).toContain(outputText)
    expect(card.textContent).toContain('隐藏思考')
    const visible = [...card.querySelectorAll('h3, p')].map(node => node.textContent).join(' ')
    expect(visible).not.toMatch(/明显.*膨胀|正常分词误差|±15%/)
    expect(container.querySelector('.score-hero')?.textContent).not.toContain('Token 计量明显膨胀')
    expect(container.querySelector('details[data-item-id="token_inflation"] > summary')?.textContent).toContain('Token 用量对比')
    expect(container.querySelector('.timeline')?.textContent).toContain('Token 用量对比')
    expect(JSON.stringify({report, item})).toBe(original)
  })

  it('按已存的不适用状态隐藏错配专项，保留实际发过的识图结果', async () => {
    const [channel, vision] = restorationItems(2)
    channel.itemId = 'deepseek_official'
    channel.definition = { ...channel.definition, kind: 'deepseek_official', title: 'DeepSeek 隔离错配项' }
    channel.result = { evidence: { status: 'not_applicable' }, judgment: { status: 'not_applicable' } }
    vision.itemId = 'vision'
    vision.definition = { ...vision.definition, kind: 'vision', title: '真实识图不支持回包' }
    vision.result = { error: '上游明确不支持该识图请求', judgment: { status: 'not_applicable' } }
    const report = restorationReport()
    const items = [channel, vision]
    const view = hubReportView(report, items, true)
    expect(view.groups.vision?.[0].result?.error).toBe('上游明确不支持该识图请求')
    expect(view.probes.some(probe => probe.id === 'vision')).toBe(true)
    expect(view.probes.some(probe => probe.id === 'deepseek_official')).toBe(false)
    expect(view.groups.deepseek_official).toBeUndefined()
    expect(view.verdict.deepseek_official).toBeFalsy()
    expect(view.verdict.total?.score).toBe(66)
    await openReport(report, items)
    expect(container.textContent).not.toContain('DeepSeek 隔离错配项')
    expect(container.textContent).not.toContain('DeepSeek 原厂鉴定')
    expect(container.textContent).toContain('真实识图不支持回包')
  })

  it('带供应商前缀的报告依然展示已保存的思维和协议证据', async () => {
    const [thinking] = restorationItems(1)
    thinking.definition = { ...thinking.definition, kind: 'thinking', title: '已保存的思维检查' }
    thinking.result = { judgment: { status: 'reference' }, evidence: { summary_score: 5, score: 5, max_score: 12,
      strictness: [{ name: 'count_tokens', title: '词元计数隔离证据', pass: true, status: 200 }] } }
    const report = restorationReport({ model: 'provider/anthropic/claude-opus-5-5',
      summary: { verdict: { scoring_version: HUB_SCORING_VERSION, sections: ['thinking'] } } })
    expect(hubReportView(report, [thinking], true).probes.some(probe => probe.id === 'thinking')).toBe(true)
    await openReport(report, [thinking])
    expect(container.querySelector('.hub-special-results')?.textContent).toContain('词元计数隔离证据')
    const headings = [...container.querySelectorAll('h3')].map(heading => heading.textContent)
    expect(headings).toContain('思维链回传')
  })

  it.each([
    ['deepseek_official', 'deepseek-ai/gpt-6.2-sol', 'done', 'not_applicable', false, 'DeepSeek 原厂鉴定'],
    ['deepseek_official', 'gpt-6.2-sol', 'queued', undefined, false, 'DeepSeek 原厂鉴定'],
    ['deepseek_official', 'deepseek-ai/deepseek-v4', 'running', undefined, false, 'DeepSeek 原厂鉴定'],
    ['deepseek_official', 'provider/deepseek-ai/deepseek-v4', 'done', 'reference', true, 'DeepSeek 原厂鉴定'],
    ['kimi_kvv', 'gpt-6.2-sol', 'queued', undefined, false, 'Kimi KVV 校验'],
    ['kimi_kvv', 'provider/moonshot/kimi-k3', 'done', 'reference', true, 'Kimi KVV 校验'],
    ['thinking', 'gpt-6.2-sol', 'queued', undefined, false, '思维链回传'],
  ] as const)('运行报告的专项卡依据已存结果 · %s %s %s', async (kind, model, status, judgment, hasEvidence, title) => {
    const [channel] = restorationItems(1)
    channel.itemId = kind
    channel.definition = { ...channel.definition, kind, title: '隔离专项运行项' }
    channel.status = status
    channel.result = judgment ? { judgment: { status: judgment }, ...(hasEvidence && { evidence: { status: 'unknown', reason: '已保存的隔离线索' } }) } : undefined
    const report = restorationReport({ model, status: 'running', executionPhase: 'running', processExited: false, finishConfirmed: false,
      ...(hasEvidence && { summary: { verdict: { scoring_version: HUB_SCORING_VERSION, sections: [kind] } } }) })
    await openReport(report, [channel])
    const headings = [...container.querySelectorAll('h3')].map(heading => heading.textContent)
    expect(headings.includes(title)).toBe(hasEvidence)
    expect(container.textContent).not.toMatch(/原厂通道鉴定中…|Kimi KVV 校验中…|等待思维链…/)
    if (hasEvidence) expect(container.querySelector('.hub-special-results')?.textContent).toContain('已保存的隔离线索')
  })

  it.each([
    [HUB_SCORING_VERSION_V13, true],
    [HUB_SCORING_VERSION_V13, false],
    [HUB_SCORING_VERSION_V12, true],
  ])('%s 报告首屏依据版本和结束状态 %s 显示部分得分', async (scoringVersion, finished) => {
    const reason = 'HTTP 404 隔离回包'
    const total = { score: 68, max: 100, complete: false, reason, parts: [
      { key: 'thinking', label: '思维链回传', applicable: true, known: true, points: 5, max_points: 12, contribution: 19, coefficient: 47 },
      { key: 'strictness', label: '协议校验', applicable: true, known: false, points: 16, max_points: 17, contribution: 49, coefficient: 53 },
    ] }
    const report = restorationReport({ status: 'partial', executionPhase: finished ? 'ended' : 'saving_end',
      finishConfirmed: finished, processExited: true, model: 'claude-opus-5-5',
      summary: { totalScore: 68, complete: 0, total, verdict: { scoring_version: scoringVersion, total } } })
    await openReport(report, [])
    const header = container.querySelector('h1.hero-title')!.closest('section')!
    if (scoringVersion === HUB_SCORING_VERSION_V13 && finished) {
      expect(header.textContent).toContain('68 分（含未验证项）')
      expect(header.textContent).toContain(reason)
      expect(container.querySelector('.score-hero .sh-number .sr-only')?.textContent).toBe('68')
      expect([...container.querySelectorAll('.sh-part b')].map(node => node.textContent)).toEqual(['19/47', '49/53'])
    } else {
      expect(header.textContent).not.toContain('68 分（含未验证项）')
      expect(container.querySelector('.score-hero')?.textContent).toContain('总分尚未确认')
      if (scoringVersion === HUB_SCORING_VERSION_V13) {
        expect(container.textContent).not.toMatch(/19\s*\/\s*47|49\s*\/\s*53/)
      }
    }
  })

  it('V14 正常结束显示实际总分和读取完的失败明细，不要求确认或重新发送请求',async()=>{
    const total={score:38,max:100,complete:false,reason:'本次得分按实际取得的结果计算；验证失败的适用项本次计0，不代表已证明模型不具备该能力。',parts:[
      {key:'iq',label:'推理表现',applicable:true,known:true,points:20,max_points:100,contribution:10,coefficient:50},
      {key:'strictness',label:'协议校验',applicable:true,known:false,points:7,max_points:15,contribution:28,coefficient:50},
    ]};
    const report=restorationReport({status:'partial',executionPhase:'ended',finishConfirmed:true,processExited:true,settings:{...restorationSettings,concurrency:50},summary:{totalScore:38,total,complete:false,usage:{total_tokens:399131,requests:85,known_requests:81},verdict:{scoring_version:HUB_SCORING_VERSION_V14,total}}});
    const items=restorationItems(6);
    items[0]={...items[0],status:'error',attempts:2,result:{error:'第1次：HTTP 429 上游限流；第2次：HTTP 503 上游暂不可用',judgment:{status:'unknown'}}};
    const calls=await openReport(report,items,'5');
    const list=()=>container.querySelector('[aria-label="未通过或验证失败项目"]');
    expect(container.querySelector('.score-hero')?.textContent).toContain('检测已结束，本次得分 38/100');
    expect(container.querySelector('.score-hero')?.textContent).not.toContain('总分尚未确认');
    expect(list()?.textContent).toContain('逐项结果读取失败');
    expect(list()?.textContent).not.toContain('已读取的项目没有未通过或验证失败记录');
    expect(container.textContent).toContain('另有 4 次请求未提供完整用量');
    expect(container.textContent).not.toContain('消耗未确认');
    await click('继续读取回答');
    expect(list()?.textContent).toContain('第1次：HTTP 429 上游限流；第2次：HTTP 503 上游暂不可用');
    expect(list()?.textContent).toContain('2 次请求');
    expect(list()?.textContent).toContain('本次并发：50');
    expect(list()?.textContent).not.toContain('紧凑题目2');
    expect(calls.some(c=>['start','retry','judge-item'].includes(c.op))).toBe(false);
  })

  it('V14 精简历史投影没有计分项时侧栏和归档一致', async () => {
    const row=restorationReport({status:'done',executionPhase:'ended',finishConfirmed:true,processExited:true,summary:{totalScore:null,total:{complete:true},verdict:{scoring_version:HUB_SCORING_VERSION_V14}}});
    await openReport(row, [], '', [row]);
    expect(container.querySelector(`[data-report-id="${row.reportId}"] .hist-badge`)?.textContent).toBe('本次不计总分');
    await click('查找更早记录'); await click('查找报告');
    expect(container.querySelector(`[data-archive-report-id="${row.reportId}"]`)?.textContent).toContain('本次不计总分');
  });

  it('V14 强制缓存未生效档位进入失分清单',async()=>{
    const total={score:66,max:100,complete:true,parts:[{key:'forcecache',label:'强制缓存',applicable:true,known:true,points:2,max_points:3,contribution:66,coefficient:100}]};
    const row=restorationReport({status:'done',executionPhase:'ended',finishConfirmed:true,processExited:true,summary:{totalScore:66,total,verdict:{scoring_version:HUB_SCORING_VERSION_V14,total}}});
    const item=restorationItems(1)[0];
    const cacheItem={...item,itemId:'cache_force',sectionId:'cache_force',definition:{...item.definition,id:'cache_force',kind:'cache_force' as const,title:'强制缓存'},status:'done' as const,result:{judgment:{status:'reference'},evidence:{forced:false,tier_5m:true,tier_1h:false}}};
    await openReport(row,[cacheItem]);
    const list=container.querySelector('[aria-label="未通过或验证失败项目"]')?.textContent;
    expect(list).toContain('1小时档：未通过');
    expect(list).not.toContain('没有未通过或验证失败记录');
  });

  it('V14 渠道验证失败不展示旧聚合的错误身份结论',async()=>{
    const total={score:0,max:100,complete:false,parts:[{key:'deepseek_official',label:'DeepSeek 渠道校验',applicable:true,known:false,points:0,max_points:2,contribution:0,coefficient:100}]};
    const row=restorationReport({model:'deepseek-v4',status:'partial',executionPhase:'ended',finishConfirmed:true,processExited:true,summary:{totalScore:0,total,verdict:{scoring_version:HUB_SCORING_VERSION_V14,total}}});
    const item=restorationItems(1)[0];
    await openReport(row,[{...item,itemId:'deepseek_official',sectionId:'deepseek_official',definition:{...item.definition,id:'deepseek_official',kind:'deepseek_official' as const,title:'DeepSeek 渠道校验'},status:'done',result:{judgment:{status:'unknown'},evidence:{status:'unofficial',hard_passed:0,hard_total:2,reason:'隔离旧聚合不该展示',checks:[{name:'logprobs',title:'Logprobs',status:403,pass:false,detail:'隔离实际拒绝'},{name:'usage_cache_fields',title:'缓存字段',status:200,pass:false,detail:'隔离有效未通过'}]}}}]);
    // Raw evidence remains preserved under its explicit disclosure, but is not a displayed conclusion.
    expect([...container.querySelectorAll('details pre')].some(x=>x.textContent?.includes('隔离旧聚合不该展示'))).toBe(true);
    const visible=container.cloneNode(true) as HTMLElement;visible.querySelectorAll('details pre').forEach(x=>x.remove());
    expect(visible.textContent).not.toContain('隔离旧聚合不该展示');
    expect(visible.textContent).not.toContain('判定为非官方渠道');
    expect(container.textContent).toContain('验证失败');
    expect(container.textContent).toContain('未通过');
  });

  it('V13 历史列表区分计分完整性和运行状态', async () => {
    const row = (number: string, status: HubReport['status'], totalComplete: boolean, finishConfirmed?: boolean, score: number | null = 68) => restorationReport({
      reportId: number.repeat(32), accountName: '隔离报告 ' + number, status, finishConfirmed,
      summary: { complete: false, totalScore: score, total: { complete: totalComplete },
        verdict: { scoring_version: HUB_SCORING_VERSION_V13 } },
    })
    const completeScore = row('1', 'partial', true)
    const incompleteScore = row('2', 'partial', false, true)
    const restarting = row('3', 'queued', false, false)
    const storedButUnconfirmed = row('4', 'partial', false, false)
    const oldPayload = row('5', 'partial', false)
    const unscored = row('6', 'done', true, true, null)
    await openReport(completeScore, [], '', [completeScore, incompleteScore, restarting, storedButUnconfirmed, oldPayload, unscored])
    const badge = (report: HubReport) => container.querySelector(`[data-report-id="${report.reportId}"] .hist-badge`)?.textContent
    expect(badge(completeScore)).toBe('68 分')
    expect(badge(incompleteScore)).toBe('68 分（含未验证项）')
    expect(badge(restarting)).toBe('等待执行')
    expect(badge(storedButUnconfirmed)).not.toContain('68')
    expect(badge(oldPayload)).not.toContain('68')
    expect(badge(unscored)).toBe('本次不计总分')

    await click('查找更早记录')
    await click('查找报告')
    const archiveRow = (report: HubReport) => container.querySelector(`[data-archive-report-id="${report.reportId}"]`)?.textContent
    expect(archiveRow(incompleteScore)).toContain('68 分（含未验证项）')
    expect(archiveRow(storedButUnconfirmed)).not.toContain('68')
    expect(archiveRow(oldPayload)).not.toContain('68')
  })

  it('V13 完成只展示项目时，报告详情不渲染 0 分', async () => {
    const total = { score: null, max: 100, complete: true, parts: [{ key: 'iq', applicable: false, known: false }] }
    const report = restorationReport({ status: 'done', finishConfirmed: true, executionPhase: 'ended', processExited: true,
      summary: { totalScore: null, total, verdict: { scoring_version: HUB_SCORING_VERSION_V13, total } } })
    await openReport(report, [])
    expect(container.querySelector('.score-hero h2')?.textContent).toBe('本次不计总分')
    expect(container.querySelector('.score-hero .sh-number')).toBeNull()
  })

  it.each([57, 0, null])('V12 数字异常与保存分数 %s 独立展示', async score => {
    const reason = score === 57 ? '保留报告的实际得分依据。' : '总分按本报告适用项目的分数汇总。展开项目可查看依据。'
    const anomaly = '已记录回包异常。展开可查看依据，分数以报告中保存的结果为准。'
    const failure = '上游工具调用临时失败，请核对回包后补测。'
    const failureDetail = '上游说明：工具结果的回包缺少有效内容。'
    const expected = score !== null
    const parts = [
      { key: 'fingerprint', label: '模型指纹归因', applicable: true, known: true, points: 0, max_points: 10, contribution: 0, coefficient: 43 },
      { key: 'tools', label: '工具调用', applicable: true, known: expected, points: score ? 1 : 0, max_points: 1, contribution: score ?? 0, coefficient: 57 },
    ]
    const total = { score, max: 100, complete: expected, reason, parts }
    const report = restorationReport({ status: expected ? 'done' : 'partial', summary: { totalScore: score, total, verdict: {
      scoring_version: HUB_SCORING_VERSION_V12, total,
      anticheat: { detected: true, summary: anomaly, signals: [
        { code: 'fp_cyclic_wrap', section: 'fingerprint', title: '隔离回绕证据', detail: '样本 1 的保存依据' },
      ], penalized_parts: ['fingerprint'] },
    } } })
    const items = detailedRestorationItems().filter(item => ['fingerprint_numeric', 'tools'].includes(item.definition.kind))
    const [numeric, tools] = items
    numeric.result!.evidence = { basis: 'numeric', family: 'claude', family_name: 'Claude', family_prob: 1,
      top_model: 'claude-haiku-5-5', top_display: 'Claude Haiku 验收型号', top_prob: 1, used_outputs: 3,
      evidence: [{ id: '1', expected_count: 300, parsed_count: 300, answer: '1,2,3', ms: 100 }] }
    if (!expected) {
      tools.status = 'error'
      const error = failure + '\n' + failureDetail
      tools.result = { judgment: { status: 'unknown' }, error, evidence: { error, status: 'unknown' } }
    }
    const before = JSON.stringify({ report, items })
    const calls = await openReport(report, items)
    const view = hubReportView(report, items, true)
    expect(view.verdict.scoring_version).toBe(HUB_SCORING_VERSION_V12)
    expect(view.verdict.total?.score).toBe(score)
    const hero = container.querySelector('.score-hero')!
    expect(hero.textContent).toContain(reason)
    expect(hero.textContent).not.toContain('按 0 分计入')
    expect(hero.textContent).not.toContain('Claude Haiku 验收型号')
    const antiCheat = container.querySelector('.anticheat-card')!
    expect(antiCheat.textContent).toContain(anomaly)
    expect(antiCheat.textContent).toContain('样本 1 的保存依据')
    const fingerprint = container.querySelector('.fingerprint-bad')!
    expect(fingerprint.querySelector('.model-claim')?.textContent).toContain('Claude Haiku 验收型号')
    expect(fingerprint.textContent).toContain('新版四项异常判定只使用完整的非流式 Messages 回包。其他回包仍可用原指纹归因查看。')
    const hint = hero.querySelector<HTMLButtonElement>('button[aria-label="总分说明"]')
    if (score === null) {
      expect(hero.textContent).toContain('总分尚未确认')
      expect(hero.querySelector('.sh-score')).toBeNull()
      expect(hint).toBeNull()
      const toggle = [...container.querySelectorAll<HTMLButtonElement>('.result-card .error-toggle')]
        .find(button => button.textContent?.includes(failure))!
      expect(toggle?.getAttribute('aria-expanded')).toBe('false')
      expect(toggle.parentElement?.textContent).not.toContain(failureDetail)
      await act(() => toggle.click())
      expect(toggle.getAttribute('aria-expanded')).toBe('true')
      expect(toggle.parentElement?.textContent).toContain(failureDetail)
    } else {
      expect(hero.querySelector('.sh-score .sr-only')?.textContent).toBe(String(score))
      expect(hero.querySelector('.sh-lede')?.textContent).toBe(anomaly)
      expect(hero.textContent).not.toContain('总分尚未确认')
      expect(hint).toBeTruthy()
      await act(() => hint!.click())
      expect(document.querySelector('[role="tooltip"]')?.textContent).toBe(reason)
    }
    expect(calls.some(c => ['start', 'retry', 'judge-item'].includes(c.op))).toBe(false)
    expect(JSON.stringify({ report, items })).toBe(before)
  })

  it('新版多道缓存的待确认分项不会被任何一道已通过的逐题证据覆盖', async () => {
    const base = detailedRestorationItems().find(item => item.definition.kind === 'cache')!
    const saved = base.result!.evidence as Record<string, unknown>
    const pending: HubItem = { ...base, itemId: '缓存待确认题', definition: { ...base.definition, title: '缓存待确认题' } }
    const passed: HubItem = { ...base, itemId: '另一道缓存题', definition: { ...base.definition, title: '另一道缓存题' },
      result: { judgment: { status: 'known', earned: 1, max: 1 }, evidence: { ...saved, status: 'pass', pass: true, reason: '只是这道题通过' } } }
    const part = { key: 'cache', label: '缓存读写', applicable: true, known: false, points: 0, max_points: 1, contribution: 0, coefficient: 100 }
    const total = { score: null, max: 100, complete: false, parts: [part] }
    const report = restorationReport({ status: 'partial', summary: { total, totalScore: null, verdict: { scoring_version: '2026-12-05-v11-hub', total } } })
    await openReport(report, [pending, passed])
    const card = container.querySelector('.cache-card')!
    expect(card.querySelector('.rc-score')?.textContent).toContain('尚未确认')
    expect(card.querySelector('.rc-score')?.textContent).not.toContain('0/100')
    expect(card.querySelectorAll('details.question')).toHaveLength(2)
    expect(card.querySelector(':scope > .cache-rates')).toBeNull()
    expect(container.querySelector('.score-hero')?.textContent).toContain('总分尚未确认')
    expect(card.querySelector('[data-item-id="另一道缓存题"]')?.textContent).toContain('只是这道题通过')
  })

  it('原版丰富明细不能被未知判分和不适用判定整段隐藏', async () => {
    const items = detailedRestorationItems()
    await openReport(restorationReport({ summary: { total: { score: null, complete: false, parts: [] }, knowledge: { status: 'range', lower: '2026-01-01', upper: '2026-02-22', observations: [{ id: '事件1', date: '2026-01-01', kind: 'know' }, { id: '事件2', date: '2026-02-22', kind: 'unknown' }] } } }), items)
    const cards = [...container.querySelectorAll('.results > .result-card')]
    const card = (title: string) => cards.find(c => c.querySelector('h3')?.textContent === title)!
    expect(card('模型指纹归因').textContent).toContain('顶部概率达到 90%，已提前停止采样。')
    expect(card('模型指纹归因').querySelector('.model-claim')?.textContent).toContain('GPT 原版名称')
    expect(card('模型指纹归因').textContent).not.toContain('新版四项异常判定')
    expect(card('注入大小').querySelector('.fold > summary')?.textContent).toContain('采样明细与评分标准')
    expect(card('注入大小').querySelectorAll('table tbody tr')).toHaveLength(1)
    expect(card('缓存读写验证').querySelector('.cache-table')!.querySelectorAll('tbody tr')).toHaveLength(6)
    expect(card('缓存读写验证').textContent).toContain('多轮缓存明细与衔接')
    expect(card('工具调用检测').textContent).toContain('tool-observation-kept')
    const rows = card('知识截止日期').querySelectorAll('.knowledge-ladder li')
    expect(rows).toHaveLength(2)
    expect(rows[0].textContent).toContain('知道2026-01-01事件1实际事件')
    expect(rows[1].textContent).toContain('不知道2026-02-22事件2实际事件')
    expect([...container.querySelectorAll<HTMLDetailsElement>('details.question')].every(q => !q.open)).toBe(true)
  })

  it('未确认的对话轮次在按钮、详情和表格中不显示缓存接续', async () => {
    const items = restorationItems(1)
    const turn = { id: 'Q3', title: '回归题', kind: 'question', read: 40, write: 10, input: 9, output: 1, expected: 42, hit_rate: 67.8, dropped: false, ms: 4 }
    const reported = { read_reported: true, write_reported: true, input_reported: true, output_reported: true }
    items[0].result!.evidence = { conversation_turns: [
      { ...turn, ...reported, index: 1, read_reported: false },
      { ...turn, ...reported, index: 2, error: '缓存读数无效', dropped: true },
      { ...turn, ...reported, index: 3 },
      { ...turn, index: 4 },
    ] }
    const report = restorationReport({ summary: { verdict: { conversation: { rounds: 4, hits: 2, drops: 0, status: 'unknown', reason: '缓存读数无效' } } } })
    await openReport(report, items)
    const panel = container.querySelector('.conv-block')!
    const [missing, failed, confirmed, legacy] = panel.querySelectorAll<HTMLButtonElement>('.conv-chain button')
    for (const button of [missing, failed]) {
      expect(button.getAttribute('aria-label')).toContain('未确认')
      expect(button.classList.contains('is-ok')).toBe(false)
      await act(() => button.click())
      const detail = panel.querySelector('.conv-turn-detail')!
      expect(detail.querySelector('.conv-state')?.textContent).toBe('未确认')
      expect(detail.querySelector('.conv-state.is-ok')).toBeNull()
    }
    expect(confirmed.classList.contains('is-ok')).toBe(true)
    expect(legacy.classList.contains('is-ok')).toBe(true)
    expect(panel.querySelector('.conv-turn-err')?.textContent).toBe('缓存读数无效')
    await act(() => panel.querySelector('details summary')!.click())
    const table = panel.querySelector('details')!
    expect(table.open).toBe(true)
    const [missingRow, failedRow, validRow, legacyRow] = table.querySelectorAll('tbody tr')
    for (const row of [missingRow, failedRow]) {
      expect(row.children[5].textContent).toBe('—')
      expect(row.querySelector('.conv-state')?.textContent).toBe('未确认')
      expect(row.querySelector('.conv-state.is-ok')).toBeNull()
    }
    expect(validRow.children[5].textContent).toBe('-2')
    expect(validRow.querySelector('.conv-state')?.textContent).toBe('接上')
    expect(legacyRow.children[5].textContent).toBe('-2')
  })

  it('前一轮缺用量时保留本轮读数并将接续标为未确认', async () => {
    const items = restorationItems(1)
    const turn = { id: 'Q3', title: '回归题', kind: 'question', read: 0, write: 0, input: 10, output: 2, hit_rate: null, dropped: false, ms: 4,
      read_reported: true, write_reported: true, input_reported: true, output_reported: true }
    items[0].result!.evidence = { conversation_turns: [
      { ...turn, index: 1, kind: 'opener', expected: 0, write: 100 },
      { ...turn, index: 2, expected: 100, read_reported: false },
      { ...turn, index: 3, expected: null, read: 100, hit_rate: 90.9 },
      { ...turn, index: 4, expected: 100, read: 100 },
    ] }
    const report = restorationReport({ summary: { verdict: { conversation: { rounds: 4, hits: 1, drops: 0, status: 'unknown', reason: '上轮用量未确认' } } } })
    await openReport(report, items)
    const panel = container.querySelector('.conv-block')!
    const [first, , afterGap, next] = panel.querySelectorAll<HTMLButtonElement>('.conv-chain button')
    expect(first.classList.contains('is-base')).toBe(true)
    expect(afterGap.getAttribute('aria-label')).toContain('读 100 / 应读 —')
    expect(afterGap.getAttribute('aria-label')).toContain('未确认')
    expect(afterGap.classList.contains('is-ok')).toBe(false)
    expect(next.classList.contains('is-ok')).toBe(true)
    await act(() => afterGap.click())
    const detail = panel.querySelector('.conv-turn-detail')!
    expect(detail.querySelector('.conv-state')?.textContent).toBe('未确认')
    expect(detail.querySelector('.conv-turn-metrics')?.textContent).toContain('读 100应读 —')
    await act(() => panel.querySelector('details summary')!.click())
    const row = panel.querySelectorAll('tbody tr')[2]
    expect(row.children[2].textContent).toBe('100')
    expect(row.children[4].textContent).toBe('—')
    expect(row.children[5].textContent).toBe('—')
    expect(row.querySelector('.conv-state')?.textContent).toBe('未确认')
  })

  it.each([HUB_SCORING_VERSION, HUB_SCORING_VERSION_V12])('%s 单项补测使用原报告编号，成功结果保留', async scoring_version => {
    const report = restorationReport({ status: 'partial', summary: { total: { score: null, complete: false, parts: [] }, verdict: { scoring_version } } })
    const items = restorationItems(2); items[1].status = 'error'; items[1].result = { error: '上游临时中断', judgment: { status: 'unknown' } }
    const calls = await openReport(report, items)
    expect(hubReportView(report, items, true).verdict.scoring_version).toBe(scoring_version)
    expect(container.textContent).not.toMatch(/这是旧版接入|这是升级前的报告/)
    const fold = container.querySelector<HTMLDetailsElement>('[data-item-id="custom:2"]')!
    await act(() => fold.querySelector('summary')!.click())
    const button = [...fold.querySelectorAll('button')].find(b => b.textContent?.includes('补测此项'))
    expect(button).toBeTruthy()
    await act(() => button!.click()); await settle()
    const retries = calls.filter(c => c.op === 'retry')
    expect(retries).toHaveLength(1)
    expect(retries[0].params.reportId).toBe(report.reportId)
    expect(retries[0].params.itemIds).toEqual(['custom:2'])
    expect(retries[0].params.retryId).toMatch(/^[a-f0-9]{32}$/)
    expect(retries[0].params.expectedRetryId).toBe('')
    expect(calls.some(c => c.op === 'start')).toBe(false)
    expect(container.textContent).toContain('已保存回答1')
  })

  it('取消后保留原思维题明细和单项补测入口', async () => {
    const [thinking, other] = restorationItems(2)
    thinking.itemId = 'thinking'
    thinking.definition = { ...thinking.definition, id: 'thinking', kind: 'thinking', title: '思维原题' }
    thinking.status = other.status = 'queued'
    thinking.result = other.result = undefined
    const report = restorationReport({ model: 'anthropic/claude-opus-5-5', status: 'cancelled',
      executionPhase: 'ended', processExited: true, finishConfirmed: true })
    const calls = await openReport(report, [thinking, other])
    expect([...container.querySelectorAll('h3')].some(heading => heading.textContent === '思维链回传')).toBe(false)
    const fold = container.querySelector('details[data-item-id="thinking"]')
    expect(fold).toBeTruthy()
    expect(fold?.closest('.result-card')?.querySelector('h3')?.textContent).toBe('思维题明细')
    await act(() => fold!.querySelector('summary')!.click())
    const retry = [...fold!.querySelectorAll('button')].find(button => button.textContent === '补测此项')
    expect(retry?.disabled).toBe(false)
    await act(() => retry!.click()); await settle()
    const attempts = calls.filter(call => call.op === 'retry')
    expect(attempts).toHaveLength(1)
    expect(attempts[0].params).toMatchObject({reportId:report.reportId,itemIds:['thinking']})
    expect(calls.some(call => call.op === 'start')).toBe(false)
  })
  it('补测返回丢失后运行中的同一轮仍能用原操作确认，不产生新操作ID', async () => {
    const report = restorationReport({ status: 'partial' }), items = restorationItems(2)
    items[1].status = 'error'; items[1].result = { error: '连接中断', judgment: { status: 'unknown' } }
    const calls = await openReport(report, items, '', [report], undefined, { once: true })
    await click('补测失败项（1）')
    await click('核查运行状态')
    const confirm = [...container.querySelectorAll('button')].find(b => b.textContent === '用原操作确认补测受理')!
    expect(confirm).toBeTruthy(); expect(confirm.disabled).toBe(false)
    await act(() => confirm.click()); await settle()
    const retry = calls.filter(c => c.op === 'retry')
    expect(retry).toHaveLength(2); expect(retry[1].params).toEqual(retry[0].params)
    expect(calls.filter(c => c.op === 'start')).toHaveLength(0)
  })
  it('知识梯级保留五种真实判定，无法判定不冒充答错，未抽题不混入', async () => {
    const kinds = ['know', 'wrong', 'unknown', 'invalid', 'error', 'not_asked']
    const items = kinds.map((kind, index) => {
      const item = restorationItems(1)[0]
      item.itemId = `event:${index}`; item.definition = { ...item.definition, id: item.itemId, kind: 'knowledge', title: kind + '事件', parameters: { date: '2026-01-01', event: kind + '事件' } }
      item.status = kind === 'error' ? 'error' : 'done'
      item.result = { answer: kind, evidence: { kind }, judgment: { status: kind === 'not_asked' ? 'not_asked' : kind === 'invalid' ? 'unknown' : 'reference' }, ...(kind === 'error' ? { error: '请求连接中断' } : {}) }
      return item
    })
    await openReport(restorationReport({ status: 'partial', summary: { knowledge: { status: 'unknown' } } }), items)
    const rows = [...container.querySelectorAll('.knowledge-ladder li')]
    expect(rows).toHaveLength(5)
    expect(rows.map(row => row.querySelector('b')?.textContent)).toEqual(['知道', '答错', '不知道', '无效', '失败'])
    expect(rows[3].textContent).not.toContain('答错')
    expect(container.querySelector('[data-item-id="event:5"] summary')?.textContent).toContain('本次未提问')
  })
  it('接回原版卡片并保留66分与0指纹贡献，正常空错误不显示红字', async () => {
    const calls = await openReport()
    expect(container.querySelector('.score-hero')).toBeTruthy()
    expect(container.querySelector('.score-hero, .total-card')?.textContent).toContain('66')
    expect(container.querySelector('.sh-parts, .integrity-signals')?.textContent).toContain('0/21')
    expect(container.textContent).not.toContain('报告已记录异常')
    expect(container.querySelector('.total-card table')).toBeNull()
    expect(calls.some(c => c.op === 'start')).toBe(false)
  })
  it('超过两批的12题自动读齐，全部默认收起且没有答案翻页', async () => {
    const calls = await openReport()
    const questions = [...container.querySelectorAll<HTMLDetailsElement>('.question-list > details.question')]
    expect(questions).toHaveLength(12)
    expect(questions[0].querySelector('summary')?.textContent).toMatch(/^Q1 · /)
    expect(questions[11].querySelector('summary')?.textContent).toMatch(/^Q12 · /)
    expect(questions.every(q => !q.open)).toBe(true)
    expect(container.textContent).not.toContain('下一页回答')
    expect(calls.filter(c => c.op === 'items').map(c => c.params.cursor || '')).toEqual(['', '5', '10'])
    await act(() => questions[0].querySelector('summary')!.click())
    expect(questions[0].open).toBe(true); expect(questions[1].open).toBe(false)
    await act(() => questions[0].querySelector('summary')!.click()); expect(questions[0].open).toBe(false)
  })
  it('后批失败保留已读题目，继续读取从失败游标开始并读齐', async () => {
    const calls = await openReport(restorationReport(), restorationItems(), '5')
    expect(container.querySelectorAll('.question-list > details.question')).toHaveLength(5)
    expect(container.textContent).toContain('磁盘查询暂时被占用')
    await click('继续读取回答')
    expect(container.querySelectorAll('.question-list > details.question')).toHaveLength(12)
    expect(calls.filter(c => c.op === 'items').map(c => c.params.cursor || '')).toEqual(['', '5', '5', '10'])
  })
  it('题目结果是一个默认闭合的紧凑折叠，图片只在明确点击后读取', async () => {
    const call = vi.fn(async () => ({ dataURL: 'data:image/png;base64,AA==' }))
    const item = { ...restorationItems(1)[0], imageAvailable: true }
    await act(() => root.render(React.createElement(HubItemCard, { item, call, reportId: 'a'.repeat(32), reportStatus: 'done' })))
    const fold = container.querySelector<HTMLDetailsElement>('details.question')
    expect(fold).toBeTruthy(); expect(fold!.open).toBe(false); expect(call).not.toHaveBeenCalled()
    await act(() => fold!.querySelector('summary')!.click()); await click('查看题目图片')
    expect(call).toHaveBeenCalledExactlyOnceWith('image', { reportId: 'a'.repeat(32), itemId: item.itemId })
    expect(container.querySelector('img')?.src).toContain('data:image/png')
  })
  it('人工识图不被显示成答错，真实总数来自服务器而非已读首批', async () => {
    const items = restorationItems(1); items[0].definition.kind = 'vision'; items[0].definition.judge.type = 'manual'; items[0].result = { answer: '人工查看的回答', judgment: { status: 'unreviewed' } }
    await openReport({ ...restorationReport(), itemCounts: { done: 35 } } as HubReport, items)
    const vision = container.querySelector('.vision-card')
    expect(vision?.textContent).toContain('待人工查看')
    expect(vision?.textContent).not.toContain('答错'); expect(vision?.textContent).not.toContain('识图失败')
    expect(container.querySelector('[role="progressbar"]')?.getAttribute('aria-valuemax')).toBe('35')
  })
  it('再次刷新仍读取已有的后两批，保持已展开题目和后段最新结果', async () => {
    const report = restorationReport(), items = restorationItems()
    const calls = await openReport(report, items)
    const first = container.querySelector<HTMLDetailsElement>('details.question')!
    await act(() => first.querySelector('summary')!.click()); expect(first.open).toBe(true)
    items[11].result!.answer = '第12题已更新的回答'
    await click('核查运行状态')
    expect(container.querySelectorAll('.question-list > details.question')).toHaveLength(12)
    expect(container.querySelector('details.question')).toBe(first); expect(first.open).toBe(true)
    expect(container.textContent).toContain('第12题已更新的回答')
    expect(calls.filter(c => c.op === 'items').map(c => c.params.cursor || '')).toEqual(['', '5', '10', '', '5', '10'])
  })
  it('多道识图保留每题，未知和未提问不变成失败，终态剩余项不再显示检测中', async () => {
    const items = restorationItems(3)
    items.forEach(i => { i.definition.kind = 'vision' })
    items[0].result = { judgment: { status: 'unknown' } }
    items[1].result = { judgment: { status: 'not_asked' } }
    items[2].status = 'running'; items[2].result = {}
    await openReport({ ...restorationReport(), itemCounts: { done: 2, running: 1 } }, items)
    const vision = container.querySelector('.vision-card')!
    expect(vision.textContent).toContain('本次有3道识图题')
    expect(vision.querySelectorAll('details.question')).toHaveLength(3)
    expect(vision.textContent).not.toContain('识图失败'); expect(vision.textContent).not.toContain('答错')
    expect(vision.textContent).toContain('尚未确认'); expect(vision.textContent).toContain('本次未提问'); expect(vision.textContent).toContain('未完成')
    expect(container.querySelector('.timeline')?.textContent).toContain('另有1项未完成')
    expect(container.querySelector('.timeline')?.textContent).not.toContain('检测中')
  })
  it('空错误不报警但非空未知异常保留原因指引，未知总分不当0分', async () => {
    expect(reportError({})).toBe(''); expect(reportError({ step: 'persist' })).toContain('未提供具体原因')
    const report = restorationReport({ summary: { total: { score: null, complete: false, parts: [{ key: 'iq', label: '推理表现', applicable: true, known: false, points: 0, contribution: 0, coefficient: 100 }] } } })
    await openReport(report)
    expect(container.querySelector('.score-hero, .total-card')?.textContent).toContain('总分尚未确认')
    expect(container.querySelector('.score-hero, .total-card')?.textContent).toContain('未知不当作通过')
    expect(container.querySelector('.score-hero, .total-card')?.textContent).not.toContain('0 / 100')
    expect(container.querySelector('.sh-parts, .integrity-signals')?.textContent).toContain('尚未确认')
    const empty = hubReportView(restorationReport({ itemCounts: undefined }), restorationItems(5), false)
    expect(empty.progress.total).toBeNull()
  })
  it('重复游标和无进展有界停止；关闭后的迟到批次不能写入', async () => {
    const item = restorationItems(1)[0], applied: HubItem[][] = []
    const repeated = vi.fn(async () => ({ items: [item], nextCursor: 'again' }))
    await expect(readReportItems(repeated as any, 'a', newItemRead(), () => true, rows => applied.push(rows))).rejects.toThrow('没有前进')
    expect(repeated).toHaveBeenCalledTimes(2); expect(applied).toHaveLength(1)
    let current = true, release!: (page: unknown) => void
    const delayed = vi.fn(() => new Promise(resolve => { release = resolve }))
    const read = readReportItems(delayed as any, 'a', newItemRead(), () => current, rows => applied.push(rows))
    current = false; release({ items: [item] }); await read
    expect(applied).toHaveLength(1)
  })
  it('141 项报告可全部读取并启用失败项补测，超过上限仍停止', async () => {
    const items = restorationItems(141)
    items[0].status = 'error'; items[0].result = { error: '上游未回答', judgment: { status: 'unknown' } }
    const calls = await openReport(restorationReport({ status: 'partial', processExited: true }), items)
    for (let i = 0; i < 40 && calls.filter(call => call.op === 'items').length < 29; i++) await act()
    await settle()
    expect(calls.filter(call => call.op === 'items')).toHaveLength(29)
    expect(container.textContent).toContain('紧凑题目141')
    const retry = [...container.querySelectorAll<HTMLButtonElement>('button')].find(button => button.textContent?.includes('补测失败项'))!
    expect(retry.disabled).toBe(false)
    expect(retry.textContent).toContain('（1）')

    const tooMany = restorationItems(142)
    const read = vi.fn(async (_op: string, params: { cursor?: string }) => {
      const offset = Number(params.cursor || 0)
      return { items: tooMany.slice(offset, offset + 5), ...(offset + 5 < tooMany.length ? { nextCursor: String(offset + 5) } : {}) }
    })
    await expect(readReportItems(read as any, 'fixture', newItemRead(), () => true, () => {})).rejects.toThrow('超过141项')
  })
  it('GPT 不显示已存为不适用的思维专项，原始保存结果可继续读取', async () => {
    const items = restorationItems(1)
    items.push({ ...items[0], itemId: 'thinking', definition: { ...items[0].definition, id: 'thinking', title: '思维摘要检测', kind: 'thinking', maxScore: 0, judge: { type: 'manual' } }, result: { judgment: { status: 'not_applicable', reason: '本项仅适用于Claude' } } })
    await openReport(restorationReport(), items)
    expect(container.querySelector('.results')?.textContent).not.toContain('思维链回传')
    expect(container.querySelector('.timeline')?.textContent).not.toContain('思维摘要检测')
    expect(items[1].result?.judgment).toEqual({ status: 'not_applicable', reason: '本项仅适用于Claude' })
  })
  it.each(['iq', 'vision'])('人工%s请求失败仍显示失败原因，不能被待人工查看覆盖', async kind => {
    const item = restorationItems(1)[0]; item.definition.kind = kind as 'iq' | 'vision'; item.definition.judge.type = 'manual'; item.status = 'error'; item.result = { error: '上游没有返回答案，请核对账号后重试新任务。' }
    await act(() => root.render(React.createElement(HubItemCard, { item, call: vi.fn(), reportId: 'a'.repeat(32), reportStatus: 'done' })))
    expect(container.querySelector('summary')?.textContent).toContain('请求失败')
    expect(container.querySelector('summary')?.textContent).not.toContain('待人工查看')
    expect(container.getElementsByClassName('error-box')[0]?.textContent).toContain('上游没有返回答案')
  })
  it('本站同名组按ID区分，零分/未完成/已删除账号的历史保留且不把推理分当总分', async () => {
    const report = restorationReport({ groupName: '同名组' })
    const history = [report,
      { ...report, reportId: 'b'.repeat(32), groupId: 'group-b', accountName: '零分账号', summary: { totalScore: 0 } },
      { ...report, reportId: 'c'.repeat(32), accountName: '部分报告账号', status: 'partial', summary: { totalScore: null, iqScore: 42 } },
      { ...report, reportId: 'd'.repeat(32), targetId: 'deleted-account', groupId: undefined, groupName: '', accountName: '已删除账号快照' },
    ]
    const calls = await openReport(report, restorationItems(), '', history)
    const sidebar = container.querySelector('.sidebar-list')!
    expect(sidebar.textContent).toContain('同名组 #group-a'); expect(sidebar.textContent).toContain('同名组 #group-b')
    expect(sidebar.querySelector('[data-report-id="' + 'b'.repeat(32) + '"]')?.textContent).toContain('0 分')
    const partial = sidebar.querySelector('[data-report-id="' + 'c'.repeat(32) + '"]')!
    expect(partial.textContent).toContain('已结束，部分项目未确认'); expect(partial.querySelector('.hist-badge')?.getAttribute('title')).toBe('推理分')
    expect(sidebar.textContent).toContain('未记录分组'); expect(sidebar.textContent).toContain('已删除账号快照')
    expect(calls.filter(c => c.op === 'reports').every(c => c.params.scope === 'sidebar')).toBe(true)
  })
  it('第2批在收起期间失败，恢复同版本的已结束报告后仍自动读齐', async () => {
    const report = restorationReport(), hold: { cursor: string; used?: boolean; fail?: () => void } = { cursor: '5' }
    const calls = await openReport(report, restorationItems(), '', [report], hold)
    expect(container.querySelectorAll('details.question')).toHaveLength(5)
    const visible = (value: boolean) => window.dispatchEvent(new MessageEvent('message', { data: { kind: 'chanshui.VISIBILITY', v: 1, generation: 1, visible: value }, source: window, origin: location.origin }))
    await act(() => visible(false)); await act(() => hold.fail!()); await settle()
    await act(() => visible(true)); await settle()
    expect(container.querySelectorAll('details.question')).toHaveLength(12)
    expect(container.textContent).toContain('本次回答已读完')
    expect(calls.filter(c => c.op === 'items').map(c => c.params.cursor || '')).toEqual(['', '5', '', '5', '10'])
    expect(calls.some(c => c.op === 'start')).toBe(false)
  })
  it.each(['manual', 'none'])('推理%s没有自动分数时不显示尚未完成，也不新增未选识图卡片', async mode => {
    const items = mode === 'manual' ? restorationItems(2) : []
    items.forEach(i => { i.definition.judge.type = 'manual'; i.result = { answer: '人工查看', judgment: { status: 'unreviewed' } } })
    await openReport(restorationReport({ status: 'running', processExited: false, itemCounts: { done: items.length }, summary: { total: { score: null, complete: true, parts: [] } } }), items)
    const iq = [...container.querySelectorAll('.results > .result-card')].find(card => card.querySelector('h3')?.textContent === '推理表现')!
    expect(iq.textContent).toContain('不计算推理分')
    expect(iq.textContent).not.toContain('尚未完成')
    expect(iq.querySelectorAll('details.question')).toHaveLength(items.length)
    expect(container.querySelector('.vision-card')).toBeNull()
    expect(container.textContent).not.toContain('识图测试中')
  })
  it('全部知识事件不适用、未提问时保留原因，不能说答案矛盾', async () => {
    const item = restorationItems(1)[0]; item.definition.kind = 'knowledge'; item.definition.judge.type = 'manual'; item.result = { judgment: { status: 'not_asked' } }
    await openReport(restorationReport({ summary: { knowledge: { status: 'not_applicable', note: '本次事件都在未来，没有适用事件。' } } }), [item])
    const knowledge = container.querySelector('.knowledge-card')!
    expect(knowledge.textContent).toContain('没有适用事件')
    expect(knowledge.textContent).toContain('本次未提问')
    expect(knowledge.textContent).not.toContain('答案存在矛盾')
    expect(knowledge.textContent).not.toContain('已知覆盖下界')
  })
  it.each([[6, false, 'good'], [3, false, 'warn'], [3, true, 'warn'], [0, false, 'warn']])('得分%s/6、半分%s保持原版颜色%s', async (earned, half, color) => {
    const item = restorationItems(1)[0]; item.result = { judgment: { status: 'known', earned: Number(earned), max: 6, half: Boolean(half) } }
    await act(() => root.render(React.createElement(HubItemCard, { item, call: vi.fn(), reportId: 'a'.repeat(32), reportStatus: 'done' })))
    expect(container.querySelector('summary b')?.className).toBe(color)
  })
  it.each(['queued', 'running'])('终态旧题仍为%s时，不能把旧的已保存分数显示成已确认', async status => {
    const item = restorationItems(1)[0]; item.status = status; item.result = { judgment: { status: 'known', earned: 6, max: 6 } }
    await act(() => root.render(React.createElement(HubItemCard, { item, call: vi.fn(), reportId: 'a'.repeat(32), reportStatus: 'interrupted' })))
    expect(container.querySelector('summary')?.textContent).toContain(status === 'queued' ? '本次未执行' : '未完成')
    expect(container.querySelector('summary')?.textContent).not.toContain('6 / 6')
    expect(container.querySelector('summary b')?.className).toBe('warn')
  })
  it('完整人工题列表重读期间保留不计分说明，不闪回尚未完成', async () => {
    const items = restorationItems(2); items.forEach(i => { i.definition.judge.type = 'manual'; i.result = { answer: '人工查看', judgment: { status: 'unreviewed' } } })
    const report = restorationReport({ summary: { total: { score: null, complete: true, parts: [] } } })
    const hold: { cursor: string; used?: boolean; fail?: () => void } = { cursor: '', used: true }
    await openReport(report, items, '', [report], hold)
    hold.used = false; await click('核查运行状态')
    const iq = [...container.querySelectorAll('.result-card')].find(c => c.querySelector('h3')?.textContent === '推理表现')!
    expect(iq.textContent).toContain('不计算推理分'); expect(iq.textContent).not.toContain('尚未完成')
    await act(() => hold.fail!()); await settle()
    expect(iq.textContent).toContain('不计算推理分'); expect(iq.querySelectorAll('details.question')).toHaveLength(2)
  })
})

describe('V15 本轮反馈和逐项进度', () => {
  const version = '2026-12-13-v15-hub'
  const saved = (patch:Partial<HubReport> = {}) => restorationReport({
    status:'partial', executionPhase:'ended', finishConfirmed:true, serverNow:Date.now(),
    summary:{verdict:{scoring_version:version},attempts:6}, ...patch,
  })
  const video:HubItem = {
    ...restorationItems(1)[0], itemId:'astra_video', sectionId:'astra_video', status:'error', attempts:6,
    definition:{...restorationItems(1)[0].definition,id:'astra_video',title:'视频专项',kind:'astra_video',judge:{type:'astra_video'}},
    result:{judgment:'unknown',error:'第1次：HTTP 400；第2次：未取得状态码：upstream_error；已用完本步骤的尝试次数',runRequests:2,autoRetries:1,
      evidence:{read:'unknown',joint:'unknown',reads:[]}},
  }
  const top = () => [...container.querySelectorAll('button')].find(b=>b.textContent?.startsWith('补测失败或未完成项'))!
  const render = async (report:HubReport, items:HubItem[], complete=true, readHold=false, lang:Lang='zh') => {
    const content = React.createElement(HubReportContent,{report,items,complete,itemsReadVersion:complete ? reportVersion(report) : '',
      readHold, retryHold:false, call:vi.fn().mockResolvedValue({}), onRetry:vi.fn(), onRefresh:vi.fn()})
    await act(()=>root.render(React.createElement(I18nProvider,{fixedLang:lang},content)))
  }
  it.each(['zh', 'zh-Hant', 'en', 'ja', 'ko', 'ru'] as const)('%s 次数、重试说明和视频专项诊断均使用当前语言',async lang=>{
    for (const retries of [0,1,2,3]) {
      await act(()=>root.render(React.createElement(I18nProvider,{fixedLang:lang},React.createElement(RetryPolicy,{retries}))))
      expect(container.textContent).toContain(String(Math.max(1,retries)))
      expect(container.textContent).toContain('30')
      expect(container.textContent).toContain('5')
      if(lang==='zh') expect(container.textContent).toContain('最多自动重试 '+Math.max(1,retries)+' 次')
      if(lang!=='zh' && lang!=='zh-Hant') expect(container.textContent).not.toContain('重试')
    }
    await render(saved(),[video],true,false,lang)
    const details=container.querySelector('.vision-card')!
    expect(details.textContent).toContain(translate(lang,'本次请求 {n} 次，其中自动重试 {r} 次',{n:2,r:1}))
    expect(details.textContent).toContain(translate(lang,'已用完本步骤的尝试次数'))
    expect(details.textContent).toContain('upstream_error')
    expect(details.textContent).not.toMatch(/识图能力|识图与视频|\{[a-z]+\}/)
    if(lang!=='zh' && lang!=='zh-Hant') expect(details.textContent).not.toMatch(/重试|未取得状态码|已用完本步骤|第2次/)
  })
  it('补测结论只列这轮所选，保留旧项最近执行记录，旧记录不猜重试，成功不留原错误',async()=>{
    const [old,passed,wrong,unknown,unfinished]=restorationItems(5)
    old.attempts=6; old.startedAtMs=Date.now()-60000
    passed.attempts=2; passed.result!.runRequests=2; passed.result!.autoRetries=0
    wrong.result!.judgment={status:'known',earned:0,max:6}
    unknown.result={judgment:'unknown'}
    unfinished.status='running';unfinished.result={judgment:'unknown',error:'上一轮失败原因'}
    const items=[passed,wrong,unknown,unfinished,video]
    const report=saved({retry:{id:'run',expectedRetryId:'',acceptedAtMs:Date.now()-5000,itemIds:items.map(item=>item.itemId),attemptsBefore:4}})
    await render(report,[old,...items])
    const progress=container.querySelector('.hub-round-progress')!.textContent!
    expect(progress).not.toContain('紧凑题目1')
    expect(progress).toContain('紧凑题目2 · 本次补测完成')
    expect(progress).toContain('紧凑题目3 · 已完成未通过')
    expect(progress).toContain('紧凑题目4 · 证据不足')
    expect(progress).toContain('紧凑题目5 · 未完成')
    expect(progress).toContain('视频专项 · 请求仍失败')
    const prior=container.querySelector('[data-item-id="custom:1"]')!.textContent
    expect(prior).toContain('最近执行')
    expect(prior).toContain('旧记录未分开保存')
    expect(prior).not.toMatch(/其中自动重试|本次补测完成/)
    expect(container.querySelector('[data-item-id="custom:2"]')?.textContent).toContain('本次请求 2 次，其中自动重试 0 次')
    expect(container.textContent).not.toContain('上一轮失败原因')
  })
  it('67 项末页中断保留视频外壳，读齐只提交实际 3 项，统计与资格一致', async()=>{
    const items=restorationItems(67)
    items[0].definition.kind='vision'; items[0].itemId='vision'
    items[1].definition.kind='cache'; items[1].result={judgment:{status:'known',earned:0,max:1},evidence:{pass:false}}
    items[2].definition.kind='gpt_official'; items[2].result={judgment:'reference',evidence:{status:'unofficial',checks:[{name:'param_strictness',status:200,pass:false}]}}
    items[3].definition.kind='injection'; items[3].result={judgment:'unknown'}
    items[4].definition.kind='fingerprint_numeric'; items[4].result={judgment:'unknown'}
    items[5].result={judgment:'known',error:'旧记录附有错误文字'}
    for (const item of items.slice(6,42)) item.result={judgment:'not_asked'}
    for (const item of items.slice(42,47)) item.result={judgment:'not_applicable'}
    items[66]=video
    const total={score:47,max:100,complete:false,parts:[],reason:''}
    const report = saved({itemCounts:{done:66,error:1},summary:{totalScore:47,total,astraVideo:{read:'unknown',joint:'unknown'},verdict:{scoring_version:version,total,usage:{requests:48,known_requests:47,total_tokens:207377}}}})
    const calls=await openReport(report,items,'65')
    await settle()
    const fold=container.querySelector<HTMLDetailsElement>('.vision-card .hub-video-result details')!
    expect(fold).toBeTruthy()
    expect(container.textContent).toContain('磁盘查询暂时被占用')
    expect(top().disabled).toBe(true)
    expect(top().textContent).toBe('补测失败或未完成项')
    expect(container.textContent).not.toMatch(/本轮记录已读完|可补测 3 项|已用完本步骤/)
    await act(()=>fold.querySelector('summary')!.click())
    await click('继续读取回答')
    expect(container.querySelector('.vision-card .hub-video-result details')).toBe(fold)
    expect(fold.open).toBe(true)
    expect(fold.textContent).toContain('本次请求 2 次，其中自动重试 1 次 · 累计请求 6 次')
    expect(container.querySelector('.vision-card h3')?.textContent).toBe('识图与视频')
    const names=[...container.querySelectorAll('.probe-name')].map(x=>x.textContent)
    expect(names[names.indexOf('识图能力')+1]).toBe('视频专项')
    expect(container.textContent).toContain('已读取 67 条记录，本轮记录已读完。')
    expect(container.textContent).toContain('已报告 207377 Token · 48 次请求')
    expect(container.textContent).toContain('可补测 3 项，含请求失败 1 项、证据不足 2 项。')
    const hero=container.querySelector('.score-hero')!
    expect(hero.textContent).toContain('请求失败或证据不足')
    expect(hero.textContent).not.toContain('验证失败项')
    expect(top().textContent).toBe('补测失败或未完成项（3）')
    expect(container.querySelector('[data-item-id="custom:6"] button')).toBeNull()
    expect(container.querySelectorAll('.probe-state').length).toBeGreaterThan(5)
    const losses=container.querySelector('[aria-label="未通过或需要核实的项目"]')!
    expect(losses.textContent).toContain('紧凑题目2：已完成未通过')
    expect(losses.textContent).toContain('紧凑题目3：已完成未通过')
    expect(losses.textContent).toContain('视频专项：请求失败')
    await act(()=>{top().click();top().click()});await settle()
    const retries=calls.filter(c=>c.op==='retry')
    expect(retries).toHaveLength(1)
    expect(retries[0].params.itemIds).toEqual(['custom:4','custom:5','astra_video'])
    expect(calls.filter(c=>c.op==='items')).toHaveLength(15)
  })
  it('逐项补测防重复、被拒、受理未知按原编号确认、受理后只恢复读取，拒绝旧轮返回', async()=>{
    const report=saved()
    const hold={cursor:'skip',used:false,fail:undefined as (()=>void)|undefined}
    let reply!: (value?:unknown,error?:unknown)=>void
    const calls=await openReport(report,[video],'',[report],hold,{reply:(_,send)=>{reply=send}})
    const submit = () => container.querySelector<HTMLButtonElement>('.hub-video-result button')!
    await act(()=>{submit().click(); submit().click()}); await settle()
    expect(container.querySelector('.hub-video-result')?.textContent).toContain('正在确认补测是否受理')
    await act(()=>reply(undefined,{status:409,message:'账号已变化'}))
    expect(container.textContent).toContain('补测未受理')
    expect(submit().disabled).toBe(false)
    await act(()=>submit().click());await settle()
    await act(()=>reply(undefined,{status:503,message:'受理响应中断'}))
    expect(container.textContent).toContain('补测是否受理尚未确认')
    expect(submit().disabled).toBe(true)
    await click('用原操作确认补测受理')
    const retries=calls.filter(c=>c.op==='retry')
    expect(retries).toHaveLength(3)
    expect(retries[1].params).toEqual(retries[2].params)
    hold.cursor=''
    const retry={id:retries[1].params.retryId,expectedRetryId:'',acceptedAtMs:Date.now(),itemIds:['astra_video'],attemptsBefore:6}
    await act(()=>reply({...report,accepted:true,retry,status:'queued',executionPhase:'queued',finishConfirmed:false,processExited:false}))
    expect(container.textContent).toContain('补测已受理，等待执行。')
    await act(()=>hold.fail!())
    expect(container.textContent).toContain('读取本轮结果中断')
    expect(container.textContent).not.toMatch(/补测未受理|用原操作确认补测受理|本次补测完成|已用完本步骤/)
    await click('核查运行状态')
    expect(container.textContent).toContain('读到上轮报告')
    expect(top().disabled).toBe(true)
    expect(calls.filter(c=>c.op==='retry')).toHaveLength(3)
  })
  it('运行时不把 23 项等待和检测中项目算成失败，也不把读入 67 条当作完成',async()=>{
    const items=restorationItems(67)
    items.slice(44).forEach(item=>{item.status='queued';item.result={judgment:'unknown',error:'上一轮请求未完成'}})
    items[45].status='running'
    await openReport(saved({status:'running',executionPhase:'running',finishConfirmed:false,processExited:false,itemCounts:{done:44,queued:22,running:1}}),items)
    await settle()
    expect(container.textContent).toContain('已处理 44/67 项')
    expect(container.textContent).toContain('已读取 67 条记录，检测仍在进行。')
    expect(top().disabled).toBe(true)
    expect(top().textContent).toBe('补测失败或未完成项')
    expect(container.textContent).not.toMatch(/上一轮请求未完成|本轮记录已读完|可补测 \d+ 项/)
  })
  it('本轮耗时和累计分开，取消等待或旧时间无执行结论，未执行视频仍可补测',async()=>{
    const now=Date.now()
    const retry={id:'run',expectedRetryId:'',acceptedAtMs:now-5000,itemIds:['astra_video'],attemptsBefore:4}
    const timing={started_at:new Date(now-4000).toISOString(),finished_at:new Date(now-1773).toISOString(),total_ms:99661,last_run_ms:2227,runs:4}
    const report=saved({serverNow:now,retry,summary:{attempts:6,verdict:{scoring_version:version,timing}}})
    await render(report,[video])
    const progress=()=>container.querySelector('.hub-round-progress')!.textContent
    expect(progress()).toContain('本轮耗时 2.2 秒 · 累计耗时 1 分 39 秒')
    expect(progress()).toContain('视频专项 · 请求仍失败')
    expect(progress()).toContain('本轮请求 2 次')
    await render({...report,retry:{...retry,acceptedAtMs:now}},[video])
    expect(progress()).toContain('以前累计 1 分 39 秒')
    expect(progress()).not.toContain('本轮耗时')
    await render({...report,status:'cancelled',error:{operationResult:'not_started'}},[{...video,status:'queued'}])
    expect(progress()).toContain('本次未执行')
    expect(progress()).not.toMatch(/本轮耗时|本次补测完成|请求仍失败/)
    expect(container.querySelector<HTMLButtonElement>('.hub-video-result button')?.disabled).toBe(false)
  })
  it('运行逐题时间按服务端校时，切轮和暂停隐藏等待，旧轮或未问不计知识题次',async()=>{
    const now=Date.now()-600000
    const items=restorationItems(9)
    const report=saved({status:'running',executionPhase:'running',finishConfirmed:false,processExited:false,createdAtMs:now-180000,
      serverNow:now,retryWaitUntilMs:now+30000,retryRateLimited:true,
      retry:{id:'run',expectedRetryId:'',acceptedAtMs:now-120000,itemIds:items.slice(1).map(i=>i.itemId),attemptsBefore:4}})
    items.forEach((item,i)=>{
      item.definition.kind=i===8?'fingerprint_numeric':'knowledge'
      item.startedAtMs=now-(i===7?27000:35000)
      if(i<7)item.completedAtMs=now-30000
      if(i===1)item.result={judgment:'not_asked'}
      if(i>=7)item.status='running'
    })
    await render(report,items)
    const line=()=>container.querySelector('.hub-round-progress')!.textContent
    expect(line()).toContain('知识事件 · 本轮第 6 题 · 已等 27 秒')
    expect(line()).toContain('数字指纹 · 已等 35 秒')
    expect(line()).toContain('最近一项完成于')
    expect(line()).toContain('因限流暂停，约 30 秒')
    await render({...report,retryRateLimited:false,retryWaitUntilMs:now+5000},items)
    expect(line()).toContain('因请求错误暂停，约 5 秒')
    await render(report,items,true,true)
    expect(line()).not.toMatch(/暂停|正在检测|已等/)
    await render({...report,retryWaitUntilMs:now},items)
    expect(line()).not.toMatch(/暂停|已再次发送/)
  })
})
