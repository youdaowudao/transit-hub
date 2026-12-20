"use client";

import { createContext, useCallback, useContext, useEffect, useRef, useState, type ReactNode } from "react";

export interface HubTarget {
  targetId?: string;
  groupId?: string;
  accountName?: string;
  groupName?: string;
  reportId?: string;
}
export interface HubAccount {
  targetId: string;
  accountId?: string;
  accountName: string;
  protocol?: string;
}
export interface HubGroup {
  id: string;
  name: string;
  accounts: HubAccount[];
}
export interface HubCatalog {
  workspaceId: string;
  groups: HubGroup[];
}
export interface HubContext {
  canRun: boolean;
  reason?: string;
  protocol?: string;
  expectedContext: {
    workspaceId: string;
    targetId: string;
    groupId: string;
    baseURL: string;
    protocol: string;
  };
}
export interface HubBatch {
  id: string;
  groupId: string;
  model: string;
  stopped: boolean;
  done: boolean;
  items: {
    targetId: string;
    accountName: string;
    state: "waiting" | "running" | "ended" | "not_submitted";
    reportId?: string;
    message?: string;
  }[];
}
export interface HubSnapshot {
  windowId: number;
  workspaceId: string;
  target: HubTarget;
  catalog: HubCatalog | null;
  catalogRevision: number;
  catalogLoading: boolean;
  catalogError: string;
  catalogWarning: string;
  batch?: HubBatch;
  batchError: string;
  actionBusy: boolean;
}
export interface HubAccepted {
  reportId: string;
  saved: boolean;
  message?: string;
}
type Operation = "refresh-catalog" | "context" | "models" | "detect" | "ask" | "retry" | "start-batch" | "stop-batch";
type Pending = {
  resolve: (value: unknown) => void;
  reject: (reason: Error) => void;
  cleanup: () => void;
};
type HubCall = <T>(op: Operation, params?: Record<string, unknown>, signal?: AbortSignal) => Promise<T>;
type ReportNotice = { reportId: string; message: string };
const unavailable = "请从调度站的模型检测入口打开后选择账号；此时没有提交检测。";
const hubContext = createContext<{
  snapshot: HubSnapshot | null;
  call: HubCall;
  reportNotice?: ReportNotice;
  recordAccepted: (result: HubAccepted) => void;
}>({
  snapshot: null,
  call: async () => { throw new Error(unavailable); },
  recordAccepted: () => {},
});

export function HubBridgeProvider({ children }: { children: ReactNode }) {
  const [snapshot, setSnapshot] = useState<HubSnapshot | null>(null);
  const [reportNotice, setReportNotice] = useState<ReportNotice>();
  const active = useRef<HubSnapshot | null>(null);
  const sequence = useRef(0);
  const pending = useRef(new Map<string, Pending>());

  const discard = useCallback(() => {
    for (const item of pending.current.values()) {
      item.cleanup();
      item.reject(new Error("检测页面已重新打开或切换工作区，请核查原操作结果后再继续。"));
    }
    pending.current.clear();
  }, []);

  useEffect(() => {
    if (window.parent === window) return;
    const receive = (event: MessageEvent) => {
      if (event.origin !== window.location.origin || event.source !== window.parent) return;
      const data = event.data;
      if (data?.kind === "chanshui.snapshot" && Number.isSafeInteger(data.snapshot?.windowId)) {
        const next: HubSnapshot = data.snapshot;
        if (active.current && next.windowId < active.current.windowId) return;
        if (active.current?.windowId !== next.windowId) {
          discard();
          setReportNotice(undefined);
        }
        active.current = next;
        setSnapshot(next);
      } else if (data?.kind === "chanshui.response" && data.windowId === active.current?.windowId) {
        const item = pending.current.get(data.id);
        if (!item) return;
        pending.current.delete(data.id);
        item.cleanup();
        if (data.ok) item.resolve(data.value);
        else item.reject(new Error(typeof data.message === "string" ? data.message : "操作未返回具体原因，请检查调度站后端日志。"));
      }
    };
    window.addEventListener("message", receive);
    window.parent.postMessage({ kind: "chanshui.ready" }, window.location.origin);
    return () => {
      window.removeEventListener("message", receive);
      active.current = null;
      discard();
    };
  }, [discard]);

  const call: HubCall = useCallback(<T,>(op: Operation, params: Record<string, unknown> = {}, signal?: AbortSignal) => new Promise<T>((resolve, reject) => {
    const current = active.current;
    if (!current || signal?.aborted) {
      reject(new Error(signal?.aborted ? "本次读取已取消。" : unavailable));
      return;
    }
    const id = `${Date.now()}-${Math.random().toString(36).slice(2)}-${++sequence.current}`;
    const abort = () => {
      if (!pending.current.delete(id)) return;
      signal?.removeEventListener("abort", abort);
      window.parent.postMessage({ kind: "chanshui.cancel", windowId: current.windowId, id }, window.location.origin);
      reject(new Error("本次读取已取消。"));
    };
    pending.current.set(id, {
      resolve: (value) => resolve(value as T),
      reject,
      cleanup: () => signal?.removeEventListener("abort", abort),
    });
    signal?.addEventListener("abort", abort, { once: true });
    window.parent.postMessage({ kind: "chanshui.request", windowId: current.windowId, id, op, params }, window.location.origin);
  }), []);

  const recordAccepted = useCallback((result: HubAccepted) => {
    if (!result.saved) {
      setReportNotice({
        reportId: result.reportId,
        message: result.message || `检测已提交（报告编号 ${result.reportId}），但未能记录原账号，不能重试，请不要重复提交。`,
      });
    } else {
      setReportNotice(undefined);
    }
  }, []);

  return <hubContext.Provider value={{ snapshot, call, reportNotice, recordAccepted }}>{children}</hubContext.Provider>;
}

export const useHub = () => useContext(hubContext);
