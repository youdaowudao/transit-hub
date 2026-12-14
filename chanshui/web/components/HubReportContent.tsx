"use client";
import { useEffect, useRef, useState, type ReactNode } from 'react';
import ResultCards from './ResultCards';
 import HubSpecialCards from './HubSpecialCards';
 import ScoreHero from './ScoreHero';
 import ConversationPanel from './ConversationPanel';
 import {HubUsage} from './HubUsage';
import HubCrossCheckCard from './HubCrossCheckCard';
import HubInjectionDetail from './HubInjectionDetail';
import {SingleAnswer} from './SingleAskPanel';
import {object, videoScoreText} from '../lib/hub-report-view';
import {translateError} from '../lib/error-i18n';
import type {Metrics} from '../lib/api';
import ProbeTimeline from './ProbeTimeline';
import { retryRound } from './HubBatchView';
import { ItemExecution, ReportProgress } from './ElapsedTime';
import HubQuestionDetails from './HubQuestionDetails';
import { HubProbeEvidence, VideoResults } from './ProbeEvidence';
import { hubReportView, hubV14Losses, isV14HubReport, itemJudgment, canSubmitHubItem, isV15HubReport, v15ItemLabel, v15Losses, hasOriginalItemDTO, isVerifiedHubReport, isCurrentHubReport, isWritableHubReport, isBlockedHubItem, reportVersion } from '../lib/hub-report-view';
import { useI18n } from '../lib/i18n';
import { GPT_INJECTION_NOTE, isHubTerminal, reportFinishConfirmed } from '../lib/hub-policy';
import { CROSS_UNKNOWN_ERROR, INJECTION_NOTE, usablePoints, type CrossView } from '../lib/hub-crosscheck';
import { ASTRA_VIDEO, videoStates, fingerprintState, hasSavedPartialHubScore, isHubPartialScorePart } from '../lib/report-view';
import { boundaryReviewText, knowledgeDateComparison } from '../lib/knowledge-dates';
import type { HubCall, HubCrossCheck, HubItem, HubReport } from '../lib/hub-types';

type CrossState = {
  version: string; op: number; state: 'idle' | 'loading' | 'ok' | 'error' | 'stale';
  attempts: number; data?: HubCrossCheck; error?: string;
};
const crossBackoff = [1000, 2000, 4000] as const;

export default function HubReportContent({
  report, items, complete, readFailed, call, onRetry, retryDisabled,
  itemsReadVersion, retryHold, retryMessage, readHold, onRefresh, statusUnconfirmed = false, itemReadFailed = false, mayJudge,
}: {
  report: HubReport; items: HubItem[]; complete: boolean; readFailed?: boolean; call: HubCall;
  onRetry?: (ids: string[]) => void; retryDisabled?: boolean;
  retryMessage?: {text:string; ids:string[]}; itemsReadVersion: string; retryHold: boolean; readHold: boolean; onRefresh: (expectedReportId: string) => Promise<void>;
  statusUnconfirmed?: boolean; itemReadFailed?: boolean; mayJudge?: (version: string) => boolean;
}) {
  const { t: tr } = useI18n();
  // An old persisted terminal status is not confirmation that this round exited or saved.
  const confirmed = report.executionPhase ? reportFinishConfirmed(report) : isHubTerminal(report.status);
  const presentationStatus = !confirmed && isHubTerminal(report.status) ? 'running' : report.status;
  const endedWithoutConfirmation = !confirmed && (report.executionPhase === 'ended' || !report.executionPhase && report.status !== 'queued' && report.processExited);
  const displayPhase = statusUnconfirmed || endedWithoutConfirmation ? 'unknown' : report.executionPhase;
  const currentVersion = reportVersion(report);
  const itemsReady = complete && itemsReadVersion === currentVersion;
  const v15 = isV15HubReport(report);
  const paused = retryHold || readHold || statusUnconfirmed || itemReadFailed;
  const ready = itemsReady && !paused && !readFailed;
  // Keep the selection separate from the saved result. Pages can still belong
  // to the preceding snapshot while the next version is being loaded.
  const savedVideo = items.find(item => item.definition.kind === ASTRA_VIDEO);
  const hasVideo = v15 && Boolean(savedVideo || report.retry?.itemIds.includes(ASTRA_VIDEO) || report.summary?.astraVideo);
  const hasVision = items.some(item => item.definition.kind === 'vision') || Boolean(object(report.summary?.verdict).vision) || report.retry?.itemIds.includes('vision');
  const video = ready ? savedVideo : undefined;
  const confirming = retryHold && itemsReady;
  const currentItems = v15 && !ready ? confirming ? items.filter(item => item.definition.kind !== ASTRA_VIDEO) : [] : items;
  const view = hubReportView({...report, status: presentationStatus, executionPhase: displayPhase}, currentItems, v15 ? ready : complete, readFailed);
  const probes = confirming && v15 ? [] : view.probes;
  const labels = view.progress.statusTexts;
  const feedback = (id:string) => retryMessage?.ids.includes(id) && <p role="status" className="muted">{retryMessage.text}</p>;
  if (v15 && !ready && hasVision) {
    probes.push({id:'vision', name:'识图能力', ms:0, status:'queued'});
    labels.vision = '正在读取';
  }
  if (hasVideo) {
    const index = probes.findIndex(p => p.id === ASTRA_VIDEO);
    const probe = index < 0 ? {id:ASTRA_VIDEO, name:'视频专项', ms:0, status:'queued'} : probes.splice(index,1)[0];
    const visionId = view.native ? 'vision' : view.groups.vision?.[0]?.itemId ?? 'vision';
    const visionIndex = probes.findIndex(p => p.id === visionId);
    probes.splice(visionIndex < 0 ? probes.length : visionIndex + 1, 0, probe);
    if (!video) labels[ASTRA_VIDEO] = '正在读取';
    else if (!isBlockedHubItem(video) && ['error','done'].includes(video.status)) {
      const {read, joint} = videoStates(video.result?.evidence);
      const label = v15ItemLabel(video, presentationStatus);
      labels[ASTRA_VIDEO] = [tr(label), read !== '通过' && tr('读取{state}',{state:tr(read)}), joint === '未确认' && tr('联合推理未确认')].filter(Boolean).join(' · ');
    }
  }
  if (v15 && ready && view.native && view.groups.knowledge) {
    const asked = view.groups.knowledge.filter(item => ['done','error'].includes(item.status) &&
      !['not_asked','not_applicable'].includes(itemJudgment(item).status ?? ''));
    const failed = asked.filter(item => v15ItemLabel(item,presentationStatus) === '请求失败').length;
    if (failed) labels.knowledge = tr('{state} · 请求失败 {failed}/{n} 题', {state:tr(labels.knowledge),failed,n:asked.length});
  }
  const collecting = !confirmed && !report.processExited && (displayPhase ? displayPhase === 'running' : report.status === 'running');
  const retryRunning = collecting || displayPhase === 'queued' || displayPhase === 'preparing' || !displayPhase && report.status === 'queued';
  const verified = isVerifiedHubReport(report);
  const v14 = isV14HubReport(report);
  const lossTitle = tr(v15 ? '未通过或需要核实的项目' : '未通过或验证失败项目');
  const [openLoss, setOpenLoss] = useState("");
  const currentReport = isCurrentHubReport(report);
  const blocked = Boolean(view.verdict.blacklist);
  const readOnly = !isWritableHubReport(report);
  onRetry=readOnly ? undefined : onRetry;
  retryDisabled=retryDisabled || readOnly || v15 && (!ready || !reportFinishConfirmed(report) || Boolean(report.batchId && !report.batchFirstFinishedAtMs));

  const singleAsk = object(report.summary).singleAsk === true;
  const retryActive = Boolean(report.retry) && ['queued', 'running'].includes(report.status);
  const progress = !report.itemCounts && (!itemsReady || v15 && !ready) ? { ...view.progress, total: null, unfinished: 0 } : view.progress;
  const pendingLabel = displayPhase === 'unknown' || ['paused', 'saving_end', 'saving_cancel', 'stopping'].includes(displayPhase ?? '')
    ? '检测状态待确认'
    : confirmed && !itemsReady ? itemReadFailed ? '本题最新状态尚未读齐，请继续读取回答。' : '正在读取本题最新状态' : undefined;
  const readyToJudge = itemsReady && reportFinishConfirmed(report) && !retryActive && !retryHold && !readHold && !statusUnconfirmed;
  const finishedScore = (!v15 || ready) && (report.status === 'done' || report.status === 'partial') &&
    reportFinishConfirmed(report) && !retryHold && !readHold && !statusUnconfirmed;
  // The saved total can arrive before the item judgments for this report version.
  const preserveTotalScore = Boolean(view.cacheView?.part?.applicable &&
    (!itemsReady || view.groups.cache?.some(item => itemJudgment(item).source === 'manual')));
  const crossReady = !blocked && !singleAsk && reportFinishConfirmed(report) && !retryActive && !retryHold && !readHold && itemsReady;

  const [cross, setCross] = useState<CrossState>({ version: '', op: 0, state: 'idle', attempts: 0 });
  const opSeq = useRef(0);
  const busyOp = useRef(0);
  const alive = useRef(true);
  useEffect(() => {
    alive.current = true;
    return () => { alive.current = false; };
  }, []);
  const live = useRef({ version: currentVersion, crossReady, readyToJudge });
  live.current = { version: currentVersion, crossReady, readyToJudge };
  const questionState = {
    reportStatus: presentationStatus,
    v14, v15, retryMessage,
    pendingLabel,
    judgeDisabled: !readyToJudge,
    mayJudge: () => alive.current && live.current.version === currentVersion && live.current.readyToJudge && (mayJudge?.(currentVersion) ?? true),
  };
  const refreshReport = () => onRefresh(report.reportId);
  const [wake, setWake] = useState(0);
  const [manualRefresh, setManualRefresh] = useState(false);
  const effective = cross.version === currentVersion ? cross : { state: 'idle' as const, attempts: 0 };

  const own = (op: number, next: Omit<CrossState, 'op'>) => {
    setCross(existing => existing.op === op ? { ...next, op } : existing);
  };
  const finish = (op: number) => {
    if (busyOp.current === op) busyOp.current = 0;
    setWake(n => n + 1);
  };
  const loadCross = async (used: number) => {
    const op = ++opSeq.current;
    busyOp.current = op;
    const version = currentVersion;
    const updated = report.updatedAtMs;
    const status = report.status;
    const attempts = used + 1;
    const base = { version, attempts };
    setCross({ ...base, op, state: 'loading' });
    const canRetry = () => alive.current && live.current.version === version && live.current.crossReady;
    const shouldPause = () => live.current.version !== version || (attempts === 1 && !live.current.crossReady);
    try {
      let data: HubCrossCheck;
      for (let request = 0; ; request++) {
        try {
          data = await call<HubCrossCheck>('cross-check', { reportId: report.reportId });
          break;
        } catch (error) {
          if (object(error).status !== 429 || request >= crossBackoff.length || !canRetry()) throw error;
          await new Promise(resolve => setTimeout(resolve, crossBackoff[request]));
          if (!canRetry()) throw error;
        }
      }
      if (!alive.current) return;
      if (live.current.version !== version) own(op, { ...base, state: 'idle' });
      else if (data.reportUpdatedAtMs === updated && data.reportStatus === status) own(op, { ...base, state: 'ok', data });
      else if (shouldPause()) own(op, { ...base, state: 'idle' });
      else own(op, { ...base, state: 'stale' });
    } catch (error) {
      if (!alive.current) return;
      if (shouldPause()) own(op, { ...base, state: 'idle' });
      else own(op, { ...base, state: 'error', error: (error instanceof Error && error.message) || CROSS_UNKNOWN_ERROR });
    } finally {
      finish(op);
    }
  };
  useEffect(() => {
    if (crossReady && effective.state === 'idle' && busyOp.current === 0) void loadCross(effective.attempts);
  }, [crossReady, currentVersion, cross, wake]);

  const retryCross = () => setCross({ version: currentVersion, op: 0, state: 'idle', attempts: 0 });
  const refreshCross = async () => {
    const pressed = currentVersion;
    setManualRefresh(true);
    try {
      await refreshReport();
    } catch {
      // The existing report flow displays its own refresh error.
    } finally {
      if (alive.current) {
        setManualRefresh(false);
        setCross(existing => existing.state === 'stale' && existing.version === pressed
          ? { version: live.current.version, op: 0, state: 'idle', attempts: 0 }
          : existing);
      }
    }
  };
  const refreshingStale = manualRefresh && effective.state === 'stale' && !readHold && !retryHold;
  const crossView: CrossView =
    !crossReady && !refreshingStale ? { phase: 'wait', wait: (!confirmed || retryActive || retryHold) ? 'H3' : 'H3b' }
    : effective.state === 'ok' ? { phase: 'ok', data: effective.data }
    : effective.state === 'error' ? { phase: 'error', error: effective.error }
    : effective.state === 'stale' ? { phase: 'stale' }
    : { phase: 'loading' };
  const injections = itemsReady ? items.filter(item => item.definition.kind === 'injection') : [];
  const injection = (!v15 || ready) && injections.length === 1 && (object(injections[0].result?.evidence).threshold_probe || ['cache_threshold','visible_injection'].includes(object(injections[0].result?.evidence).mode) || usablePoints(injections[0]).a) ? injections[0] : undefined;

  const [images,setImages]=useState<Record<string,string>>({}), [imageErrors,setImageErrors]=useState<Record<string,string>>({});
  const [loadingImages,setLoadingImages]=useState<Record<string,boolean>>({});
  const openQuestion=async (id:string) => {
    const item=items.find(x=>x.itemId===id);
    if(!item?.imageAvailable || images[id] || loadingImages[id]) return;
    setLoadingImages(old=>({...old,[id]:true}));
    try { const result=await call<{dataURL:string}>('image',{reportId:report.reportId,itemId:id});setImages(old=>({...old,[id]:result.dataURL}));setImageErrors(old=>({...old,[id]:''})); }
    catch(e) {setImageErrors(old=>({...old,[id]:e instanceof Error?e.message:'读取本次图片中断，请重新展开题目重试；不会重新检测。'}));}
    finally {setLoadingImages(old=>({...old,[id]:false}));}
  };
  const originalVerdict={...view.verdict};
  const showThinkingResult = Boolean(originalVerdict.thinking);
  const savedTotal = originalVerdict.total;
  if (!finishedScore && savedTotal && v14) originalVerdict.total = {...savedTotal,score:null};
  if (!finishedScore && savedTotal && hasSavedPartialHubScore(originalVerdict.scoring_version, savedTotal.score, savedTotal.complete)) {
    originalVerdict.total = {
      ...savedTotal,
      score: null,
      parts: savedTotal.parts.filter(part => !isHubPartialScorePart(part.key)),
    };
  }
  if(view.native && originalVerdict.iq) originalVerdict.iq={...originalVerdict.iq,per_question:originalVerdict.iq.per_question.map(q=>({...q,image:images[q.id]}))};
  if(view.native && originalVerdict.vision?.question) originalVerdict.vision={...originalVerdict.vision,question:{...originalVerdict.vision.question,image:images.vision}};
  const extras=(id:string) => {const item=currentItems.find(x=>x.itemId===id);return <>
    {feedback(id)}
    {item && v15 && <><strong>{tr(v15ItemLabel(item,presentationStatus))}</strong><ItemExecution item={item} /></>}
    {item && report.retry?.itemIds.includes(id) && ['queued','running'].includes(item.status) && <p className="muted">{tr(retryRunning ? '正在补测，下面保留的是上次回答。' : '下面保留的是上次回答。')}</p>}
    {onRetry && item && canSubmitHubItem(item, v15) && <><button type="button" className="btn-secondary" disabled={retryDisabled} onClick={()=>onRetry([id])}>{tr('补测此项')}</button><p className="muted">{tr('只重新提问此失败项，成功回答保留；可能产生费用，结果更新到本报告，不修改主站。')}</p></>}
    {loadingImages[id] && <p className="muted">正在读取本次已保存图片，不重新检测。</p>}
    {imageErrors[id] && <p className="error-box" role="alert">{imageErrors[id]}</p>}
  </>};
  const knowledgeDetail=(id:string)=>{const item=currentItems.find(x=>x.itemId===id || x.itemId==='knowledge:'+id);return item ? <HubQuestionDetails bodyOnly modelGroup={view.verdict.knowledge?.boundary_review?.method === 'model_group'} item={item} call={call} reportId={report.reportId} {...questionState} onRetry={onRetry} retryDisabled={retryDisabled} readOnly={readOnly} previous={Boolean(report.retry?.itemIds.includes(item.itemId)&&['queued','running'].includes(item.status))}/> : complete ? undefined : <p className="muted">正在读取本题已保存的详细结果，请稍候；不会重新检测。</p>};
  const questions: Record<string, ReactNode> = {};
  const activeKnowledgeRetry = retryRunning &&
    Boolean(view.groups.knowledge?.some(item => report.retry?.itemIds.includes(item.itemId)));
  const knowledgeReview = view.verdict.knowledge?.boundary_review;
  const crossYear = knowledgeReview?.method === 'cross_year';
  const modelGroup = knowledgeReview?.method === 'model_group';
  const monthlyKnowledge = crossYear && items.some(item => item.itemId === 'knowledge:minnesota_2026_pretti');
  const knowledgeAskLimit = monthlyKnowledge ? 16 : complete ? 10 : undefined;
  const pendingKnowledge = knowledgeReview?.reason === 'retry_pending';
  if (pendingKnowledge && originalVerdict.knowledge) {
    let reason = '补测未完成或未能保存复核结论，请查看最新逐题结果和运行状态。';
    if (activeKnowledgeRetry) {
      reason = modelGroup ? '正在补测知识题，型号核对暂未确认。已保存的回答仍可查看。' : '正在补测知识题，日期边界暂未确认。已保存的回答仍可查看。';
    } else if (!complete && retryRunning) {
      reason = '正在读取本轮补测状态，已保存回答仍可查看。';
    }
    originalVerdict.knowledge = {
      ...originalVerdict.knowledge, rows: [], guessed: [], label: modelGroup ? '型号核对未确认' : crossYear ? '知识截止日期未确认' : '日期边界未确认', reason,
    };
    view.verdict.knowledge = originalVerdict.knowledge;
  } else if (crossYear && knowledgeReview.status === 'not_needed' && originalVerdict.knowledge &&
      (report.status === 'cancelled' || report.status === 'interrupted')) {
    originalVerdict.knowledge = {
      ...originalVerdict.knowledge, reason: boundaryReviewText('interrupted', knowledgeReview.method),
    };
    view.verdict.knowledge = originalVerdict.knowledge;
  }
  const knowledge = view.verdict.knowledge;
  const fp = originalVerdict.fingerprint;
  const overlap = fp && !fp.error && fp.basis === 'numeric' && Number.isInteger(fp.used_outputs) && fp.used_outputs > 0 &&
    fingerprintState(report.model,fp.family || '',fp.top_model || '') === 'unconfirmed';
  const sharedDate = !modelGroup && overlap && knowledge && !['not_selected','not_applicable'].includes(knowledge.status)
    ? 'GPT-6 Astra 和 GPT-6.1 Sol 的公开知识截止日期均为 2026-04-30，知识日期无法区分两款。' : '';
  const knowledgeComparison = complete && (report.status === 'done' || report.status === 'partial') && knowledge
    ? knowledgeDateComparison(report.model, knowledge, tr)
    : undefined;
 let customIQ:ReactNode;
  for (const [kind, rows] of Object.entries(view.groups)) {
    if (kind === ASTRA_VIDEO) continue;
    if (kind === 'cache' && view.cacheView) {
      const inlineItem = view.cacheView.inlineItem;
      questions.cache = <>
        {inlineItem && <HubProbeEvidence item={inlineItem} verifiedCache inlineCache />}
        <div className="question-list">{rows.map(item => {
          const samples = object(item.result?.evidence).samples;
          const previous = report.retry?.itemIds.includes(item.itemId) && ['queued', 'running'].includes(item.status) && Array.isArray(samples) && samples.length > 0;
          return <HubQuestionDetails key={item.itemId} item={item} reportId={report.reportId} {...questionState}
            call={call} onRetry={onRetry} onJudged={refreshReport} retryDisabled={retryDisabled} readOnly={readOnly} previous={previous} verifiedScoring cacheEvidenceInline={item === inlineItem} />;
        })}</div>
      </>;
      continue;
    }
    if(kind==='knowledge') {
      const chronological = [...rows].sort((a, b) =>
        String(a.definition.parameters?.date || '\uffff').localeCompare(String(b.definition.parameters?.date || '\uffff')));
      const skipped=chronological.filter(item=>['not_asked','not_applicable'].includes(itemJudgment(item).status??''));
      const represented=new Set((view.verdict.knowledge?.rows??[]).map(row=>row.id.replace(/^knowledge:/,'')));
      const unrepresented=chronological.filter(item=>!skipped.includes(item)&&!represented.has(item.itemId.replace(/^knowledge:/,'')));
      // While detection runs, untouched queued events are only candidates for the search; listing them all stretches the page.
      const waiting=retryRunning ? unrepresented.filter(item=>item.status==='queued'&&Object.keys(object(item.result)).length===0&&!report.retry?.itemIds.includes(item.itemId)) : [];
      const extra=unrepresented.filter(item=>!waiting.includes(item));
      const skippedExplanation = blocked
        ? '这些题目保持原来的未提问状态，本次没有发送检测请求；未提问不算答错。'
        : modelGroup
        ? '本轮只核对该型号的题组，其余题目没有提问，不算答错。'
        : knowledgeAskLimit === 16
        ? '完整默认题库先问两道 2026 年事件，再按月补问并核实答对的题，每次最多 16 道。展开可查看本轮未选到的题目，未选到的题不算答错。自选题按所选范围检测。'
        : !crossYear
          ? '完整默认题库沿用原程序的串行二分，每次最多提问10道；列表会写明本轮未选到的题目，未选到的题不算答错。自定义或部分选择时按设置执行。'
          : knowledgeAskLimit === 10
            ? '完整默认题库先问两道 2026 年事件，再根据回答选题，每次最多 10 道。展开可查看本轮未选到的题目，未选到的题不算答错。自选题按所选范围检测。'
            : '';
      questions.knowledge = <>
        <p className="muted">{blocked ? '展开下方题目可查看原保存状态与名单依据，本次未发送检测请求。' : '点击上方事件行可查看本题已保存回答，默认收起，不重新检测或修改主站。'}</p>
        {pendingKnowledge && complete && !activeKnowledgeRetry && extra.some(item => ['queued', 'running'].includes(item.status)) &&
          <p className="muted">下面保留的是停止前保存的结果，未完成题目可按状态补测。</p>}
        {extra.map(item => <HubQuestionDetails key={item.itemId} item={item} modelGroup={modelGroup} call={call} reportId={report.reportId}
          {...questionState} onRetry={onRetry} retryDisabled={retryDisabled}
          previous={activeKnowledgeRetry && Boolean(report.retry?.itemIds.includes(item.itemId) && ['queued', 'running'].includes(item.status))} />)}
        {waiting.length > 0 && <p className="muted">{modelGroup ? `另有 ${waiting.length} 道事件题等待处理，本轮只提问该型号的固定题组。` : `另有 ${waiting.length} 道候选事件题，检测会按回答决定是否提问，答完后显示在这里。`}</p>}
        {skipped.length > 0 && <details className="fold">
          <summary>本轮未提问的题目与原因（{skipped.length}）</summary>
          {skippedExplanation && <p className="muted">{skippedExplanation}</p>}
          <div className="question-list">
            {skipped.map(item => <HubQuestionDetails key={item.itemId} item={item} modelGroup={modelGroup} call={call}
              reportId={report.reportId} {...questionState} />)}
          </div>
        </details>}
      </>;
      continue;
    }

    if(view.native && !['iq','vision','knowledge'].includes(kind)) {
      const compatible=rows.filter(item=>!hasOriginalItemDTO(item) && (
        !['not_asked','not_applicable'].includes(itemJudgment(item).status??'') ||
        item.definition.kind==='fingerprint_numeric' && object(item.result?.evidence).compatible===false
      ));
      const failed=rows.filter(item=>hasOriginalItemDTO(item)&&canSubmitHubItem(item, v15));
      const original = v15 && ['fingerprint','injection','tools','web','thinking'].includes(kind) ? rows.filter(hasOriginalItemDTO) : [];
      questions[kind]=compatible.length > 0 || original.length > 0 || (onRetry && failed.length > 0) ? <div className="question-list">
        {v15 && compatible.some(item=>item.definition.kind==='fingerprint_behavior') && <p className="muted">{tr('行为相似度只供参考，不参与数字排名和计分。')}</p>}
        {compatible.map(item=><HubQuestionDetails key={item.itemId} item={item} call={call} reportId={report.reportId} {...questionState} onRetry={onRetry} retryDisabled={retryDisabled} readOnly={readOnly} previous={Boolean(report.retry?.itemIds.includes(item.itemId)&&['queued','running'].includes(item.status))}/>)}
        {original.map(item => <div key={item.itemId}>
          <strong>{tr(v15ItemLabel(item, presentationStatus))}</strong>
          {item.result?.error && !['queued','running'].includes(item.status) && <p className="error-box">{translateError(item.result.error,tr)}</p>}
          <ItemExecution item={item} />
        </div>)}
        {onRetry && failed.map(item=><div key={"retry:"+item.itemId}>{feedback(item.itemId)}<button type="button" className="btn-secondary" disabled={retryDisabled} onClick={()=>onRetry([item.itemId])}>{tr('补测此项')}</button><p className="muted">{tr('只补测此失败项，成功结果保留；可能产生费用，结果更新到本报告，不修改主站。')}</p></div>)}
      </div> : null;
      continue;
    }

    const folds = rows.map((item, index) => <HubQuestionDetails key={report.reportId + ':' + item.itemId} item={item} reportId={report.reportId} {...questionState} call={call} number={kind === 'iq' ? index + 1 : undefined} onRetry={onRetry} retryDisabled={retryDisabled} onJudged={refreshReport} verifiedScoring={verified} readOnly={readOnly} previous={Boolean(report.retry?.itemIds.includes(item.itemId) && ['queued', 'running'].includes(item.status))} />);
    const originalQuestionItems = view.native && ['iq','vision'].includes(kind) && rows.every(item => typeof (item.result?.evidence as Record<string,unknown> | undefined)?.[kind==='vision'?'question':'id'] !== 'undefined');
    if(originalQuestionItems) continue;
    if(view.native && kind==='iq' && view.verdict.iq) {customIQ=<>{rows.filter(item=>!('id' in ((item.result?.evidence as Record<string,unknown>)||{}))).map(item=><HubQuestionDetails key={item.itemId} item={item} reportId={report.reportId} {...questionState} call={call} onRetry={onRetry} retryDisabled={retryDisabled} onJudged={refreshReport} verifiedScoring={verified} readOnly={readOnly} />)}</>;continue;}
    questions[kind] = kind === 'iq'  ? <><p className="muted">点击题目查看本次题面、回答和判定；默认收起，不会重新检测或修改主站。</p>{folds}</> : <div className="question-list">{folds}</div>;
  }
  if (knowledgeComparison || sharedDate) {
    questions.knowledge = <><p className="muted" data-testid="knowledge-date-comparison">{[sharedDate,knowledgeComparison].filter(Boolean).join(" ")}</p>{questions.knowledge}</>;
  }
  const sectionContent: Record<string, ReactNode> = Object.fromEntries(Object.entries(view.messages).map(([key, text]) => [key, <p key={key} className="muted">{text}</p>]));
  const ended = confirmed;
  if (view.cacheView && !blocked) {
    const part = view.cacheView.part;
    const totalVisible = typeof view.verdict.total?.score === 'number' && !view.totalLabel;
    let cacheUnconfirmed = '缓存尚未确认。可以展开本项查看缺少的回包字段或未完成的轮次，本次报告的总分也暂未确认。';
    if (totalVisible) {
      cacheUnconfirmed = ended
        ? '缓存尚未确认，总分暂不公布。请展开下面的缓存项查看原因：本段对话或独立六轮都已完整结束的，可以人工判为通过或不通过；请求失败或未完成的，可以补测。'
        : collecting
          ? '检测还在进行，缓存和总分尚未确认；检测结束后这里会显示缓存结果和可用的处理办法。'
          : '缓存和总分尚未确认，请查看本次检测状态。';
    }
    if (v14) cacheUnconfirmed = finishedScore
      ? '缓存验证失败，本项计0分；可查看缺失字段或未完成轮次，按需补测。'
      : '等待本轮缓存检测结果；已保存样本可查看。';
    sectionContent.cache = <>
      <div className="metric-line"><strong className={part?.known && part.points === 1 ? 'good' : undefined}>
        {!part ? '等待结果' : !part.known ? v14 ? finishedScore ? '验证失败' : '未完成验证' : '尚未确认' : part.points === 1 ? '通过' : '未通过'}
      </strong></div>
      {!part ? <p className="muted">本项尚未记录分类结果，请查看本次检测状态。</p> : !part.known &&
        <p className="muted">{cacheUnconfirmed}</p>}
    </>;
  }
  if ((view.native || blocked) && !view.verdict.iq && questions.iq) sectionContent.iq = questions.iq;
  // Preserve the upstream omission of an unselected vision section.
  if (v15 ? !hasVision : complete && !view.groups.vision?.length) sectionContent.vision = null;
  else if (v15 && !ready) sectionContent.vision = <p className="muted">{tr('正在读取本轮结果，暂不显示上次成绩。')}</p>;
  const videoPending = video && ['queued','running'].includes(video.status);
  const videoBody = hasVideo && <div className="hub-video-result">
    <details className="question" data-item-id={ASTRA_VIDEO}>
      <summary><span>{tr('视频专项')}</span>
        {video && <b>{tr(v15ItemLabel(video,presentationStatus))}</b>}
        {video && !blocked && !videoPending && <VideoResults item={video} />}</summary>
      {video && !videoPending && <HubQuestionDetails item={video} call={call} reportId={report.reportId} {...questionState}
        bodyOnly videoSummary onRetry={onRetry} retryDisabled={retryDisabled} readOnly={readOnly} />}
      {(!video || videoPending) && onRetry && (!savedVideo || canSubmitHubItem(savedVideo,true)) &&
        <button type="button" className="btn-secondary" disabled={retryDisabled || !video} onClick={()=>onRetry([ASTRA_VIDEO])}>{tr('补测此项')}</button>}
    </details>
    {(!video || videoPending) && feedback(ASTRA_VIDEO)}
    {(!video || videoPending && !confirmed) && <p className="muted">{tr('正在读取本轮结果，暂不显示上次成绩。')}</p>}
    {videoPending && report.retry?.itemIds.includes(ASTRA_VIDEO) && <p className="muted">{tr('上次结果仅供参考。')}</p>}
    {!blocked && <p className="muted">{tr('视频专项单独计分，不影响总分。展开可查看视频读取和音视频联合推理结果。')}</p>}
  </div>;
  const startedAt = typeof report.startedAtMs === 'number' ? report.startedAtMs : report.status === 'queued' ? 0 : report.createdAtMs;
  const timing = startedAt && (!ended || report.updatedAtMs) ? { started_at: new Date(startedAt).toISOString(), ...(ended ? { finished_at: new Date(report.updatedAtMs!).toISOString() } : {}), total_ms: ended ? Math.max(0, report.updatedAtMs! - startedAt) : 0, last_run_ms: 0, runs: 1 } : undefined;
  if(singleAsk){const item=items[0],raw=object(object(item?.result?.evidence).single_ask);return <>
    {!currentReport && <p className="hub-note">{tr('这是升级前的记录，保留原问题与回答；如需再次请求，请新建单问单答。')}</p>}
    <ProbeTimeline probes={view.probes} status={presentationStatus} executionPhase={displayPhase} pendingLabel={pendingLabel} timing={view.verdict.timing||timing} progress={progress}/>
    <HubUsage usage={object(object(report.summary).usage)}/>
    <section className="result-card"><h3>单问单答</h3><p className="muted">{tr('这是当前账号的一次独立问答，不计推理或总分。展开可查看原问题、完整回答和用量。符合条件的记录可在原报告补测。')}</p>
    {item && <details className="question" data-item-id={item.itemId}><summary><span>本次问题与回答</span><b>{item.status === 'error' ? '请求失败' : pendingLabel && ['queued', 'running'].includes(item.status) ? pendingLabel : ended ? item.status === 'queued' ? '本次未执行' : item.status === 'running' ? '未完成' : '已结束' : '等待回答'}</b></summary><pre>{item.prompt}</pre>{item.result?.error && <p className="error-box" role="alert">{item.result.error}</p>}<SingleAnswer model={report.model} answer={Object.keys(raw).length?raw as Metrics:null} />{extras(item.itemId)}</details>}
    </section></>;
  }
  return <>
    {view.native && items.some(item=>item.status==='done'&&!isBlockedHubItem(item)&&item.definition.judge.type!=='model_identity'&&!hasOriginalItemDTO(item)&&!['not_asked','not_applicable'].includes(itemJudgment(item).status??'')) && <p className="muted">本报告含自定义或旧格式结果，已保存回答可逐项展开；旧版未保存的原诊断不能补回，成功结果不会重新提问。</p>}
    {!blocked && !currentReport && !view.native && ended && <p className="muted">这是旧版接入保存的报告；已有回答保留，但当时未保存的原版诊断不能补回。如需新版检测，请新建一份。</p>}
    {!currentReport && <p className="hub-note">{tr('这是升级前的报告，保留原题和原分数；如需新版检测，请新建一份。')}</p>}
    {blocked && <p className="error-box">名单判零、未发检测请求。此地址命中上游项目列出的作假名单；来源与原因可在逐题明细查看。</p>}
    <ProbeTimeline key={retryRound(report)} v14={v14} v15={v15} probes={probes} status={presentationStatus} executionPhase={displayPhase} pendingLabel={pendingLabel}
      timing={v15 ? undefined : view.native ? view.verdict.timing || timing : timing} progress={progress} collapsible retryActive={retryActive}>
      {v15 && <ReportProgress report={report} items={items} ready={ready} paused={paused}/>}
    </ProbeTimeline>
    <HubUsage v14={v14} usage={object(object(report.summary).usage ?? object(object(report.summary).verdict).usage)} />
    {verified && <ScoreHero verdict={originalVerdict} fp={fingerprintState(report.model,originalVerdict.fingerprint?.family??'',originalVerdict.fingerprint?.top_model??'')} claude={report.model.toLowerCase().includes('claude')} loading={collecting} finished={finishedScore}
      videoScore={finishedScore && video && !videoPending && !blocked ? videoScoreText(report.summary, tr) : ''} />}
    {v14 && (finishedScore || v15 && confirmed && !readHold && !statusUnconfirmed) && !blocked && <section className="hub-note" aria-label={lossTitle}>
      {(!itemsReady || v15 && !ready && !confirming) ? <p>{tr(itemReadFailed ? '逐项结果读取失败，请继续读取回答。' : '正在读取已保存的逐项结果')}</p> : (() => {
        const losses = v15 ? v15Losses(items, presentationStatus) : hubV14Losses(items);
        return losses.length === 0 ? <p>{tr(v15 ? '没有未通过或需要核实的项目。' : '已读取的项目没有未通过或验证失败记录。')}</p> : <>
          <strong>{lossTitle}</strong>
          {!losses.every(({item}) => item.definition.kind === ASTRA_VIDEO) && <p>{tr('可以按需补测或人工判定；不影响已生成的本次报告。补测可能产生费用、不修改主站。')}</p>}
          {losses.map(({item,label,reason})=> v15 && confirming && retryMessage?.ids.includes(item.itemId)
            ? <div key={item.itemId}>{tr(item.definition.title)}{feedback(item.itemId)}</div>
            : <details key={item.itemId} className="question" onToggle={event=>{if(event.currentTarget.open)setOpenLoss(item.itemId);}}>
            <summary><span>{tr(item.definition.title)}：{tr(label)}{reason && ' — ' + (v15 ? translateError(reason, tr) : tr(reason))}{/HTTP\s*429|限流|请求限制/.test(reason) && report.settings?.concurrency!=null ? ' · '+tr('本次并发：{n}',{n:report.settings.concurrency}) : ''}</span><b>{typeof item.attempts==='number' ? tr(v15 ? '累计 {n} 次请求' : '{n} 次请求',{n:item.attempts}) : ''}</b></summary>
            {openLoss===item.itemId && <HubQuestionDetails item={item} call={call} reportId={report.reportId} {...questionState} bodyOnly verifiedScoring={verified} readOnly={readOnly} onJudged={refreshReport} onRetry={onRetry} retryDisabled={retryDisabled} />}
          </details>)}</>;
      })()}
    </section>}
    {verified && originalVerdict.conversation && <ConversationPanel data={originalVerdict.conversation}/>}
    {verified && <HubSpecialCards verdict={originalVerdict} model={report.model} loading={collecting} finished={finishedScore}/>}
    {(verified || blocked) && ['claude_deep','cache_force','deepseek_official','kimi_kvv','gpt_official','token_inflation'].flatMap(kind=>(view.groups[kind]??[]).map(item=><HubQuestionDetails key={item.itemId} item={item} call={call} reportId={report.reportId} {...questionState} onRetry={onRetry} retryDisabled={retryDisabled} verifiedScoring readOnly={readOnly}/>))}
    {!blocked && <HubCrossCheckCard cross={crossView} items={items} onRetry={retryCross} onRefresh={() => void refreshCross()} refreshing={manualRefresh} />}
    <ResultCards video={videoBody} hideTotal={verified} verdict={view.native ? originalVerdict : view.verdict} model={report.model} loading={collecting} showCache={view.cacheView?.visible ?? Boolean(view.groups.cache)} showThinking={showThinkingResult} savedScore={!currentReport || !view.native} preserveTotalScore={!currentReport || preserveTotalScore} totalLabel={view.totalLabel === '补测中' && !retryRunning ? v14 ? '本轮不公布最终分' : '总分尚未确认' : view.totalLabel} questions={questions} sectionContent={sectionContent} questionExtra={view.native ? extras : undefined} onQuestionOpen={view.native ? id=>void openQuestion(id) : undefined} collapseVision={view.native} questionTail={customIQ} knowledgeExtra={knowledgeDetail} knowledgeAskLimit={knowledgeAskLimit}
      injectionNote={injection ? object(injection.result?.evidence).threshold_probe ? tr(GPT_INJECTION_NOTE) : ['cache_threshold','visible_injection'].includes(object(injection.result?.evidence).mode) ? (v14 ? '本项按Claude首写门槛或可见计费用量扫描；缺字段和异常样本为验证失败，不套用旧的两个样本说明。' : '本项按Claude首写门槛或可见计费用量扫描；缺字段和异常样本保持未确认，不套用旧的两个样本说明。') : INJECTION_NOTE : undefined} injectionDetail={injection ? <HubInjectionDetail item={injection} cross={crossView} model={report.model} call={call} /> : undefined} />
    {!showThinkingResult && (ended || blocked) && questions.thinking && <section className="result-card">
      <h3>{tr("思维题明细")}</h3>{questions.thinking}
    </section>}
  </>;
}
