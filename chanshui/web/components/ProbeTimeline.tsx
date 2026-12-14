"use client";
import { ReactNode, useId, useState } from "react";
import { Probe } from "@/lib/api";
import Icon from "@/components/Icon";
import ErrorFold from "@/components/ErrorFold";
import ElapsedTime, { DetectionTiming } from "@/components/ElapsedTime";
import { useI18n } from "@/lib/i18n";
import { ASTRA_VIDEO } from "@/lib/report-view";
export default function ProbeTimeline({
  probes,
  status,
  children,
  timing,
  progress,
  executionPhase,
  pendingLabel,
  collapsible = false,
  retryActive = false,
  v14 = false,
  v15 = false,
}: {
  probes: Probe[];
  status: string;
  executionPhase?: string;
  pendingLabel?: string;
  collapsible?: boolean;
  retryActive?: boolean;
  v14?: boolean;
  v15?: boolean;
  children?: ReactNode;
  timing?: DetectionTiming;
  progress?: { total: number | null; finished: number; statusTexts: Record<string, string>; unfinished: number; hasRequestFailure?: boolean; unconfirmedSelfReport?: boolean };
}) {
  const { t: tr } = useI18n();
  const probeListId = useId();
  const [userOpen, setUserOpen] = useState<boolean | null>(null);
  const questionProbes = probes.filter((p) => /^Q\d+$/.test(p.id));
  const finished = progress?.finished ?? probes.filter(
    (p) => !["queued", "running"].includes(p.status),
  ).length;
  const ringR=19,ringC=2*Math.PI*ringR;
  const active = executionPhase ? ["queued", "preparing", "running", "stopping"].includes(executionPhase) : ["queued", "running"].includes(status);
  const total = progress ? progress.total : probes.length;
  // An already-confirmed report need not expand just while its saved items
  // are being read. Any known failed/unfinished item still opens the list.
  const normalFinished = status === "done" && (!executionPhase || executionPhase === "ended") &&
    !retryActive && (total === null || finished >= total) &&
    !progress?.unfinished && !progress?.hasRequestFailure && !progress?.unconfirmedSelfReport &&
    !probes.some(p => {
      const label = progress?.statusTexts[p.id];
      return p.status === "error" || Boolean(p.error) ||
        (!["本次未提问", "不适用", "未发送请求"].includes(label ?? "") &&
          (["queued", "running", "cancelled"].includes(p.status) ||
            ["本次未执行", "未完成", "尚未确认"].includes(label ?? "")));
    });
  const expanded = !collapsible || (userOpen ?? !normalFinished);
  const ratio = total ? Math.min(1, finished / total) : 0;
  const videoUnknown = ["未确认", "接口不支持"].includes(progress?.statusTexts[ASTRA_VIDEO] ?? "");
  const partialTitle = videoUnknown || v15 ? tr("检测已结束，部分项目未确认")
    : v14 ? tr("已结束，部分项目验证失败") : progress?.hasRequestFailure || probes.some(probe => probe.status === "error")
    ? tr("报告已生成，部分请求失败")
    : progress?.unconfirmedSelfReport
      ? tr("检测已结束，模型自报题尚未判分")
      : tr("检测已结束，部分项目未确认");
  const phaseTitle: Record<string, string> = { preparing: '准备检测', stopping: '正在确认程序结束', saving_end: '正在保存结束状态', saving_cancel: '正在保存取消状态', paused: '异常暂停', unknown: '检测状态待确认' };
  const title = (executionPhase && phaseTitle[executionPhase]) || (
    status === "queued"
      ? tr("任务已排队")
      : status === "running"
        ? tr(v15 ? "检测中" : "正在收集证据")
        : status === "cancelled"
          ? tr("检测已停止")
          : status === "partial"
            ? partialTitle
            : status === "interrupted"
              ? tr("检测已中断")
              : tr("检测报告已生成"));
  return (
    <section
      className={
        "timeline " + (active ? "timeline-active" : "timeline-settled")
      }
      data-status={status}
      aria-label={tr("检测进度")}
    >
      <div className="section-heading">
        <div>
          <span className={"timeline-symbol is-round " + (active ? "is-working" : "")}>
            <svg className="timeline-ring" viewBox="0 0 44 44" aria-hidden="true">
              <circle
                className="timeline-ring-track"
                cx="22"
                cy="22"
                r={ringR}
                fill="none"
                strokeWidth="2.5"
              />
              <circle
                className="timeline-ring-fill"
                cx="22"
                cy="22"
                r={ringR}
                fill="none"
                strokeWidth="2.5"
                strokeLinecap="round"
                strokeDasharray={ringC}
                strokeDashoffset={ringC * (1 - ratio)}
                transform="rotate(-90 22 22)"
              />
            </svg>
            <Icon
              name={active ? "spinner" : status === "done" && (!executionPhase || executionPhase === "ended") ? "check" : "chart"}
            />
          </span>
          <div>
            <h2>{title}</h2>
            <p className="timeline-caption">
              {progress && v15 && total !== null && tr("已处理 {done}/{total} 项，包含无需提问的项目。", {done:finished,total})}
              {progress && !v15 && <>{expanded ? "已处理数包括无需提问的项目；实际结果请看逐题状态。" : tr("已处理数含未提问项。")}{progress.unfinished > 0 && `另有${progress.unfinished}项未完成。`}</>}
              {timing ? <ElapsedTime timing={timing} active={active} description={progress ? '本报告从实际开始执行到保存的耗时；等待时间不计入，也不累加并发题目耗时。' : undefined} /> : active && !v15 ? progress ? status === 'queued' ? '等待执行，尚未开始计时。' : '正在读取本次任务的时间记录。' : tr("Job 已创建，可以分享。") : ""}
            </p>
          </div>
        </div>
        <div className="timeline-summary-actions">
          <span className="progress-count">
            {total === null ? <span>正在读取项目总数</span> : <><b>{finished}</b><span> / {total}{progress && !v15 ? "项已处理" : ""}</span></>}
          </span>
          {collapsible && <button type="button" className="btn-secondary timeline-toggle"
            aria-expanded={expanded} aria-controls={probeListId} onClick={() => setUserOpen(!expanded)}>
            {tr(expanded ? "收起逐项进度" : "展开逐项进度")}
          </button>}
        </div>
      </div>
      <div
        className="progress-track is-pill"
        role="progressbar"
        aria-label={tr("已完成探针")}
        aria-valuemin={0}
        aria-valuemax={total ?? undefined}
        aria-valuenow={total === null ? undefined : finished}
      >
        <div style={{ transform: "scaleX(" + ratio + ")" }} />
      </div>
      {v15 && children}
      <div className="probe-grid" id={probeListId} hidden={!expanded}>
        {probes.map((p, i) => {
          const savedLabel = progress?.statusTexts[p.id];
          const neutral = p.id === ASTRA_VIDEO && videoUnknown || p.status === 'done' && (p.id === 'gpt_official' && savedLabel === '不适用' ||
            ['证据不足','已完成未通过','本次未提问','未发送请求','不适用'].includes(savedLabel ?? '') || savedLabel === '需核实' || savedLabel === '未通过' || savedLabel === '仅供参考');
          const pending = pendingLabel && (['queued', 'running', 'cancelled'].includes(p.status) || savedLabel === '未完成' || savedLabel === '本次未执行') && !['本次未提问', '不适用', '未发送请求'].includes(savedLabel ?? '');
          return (
          <div key={p.id} className={"probe probe-" + (pending ? 'queued' : neutral ? 'neutral' : p.status)}>
            <span className="probe-index">
              {String(i + 1).padStart(2, "0")}
            </span>
            <span className="probe-name">
              {/^Q\d+$/.test(p.id)
                ? "Q" +
                  (questionProbes.findIndex((q) => q.id === p.id) + 1) +
                  " · "
                : ""}
              {tr(p.name)}
            </span>
            <small className="probe-state">
              <span className="probe-dot" />
              {pending ? pendingLabel : savedLabel ? tr(savedLabel) : (p.status === "queued"
                ? tr("等待中")
                : p.status === "running"
                  ? tr("检测中")
                  : p.status === "done"
                    ? (p.ms / 1000).toFixed(1) + "s"
                    : p.status === "cancelled"
                      ? tr("已停止")
                      : tr("请求失败"))}
            </small>
            {p.error && <ErrorFold text={p.error} compact />}
          </div>
          );
        })}
      </div>
      <span className="sr-only" role="status">
        {progress ? total === null ? "正在读取项目总数" : `${title}，已处理${finished}项，共${total}项` : tr("{title}，已完成 {done} 项，共 {total} 项", { title, done: finished, total: probes.length })}
      </span>
      {!v15 && children}
    </section>
  );
}
