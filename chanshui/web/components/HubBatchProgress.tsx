"use client";

import { useState } from "react";
import Link from "next/link";
import { useHub } from "@/lib/hub-bridge";
import { reportPath } from "@/lib/report-view";
import ErrorFold from "@/components/ErrorFold";

const status = {
  waiting: "等待中",
  running: "检测中",
  ended: "已结束",
  not_submitted: "未提交",
};

export default function HubBatchProgress() {
  const { snapshot, call } = useHub();
  const [error, setError] = useState("");
  const batch = snapshot?.batch;
  if (!batch) return null;
  const stop = async () => {
    setError("");
    try { await call("stop-batch", { batchId: batch.id }); }
    catch (e) { setError((e as Error).message); }
  };
  return (
    <section className="hub-batch-progress" aria-label="批量检测进度">
      <div className="hub-account-controls">
        <strong>{batch.model} · {batch.items.length} 个账号</strong>
        <button
          type="button"
          className="btn-secondary"
          disabled={batch.stopped || batch.done || snapshot?.actionBusy}
          onClick={() => void stop()}
        >停止批量</button>
      </div>
      <p className="muted">不再提交尚未开始的账号，已开始的检测继续。</p>
      <div className="hub-account-list">
        {batch.items.map((item, index) => (
          <div className="hub-account-row" key={item.targetId}>
            <span>{index + 1}/{batch.items.length} · {item.accountName}</span>
            <div className="hub-account-state">
              <span>{status[item.state]}{item.message ? `（${item.message}）` : ""}</span>
              {item.reportId && <Link href={reportPath(item.reportId)}>查看报告</Link>}
            </div>
          </div>
        ))}
      </div>
      {(error || snapshot?.batchError) && <ErrorFold text={error || snapshot?.batchError || ""} compact />}
    </section>
  );
}
