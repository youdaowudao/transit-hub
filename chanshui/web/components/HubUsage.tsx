"use client";
import {useI18n} from '../lib/i18n';
import {hubV14UsageText, isHubV14} from '../lib/report-view';
import type {UsageSummary} from '../lib/api';
export function estimateHubUsage(sections:string[],model:string,conversation:boolean,iqCount=10){
 let min=0,max=0;const has=(key:string)=>sections.includes(key),claude=model.toLowerCase().includes('claude');
 if(has('iq')){min+=iqCount*1;max+=iqCount*3;if(conversation){min+=iqCount*2.5;max+=iqCount*4.5}}
 for(const [key,low,high] of [['vision',2,5],['fingerprint_numeric',5,20],['fingerprint_behavior',1,8],['injection',4,20],['tools',1,3],['web',1,4],['knowledge',1,8],['token_inflation',3,8]] as const)if(has(key)){min+=low;max+=high}
 if(has('cache') && !(has('iq')&&conversation)){min+=15;max+=25}
 if(claude){for(const [key,low,high] of [['thinking',3,12],['claude_deep',45,55],['cache_force',45,55]] as const)if(has(key)){min+=low;max+=high}}
 if(has('deepseek_official')&&model.toLowerCase().includes('deepseek')){min+=3;max+=8}
 if(has('kimi_kvv')&&/kimi|moonshot/i.test(model)){min+=3;max+=10}
 return {min,max}
}
export function HubEstimate({sections,model='',models,conversation,iqCount}:{sections:string[];model?:string;models?:string[];conversation:boolean;iqCount?:number}){
 const {t:tr}=useI18n();const list=models??[model];let low=0,high=0;for(const name of list){const e=estimateHubUsage(sections,name,conversation,iqCount??1),upper=estimateHubUsage(sections,name,conversation,iqCount??32);low+=e.min;high+=upper.max}
 return <p className="hub-note">{tr('预计用量')} ≈ {low.toFixed(0)}–{high.toFixed(0)}k token{iqCount===undefined&&sections.includes('iq')?tr('（题库题数尚未读到，暂按1～32道给出范围）'):''}。{tr('预计用量仅供参考；实测只合计上游已返回的用量，缺失部分无法确认，不代表实际账单金额。')}</p>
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
