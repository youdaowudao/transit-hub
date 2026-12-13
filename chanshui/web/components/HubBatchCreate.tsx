'use client';
import { useEffect, useRef, useState, type MutableRefObject, type ReactNode } from 'react';
import Select from './Select';
import { astraVideoProtocol, catalogAccount, catalogGroup, upstreamModelIds, verifiedContext, modelReadReason } from '../lib/hub-draft';
import { ASTRA_VIDEO } from '../lib/report-view';
import { HUB_KINDS, hubItemTitle, newHubID } from '../lib/hub-policy';
import {HubEstimate, HubQuestionMode, useVideoSelection, VideoOption, VideoProtocolNotice} from './HubUsage';
import type { HubBatchAccepted, HubBatchDetail, HubBatchRequest, HubCall, HubCatalog, HubContext, HubPage, HubProtocol, HubQuestionSummary, HubSettings } from '../lib/hub-types';
import { HubRequestError } from '../lib/hub-bridge';
import { useI18n } from '../lib/i18n';

export type BatchModelRead = { protocol?: HubProtocol; catalog: HubCatalog; context?: Record<string, string>; models: string[]; status: 'loading' | 'done' | 'failed'; reason?: string; promise?: Promise<void> };
export const batchAccountKey = (targetId: string, groupId: string) => JSON.stringify([targetId, groupId]);
type Chosen = { key: string; targetId: string; groupId: string; models: string[]; manual: string };
const reason = (e: unknown) => e instanceof Error ? e.message : '原因尚未确认，请核查运行状态。';
const newRow = (targetId: string, groupId: string): Chosen => ({ key: batchAccountKey(targetId, groupId), targetId, groupId, models: [], manual: '' });
const copyNumber = (id: string) => navigator.clipboard ? navigator.clipboard.writeText(id) : Promise.reject(new Error('浏览器未开放剪贴板'));

export default function HubBatchCreate({ call, catalog, catalogNow, workspaceId, active, sections, conversation, onConversationChange, defaultIQCount,settings, settingsReady=true, onSubmissionLock, available, sectionPicker, modelsCache, approvalToken, canApprove, onAccepted }: {
  call: HubCall; catalog: HubCatalog | null; catalogNow: () => HubCatalog | null; workspaceId: string; active: boolean; sections: string[]; conversation: boolean; onConversationChange: (value: boolean) => void; defaultIQCount?: number;
  settings: HubSettings | null; settingsReady?: boolean; onSubmissionLock?: (value: boolean) => void; available: boolean; sectionPicker: (extra: ReactNode, clearVideo: () => void, offersVideo: boolean) => ReactNode; modelsCache: MutableRefObject<Map<string, BatchModelRead>>;
  approvalToken: () => number; canApprove: (token: number) => boolean; onAccepted: (id: string, known?: HubBatchDetail) => void;
}) {
  const { t: tr } = useI18n();
  const [groupId, setGroupId] = useState(''), [chosen, setChosen] = useState<Chosen[]>([]), [notice, setNotice] = useState(''), [epoch, setEpoch] = useState(0);
  const [preview, setPreview] = useState<{request: HubBatchRequest; settings: HubSettings} | null>(null);
  const frozen = preview?.request, frozenRef = useRef<HubBatchRequest | null>(null);
  const rejectedBatchId = useRef<string | null>(null);
  const [unknown, setUnknown] = useState(false), [busy, setBusy] = useState(false), busyRef = useRef(false), alive = useRef(true);
  const [partial, setPartial] = useState(false), [selectedQuestions, setSelectedQuestions] = useState<Record<string, HubQuestionSummary>>({});
  const selectedQuestionsRef = useRef(selectedQuestions); selectedQuestionsRef.current = selectedQuestions;
  const [invalidQuestions, setInvalidQuestions] = useState<string[]>([]);
  const scanQuestions = useRef<Record<string, Set<string>>>({});
  const [pages, setPages] = useState<Record<string, HubPage<HubQuestionSummary>>>({}), [questionError, setQuestionError] = useState('');
  const questionBusy = useRef(new Set<string>());
  const currentRows = useRef(chosen); currentRows.current = chosen;
  const rerender = () => { if (alive.current) setEpoch(n => n + 1); };
  useEffect(() => { alive.current = true; return () => { alive.current = false; }; }, []);
  const replaceFrozen = (value: HubBatchRequest | null) => {
    frozenRef.current = value;
    setPreview(value && settings ? {request: value, settings} : null);
  };
  // A changed revision invalidates a preview, never an already submitted
  // batch whose receipt is uncertain.
  useEffect(()=>{
    if (frozen && !unknown && !busyRef.current && settings && frozen.settingsRevision !== settings.revision) {
      replaceFrozen(null);setNotice(tr('运行设置已更新，请重新核对检测清单。'));
    }
  },[settings?.revision,frozen,unknown,busy,tr]);
  useEffect(()=>{onSubmissionLock?.(busy || unknown);return ()=>onSubmissionLock?.(false);},[busy,unknown,onSubmissionLock]);
  const cached = (row: Chosen) => {
    const read = modelsCache.current.get(row.key), account = catalogAccount(catalog, row.groupId, row.targetId);
    return read && read.catalog === catalog && account && read.protocol === account.protocol ? read : undefined;
  };
  const readModels = async (row: Chosen, force = false) => {
    const source = catalogNow(), account = catalogAccount(source, row.groupId, row.targetId);
    if (!source || !account || !alive.current) return;
    let old = modelsCache.current.get(row.key);
    if (old?.catalog !== source || old.protocol !== account.protocol) old = undefined;
    if (!force && old) { if (old.promise) await old.promise; if (!modelsCache.current.has(row.key) && catalogNow() === source && currentRows.current.some(r => r.key === row.key)) return readModels(row); rerender(); return; }
    const read: BatchModelRead = { catalog: source, protocol: account.protocol, context: old?.context, status: 'loading', models: [] };
    modelsCache.current.set(row.key, read); rerender();
    const valid = () => alive.current && catalogNow() === source && modelsCache.current.get(row.key) === read;
    read.promise = (async () => {
      try {
        if (!read.context) read.context = verifiedContext(await call<HubContext>('context', { targetId: row.targetId, groupId: row.groupId }), workspaceId, {...row, protocol: account.protocol});
        if (!valid()) return;
        const list = await call<{models?: unknown}>('models', { targetId: row.targetId, groupId: row.groupId, expectedContext: read.context });
        if (valid()) { read.models = upstreamModelIds(list).map(m => m.trim()).filter(m => m && new TextEncoder().encode(m).length <= 256); read.status = 'done'; }
      } catch (e) { if (valid()) { read.status = 'failed'; read.reason = modelReadReason(tr(reason(e)), e instanceof HubRequestError ? e.status : 0); } }
      finally { read.promise = undefined; rerender(); }
    })();
    await read.promise;
  };
  const toggleAccount = (targetId: string, checked: boolean) => {
    const row = newRow(targetId, groupId);
    setChosen(old => checked ? [...old.filter(v => v.key !== row.key), row] : old.filter(v => v.key !== row.key));
    if (checked) void readModels(row);
  };
  const update = (key: string, fn: (row: Chosen) => Chosen) => setChosen(old => old.map(row => row.key === key ? fn(row) : row));
  const toggleModel = (key: string, model: string, checked: boolean) => update(key, row => ({ ...row, models: checked ? Array.from(new Set([...row.models, model])) : row.models.filter(m => m !== model) }));
  const applyModels = (row: Chosen) => {
    setChosen(old => old.map(other => {
      if (other.key === row.key || other.groupId !== row.groupId) return other;
      const list = cached(other)?.models ?? [];
      return { ...other, models: Array.from(new Set([...other.models, ...row.models.filter(m => list.includes(m))])) };
    }));
    setNotice(tr('已将本账号勾选的模型应用到同组其他已选账号的已读取列表；未列出的模型仍需明确手动填写。'));
  };
  const tasks = chosen.flatMap(row => row.models.map(model => ({
    row, model, videoProtocol: astraVideoProtocol(model, settings, cached(row)?.context?.protocol),
  })));
  const videoCount = tasks.filter(t => t.videoProtocol === 'Responses').length;
  const video = useVideoSelection(active && videoCount ? JSON.stringify([groupId, chosen.map(r => [r.key, r.models]), tasks.map(t => t.videoProtocol)]) : '');
  const frozenVideo = frozen?.selectedSectionIds.includes(ASTRA_VIDEO);
  const frozenVideoRows = new Set(frozenVideo && preview ? preview.request.tasks.filter(t =>
    astraVideoProtocol(t.model, preview.settings, t.expectedContext.protocol) === 'Responses') : []);
  useEffect(() => {
    if (frozenVideo && !video.checked && !busyRef.current && !unknown) replaceFrozen(null);
  }, [frozenVideo, video.checked, busy, unknown]);
  const conflicts = tasks.filter((task, i) => tasks.findIndex(t => t.row.targetId === task.row.targetId && t.model === task.model) !== i);
  const actualQuestions = Object.values(selectedQuestions).filter(q => sections.includes(q.kind));
  const actualQuestionIds = actualQuestions.map(q => q.id);
  const invalidActualIds = invalidQuestions.filter(id => actualQuestionIds.includes(id));
  const selectedKinds = partial ? actualQuestions.map(q => q.kind) : sections;
  const onlyVideo = video.checked && !selectedKinds.length;
  const emptyRows = onlyVideo ? tasks.flatMap((task, i) => task.videoProtocol === 'Responses' ? [] : [i + 1]) : [];
  const labels = HUB_KINDS.filter(k => selectedKinds.includes(k.value)).map(k => tr(k.label));
  const frozenQuestions = frozen?.selectedQuestionIds.filter(id => id !== ASTRA_VIDEO).map(id => selectedQuestions[id]) ?? [];
  const frozenKinds = frozen?.selectedQuestionIds.length ? frozenQuestions.map(q => q.kind) : frozen?.selectedSectionIds.filter(id => id !== ASTRA_VIDEO) ?? [];
  const validTasks = tasks.every(({ row }) => {
    const read = cached(row);
    return read?.context && read.status !== 'loading' && read.context.protocol === catalogAccount(catalog, row.groupId, row.targetId)?.protocol;
  });
  const canPrepare = active && available && settingsReady && Number.isSafeInteger(settings?.revision) &&
    tasks.length > 0 && tasks.length <= 32 && !conflicts.length && validTasks &&
    (selectedKinds.length > 0 || video.checked) && !emptyRows.length && (!partial || !invalidActualIds.length);
  const loadQuestions = async (kind: string, cursor = '') => {
    if (questionBusy.current.has(kind)) return;
    questionBusy.current.add(kind); setQuestionError('');
    try {
      const page = await call<HubPage<HubQuestionSummary>>('questions', { kind, cursor, limit: 20 });
      if (alive.current) {
        const seen = cursor ? scanQuestions.current[kind] ?? new Set<string>() : new Set<string>();
        page.items.forEach(q => seen.add(q.id)); scanQuestions.current[kind] = seen;
        const invalid = (q: HubQuestionSummary) => q.kind === kind && (page.items.some(next => next.id === q.id && !next.enabled) || !page.nextCursor && !seen.has(q.id));
        setInvalidQuestions(old => Array.from(new Set([...old.filter(id => !page.items.some(q => q.id === id && (q.enabled))), ...Object.values(selectedQuestionsRef.current).filter(invalid).map(q => q.id)])));
        setPages(old => ({ ...old, [kind]: { ...page, items: cursor ? Array.from(new Map([...(old[kind]?.items ?? []), ...page.items].map(q => [q.id, q])).values()) : page.items } }));
      }
    } catch (e) { if (alive.current) setQuestionError(tr('读取题库摘要未完成：{reason}。请重试读取。', { reason: tr(reason(e)) })); }
    finally { questionBusy.current.delete(kind); rerender(); }
  };
  const prepare = () => {
    if (busyRef.current || frozenRef.current || !settings || !canPrepare) return;
    const requestTasks: HubBatchRequest['tasks'] = [];
    for (const { row, model } of tasks) {
      const data = cached(row);
      if (!data?.context || data.status === 'loading' || data.context.protocol !== catalogAccount(catalog, row.groupId, row.targetId)?.protocol) { setNotice(tr('所选账号或协议尚未核对，请重新读取该账号后再核对清单；本次未发送检测题目。')); return; }
      requestTasks.push({ reportId: newHubID(), targetId: row.targetId, groupId: row.groupId, model, expectedContext: { ...data.context } });
    }
    setNotice(''); setUnknown(false);
    const selectedSectionIds = [...sections], selectedQuestionIds = partial ? Array.from(new Set(actualQuestionIds)) : [];
    if (video.checked) {
      selectedSectionIds.push(ASTRA_VIDEO);
      if (partial) selectedQuestionIds.push(ASTRA_VIDEO);
    }
    replaceFrozen({ conversation, batchId: rejectedBatchId.current ?? newHubID(), settingsRevision: settings.revision, selectedSectionIds, selectedQuestionIds, tasks: requestTasks });
  };
  const submit = async (lookup = false) => {
    const request = frozenRef.current, token = approvalToken();
    if (!request || busyRef.current || !active || !lookup && !unknown && (!settingsReady || request.settingsRevision !== settings?.revision)) return;
    busyRef.current = true; setBusy(true); setNotice('');
    let approved = false;
    const live = () => alive.current && frozenRef.current === request;
    const accepted = (known?: HubBatchDetail) => {
      rejectedBatchId.current = null;
      replaceFrozen(null); setUnknown(false); setChosen([]); setSelectedQuestions({}); setInvalidQuestions([]); setPartial(false); setNotice(''); onAccepted(request.batchId, known);
    };
    try {
      if (lookup) {
        const result = await call<HubBatchDetail>('batch', { batchId: request.batchId, offset: 0, limit: 20, view: 'progress' });
        if (!live()) return;
        if (result.batchId !== request.batchId) throw new Error(tr('返回的批次编号不一致，请按原编号查询。'));
        accepted(result); return;
      }
      const result = await call<HubBatchAccepted>('start-batch', { ...request }, undefined, { approveBatch: protocols => {
        if (!live() || !canApprove(token) || protocols.length !== request.tasks.length) return false;
        const current = catalogNow();
        approved = request.tasks.every((task, index) => {
          const entry = protocols[index], account = catalogAccount(current, task.groupId, task.targetId);
          return entry?.targetId === task.targetId && entry.groupId === task.groupId && entry.protocol === task.expectedContext.protocol && account?.protocol === entry.protocol;
        });
        return approved;
      } });
      if (!live()) return;
      if (!result.accepted || result.batchId !== request.batchId || !Array.isArray(result.reportIds) || result.reportIds.length !== request.tasks.length || !result.reportIds.every((id, i) => id === request.tasks[i].reportId)) throw new Error(tr('返回的批次清单不一致，请按原编号查询。'));
      accepted();
    } catch (e) {
      if (!live()) return;
      if (!lookup && e instanceof HubRequestError && e.status === 422 && e.details.step === 'selection' &&
          e.details.operationResult === 'not_started' && !e.details.batchId) {
        const members = typeof e.details.detail === 'string' ? e.details.detail.split(',').flatMap(value => {
          const index = Number(value);
          const task = Number.isInteger(index) ? request.tasks[index - 1] : undefined;
          return task ? [`${index}. ${task.model}`] : [];
        }) : [];
        rejectedBatchId.current = request.batchId;
        replaceFrozen(null); setUnknown(false);
        const rejectedModels = members.length ? tr('不适用的型号：{models}。', { models: members.join('、') }) : '';
        setNotice([tr('本次整批未创建：{reason} 请检查后重新核对。', { reason: tr(reason(e)) }), rejectedModels].filter(Boolean).join(' '));
      }
      else if (!lookup && !approved && !unknown) { replaceFrozen(null); setNotice(tr('清单核对未完成：{reason}。本次没有发送问题，请重新核对。', { reason: tr(reason(e)) })); }
      else if (!lookup && !unknown && e instanceof HubRequestError && e.details.operationResult === 'not_started' && !e.details.batchId) { replaceFrozen(null); setNotice(tr('本次整批未创建：{reason} 请检查后重新核对。', { reason: tr(reason(e)) })); }
      else { setUnknown(true); setNotice(tr('本批受理结果尚未确认：{reason}。请查询原批次{batchId}，不要另建一批；已发请求是否发生以查询结果为准。', { reason: tr(reason(e)), batchId: request.batchId })); }
    } finally { if (alive.current) { busyRef.current = false; setBusy(false); } }
  };
  const group = catalogGroup(catalog, groupId);
  const offersVideo = active && (frozen ? Boolean(frozenVideo) : videoCount > 0);
  return <section className="hero-card hub-card" aria-label={tr('批量检测清单')}>
    <h2>{tr('批量检测')}</h2><p className="muted">{tr('选择多个账号和模型，共用下面勾选的检测项目。每个账号与模型组合生成一份报告，按顺序执行，不会修改主站。')}</p>
    <fieldset disabled={Boolean(frozen) || busy} className="hub-batch-fieldset">
      <div className="field"><label>{tr('批量分组')}<Select value={groupId} onChange={e => setGroupId(e.target.value)}><option value="">{tr('请选择分组')}</option>{catalog?.groups.map(g => <option key={g.id} value={g.id}>{`${g.name}${catalog.groups.some(other => other.id !== g.id && other.name === g.name) ? ` #${g.id}` : ''}`}</option>)}</Select></label></div>
      {!group && <p className="muted">{tr('请选择分组；未读到名单时请在窗口顶部更新。')}</p>}
      {group?.accountsError && <p className="hub-error">{tr('未读到该组账号，请点击窗口顶部「更新分组和账号」后重试。')}</p>}
      {group && !group.accountsError && <div className="hub-sections">{group.accounts.map(a => <label className="hub-checkbox" key={a.targetId}><input type="checkbox" checked={chosen.some(row => row.targetId === a.targetId && row.groupId === groupId)} onChange={e => toggleAccount(a.targetId, e.target.checked)} />{a.accountName}{a.accountId ? ` #${a.accountId}` : ''}</label>)}</div>}
      <p className="muted">{tr('只向所选账号读取模型列表，此时没有开始检测。未读到时可重试，或确认后手动填写模型名。')}</p>
      {chosen.map(row => { const read = cached(row), account = catalogAccount(catalog, row.groupId, row.targetId), models = Array.from(new Set([...(read?.models ?? []), ...row.models])); return <div className="hub-batch-account" key={row.key} data-batch-account={row.key}>
        <div className="section-heading"><strong>{account?.accountName || row.targetId} · {catalogGroup(catalog, row.groupId)?.name || row.groupId}</strong><button type="button" className="btn-secondary hub-small" onClick={() => setChosen(old => old.filter(other => other.key !== row.key))}>{tr('移除账号')}</button></div>
        {!account ? <p className="hub-error">{tr('此账号已不在当前名单，请移除或更新分组和账号。')}</p> : read?.status === 'loading' ? <p role="status">{tr('正在读取此账号的模型列表…')}</p> : !read || read.status === 'failed' ? <p className="hub-error">{read?.reason ? tr('模型名单尚未确认：{reason}。', { reason: tr(read.reason) }) : tr('模型名单尚未确认。')}<button type="button" className="hub-text-button" onClick={() => void readModels(row, true)}>{tr('重试读取模型')}</button></p> : <p className="muted">{tr('已读取 {count} 个模型；未列出的模型不会默认选择。', { count: read.models.length })}</p>}
        <div className="hub-sections">{models.map(model => {
          const protocol = tasks.find(t => t.row === row && t.model === model)?.videoProtocol;
          return <div key={model}><label className="hub-checkbox"><input type="checkbox" checked={row.models.includes(model)} onChange={e => toggleModel(row.key, model, e.target.checked)} />{model}</label>
            {active && !frozen && protocol && (protocol !== 'Responses' ? <VideoProtocolNotice protocol={protocol} /> : video.checked && <strong>{tr('视频专项')}</strong>)}
          </div>;
        })}</div>
        <div className="hub-search field"><label>{tr('手动填写模型名')}<input value={row.manual} onChange={e => update(row.key, v => ({ ...v, manual: e.target.value }))} /></label><button type="button" className="btn-secondary" disabled={!row.manual.trim()} onClick={() => { const model = row.manual.trim(); if (new TextEncoder().encode(model).length > 256) { setNotice(tr('模型名最多256字节，请修改后再添加。')); return; } update(row.key, v => ({ ...v, models: Array.from(new Set([...v.models, model])), manual: '' })); }}>{tr('添加模型')}</button></div>
        <button type="button" className="btn-secondary hub-small" disabled={!row.models.length} onClick={() => applyModels(row)}>{tr('将所选模型应用到同组其他账号')}</button>
      </div>; })}
      {conflicts.map(({row, model}) => <p key={`${row.key}:${model}`} className="hub-error">{tr('同一账号的模型 {model} 在不同分组重复选择，请指定使用哪个组：', { model })}{tasks.filter(t => t.row.targetId === row.targetId && t.model === model).map(t => <button key={t.row.key} type="button" className="btn-secondary hub-small" onClick={() => setChosen(old => old.map(other => other.targetId === row.targetId && other.key !== t.row.key ? { ...other, models: other.models.filter(m => m !== model) } : other))}>{tr('只使用 {group}', { group: catalogGroup(catalog, t.row.groupId)?.name || t.row.groupId })}</button>)}</p>)}
      <HubQuestionMode conversation={frozen ? frozen.conversation ?? true : conversation} onChange={onConversationChange} />
      {sectionPicker(active && !frozen && videoCount > 0 && settings && <>
        <VideoOption {...video} />
        {video.checked && <HubEstimate sections={selectedKinds} conversation={conversation}
          targets={tasks.map(({row,model}) => ({model, protocol:settings.protocol || cached(row)?.context?.protocol}))}
          iqCount={partial ? actualQuestions.filter(q => q.kind === 'iq').length : defaultIQCount}
          video={{count:videoCount, budget:settings.maxOutputTokens}} />}
      </>, () => video.setChecked(false), offersVideo)}
      <details className="fold"><summary>{tr('选择单题（可选）')}</summary><p className="muted">{tr(offersVideo ? '勾选后，普通分类只测选中的题目。只测视频时无需再选普通题。' : '默认全部已启用题目；选择部分题目时仅检测勾选分类内实际选中的题目，空选择不能提交。')}</p><label className="hub-checkbox"><input type="checkbox" checked={partial} onChange={e => setPartial(e.target.checked)} />{tr('选择部分题目')}</label>{partial && HUB_KINDS.filter(k => sections.includes(k.value)).map(k => <div key={k.value}><button type="button" className="btn-secondary hub-small" disabled={questionBusy.current.has(k.value)} onClick={() => void loadQuestions(k.value)}>{tr('{section} · 读取题目', { section: tr(k.label) })}</button>{pages[k.value]?.items.filter(q => q.enabled).map(q => <label key={q.id} className="hub-checkbox"><input type="checkbox" checked={Boolean(selectedQuestions[q.id])} onChange={e => { const checked = e.target.checked; setSelectedQuestions(old => {const next = {...old}; if (checked) next[q.id] = q; else delete next[q.id]; return next;}); if (!checked) setInvalidQuestions(old => old.filter(id => id !== q.id)); }} />{tr(hubItemTitle(q.kind,q.title))}</label>)}{pages[k.value]?.nextCursor && <button type="button" className="btn-secondary hub-small" onClick={() => void loadQuestions(k.value, pages[k.value].nextCursor)}>{tr('下一页题目')}</button>}</div>)}{partial && actualQuestions.length > 0 && <div className="hub-note"><strong>{tr('已勾选题目（包含其他页）')}</strong>{actualQuestions.map(q => <p key={q.id}>{tr(hubItemTitle(q.kind,q.title))}{invalidActualIds.includes(q.id) && tr('（已禁用或删除，请移除）')} <button type="button" className="hub-text-button" onClick={() => {setSelectedQuestions(old => {const next = {...old}; delete next[q.id]; return next;}); setInvalidQuestions(old => old.filter(id=>id!==q.id));}}>{tr('移除此题')}</button></p>)}</div>}{invalidActualIds.length > 0 && <p role="alert" className="hub-error">{tr('所选题目已变化，请移除无效题目后核对清单；不会静默减少题目。')}</p>}{questionError && <p role="alert" className="hub-error">{questionError}</p>}</details>
      {!frozen && <p className="hub-note">{onlyVideo ? tr('仅选择视频专项，适用 {n}/{count} 份报告。', {n:videoCount, count:tasks.length}) : tr('已选择 {count} 份报告（账号 × 模型），共同项目：{sections}。{questions}。', { count: tasks.length, sections: labels.join(tr('、')) || tr('未选择'), questions: partial ? tr('已选{count}题', { count: actualQuestionIds.length }) : tr('全部已启用题目') })}</p>}
      {!frozen && validTasks && emptyRows.length > 0 && <p role="alert" className="hub-error">{tr('第 {rows} 项不能检测视频，当前没有其他项目。请移除这些组合或勾选适用的普通题。本次整批未创建，也未发送检测请求。', {rows:emptyRows.join(tr('、'))})}</p>}
      {tasks.length > 32 && <p role="alert" className="hub-error">{tr('本批最多32份，请减少组合或分开提交；本次没有创建报告或发送检测请求。')}</p>}
      <button type="button" className="btn-primary" disabled={!canPrepare} onClick={prepare}>{tr('核对检测清单')}</button>
    </fieldset>
    {frozen && preview && <section className="hub-note" aria-label={tr('本批冻结清单')}><h3>{tr('确认检测清单')}</h3>
      {frozenKinds.includes('iq') && <p>{(frozen.conversation ?? true)
        ? tr('本批每份报告中的推理题都在同一段对话里逐题问。')
        : tr('本批推理题每题独立，可以同时问。')}</p>}
      <HubEstimate
        sections={frozenKinds}
        targets={frozen.tasks.map(t => ({ model: t.model, protocol: preview.settings.protocol || t.expectedContext.protocol }))}
        conversation={frozen.conversation ?? true}
        iqCount={frozenQuestions.length ? frozenQuestions.filter(q => q.kind === 'iq').length : defaultIQCount}
        video={frozenVideo ? {count:frozenVideoRows.size, budget:preview.settings.maxOutputTokens} : undefined}
      />
      {frozenKinds.length > 0 ? <>
        <p>{tr('本批将创建{count}份报告，共同选题：{sections}。确认时按型号核对，只有适用项目才会检测。多轮检测和失败重试可能增加用量，不修改主站。', { count: frozen.tasks.length, sections: HUB_KINDS.filter(k => frozenKinds.includes(k.value)).map(k => tr(k.label)).join(tr('、')) })}</p>
        <p>{tr('创建时采用当前已保存题库。')}{frozenQuestions.length ? tr('已选择{count}题：{questions}。', { count: frozenQuestions.length, questions: frozenQuestions.map(q => tr(hubItemTitle(q.kind, q.title))).join(tr('、')) }) : tr('全部已启用题目。')}</p>
      </> : <p>{tr('仅选择视频专项，适用 {n}/{count} 份报告。', {n:frozenVideoRows.size, count:frozen.tasks.length})}</p>}
      {frozenVideo && <p>{tr('视频专项只用于其中 {n} 份 6.3 Astra 报告，打开对应报告查看两项结果。', {n:frozenVideoRows.size})}</p>}
      <ol>{frozen.tasks.map(t => <li key={t.reportId}>{catalogAccount(catalog, t.groupId, t.targetId)?.accountName || t.targetId} · {catalogGroup(catalog, t.groupId)?.name || t.groupId} · {t.model}{frozenVideoRows.has(t) && <strong> · {tr('视频专项')}</strong>}</li>)}</ol>
      <p>{tr('批次编号：')}<b>{frozen.batchId}</b> <button type="button" className="hub-text-button" onClick={() => { void copyNumber(frozen.batchId).then(() => setNotice(tr('已复制批次编号。')), () => setNotice(tr('复制未完成，请手动选择编号复制。'))); }}>{tr('复制批次编号')}</button></p>
      {unknown ? <><p>{tr('原批次确实未创建时，重试会按这份清单开始并可能产生费用；已经受理时只返回原批，不重复检测或修改主站。')}</p><p>{tr('关闭窗口会丢弃本次未保存的清单，不自动重发；请保留原批次编号。')}</p><div className="actions hub-wrap"><button type="button" className="btn-secondary" disabled={busy} onClick={() => void submit(true)}>{tr('查询本批受理结果')}</button><button type="button" className="btn-primary" disabled={busy} onClick={() => void submit()}>{tr('用原编号重试受理')}</button></div></> : <><p>{tr('确认以上清单后开始；收起或关闭窗口不会停止已受理的任务。')}</p><div className="actions"><button type="button" className="btn-primary" disabled={busy || !settingsReady || frozen.settingsRevision!==settings?.revision} onClick={() => void submit()}>{tr('开始本批检测')}</button><button type="button" className="btn-secondary" disabled={busy} onClick={() => replaceFrozen(null)}>{tr('返回修改清单')}</button></div></>}
    </section>}
    {notice && <p role="status" className={unknown ? 'hub-error' : 'hub-note'}>{notice}</p>}
  </section>;
}
