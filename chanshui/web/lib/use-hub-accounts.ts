"use client";

import { useCallback, useEffect, useMemo, useRef, useState, type Dispatch, type SetStateAction } from "react";
import { useHub, type HubContext, type HubAccount, type HubGroup } from "@/lib/hub-bridge";

type ModelRead = {
  status: "loading" | "done" | "failed";
  context?: HubContext;
  models: string[];
  error?: string;
};
type PendingRead = ModelRead & { controller: AbortController };
const noAccounts: HubAccount[] = [];
const noGroups: HubGroup[] = [];

export function useHubAccounts(model: string, setModel: Dispatch<SetStateAction<string>>) {
  const { snapshot, call } = useHub();
  const [mode, setMode] = useState<"single" | "batch">("single");
  const [groupId, setGroupId] = useState("");
  const [targetId, setTargetId] = useState("");
  const [chosen, setChosen] = useState<string[]>([]);
  const [reads, setReads] = useState<Record<string, ModelRead>>({});
  const [selectionError, setSelectionError] = useState("");
  const cache = useRef(new Map<string, PendingRead>());
  const queue = useRef<Promise<void>>(Promise.resolve());
  const revision = useRef<number | undefined>(undefined);
  const launchRevision = useRef<number | undefined>(undefined);
  const selectedRef = useRef<string[]>([]);
  const windowId = snapshot?.windowId;
  const workspaceId = snapshot?.workspaceId;
  const catalogRevision = snapshot?.catalogRevision;
  const initialTarget = snapshot?.target;
  const group = snapshot?.catalog?.groups.find((item) => item.id === groupId);
  const groups = snapshot?.catalog?.groups ?? noGroups;
  const accountOptions = group?.accounts ?? noAccounts;
  const groupOptions = initialTarget?.groupId === groupId && groupId && !group
    ? [...groups, { id: groupId, name: initialTarget.groupName || groupId, accounts: [] }]
    : groups;
  const singleOptions = initialTarget?.targetId === targetId && targetId && initialTarget.groupId === groupId &&
    !accountOptions.some((account) => account.targetId === targetId)
    ? [...accountOptions, { targetId, accountName: initialTarget.accountName || targetId }]
    : accountOptions;
  const selected = useMemo(
    () => mode === "single" ? (targetId ? [targetId] : []) : chosen,
    [mode, targetId, chosen],
  );
  selectedRef.current = selected;

  const publish = useCallback(() => setReads(Object.fromEntries(cache.current)), []);
  const clearReads = useCallback(() => {
    for (const entry of cache.current.values()) entry.controller.abort();
    cache.current.clear();
    queue.current = Promise.resolve();
  }, []);

  useEffect(() => {
    return () => clearReads();
  }, [clearReads]);

  useEffect(() => {
    setMode("single");
    setGroupId(initialTarget?.groupId ?? "");
    setTargetId(initialTarget?.targetId ?? "");
    setChosen([]);
    setSelectionError("");
    revision.current = catalogRevision;
    launchRevision.current = catalogRevision;
  // The host only changes the launch target when it replaces the iframe.
  // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [windowId]);

  useEffect(() => {
    if (revision.current === catalogRevision) return;
    revision.current = catalogRevision;
    if (!snapshot?.catalog || !groupId) return;
    if (!group) {
      setGroupId("");
      setTargetId("");
      setChosen([]);
      setModel("");
      setSelectionError("更新后的名单没有这个分组，请重新选择分组和账号；本次没有开始检测。");
      return;
    }
    if (targetId && !accountOptions.some((account) => account.targetId === targetId)) {
      setTargetId("");
      if (mode === "single") {
        setModel("");
        setSelectionError("更新后的名单没有原选中的账号，请重新选择账号；本次没有开始检测。");
      }
    }
    const remaining = chosen.filter((id) => accountOptions.some((account) => account.targetId === id));
    if (remaining.length !== chosen.length) {
      setChosen(remaining);
      if (mode === "batch") {
        setSelectionError(`更新后的名单移除了 ${chosen.length - remaining.length} 个已勾选账号，已取消这些勾选。请核对剩余账号再开始；本次没有开始检测。`);
      }
    }
  }, [catalogRevision, snapshot?.catalog, groupId, group, accountOptions, targetId, mode, chosen, setModel]);

  useEffect(() => {
    clearReads();
    setReads({});
  }, [windowId, workspaceId, groupId, catalogRevision, clearReads]);

  const readAccount = useCallback((id: string, force = false) => {
    if (!groupId || !workspaceId) return;
    const prefilled = initialTarget?.targetId === id && initialTarget.groupId === groupId && launchRevision.current === catalogRevision;
    if (snapshot?.catalog && !prefilled && !accountOptions.some((account) => account.targetId === id)) return;
    const previous = cache.current.get(id);
    if (previous && !force) {
      if (previous.status === "done" && previous.models[0] && selectedRef.current.includes(id)) {
        setModel((old) => old || previous.models[0]);
      }
      return;
    }
    previous?.controller.abort();
    const controller = new AbortController();
    const entry: PendingRead = { status: "loading", models: [], controller };
    cache.current.set(id, entry);
    publish();

    queue.current = queue.current.then(async () => {
      const current = () => cache.current.get(id) === entry && !controller.signal.aborted;
      if (!current()) return;
      try {
        const context = await call<HubContext>("context", { targetId: id, groupId }, controller.signal);
        if (!current()) return;
        entry.context = context;
        if (!context.canRun) {
          throw new Error(context.reason || "无法确认此账号可检测，请检查分组健康中的账号配置。");
        }
        const result = await call<{ models: { id: string }[] }>(
          "models",
          { targetId: id, groupId, expectedContext: context.expectedContext },
          controller.signal,
        );
        if (!current()) return;
        entry.models = [...new Set((result.models ?? []).map((item) => item.id).filter((id) => typeof id === "string" && id.trim()))];
        entry.status = "done";
        if (selectedRef.current.includes(id) && entry.models.length) {
          setModel((old) => old || entry.models[0]);
        }
      } catch (error) {
        if (!current()) return;
        entry.status = "failed";
        entry.error = error instanceof Error ? error.message : "读取账号或模型失败，请检查调度站后端日志后重试。";
      }
      if (current()) publish();
    });
  }, [call, groupId, workspaceId, initialTarget, catalogRevision, snapshot?.catalog, accountOptions, publish, setModel]);

  useEffect(() => {
    for (const [id, entry] of cache.current) {
      if (entry.status === "loading" && !selectedRef.current.includes(id)) {
        entry.controller.abort();
        cache.current.delete(id);
      }
    }
    if (!snapshot?.catalogLoading) {
      for (const id of selectedRef.current) readAccount(id);
    }
    publish();
  }, [selected, catalogRevision, snapshot?.catalogLoading, readAccount, publish]);

  const selectGroup = (next: string) => {
    if (groupId === next) return;
    setSelectionError("");
    setGroupId(next);
    setTargetId("");
    setChosen([]);
    if (groupId) setModel("");
  };

  const selectTarget = (next: string) => {
    if (targetId === next) return;
    setSelectionError("");
    if (targetId) setModel("");
    setTargetId(next);
  };

  const toggleAccount = (id: string, checked: boolean) => {
    setSelectionError("");
    setChosen((old) => checked ? [...new Set([...old, id])] : old.filter((item) => item !== id));
  };

  const chooseAccounts = (ids: string[]) => { setSelectionError(""); setChosen(ids); };
  const chooseMode = (next: "single" | "batch") => { setSelectionError(""); setMode(next); };

  const selectedAccounts = mode === "batch" ? accountOptions.filter((account) => chosen.includes(account.targetId)) : [];
  const options = [...new Set(selected.flatMap((id) => reads[id]?.models ?? []))];
  const singleRead = reads[targetId];
  const loading = selected.some((id) => !reads[id] || reads[id].status === "loading");
  const batchReady = mode === "batch" && selectedAccounts.length > 0 &&
    selectedAccounts.length === chosen.length && Boolean(model.trim()) &&
    chosen.every((id) => reads[id]?.status === "done" && reads[id].models.includes(model.trim()));
  const singleReady = mode === "single" && Boolean(targetId && model.trim() && singleRead?.context?.canRun && !loading);
  const refresh = () => {
    for (const id of selectedRef.current) readAccount(id, true);
  };

  return {
    snapshot,
    mode, setMode: chooseMode,
    groupId, targetId, chosen,
    groupOptions, accountOptions, singleOptions, selectedAccounts,
    reads, singleRead, options, loading, batchReady, singleReady, selectionError,
    selectGroup, selectTarget, toggleAccount, setChosen: chooseAccounts, refresh, readAccount,
  };
}

export type HubAccounts = ReturnType<typeof useHubAccounts>;
