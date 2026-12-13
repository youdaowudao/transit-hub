import type { KnowledgeVerdict } from './api';
import { modelFamily } from '@/lib/report-view';

// Preserve the date precision used by each publisher.
export const gptDates = [
  ['GPT-6.3 Astra', '2026-05-18'],
  ['GPT-6.2 Astra', '2026-05-18'],
  ['GPT-6.2 Sol', '2026-06-01'],
  ['GPT-6.1 Sol', '2026-04-30'],
  ['GPT-6.1 Terra', '2026-06-01'],
  ['GPT-6 Astra', '2026-04-30'],
  ['GPT-6 Sol', '2026-04-20'],
  ['GPT-6 Luna', '2026-05-18'],
  ['GPT-5.6 Sol', '2026-02-16'],
  ['GPT-5.6 Terra', '2026-02-16'],
  ['GPT-5.6 Luna', '2026-02-16'],
  ['Chat Latest（chat-latest）', '2026-04-20'],
] as const;

export const claudeDates = [
  ['Claude Opus 5.5', '2026-06'],
  ['Claude Opus 5', '2026-05'],
  ['Claude Opus 4.8', '2026-01'],
  ['Claude Opus 4.7', '2026-01'],
  ['Claude Sonnet 5.5', '2026-06'],
  ['Claude Sonnet 5', '2026-01'],
  ['Claude Sonnet 4.6', '2025-08'],
  ['Claude Sonnet 4.5', '2025-01'],
  ['Claude Sonnet 4', '2025-01'],
  ['Claude Haiku 5.5', '2026-06'],
  ['Claude Haiku 4.5', '2025-02'],
] as const;

export const claudeFableMythosDates = [
  ['Claude Fable 5.2', '2026-06'],
  ['Claude Fable 5.1', '2026-06'],
  ['Claude Fable 5', '2026-01'],
  ['Claude Mythos 5.2', '2026-06'],
  ['Claude Mythos 5.1', '2026-06'],
  ['Claude Mythos 5', '2026-01'],
] as const;

export function knowledgeDateComparison(model: string, knowledge: KnowledgeVerdict, tr?: (source: string, vars?: Record<string, string | number>) => string): string | undefined {
  if (knowledge.status === 'not_selected' || knowledge.status === 'not_applicable') return;
  if (knowledge.boundary_review?.method === 'model_group') return;

  const name = model.trim().toLowerCase().replace(/^[^/]+\//, '');
  const normalized = name.replace(/[^a-z0-9]/g, '');
  const review = knowledge.boundary_review;
  const crossYear = review?.method === 'cross_year';
  const guessed = new Set(knowledge.guessed?.map(row => row.id));
  const reviewedModels = ['gpt6sol','gpt6astra','gpt61sol','gpt6luna','gpt61terra','gpt62astra','gpt62sol','gpt63astra'];
  if (reviewedModels.includes(normalized)) {
    if (!review) return;
    const match = gptDates.find(([name]) => name.toLowerCase().replace(/[^a-z0-9]/g, '') === normalized);
    if (!match) return;
    const [name, date] = match;
    const reference = tr ? tr('{model} 的公开知识截止日期为 {date}。', {model: name, date}) : name + ' 的公开知识截止日期为 ' + date + '。';
    const shared = '6.3 和 6.2 Astra 公开知识截止日期相同。这些题反映本轮回答，无法据此区分两款型号或推算训练完成时间。';
    const caveat = crossYear && knowledge.status !== 'custom' && ['gpt62astra','gpt63astra'].includes(normalized) ? (tr ? tr(shared) : shared) : '';
    const rows = knowledge.rows || [];
    const unknownDates = rows.filter(row => row.kind === 'unknown' && !row.error).map(row => row.happened_at).sort();
    const known = rows.filter(row => row.kind === 'know' && !row.error && !guessed.has(row.id));
    const conflict = unknownDates.length > 0 && known.some(row => row.happened_at >= unknownDates[0]);
    const reasons = ['no_anchor', 'two_unknown', 'no_question', 'limit'];
    const allowed = reasons.includes(review.reason) || (!crossYear && review.reason === 'outside_window');
    const later = new Set(known.filter(row => row.happened_at > date).map(row => row.happened_at));
    const ids = new Set(known.filter(row => row.happened_at > date).map(row => row.id));
    const safe = (knowledge.status === 'estimated' || (crossYear && knowledge.status === 'unknown')) && !knowledge.web_suspect &&
      !rows.some(row => row.error || row.kind === 'invalid' || row.kind === 'error') && !conflict && allowed;
    const late = '本轮答对了多道晚于所声明型号公开参考日期的事件。请核对上游型号和是否补充资料。';
    return reference + caveat + (safe && later.size >= 2 && ids.size >= 2 ? (tr ? tr(late) : late) : '');
  }

  const family = name === 'chat-latest' ? 'gpt' : modelFamily(model);
  if (family !== 'gpt' && family !== 'claude') return;
  const provider = family === 'gpt' ? 'GPT' : 'Claude';
  const dates = family === 'gpt' ? gptDates : [...claudeDates, ...claudeFableMythosDates];
  const verifiedRange = crossYear && review.status === 'two_unknown' && review.reason === 'two_unknown' && knowledge.status === 'estimated' &&
    /^\d{4}-\d{2}-\d{2}$/.test(review.from ?? '') && /^\d{4}-\d{2}-\d{2}$/.test(review.to ?? '') &&
    review.from! < review.to! && !knowledge.web_suspect && !knowledge.rows?.some(row => row.error || row.kind === 'invalid' || row.kind === 'error');
  if (crossYear && !verifiedRange) {
    const match = dates.find(([candidate]) => candidate.toLowerCase().replace(/[^a-z0-9]/g, '') === normalized ||
      (name === 'chat-latest' && candidate.includes('（chat-latest）')));
    return match ? `${match[0]} 的公开知识截止日期为 ${match[1]}。` : undefined;
  }

  if (knowledge.status === 'custom') return '本轮使用自定义事件题，暂无法按官方知识日期对照。';
  if (knowledge.status === 'invalid' || knowledge.web_suspect || knowledge.rows?.some(row => row.kind === 'invalid')) {
    return `本轮有无效回答或疑似联网，暂无法对照 ${provider} 型号。`;
  }

  const rows = knowledge.rows?.filter(row => !row.error && /^\d{4}-\d{2}-\d{2}$/.test(row.happened_at)) ?? [];
  const known = Array.from(new Set(rows.filter(row => row.kind === 'know' && !guessed.has(row.id)).map(row => row.happened_at))).sort();
  const unknown = Array.from(new Set(rows.filter(row => row.kind === 'unknown').map(row => row.happened_at))).sort();
  const lastKnown = crossYear ? review.from : known[known.length - 1];
  const firstUnknown = crossYear ? review.to : unknown[0];
  if (!lastKnown || !firstUnknown) return `本轮事件题证据不足，暂无法判断接近哪款 ${provider} 模型。`;
  if (lastKnown >= firstUnknown) return `本轮事件回答的日期边界互相冲突，暂无法对照 ${provider} 型号。`;

  const matches = dates.filter(([, date]) => {
    if (date.length === 7) return date >= lastKnown.slice(0, 7) && `${date}-01` < firstUnknown;
    return date >= lastKnown && date < firstUnknown;
  });
  if (matches.length === 0) return `参考名单中没有 ${provider} 型号的官方知识截止日期落在本轮区间。`;
  if (matches.length === 1) {
    const [candidate] = matches[0];
    if (known.length < 2 || (!crossYear && unknown.length < 2)) return `只有 ${candidate} 的官方知识截止日期落在本轮区间，仍需更多题确认。`;
    return `本轮知识表现最接近 ${candidate} 的公开知识日期。`;
  }
  const names = matches.slice(0, 3).map(([candidate]) => candidate).join('、');
  const candidates = matches.length > 3 ? `${names} 等 ${matches.length} 款模型` : names;
  return `本轮知识表现接近 ${candidates}，暂无法区分。`;
}

export function boundaryReviewText(reason: string, method?: string, crossYearLimit?: 10 | 16): string {
  if (method === 'model_group') {
    if (reason === 'invalid') return '本轮有题目未完成或回答无效，请展开查看具体原因并补测。';
    return '';
  }
  if (method === 'cross_year') {
    const reasons: Record<string, string> = {
      two_unknown: '有两道日期接近的事件均明确回答不知道。可展开查看题目和回答。',
      coverage_missing: '本报告不足两道不同日期的 2026 年事件答复，可展开查看已有回答。',
      no_anchor: '本轮缺少足够的答对或明确不知道的事件，可展开查看已有回答。',
      no_question: '附近没有第二道明确回答不知道的事件，可展开查看已有回答。',
      limit: crossYearLimit ? `本轮已问满 ${crossYearLimit} 道，可展开查看已有回答。` : '',
      conflict: crossYearLimit === 16
        ? '有一道较早的事件明确回答不知道，晚于它的答对还没有第二道题支持，现有回答不足以确认日期范围。'
        : '较晚的事件答对了，现有回答还不足以确认日期范围。',
      main_error: '本轮有知识题未完成，展开失败题可查看具体原因和补测入口。',
      invalid: '本轮有无效回答或疑似联网，可展开查看回答和判定。',
      interrupted: '检测已停止，已保存的回答仍可查看。',
    };
    return reasons[reason] ?? '';
  }
  const reasons: Record<string,string> = {
    two_unknown: '这两道事件均未确认。可展开查看题目与回答。',
    no_question: '这个窗口只有一道可用题，日期边界未确认。',
    limit: '本轮已问满 10 道，日期边界未确认。',
    conflict: '较晚的事件答对了，单次不知道不足以划出日期范围。',
    interrupted: '检测已停止，已保存回答可查看。',
    invalid: '本轮回答无效或疑似联网，请查看逐题原因。',
    answer_missing: '回答为空、被截断或未明确表示不知道，请查看该题响应。',
    main_error: '知识题请求未完成，请查看逐题错误并补测失败项。',
    check_known: '第二道事件答对了，与第一次回答不同。',
    check_wrong: '第二道题的答案与参考答案不符，请查看逐题判定。',
    check_error: '第二道请求失败，可补测本题。',
    observations_changed: '已补测，原日期边界不再适用，请查看最新回答。',
    retry_pending: '正在补测知识题，日期边界暂未确认。已保存的回答仍可查看。',
  };
  return reasons[reason] || '';
}
