"use client";
import { useEffect, useRef, useState } from "react";
import { useRouter } from "next/navigation";
import { useI18n } from "@/lib/i18n";
import { additionalAuditEndpoints, reportPath, modelFamily, nativeDetectionProtocol } from "@/lib/report-view";
import {
  AUDIT_PRESETS,
  AuditPreset,
  EXTRA_OPTION_TOKENS,
  estimateAuditTokens,
  estimateDurationKey,
  formatCostRange,
  formatTokenDelta,
  formatTokenRange,
  formatTokenRangeCompact,
} from "@/lib/token-usage";
import { getBankStats, BankStats, Metrics } from "@/lib/api";
import { useHub, type HubAccepted } from "@/lib/hub-bridge";
import { useHubAccounts } from "@/lib/use-hub-accounts";
import HubAccountPicker from "@/components/HubAccountPicker";
import HubBatchProgress from "@/components/HubBatchProgress";
import AuditHero from "@/components/AuditHero";
import Hint from "@/components/Hint";
import Icon from "@/components/Icon";
import ErrorFold from "@/components/ErrorFold";
import Select from "@/components/Select";
import ModelPicker from "@/components/ModelPicker";
import SiteOverview from "@/components/SiteOverview";
import Link from "next/link";

export default function DetectPage() {
  const { t: tr, lang } = useI18n();
  const router = useRouter();
  const [model, setModel] = useState("");
  const { snapshot, call, recordAccepted } = useHub();
  const accounts = useHubAccounts(model, setModel);
  const [protocol, setProtocol] = useState<
    "native" | "auto" | "chat" | "anthropic" | "openai"
  >("native");
  const wireProtocol = protocol === "native" ? "" : protocol;
  const [preset, setPreset] = useState<AuditPreset>("deep");
  const [customOpen, setCustomOpen] = useState(false);
  const [stats, setStats] = useState<BankStats | null>(null);
  const [submitting, setBusy] = useState(false);
  const [error, setError] = useState("");

  const [concurrency, setConcurrency] = useState(32);
  const [timeout, setTimeoutValue] = useState(360);
  const [cacheOn, setCacheOn] = useState(false);
  const [conversationOn, setConversationOn] = useState(true);
  const [claudeDeep, setClaudeDeep] = useState(true);
  const [deepSpotlight, setDeepSpotlight] = useState(false);
  const [forceCache, setForceCache] = useState(true);
  const [pelicanOn, setPelicanOn] = useState(false);
  const [iqVisionOnly, setIqVisionOnly] = useState(false);
  const [prompt, setPrompt] = useState("");
  const [mode, setMode] = useState("summary");
  const [budget, setBudget] = useState(2048);
  const [effort, setEffort] = useState("");
  const [answer, setAnswer] = useState<Metrics | null>(null);
  const [asking, setAsking] = useState(false);
  const busy = submitting || asking || Boolean(snapshot?.actionBusy);
  const [askError, setAskError] = useState("");
  useEffect(() => { setAnswer(null); setAskError(""); }, [accounts.groupId, accounts.targetId, model, wireProtocol]);
  const alive = useRef(true);
  const claudeDeepChipRef = useRef<HTMLDivElement | null>(null);
  const spotlightTimer = useRef<number | null>(null);
  useEffect(() => {
    alive.current = true;
    const statsAbort = typeof AbortController === "function" ? new AbortController() : null;
    getBankStats(statsAbort?.signal)
      .then((value) => {
        if (!alive.current) return;
        setStats(value);
      })
      .catch(() => {
        // 指纹库统计用于说明检测基线数量，账号模型名单单独读取。
      });
    try {
      const p = JSON.parse(localStorage.getItem("chanshui-settings") || "{}");
      if (["native", "auto", "chat", "anthropic", "openai"].includes(p.protocol))
        setProtocol(p.protocol);
      const savedPreset: AuditPreset | null =
        p.preset === "fast" || p.preset === "standard" || p.preset === "deep"
          ? p.preset
          : null;
      if (p.iq_vision_only === true) {
        setPreset("standard");
        setIqVisionOnly(true);
        setCacheOn(false);
        setConversationOn(false);
        setClaudeDeep(false);
        setForceCache(false);
        setPelicanOn(false);
      } else if (savedPreset === "deep") {
        setPreset("deep");
        setIqVisionOnly(false);
        setCacheOn(false);
        setConversationOn(true);
        setClaudeDeep(true);
        setForceCache(true);
        setPelicanOn(p.pelican === true);
      } else if (savedPreset === "fast") {
        setPreset("fast");
        setIqVisionOnly(false);
        setCacheOn(false);
        setConversationOn(false);
        setClaudeDeep(false);
        setForceCache(false);
        setPelicanOn(p.pelican === true);
      } else if (
        savedPreset === "standard" ||
        p.cache === true ||
        p.conversation === true ||
        p.claude_deep === true ||
        p.force_cache === true
      ) {
        setPreset("standard");
        if (typeof p.cache === "boolean") setCacheOn(p.cache);
        if (typeof p.claude_deep === "boolean") setClaudeDeep(p.claude_deep);
        if (typeof p.force_cache === "boolean") setForceCache(p.force_cache);
        if (typeof p.conversation === "boolean") {
          setConversationOn(p.conversation);
          if (p.conversation) setCacheOn(false);
        }
        setPelicanOn(p.pelican === true);
      } else {
        setPreset("deep");
        setPelicanOn(p.pelican === true);
      }
    } catch {}

    const activateClaudeDeep = () => {
      setModel((cur) => (modelFamily(cur) === "claude" ? cur : "claude-sonnet-5-5"));
      setPreset("standard");
      setIqVisionOnly(false);
      setClaudeDeep(true);
      setCustomOpen(true);
      setDeepSpotlight(true);
      if (spotlightTimer.current) window.clearTimeout(spotlightTimer.current);
      spotlightTimer.current = window.setTimeout(() => {
        if (alive.current) setDeepSpotlight(false);
      }, 1900);
      window.requestAnimationFrame(() => {
        claudeDeepChipRef.current?.scrollIntoView({ behavior: "smooth", block: "center" });
      });
    };

    try {
      const qs = new URLSearchParams(window.location.search);
      let mutated = false;
      const prefillModel = (qs.get("model") || "").trim();
      if (prefillModel) {
        setModel(prefillModel);
        qs.delete("model");
        mutated = true;
      }
      if (qs.get("try") === "claude-deep") {
        activateClaudeDeep();
        qs.delete("try");
        mutated = true;
      }
      if (mutated) {
        const cleanUrl = window.location.pathname + (qs.toString() ? "?" + qs.toString() : "");
        window.history.replaceState(null, "", cleanUrl);
      }
    } catch {}

    window.addEventListener("chanshui:activate-claude-deep", activateClaudeDeep);
    return () => {
      alive.current = false;
      statsAbort?.abort();
      window.removeEventListener("chanshui:activate-claude-deep", activateClaudeDeep);
      if (spotlightTimer.current) window.clearTimeout(spotlightTimer.current);
    };
  }, []);

  const selectPreset = (next: AuditPreset) => {
    setPreset(next);
    setIqVisionOnly(false);
    if (next === "deep") {
      setCacheOn(false);
      setConversationOn(true);
      setClaudeDeep(true);
      setForceCache(true);
    } else {
      setCacheOn(false);
      setConversationOn(false);
      setClaudeDeep(false);
      setForceCache(false);
    }
  };

  const settings = () => {
    const claude = modelFamily(model) === "claude";
    if (iqVisionOnly) {
      return {
        model: model.trim(),
        protocol: wireProtocol,
        preset: "standard" as const,
        concurrency,
        timeout,
        cache: false,
        conversation: false,
        iq_vision_only: true,
      };
    }
    if (preset === "fast") {
      return {
        model: model.trim(),
        protocol: wireProtocol,
        preset: "fast" as const,
        concurrency,
        timeout,
        cache: false,
        conversation: false,
        pelican: pelicanOn || undefined,
      };
    }
    if (preset === "deep") {
      return {
        model: model.trim(),
        protocol: wireProtocol,
        preset: "deep" as const,
        concurrency,
        timeout,
        cache: false,
        conversation: true,
        claude_deep: claude ? true : undefined,
        force_cache: claude ? true : undefined,
        pelican: pelicanOn || undefined,
      };
    }
    return {
      model: model.trim(),
      protocol: wireProtocol,
      preset: "standard" as const,
      concurrency,
      timeout,
      cache: conversationOn ? false : cacheOn,
      conversation: conversationOn,
      claude_deep: claude ? claudeDeep : undefined,
      force_cache: claude ? forceCache : undefined,
      pelican: pelicanOn || undefined,
    };
  };

  // 首页只负责“新建检测”：提交成功后直接跳到报告页，结果、重跑都在 /history 处理。
  const run = async () => {
    if (!canRun) return;
    setError("");
    setBusy(true);
    try {
      try {
        localStorage.setItem("chanshui-settings", JSON.stringify({
          protocol,
          preset,
          cache: iqVisionOnly || conversationOn ? false : cacheOn,
          conversation: iqVisionOnly ? false : conversationOn,
          claude_deep: iqVisionOnly ? false : claudeDeep,
          force_cache: iqVisionOnly ? false : forceCache,
          pelican: iqVisionOnly ? false : pelicanOn,
          iq_vision_only: iqVisionOnly,
        }));
      } catch {}
      const config = settings();
      if (accounts.mode === "batch") {
        await call("start-batch", {
          ...config,
          groupId: accounts.groupId,
          targetIds: accounts.selectedAccounts.map((account) => account.targetId),
        });
      } else {
        const result = await call<HubAccepted>("detect", {
          ...config,
          targetId: accounts.targetId,
          groupId: accounts.groupId,
          expectedContext: accounts.singleRead?.context?.expectedContext,
        });
        if (!/^[a-f0-9]{32}$/.test(result?.reportId || "")) {
          throw new Error("没有收到可用报告编号，请先查看左侧报告列表，避免重复提交。");
        }
        recordAccepted(result);
        window.dispatchEvent(new Event("history-updated"));
        router.push(reportPath(result.reportId));
      }
    } catch (e) {
      setError((e as Error).message);
    } finally {
      setBusy(false);
    }
  };

  const askOnce = async () => {
    if (!canAsk || !prompt.trim()) return;
    setAsking(true);
    setAskError("");
    setAnswer(null);
    try {
      const thinking = modelFamily(model) !== "claude"
        ? null
        : mode === "omit"
          ? null
          : mode === "disabled"
            ? { type: "disabled" }
            : mode === "highlights"
              ? { type: "adaptive", display: "highlights" }
              : mode === "updates"
                ? { type: "adaptive", display: "updates" }
              : mode === "budget"
              ? {
                  type: "enabled",
                  budget_tokens: budget,
                  display: "summarized",
                }
              : mode === "summary"
                ? { type: "adaptive", display: "summarized" }
                : { type: "adaptive" };
      const m = await call<Metrics>("ask", {
        targetId: accounts.targetId,
        groupId: accounts.groupId,
        expectedContext: accounts.singleRead?.context?.expectedContext,
        model: model.trim(),
        protocol: wireProtocol,
        timeout,
        prompt,
        thinking,
        effort,
      });
      setAnswer(m);
      if (m.Err) {
        const uncertain = m.Status === 0 || m.Status === 200 || m.Status === 408 || m.Status >= 500;
        setAskError(uncertain
          ? `${m.Err}。本次问答未获得确认完整的结果，可能已经产生费用，请检查网络及后端日志，避免直接重复发送。`
          : m.Err);
      }
    } catch (e) {
      setAskError((e as Error).message);
    } finally {
      setAsking(false);
    }
  };

  const canRun = !busy && Boolean(snapshot) && (
    accounts.mode === "single" ? accounts.singleReady : accounts.batchReady && (!snapshot?.batch || snapshot.batch.done)
  );
  const canAsk = !busy && Boolean(snapshot) && accounts.mode === "single" && accounts.singleReady;
  const hasSelection = accounts.mode === "single" ? Boolean(accounts.targetId) : accounts.chosen.length > 0;
  const modelRead = accounts.singleRead;
  const modelStatus: { tone: "loading" | "ok" | "warn" | "error"; text: string } | null =
    !hasSelection ? null
      : accounts.loading ? { tone: "loading", text: "正在读取所选账号的模型列表…" }
      : accounts.mode === "single" && modelRead?.status === "failed"
        ? { tone: "error", text: `读取失败：${modelRead.error}。${modelRead.context?.canRun ? "可重新获取模型或手动输入实际模型名称。" : "请先解决账号配置问题。"}` }
        : !accounts.options.length
          ? { tone: "warn", text: accounts.mode === "batch" ? "所选账号未返回模型，请重新获取或调整勾选。" : "上游未返回模型，可手动输入实际调用名称。" }
          : model.trim() && !accounts.options.includes(model.trim())
            ? { tone: "warn", text: `已获取 ${accounts.options.length} 个模型。当前输入未在最新名单中。` }
            : { tone: "ok", text: `已获取 ${accounts.options.length} 个模型` };
  const isClaudeModel = modelFamily(model) === "claude";
  const auditPaths = new Set<string>();
  if (!iqVisionOnly) {
    const native = nativeDetectionProtocol(model);
    const targets = accounts.mode === "batch" ? accounts.chosen : [accounts.targetId];
    for (const id of targets) {
      const context = accounts.reads[id]?.context?.expectedContext;
      const primary = wireProtocol || (native === "auto" ? context?.protocol : native) || "auto";
      for (const path of additionalAuditEndpoints(model, primary, { preset, baseURL: context?.baseURL })) {
        auditPaths.add(path);
      }
    }
  }
  const showClaudeOptions = !model.trim() || isClaudeModel;
  const activeClaude = preset === "deep" ? showClaudeOptions : isClaudeModel;
  const customOverrideCount = iqVisionOnly
    ? 1
    : preset === "standard"
      ? [
          cacheOn && !conversationOn,
          conversationOn,
          isClaudeModel && claudeDeep,
          isClaudeModel && forceCache,
          pelicanOn,
        ].filter(Boolean).length
      : pelicanOn
        ? 1
        : 0;

  const tokenEstimate = estimateAuditTokens({
    preset,
    model,
    claude: activeClaude,
    iqVisionOnly,
    cache: iqVisionOnly || conversationOn ? false : cacheOn,
    conversation: iqVisionOnly ? false : conversationOn,
    claudeDeep: !iqVisionOnly && activeClaude ? claudeDeep : false,
    forceCache: !iqVisionOnly && activeClaude ? forceCache : false,
    pelican: iqVisionOnly ? false : pelicanOn,
  });
  const tokenEstimateText = formatTokenRange(
    tokenEstimate.minK,
    tokenEstimate.maxK,
    lang,
  );
  const costEstimateText = formatCostRange(
    tokenEstimate.minUSD,
    tokenEstimate.maxUSD,
    lang,
  );
  const durationKey = estimateDurationKey({
    preset,
    iqVisionOnly,
    conversation: iqVisionOnly ? false : conversationOn,
    claudeDeep: !iqVisionOnly && activeClaude ? claudeDeep : false,
    claude: activeClaude,
  });

  return (
    <div className="page-shell home-page">
      <header className="page-top">
        <div className="eyebrow breadcrumb">
          <Icon name="scan" />
          <span>{tr("掺水？")}</span>
          <Icon name="chevron" />
          <b>{tr("模型审计")}</b>
        </div>
        <Link className="report-query-link" href="/history">
          {tr("按 ID 查报告")}
        </Link>
        <span className="local-badge">
          <i />
          {tr("报告保留 30 天")}
        </span>
      </header>
      <div className="opening">
      <AuditHero />
      <section className="hero-card connection-card" id="connection">
        <div className="section-heading">
          <div>
            <span className="step">01</span>
            <h2>选择检测账号</h2>
          </div>
        </div>
        <form
          onSubmit={(e) => {
            e.preventDefault();
            if (canRun) void run();
          }}
          onKeyDown={(e) => {
            if ((e.metaKey || e.ctrlKey) && e.key === "Enter" && canRun) {
              e.preventDefault();
              void run();
            }
          }}
        >
          <HubAccountPicker accounts={accounts} model={model} disabled={busy} />
          <div className="model-protocol-grid">
            <div className="field model-field">
              <div className="label-row">
                <label htmlFor="model">{tr("目标模型")}</label>
                <Hint
                  label={tr("目标模型")}
                  text={tr("可选择或输入自定义名称，请求时原样发送；没有对应基线时不代表已验证型号。")}
                />
              </div>
              <ModelPicker
                id="model"
                value={model}
                onChange={setModel}
                options={accounts.options}
                disabled={busy || !hasSelection || accounts.loading}
                loading={accounts.loading}
                refreshDisabled={!hasSelection || busy || accounts.loading}
                hasFetchedModels={accounts.mode === "single" ? modelRead?.status === "done" : !accounts.loading && hasSelection}
                onRefresh={accounts.refresh}
                placeholder={tr("例如 claude-sonnet-5-5")}
                statusTone={modelStatus?.tone}
                statusMessage={modelStatus?.text}
              />
            </div>
            <div className="field protocol-field">
              <div className="label-row">
                <label htmlFor="protocol">{tr("接口格式")}</label>
                <Hint
                  label={tr("接口格式说明")}
                  text={tr("自适应按模型选择接口。Chat 使用 /v1/chat/completions，Anthropic 原生使用 /v1/messages，OpenAI 原生使用 /v1/responses。手动选择控制主请求，专项检测可能调用其他接口。")}
                />
              </div>
              <Select
                id="protocol"
                value={protocol}
                disabled={busy}
                onChange={(e) => {
                  setProtocol(e.target.value as typeof protocol);
                }}
              >
                <option value="native">{tr("按模型优先原生")}</option>
                <option value="auto">{tr("自适应")}</option>
                <option value="chat">{tr("Chat Completions · OpenAI 兼容")}</option>
                <option value="anthropic">{tr("Anthropic 原生")}</option>
                <option value="openai">{tr("OpenAI 原生")}</option>
              </Select>
            </div>
          </div>
          <div className="preset-picker">
            <div className="preset-picker-head">
              <span className="preset-picker-label">{tr("检测方案")}</span>
              {iqVisionOnly && (
                <span className="preset-custom-tag">{tr("当前仅测识图与推理（10 题）")}</span>
              )}
            </div>
            <div
              className="preset-grid"
              role="radiogroup"
              aria-label={tr("检测方案")}
            >
              {AUDIT_PRESETS.map((spec) => {
                const isSelected = !iqVisionOnly && preset === spec.id;
                const cardClaude =
                  spec.id === "deep" ? showClaudeOptions : isClaudeModel;
                const cardEst = estimateAuditTokens({
                  preset: spec.id,
                  model,
                  claude: cardClaude,
                  iqVisionOnly: false,
                  cache: false,
                  conversation: spec.id === "deep",
                  claudeDeep: spec.id === "deep" && cardClaude,
                  forceCache: spec.id === "deep" && cardClaude,
                });
                const showCustomized =
                  isSelected && customOverrideCount > 0;
                const presetSummary =
                  spec.id === "deep" && !showClaudeOptions
                    ? "完整体检 + 缓存读写 + 多轮切池检测"
                    : spec.summary;
                return (
                  <button
                    key={spec.id}
                    type="button"
                    role="radio"
                    aria-checked={isSelected}
                    data-preset={spec.id}
                    disabled={busy}
                    title={tr(presetSummary)}
                    className={"preset-card" + (isSelected ? " is-selected" : "")}
                    onClick={() => selectPreset(spec.id)}
                  >
                    <div className="preset-card-top">
                      <strong className="preset-title">{tr(spec.title)}</strong>
                      {showCustomized ? (
                        <span className="preset-badge is-custom">
                          {tr("已自定义")}
                        </span>
                      ) : spec.badge ? (
                        <span className="preset-badge">{tr(spec.badge)}</span>
                      ) : null}
                    </div>
                    <p className="preset-desc">{tr(presetSummary)}</p>
                    <div className="preset-meta">
                      <span className="preset-meta-primary">
                        <span>{tr(spec.duration)}</span>
                        <i aria-hidden="true">·</i>
                        <span className="preset-usd">
                          {formatCostRange(cardEst.minUSD, cardEst.maxUSD, lang)}
                        </span>
                      </span>
                      <span className="preset-tok">
                        {formatTokenRangeCompact(cardEst.minK, cardEst.maxK, lang)}
                      </span>
                    </div>
                  </button>
                );
              })}
            </div>
          </div>
          <div className={"utility-strip" + (customOpen ? " is-open" : "")}>
            <div className="utility-strip-main">
              <p className="utility-estimate">
                <span className="usage-note">
                  {tr("预估消耗")} <b className="usage-estimate">{tokenEstimateText}</b>
                </span>
                <span className="usage-sep" aria-hidden="true">·</span>
                <span className="usage-cost">{costEstimateText}</span>
                <span className="usage-sep" aria-hidden="true">·</span>
                <span className="usage-duration">{tr(durationKey)}</span>
                <Hint
                  label={tr("检测用量说明")}
                  text={tr("预估包含输入、输出与缓存读写 token（按当前方案与模型档位校准估算，实际随思考长度、重试次数和上游口径浮动）。勾选多轮对话时直接复用对话缓存，不再跑 6 轮缓存探针。报告全站可见，有效期 30 天，完成后可在报告页和历史记录中查看实测消耗。")}
                />
              </p>
              <button
                type="button"
                className={
                  "utility-customize-btn" +
                  (customOpen ? " is-open" : "") +
                  (customOverrideCount > 0 ? " has-override" : "")
                }
                aria-expanded={customOpen}
                aria-controls="custom-options-body"
                onClick={() => setCustomOpen((v) => !v)}
              >
                <span>{tr("高级自定义选项")}</span>
                {customOverrideCount > 0 && (
                  <span className="utility-count">{customOverrideCount}</span>
                )}
                <Icon name="chevron" width="11" height="11" className="utility-chevron" />
              </button>
            </div>
            <details
              className="custom-options"
              open={customOpen}
              onToggle={(e) => setCustomOpen((e.currentTarget as HTMLDetailsElement).open)}
            >
              <summary className="custom-options-summary-hidden" tabIndex={-1} aria-hidden="true">
                {tr("高级自定义选项")}
              </summary>
              <div id="custom-options-body" className="custom-options-body">
                <div className="detect-extras">
              <div
                className={"opt-chip is-pill" + (iqVisionOnly ? " is-on" : "")}
                title={tr("可选。只测 9 道推理题与 1 道识图题，跳过指纹、注入、工具、联网与思维链等探针。")}
              >
                <label className="opt-chip-toggle">
                  <input
                    type="checkbox"
                    checked={iqVisionOnly}
                    disabled={busy}
                    onChange={(e) => {
                      const next = e.target.checked;
                      setIqVisionOnly(next);
                      if (next) {
                        setPreset("standard");
                        setCacheOn(false);
                        setConversationOn(false);
                        setClaudeDeep(false);
                        setForceCache(false);
                        setPelicanOn(false);
                      }
                    }}
                  />
                  <span>{tr("仅测识图与推理")}</span>
                </label>
                <Hint
                  label={tr("仅测识图与推理说明")}
                  text={tr("默认关闭。打开后只运行 9 道推理题与 1 道识图题，跳过指纹、注入、工具、联网、知识截止和思维链探针，总分按推理与识图重算为 100 分。")}
                />
                <small className="opt-cost">
                  {formatTokenRangeCompact(
                    EXTRA_OPTION_TOKENS.iqVisionOnly.minK,
                    EXTRA_OPTION_TOKENS.iqVisionOnly.maxK,
                    lang,
                  )}
                </small>
              </div>
              <div
                className={
                  "opt-chip is-pill" +
                  (conversationOn ? " is-locked" : cacheOn ? " is-on" : "")
                }
                title={
                  conversationOn
                    ? tr("已勾选多轮对话：直接复用多轮对话验证缓存衔接，不再单独跑 6 轮缓存探针。")
                    : tr("可选。按普通多轮对话测前缀缓存，默认不跑。")
                }
              >
                <label className="opt-chip-toggle">
                  <input
                    type="checkbox"
                    checked={conversationOn ? false : cacheOn}
                    disabled={busy || conversationOn}
                    onChange={(e) => {
                      const next = e.target.checked;
                      setCacheOn(next);
                      if (next) {
                        setIqVisionOnly(false);
                        if (preset !== "standard") setPreset("standard");
                      } else if (preset === "deep") {
                        setPreset("standard");
                      }
                    }}
                  />
                  <span>{tr("缓存读写")}</span>
                </label>
                <Hint
                  label={tr("缓存读写说明")}
                  text={tr("默认关闭。打开后用 6 轮普通对话串行检测：上一条读加写等于下一条读就是 100%。只对勾选的任务计分。")}
                />
                {conversationOn ? (
                  <small className="opt-cost opt-locked-note">{tr("多轮已含")}</small>
                ) : (
                  <small className="opt-cost">
                    {formatTokenDelta(
                      EXTRA_OPTION_TOKENS.cache.minK,
                      EXTRA_OPTION_TOKENS.cache.maxK,
                      lang,
                    )}
                  </small>
                )}
              </div>
              {showClaudeOptions && (
                <div
                  ref={claudeDeepChipRef}
                  className={
                    "opt-chip is-pill is-featured" +
                    (claudeDeep && isClaudeModel ? " is-on" : "") +
                    (deepSpotlight ? " is-spotlight" : "")
                  }
                  title={
                    isClaudeModel
                      ? tr("可选。跑渠道指纹、反劫持深入检测（思维链正文绑定、流式分片特征、1..355 文本与工具劫持探测、隐藏拦截检测）及高级能力与 beta 专项，仅对 Claude 模型生效。")
                      : tr("点击切换为 Claude 模型并开启深度体检")
                  }
                >
                  <label className="opt-chip-toggle">
                    <input
                      type="checkbox"
                      checked={isClaudeModel ? claudeDeep : false}
                      disabled={busy}
                      onChange={(e) => {
                        const next = e.target.checked;
                        if (next && !isClaudeModel) {
                          setModel("claude-sonnet-5-5");
                        }
                        setClaudeDeep(next);
                        if (next) {
                          setIqVisionOnly(false);
                          if (preset === "fast") setPreset("standard");
                        } else if (preset === "deep") {
                          setPreset("standard");
                        }
                      }}
                    />
                    <span>{tr("Claude 深度体检")}</span>
                    <span className="opt-new-badge" aria-label="NEW">
                      <Icon name="spark" width="10" height="10" />
                      <span>NEW</span>
                    </span>
                  </label>
                  <Hint
                    label={tr("Claude 深度体检说明")}
                    text={tr("可选。跑渠道指纹、反劫持深入检测（思维链正文绑定、流式分片特征、1..355 文本与工具劫持探测、隐藏拦截检测）及高级能力与 beta 专项，仅对 Claude 模型生效。")}
                  />
                  <small className="opt-cost">
                    {formatTokenDelta(
                      EXTRA_OPTION_TOKENS.claudeDeep.minK,
                      EXTRA_OPTION_TOKENS.claudeDeep.maxK,
                      lang,
                    )}
                  </small>
                </div>
              )}
              {showClaudeOptions && (
                <div
                  className={
                    "opt-chip is-pill" +
                    (forceCache && isClaudeModel ? " is-on" : "")
                  }
                  title={
                    isClaudeModel
                      ? tr("可选。四步测上游会不会在没带 cache_control 时强制写缓存，仅对 Claude 模型生效。")
                      : tr("点击切换为 Claude 模型并开启强制缓存检测")
                  }
                >
                  <label className="opt-chip-toggle">
                    <input
                      type="checkbox"
                      checked={isClaudeModel ? forceCache : false}
                      disabled={busy}
                      onChange={(e) => {
                        const next = e.target.checked;
                        if (next && !isClaudeModel) {
                          setModel("claude-sonnet-5-5");
                        }
                        setForceCache(next);
                        if (next) {
                          setIqVisionOnly(false);
                          if (preset === "fast") setPreset("standard");
                        } else if (preset === "deep") {
                          setPreset("standard");
                        }
                      }}
                    />
                    <span>{tr("强制缓存检测")}</span>
                  </label>
                  <Hint
                    label={tr("强制缓存检测说明")}
                    text={tr("可选。四步测上游会不会在没带 cache_control 时强制写缓存，仅对 Claude 模型生效。")}
                  />
                  <small className="opt-cost">
                    {formatTokenDelta(
                      EXTRA_OPTION_TOKENS.forceCache.minK,
                      EXTRA_OPTION_TOKENS.forceCache.maxK,
                      lang,
                    )}
                  </small>
                </div>
              )}
              <div
                className={"opt-chip is-pill" + (conversationOn ? " is-on" : "")}
                title={tr("可选。把 9 道推理题放进同一段对话串行提问，中间插入闲聊。")}
              >
                <label className="opt-chip-toggle">
                  <input
                    type="checkbox"
                    checked={conversationOn}
                    disabled={busy}
                    onChange={(e) => {
                      const next = e.target.checked;
                      setConversationOn(next);
                      if (next) {
                        setCacheOn(false);
                        setIqVisionOnly(false);
                        if (preset === "fast") setPreset("standard");
                      } else if (preset === "deep") {
                        setPreset("standard");
                      }
                    }}
                  />
                  <span>{tr("多轮对话")}</span>
                </label>
                <Hint
                  label={tr("多轮对话说明")}
                  text={tr("默认关闭。打开后开场先寒暄，再按 Q1 到 Q9 串行追问，中途插入几句闲聊。逐轮看读取有没有接上前一轮读加写，能抓到按请求分类后换池的中转。串行会明显变慢。")}
                />
                <small className="opt-cost">
                  {formatTokenDelta(
                    EXTRA_OPTION_TOKENS.conversation.minK,
                    EXTRA_OPTION_TOKENS.conversation.maxK,
                    lang,
                  )}
                </small>
              </div>
              <div
                className={"opt-chip is-pill" + (pelicanOn ? " is-on" : "")}
                title={tr("可选。生成单文件内联 SVG 鹈鹕骑自行车动画，默认不跑。")}
              >
                <label className="opt-chip-toggle">
                  <input
                    type="checkbox"
                    checked={pelicanOn}
                    disabled={busy}
                    onChange={(e) => {
                      const next = e.target.checked;
                      setPelicanOn(next);
                      if (next) {
                        setIqVisionOnly(false);
                      }
                    }}
                  />
                  <span>{tr("鹈鹕骑车画图")}</span>
                </label>
                <Hint
                  label={tr("鹈鹕骑车画图说明")}
                  text={tr("默认关闭。开启后要求模型生成内联 SVG 鹈鹕骑自行车循环动画（有 K 线识图时复用其多轮上下文融入收盘价总和，极速模式则融入动态 4 位编号），用于直观对比画功与防静态模板回放，不计入总分，耗时会增加 1–3 分钟。")}
                />
                <small className="opt-cost">
                  {formatTokenDelta(
                    EXTRA_OPTION_TOKENS.pelican.minK,
                    EXTRA_OPTION_TOKENS.pelican.maxK,
                    lang,
                  )}
                </small>
              </div>
                </div>
                <div className="advanced-inline">
                  <div className="advanced-inline-head">
                    <span>{tr("高级设置")}</span>
                    <small>{tr("并发 · 超时")}</small>
                  </div>
                  <div className="advanced-grid">
                    <div className="field">
                      <label htmlFor="concurrency">{tr("并发（默认 32，最多 64）")}</label>
                      <input
                        id="concurrency"
                        type="number"
                        min="0"
                        max="64"
                        disabled={busy}
                        value={concurrency}
                        onChange={(e) => setConcurrency(Number(e.target.value))}
                      />
                    </div>
                    <div className="field">
                      <label htmlFor="timeout">{tr("单请求超时 / 秒")}</label>
                      <input
                        id="timeout"
                        type="number"
                        min="10"
                        max="600"
                        disabled={busy}
                        value={timeout}
                        onChange={(e) => setTimeoutValue(Number(e.target.value))}
                      />
                    </div>
                  </div>
                </div>
              </div>
            </details>
          </div>
          <div className="form-bottom">
            {auditPaths.size > 0 && (
              <p className="muted protocol-notice">
                {tr("专项检测还可能调用 {paths}。请确认账号支持这些接口，额外请求可能计费。", { paths: [...auditPaths].join(", ") })}
              </p>
            )}
            <button
              className="btn-primary detect-button"
              type="submit"
              disabled={!canRun}
              aria-busy={submitting}
            >
              <Icon
                name={submitting ? "spinner" : "scan"}
                className={submitting ? "icon-spin" : ""}
              />
              {submitting ? tr("正在检测…") : accounts.mode === "batch" ? `开始批量检测（${accounts.chosen.length} 个账号）` : tr("一键检测")}
              <Icon name="arrow" />
            </button>
          </div>
          {error && <ErrorFold text={error} />}
        </form>
        <HubBatchProgress />
        <div className="bank-strip">
          <div className="bank-strip-left">
            <span>
              <Icon name="layers" /> <b>{stats?.fingerprint_count ?? "—"}</b>{" "}
              {tr("个可测模型")}
            </span>
            <Hint
              label={tr("模型库说明")}
              text={tr("服务端定期同步模型基线。数字指纹仅对库内候选比较，行为参考不等于型号证明。")}
            />
          </div>
        </div>
      </section>
      </div>
      {accounts.mode === "single" && <details className="ask-panel">
        <summary>{tr("单问单答")}</summary>
        <p className="muted">向所选账号的当前模型发送问题，不修改主站。</p>
        <div className="advanced-grid">
          {modelFamily(model) === "claude" && (
            <div className="field">
              <label htmlFor="thinking-mode">{tr("思考模式")}</label>
              <Select
                id="thinking-mode"
                value={mode}
                disabled={busy || asking}
                onChange={(e) => setMode(e.target.value)}
              >
                <option value="summary">{tr("自适应 + 摘要")}</option>
                <option value="adaptive">{tr("自适应（不传 display）")}</option>
                <option value="highlights">{tr("自适应 + 要点")}</option>
                <option value="updates">{tr("自适应 + 进度更新（beta）")}</option>
                <option value="budget">{tr("指定预算")}</option>
                <option value="omit">{tr("不传 thinking")}</option>
                <option value="disabled">{tr("明确关闭（部分模型不支持）")}</option>
              </Select>
            </div>
          )}
          {modelFamily(model) === "claude" && mode === "budget" && (
            <div className="field">
              <label htmlFor="budget">{tr("思考预算 token")}</label>
              <input
                id="budget"
                type="number"
                min="1024"
                max="8192"
                disabled={busy || asking}
                value={budget}
                onChange={(e) => setBudget(Number(e.target.value))}
              />
            </div>
          )}
          <div className="field">
            <label htmlFor="effort">{tr("推理努力（按上游支持）")}</label>
            <Select
              id="effort"
              value={effort}
              disabled={busy || asking}
              onChange={(e) => setEffort(e.target.value)}
            >
              {[
                ["", tr("不传")],
                ["low", tr("低")],
                ["medium", tr("中")],
                ["high", tr("高")],
                ["max", tr("最大")],
              ].map(([v, t]) => (
                <option key={v} value={v}>
                  {t}
                </option>
              ))}
            </Select>
          </div>
        </div>
        <div className="field">
          <label htmlFor="question">{tr("向当前选中模型提问")}</label>
          <textarea
            id="question"
            value={prompt}
            disabled={busy || asking}
            onChange={(e) => setPrompt(e.target.value)}
            placeholder={tr("输入问题，Ctrl + Enter 发送")}
            onKeyDown={(e) => {
              if (
                (e.metaKey || e.ctrlKey) &&
                e.key === "Enter" &&
                !asking &&
                canAsk &&
                prompt.trim()
              )
                void askOnce();
            }}
          />
        </div>
        <button
          type="button"
          className="btn-primary"
          disabled={!canAsk || !prompt.trim() || asking}
          aria-busy={asking}
          onClick={askOnce}
        >
          {asking ? tr("正在回答…") : tr("发送问题")}
        </button>
        {askError && <ErrorFold text={askError} />}
        {answer && (
          <div className="answer-panel">
            <pre>{answer.Answer || tr("未返回正文")}</pre>
            <p className="muted">
              {tr("输入 {a} · 输出 {b} · 思考 {c} · 缓存写入 {d} · 缓存读取 {e}", {
                a: answer.InputTokens,
                b: answer.OutputTokens,
                c: answer.ThinkingTokens,
                d: answer.CacheCreation5m + answer.CacheCreation1h,
                e: answer.CacheRead,
              })}
            </p>
            {modelFamily(model) === "claude" && (
              <details>
                <summary>{tr("思维链全文与签名")}</summary>
                <pre>{answer.ThinkingText || tr("未回传摘要")}</pre>
                <pre>{answer.Signature || tr("无签名")}</pre>
              </details>
            )}
          </div>
        )}
      </details>}
      <SiteOverview />
    </div>
  );
}
