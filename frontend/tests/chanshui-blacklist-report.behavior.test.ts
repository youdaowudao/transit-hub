// @vitest-environment jsdom
import {createRequire} from 'node:module'
import path from 'node:path'
import {afterEach,beforeEach,expect,it,vi} from 'vitest'
import HubReportContent from '../../chanshui/web/components/HubReportContent'
import {canRetryHubItem,hasOriginalItemDTO,hubReportView,isWritableHubReport,itemLabel,reportVersion} from '../../chanshui/web/lib/hub-report-view'
import {resultCell} from '../../chanshui/web/lib/hub-batch-view'
import {HUB_SCORING_VERSION,HUB_SCORING_VERSION_V12} from '../../chanshui/web/lib/report-view'
import source from './fixtures/chanshui-blacklist-report.json'
const require=createRequire(path.resolve(process.cwd(),'../chanshui/web/package.json'))
const React=require('react'),{createRoot}=require('react-dom/client')
let root:any,container:HTMLDivElement
const data=()=>structuredClone(source) as any
const probeKeys=['fingerprint','injection','tools','web','cache','thinking','vision','iq','knowledge','conversation','integrity','claude_deep','force_cache','deepseek_official','kimi_kvv','token_inflation']
beforeEach(()=>{vi.stubGlobal('React',React);vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT',true);vi.stubGlobal('matchMedia',()=>({matches:true,addEventListener(){},removeEventListener(){}}));vi.stubGlobal('requestAnimationFrame',()=>0);vi.stubGlobal('cancelAnimationFrame',()=>undefined);container=document.createElement('div');document.body.append(container);root=createRoot(container)})
afterEach(async()=>{await React.act(()=>root.unmount());container.remove();vi.unstubAllGlobals()})
it.each(['native','summary','nested-only'])('真实Go名单报告%s分支保留0分与各项依据，不转换成普通探针DTO',async(mode)=>{
 const {report,items}=data();if(mode==='summary')delete report.summary.verdict;if(mode==='nested-only')delete report.summary.blacklist
 const before=JSON.stringify({report,items}),view=hubReportView(report,items,true)
 for(const key of probeKeys)expect((view.verdict as any)[key],key).toBeNull()
 expect(view.verdict.total?.score).toBe(0);expect(view.totalLabel).toBe('');expect(isWritableHubReport(report)).toBe(false)
 const blocked=items.filter((item:any)=>item.result?.evidence?.status==='blocked')
 for(const item of blocked){expect(hasOriginalItemDTO(item)).toBe(false);expect(canRetryHubItem(item)).toBe(false);expect(itemLabel(item,'done')).toBe('未发送请求')}
 const call=vi.fn(),retry=vi.fn();await React.act(()=>root.render(React.createElement(HubReportContent,{report,items,complete:true,itemsReadVersion:reportVersion(report),retryHold:false,readHold:false,call,onRetry:retry,onRefresh:vi.fn()})))
 expect(container.textContent).toContain('名单判零、未发检测请求')
 expect([...container.querySelectorAll('h3')].some(heading=>heading.textContent==='思维链回传')).toBe(false)
 expect(container.querySelectorAll('details[data-item-id="thinking"]')).toHaveLength(1)
 for(const item of blocked){const fold=container.querySelector(`details[data-item-id="${item.itemId}"]`);expect(fold,item.itemId).toBeTruthy();expect(fold?.textContent).toContain(item.result.evidence.reason);expect(fold?.textContent).toContain(item.result.evidence.source);expect(fold?.textContent).toContain('未发送请求')}
 expect(container.textContent).toContain('本轮未提问的题目与原因');expect(container.textContent).toContain('保持原来的未提问状态');expect(container.textContent).not.toContain('串行二分');expect(container.textContent).not.toContain('每次最多提问');expect(container.textContent).not.toContain('最大残差');expect(container.textContent).not.toContain('探针原始证据命中');expect(container.textContent).not.toContain('模型自报检查尚未确认')
 expect([...container.querySelectorAll('button')].some(b=>/补测|人工判为/.test(b.textContent??''))).toBe(false)
 expect(call).not.toHaveBeenCalled();expect(retry).not.toHaveBeenCalled();expect(JSON.stringify({report,items})).toBe(before)
 expect(resultCell(report.summary,'total')).toBe('0 分')
})
it.each([HUB_SCORING_VERSION,HUB_SCORING_VERSION_V12])('%s 只读摘要和未读齐题目仍显示保存的政策0分，不生成普通实测结论',async(scoring_version)=>{
 const {report}=data();report.summary.verdict.scoring_version=scoring_version;const view=hubReportView(report,[],false)
 expect(view.verdict.total?.score).toBe(0);for(const key of probeKeys)expect((view.verdict as any)[key]).toBeNull()
 const call=vi.fn();await React.act(()=>root.render(React.createElement(HubReportContent,{report,items:[],complete:false,itemsReadVersion:'',retryHold:false,readHold:false,call,onRetry:vi.fn(),onRefresh:vi.fn()})))
 expect(container.querySelector('.score-hero .sr-only')?.textContent).toBe('0');expect(container.textContent).toContain('0分来自名单规则');expect(container.querySelector('.sh-channel')).toBeNull();expect(call).not.toHaveBeenCalled()
 expect(container.textContent).not.toContain('已记录回包异常')
})
it('缺少报告级名单字段时也不能把逐题或summary中的blocked对象当普通DTO',()=>{
 const {report,items}=data();delete report.summary.blacklist;delete report.summary.verdict.blacklist
 for(const [kind,key] of [['injection','injection'],['thinking','thinking'],['tools','tools'],['web','web'],['cache_force','force_cache'],['claude_deep','claude_deep'],['deepseek_official','deepseek_official'],['kimi_kvv','kimi_kvv'],['token_inflation','token_inflation']]){
  const item=items.find((i:any)=>i.definition.kind===kind);report.summary.verdict[key]=item.result.evidence
 }
 const view=hubReportView(report,items,true)
 for(const key of ['injection','thinking','tools','web','force_cache','claude_deep','deepseek_official','kimi_kvv','token_inflation'])expect((view.verdict as any)[key]).toBeNull()
})
it('仅选择不计普通分母的项目，名单摘要仍保留原0分',()=>{
 const {report,items}=data();delete report.summary.verdict
 report.summary.total.parts=report.summary.total.parts.map((p:any)=>({...p,applicable:false,coefficient:0,contribution:0}))
 const view=hubReportView(report,items,true);expect(view.verdict.total?.score).toBe(0);expect(view.totalLabel).toBe('');expect(resultCell(report.summary,'total')).toBe('0 分')
})
