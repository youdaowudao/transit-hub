"use client";

import { useRef, useState } from 'react';
import {
  INJECTION_TEXT as text,
  LOCAL_PROMPT_NOTE, usesLocalPrompt,
  impactLine,
  injectionFactLine,
  prefixLine,
  promptFullError,
  promptFullNote,
  promptLines,
  requestCell,
  requestRoundOverhead,
  requestTable,
  type CrossView,
} from '../lib/hub-crosscheck';
import { object } from '../lib/hub-report-view';
import { useI18n } from '../lib/i18n';
import type { HubCall, HubItem, HubPrefixPrompt } from '../lib/hub-types';

type PromptRead = { phase: 'loading' } | { phase: 'ok'; data: HubPrefixPrompt } | { phase: 'error'; error: string };

function OriginalInjectionDetail({ item, cross, model, call }: {
  item: HubItem;
  cross: CrossView;
  model: string;
  call: HubCall;
}) {
  const requested = useRef(new Set<string>());
  const [prompts, setPrompts] = useState<Record<string, PromptRead>>({});
  const {t:tr} = useI18n();
  const data = cross.phase === 'ok' ? cross.data : undefined;
  const impact = data && impactLine(data);
  const match = impact && data?.reference?.match;
  const prompt = match ? prompts[match.id] : undefined;
  const evidence = object(item.result?.evidence);
  const template = item.definition.template;
  const table = requestTable(evidence, template, item.result?.error, item.usableInjectionPoints ?? 0);
  const roundOverhead = requestRoundOverhead(evidence);

  async function readPrompt(id: string) {
    if (requested.current.has(id)) return;
    requested.current.add(id);
    setPrompts(current => ({ ...current, [id]: { phase: 'loading' } }));
    try {
      const response = await call<HubPrefixPrompt>('prefix-prompt', { promptId: id });
      setPrompts(current => ({ ...current, [id]: { phase: 'ok', data: response } }));
    } catch (error) {
      requested.current.delete(id);
      setPrompts(current => ({ ...current, [id]: { phase: 'error', error: promptFullError(error) } }));
    }
  }

  return <>
    <p className="muted">{injectionFactLine(evidence.points, template)}</p>
    <p className="muted">{prefixLine(cross)}</p>
    {impact && <><p className="muted">{impact}</p><p className="muted">{text.impactContext}</p></>}
    {data && promptLines(data, model).map(line => <p key={line} className="muted">{line}</p>)}
    {data && usesLocalPrompt(data) && <p className="muted">{tr(LOCAL_PROMPT_NOTE)}</p>}
    {match && <details key={match.id} className="fold" onToggle={event => {
      if (event.currentTarget.open) void readPrompt(match.id);
    }}>
      <summary>{text.promptTitle}</summary>
      {prompt?.phase === 'loading' && <p className="muted" role="status">{text.promptLoading}</p>}
      {prompt?.phase === 'error' && <p className="error-box" role="alert">{prompt.error}</p>}
      {prompt?.phase === 'ok' && <>
        <p className="muted">{promptFullNote(match, prompt.data.source)}</p>
        <pre>{prompt.data.text}</pre>
      </>}
    </details>}
    <details className="fold">
      <summary>{text.requestsTitle}</summary>
      <div className="table-wrap"><table>
        <thead><tr>{text.requestsColumns.map(label => <th key={label} scope="col">{label}</th>)}</tr></thead>
        <tbody>{table.rows.map((row, index) => <tr key={index}>
          {row.map((value, column) => <td key={text.requestsColumns[column]}>{requestCell(value)}</td>)}
        </tr>)}</tbody>
      </table></div>
      <p className="muted">{table.note}</p>
      {roundOverhead !== null && <p className="muted">{roundOverhead}</p>}
      <p className="muted">{text.scoring}</p>
    </details>
  </>;
}

export default function HubInjectionDetail(props:Parameters<typeof OriginalInjectionDetail>[0]) {
 const {t:tr} = useI18n();
 const ev=object(props.item.result?.evidence);
 if (ev.threshold_probe) {
   const probe = object(ev.threshold_probe);
   const points = Array.isArray(probe.points) ? probe.points.map(object) : [];
   return <>
     <h4>{tr('GPT 缓存门槛核对')}</h4>
     <p className={probe.reliable ? 'muted' : 'tone-warn'}>{tr(probe.reliable
       ? '本项按缓存门槛检查结果计分，原两次测量仍供前缀对照。'
       : '缓存门槛未能确认，仍按原两次测量估算。请核对上游用量。')}</p>
     {probe.note && <p className="muted">{tr(String(probe.note))}</p>}
     {points.length > 0 && <details className="fold">
       <summary>{tr('查看缓存门槛测量记录（{n} 个测量点）', {n:points.length})}</summary>
       <div className="table-wrap"><table>
         <thead><tr>{['样本字符','输入','缓存读取','缓存写入','合计'].map(label=><th key={label}>{tr(label)}</th>)}</tr></thead>
         <tbody>{points.map((p:Record<string,unknown>, i:number)=><tr key={i}>
           {[p.n,p.input,p.read ?? 0,p.write ?? 0,p.total].map((v,j)=><td key={j}>{requestCell(v) ?? '—'}</td>)}
         </tr>)}</tbody>
       </table></div>
     </details>}
     <OriginalInjectionDetail {...props} />
   </>;
 }
 if(ev.mode==='cache_threshold' || ev.mode==='visible_injection') return <section className="hub-note"><h3>首写门槛与可见计费用量</h3><p>这是Claude专项扫描结果；根据各次回包估计额外输入。缺字段、纯缓存读取或异常样本不会当作零注入满分。扫描不会修改主站设置。</p><p>{String(ev.note??'请查看各扫描点与字段来源。')}</p><details className="fold"><summary>展开扫描点和原始依据</summary><pre>{JSON.stringify(ev,null,2)}</pre></details></section>;
 return <OriginalInjectionDetail {...props}/>;
}
