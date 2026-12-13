"use client";
import {useEffect, useState} from 'react';
import {useI18n} from '../lib/i18n';
import {hubV14UsageText, isHubV14} from '../lib/report-view';
import {GPT_INJECTION_NOTE, GPT_PROTOCOL_NOTE, NUMERIC_BUDGET_NOTE, USAGE_COMPARISON_NOTE} from '../lib/hub-policy';
import type {UsageSummary} from '../lib/api';
import type {HubSettings} from '../lib/hub-types';

// A new draft, even if it later returns to the same model, needs a new opt-in.
export function useVideoSelection(targets: string) {
  const [selected, setSelected] = useState('');
  const checked = Boolean(selected && selected === targets);
  useEffect(() => { if (selected && selected !== targets) setSelected(''); }, [selected, targets]);
  return { checked, setChecked: (value: boolean) => setSelected(value ? targets : '') };
}

export function VideoOption({checked, setChecked}: ReturnType<typeof useVideoSelection>) {
  const {t:tr} = useI18n();
  return <div className="hub-video-option">
    <label className="hub-checkbox"><input type="checkbox" checked={checked} onChange={event => setChecked(event.target.checked)} />{tr('视频专项')}</label>
    <p className="muted">{tr('抽取一段自制短片，检查能否读取视频、把声音和画面对上。仅本次勾选，开始后向所选账号发送画面和声音，可能收费，不修改主站。')}</p>
  </div>;
}
export function VideoProtocolNotice({protocol}: {protocol: string}) {
  const {t:tr} = useI18n();
  return <p className="muted">{tr('此账号当前使用 {protocol}。视频专项需要 Responses，请核对检测设置后再选。没有发送视频。', {protocol})}</p>;
}
// Same model gate as gateway.IsGPTCacheModel. Only the Responses check also
// depends on the saved interface mode. The server makes the final decision.
function gptCacheModel(model: string) {
  return /^(?:gpt-(?:4o|4\.1|4\.5|5|6)|o[134]|codex(?:-|$))/i.test(model.trim().replace(/^.*\//, ''));
}
function gptProtocolApplies(model: string, protocol?: string) {
  return gptCacheModel(model) && (!protocol || protocol === 'auto' || protocol === 'openai');
}
export function estimateHubUsage(sections:string[],model:string,conversation:boolean,iqCount=10,protocol?:string){
 let min=0,max=0;const has=(key:string)=>sections.includes(key),claude=model.toLowerCase().includes('claude');
 if(has('iq')){min+=iqCount*1;max+=iqCount*3;if(conversation){min+=iqCount*2.5;max+=iqCount*4.5}}
 for(const [key,low,high] of [['vision',2,5],['fingerprint_numeric',5,20],['fingerprint_behavior',1,8],['injection',4,20],['tools',1,3],['web',1,4],['knowledge',1,8],['token_inflation',4,12]] as const)if(has(key)){min+=low;max+=high}
 // Rough ranges in thousands, excluding retries and upstream-added context.
 // Four short protocol calls allow 16 + 16 + 16 + 64 output tokens.
 if(has('gpt_official') && gptProtocolApplies(model,protocol)){max+=1}
 // The warm-cache search can repeat a length up to three times across
 // seven bisections near 1k tokens, on top of the initial measurements.
 if(has('injection') && gptCacheModel(model)){max+=24}
 if(has('cache') && !(has('iq')&&conversation)){min+=15;max+=25}
 if(claude){for(const [key,low,high] of [['thinking',3,12],['claude_deep',45,55],['cache_force',45,55]] as const)if(has(key)){min+=low;max+=high}}
 if(has('deepseek_official')&&model.toLowerCase().includes('deepseek')){min+=3;max+=8}
 if(has('kimi_kvv')&&/kimi|moonshot/i.test(model)){min+=3;max+=10}
 return {min,max}
}
export function HubEstimate({sections,targets,conversation,iqCount,video}:{sections:string[];targets:{model:string;protocol?:string}[];conversation:boolean;iqCount?:number;video?:{count:number;budget:number}}){
 const {t:tr}=useI18n();
 let low=0,high=0;
 for(const {model,protocol} of targets){
   low+=estimateHubUsage(sections,model,conversation,iqCount??1,protocol).min;
   high+=estimateHubUsage(sections,model,conversation,iqCount??32,protocol).max;
 }
 const applicable = targets.filter(t=>gptProtocolApplies(t.model,t.protocol)).length;
 const chosenGPT = sections.includes('gpt_official');
 return <div className="hub-note">
   {video && <p>{tr('本次有 {n} 份报告检测视频。按需多轮读取，每轮输出上限为已保存的 {budget} Token，含推理。画面、声音、连通检查和重试可能另计费用。', {n:video.count,budget:video.budget})}</p>}
   {(!video || sections.length > 0) && <p>{tr(video ? '其他项目预计用量' : '预计用量')} ≈ {low.toFixed(0)}–{high.toFixed(0)}k token{iqCount===undefined&&sections.includes('iq')?tr('（题库题数尚未读到，暂按1～32道给出范围）'):''}。{tr('预计用量仅供参考；实测只合计上游已返回的用量，缺失部分无法确认，不代表实际账单金额。')}</p>}
   {chosenGPT && <p>{tr(GPT_PROTOCOL_NOTE)} {targets.every(t=>t.model) && tr('按当前型号和接口，{n}/{total} 份报告适用。每个已启用的核对项目单独计算。',{n:applicable,total:targets.length})}</p>}
   {sections.includes('injection') && targets.some(t=>!t.model || gptCacheModel(t.model)) && <p>{tr(GPT_INJECTION_NOTE)}</p>}
   {sections.includes('fingerprint_numeric') && <p>{tr(NUMERIC_BUDGET_NOTE)}</p>}
   {sections.includes('token_inflation') && <p>{tr(USAGE_COMPARISON_NOTE)}</p>}
 </div>
}
export function HubExecutionNotes({settings}:{settings:HubSettings|null}){
 const {t:tr}=useI18n();
 return <details className="fold hub-card">
   <summary>{tr('检测怎么执行与等待')}</summary>
   <p className="muted">{tr('这里说明检测的执行方式，不会开始检测或修改主站。需要调整并发可在上方修改并保存，其他运行限制在右上角「设置与全部题目」中修改。')}</p>
   <p className="hub-note">{settings
     ?tr('当前已保存：上游并发 {N}，单请求超时 {S} 秒，任务总时长 {T} 秒，检测任务内存 {M} MiB，普通推理输出预算 {O} Token，总请求尝试上限 {A}，失败重试设置 {R}。未保存的修改尚未生效。',{N:settings.concurrency,S:settings.timeoutSeconds,T:settings.totalTimeoutSeconds,M:settings.memoryLimitMiB,O:settings.maxOutputTokens,A:settings.maxAttempts===0?tr('不限'):settings.maxAttempts,R:settings.retries})
     :tr('尚未读到已保存的运行设置，请先重试读取；下方是执行规则，不代表当前实际数值。')}</p>
   <p className="muted">{tr('并发是同一份报告同时发送的上游请求上限（可设1～100，新工作区默认50），包含缓存、专项及补试等请求；有多少独立请求需要执行就发多少，不能保证一直达到上限。批量仍按顺序一次处理一份报告。')}</p>
   <p className="muted">{tr('默认普通推理题分别并行；完整多轮打开后，后一题必须等前一题回答。固定型号知识题并行；根据前一题答案继续选题的知识检测、自选或自定义知识题沿原顺序执行。')}</p>
   <p className="muted">{tr('缓存默认选中：普通模式独立连续六轮，可与其他检查同时进行；首次完整多轮且本次有实际适用推理题时复用该会话，等会话完成；没有适用推理会话或补测缓存时仍独立六轮。模型数字指纹每批最多三个样本，按原结果决定是否继续。')}</p>
   <p className="muted">{tr('Token 用量对比')} · {tr(USAGE_COMPARISON_NOTE)}</p>
   <p className="muted">{tr('Claude 协议检查内部最多同时处理四项，深度体检内部最多同时处理三项，其他模型按适用性跳过。部分检查需先取得相应回答、协议结果或缓存证据；这些内部限制不等于实际同时发送的 HTTP 请求数，不是页面可调设置。')}</p>
   <p className="muted">{tr('首次混合检测中，符合原预检条件的项目（包括适用的独立推理题）共同等待一次预检，不因关闭多轮而跳过。总请求尝试次数不限时按依赖就绪执行；有限时仍按原阶段执行，同阶段请求先到先取得剩余次数。本次发送次数用完后，未完成项可在报告结束后补测。')}</p>
   <p className="muted">{tr('运行中与已排队的新报告使用受理时保存的设置，不受后来编辑影响。补测保留原报告题目、对话选择和接口模式，其他运行设置使用补测受理时已保存的值。新版普通报告每个逻辑请求最多补试一次（重试设为0则不补试）；上游可恢复限流间隔30秒，可能增加用量与耗时。超时或达到内存限制可能中止，已保存回答保留。')}</p>
 </details>;
}
export function HubUsage({usage,v14=false}:{usage:Partial<UsageSummary>;v14?:boolean}){
 const {t:tr}=useI18n();
 if(v14) return <section className="hub-note"><strong>{hubV14UsageText(usage,tr)}</strong>{typeof usage.requests==='number' && (usage.known_requests??0)>0 && <p>{tr('输入')} {usage.input_tokens ?? '—'} · {tr('输出')} {usage.output_tokens ?? '—'} · {tr('缓存读取')} {usage.cache_read_tokens ?? '—'} · {tr('缓存写入')} {usage.cache_write_tokens ?? '—'}</p>}<p className="muted">{tr('补测消耗会累加，重复查看不会再次调用模型。')}</p></section>;
 if(typeof usage.requests!=='number')return null;
 const known=usage.known_requests??0,complete=known>=usage.requests;
 return <section className="hub-note"><strong>{tr('已知实测用量')} {usage.total_tokens??0} token · {usage.requests} {tr('次请求')}</strong><p>{tr('输入')} {usage.input_tokens??0} · {tr('输出')} {usage.output_tokens??0} · {tr('缓存读取')} {usage.cache_read_tokens??0} · {tr('缓存写入')} {usage.cache_write_tokens??0}</p><p className="muted">{usage.requests===0?tr('本次没有发送检测请求。'):complete?tr('各次请求均返回完整用量。'):tr('仍有请求未返回完整用量，实际消耗未确认；缺失不代表0消耗。')} {known}/{usage.requests} {tr('次用量已知')}。{tr('补测消耗会累加，重复查看不会再次调用模型。')}</p></section>
}

export function hubUsageText(summary:unknown,tr:(source:string,vars?:Record<string,string|number>)=>string=(source,vars)=>source.replace(/\{(\w+)\}/g,(_,key)=>String(vars?.[key]??""))):string{
 const s=summary && typeof summary==='object'?summary as Record<string,any>:{};const u=s.usage??s.verdict?.usage;
 if(isHubV14(s.verdict?.scoring_version)) return hubV14UsageText(u,tr);
 if(!u || typeof u.requests!=='number')return '';
 return `已知 ${u.total_tokens??0} token · ${u.requests} 次请求${(u.known_requests??0)<u.requests?' · 消耗未确认':''}`;
}
