"use client";

import { useState } from "react";
import Select from "@/components/Select";
import { useHub } from "@/lib/hub-bridge";
import type { HubAccounts } from "@/lib/use-hub-accounts";

export default function HubAccountPicker({
  accounts,
  model,
  disabled,
}: {
  accounts: HubAccounts;
  model: string;
  disabled: boolean;
}) {
  const { call } = useHub();
  const [query, setQuery] = useState("");
  const [refreshError, setRefreshError] = useState("");
  const { snapshot, groupId, targetId, mode, chosen } = accounts;
  const disabledInput = disabled || !snapshot;
  const filtered = accounts.accountOptions.filter((account) =>
    account.accountName.toLowerCase().includes(query.trim().toLowerCase()),
  );
  const refreshCatalog = async () => {
    setRefreshError("");
    try { await call("refresh-catalog"); }
    catch (error) { setRefreshError((error as Error).message); }
  };
  return (
    <div className="hub-account-picker">
      <p className="muted">使用所选账号在本服务器上检测，不修改主站。</p>
      {!snapshot && <p role="status" className="muted">请从调度站的模型检测入口打开后选择账号。</p>}
      <div className="hub-account-controls">
        <div className="hub-mode" role="group" aria-label="检测方式">
          <button type="button" className="btn-secondary" aria-pressed={mode === "single"} disabled={disabledInput} onClick={() => accounts.setMode("single")}>单账号检测</button>
          <button type="button" className="btn-secondary" aria-pressed={mode === "batch"} disabled={disabledInput} onClick={() => accounts.setMode("batch")}>批量检测</button>
        </div>
        <button type="button" className="btn-secondary" disabled={disabledInput || snapshot?.catalogLoading} onClick={() => void refreshCatalog()}>
          更新分组和账号
        </button>
      </div>
      <p className="muted">更新只读取当前名单，不刷新分组健康或开始检测。</p>
      {snapshot?.catalogLoading && <p role="status" className="muted">正在读取分组和账号。</p>}
      {(snapshot?.catalogError || refreshError) && <p role="alert" className="hub-account-error">{snapshot?.catalogError || refreshError}</p>}
      {snapshot?.catalogWarning && <p role="status" className="muted">{snapshot.catalogWarning}</p>}
      {accounts.selectionError && <p role="alert" className="hub-account-error">{accounts.selectionError}</p>}
      <div className="connection-grid">
        <div className="field">
          <label htmlFor="hub-group">分组</label>
          <Select id="hub-group" value={groupId} disabled={disabledInput} onChange={(event) => { accounts.selectGroup(event.target.value); setQuery(""); }}>
            <option value="">请选择分组</option>
            {accounts.groupOptions.map((group) => <option key={group.id} value={group.id}>{group.name}</option>)}
          </Select>
        </div>
        {mode === "single" && (
          <div className="field">
            <label htmlFor="hub-account">账号</label>
            <Select id="hub-account" value={targetId} disabled={disabledInput || !groupId} onChange={(event) => accounts.selectTarget(event.target.value)}>
              <option value="">请选择账号</option>
              {accounts.singleOptions.map((account) => <option value={account.targetId} key={account.targetId}>{account.accountName}</option>)}
            </Select>
          </div>
        )}
      </div>
      {mode === "batch" && groupId && (
        <div className="hub-batch-accounts">
          <p className="muted">勾选要测试的账号，只有所选账号会检测同一个模型。</p>
          <div className="hub-account-controls">
            <input aria-label="筛选账号" placeholder="按账号名称筛选" value={query} onChange={(event) => setQuery(event.target.value)} onKeyDown={(event) => { if (event.key === "Enter" && !event.ctrlKey && !event.metaKey) event.preventDefault(); }} disabled={disabledInput} />
            <button type="button" className="btn-secondary" disabled={disabledInput || !accounts.accountOptions.length} onClick={() => accounts.setChosen(accounts.accountOptions.map((account) => account.targetId))}>全选当前分组</button>
            <button type="button" className="btn-secondary" disabled={disabledInput || !chosen.length} onClick={() => accounts.setChosen([])}>取消全选</button>
          </div>
          <p role="status">已选择 {chosen.length} 个账号</p>
          <div className="hub-account-list">
            {filtered.map((account) => {
              const checked = chosen.includes(account.targetId);
              const read = accounts.reads[account.targetId];
              return (
                <div key={account.targetId} className="hub-account-row">
                  <label><input type="checkbox" checked={checked} disabled={disabledInput} onChange={(event) => accounts.toggleAccount(account.targetId, event.target.checked)} /> {account.accountName}</label>
                  {checked && (
                    <div className="hub-account-state">
                      {!read || read.status === "loading" ? <span>正在读取模型</span>
                        : read.status === "failed" ? <>
                          <span className="hub-account-error">读取失败：{read.error}。请重试或取消勾选。</span>
                          <button type="button" className="btn-secondary" disabled={disabledInput} onClick={() => accounts.readAccount(account.targetId, true)}>重新获取</button>
                        </>
                        : !model.trim() ? <span>已获取 {read.models.length} 个模型</span>
                        : read.models.includes(model.trim()) ? <span>包含所选模型</span>
                        : <span className="hub-account-error">未列出所选模型，请改选或取消勾选。</span>}
                    </div>
                  )}
                </div>
              );
            })}
            {!filtered.length && <p className="muted">没有符合条件的账号。</p>}
          </div>
        </div>
      )}
    </div>
  );
}
