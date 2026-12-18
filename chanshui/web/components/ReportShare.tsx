"use client";
import { useEffect, useRef, useState } from "react";
import Icon from "@/components/Icon";
import { formatLocaleDate, useI18n } from "@/lib/i18n";

export interface ReportShareProps {
  id: string;
  expiresAt?: number;
  siteAlias?: string;
  onSiteAliasChange?: (next: string) => void;
  onExportJSON?: () => void;
}

export default function ReportShare({ id, expiresAt, siteAlias = "", onSiteAliasChange, onExportJSON }: ReportShareProps) {
  const { t: tr, locale } = useI18n();
  const [message, setMessage] = useState("");
  const [manual, setManual] = useState("");
  const [copiedID, setCopiedID] = useState(false);
  const [editingAlias, setEditingAlias] = useState(false);
  const [aliasDraft, setAliasDraft] = useState(siteAlias);
  const timerRef = useRef<ReturnType<typeof setTimeout> | null>(null);

  useEffect(() => {
    setAliasDraft(siteAlias);
  }, [siteAlias]);

  useEffect(() => () => {
    if (timerRef.current) clearTimeout(timerRef.current);
  }, []);

  function flashStatus(msg: string, copied = false) {
    setManual("");
    setMessage(msg);
    setCopiedID(copied);
    if (timerRef.current) clearTimeout(timerRef.current);
    timerRef.current = copied ? setTimeout(() => setCopiedID(false), 1800) : null;
  }

  async function copyID() {
    try {
      await navigator.clipboard.writeText(id);
      flashStatus(tr("检测 ID 已复制"), true);
    } catch {
      flashStatus(tr("剪贴板不可用，可在下方选中复制"));
      setManual(id);
    }
  }

  function saveAlias() {
    const clean = aliasDraft.trim().slice(0, 40);
    onSiteAliasChange?.(clean);
    setEditingAlias(false);
    flashStatus(clean ? tr("已保存站点备注") : tr("已清除站点备注"));
  }

  return (
    <div className="report-share">
      <div className="report-identity">
        <span>Job ID</span>
        <code>{id}</code>
        {expiresAt != null && expiresAt > 0 && (
          <small className="muted">
            {tr("有效至 {time}", {
              time: formatLocaleDate(expiresAt * 1000, locale, {
                month: "2-digit",
                day: "2-digit",
                hour: "2-digit",
                minute: "2-digit",
              }),
            })}
          </small>
        )}
        {onSiteAliasChange && !editingAlias ? (
          <button
            type="button"
            className={"site-alias-pill is-pill" + (siteAlias ? " is-set" : "")}
            onClick={() => setEditingAlias(true)}
            title={tr("仅保存在本机浏览器，同步显示在历史列表")}
          >
            <Icon name="spark" width="12" height="12" />
            <span>{siteAlias || tr("备注站点名")}</span>
          </button>
        ) : null}
        {onSiteAliasChange && editingAlias ? (
          <span className="site-alias-editor">
            <input
              type="text"
              value={aliasDraft}
              maxLength={40}
              aria-label={tr("备注站点名")}
              placeholder={tr("例如：A站-主线 / 官方1P")}
              onChange={(e) => setAliasDraft(e.target.value)}
              onKeyDown={(e) => {
                if (e.key === "Enter") {
                  e.preventDefault();
                  saveAlias();
                } else if (e.key === "Escape") {
                  setAliasDraft(siteAlias);
                  setEditingAlias(false);
                }
              }}
              autoFocus
            />
            <button type="button" className="btn-primary" onClick={saveAlias}>
              {tr("保存")}
            </button>
            <button
              type="button"
              className="btn-secondary"
              onClick={() => {
                setAliasDraft(siteAlias);
                setEditingAlias(false);
              }}
            >
              {tr("取消")}
            </button>
          </span>
        ) : null}
      </div>
      <div className="report-share-buttons">
        <button
          type="button"
          className="btn-secondary"
          aria-label={tr("复制 ID")}
          title={tr("复制 ID")}
          onClick={copyID}
        >
          <Icon name={copiedID ? "check" : "copy"} width="15" height="15" />
          <span>{tr("复制 ID")}</span>
        </button>
        {onExportJSON && (
          <button
            type="button"
            className="btn-secondary report-export-json"
            aria-label={tr("导出报告")}
            title={tr("导出报告")}
            onClick={onExportJSON}
          >
            <Icon name="fileText" width="15" height="15" />
            <span>{tr("导出 JSON")}</span>
          </button>
        )}
      </div>
      <p
        className="report-share-status"
        data-visible={message ? "true" : "false"}
        role="status"
        aria-live="polite"
      >
        {message || "\u00A0"}
      </p>
      {manual && (
        <input
          aria-label={tr("手动复制内容")}
          readOnly
          value={manual}
          onFocus={(e) => e.target.select()}
        />
      )}
    </div>
  );
}
