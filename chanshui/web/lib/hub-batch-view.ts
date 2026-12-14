import type { HubBatchCounts, HubBatchMember, HubBatchState, HubPhase } from './hub-types';
import { object, videoScoreText } from './hub-report-view';
import { translate } from './i18n';
import { hasSavedPartialHubScore, isHubPartialScorePart, isVerifiedHubScoringVersion, isHubV14, visibleHubV14Score, hubV14UsageText } from './report-view';

type Translator = (label: string, vars?: Record<string, string | number>) => string;
const chinese: Translator = (label, vars) => translate('zh', label, vars);

export const batchStateLabel = (state: HubBatchState) => ({ ended: '已结束', running: '执行中', unknown: '状态待确认', saving_end: '结束处理中', paused: '异常暂停', queued: '等待执行' }[state] ?? '状态待确认');
export const phaseLabel = (phase?: HubPhase) => ({ queued: '等待执行', preparing: '准备中', running: '检测中', stopping: '停止确认中', saving_end: '正在保存结束状态', saving_cancel: '正在保存取消状态', paused: '异常暂停', unknown: '状态待确认', ended: '已结束' }[phase ?? 'unknown'] ?? '状态待确认');
export const emptyBatchFilter = { targetId: '', model: '', status: '', view: 'progress' as const, offset: 0 };
export const validBatchCounts = (counts: HubBatchCounts | undefined): counts is HubBatchCounts => Boolean(counts && Object.values(counts).every(n => Number.isInteger(n) && n >= 0) && counts.total >= 1 && counts.total <= 32 && counts.active + counts.waiting + counts.ended + counts.unconfirmed === counts.total && counts.complete + counts.partial + counts.abnormal + counts.cancelled === counts.ended);
export const duration = (ms: number, tr: Translator = chinese) => {
  if (!Number.isFinite(ms) || ms < 0) return tr('未确认');
  const seconds = Math.floor(ms / 1000), hour = Math.floor(seconds / 3600), minute = Math.floor(seconds % 3600 / 60), second = seconds % 60;
  return (hour ? tr('{n}小时', { n: hour }) : '') + (minute ? tr('{n}分', { n: minute }) : '') + tr('{n}秒', { n: second });
};
function stamp(value: unknown) { return typeof value === 'string' ? Date.parse(value) : typeof value === 'number' ? value : NaN; }
export const currentRunStart = (started: number, accepted: number, now: number) =>
  Number.isFinite(started) && started > 0 && started >= accepted && started <= now;
export function memberTimes(member: HubBatchMember | undefined, createdAt: number, now: number, tr: Translator = chinese) {
  const unknown = { wait: tr('未确认'), elapsed: tr('未确认'), budget: '' };
  if (!member) return unknown;
  const timing = object(member.timing), started = stamp(timing.started_at), finished = stamp(timing.finished_at);
  const retry = Boolean(member.retryId), accepted = retry ? member.retryAcceptedAtMs ?? NaN : createdAt;
  const startedCurrent = currentRunStart(started, accepted, now);
  const total = typeof timing.total_ms === 'number' && timing.total_ms >= 0 ? timing.total_ms : NaN;
  const queued = ['queued', 'preparing'].includes(member.phase);
  const time = (ms: number) => duration(ms, tr);
  const elapsed = startedCurrent && !queued && Number.isFinite(total) && finished >= started
    ? time(total)
    : startedCurrent && ['running', 'stopping'].includes(member.phase) && !Number.isFinite(finished)
      ? time(Math.max(0, now - started) + (Number.isFinite(total) ? total : 0))
      : retry && Number.isFinite(total)
        ? tr('以前累计 {elapsed}；本轮待确认', { elapsed: time(total) })
        : tr(queued ? '尚未开始' : '未确认');
  const wait = startedCurrent && !queued
    ? time(started - accepted)
    : queued && Number.isFinite(accepted)
      ? time(Math.max(0, now - accepted))
      : tr(member.finishConfirmed && !startedCurrent ? '未开始检测，历史等待时长未记录' : '未记录');
  const working = ['running', 'stopping', 'preparing'].includes(member.phase);
  const budget = !working ? '' : startedCurrent && Number.isFinite(member.totalTimeoutSeconds)
    ? tr('本轮执行时间还剩{remaining}；这不是预计完成时间，到时会结束本轮检测。', {
      remaining: time(Math.max(0, member.totalTimeoutSeconds! * 1000 - (now - started))),
    })
    : tr('本轮尚未开始或起点待确认');
  return { wait: retry && startedCurrent ? tr('本轮 {wait}（首轮等待未记录）', { wait }) : wait, elapsed, budget };
}
export const batchResultParts = [
 {id:'usage',label:'已知用量'},
 {id:'gpt_official',label:'GPT 协议核对'},
 {id:'strictness',label:'协议校验'},{id:'deep',label:'深度体检'},{id:'forcecache',label:'强制缓存'},{id:'deepseek_official',label:'DeepSeek 渠道'},{id:'kimi_kvv',label:'Kimi 渠道'},
  { id: 'iq', label: '推理' }, { id: 'vision', label: '识图' }, { id: 'tools', label: '工具' }, { id: 'cache', label: '缓存' }, { id: 'injection', label: '注入' }, { id: 'web', label: '联网' }, { id: 'thinking', label: '思维' }, { id: 'fingerprint', label: '数字/行为指纹' },
];
const baseScoreParts = ['fingerprint', 'iq', 'vision', 'injection', 'tools', 'web', 'thinking', 'cache'];
const optionalScoreParts = new Set(['strictness', 'deep', 'forcecache', 'deepseek_official', 'kimi_kvv', 'gpt_official']);
export function resultCell(
  summary: unknown,
  key: string,
  tr: Translator = chinese,
  finished = false,
): string {
  const value = object(summary), total = object(value.total), parts = Array.isArray(total.parts) ? total.parts : [];
  const v14 = isHubV14(object(value.verdict).scoring_version);
  if (v14 && key === 'total') {
    if (!finished) return tr('本轮不公布最终分');
    const score = value.totalScore === null && total.complete === true ? tr('本次不计总分')
      : visibleHubV14Score(object(value.verdict).scoring_version, value.totalScore, finished)
        ? tr('{n} 分', {n:value.totalScore}) : tr('本次未生成最终分，请查看报告');
    return [score, videoScoreText(value, tr)].filter(Boolean).join(' · ');
  }
  if (v14 && key === 'usage') return hubV14UsageText(value.usage ?? object(value.verdict).usage, tr);
  const savedPartialScore = hasSavedPartialHubScore(object(value.verdict).scoring_version, value.totalScore, total.complete);
  const partialScore = finished && savedPartialScore;
  if (key === 'total' && total.complete === true && value.totalScore === null && parts.length && !parts.some(part => object(part).applicable === true)) return tr('本次不计总分');
  if (key === 'total') {
    if (partialScore) return tr('{n} 分（含未验证项）', { n: value.totalScore as number });
    if (total.complete === true && typeof value.totalScore === 'number') return tr('{n} 分', { n: value.totalScore });
    if (total.complete === true && typeof total.score === 'number' && value.totalScore !== null) return tr('{n} 分', { n: total.score });
    return typeof total.reason === 'string' ? tr('总分尚未确认（{reason}）', { reason: tr(total.reason) }) : tr('总分尚未确认');
  }
  if (key === 'usage') {
    const u = object(value.usage ?? object(value.verdict).usage);
    if (typeof u.requests !== 'number') return tr('当时未记录用量');
    const figures = tr('已知 {tokens} token · {requests} 次请求', { tokens: u.total_tokens ?? 0, requests: u.requests });
    return (u.known_requests ?? 0) < u.requests ? figures + ' · ' + tr('消耗未确认') : figures;
  }
  if (key === 'knowledge') {
    const knowledge = object(value.knowledge);
    if (!Object.keys(knowledge).length) return tr('尚无板块汇总，请查看报告');
    if (knowledge.status === 'not_selected') return tr('未选择');
    const label = typeof knowledge.label === 'string' ? knowledge.label : '尚未确认';
    return `${label}${typeof knowledge.correct === 'number' && typeof knowledge.total === 'number' ? ` · ${knowledge.correct}/${knowledge.total}` : ''}`;
  }
  const part = parts.map(object).find(part => part.key === key);
  if (!part) {
    if (finished && optionalScoreParts.has(key) && isVerifiedHubScoringVersion(object(value.verdict).scoring_version) &&
        baseScoreParts.every(key => parts.some(part => object(part).key === key))) return tr('不适用／未选择');
    return tr('尚无板块汇总，请查看报告');
  }
  if (part.applicable !== true) return tr('不适用／未选择');
  if (v14 && part.known !== true && !finished) return tr('本轮尚未完成');
  if (v14 && finished && typeof part.points === 'number' && typeof part.max_points === 'number') return `${part.points}/${part.max_points}（${tr(part.known !== true ? '含验证失败' : '已取得结果')}；${tr('计入总分')} ${part.contribution??0}）`;
  if (savedPartialScore && !finished && isHubPartialScorePart(key)) return tr('尚未确认');
  if (part.known !== true && !(partialScore && key === 'strictness')) return key === 'cache' && part.points === 0 ? tr('尚未确认，暂计0分') : tr('尚未确认');
  if (typeof part.points !== 'number' || typeof part.max_points !== 'number') return tr('尚无可靠分数，请查看报告');
  return `${part.points}/${part.max_points}${typeof part.contribution === 'number' ? `（计入总分 ${part.contribution}）` : ''}`;
}
