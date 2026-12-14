"use client";
import { useEffect, useMemo, useState } from "react";
import { currentRunStart } from '../lib/hub-batch-view';
import { object, v15ItemLabel } from '../lib/hub-report-view';
import { hubItemTitle, reportFinishConfirmed } from '../lib/hub-policy';
import type { HubReport, HubItem } from '../lib/hub-types';
import { useI18n } from "@/lib/i18n";

export interface DetectionTiming {
  started_at: string;
  finished_at?: string;
  total_ms: number;
  last_run_ms: number;
  runs: number;
}

export default function ElapsedTime({ timing, active, description }: { timing: DetectionTiming; active: boolean; description?: string }) {
  const { t: tr } = useI18n();
  const [now, setNow] = useState(() => Date.now());
  const ticking = active && !timing.finished_at;
  useEffect(() => {
    if (!ticking) return;
    setNow(Date.now());
    const timer = window.setInterval(() => setNow(Date.now()), 1000);
    return () => window.clearInterval(timer);
  }, [ticking, timing.started_at]);
  const extra = ticking ? Math.max(0, now - Date.parse(timing.started_at)) : 0;
  const seconds = Math.max(0, Math.floor((timing.total_ms + extra) / 1000));
  const value = seconds < 60 ? tr("{n} 秒", { n: seconds }) : tr("{m} 分 {s} 秒", { m: Math.floor(seconds / 60), s: seconds % 60 });
  return <span className="muted" title={description ?? tr("各轮检测实际耗时累计，包含自动重试；不累计各并发项，也不包含手动重试前的等待时间。")}>{tr("检测总耗时")} <b>{value}</b></span>;
}

const clockFormat = new Intl.DateTimeFormat('en-GB', {hour:'2-digit', minute:'2-digit', second:'2-digit', hour12:false, timeZone:'Asia/Singapore'});
const clock = (ms: number) => clockFormat.format(ms);
const validCount = (n: unknown): n is number => typeof n === 'number' && Number.isInteger(n) && n >= 0;

export function ItemExecution({item}: {item: HubItem}) {
  const { t: tr } = useI18n();
  const {runRequests, autoRetries} = item.result ?? {};
  const pending = ['queued','running'].includes(item.status);
  if (pending || !validCount(item.attempts)) return null;
  const split = validCount(runRequests) && validCount(autoRetries);
  const parts = [
    item.startedAtMs && tr('最近执行 {time}', {time:clock(item.startedAtMs)}),
    split && tr('本次请求 {n} 次，其中自动重试 {r} 次', {n:runRequests, r:autoRetries}),
    split ? tr('累计请求 {n} 次', {n:item.attempts}) : tr('累计 {n} 次请求', {n:item.attempts}),
  ];
  return <p className="muted">{parts.filter(Boolean).join(' · ')}
    {!split && item.attempts > 0 && <>。{tr('旧记录未分开保存本次请求和自动重试次数。错误中的次数仅指当时这一步。')}</>}
  </p>;
}

export function ReportProgress({report, items, ready, paused}: {
  report: HubReport; items: HubItem[]; ready: boolean; paused: boolean;
}) {
  const {t:tr} = useI18n();
  const {retry, serverNow} = report;
  const active = !paused && !report.processExited && !report.stopRequested &&
    (report.executionPhase ? report.executionPhase === 'running' : report.status === 'running');
  const offset = useMemo(() => serverNow ? serverNow - Date.now() : NaN, [serverNow]);
  const [, tick] = useState(0);
  const ticking = active && Boolean(serverNow);
  useEffect(() => {
    if (!ticking) return;
    const timer = window.setInterval(() => tick(n => n + 1), 1000);
    return () => window.clearInterval(timer);
  }, [ticking]);
  const now = Date.now() + offset;
  const accepted = retry ? retry.acceptedAtMs || NaN : report.createdAtMs;
  const timing = object(object(report.summary?.verdict).timing);
  const start = Date.parse(timing.started_at);
  const done = ready && reportFinishConfirmed(report);
  const notStarted = done && object(report.error).operationResult === 'not_started';
  const saved = done && !notStarted && currentRunStart(start, accepted, now) && Date.parse(timing.finished_at) >= start;
  const running = active && currentRunStart(report.startedAtMs ?? NaN, accepted, now);
  const elapsed = (ms: number) => ms < 60000 ? tr('{n} 秒', {n:Math.round(ms / 100) / 10})
    : tr('{m} 分 {s} 秒', {m:Math.floor(ms / 60000), s:Math.floor(ms / 1000) % 60});
  const times = [
    notStarted ? tr('本次未执行') : saved && validCount(timing.last_run_ms) ? tr('本轮耗时 {time}', {time:elapsed(timing.last_run_ms)})
      : running ? tr('本轮耗时 {time}', {time:elapsed(now - report.startedAtMs!)})
      : tr(['queued','preparing'].includes(report.executionPhase ?? report.status) ? '尚未开始' : '本轮待确认'),
    validCount(timing.total_ms) && (saved || start < accepted || notStarted) &&
      tr(saved ? '累计耗时 {time}' : '以前累计 {time}', {time:elapsed(timing.total_ms)}),
  ];
  const scope = ready ? items.filter(item => !retry || retry.itemIds.includes(item.itemId)) : [];
  const started = active ? scope.filter(item => currentRunStart(item.startedAtMs ?? NaN, accepted, now) &&
    !['本次未提问','不适用','未发送请求'].includes(v15ItemLabel(item, report.status))) : [];
  const inProgress = scope.filter(item => item.status === 'running').sort((a,b) => (a.orderIndex ?? 0) - (b.orderIndex ?? 0));
  const knowledge = inProgress.filter(item => item.definition.kind === 'knowledge');
  const last = Math.max(0, ...started.filter(item => ['done','error'].includes(item.status)
    && item.completedAtMs! >= item.startedAtMs! && item.completedAtMs! <= now).map(item => item.completedAtMs!));
  const wait = Math.ceil(((report.retryWaitUntilMs ?? 0) - now) / 1000);
  const attempts = report.summary?.attempts;
  const name = (item:HubItem) => tr(hubItemTitle(item.definition.kind, item.definition.title));
  const outcome = (item:HubItem) => {
    if (notStarted || item.status === 'queued' || item.result?.runRequests === 0 && item.status === 'error') return tr('本次未执行');
    const label = v15ItemLabel(item, report.status);
    return tr(label === '请求失败' ? '请求仍失败' : ['通过','完成'].includes(label) ? '本次补测完成' : label);
  };
  return <div className="hub-round-progress">
    <p>{times.filter(Boolean).join(' · ')}</p>
    {active && wait > 0 && typeof report.retryRateLimited === 'boolean' &&
      <p>{tr('有请求因{reason}暂停，约 {n} 秒后可再次发送。其他检查可继续，无需点击。这里只显示其中一项。', {reason:tr(report.retryRateLimited ? '限流' : '请求错误'), n:wait})}</p>}
    {active && inProgress.length > 0 && <p>{tr('正在检测')} {inProgress.map(item => {
      const group = item.definition.kind === 'knowledge';
      if (group && knowledge.length > 1) return item === knowledge[0] ? tr('知识事件 · {n} 题并行', {n:knowledge.length}) : '';
      const hasTime = started.includes(item);
      const nth = group && hasTime && started.filter(row => row.definition.kind === 'knowledge' && row.startedAtMs! <= item.startedAtMs!).length;
      return [group ? tr('知识事件') : item.definition.kind === 'fingerprint_numeric' ? tr('数字指纹') : name(item),
        nth && tr('本轮第 {n} 题', {n:nth}), hasTime && tr('已等 {n} 秒', {n:Math.floor((now-item.startedAtMs!)/1000)})].filter(Boolean).join(' · ');
    }).filter(Boolean).join(tr('、'))}</p>}
    {active && last > 0 && <p>{tr('最近一项完成于 {time}', {time:clock(last)})}</p>}
    {retry && !paused && <p>{tr('最近补测')} {retry.acceptedAtMs > 0 && clock(retry.acceptedAtMs)}
      {scope.length > 0 && ' · ' + scope.map(item => name(item) + (done ? ' · ' + outcome(item) : '')).join(tr('、'))}
      {done && validCount(attempts) && validCount(retry.attemptsBefore) && attempts >= retry.attemptsBefore &&
        ' · ' + tr('本轮请求 {n} 次', {n:attempts-retry.attemptsBefore})}
    </p>}
  </div>;
}
