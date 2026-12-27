"use client";
import { useState } from "react";
import { useHub } from "@/lib/hub-bridge";
import { useI18n } from "@/lib/i18n";
import ErrorFold from "@/components/ErrorFold";
import Icon from "@/components/Icon";

export default function RetryFailedBar({
  reportId,
  failedCount,
  auditPaths,
  onRetried,
  placement = "banner",
}: {
  reportId: string;
  failedCount: number;
  auditPaths: string[];
  onRetried: () => void;
  placement?: "banner" | "timeline";
}) {
  const { t: tr } = useI18n();
  const { snapshot, call, reportNotice } = useHub();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");

  if (failedCount <= 0 || !snapshot || reportNotice?.reportId === reportId) return null;

  async function submitRetry() {
    if (busy || snapshot?.actionBusy) return;
    setBusy(true);
    setError("");
    try {
      await call("retry", { reportId });
      window.dispatchEvent(new Event("history-updated"));
      onRetried();
    } catch (e) {
      setError((e as Error)?.message || "未收到重试结果，请检查当前报告与调度站后端日志。");
    } finally {
      setBusy(false);
    }
  }

  return (
    <div
      className={"retry-failed-bar is-" + placement}
      role="region"
      aria-label={tr("只重试这个任务的失败项")}
    >
      <div className="retry-failed-main">
        <div className="retry-failed-copy">
          <strong>{tr("仅重试 {n} 个失败项", { n: failedCount })}</strong>
          <span className="muted">
            {tr("复用已完成结果，仅补跑请求失败的探针，避免整单重复消耗 token")}
          </span>
          <span className="muted">使用该报告的原账号检测，不修改主站。</span>
          {auditPaths.length > 0 && (
            <span className="muted">
              {tr("专项检测还可能调用 {paths}。请确认账号支持这些接口，额外请求可能计费。", { paths: auditPaths.join(", ") })}
            </span>
          )}
        </div>
        <button
          type="button"
          className="btn-primary retry-failed-btn"
          disabled={busy || snapshot.actionBusy}
          aria-busy={busy}
          onClick={() => void submitRetry()}
        >
          <Icon
            name={busy ? "spinner" : "refresh"}
            width="14"
            height="14"
            className={busy ? "icon-spin" : ""}
          />
          <span>
            {busy
              ? tr("正在提交重试…")
              : tr("仅重试 {n} 个失败项", { n: failedCount })}
          </span>
        </button>
      </div>
      {error && <ErrorFold text={error} compact />}
    </div>
  );
}
