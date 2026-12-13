// @vitest-environment jsdom
import {createRequire} from 'node:module'
import path from 'node:path'
import {afterEach,describe,expect,it,vi} from 'vitest'
import {HUB_KINDS} from '../../chanshui/web/lib/hub-policy'
import {readSections,sectionsStorageKey} from '../../chanshui/web/lib/hub-draft'
import {isWritableHubReport,hubReportView} from '../../chanshui/web/lib/hub-report-view'
import {HubQuestionEditor} from '../../chanshui/web/components/HubSettings'
import {I18nProvider,useI18n} from '../../chanshui/web/lib/i18n'
import HubReportContent from '../../chanshui/web/components/HubReportContent'
import HubStats from '../../chanshui/web/components/HubStats'
import {HubUsage,estimateHubUsage} from '../../chanshui/web/components/HubUsage'
import {chanshuiRequestSpec} from '../src/modules/admin/api/chanshui'
const require=createRequire(path.resolve(process.cwd(),'../chanshui/web/package.json'))
const React=require('react'),{createRoot}=require('react-dom/client')
let root:any,container:HTMLDivElement
;(globalThis as any).React=React
;(globalThis as any).IS_REACT_ACT_ENVIRONMENT=true
afterEach(async()=>{if(root)await React.act(()=>root.unmount());container?.remove();root=undefined;localStorage.clear();vi.useRealTimers()})
describe('新版模型检测选择与真实用量',()=>{
 it('首次保留已有默认项目，GPT 协议核对只按明确选择恢复',()=>{
  localStorage.setItem('transithub.chanshui.sections.v1:w',JSON.stringify(['iq']))
  expect(readSections('w').sections).toEqual(HUB_KINDS.filter(k=>k.value!=='gpt_official').map(k=>k.value))
  localStorage.setItem(sectionsStorageKey('w'),JSON.stringify(['iq','vision']))
  expect(readSections('w').sections).toEqual(['iq','vision'])
 })
 it('原认证stats是只读请求，选择题数会改变预估',()=>{
  expect(chanshuiRequestSpec('stats',{})).toEqual({path:'/stats',method:'GET'})
  expect(estimateHubUsage(['iq'],'fixture',false,3).max).toBeLessThan(estimateHubUsage(['iq'],'fixture',false,12).max)
 })
 it('按接口和型号预估核对请求，GPT 门槛核对仍按默认模板增加范围',()=>{
  const estimate=(model:string,protocol:string)=>estimateHubUsage(['gpt_official'],model,false,0,protocol).max
  for(const model of ['openai/gpt-6.3-astra','gpt-6.2-astra','o3','codex']) {
   expect(estimate(model,'openai')).toBeGreaterThan(0)
   expect(estimate(model,'auto')).toBeGreaterThan(0)
   for(const mode of ['chat','anthropic'])expect(estimate(model,mode)).toBe(0)
  }
  expect(estimate('deepseek-v4','openai')).toBe(0)
  expect(estimateHubUsage(['injection'],'gpt-6.3-astra',false).max).toBeGreaterThan(estimateHubUsage(['injection'],'other',false).max)
 })
 it('缺回包只展示已知合计，明确0请求仍可正确展示',async()=>{
  container=document.createElement('div');document.body.append(container);root=createRoot(container)
  await React.act(()=>root.render(React.createElement(HubUsage,{usage:{requests:2,known_requests:1,total_tokens:0}})))
  expect(container.textContent).toContain('实际消耗未确认');expect(container.textContent).toContain('1/2')
  await React.act(()=>root.render(React.createElement(HubUsage,{usage:{requests:0,known_requests:0,total_tokens:0}})))
  expect(container.textContent).toContain('本次没有发送检测请求');expect(container.textContent).not.toContain('实际消耗未确认')
 })
 it('旧报告不可写，新单问按来源版本可补测；名单报告只读',()=>{
  const base:any={status:'done',summary:{verdict:{scoring_version:'old'}}}
  expect(isWritableHubReport(base)).toBe(false)
  base.summary={singleAsk:true,upstreamVersion:'2023b9ea39b9b10f965d32f236d8a8d461164956'};expect(isWritableHubReport(base)).toBe(true)
  base.summary.blacklist={domain:'jaaak.cc'};expect(isWritableHubReport(base)).toBe(false)
 })
})

it('统计在快速隐藏恢复、可见事件和连续创建后均保持十秒限频',async()=>{
 vi.useFakeTimers();vi.setSystemTime(1000);Object.defineProperty(document,'hidden',{configurable:true,value:false});const call=vi.fn().mockResolvedValue({today:1,total:1});
 container=document.createElement('div');document.body.append(container);root=createRoot(container)
 const render=(active:boolean,key='first')=>React.act(()=>root.render(React.createElement(HubStats,{call,active,refreshKey:key})))
 await render(true);expect(call).toHaveBeenCalledTimes(1)
 await render(false);await render(true);await React.act(()=>document.dispatchEvent(new Event('visibilitychange')));expect(call).toHaveBeenCalledTimes(1)
 await React.act(()=>vi.advanceTimersByTimeAsync(9999));expect(call).toHaveBeenCalledTimes(1)
 await React.act(()=>vi.advanceTimersByTimeAsync(1));expect(call).toHaveBeenCalledTimes(2)
 await render(true,'created');expect(call).toHaveBeenCalledTimes(2)
 await render(true,'created-again');expect(call).toHaveBeenCalledTimes(2)
 await React.act(()=>vi.advanceTimersByTimeAsync(9999));expect(call).toHaveBeenCalledTimes(2)
 await React.act(()=>vi.advanceTimersByTimeAsync(1));expect(call).toHaveBeenCalledTimes(3)
})

it('收起统计取消在途请求，迟到响应不会替换数据显示，恢复仍限频', async () => {
 vi.useFakeTimers(); vi.setSystemTime(1000)
 Object.defineProperty(document, 'hidden', { configurable: true, value: false })
 let resolveFirst!: (data: { today: number; total: number }) => void
 const call = vi.fn().mockImplementationOnce(() => new Promise(resolve => { resolveFirst = resolve })).mockResolvedValue({ today: 2, total: 4 })
 container = document.createElement('div'); document.body.append(container); root = createRoot(container)
 const render = (active: boolean) => React.act(() => root.render(React.createElement(HubStats, { call, active, refreshKey: '' })))
 await render(true)
 expect(call).toHaveBeenCalledTimes(1)
 const signal = call.mock.calls[0][3].signal as AbortSignal
 await render(false)
 expect(signal.aborted).toBe(true)
 await React.act(() => { resolveFirst({ today: 99, total: 99 }) })
 expect(container.textContent).not.toContain('99')
 await render(true)
 await React.act(() => vi.advanceTimersByTimeAsync(9999))
 expect(call).toHaveBeenCalledTimes(1)
 await React.act(() => vi.advanceTimersByTimeAsync(1))
 expect(call).toHaveBeenCalledTimes(2)
 expect(container.textContent).toContain('今日检测 2')
})

it('新版默认题修改题干后沿真实编辑入口预览并保存人工查看',async()=>{
 const {Simulate}=require('react-dom/test-utils');const original={id:'Q2',title:'并行调度',kind:'iq',enabled:true,order:200,maxScore:10,template:'新版默认编码题面',parameters:{generator:'native_iq_v11'},judge:{type:'legacy',expectedFrom:'generator'},revision:2};
 const call=vi.fn().mockResolvedValue({prompt:'用户编辑题面',expected:'',seed:1}),saved=vi.fn();container=document.createElement('div');document.body.append(container);root=createRoot(container)
 await React.act(()=>root.render(React.createElement(HubQuestionEditor,{original,call,saved,cancelled:vi.fn(),onDirtyChange:vi.fn()})))
 const textarea=container.querySelector('textarea')!;await React.act(()=>Simulate.change(textarea,{target:{value:'用户编辑题面'}}))
 const click=async(label:string)=>React.act(()=>[...container.querySelectorAll('button')].find(b=>b.textContent===label)!.click())
 await click('生成预览');expect(call).toHaveBeenLastCalledWith('preview-question',expect.objectContaining({definition:expect.objectContaining({template:'用户编辑题面',maxScore:0,parameters:{generator:'native_iq_v11'},judge:expect.objectContaining({type:'manual'})})}))
 await click('保存题目');expect(call).toHaveBeenLastCalledWith('save-question',expect.objectContaining({revision:2,definition:expect.objectContaining({maxScore:0,judge:expect.objectContaining({type:'manual'})})}));expect(saved).toHaveBeenCalledWith('iq')
})
it('六语词库可由子页切换，默认不随英文浏览器改变中文',async()=>{
 localStorage.removeItem('chanshui-lang');Object.defineProperty(navigator,'languages',{configurable:true,value:['en-US']});container=document.createElement('div');document.body.append(container);root=createRoot(container)
 function Control(){const state=useI18n();return React.createElement('button',{onClick:()=>state.setLang('ru')},state.t('模型检测台'))}
 await React.act(()=>root.render(React.createElement(I18nProvider,null,React.createElement(Control))));expect(container.textContent).toBe('模型检测台');await React.act(()=>container.querySelector('button')!.click());expect(container.textContent).toBe('Аудит моделей')
})


it('执行器保存的名单零请求证据可以完整呈现，不能当成注入实测样本或发起补测',async()=>{
 vi.stubGlobal('matchMedia',()=>({matches:true,addEventListener(){},removeEventListener(){}}));vi.stubGlobal('requestAnimationFrame',()=>0);vi.stubGlobal('cancelAnimationFrame',()=>undefined)
 const report:any={reportId:'e'.repeat(32),targetId:'fixture',model:'gpt-6.2-sol',status:'done',createdAtMs:1,updatedAtMs:2,summary:{blacklist:{domain:'jaaak.cc',source:'upstream',reason:'名单依据'},totalScore:0,iqScore:0,verdict:{scoring_version:'2026-12-05-v11-hub',total:{score:0,max:100,complete:true,parts:[{key:'injection',label:'注入大小',applicable:true,known:true,points:0,max_points:10,coefficient:100,contribution:0}]}},usage:{requests:0,known_requests:0,total_tokens:0}}}
 const item:any={itemId:'injection',sectionId:'injection',status:'done',attempts:0,definition:{id:'injection',title:'注入大小',kind:'injection',enabled:true,order:1,maxScore:10,template:'',parameters:{},judge:{type:'legacy'}},result:{evidence:{status:'blocked',domain:'jaaak.cc',source:'upstream',reason:'名单依据'},judgment:{status:'reference',earned:null,max:0,reason:'命中名单，未发送请求'}}}
 const view=hubReportView(report,[item],true);expect(view.verdict.injection).toBeNull()
 container=document.createElement('div');document.body.append(container);root=createRoot(container)
 const call=vi.fn(),retry=vi.fn()
 await React.act(()=>root.render(React.createElement(HubReportContent,{report,items:[item],complete:true,itemsReadVersion:'',retryHold:false,readHold:false,call,onRetry:retry,onRefresh:vi.fn()})))
 expect(container.textContent).toContain('名单判零、未发检测请求');expect(container.textContent).not.toContain('最大残差')
 expect(retry).not.toHaveBeenCalled();expect(call).not.toHaveBeenCalled()
})
