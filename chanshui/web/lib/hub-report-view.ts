import type { DetectVerdict, Probe, TotalPart } from './api';
import type { HubItem, HubReport } from './hub-types';
import { hubItemTitle, isHubTerminal, reportFinishConfirmed, reportStatus } from './hub-policy';
import { ASTRA_VIDEO, videoStates, hasUnconfirmedIQ, isVerifiedHubScoringVersion, isHubV14, visibleHubV14Score, hubV14CheckState, usageConcern, HUB_SCORING_VERSION_V15 } from './report-view';

export const object = (value: unknown): Record<string, any> => value && typeof value === 'object' && !Array.isArray(value) ? value as Record<string, any> : {};

export function videoScoreText(summary: unknown, tr: (label: string, vars?: Record<string, string | number>) => string) {
  const saved = object(summary);
  if (object(saved.verdict).scoring_version !== HUB_SCORING_VERSION_V15 || !saved.astraVideo || saved.blacklist) return '';
  const {read, joint} = videoStates(saved.astraVideo);
  if (read === '通过' && joint !== '未确认') return tr('视频专项 {score}/2', {score: joint === '通过' ? 2 : 1});
  return tr('视频专项 · 读取{read} · 联合推理{joint}', {read:tr(read), joint:tr(joint)});
}
const finite = (value: unknown): value is number => typeof value === 'number' && Number.isFinite(value);
const earnedIQNote = '百分制按各题实际得到的分数计算。逐题可以查看得分、半分和保留的模型回答。';

export const isV14HubReport = (report: HubReport) => isHubV14(object(object(report.summary).verdict).scoring_version);
export const isV15HubReport = (report: HubReport) => object(object(report.summary).verdict).scoring_version === HUB_SCORING_VERSION_V15;
export function hubReportStatus(report: HubReport) {
  return report.status === 'partial' && (isV15HubReport(report) || object(report.summary?.astraVideo).joint === 'unknown')
    ? '检测已结束，部分项目未确认' : reportStatus(report.status, isV14HubReport(report));
}
export function isVerifiedHubReport(report: HubReport): boolean {
  return isVerifiedHubScoringVersion(object(object(report.summary).verdict).scoring_version);
}
const HUB_SINGLE_ASK_VERSIONS = new Set([
  '2023b9ea39b9b10f965d32f236d8a8d461164956',
  '360b505a4f4e35473288371e04592206db391d22',
  '5322846049ec9c41f93c42f069223a2b73a85281',
  'e24ff8b01c1aa16863575766c8fceb5e36c8406e',
]);

export function isCurrentHubReport(report: HubReport): boolean {
  const summary = object(report.summary);
  if (summary.singleAsk === true) return HUB_SINGLE_ASK_VERSIONS.has(summary.upstreamVersion);
  return isVerifiedHubReport(report);
}

export function isWritableHubReport(report: HubReport): boolean {
  const summary = object(report.summary);
  return !summary.blacklist && !object(summary.verdict).blacklist && isCurrentHubReport(report);
}
export const isBlockedHubItem = (item: HubItem): boolean => object(item.result?.evidence).status === 'blocked';
const blockedMessage = '命中上游作假名单，本次没有向该地址发送检测请求；展开题目可查看名单来源和原因。';
// A policy decision has no ordinary probe DTO, even though the item is done.
const probeKeys = ['fingerprint','injection','hidden','tools','web','cache','thinking','vision','iq','knowledge','conversation','integrity','claude_deep','force_cache','deepseek_official','kimi_kvv','gpt_official','token_inflation'] as const;
export function itemJudgment(item: HubItem) {
  return typeof item.result?.judgment === 'string' ? { status: item.result.judgment } : item.result?.judgment ?? {};
}
const modelSpecialties = new Set(['thinking', 'claude_deep', 'cache_force', 'deepseek_official', 'kimi_kvv']);
function isInapplicableModelItem(item: HubItem): boolean {
  return itemJudgment(item).status === 'not_applicable' &&
    (modelSpecialties.has(item.definition.kind) || item.definition.judge?.type === 'model_identity');
}
export function canRetryHubItem(item: HubItem): boolean {
  return !isBlockedHubItem(item) && !isInapplicableModelItem(item) &&
    (item.status === 'error' || Boolean(item.result?.error) || itemJudgment(item).status === 'unknown' || ['queued', 'running'].includes(item.status));
}
// The server accepts unfinished items or an unknown judgment. A message alone
// (for example on an older saved result) does not grant a retry.
export function canSubmitHubItem(item: HubItem, v15: boolean) {
  return canRetryHubItem(item) && (!v15 || ['error', 'queued', 'running'].includes(item.status) || itemJudgment(item).status === 'unknown');
}
export function retryCandidates(items: HubItem[], v15: boolean) {
  return Array.from(new Map(items.filter(item => canSubmitHubItem(item, v15)).map(item => [item.itemId, item])).values());
}

export function v15ItemLabel(item: HubItem, parentStatus: string): string {
  if (isBlockedHubItem(item)) return '未发送请求';
  if (['queued','running'].includes(item.status)) {
    if (isHubTerminal(parentStatus)) return item.status === 'queued' ? '本次未执行' : '未完成';
    return item.status === 'queued' ? '等待中' : '检测中';
  }
  const j = itemJudgment(item), e = object(item.result?.evidence);
  if (j.status === 'not_asked') return '本次未提问';
  if (j.status === 'not_applicable') return '不适用';
  if (item.status === 'error' || item.result?.error) {
    return item.result?.runRequests === 0 || item.attempts === 0 ? '未发送请求' : '请求失败';
  }
  if (j.status === 'unknown') return '证据不足';
  if (item.definition.kind === ASTRA_VIDEO) {
    const {label} = videoStates(e);
    return label === '未通过' ? '已完成未通过' : label;
  }
  if (item.definition.kind === 'token_inflation' && usageConcern(e)) return '需核实';
  if (item.definition.kind === 'fingerprint_numeric' && e.match_state === 'unavailable') return '仅供参考';
  if (item.definition.kind === 'knowledge' && (e.kind === 'wrong' || object(e.row).kind === 'wrong')) return '已完成未通过';
  if (hubV14Losses([item]).some(loss => loss.label === '未通过')) return '已完成未通过';
  return itemLabel(item, parentStatus, true);
}

export function itemLabel(item: HubItem, parentStatus: string, v14 = false): string {
  const j = itemJudgment(item);
  if (j.status === 'not_asked') return '本次未提问';
  if (j.status === 'not_applicable') return '不适用';
  if (isBlockedHubItem(item)) return '未发送请求';
  if (isHubTerminal(parentStatus) && ['queued', 'running'].includes(item.status)) return '未完成';
  if (['queued', 'running'].includes(item.status)) return item.status === 'queued' ? '等待中' : '检测中';
  if (item.definition.kind === ASTRA_VIDEO) return videoStates(item.result?.evidence).label;
  if (item.status === 'error' || item.result?.error) return v14 ? '验证失败' : '请求失败';
  if (j.status === 'unreviewed' || item.definition.judge.type === 'manual' && ['iq', 'vision'].includes(item.definition.kind)) return v14 ? '仅供参考' : '待人工查看';
  if (j.status === 'unknown') return v14 ? '验证失败' : '尚未确认';
  return reportStatus(item.status);
}
function isUnconfirmedSelfReport(item: HubItem): boolean {
  return item.definition.judge?.type === 'model_identity' && item.status === 'done' &&
    !item.result?.error && itemJudgment(item).status === 'unknown';
}
export function itemPoints(item: HubItem): string {
  if (isBlockedHubItem(item)) return '';
  const j = itemJudgment(item), earned = item.result?.earned ?? j.earned, max = item.result?.max ?? j.max ?? item.definition.maxScore;
  return j.status === 'known' && finite(earned) && finite(max) ? `${earned} / ${max}${j.half || item.result?.half ? '（半分）' : ''}` : '';
}
export function reportError(value: unknown): string {
  if (typeof value === 'string') return value.trim();
  const e = object(value);
  if (!Object.keys(e).length) return '';
  return Array.from(new Set([e.message, e.detail].filter(v => typeof v === 'string' && v.trim()))).join('。') || '报告有异常记录，但未提供具体原因；请核查运行状态和逐项结果。';
}
export const reportVersion = (report: HubReport) => JSON.stringify([
  report.reportId, report.retry?.id ?? report.retryId ?? '', report.updatedAtMs, report.status, report.itemCounts ?? {},
]);

/** Only adapt saved observations to the upstream presentation shape. */
function legacyHubReportView(report: HubReport, items: HubItem[], complete: boolean, verified: boolean) {
  const summary = object(report.summary), saved = object(summary.verdict);
  const v14 = isHubV14(saved.scoring_version);
  const normalFinish = ['done','partial'].includes(report.status) && reportFinishConfirmed(report);
  const blocked = Boolean(summary.blacklist || saved.blacklist);
  const nativeTotal = object(saved.total);
  const total = verified && Object.keys(nativeTotal).length ? nativeTotal : object(summary.total);
  const parts: TotalPart[] = Array.isArray(total.parts) ? total.parts : verified && Array.isArray(summary.parts) ? summary.parts : [];
  const applicable = parts.filter(p => p.applicable);
  const scoreKnown = v14 ? visibleHubV14Score(saved.scoring_version, total.score, normalFinish) && summary.totalScore === total.score : finite(total.score) && (blocked || applicable.length > 0 && applicable.every(p => p.known)) && total.complete !== false;
  const totalLabel = scoreKnown ? '' : v14 ? !normalFinish ? '本轮不公布最终分' : total.complete === true && total.score === null && !applicable.length ? '本次不计总分' : '本次未生成最终分，请查看报告' : total.complete === true && total.score === null && !applicable.length ? '本次不计总分' : isHubTerminal(report.status) ? '总分尚未确认' : '尚未完成';
  const groups: Record<string, HubItem[]> = {};
  for (const item of items) {
    const kind = item.definition.kind.startsWith('fingerprint_') ? 'fingerprint' : item.definition.kind;
    (groups[kind] ??= []).push(item);
  }
  const messages: Record<string, string> = {};
  const evidence = (kind: string) => {
    const rows = groups[kind] ?? [];
    if (!rows.length) { messages[kind] = complete ? '本次未选择此项，或没有已保存的结果。' : '正在读取本次已保存的结果…'; return null; }
    const item = rows[0], e = object(item.result?.evidence), j = itemJudgment(item);
    if (isBlockedHubItem(item)) { messages[kind] = blockedMessage; return null; }
    if (['queued', 'running'].includes(item.status)) {
      messages[kind] = `${itemLabel(item, report.status, v14)}；上次结果可在题目中查看。`;
      return null;
    }
    // A score may be unknown while the original probe has useful samples.
    // Status controls the score badge; it must not erase saved observations.
    if (Object.keys(e).length) return e;
    messages[kind] = item.result?.error || `${itemLabel(item, report.status, v14)}${j.reason ? '：' + j.reason : ''}`;
    return null;
  };
  const v: DetectVerdict = { injection: null, hidden: null, fingerprint: null, thinking: null, iq: null,
    total: { score: scoreKnown && (!verified || summary.totalScore !== null) ? total.score : verified ? null : 0, max: total.max ?? 100, reason: total.reason ?? '', parts },
  };
  if (verified) v.scoring_version = saved.scoring_version;
  v.iq = { score: finite(summary.iqScore) ? summary.iqScore : null, max: 100, paper_max: finite(summary.iqMax) ? summary.iqMax : 0, complete: finite(summary.iqScore), per_question: [], note: verified ? earnedIQNote : total.reason ?? '' };
  if (complete && !groups.iq?.length) messages.iq = '本次没有推理题，不计算推理分。';
  else if (complete && groups.iq?.every(item => item.definition.judge.type === 'manual')) messages.iq = '本次推理题仅供人工查看，不计算推理分。';
  const numeric = (groups.fingerprint ?? []).find(i => i.definition.kind === 'fingerprint_numeric');
  if (numeric) {
    const e = object(numeric.result?.evidence), a = object(e.attribution), behavior = object(summary.behavior);
    if (numeric.result?.error || e.compatible === false || !finite(a.topProb) || !finite(a.familyProb) || !finite(e.usedOutputs ?? a.usedOutputs)) messages.fingerprint = numeric.result?.error || e.note || '数字指纹尚未确认，不能据此判断模型身份。';
    else v.fingerprint = {
      basis: 'numeric', family: a.family ?? '', family_name: a.familyName ?? '', family_prob: a.familyProb ?? 0, top_model: a.topModel ?? '', top_prob: a.topProb,
      top_display: a.results?.find((r: any) => r.modelId === a.topModel)?.displayName,
      sample_min: e.sampleMin, confidence_target: 0.9, confidence_reached: a.topProb >= 0.9,
      results: (Array.isArray(a.results) ? a.results : []).map((r: any) => ({ model: r.modelId, display: r.displayName, probability: r.prob, similarity: r.jsSimilarity ?? 0 })),
      low_confidence: a.lowConfidence !== false, used_outputs: e.usedOutputs ?? a.usedOutputs ?? 0, sample_limit: e.sampleLimit ?? 10,
      requests: Array.isArray(e.samples) ? e.samples.length : undefined, note: e.note ?? '', behavioral_top3: behavior.compatible === false ? undefined : behavior.top3,
      behavior_note: behavior.note, evidence: (Array.isArray(e.samples) ? e.samples : []).map((s: any, i: number) => ({ id: String(i + 1), expected_count: s.expectedCount, parsed_count: s.parsedCount, answer: s.answer ?? '', error: s.error ?? '', ms: s.ms ?? 0 })),
    };
  } else messages.fingerprint = complete ? '本次没有可用的数字指纹结果。' : '正在读取本次已保存的结果…';
  const injection = evidence('injection');
  if (injection && Array.isArray(injection.points)) v.injection = injection as DetectVerdict['injection'];
  else if (!messages.injection) messages.injection = injection?.note || '注入大小尚未确认。';
  for (const kind of ['tools', 'web'] as const) {
    const e = evidence(kind);
    if (e) v[kind] = { ...e, status: typeof e.status === 'string' ? e.status : 'unknown', pass: typeof e.pass === 'boolean' ? e.pass : null, reason: e.reason ?? '没有收到足够的结构化证据，本项未经验证。', protocol: e.protocol ?? '' };
  }
  const cache = verified ? null : evidence('cache');
  if (cache) v.cache = { ...cache, pass: typeof cache.pass === 'boolean' ? cache.pass : null } as DetectVerdict['cache'];
  const thinking = evidence('thinking');
  if (thinking) v.thinking = { ...thinking, summary_score: thinking.summary_score ?? thinking.score } as DetectVerdict['thinking'];
  else if (!messages.thinking) messages.thinking = '思维摘要尚未确认。';
  const visions = groups.vision ?? [];
  if (visions.length === 1) {
    const item = visions[0], j = itemJudgment(item), earned = item.result?.earned ?? j.earned, max = item.result?.max ?? j.max ?? item.definition.maxScore;
    if (item.definition.judge.type !== 'manual' && item.status === 'done' && !item.result?.error && j.status === 'known' && finite(earned) && finite(max) && max > 0) {
      const recognized = item.result?.recognized === true;
      v.vision = { score: null, max: 100, recognized, recognized_score: recognized ? 50 : 0, recognized_max: 50,
        answer_score: Math.floor((earned * 50 + max / 2) / max), answer_max: 50, correct: earned === max, earned, question_max: max,
        note: '依据本次已保存的识图与答案判定展示。' };
    } else messages.vision = `${itemLabel(item, report.status, v14) === '完成' ? '尚未确认' : itemLabel(item, report.status, v14)}${item.result?.error ? '：' + item.result.error : ''}${item.definition.judge.type === 'manual' ? '；不参与自动总分。' : ''}`;
  } else if (visions.length > 1) messages.vision = `本次有${visions.length}道识图题，请展开逐题查看。`;
  const k = object(summary.knowledge);
  const knowledgeRows = (groups.knowledge ?? []).flatMap(item => {
    const j = itemJudgment(item), e = object(item.result?.evidence);
    if (isBlockedHubItem(item) || ['not_asked', 'not_applicable'].includes(j.status ?? '') || ['queued', 'running'].includes(item.status)) return [];
    const observation = (Array.isArray(k.observations) ? k.observations : []).find((row: any) => row.id === item.itemId);
    const kind = item.result?.error ? 'error' : e.kind ?? observation?.kind ?? 'invalid';
    return [{ id: item.itemId, quarter: '', happened_at: String(item.definition.parameters.date ?? observation?.date ?? ''), event: String(item.definition.parameters.event ?? item.definition.title), ok: kind === 'know', unsure: ['unknown','invalid','error'].includes(kind), kind, answer: item.result?.answer ?? '', error: item.result?.error }];
  });
  if (k.status === 'blocked') messages.knowledge = blockedMessage;
  else if (k.status === 'not_applicable') messages.knowledge = k.note || '本次没有适用的已发生事件；本次未提问。';
  else if (Object.keys(k).length && k.status !== 'not_selected' || knowledgeRows.length) {
    const range = k.status === 'range' && k.valid !== false;
    // Retain the original actual-event ladder. A wrong answer is not proof of a
    // knowledge boundary, even in old reports whose summary used that bound.
    const unknownUpper = knowledgeRows.some(row => row.happened_at === k.upper && row.kind === 'unknown');
    const label = range && k.lower && unknownUpper ? `知识≈${k.lower} 至 ${k.upper}（${knowledgeRows.length}问）` : k.lower ? `已答对事件至 ${k.lower}` : '本次知识事件检测';
    v.knowledge = { status: k.status ?? 'unknown', label, correct: knowledgeRows.filter(row => row.ok).length, total: knowledgeRows.length, reason: k.note || '旧报告保存的事件观测；取题和范围来自当时的版本。', protocol: report.protocol ?? '', rows: knowledgeRows };
  } else messages.knowledge = (groups.knowledge?.length ?? 0) ? '请展开逐题查看本次事件题观测；日期范围尚未确认。' : complete ? '本次未选择知识事件检测。' : '正在读取本次已保存的结果…';
  for (const [kind, rows] of Object.entries(groups)) {
    if (blocked || rows.every(isBlockedHubItem)) messages[kind] = blockedMessage;
  }
  if (blocked) {
    for (const key of probeKeys) (v as any)[key] = null;
    v.blacklist = object(summary.blacklist || saved.blacklist);
  }
  const labelFor = (item: HubItem) => isV15HubReport(report) ? v15ItemLabel(item, report.status) : itemLabel(item, report.status, v14);
  const probes: Probe[] = items.map(item => {
    const label = labelFor(item), j = itemJudgment(item);
    const status = ['not_asked', 'not_applicable'].includes(j.status ?? '') ? 'queued' : label === '未完成' ? 'cancelled' : ['请求失败','验证失败'].includes(label) ? 'error' : item.status;
    return { id: item.itemId, name: hubItemTitle(item.definition.kind, item.definition.title), status, ms: typeof item.result?.ms === 'number' ? item.result.ms : Math.max(0, (item.completedAtMs ?? 0) - (item.startedAtMs ?? 0)), error: item.result?.error };
  });
  const statusTexts = Object.fromEntries(items.map(item => {
    const label = labelFor(item);
    return [item.itemId, label === '未完成' && item.status === 'queued' ? '本次未执行' : label];
  }));
  const counts = report.itemCounts;
  const totalCount = counts ? Object.values(counts).reduce((n, count) => n + count, 0) : complete ? items.length : null;
  const finished = counts ? (counts.done ?? 0) + (counts.error ?? 0) : items.filter(i => ['done', 'error'].includes(i.status)).length;
  const unfinished = isHubTerminal(report.status) && totalCount !== null ? Math.max(0, totalCount - finished) : 0;
  return { verdict: v, totalLabel, groups, messages, probes, progress: { total: totalCount, finished, statusTexts, unfinished, hasRequestFailure: (counts?.error ?? 0) > 0, unconfirmedSelfReport: items.some(isUnconfirmedSelfReport) } };
}

function verifiedCacheView(verdict: DetectVerdict, cacheItems: HubItem[], complete: boolean) {
  const part = verdict.total?.parts?.find(part => part.key === 'cache');
  const visible = part?.applicable ?? (cacheItems.length > 0);
  const item = complete && cacheItems.length === 1 ? cacheItems[0] : undefined;
  let inlineItem: HubItem | undefined;
  if (item && part?.applicable && part.known && item.status === 'done' && itemJudgment(item).status === 'known' && !canRetryHubItem(item)) {
    const evidence = object(item.result?.evidence);
    if (!evidence.error && typeof evidence.pass === 'boolean' && Array.isArray(evidence.samples) && evidence.samples.length &&
        part.points === Number(evidence.pass) && part.contribution === (evidence.pass ? part.coefficient : 0)) {
      inlineItem = item;
    }
  }
  return { part, visible, inlineItem };
}

/** Decide per item: old/custom data must keep its readable fallback. */
export function hasOriginalItemDTO(item: HubItem): boolean {
  if (isBlockedHubItem(item)) return false;
  const e = object(item.result?.evidence);
  switch (item.definition.kind) {
    case 'iq': return typeof e.id === 'string' && typeof e.metrics === 'object';
    case 'vision': return 'question' in e;
    case 'knowledge': return typeof e.row === 'object' && e.row !== null;
    case 'fingerprint_numeric': return typeof e.basis === 'string';
    case 'fingerprint_behavior': return false;
    default: return Object.keys(e).length > 0;
  }
}

/** Native reports preserve the original probe DTOs and original summary.
 * Legacy reports are displayed as saved, never regraded into a fake new verdict. */
export function hubReportView(report: HubReport, savedItems: HubItem[], complete: boolean, readFailed = false) {
 // RetryReport keeps the previous result until this execution saves a new
 // one. In V15 never use that payload to grade, diagnose or count a pending item.
 const v15 = isV15HubReport(report);
 const items = savedItems.filter(item => !isInapplicableModelItem(item)).map(item =>
   v15 && ['queued','running'].includes(item.status) && item.result ? {...item, result:undefined} : item);
 const verified = isVerifiedHubReport(report);
 const view=legacyHubReportView(report,items,complete,verified);
 const summary=object(report.summary), saved=object(summary.verdict);
 const v14=isHubV14(saved.scoring_version);
 const normalFinish=['done','partial'].includes(report.status) && reportFinishConfirmed(report);
 const blocked = Boolean(summary.blacklist || saved.blacklist);
 const cacheView = verified ? verifiedCacheView(view.verdict, view.groups.cache ?? [], complete && !readFailed) : undefined;
 if (!Object.keys(saved).length || verified && !Object.keys(saved).some(key => key !== 'scoring_version')) return {...view,native:false,cacheView};
 const v={...saved} as DetectVerdict;
 if (blocked || !normalFinish || saved.scoring_version !== HUB_SCORING_VERSION_V15) {
  delete v.channel;
  delete v.capability;
 }
 for (const key of probeKeys) {
  const status = object(v[key]).status;
  if (blocked || status === 'blocked' ||
      status === 'not_applicable' && (modelSpecialties.has(key) || key === 'force_cache')) (v as any)[key] = null;
 }
 if (blocked) v.blacklist = object(summary.blacklist || saved.blacklist);
 if (verified) {
  if (v.total || Object.keys(object(summary.total)).length) {
   v.total={...view.verdict.total!, ...v.total, parts: view.verdict.total?.parts ?? []};
   if (summary.totalScore === null || v14 && (!normalFinish || summary.totalScore !== v.total.score)) v.total.score = null;
  }
  v.cache=null;
 }
 const messages:Record<string,string>={};
 for (const [kind, rows] of Object.entries(view.groups)) {
  if (blocked || rows.every(isBlockedHubItem)) messages[kind] = blockedMessage;
 }
 const iq=object(v.iq), lines:Record<string,any>[]=[];
 for (const item of items) {
  const e=object(item.result?.evidence);
  if (blocked || isBlockedHubItem(item)) continue;
  if (report.retry?.itemIds.includes(item.itemId) && ['queued','running'].includes(item.status) && ['claude_deep','cache_force','deepseek_official','kimi_kvv','gpt_official','token_inflation'].includes(item.definition.kind)) continue;
  if (!Object.keys(e).length) continue;
  switch(item.definition.kind) {
   case 'iq': if(typeof e.id==='string' && typeof e.metrics==='object') lines.push(e); break;
   case 'vision': if('question' in e) v.vision=e as any;break;
   case 'fingerprint_numeric': if('basis' in e) {
    const pending=report.retry?.itemIds.includes(item.itemId) && ['queued','running'].includes(item.status);
    const running=!report.processExited && (report.executionPhase ? report.executionPhase === 'running' : report.status === 'running');
    const previous=running ? '正在补测，下面保留的是上次回答。' : '下面保留的是上次回答。';
    v.fingerprint={...e} as any;
    const failure=item.result?.error || e.error || (pending ? previous : '');
    if (failure && v.fingerprint) v.fingerprint.error=String(failure);
   }break;
   case 'injection': v.injection=e as any;break;
   case 'tools':v.tools=e as any;break;
   case 'web':v.web=e as any;break;
   case 'cache':if(!verified) v.cache=e as any;break;
   case 'thinking':v.thinking=e as any;break;
   case 'claude_deep':v.claude_deep=e as any;break;
   case 'cache_force':v.force_cache=e as any;break;
   case 'deepseek_official':v.deepseek_official=e as any;break;
   case 'kimi_kvv':v.kimi_kvv=e as any;break;
   case 'gpt_official':v.gpt_official={ ...e, summary:e.summary || itemJudgment(item).reason || '', status:itemJudgment(item).status === 'not_applicable' ? 'not_applicable' : e.status, error:item.result?.error || e.error };break;
   case 'token_inflation':v.token_inflation=e as any;break;
  }
 }
 const turns=items.filter(item=>!blocked && !isBlockedHubItem(item) && item.definition.kind==='iq').flatMap(item=>{const e=object(item.result?.evidence);return Array.isArray(e.conversation_turns)?e.conversation_turns:[]});
 if(turns.length) v.conversation={...object(saved.conversation),rounds:turns.length,turns:turns.map((turn,index)=>({...turn,index:index+1,title:turn.title+(turn.run_id&&turn.run_id!=='initial'?' · 补测片段':'')}))} as any;
 v.sections=Array.from(new Set(items.map(item=>item.definition.kind.startsWith('fingerprint_')?'fingerprint':item.definition.kind)));
 if(!blocked && Object.keys(iq).length) v.iq={...iq,per_question:lines} as any;
 else if (!blocked && verified && (finite(summary.iqScore) || finite(summary.iqMax))) v.iq = {...view.verdict.iq,per_question:lines} as any;
 for (const kind of ['fingerprint','injection','tools','web','cache','thinking','vision'] as const) {
  if (!v[kind] && view.verdict[kind]) (v as any)[kind] = view.verdict[kind];
 }
 // Section metadata and all original knowledge fields are copied verbatim.
 // Full answer/sample bodies are joined from the item which stored that DTO.
 for(const kind of ['fingerprint','injection','tools','web','cache','thinking','vision','knowledge'] as const) {
  if(verified && kind==='cache') continue;
  if(!messages[kind] && !v[kind] && view.groups[kind]?.length) messages[kind]=complete?'本项尚无原版完整结果，请展开已保存的题目查看或补测失败项。':'正在读取本次已保存的原版结果…';
 }

 const nativeProbes:Probe[]=[];
 const statusTexts: Record<string, string> = {};
 const grouped=new Set<string>();
 const knowledgeMethod = object(v.knowledge?.boundary_review).method;
 const modelBank = knowledgeMethod === 'model_group' || knowledgeMethod === 'cross_year' && items.some(item => item.itemId === 'knowledge:venezuela_2026_custody');
 const sectionNames:Record<string,string>={fingerprint:'模型指纹归因',injection:'注入大小',cache:'缓存读写验证',tools:'工具调用检测',web:'联网检测',knowledge:object(v.knowledge?.boundary_review).method === 'model_group' ? '知识检测按型号核对' : '知识截止日期',thinking:'思维链回传',vision:'识图能力'};
 for(const item of items) {
  const kind=item.definition.kind.startsWith('fingerprint_')?'fingerprint':item.definition.kind;
  if(item.definition.kind==='fingerprint_behavior' && (view.groups.fingerprint??[]).some(x=>x.definition.kind==='fingerprint_numeric')) continue;
  const individual=kind==='iq' || item.definition.kind==='fingerprint_behavior';
  if(!individual && grouped.has(kind)) continue;
  if(!individual) grouped.add(kind);
  const rows=individual?[item]:(view.groups[kind]??[item]).filter(x=>x.definition.kind!=='fingerprint_behavior');
  const ended=isHubTerminal(report.status), pending=rows.some(x=>x.status==='running'||x.status==='queued');
  const observed=rows.some(x=>['done','error'].includes(x.status) && !(kind === 'knowledge' && modelBank && ['not_asked','not_applicable'].includes(itemJudgment(x).status ?? '')));
  const failed=!(kind === ASTRA_VIDEO && pending) && rows.some(x=>x.status==='error'||x.result?.error || v14 && itemJudgment(x).status === 'unknown') || kind==='knowledge' && object(v.knowledge).status==='error';
  const key = individual ? item.itemId : kind;
  if (v15) {
    const labels = rows.map(row => v15ItemLabel(row, report.status));
    const label = ['检测中','等待中','未完成','本次未执行','请求失败','证据不足','已完成未通过'].find(value => labels.includes(value))
      ?? (labels.every(value => value === labels[0]) ? labels[0] : '完成');
    statusTexts[key] = label;
    nativeProbes.push({id:key,name:individual?item.definition.title:(sectionNames[kind]??hubItemTitle(kind,item.definition.title)),
      status:pending ? ended ? 'cancelled' : rows.some(x => x.status === 'running') ? 'running' : 'queued' : label === '请求失败' ? 'error' : 'done',
      ms:0, error:!pending && label === '请求失败' ? rows.find(x=>x.result?.error)?.result?.error : undefined});
    continue;
  }
  if (blocked || rows.every(isBlockedHubItem)) statusTexts[individual?item.itemId:kind] = '未发送请求';
  else if (kind === 'gpt_official' && rows.every(row=>itemJudgment(row).status === 'not_applicable')) statusTexts[kind] = '不适用';
  else if (ended && pending) statusTexts[individual ? item.itemId : kind] = rows.every(row => row.status === 'queued') ? '本次未执行' : '未完成';
  else if (kind === ASTRA_VIDEO) statusTexts[kind] = itemLabel(item, report.status, v14);
  else if (isUnconfirmedSelfReport(item)) statusTexts[item.itemId] = v14 ? '验证失败' : '尚未确认';
  else if (v14 && failed) statusTexts[individual ? item.itemId : kind] = '验证失败';
  const status=pending&&!ended?(observed||rows.some(x=>x.status==='running')?'running':'queued'):failed?'error':pending?'cancelled':'done';
  nativeProbes.push({id:individual?item.itemId:kind,name:individual?item.definition.title:(sectionNames[kind]??hubItemTitle(kind,item.definition.title)),status,ms:rows.reduce((sum,x)=>sum+(Number(x.result?.ms)||0),0),error:failed?rows.find(x=>x.result?.error)?.result?.error:undefined});
 }
 const totalLabel=v14 ? view.totalLabel : report.retry && !isHubTerminal(report.status) ? '补测中' : hasUnconfirmedIQ(v) || verified && v.total?.score === null ? isHubTerminal(report.status) ? '总分尚未确认' : '尚未完成' : '';
 return {...view,verdict:v,totalLabel,messages,native:true,cacheView,probes:nativeProbes,progress:{...view.progress,statusTexts}};

}


export function v15Losses(items: HubItem[], parentStatus: string) {
  const existing = new Map(hubV14Losses(items).map(entry => [entry.item.itemId, entry]));
  return items.flatMap(item => {
    if (isBlockedHubItem(item)) return [];
    const label = v15ItemLabel(item, parentStatus);
    const loss = existing.get(item.itemId);
    const pending = ['queued','running'].includes(item.status);
    if (!pending && !loss && !['请求失败','未发送请求','证据不足','已完成未通过'].includes(label)) return [];
    return [{item:pending ? {...item,result:undefined} : item, label, reason:pending ? '' : loss?.reason || item.result?.error || itemJudgment(item).reason || ''}];
  });
}

export function hubV14Losses(items: HubItem[]) {
  const entries: { item: HubItem; label: string; reason: string }[] = [];
  for (const item of items) {
    if (isBlockedHubItem(item) || item.status === 'queued' || item.status === 'running') continue;
    const j = itemJudgment(item), e = object(item.result?.evidence);
    if (item.definition.kind === ASTRA_VIDEO) {
      const {label} = videoStates(e);
      if (label !== '通过') entries.push({item, label, reason: item.result?.error || j.reason || (label === '未通过'
        ? '数字或顺序与参考答案不符。可新建报告再测。' : '请查看读取记录后补测。')});
      continue;
    }
    if (item.definition.kind === 'token_inflation' && e.method === 'multiturn_conservation_v2') {
      const concern = usageConcern(e);
      if (concern) entries.push({item, label: j.status === 'unknown' ? '验证失败' : '需核实', reason: item.result?.error || e.error || (j.status === 'unknown' && j.reason) || concern});
      continue;
    }
    if (item.definition.kind === 'fingerprint_numeric' && e.match_state === 'mismatch') {
      entries.push({item, label:'未通过', reason:e.note});
      continue;
    }
    if (['not_applicable','not_asked','unreviewed'].includes(j.status ?? '') || item.definition.kind === 'token_inflation' || item.definition.kind === 'fingerprint_behavior' && item.status!=='error' && !item.result?.error && j.status!=='unknown' || item.definition.kind === 'knowledge' && item.status !== 'error' && !item.result?.error && j.status !== 'unknown' || item.definition.judge.type === 'manual' && ['iq','vision'].includes(item.definition.kind)) continue;
    const checks = Array.isArray(e.strictness) ? e.strictness : Array.isArray(e.checks) ? e.checks : [];
    const badChecks = checks.map(object).flatMap(c => {
      const state = hubV14CheckState(c as any, item.definition.kind);
      return ['未通过','验证失败'].includes(state.label) ? [`${c.title || c.name}：${state.label}${c.detail ? ' — ' + c.detail : ''}`] : [];
    });
    if (item.definition.kind === 'cache_force' && e.forced === false) {
      if (e.tier_5m === false) badChecks.push('5分钟档：未通过');
      if (e.tier_1h === false) badChecks.push('1小时档：未通过');
    }
    const failed = item.status === 'error' || !!item.result?.error || j.status === 'unknown';
    const earned = item.result?.earned ?? j.earned, max = item.result?.max ?? j.max ?? item.definition.maxScore;
    if (!failed && !badChecks.length && !(finite(earned) && finite(max) && earned < max) && e.pass !== false && e.forced !== true && !(finite(e.score) && finite(e.max_score) && e.score < e.max_score)) continue;
    const channelFailure = ['deepseek_official','kimi_kvv'].includes(item.definition.kind) && checks.some(raw => hubV14CheckState(object(raw) as any,item.definition.kind).label === '验证失败');
    const explanation = j.reason?.includes('总分未确认') ? '' : j.reason || (channelFailure ? '' : e.reason) || '';
    const reason = [item.result?.error || e.error || e.err || '', ...badChecks, explanation].filter(Boolean).join('；');
    entries.push({item, label: failed ? '验证失败' : '未通过', reason: reason || '请查看本项已保存的结果。'});
  }
  return entries;
}

export interface ItemReadState { cursor: string; batches: number; ids: Set<string>; cursors: Set<string>; complete: boolean }
export const newItemRead = (): ItemReadState => ({ cursor: '', batches: 0, ids: new Set(), cursors: new Set(), complete: false });
// 完整默认题库最多额外保留 13 道型号候选；普通题目上限仍为 128。
const maxReportItems = 128 + 13;
export async function readReportItems(call: import('./hub-types').HubCall, id: string, state: ItemReadState, current: () => boolean, onPage: (items: HubItem[]) => void) {
  while (current()) {
    const cursor = state.cursor;
    if (state.cursors.has(cursor)) throw new Error('报告回答的读取位置重复，已停止继续读取；请核查运行状态后重新读取。');
    const page = await call<import('./hub-types').HubPage<HubItem>>('items', { reportId: id, cursor, limit: 5 });
    if (!current()) return;
    const rows = page.items ?? [], fresh = rows.filter(i => !state.ids.has(i.itemId));
    if (state.ids.size + fresh.length > maxReportItems) throw new Error(`报告超过${maxReportItems}项，已保留已读取内容；请核查此报告的数据来源后重试读取。`);
    if (page.nextCursor && (!fresh.length || state.cursors.has(page.nextCursor) || page.nextCursor === cursor)) throw new Error('报告回答没有前进到下一批，已停止继续读取；已读内容仍可查看，请核查运行状态后重试读取。');
    state.cursors.add(cursor); rows.forEach(i => state.ids.add(i.itemId)); state.batches++;
    onPage(rows);
    if (!page.nextCursor) { state.complete = true; return; }
    state.cursor = page.nextCursor;
  }
}
