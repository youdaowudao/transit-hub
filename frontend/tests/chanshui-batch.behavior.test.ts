// @vitest-environment jsdom
import { createRequire } from 'node:module'
import path from 'node:path'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import HubApp from '../../chanshui/web/components/HubApp'
import HubReportContent from '../../chanshui/web/components/HubReportContent'
import { astraVideoProtocol } from '../../chanshui/web/lib/hub-draft'
import { translateError } from '../../chanshui/web/lib/error-i18n'
import HubStats from '../../chanshui/web/components/HubStats'
import { I18nProvider, translate, type Lang } from '../../chanshui/web/lib/i18n'
import { reportPollDecision, GPT_PROTOCOL_NOTE, USAGE_COMPARISON_NOTE, CHART_NOTE, GPT_INJECTION_NOTE, NUMERIC_BUDGET_NOTE } from '../../chanshui/web/lib/hub-policy'
import { isWritableHubReport, reportVersion } from '../../chanshui/web/lib/hub-report-view'
import { restorationReport, restorationItems, restorationSettings } from './fixtures/chanshui-report-restoration'
import { approveFixtureStart } from './fixtures/chanshui-transfer'
import { resultCell, memberTimes, validBatchCounts } from '../../chanshui/web/lib/hub-batch-view'
import type { HubCatalog, HubBatchDetail, HubBatchMember, HubItem, HubReport } from '../../chanshui/web/lib/hub-types'

const versionNote = '新建普通检测报告的 scoring_version 为 {version}。总分由服务端保存。V15 正常结束时适用项目按实际结果计算总分，验证失败项计0；total.complete=false 表示证据并未全部取得，不阻止已保存的总分。取消、中断或执行中不发布最终分。知识与 Token 用量对比不计分。旧报告保留原题和原分数。'
const retryNote = 'V11、V12、V13、V14、V15 普通报告和 v0.1.99、v0.1.100、v0.1.106、v0.1.110 单问可在原报告补测符合条件的失败、待确认或未完成项。提交 itemIds、retryId 和 expectedRetryId。报告需已结束，批次需完成首次执行。成功结果保留，缓存补测独立执行六轮。名单报告和版本不受支持的报告可查看已保存结果，不能补测。'
const judgeNote = '已结束的 V11、V12、V13、V14、V15 普通报告可按 itemId 人工判定符合条件的模型自报或证据完整的缓存。单问不计分，无人工判定。名单报告和版本不受支持的报告可查看已保存结果，不能人工判定。'
const singleAskNote = '这是当前账号的一次独立问答，不计推理或总分。展开可查看原问题、完整回答和用量。符合条件的记录可在原报告补测。'
const ordinaryVersion = '2026-12-13-v15-hub'

it.each(['2026-12-10-v14-hub',ordinaryVersion])('%s batch result uses the stored contribution with incomplete evidence; pending/cancelled members never show a final score',version=>{
 const saved={totalScore:38,verdict:{scoring_version:version},total:{complete:false,parts:[
  {key:'thinking',applicable:true,known:true,points:3,max_points:12,contribution:10},
  {key:'strictness',applicable:true,known:false,points:7,max_points:15,contribution:28},
 ]},usage:{total_tokens:399131,requests:85,known_requests:81}};
 expect(resultCell(saved,'total',undefined,true)).toBe('38 分');
 expect(resultCell(saved,'strictness',undefined,true)).toContain('计入总分 28');
 expect(resultCell(saved,'strictness',undefined,true)).toContain('含验证失败');
 expect(resultCell(saved,'total',undefined,false)).toBe('本轮不公布最终分');
 expect(resultCell({...saved,totalScore:0},'total',undefined,true)).toBe('0 分');
 expect(resultCell(saved,'usage',undefined,true)).toContain('另有 4 次请求未提供完整用量');
 expect(resultCell(saved,'usage',undefined,true)).not.toContain('未确认');
});
it('shows the saved incomplete V13 score only for a confirmed finished batch member', () => {
  const saved = { totalScore: 68, verdict: { scoring_version: '2026-12-09-v13-hub' },
    total: { complete: false, parts: [
      { key: 'thinking', applicable: true, known: true, points: 5, max_points: 12, contribution: 19 },
      { key: 'strictness', applicable: true, known: false, points: 16, max_points: 17, contribution: 49 },
    ] } }
  expect(resultCell(saved, 'total', undefined, true)).toBe('68 分（含未验证项）')
  expect(resultCell(saved, 'thinking', undefined, true)).toBe('5/12（计入总分 19）')
  expect(resultCell(saved, 'strictness', undefined, true)).toBe('16/17（计入总分 49）')
  expect(resultCell(saved, 'total', undefined, false)).toBe('总分尚未确认')
  expect(resultCell(saved, 'thinking', undefined, false)).toBe('尚未确认')
  expect(resultCell(saved, 'strictness', undefined, false)).toBe('尚未确认')
  expect(resultCell({ ...saved, verdict: { scoring_version: '2026-12-09-v12-hub' } }, 'total', undefined, true)).toBe('总分尚未确认')
  const unscored = { totalScore: null, total: { complete: true, parts: [{ key: 'iq', applicable: false }] } }
  expect(resultCell(unscored, 'total', undefined, true)).toBe('本次不计总分')
  expect(resultCell({ totalScore: 0, total: { complete: true, parts: [] } }, 'total', undefined, true)).toBe('0 分')
})

it('distinguishes an omitted specialty from an older or incomplete batch summary', () => {
  const parts = ['fingerprint', 'iq', 'vision', 'injection', 'tools', 'web', 'thinking', 'cache'].map(key => ({ key, applicable: key === 'iq', known: true }))
  const summary = { verdict: { scoring_version: ordinaryVersion }, total: { parts } }
  const missing = '尚无板块汇总，请查看报告'
  expect(resultCell(summary, 'deepseek_official', undefined, true)).toBe('不适用／未选择')
  expect(resultCell(summary, 'deepseek_official', undefined, false)).toBe(missing)
  expect(resultCell({ ...summary, verdict: { scoring_version: 'older' } }, 'deepseek_official', undefined, true)).toBe(missing)
  expect(resultCell({ ...summary, total: { parts: parts.slice(0, 7) } }, 'deepseek_official', undefined, true)).toBe(missing)
  expect(resultCell({ ...summary, total: { parts: [...parts, { key: 'deepseek_official', applicable: true, known: false }] } },
    'deepseek_official', undefined, true)).toBe('尚未确认')
})

const require = createRequire(path.resolve(process.cwd(), '../chanshui/web/package.json'))
const React = require('react'), { createRoot } = require('react-dom/client')
let root: ReturnType<typeof createRoot>, container: HTMLDivElement, dispose: (() => void) | undefined
const act = async (fn: () => unknown = () => undefined) => { await React.act(async () => { await fn(); await new Promise(r => setTimeout(r, 0)) }) }
const settle = async () => { for (let i = 0; i < 6; i++) await act() }
const button = (text: string) => [...container.querySelectorAll('button')].find(b => b.textContent?.trim() === text)!
const click = async (text: string) => { const b = button(text); expect(b, text).toBeTruthy(); expect(b.disabled, text).toBe(false); await act(() => b.click()); await settle() }
const choose = async (label: string, value: string) => {
  const field = [...container.querySelectorAll('label')].find(l => l.firstChild?.textContent?.trim() === label)!;
  const trigger = field?.querySelector<HTMLButtonElement>('[role=combobox]'); expect(trigger, label).toBeTruthy();
  await act(() => trigger!.click()); await settle();
  const group = catalog.groups.find(g => g.id === value), account = catalog.groups.flatMap(g => g.accounts).find(a=>a.targetId===value);
  const name = (label.includes('分组') || label === 'Batch group') ? group?.name : `${account?.accountName} #${account?.accountId}`;
  const option = [...field.querySelectorAll<HTMLButtonElement>('[role=option]')].find(o => o.querySelector('span')?.textContent===name);
  expect(option, `下拉项应精确显示${name}，不能带逗号`).toBeTruthy(); await act(()=> option!.click()); await settle();
}
const check = async (label: string, scope: ParentNode = container) => { const input = [...scope.querySelectorAll('label')].find(l => l.textContent?.trim() === label)?.querySelector('input[type=checkbox]') as HTMLInputElement; expect(input, label).toBeTruthy(); await act(() => input.click()); await settle() }
const catalog: HubCatalog = { workspaceId: 'batch-fixture', groups: [
  { id: 'g', name: '分组甲', accounts: [{ targetId: 'a', accountId: 'a', accountName: '账号甲', protocol: 'chat' }, { targetId: 'b', accountId: 'b', accountName: '账号乙', protocol: 'chat' }] },
  { id: 'h', name: '分组乙', accounts: [{ targetId: 'a', accountId: 'a', accountName: '账号甲', protocol: 'chat' }] },
] }
const reply = (m: unknown) => window.dispatchEvent(new MessageEvent('message', { data: m, source: window, origin: location.origin }))
let calls: { op: string; params: any; guardStart?: boolean; afterStop?: boolean }[]
let sent: any[], generation = 1
let hideBeforeGuard = false
let success = false, created: HubBatchDetail | null = null
let queryPages = false, historyPaged = false
let reportSaved: any = null
let oldReport: ReturnType<typeof restorationReport> | null = null
let runtimeOverride: any = null
let holdCancel = false, releaseCancel: (()=>void) | undefined
let rejectedBatchMembers = ''
let settingsUnavailable = false
beforeEach(() => {
  vi.stubGlobal('React', React); vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
  vi.stubGlobal('matchMedia', () => ({ matches: true, addEventListener() {}, removeEventListener() {} }))
  vi.stubGlobal('requestAnimationFrame', () => 0); vi.stubGlobal('cancelAnimationFrame', () => undefined)
  container = document.createElement('div'); document.body.append(container); root = createRoot(container)
  localStorage.removeItem('transithub.chanshui.sections.v11:batch-fixture'); calls = []; sent = []; generation = 1; hideBeforeGuard = false; success = false; created = null; reportSaved = null; oldReport=null; queryPages = false; historyPaged=false; runtimeOverride = null; holdCancel = false; releaseCancel = undefined
  rejectedBatchMembers = ''; settingsUnavailable = false
})
afterEach(async () => { await act(() => root.unmount()); dispose?.(); dispose = undefined; container.remove(); localStorage.removeItem('transithub.chanshui.sections.v11:batch-fixture'); vi.restoreAllMocks(); vi.unstubAllGlobals() })
async function boot(lang?: Lang, video?: {models: string[], protocol: string}) {
  let persistedSettings = {revision: 3, timeoutSeconds: 120, concurrency: 32, memoryLimitMiB: 256, totalTimeoutSeconds: 3600, retries: 0, maxOutputTokens: 4096, maxAttempts: 128, ...(video && {protocol: video.protocol})};
  const listener = (event: MessageEvent) => {
    const m = event.data
    if (m?.kind === 'chanshui.READY') { reply({ kind: 'chanshui.BOOT', v: 1, generation, workspaceId: catalog.workspaceId, target: {}, visible: true, catalog }); return }
    if (m?.kind !== 'chanshui.request') return
    calls.push(m)
    const respond = (value: unknown) => reply({ kind: 'chanshui.response', v: 1, generation, id: m.id, ok: true, value })
    const reject = (error: unknown) => reply({ kind: 'chanshui.response', v: 1, generation, id: m.id, ok: false, error })
    if (video && m.op === 'models') { respond({models:video.models}); return }
    if (video && m.op === 'start') {
      if (!approveFixtureStart(m)) return
      sent.push(structuredClone(m.params))
      if (success) {
        reportSaved = restorationReport({reportId:m.params.reportId, model:m.params.model})
        respond(reportSaved)
      } else reject({status:503, operationResult:'unknown', message:'保存结果尚未确认'})
      return
    }
    if (m.op === 'start-batch') {
      if (hideBeforeGuard) reply({ kind: 'chanshui.VISIBILITY', v: 1, generation, visible: false })
      const protocols = m.params.tasks.map((t: any) => ({ targetId: t.targetId, groupId: t.groupId, protocol: 'chat' }))
      const guard = new CustomEvent('chanshui.before-start', { cancelable: true, detail: { generation, id: m.id, protocols } })
      if (!m.guardStart || window.dispatchEvent(guard)) { reject({ status: 409, operationResult: 'not_started', message: '检测清单或登录状态已变化，本次没有发送问题。' }); return }
      sent.push(structuredClone(m.params))
      if (rejectedBatchMembers) {
        reject({ status: 422, step: 'selection', detail: rejectedBatchMembers, operationResult: 'not_started',
          message: '批次清单中的型号没有适用项目，本次整批未创建。' })
        return
      }
      if (success) {
        const now = Date.now(), [a,b] = m.params.tasks;
        const common = {createdAtMs: now - 10000, status: 'done', phase: 'ended', finishConfirmed: true, accountName: '账号甲', groupName: '分组甲', summary: {total: {complete: true, parts:[{key:'fingerprint',applicable:true,known:true,points:1,max_points:2,contribution:5}]}, totalScore: 55, knowledge:{label:'待核查',status:'unknown',correct:1,total:3}}};
        const items = [{...common,...a,accountId:'a'}, {...common,...b,accountId:'b',accountName:'账号乙',status:'running',phase:'running',finishConfirmed:false,summary:{}}];
        const active = {...items[1],executionPhase:'running'};
        created = {batchId:m.params.batchId,createdAtMs:now-10000,firstFinishedAtMs:0,serverNow:now,observedAt:now,state:'running',counts:{total:2,ended:1,active:1,waiting:0,unconfirmed:0,complete:1,partial:0,abnormal:0,cancelled:0,retrying:0},sections:[{id:'iq',name:'推理题',count:2}],items,memberStates:items.map(row=>({reportId:row.reportId,status:row.status,phase:row.phase,finishConfirmed:row.finishConfirmed})),eta:null,etaReason:'可比较样本不足',runtime:{enabled:true,available:true,active}} as unknown as HubBatchDetail;
        reportSaved = {...restorationReport(), ...items[0], batchId:m.params.batchId,batchFirstFinishedAtMs:0,executionPhase:'ended',processExited:true,finishConfirmed:true};
        respond({batchId:m.params.batchId, reportIds:m.params.tasks.map((t:any)=>t.reportId),accepted:true,status:'queued'}); return;
      }
      reject({ status: 503, operationResult: 'unknown', message: '保存结果尚未确认' }); return
    }
    if (m.op === 'batch') {
      if (!created || m.params.batchId !== created.batchId) { reject({ status: 404, message: '暂未找到此批次' }); return }
      let items = created.items.filter(row => (!m.params.targetId || row.targetId===m.params.targetId) && (!m.params.model || row.model===m.params.model));
      respond({...created,serverNow:Date.now(),items,nextOffset:null,runtime:runtimeOverride ?? created.runtime}); return;
    }
    if (m.op === 'cancel') {
      const done = () => respond({reportId:m.params.reportId,status:'stopping',executionPhase:'stopping',processExited:false});
      if (holdCancel) releaseCancel = done; else done(); return;
    }
    if (m.op === 'report' && oldReport?.reportId===m.params.reportId) {respond(oldReport);return}
    if (m.op === 'report' && reportSaved) {respond(reportSaved);return}
    if (m.op === 'items') { respond({items:restorationItems(1).map(i=>({...i,status:'error',result:{...i.result,error:'隔离失败'}}))}); return }
    if (m.op === 'questions' && queryPages) { respond(m.params.cursor ? {items:[{id:'q2',title:'后页题目',kind:'iq',enabled:true,revision:1,order:2}]} : {items:[{id:'q1',title:'首页题目',kind:'iq',enabled:true,revision:1,order:1}],nextCursor:'q2'}); return }
    if (m.op === 'settings' && settingsUnavailable) {reject({status:503,message:'隔离设置读取失败'});return;}
    if (m.op === 'save-settings') { expect(m.params.revision).toBe(persistedSettings.revision); persistedSettings = {...m.params,revision:persistedSettings.revision+1}; respond(persistedSettings);return; }
    const context = { workspaceId: catalog.workspaceId, targetId: m.params.targetId, groupId: m.params.groupId, baseURL: 'https://fixture.invalid', protocol: 'chat' }
    const values: Record<string, unknown> = { runtime: runtimeOverride ?? created?.runtime ?? { enabled: true, available: true, active: null }, settings: persistedSettings, reports: { items: oldReport ? [oldReport] : [], ...(historyPaged && m.params.scope==='archive' && {nextCursor:'next'}) }, batches: { items: created ? [created] : [], ...(historyPaged && m.params.scope==='archive' && {nextCursor:'next'}) }, context: { ...context, canRun: true, expectedContext: context }, models: { models: ['Model-X', 'model-y'] }, questions: { items: [] }, 'reference-info': {} }
    respond(values[m.op] ?? {})
  }
  window.addEventListener('message', listener); dispose = () => window.removeEventListener('message', listener)
  const app = React.createElement(HubApp)
  await act(() => root.render(lang ? React.createElement(I18nProvider, { fixedLang: lang }, app) : app)); await settle()
}
async function selectBatch() {
  await click('批量检测'); await choose('批量分组', 'g')
  await check('账号甲 #a'); await check('账号乙 #b')
  const accounts = [...container.querySelectorAll('[data-batch-account]')]
  expect(accounts).toHaveLength(2)
  await check('Model-X', accounts[0]); await check('model-y', accounts[1])
  await click('核对检测清单')
  expect(container.textContent).toContain('本批将创建2份报告')
  expect(sent).toHaveLength(0)
}
const videoModel = 'org/GPT-6.3-ASTRA-xhigh'
it('视频专项使用完整型号和已核对的接口，检测设置优先，缺少上下文时不提供入口',()=>{
  const auto = {...restorationSettings,protocol:'auto'}
  for (const suffix of ['', '-none', '-minimal', '-low', '-medium', '-high', '-xhigh']) {
    expect(astraVideoProtocol('  org/provider/GPT-6.3-ASTRA'+suffix+'  ',auto,'chat')).toBe('Responses')
  }
  for (const name of ['', 'astra', 'gpt-6.3-luna','gpt-6.3-terra','gpt-6.2-astra','agpt-6.3-astra','gpt-6.3-astra-high-low','gpt-6.3-astra-max','gpt-6.3-astra/other']) {
    expect(astraVideoProtocol(name,auto,'openai')).toBeUndefined()
  }
  expect(astraVideoProtocol(videoModel, null, 'openai')).toBeUndefined()
  expect(astraVideoProtocol(videoModel, auto)).toBeUndefined()
  expect(astraVideoProtocol(videoModel, restorationSettings, 'chat')).toBe('Chat')
  expect(astraVideoProtocol(videoModel, {...auto,protocol:'openai'}, 'anthropic')).toBe('Responses')
})
const videoFailure = '核对第 3 轮视频响应。已尝试回传画面和声音。已读到 4 段数字画面，完整返回 2 段声音。核对需要四段画面和至少三段完整声音。请查看读取记录后补测。'
async function showVideo(joint:string, patch:Partial<HubReport>={}, itemPatch:Partial<HubItem>={}, complete=true, lang:Lang='zh') {
  const astraVideo = {read:'pass',joint}
  const total = {score:null,max:100,parts:[],complete:true,reason:''}
  const report = restorationReport({model:videoModel, status:joint === 'unknown' ? 'partial' : 'done',finishConfirmed:true,executionPhase:'ended',
    summary:{totalScore:null, total, verdict:{scoring_version:ordinaryVersion,total},astraVideo}, ...patch})
  const item: HubItem = {
    itemId:'astra_video',sectionId:'astra_video',status:joint === 'unknown' ? 'error' : 'done',attempts:6,
    definition:{...restorationItems(1)[0].definition,id:'astra_video',kind:'astra_video',judge:{type:'astra_video'},maxScore:0,title:'视频专项'},
    prompt:'按 2、1、3、4 声的顺序',expected:'19 72 38 46',
    result:{answer:joint==='fail'?'72 19 38 46':'19 72 38 46',judgment:{status:joint==='unknown'?'unknown':'reference'},
      error:joint==='unknown'?videoFailure:'',evidence:{...astraVideo,visualSegments:4,audioSegments:joint==='unknown'?2:3,
        reads:[{round:1,type:'metadata',state:'confirmed'},{round:2,type:'read',state:'confirmed',start:0,end:8,frames:[0,2,4,6],crop:[160,60,320,240],audioStart:0,audioEnd:joint==='unknown'?4:6},
          {round:3,type:'read',start:6,end:8,state:'sent'},{round:4,type:'read',state:'requested'}]}},...itemPatch,
  }
  const onRetry = vi.fn()
  const content=React.createElement(HubReportContent,{report,items:[item],complete,itemsReadVersion:complete?reportVersion(report):'',
    call:vi.fn().mockResolvedValue({}),onRetry,retryDisabled:!report.finishConfirmed,readHold:false,retryHold:false,onRefresh:vi.fn()})
  await act(()=>root.render(React.createElement(I18nProvider,{fixedLang:lang},content)))
  return onRetry
}
it('视频专项答错有两行和逐轮范围，三段声音只能推断第四段，进度明细和失败清单一致，不能补测或改分',async()=>{
  await showVideo('fail')
  expect(container.querySelector('.probe-state')?.textContent).toContain('未通过')
  const detail=container.querySelector('[data-item-id="astra_video"]')!
  expect(detail.querySelector('summary')?.textContent).toContain('视频协议读取通过音视频联合推理未通过')
  await act(()=>detail.querySelector('summary')!.click())
  for (const part of ['按 2、1、3、4 声的顺序','19 72 38 46','72 19 38 46','6 次请求','取到 4/4 段数字画面，完整返回 3/4 段声音','剩余一段的声数可以推断',
      '第 2 轮','请求范围 0–8 秒','0, 2, 4, 6','160, 60, 320, 240','声音范围 0–6 秒','回传已确认','已尝试回传，尚未确认','只收到请求']) expect(detail.textContent).toContain(part)
  expect(detail.textContent).not.toMatch(/完整返回 4\/4 段声音|补测此项|人工判为|原始检测证据/)
  expect(container.querySelector('[aria-label="未通过或需要核实的项目"]')?.textContent).toContain('数字或顺序与参考答案不符')
})
it('视频专项未确认可以从明细和失败清单补测原项目，没有错误数字分或人工判分',async()=>{
  const onRetry=await showVideo('unknown')
  expect(container.querySelector('.probe-state')?.textContent).toContain('未确认')
  expect(container.querySelector('.timeline')?.textContent).not.toContain('部分项目验证失败')
  expect(container.querySelector('.score-hero')?.textContent).not.toMatch(/视频专项\s*\d\/2/)
  const loss=container.querySelector('[aria-label="未通过或需要核实的项目"]')!
  expect(loss.textContent).toContain(videoFailure)
  await act(()=>loss.querySelector('summary')!.click())
  for(const scope of [loss,container.querySelector('.hub-video-result')!]){
    expect(scope.textContent).toContain('音视频联合推理未确认')
    expect(scope.textContent).toContain('用原短片和原问题重测这两项')
    expect(scope.textContent).not.toMatch(/数字或顺序与参考答案不符|人工判为/)
    const retry=[...scope.querySelectorAll('button')].find(b=>b.textContent==='补测此项')!
    await act(()=>retry.click())
  }
  expect(onRetry.mock.calls).toEqual([[['astra_video']],[['astra_video']]])
})
it('视频专项明确拒绝和名单拦截的结论、详情和补测入口分开显示',async()=>{
  const astraVideo = {read:'unsupported',joint:'unknown'}
  const total = {score:null,max:100,parts:[],complete:true,reason:''}
  const summary = {totalScore:null,total,verdict:{scoring_version:ordinaryVersion,total}}
  const error = '第 1 轮视频请求。未发送画面和声音。上游拒绝视频读取，提示为『video_read unavailable』。请核对账号是否支持视频工具后补测。'
  await showVideo('unknown',{summary:{...summary,astraVideo}},{result:{error,judgment:{status:'unknown'},evidence:{...astraVideo,reads:[],visualSegments:0,audioSegments:0}}})
  expect(container.querySelector('.score-hero')?.textContent).toContain('读取接口不支持 · 联合推理未确认')
  expect(container.querySelector('.probe-state')?.textContent).toContain('接口不支持')
  expect(container.querySelector('.hub-video-result')?.textContent).toContain('补测此项')
  expect(container.querySelector('.hub-video-result')?.textContent).toContain('video_read unavailable')
  await showVideo('pass',{summary:{...summary,blacklist:{reason:'命中名单'}}},{attempts:0,result:{evidence:{status:'blocked',reason:'命中名单'}}})
  expect(container.querySelector('.probe-state')?.textContent).toContain('未发送请求')
  expect(container.querySelector('.hub-video-result')?.textContent).toContain('命中名单')
  expect(container.textContent).not.toMatch(/视频专项\s*\d\/2|音视频联合推理|补测此项/)
})
it('视频专项补测中、已停止和分页未读完不显示上次成绩，未执行不产生新结论',async()=>{
  const retry={id:'retry',expectedRetryId:'',itemIds:['astra_video'],attemptsBefore:6,acceptedAtMs:0}
  for (const active of [true,false]) {
    await showVideo('pass',{status:active?'running':'cancelled',executionPhase:active?'running':'ended',finishConfirmed:!active,processExited:!active,retry},{status:'queued'})
    expect(container.querySelector('.score-hero')?.textContent).not.toContain('视频专项')
    expect(container.querySelector('.hub-video-result summary')?.textContent).not.toContain('通过')
    expect(container.querySelector('.hub-video-result')?.textContent).toContain('上次结果')
    expect(container.querySelector('.probe-state')?.textContent).toContain(active?'等待中':'本次未执行')
  }
  await showVideo('pass',{retry},{},false)
  expect(container.textContent).not.toMatch(/视频专项 2\/2|音视频联合推理通过/)
})
it.each(['zh','zh-Hant','en','ko','ja','ru'] as const)('视频专项 %s 逐轮诊断保留具体原因和预算', async lang=>{
  await showVideo('unknown',{}, {},true,lang)
  const tr=(source:string,vars?:Record<string,string|number>)=>translate(lang,source,vars)
  const detail=container.querySelector('.hub-video-result')!
  expect(detail.textContent).toContain(tr('视频协议读取'))
  expect(detail.textContent).toContain(translateError(videoFailure,tr))
  const rejected=translateError('第 1 轮视频请求。未发送画面和声音。上游拒绝视频读取，提示为『video_read unavailable』。请核对账号是否支持视频工具后补测。',tr)
  const limit=translateError('第 2 轮视频请求。已尝试回传画面和声音。本轮达到 16384 Token 上限，未收到完整回答。请核对输出预算后补测。',tr)
  expect(rejected).toContain('video_read unavailable')
  expect(limit).toContain('16384')
  if(lang!=='zh') expect([rejected,limit,translateError(videoFailure,tr)].join()).not.toMatch(/视频请求|核对第|未发送画面和声音|请核对输出预算|完整返回 2 段声音/)
})
const videoOptions = {models:[videoModel,'gpt-6.3-luna','gpt-6.3-astra'],protocol:'auto'}
const videoBox = () => container.querySelector<HTMLInputElement>('.hub-video-option input')
const frozenList = () => container.querySelector('[aria-label="本批冻结清单"]')
async function enterVideoModel(value:string) {
  const field = container.querySelector<HTMLInputElement>('#model')!
  await act(() => {
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value')!.set!.call(field,value)
    field.dispatchEvent(new Event('input',{bubbles:true}))
  })
}
it('视频专项只有手动勾选才提交，切换、快捷选择及新建会清除，原号重试使用原请求', async ({onTestFinished}) => {
  Element.prototype.scrollIntoView = vi.fn()
  onTestFinished(() => { Reflect.deleteProperty(Element.prototype,'scrollIntoView') })
  const preferences = 'transithub.chanshui.sections.v11:batch-fixture'
  localStorage.setItem(preferences, '["astra_video"]')
  await boot(undefined, videoOptions)
  expect(container.textContent).not.toContain('视频专项')
  await choose('分组','g'); await choose('账号','a')
  expect(videoBox()?.checked).toBe(false)
  expect(button('开始检测').disabled).toBe(true)
  await check('视频专项')
  expect(container.textContent).toContain('本次有 1 份报告检测视频')
  expect(container.textContent).toContain('已保存的 4096 Token')
  expect(container.querySelector('.hub-section-picker')?.textContent).not.toContain('预计用量')
  await check('识图')
  expect(container.textContent).toContain('其他项目预计用量')
  expect(JSON.parse(localStorage.getItem(preferences)!)).toEqual(['vision'])
  await enterVideoModel('gpt-6.3-astra')
  expect(videoBox()?.checked).toBe(false)
  await check('视频专项'); await click('仅测识图与推理')
  expect(videoBox()?.checked).toBe(false)
  await check('视频专项'); await choose('账号','b')
  expect(videoBox()?.checked).toBe(false)
  await check('视频专项'); await click('批量检测')
  expect(container.textContent).not.toContain('视频专项')
  await click('单次检测'); expect(videoBox()?.checked).toBe(false)
  await check('识图',container.querySelector('.connection-card')!)
  await check('推理题',container.querySelector('.connection-card')!)
  await check('视频专项'); await click('开始检测')
  expect(sent[0]).toMatchObject({targetId:'b',model:videoModel,selectedSectionIds:['astra_video'],selectedQuestionIds:[]})
  await enterVideoModel('gpt-6.3-terra')
  expect(videoBox()).toBeNull()
  expect(container.querySelector('[aria-label="普通检测受理"]')?.textContent).toContain(videoModel)
  success = true
  await click('用原编号重试受理')
  expect(sent).toEqual([sent[0],sent[0]])
  await click('新建检测'); await enterVideoModel(videoModel)
  expect(videoBox()?.checked).toBe(false)
  expect(calls.some(c => c.op === 'questions' && c.params.kind === 'astra_video')).toBe(false)
})
it.each([['chat','Chat'],['anthropic','Messages']])('视频专项在 %s 下只对选中的目标型号说明需要 Responses',async(protocol,label)=>{
  await boot(undefined, {...videoOptions,protocol})
  await choose('分组','g'); await choose('账号','a')
  expect(videoBox()).toBeNull()
  expect(container.textContent).toContain('此账号当前使用 '+label+'。视频专项需要 Responses')
  await enterVideoModel('gpt-6.3-astra-max')
  expect(container.textContent).not.toContain('视频专项')
  await click('批量检测'); await choose('批量分组','g'); await check('账号甲 #a')
  expect(container.textContent).not.toContain('视频专项')
  await check(videoModel)
  expect(videoBox()).toBeNull()
  expect(container.querySelector('[data-batch-account]')?.textContent).toContain('此账号当前使用 '+label+'。视频专项需要 Responses')
})
it('视频专项批量部分选题按实际组合计数，旧型号首行空卷时阻止确认，选普通题后冻结和重试均不扩选',async()=>{
  queryPages = true
  await boot(undefined,videoOptions)
  await click('批量检测'); await choose('批量分组','g'); await check('账号甲 #a')
  await check('gpt-6.3-luna')
  expect(videoBox()).toBeNull()
  await check(videoModel); await check('视频专项'); await check('选择部分题目')
  expect(button('核对检测清单').disabled).toBe(true)
  expect(container.textContent).toContain('第 1 项不能检测视频')
  expect(frozenList()).toBeNull()
  expect(sent).toHaveLength(0)
  await click('推理题 · 读取题目'); await click('下一页题目'); await check('后页题目')
  expect(container.textContent).not.toContain('不能检测视频')
  await click('核对检测清单')
  expect(frozenList()?.textContent).toContain('视频专项只用于其中 1 份')
  expect(frozenList()?.textContent).toContain('已选择1题：后页题目')
  expect(frozenList()?.textContent).not.toContain('astra_video')
  expect([...frozenList()!.querySelectorAll('li')].map(li=>li.textContent?.includes('视频专项'))).toEqual([false,true])
  await click('开始本批检测')
  expect(sent[0].selectedQuestionIds).toEqual(['q2','astra_video'])
  expect(sent[0].selectedSectionIds).toContain('astra_video')
  await click('单次检测'); await click('批量检测')
  expect(frozenList()?.textContent).toContain('视频专项只用于其中 1 份')
  await click('查询本批受理结果')
  expect(sent).toHaveLength(1)
  await click('用原编号重试受理')
  expect(sent).toEqual([sent[0],sent[0]])
})
it('视频专项批量清除未受理选择，普通题全空也能单独冻结并提交视频，结果和历史复用原摘要',async()=>{
  localStorage.setItem('transithub.chanshui.sections.v11:batch-fixture','[]')
  await boot(undefined,videoOptions)
  await click('批量检测'); await choose('批量分组','g'); await check('账号甲 #a')
  await check(videoModel); await check('视频专项'); await check('gpt-6.3-astra')
  expect(videoBox()?.checked).toBe(false)
  await check('视频专项'); await click('核对检测清单')
  await click('单次检测'); await click('批量检测')
  expect(frozenList()).toBeNull()
  expect(videoBox()?.checked).toBe(false)
  await check('选择部分题目'); await check('视频专项'); await click('核对检测清单')
  expect(frozenList()?.textContent).toContain('视频专项只用于其中 2 份')
  expect(container.textContent).not.toContain('全部已启用题目')
  expect(frozenList()?.textContent).not.toContain('预计用量')
  success = true
  await click('开始本批检测')
  expect(sent[0]).toMatchObject({selectedSectionIds:['astra_video'],selectedQuestionIds:['astra_video']})
  const summary = {totalScore:null,total:{complete:true,parts:[]},verdict:{scoring_version:ordinaryVersion},astraVideo:{read:'pass',joint:'fail'}}
  created!.sections = [{id:'astra_video',name:'视频专项',count:2}]
  created!.items.forEach(row => {row.summary = summary})
  oldReport = restorationReport({model:videoModel,executionPhase:'ended',finishConfirmed:true,summary})
  await click('检测结果')
  expect(container.querySelector('.hub-batch-view')?.textContent).toContain('视频专项只用于其中 2 份')
  const rows = [...container.querySelectorAll('[data-batch-report-id]')]
  expect(rows[0].textContent).toContain('本次不计总分 · 视频专项 1/2')
  expect(rows[1].textContent).not.toContain('视频专项')
  await click('查找更早记录')
  expect(container.querySelector('[data-archive-report-id]')?.textContent).toContain('本次不计总分 · 视频专项 1/2')
  expect(calls.some(c => c.op === 'items')).toBe(false)
})
it('GPT 专项由用户明确勾选，单次与批量复用选择，Chat 的清单不增加适用报告', async () => {
  await boot()
  const stored = () => JSON.parse(localStorage.getItem('transithub.chanshui.sections.v11:batch-fixture') ?? '[]')
  expect(container.querySelector('.hub-section-picker')?.textContent).not.toContain('最多另发 4 次请求')
  await check('GPT 协议核对')
  expect(stored()).toContain('gpt_official')
  expect(container.querySelector('.hub-section-picker')?.textContent).toContain('最多另发 4 次请求')
  await selectBatch()
  const frozen = container.querySelector('[aria-label="本批冻结清单"]')!
  expect(frozen.textContent).toContain('0/2 份报告适用')
  expect(frozen.textContent).toContain('本批推理题每题独立，可以同时问。')
  expect(frozen.textContent).toContain('最多另发 4 次请求')
  await click('开始本批检测')
  expect(sent[0].selectedSectionIds).toContain('gpt_official')
})
it('批量组合确认前只读取选中账号，单问仍可进入；未知受理查询404不换号且重试为冻结原清单', async () => {
  await boot(); await selectBatch()
  expect(calls.filter(c => c.op === 'context')).toHaveLength(2)
  expect(calls.filter(c => c.op === 'models')).toHaveLength(2)
  expect(container.textContent).toContain('单问单答')
  await click('开始本批检测'); expect(sent).toHaveLength(1)
  const frozen = sent[0]
  expect(frozen.selectedSectionIds).not.toContain('gpt_official')
  expect(frozen).toMatchObject({ conversation: false, settingsRevision: 3, tasks: [{ targetId: 'a', groupId: 'g', model: 'Model-X' }, { targetId: 'b', groupId: 'g', model: 'model-y' }] })
  expect(frozen.batchId).toMatch(/^[0-9a-f]{32}$/)
  expect(new Set(frozen.tasks.map((t: any) => t.reportId)).size).toBe(2)
  await click('查询本批受理结果'); expect(sent).toHaveLength(1)
  expect(container.textContent).toContain(frozen.batchId)
  await click('用原编号重试受理'); expect(sent).toEqual([frozen, frozen])
  expect(calls.filter(c => c.op === 'context')).toHaveLength(2)
})
function questionMode() {
  const field = [...container.querySelectorAll('fieldset')].find(item =>
    !item.closest('[hidden]') && item.querySelector(':scope > legend')?.textContent === '推理题怎么问')
  expect(field?.closest('.hub-section-picker')).toBeNull()
  const buttons = [...field!.querySelectorAll<HTMLInputElement>('input[type=radio]')]
  expect(buttons.map(input => input.closest('label')?.textContent?.trim())).toEqual(['同一对话，逐题问', '每题独立，并行问（默认）'])
  expect(buttons[0].name).toBeTruthy()
  expect(buttons[0].name).toBe(buttons[1].name)
  return { field: field!, shared: buttons[0], separate: buttons[1] }
}

it('选全检测项目不会改问法，两边题目相同，切换和快捷预设不发请求', async () => {
  await boot()
  expect(container.textContent).not.toContain('完整多轮对话（可选）')
  expect(questionMode().separate.checked).toBe(true)
  const boxes = () => [...container.querySelectorAll<HTMLInputElement>('.hub-section-picker input[type=checkbox]')]
  for (const box of boxes()) if (!box.checked) await act(() => box.click())
  expect(boxes().length).toBeGreaterThan(5)
  expect(boxes().every(box => box.checked)).toBe(true)
  const {field,shared,separate} = questionMode()
  expect(field.textContent).toContain('两种方式测的题一样')
  expect(field.textContent).toContain('缓存用自己的对话，连续问 6 次')
  const before = calls.length
  await act(() => shared.click())
  expect([shared.checked,separate.checked]).toEqual([true,false])
  expect(field.textContent).toContain('等上一题答完再问下一题')
  expect(field.textContent).toContain('问完 Q3 或 Q6 后还会各聊两句')
  expect(field.textContent).toContain('直接看这段对话的缓存记录，不再另问')
  expect(field.textContent).not.toContain('缓存用自己的对话')
  expect(boxes().every(box => box.checked)).toBe(true)
  await act(() => separate.click())
  expect([shared.checked,separate.checked]).toEqual([false,true])
  expect(field.textContent).toContain('不用等上一题回答，也不穿插闲聊')
  expect(field.textContent).not.toContain('还会各聊两句')
  await act(() => shared.click())
  await click('仅测识图与推理')
  expect(separate.checked).toBe(true)
  expect(boxes().filter(box => box.checked).map(box => box.closest('label')?.textContent)).toEqual(['推理题','识图'])
  expect(calls.length).toBe(before)
})

it('未选推理题的批量清单不承诺询问推理题', async () => {
  await boot()
  await check('推理题')
  await selectBatch()
  const summary = container.querySelector('[aria-label="本批冻结清单"]')!
  expect(summary.textContent).not.toContain('本批推理题')
  expect(summary.textContent).not.toContain('每份报告中的推理题')
})

it('新建单次和批量共享底部执行说明，默认独立并行，显示已保存而不是草稿值',async()=>{
  await boot()
  const hint=()=>[...container.querySelectorAll('details')].find(d=>d.querySelector('summary')?.textContent==='检测怎么执行与等待')!
  expect(questionMode().separate.checked).toBe(true)
  expect(hint()?.open).toBe(false)
  expect(hint().textContent).toContain('当前已保存：上游并发 32')
  expect(hint().textContent).toContain('V14 和 V15 都支持这两种问法')
  expect(hint().textContent).toContain('没有推理对话或补测缓存时，才单独连续问 6 次')
  expect(hint().textContent).toContain('固定型号题组和已选定的独立知识题可以同时问')
  expect(hint().textContent).toContain('深度体检内部最多同时处理三项')
  const before=calls.length
  await act(()=>{hint().querySelector('summary')!.click()})
  expect(hint().open).toBe(true)
  expect(calls.length).toBe(before)
  const input=container.querySelector<HTMLInputElement>('#hub-start-concurrency')!
  await act(()=>{Object.getOwnPropertyDescriptor(window.HTMLInputElement.prototype,'value')!.set!.call(input,'100');input.dispatchEvent(new Event('input',{bubbles:true}));});await settle()
  expect(hint().textContent).toContain('当前已保存：上游并发 32')
  expect(hint().textContent).not.toContain('当前已保存：上游并发 100')
  await click('保存并发')
  expect(hint().textContent).toContain('当前已保存：上游并发 100')
  await click('批量检测')
  expect(container.querySelectorAll('details').length).toBeGreaterThan(0)
  expect([...container.querySelectorAll('details')].filter(d=>d.querySelector('summary')?.textContent==='检测怎么执行与等待')).toHaveLength(1)
  expect(questionMode().separate.checked).toBe(true)
  await act(() => questionMode().shared.click())
  expect(questionMode().shared.checked).toBe(true)
  await choose('批量分组','g'); await check('账号甲 #a')
  await check('Model-X',container.querySelector('[data-batch-account]')!)
  await click('核对检测清单')
  const locked = questionMode().shared
  const summary = container.querySelector('[aria-label="本批冻结清单"]')!
  expect(locked.matches(':disabled')).toBe(true)
  expect(summary.textContent).toContain('本批每份报告中的推理题都在同一段对话里逐题问。')
  await click('单次检测')
  expect(questionMode().shared.name).not.toBe(locked.name)
  expect(questionMode().shared.checked).toBe(true)
  await act(() => questionMode().separate.click())
  expect(questionMode().separate.checked).toBe(true)
  await click('批量检测')
  expect(questionMode().shared.checked).toBe(true)
  expect(summary.textContent).not.toContain('本批推理题每题独立')
  await click('开始本批检测')
  expect(sent[0]).toMatchObject({conversation:true})
  await click('用原编号重试受理')
  expect(sent[1]).toEqual(sent[0])
})
it('新建页执行说明在已保存设置读取失败时不猜测当前值',async()=>{
  settingsUnavailable=true
  await boot()
  const hint=[...container.querySelectorAll('details')].find(d=>d.querySelector('summary')?.textContent==='检测怎么执行与等待')!
  expect(hint.textContent).toContain('尚未读到已保存的运行设置')
  expect(hint.textContent).not.toContain('当前已保存：上游并发')
  expect(calls.filter(c=>c.op==='save-settings')).toHaveLength(0)
  settingsUnavailable=false
  await click('重试读取设置')
  expect(hint.textContent).toContain('当前已保存：上游并发 32')
  expect(hint.textContent).not.toContain('尚未读到已保存的运行设置')
})
it('已保存的并发改变后旧批次清单必须重新核对，受理未知时不能修改并发',async()=>{
 await boot();await selectBatch();
 const concurrency=()=>container.querySelector<HTMLInputElement>('#hub-start-concurrency')!;
 expect(concurrency().value).toBe('32');
 await act(()=>{Object.getOwnPropertyDescriptor(window.HTMLInputElement.prototype,'value')!.set!.call(concurrency(),'100');concurrency().dispatchEvent(new Event('input',{bubbles:true}));});await settle();
 expect(button('开始本批检测').disabled).toBe(true);
 await click('保存并发');
 expect(calls.filter(c=>c.op==='save-settings')).toHaveLength(1);
 expect(calls.find(c=>c.op==='save-settings')?.params).toMatchObject({revision:3,concurrency:100,totalTimeoutSeconds:3600,memoryLimitMiB:256});
 expect(button('开始本批检测')).toBeUndefined();
 expect(sent).toHaveLength(0);
 expect(container.textContent).toContain('运行设置已更新，请重新核对检测清单');
 await click('核对检测清单');await click('开始本批检测');
 expect(sent).toHaveLength(1);expect(sent[0].settingsRevision).toBe(4);
 expect(concurrency().disabled).toBe(true);
 await click('用原编号重试受理');expect(sent).toEqual([sent[0],sent[0]]);
});
it('确认后变为不可见时同源同步保护拒绝首次发送与原号重试', async () => {
  await boot(); await selectBatch(); hideBeforeGuard = true
  await click('开始本批检测'); expect(sent).toHaveLength(0)
  expect(container.textContent).not.toContain('任务已保存并排队')
})
it.each([false, true])('确定的批次适用范围拒绝解除等待并映射原清单序号，原号重放=%s', async replay => {
  await boot(); await selectBatch()
  if (replay) {
    await click('开始本批检测')
    const original = sent[0]
    rejectedBatchMembers = '2'
    await click('用原编号重试受理')
    expect(sent).toEqual([original, original])
  } else {
    rejectedBatchMembers = '2'
    await click('开始本批检测')
    expect(sent).toHaveLength(1)
  }
  expect(container.textContent).toContain('本次整批未创建')
  expect(container.textContent).toContain('不适用的型号：2. model-y。')
  expect(button('用原编号重试受理')).toBeUndefined()
  expect(button('核对检测清单').disabled).toBe(false)
  const originalBatchId = sent[0].batchId
  const accounts = [...container.querySelectorAll('[data-batch-account]')]
  await check('model-y', accounts[1]); await check('Model-X', accounts[1])
  rejectedBatchMembers = ''
  success = true
  await click('核对检测清单')
  expect(container.textContent).toContain(originalBatchId)
  await click('开始本批检测')
  expect(sent.at(-1)).toMatchObject({ batchId: originalBatchId, tasks: [
    { targetId: 'a', model: 'Model-X' }, { targetId: 'b', model: 'Model-X' },
  ] })
  expect(container.textContent).toContain('批次详情')
})
it('带执行阶段的旧终态不得提前结束等待，确认截止到期不会继续读取', () => {
  expect(reportPollDecision({ status: 'done', processExited: true, executionPhase: 'saving_end', finishConfirmed: false, recoveryDeadlineMs: 40000 } as any, null, 200).poll).toBe(true)
  expect(reportPollDecision({ status: 'done', processExited: true, executionPhase: 'paused', finishConfirmed: false, recoveryReason: '写入失败' } as any, null, 200)).toMatchObject({ poll: false, message: expect.stringContaining('写入失败') })
  expect(reportPollDecision({ status: 'running', processExited: false, executionPhase: 'stopping', stopConfirmDeadlineMs: 15000 } as any, null, 15000)).toMatchObject({ poll: false, message: expect.stringContaining('尚未确认') })
})

const setInput = async (input: HTMLInputElement, value: string) => { await act(() => {Object.getOwnPropertyDescriptor(HTMLInputElement.prototype,'value')!.set!.call(input,value); input.dispatchEvent(new Event('input',{bubbles:true}));}); await settle() };
it('成功受理进入同主区批次，结果总览不读逐题；筛选返回原报告后恢复，首次结束前补测禁用；切旧单次无返回批次', async () => {
  oldReport={...restorationReport(),reportId:'f'.repeat(32),accountName:'隔离旧单次报告',createdAtMs:Date.now()};
  await boot(); success = true; await selectBatch(); await click('开始本批检测');
  expect(container.textContent).toContain('已结束1/2，尚余1份'); expect(calls.filter(c=>c.op==='items')).toHaveLength(0);
  expect(container.textContent).not.toContain('检测怎么执行与等待');
  expect(container.querySelectorAll('[data-batch-id]')).toHaveLength(1);
  expect(calls.filter(c=>c.op==='reports').every(c=>c.params.reportType==='single')).toBe(true);
  await click('检测结果'); expect(container.textContent).toContain('数字/行为指纹'); expect(container.textContent).toContain('1/2（计入总分 5）');
  expect(calls.filter(c=>c.op==='items')).toHaveLength(0);
  await setInput(container.querySelector<HTMLInputElement>('input[name=model]')!, 'Model-X'); await click('应用筛选');
  expect(container.querySelectorAll('[data-batch-report-id]')).toHaveLength(1); expect(container.textContent).toContain('已结束1/2，尚余1份');
  const scroll=vi.spyOn(window,'scrollTo').mockImplementation(()=>{}); vi.stubGlobal('scrollY',220); await click('查看报告');
  expect(container.textContent).not.toContain('检测怎么执行与等待');
  expect(container.querySelector<HTMLInputElement>('#hub-report-id')?.value).toBe(''); expect(container.querySelector<HTMLInputElement>('#hub-report-id')?.closest('details')?.open).toBe(false);
  expect(container.textContent).toContain('请先等本批首次执行结束'); expect([...container.querySelectorAll('button')].find(b=>b.textContent?.startsWith('补测失败项'))?.disabled).toBe(true);
  vi.stubGlobal('requestAnimationFrame', (fn: FrameRequestCallback)=>{fn(0); return 0}); await click('返回批次'); expect(container.querySelector<HTMLInputElement>('input[name=model]')?.value).toBe('Model-X'); expect(scroll).toHaveBeenCalledWith(0,220);
  const last = calls.filter(c=>c.op==='batch').at(-1); expect(last?.params).toMatchObject({view:'results',model:'Model-X',offset:0}); expect(sent).toHaveLength(1);
  // 直接从返回后的批次页点击一个非成员旧报告，绝不能继承旧成员返回上下文。
  const old=container.querySelector<HTMLButtonElement>(`[data-report-id="${oldReport.reportId}"]`)!; expect(old).toBeTruthy();
  await act(()=>old.click()); await settle(); expect(container.querySelector('.report-meta')?.textContent).toContain('隔离旧单次报告');
  expect(button('返回批次')).toBeUndefined(); expect(container.textContent).not.toContain('返回原批次及刚才的筛选位置');
});
it('复用单次已读模型，跨组同账号同模型先选组，后页已选题在刷新首页后仍保留', async () => {
  await boot(); queryPages=true; await choose('分组','g'); await choose('账号','a');
  expect(calls.filter(c=>c.op==='context')).toHaveLength(1);
  await click('批量检测'); await choose('批量分组','g'); await check('账号甲 #a');
  expect(calls.filter(c=>c.op==='context')).toHaveLength(1); expect(calls.filter(c=>c.op==='models')).toHaveLength(1);
  await check('Model-X', container.querySelector('[data-batch-account]')!);
  await choose('批量分组','h'); await check('账号甲 #a');
  await check('Model-X', container.querySelectorAll('[data-batch-account]')[1]);
  expect(button('核对检测清单').disabled).toBe(true); expect(container.textContent).toContain('请指定使用哪个组');
  await click('只使用 分组甲');
  await check('GPT 协议核对')
  await check('选择部分题目'); await click('推理题 · 读取题目'); await click('下一页题目'); await check('后页题目');
  await click('推理题 · 读取题目'); expect(container.textContent).toContain('已勾选题目（包含其他页）');
  await click('核对检测清单'); expect(container.textContent).toContain('已选择1题：后页题目');
  expect(container.querySelector('[aria-label="本批冻结清单"]')?.textContent).not.toMatch(/GPT 协议核对|最多另发|16384 Token/)
  await click('开始本批检测'); expect(sent[0].selectedQuestionIds).toEqual(['q2']); expect(sent[0].tasks).toHaveLength(1); expect(sent[0].tasks[0].groupId).toBe('g');
});
it('显示未知、暂计0和原分项，不以0分判错；补测旧timing不造本轮倒计时', () => {
  expect(resultCell({totalScore:null,total:{complete:false,parts:[{key:'cache',applicable:true,known:false,points:0,max_points:1}]}},'cache')).toContain('暂计0分');
  expect(resultCell({totalScore:null,total:{complete:false}},'total')).not.toContain('0 分');
  const reason = '总分按本报告适用项目的分数汇总。展开项目可查看依据。'
  const en = (source: string, vars?: Record<string, string | number>) => translate('en', source, vars)
  expect(resultCell({ totalScore: 0, total: { complete: true, reason } }, 'total', en)).toBe('0 pts')
  expect(resultCell({ totalScore: null, total: { complete: false, reason } }, 'total', en)).toBe(
    'Total score unconfirmed (The total combines the scores of the applicable checks in this report. Expand each check to view its evidence.)',
  )
  expect(resultCell({total:{parts:[{key:'iq',applicable:true,known:true,points:0,max_points:5,contribution:0}]}},'iq')).toBe('0/5（计入总分 0）');
  const member: HubBatchMember = {reportId:'a',status:'running',phase:'running',finishConfirmed:false,retryId:'r',retryAcceptedAtMs:10000,totalTimeoutSeconds:60,timing:{started_at:new Date(1000).toISOString(),total_ms:5000,last_run_ms:5000,runs:1}};
  expect(memberTimes(member,0,20000)).toMatchObject({elapsed:expect.stringContaining('以前累计'),budget:'本轮尚未开始或起点待确认'});
  expect(validBatchCounts({total:15,complete:5,partial:1,abnormal:1,cancelled:0,ended:7,active:1,waiting:7,unconfirmed:0,retrying:0})).toBe(true);
})
it('单项停止POST在途仍可读优先状态；15秒不明结束自动等待且不重复停止', async () => {
  const real = globalThis.setTimeout.bind(globalThis); let expire: (()=>void) | undefined;
  vi.spyOn(globalThis,'setTimeout').mockImplementation((fn,ms,...args) => {
    if(ms===15000 && typeof fn==='function') {expire=()=>fn(...args); return real(()=>{}, 45000)}
    return real(fn,ms,...args)
  });
  let now=Date.now(); vi.spyOn(Date,'now').mockImplementation(()=>now);
  await boot(); success=true; await selectBatch(); await click('开始本批检测'); holdCancel=true;
  await click('停止检测');
  expect(calls.filter(c=>c.op==='cancel')).toHaveLength(1); expect(releaseCancel).toBeTypeOf('function');
  expect(calls.some(c=>c.op==='runtime'&&c.afterStop)).toBe(true); expect(calls.some(c=>c.op==='batch'&&c.afterStop)).toBe(true);
  now+=15000; expect(expire).toBeTypeOf('function'); await act(()=>expire?.()); await settle();
  expect(container.textContent).toContain('自动核查已暂停'); expect(calls.filter(c=>c.op==='cancel')).toHaveLength(1);
  expect(button('再次停止')?.disabled || button('正在停止…')?.disabled).toBe(true);
  await act(()=>releaseCancel?.()); await settle(); expect(calls.filter(c=>c.op==='cancel')).toHaveLength(1); expect(sent).toHaveLength(1);
})
it('原报告保存中即使数据库旧状态done也不宣称已生成、已停止，不放开补测', async () => {
  await boot(); success=true; await selectBatch(); await click('开始本批检测');
  Object.assign(reportSaved, {status:'done',processExited:true,executionPhase:'saving_end',finishConfirmed:false,recoveryDeadlineMs:Date.now()+40000,batchFirstFinishedAtMs:Date.now()});
  await act(()=>container.querySelector<HTMLButtonElement>('[data-batch-report-id] button')!.click()); await settle();
  expect(container.textContent).toContain('正在保存结束状态');
  expect(container.querySelector('.timeline h2')?.textContent).toBe('正在保存结束状态');
  expect(container.querySelector('.timeline h2')?.textContent).not.toContain('检测报告已生成');
  expect([...container.querySelectorAll('button')].find(b=>b.textContent?.startsWith('补测失败项'))?.disabled).toBe(true);
  expect(calls.some(c=>c.op==='retry'||c.op==='cancel')).toBe(false);
})
it('唯一右上设置对话框dirty关闭和Esc先确认，不丢批量草稿', async () => {
  await boot(); await click('批量检测'); await choose('批量分组','g'); await check('账号甲 #a'); await check('Model-X',container.querySelector('[data-batch-account]')!);
  await click('设置与全部题目'); const dialog=container.querySelector('[role=dialog]')!; expect(dialog).toBeTruthy(); expect(container.querySelectorAll('[role=dialog]')).toHaveLength(1);
  const concurrency=[...dialog.querySelectorAll('label')].find(l=>l.firstChild?.textContent?.includes('上游并发'))!.querySelector('input')!; await setInput(concurrency,'16');
  const confirm=vi.spyOn(window,'confirm').mockReturnValue(false);
  await act(()=>window.dispatchEvent(new KeyboardEvent('keydown',{key:'Escape',bubbles:true}))); expect(confirm).toHaveBeenCalledTimes(1); expect(container.querySelector('[role=dialog]')).toBeTruthy();
  confirm.mockReturnValue(true); await click('关闭设置'); expect(container.querySelector('[role=dialog]')).toBeNull(); expect(container.querySelector('[data-batch-account] input[type=checkbox]:checked')).toBeTruthy();
  expect(calls.some(c=>c.op==='save-settings'||c.op==='start-batch')).toBe(false);
})

it.each([{entry:'任务与结果',button:'查找批次',next:'下一页批次',op:'batches'},{entry:'查找更早记录',button:'查找报告',next:'下一页报告',op:'reports'}])('历史 $op 下一页继承已应用日期，新的查找才从首页开始', async ({entry,button:search,next,op}) => {
  historyPaged=true; await boot(); await click(entry);
  const start=[...container.querySelectorAll('label')].find(l=>l.firstChild?.textContent?.trim()==='开始日期')!.querySelector('input')!;
  await setInput(start,'2026-11-01'); await click(search);
  expect(calls.filter(c=>c.op===op&&c.params.scope==='archive').at(-1)?.params).toMatchObject({from:'2026-11-01',cursor:''});
  await setInput(start,'2026-11-15'); await click(next);
  expect(calls.filter(c=>c.op===op&&c.params.scope==='archive').at(-1)?.params).toMatchObject({from:'2026-11-01',cursor:'next'});
  await click(search); expect(calls.filter(c=>c.op===op&&c.params.scope==='archive').at(-1)?.params).toMatchObject({from:'2026-11-15',cursor:''});
})

// Review regressions: the status loop and the local stop window use actual timer
// callbacks, while unrelated React/bridge timers retain their real scheduling.
const statusTimers = () => {
  const realSet = globalThis.setTimeout.bind(globalThis), realClear = globalThis.clearTimeout.bind(globalThis);
  const pending = new Map<number,{delay:number,run:()=>void}>(); let sequence=0;
  vi.spyOn(globalThis,'setTimeout').mockImplementation((fn,delay,...args)=>{
    if ((delay===2000 || delay===15000) && typeof fn==='function') {const id=--sequence; pending.set(id,{delay,run:()=>fn(...args)});return id as unknown as ReturnType<typeof setTimeout>}
    return realSet(fn,delay,...args);
  });
  vi.spyOn(globalThis,'clearTimeout').mockImplementation(id=>{if (!pending.delete(id as unknown as number)) realClear(id)});
  return {count:(delay:number)=>Array.from(pending.values()).filter(t=>t.delay===delay).length,run:async(delay:number)=>{const entry=Array.from(pending.entries()).find(([,t])=>t.delay===delay);if(entry){pending.delete(entry[0]);await act(entry[1].run);await settle();}}};
};
it('R2 报告跨快照等待变准备时仍显示核查未确认，并不继续读；手动确认准备后恢复唯一循环', async () => {
  const timers=statusTimers(), id='e'.repeat(32);
  const active={...restorationReport(),reportId:id,createdAtMs:Date.now(),accountName:'跨快照报告',status:'queued',executionPhase:'preparing' as const,finishConfirmed:false,processExited:false};
  runtimeOverride={enabled:true,available:true,active};
  oldReport={...active,executionPhase:'unknown',runtime:runtimeOverride,recoveryReason:'本次读取期间执行状态变化，尚待核查'};
  await boot(); await act(()=>container.querySelector<HTMLButtonElement>(`[data-report-id="${id}"]`)!.click()); await settle();
  expect(container.querySelector('.report-meta')?.textContent).toContain('状态待确认');
  expect(container.querySelector('.report-meta')?.textContent).not.toContain('准备中');
  expect(timers.count(2000)).toBe(0);
  const before=calls.filter(c=>c.op==='report').length; await timers.run(2000); expect(calls.filter(c=>c.op==='report')).toHaveLength(before);
  oldReport={...active,runtime:runtimeOverride}; await click('核查运行状态');
  expect(container.querySelector('.report-meta')?.textContent).toContain('准备中'); expect(timers.count(2000)).toBe(1);
  await timers.run(2000); expect(calls.filter(c=>c.op==='report')).toHaveLength(before+2);
});
it('R3 取消等待项后筛选隐藏该行，全批memberStates仍确认其结束，另一份持续检测而不限时误暂停', async () => {
  const timers=statusTimers(); let now=Date.now(); vi.spyOn(Date,'now').mockImplementation(()=>now);
  await boot(); success=true; await selectBatch(); await click('开始本批检测');
  const detail=created!, [a,b]=detail.items;
  Object.assign(a,{status:'running',phase:'running',finishConfirmed:false}); Object.assign(b,{status:'queued',phase:'queued',finishConfirmed:false});
  detail.counts={total:2,active:1,waiting:1,ended:0,unconfirmed:0,complete:0,partial:0,abnormal:0,cancelled:0,retrying:0};
  detail.memberStates=detail.items.map(row=>({reportId:row.reportId,status:row.status,phase:row.phase,finishConfirmed:Boolean(row.finishConfirmed)}));
  runtimeOverride={enabled:true,available:true,active:{...a,batchId:detail.batchId,executionPhase:'running'}};
  await click('核查运行状态'); holdCancel=true; await click('取消等待'); expect(timers.count(15000)).toBe(1);
  Object.assign(b,{status:'cancelled',phase:'ended',finishConfirmed:true}); detail.counts={...detail.counts,ended:1,waiting:0,cancelled:1};
  detail.memberStates=detail.items.map(row=>({reportId:row.reportId,status:row.status,phase:row.phase,finishConfirmed:Boolean(row.finishConfirmed)}));
  await setInput(container.querySelector<HTMLInputElement>('input[name=model]')!,'Model-X'); await click('应用筛选');
  expect(container.querySelector(`[data-batch-report-id="${b.reportId}"]`)).toBeNull(); expect(container.querySelector(`[data-batch-report-id="${a.reportId}"]`)?.textContent).toContain('检测中');
  expect(timers.count(15000)).toBe(0); now+=15000; await timers.run(15000);
  expect(container.textContent).not.toContain('停止结果尚未确认'); expect(timers.count(2000)).toBe(1);
  const before=calls.filter(c=>c.op==='batch').length; await timers.run(2000); expect(calls.filter(c=>c.op==='batch')).toHaveLength(before+1);
  await act(()=>releaseCancel?.()); await settle(); expect(calls.filter(c=>c.op==='cancel')).toHaveLength(1);
});
it('R6 同代次收起恢复收到等价新引用名单，已读模型继续可选；真实协议变动不能冻结发送', async () => {
  await boot(); await click('批量检测'); await choose('批量分组','g'); await check('账号甲 #a'); await check('Model-X',container.querySelector('[data-batch-account]')!);
  const reads=()=>calls.filter(c=>c.op==='context'||c.op==='models').length; expect(reads()).toBe(2);
  await act(()=>reply({kind:'chanshui.VISIBILITY',v:1,generation,visible:false}));
  const clone=structuredClone(catalog); clone.groups[0].accounts[0]={protocol:'chat',accountName:'账号甲',accountId:'a',targetId:'a'};
  await act(()=>reply({kind:'chanshui.CATALOG',v:1,generation,catalog:clone})); await act(()=>reply({kind:'chanshui.VISIBILITY',v:1,generation,visible:true})); await settle();
  expect(reads()).toBe(2); expect(button('核对检测清单').disabled).toBe(false); expect(container.textContent).not.toContain('重试读取模型');
  await click('核对检测清单'); clone.groups[0].accounts[0].protocol='openai';
  await act(()=>reply({kind:'chanshui.CATALOG',v:1,generation,catalog:structuredClone(clone)})); await settle();
  await click('开始本批检测'); expect(sent).toHaveLength(0); expect(reads()).toBe(2);
});
it('R1 未确认首轮结束的服务投影不宣称首次完成；已确认首轮后补测待核查保留原首次时间', async () => {
  await boot(); success=true; await selectBatch(); await click('开始本批检测'); const detail=created!;
  detail.state='unknown'; detail.firstFinishedAtMs=0; detail.counts={...detail.counts,active:0,waiting:0,unconfirmed:2,ended:0,complete:0};
  await click('核查运行状态'); expect(container.textContent).toContain('首轮结束尚未确认'); expect(container.textContent).not.toContain('首轮已结束');
  detail.firstFinishedAtMs=detail.createdAtMs+1000; detail.counts={...detail.counts,retrying:1};
  await click('核查运行状态'); expect(container.textContent).toContain('首轮已结束，首次历时'); expect(container.textContent).toContain('当前补测1份');
});


it('shows localized batch confirmation and recovery actions and localized authenticated API guidance', async () => {
  await boot('en')
  await click('Batch audit')
  await choose('Batch group', 'g')
  await check('账号甲 #a')
  await check('Model-X', container.querySelector('[data-batch-account]')!)
  expect(container.textContent).toContain('Models loaded: 2.')
  await click('Review audit list')
  expect(container.textContent).toContain('Reports to create: 1')
  expect(container.textContent).not.toContain('请重新核对')
  expect(sent).toHaveLength(0)
  await click('Start batch audit')
  expect(sent).toHaveLength(1)
  expect(container.textContent).toContain('Batch acceptance is unconfirmed.')
  expect(container.textContent).toContain(sent[0].batchId)
  expect(button('Check batch acceptance')).toBeTruthy()
  expect(button('Retry with original batch ID')).toBeTruthy()

  await click(translate('en', '接口文档'))
  expect(container.textContent).toContain('Model audit API reference')
  expect(container.textContent).toContain('Authorization: Bearer <Transit Hub access token>')
  expect(container.textContent).toContain('X-Chanshui-Workspace')
  expect(container.textContent).toContain('pass the returned expectedContext unchanged')
  expect(container.textContent).toContain('New standard audit reports use scoring_version 2026-12-13-v15-hub.')
  expect(container.textContent).not.toContain('{version}')
  expect(container.textContent).not.toContain('2026-12-05-v11-hub')
  expect(container.textContent).not.toContain('V15 and V15')
  expect(container.textContent).toContain('gpt_official is off by default')
  expect(container.textContent).toContain('16384 tokens')
  const endpointNote = (endpoint: string) =>
    [...container.querySelectorAll('tr')].find(row => row.querySelector('code')?.textContent === endpoint)?.lastElementChild?.textContent
  expect(endpointNote('POST /reports/{reportId}/retry')).toBe(translate('en', retryNote))
  expect(endpointNote('POST /reports/{reportId}/retry?action=judge-item')).toBe(translate('en', judgeNote))
  expect(container.textContent).not.toContain('调度站登录令牌')
  expect(sent).toHaveLength(1)
})

it('has translations for core batch and API guidance in all six supported languages', () => {
  const keys = ['批量检测', '核对检测清单', '开始本批检测', '用原编号重试受理', '模型检测接口文档',
    'GPT 协议核对', GPT_PROTOCOL_NOTE, USAGE_COMPARISON_NOTE, CHART_NOTE, GPT_INJECTION_NOTE, NUMERIC_BUDGET_NOTE,
    '渠道表现','能力实测','推理得分较低，数字指纹也未确认，请复测。','行为相似度只供参考，不参与数字排名和计分。',
    '开始检测', '加入等待队列', '应用筛选', '清除筛选', '总任务数', '已结束任务数', '检测怎么执行与等待', '推理题怎么问', '同一对话，逐题问', '每题独立，并行问（默认）',
    '两种方式测的题一样。只对选中的推理题生效。切换不会开始检测或修改主站，选好后再开始检测。',
    '每道题单独开一段对话。有空位就能同时问，不用等上一题回答，也不穿插闲聊。',
    '所有推理题在同一段对话里问。等上一题答完再问下一题。开场会先聊一句，问完 Q3 或 Q6 后还会各聊两句，用来看换话题后对话能否接上，通常更慢。',
    '勾选「缓存读写」后，只测一次。在同一段聊天里一问一答，看后面读到了多少缓存。',
    '缓存用自己的对话，连续问 6 次。', '首次检测有推理对话时，直接看这段对话的缓存记录，不再另问。没有推理对话或补测缓存时，才单独连续问 6 次。',
    '本批每份报告中的推理题都在同一段对话里逐题问。', '本批推理题每题独立，可以同时问。',
    'V14 和 V15 都支持这两种问法。选同一对话时，推理题必须等上题答完。选每题独立时，能同时问几题取决于上游并发设置。',
    '固定型号题组和已选定的独立知识题可以同时问。需要根据回答选下一题时，仍然逐题问。',
    '调度站登录令牌', '核对账号是否可用，并读取创建请求所需的 expectedContext。只核对账号，不发起检测。']
  for (const key of keys) {
    const labels = (['zh', 'zh-Hant', 'en', 'ja', 'ko', 'ru'] as const).map(lang => translate(lang, key))
    expect(labels.every(Boolean)).toBe(true)
    for (const label of labels.slice(2)) expect(label).not.toBe(key)
  }
  for (const lang of ['zh', 'zh-Hant', 'en', 'ja', 'ko', 'ru'] as const) {
    const version = translate(lang, versionNote, { version: ordinaryVersion })
    expect(version).toContain(ordinaryVersion)
    expect(version).not.toContain('{version}')
    for (const key of [versionNote, retryNote, judgeNote, singleAskNote]) {
      const label = translate(lang, key)
      expect(label).toBeTruthy()
      if (lang === 'zh') expect(label).toBe(key)
      else expect(label).not.toBe(key)
    }
  }
})

it('merges an in-flight statistics read and preserves values after a failed refresh', async () => {
  vi.useFakeTimers()
  vi.setSystemTime(1000)
  let hidden = false
  const originalHidden = Object.getOwnPropertyDescriptor(document, 'hidden')
  Object.defineProperty(document, 'hidden', { configurable: true, get: () => hidden })
  let finish!: (value: { today: number; total: number }) => void
  const call = vi.fn()
    .mockResolvedValueOnce({ today: 4, total: 9 })
    .mockImplementationOnce(() => new Promise(resolve => { finish = resolve }))
    .mockRejectedValueOnce(new Error('synthetic statistics failure'))
  const render = (refreshKey: string) => React.act(() =>
    root.render(React.createElement(HubStats, { call, active: true, refreshKey })),
  )
  try {
    await render('initial')
    await React.act(() => vi.advanceTimersByTimeAsync(15_000))
    await render('first-creation')
    await render('second-creation')
    expect(call).toHaveBeenCalledTimes(2)
    const inFlightSignal = call.mock.calls[1][3].signal as AbortSignal
    await React.act(() => {
      hidden = true
      document.dispatchEvent(new Event('visibilitychange'))
      finish({ today: 44, total: 99 })
    })
    expect(inFlightSignal.aborted).toBe(true)
    expect(container.textContent).toContain('今日检测 4 · 累计检测 9')
    expect(container.textContent).not.toContain('累计检测 99')
    await React.act(() => vi.advanceTimersByTimeAsync(20_000))
    expect(call).toHaveBeenCalledTimes(2)
    await React.act(() => {
      hidden = false
      document.dispatchEvent(new Event('visibilitychange'))
    })
    expect(call).toHaveBeenCalledTimes(3)
    expect(container.textContent).toContain('今日检测 4 · 累计检测 9')
    expect(container.textContent).toContain('synthetic statistics failure')
  } finally {
    if (originalHidden) Object.defineProperty(document, 'hidden', originalHidden)
    else Reflect.deleteProperty(document, 'hidden')
    vi.useRealTimers()
  }
})

it('checks single-question write eligibility from the public source version even if a stored score tag is present', () => {
  const original = restorationReport()
  const legacy = { ...original, summary: { singleAsk: true, upstreamVersion: 'older',
    verdict: { scoring_version: '2026-12-05-v11-hub' } } }
  expect(isWritableHubReport(legacy)).toBe(false)
  const current = { ...legacy, summary: { singleAsk: true, upstreamVersion: '2023b9ea39b9b10f965d32f236d8a8d461164956' } }
  expect(isWritableHubReport(current)).toBe(true)
})


it('localizes available and queued audit actions and keeps batch filter values and counts intact', async () => {
  await boot('en')
  await choose('分组', 'g')
  await choose('账号', 'a')
  const start = translate('en', '开始检测')
  expect(start).toBe('Start audit')
  expect(button(start)?.disabled).toBe(false)
  runtimeOverride = { enabled: true, available: true, busy: true, active: null }
  reply({ kind: 'chanshui.VISIBILITY', v: 1, generation, visible: false })
  await settle()
  reply({ kind: 'chanshui.VISIBILITY', v: 1, generation, visible: true })
  await settle()
  const queue = translate('en', '加入等待队列')
  expect(button(queue)?.disabled).toBe(false)
  expect(button(start)).toBeUndefined()

  success = true
  await click('Batch audit')
  await choose('Batch group', 'g')
  await check('账号甲 #a')
  await check('账号乙 #b')
  const accounts = [...container.querySelectorAll('[data-batch-account]')]
  await check('Model-X', accounts[0])
  await check('model-y', accounts[1])
  await click('Review audit list')
  await click('Start batch audit')
  expect(container.textContent).toContain('Finished 1/2 · Remaining 1')
  expect(container.textContent).toContain('Total tasks')
  expect(container.textContent).toContain('Filter by account')
  expect(container.textContent).toContain('All phases')
  expect(container.textContent).not.toContain('模型筛选')
  const model = container.querySelector<HTMLInputElement>('input[name=model]')!
  expect(model.placeholder).toBe('Enter the exact model name')
  await setInput(model, 'Model-X')
  await click('Apply filters')
  expect(calls.filter(c => c.op === 'batch').at(-1)?.params.model).toBe('Model-X')
  expect(container.querySelectorAll('[data-batch-report-id]')).toHaveLength(1)
  expect(container.textContent).toContain('Finished 1/2 · Remaining 1')
  expect(container.textContent).toContain('账号甲 #a')
  await click('Clear filters')
  expect(container.querySelectorAll('[data-batch-report-id]')).toHaveLength(2)
  expect(sent).toHaveLength(1)
})

it('已知视频在普通进度重读和补测期间都保留位置，不显示上次通过', async () => {
  for (const retry of [undefined, {id:'r',expectedRetryId:'',itemIds:['astra_video'],attemptsBefore:6,acceptedAtMs:1}]) {
    await showVideo('pass', {status:'running', executionPhase:'running',finishConfirmed:false,retry}, {}, false)
    expect(container.textContent).toContain('视频专项')
    expect(container.textContent).not.toMatch(/视频专项 2\/2|音视频联合推理通过/)
    expect(container.querySelector('.hub-video-result')).not.toBeNull()
  }
})
