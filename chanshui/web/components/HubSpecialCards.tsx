"use client";
import { ReactNode } from "react";
import AnimatedNumber from "./AnimatedNumber";
import ResultSkeleton from "./ResultSkeleton";
import ConversationPanel, { trConvReason } from "./ConversationPanel";
import ErrorFold from "./ErrorFold";
import Hint from "./Hint";
import ScoreHero from "./ScoreHero";
import {
  HUB_SCORING_VERSION_V13,
  HUB_SCORING_VERSION_V15, usageConcern, gptSummaryText,
  isHubV14, hubV14CheckState, hubV14ChannelHasFailure, visibleHubV14Score,
  effectiveClaudeDeepChecks,
  effectiveInjection,
  fingerprintState,
  formatSigAgeParts,
  usesHubV12ProbeRules,
  hasSavedPartialHubScore,
  presentedTotal,
  probabilityVisible,
  thinkingHasFreshSignature,
  thinkingHasStaleSignature,
} from "../lib/report-view";
import { DeepSeekOfficialCheck, DetectVerdict, Probe, TokenInflationVerdict } from "../lib/api";
import { translateError } from "../lib/error-i18n";
import { formatLocaleDate, useI18n } from "../lib/i18n";
import { GPT_PROTOCOL_NOTE, USAGE_COMPARISON_NOTE } from "../lib/hub-policy";

type Translator = (source: string, vars?: Record<string, string | number>) => string;

function trTag(tag: string, tr: Translator): string {
  const m = tag.match(/^(库存|实例|种子)[:：](.+)$/);
  if (m) return tr(m[1]) + ":" + m[2];
  return tr(tag);
}

function trAntiCheatSummary(summary: string, tr: Translator): string {
  const m1 = summary.match(/^检测到 (\d+) 项针对性作假证据（(.+)），对应板块已按 0 分计入。$/);
  if (m1) {
    const titles = m1[2]
      .split("、")
      .map((item) => tr(item.trim()))
      .join(", ");
    return tr("检测到 {n} 项针对性作假证据（{titles}），对应板块已按 0 分计入。", { n: m1[1], titles });
  }
  const m2 = summary.match(/^目标域名命中已确认针对本站作假规则（(.+)），未发起上游请求，直接按 0 分处置。$/);
  if (m2) return tr("目标域名命中已确认针对本站作假规则（{host}），未发起上游请求，直接按 0 分处置。", { host: m2[1] });
  return tr(summary);
}

function deepSeekCheckState(check: DeepSeekOfficialCheck, scoringVersion?: string) {
  if (isHubV14(scoringVersion)) return hubV14CheckState(check, "deepseek_official");
  if (check.skipped) return { label: "跳过", cls: "skip" };
  // A valid V12 fingerprint format without a matching snapshot is reference evidence.
  const fingerprintReference = usesHubV12ProbeRules(scoringVersion) && check.name === "system_fingerprint" && check.soft;
  if (check.pass && !fingerprintReference) return { label: "通过", cls: "ok" };
  if (check.soft) return { label: "参考", cls: "skip" };
  return { label: "未通过", cls: "no" };
}

function trForceCacheConclusion(conclusion: string, tr: Translator): string {
  if (!conclusion) return "";
  const http = conclusion.match(/^(.+) 返回 HTTP (\d+)，样本不定$/);
  if (http) return tr("{label} 返回 HTTP {status}，样本不定", { label: tr(http[1]), status: http[2] });
  const mixed = conclusion.match(/^样本介于两者之间：input=(\d+) write5m=(\d+) write1h=(\d+) read=(\d+)$/);
  if (mixed) {
    return tr("样本介于两者之间：input={input} write5m={write5m} write1h={write1h} read={read}", {
      input: mixed[1],
      write5m: mixed[2],
      write1h: mixed[3],
      read: mixed[4],
    });
  }
  const segs = conclusion.split("；");
  if (segs.length > 1) {
    const mapped = segs.map((seg) => trForceCacheConclusion(seg, tr));
    return mapped.every((m, idx) => m === segs[idx]) ? conclusion : mapped.join("; ");
  }
  return tr(conclusion);
}

function trNote(note: string | undefined, tr: Translator): string | undefined {
  if (!note) return note;
  const thresh = note.match(/^Claude 按缓存首写阈值反推：首写 (\d+) token，名义门槛 (\d+)，隐藏 (\d+)。$/);
  if (thresh) {
    return tr("Claude 按缓存首写阈值反推：首写 {threshold} token，名义门槛 {nominal}，隐藏 {hidden}。", {
      threshold: thresh[1],
      nominal: thresh[2],
      hidden: thresh[3],
    });
  }
  const visInj = note.match(/^Claude 探针最短请求（(\d+) 字符）总输入已达 (\d+) token（首写 (\d+)），实测注入约 (\d+) token。$/);
  if (visInj) {
    return tr("Claude 探针最短请求（{chars} 字符）总输入已达 {total} token（首写 {threshold}），实测注入约 {inj} token。", {
      chars: visInj[1],
      total: visInj[2],
      threshold: visInj[3],
      inj: visInj[4],
    });
  }
  const zeroSamples = note.match(/^(\d+) 次里没有拿到有效数字样本，这项记 0 分。$/);
  if (zeroSamples) return tr("{n} 次里没有拿到有效数字样本，这项记 0 分。", { n: zeroSamples[1] });
  const iqNote = note.match(
    /^当前卷面 (\d+)；半分仅在卷面展示，不进入百分制通过分。失败请求标记未完成，但已答题目照常计分，不伪装为模型答错。$/,
  );
  if (iqNote) {
    return tr(
      "当前卷面 {n}；半分仅在卷面展示，不进入百分制通过分。失败请求标记未完成，但已答题目照常计分，不伪装为模型答错。",
      { n: iqNote[1] },
    );
  }
  if (note.startsWith("行为探针失败：")) {
    return tr("行为探针失败：") + translateError(note.slice("行为探针失败：".length), tr);
  }
  if (note.startsWith("目标域名命中已确认针对本站作假规则")) {
    return trAntiCheatSummary(note, tr);
  }
  const parts = note
    .split(/(?<=。)\s+/)
    .map((p) => p.trim())
    .filter(Boolean);
  if (parts.length > 1) {
    const mapped = parts.map((p) => trNote(p, tr) || p);
    return mapped.every((m, idx) => m === parts[idx]) ? note : mapped.join(" ");
  }
  return tr(note);
}

function trKnowledgeGap(text: string, tr: Translator): string {
  const m = text.match(/^有 (\d+) 题结果对不上，未用它们移动边界$/);
  if (m) return tr("有 {n} 题结果对不上，未用它们移动边界", { n: m[1] });
  return tr(text);
}

function trKnowledgeSuspect(text: string, tr: Translator): string {
  const m = text.match(/^答对了 (\d+) 天前的事件（(.+)），疑似联网$/);
  if (m) return tr("答对了 {days} 天前的事件（{event}），疑似联网", { days: m[1], event: m[2] });
  return tr(text);
}

function trKnowledgeReason(reason: string, tr: Translator): string {
  if (!reason) return "";
  const segs = reason
    .split(/(?<=。)\s*/)
    .map((s) => s.trim())
    .filter(Boolean);
  if (segs.length <= 1) {
    const clean = reason.replace(/。$/, "");
    if (/^有 (\d+) 题结果对不上，未用它们移动边界$/.test(clean)) return trKnowledgeGap(clean, tr);
    if (/^答对了 (\d+) 天前的事件（(.+)），疑似联网$/.test(clean)) return trKnowledgeSuspect(clean, tr);
    return tr(reason);
  }
  const endSentence = (s: string) =>
    /[.。!?]$/.test(s) ? s : /[\u4e00-\u9fff\u3040-\u30ff]/.test(s) ? s + "。" : s + ".";
  const mapped = segs.map((seg) => {
    const clean = seg.replace(/。$/, "");
    if (/^有 (\d+) 题结果对不上，未用它们移动边界$/.test(clean)) return endSentence(trKnowledgeGap(clean, tr));
    if (/^答对了 (\d+) 天前的事件（(.+)），疑似联网$/.test(clean)) return endSentence(trKnowledgeSuspect(clean, tr));
    return tr(seg);
  });
  return mapped.every((m, idx) => m === segs[idx]) ? reason : mapped.join(" ");
}

function trThinkingReason(reason: string, tr: Translator): string {
  if (!reason) return "";
  if (reason.startsWith("目标域名命中已确认针对本站作假规则")) {
    return trAntiCheatSummary(reason, tr);
  }
  const exact = tr(reason);
  if (exact !== reason) return exact;
  const body = reason.replace(/。$/, "");
  const segs = body
    .split("；")
    .map((s) => s.trim())
    .filter(Boolean);
  if (segs.length === 0) return reason;
  const mapped = segs.map((seg) => {
    const forged = seg.match(/^检测到伪造思维链签名，思维链项记 0 分(?:（([\s\S]+)）)?$/);
    if (forged) {
      const head = tr("检测到伪造思维链签名，思维链项记 0 分");
      return forged[1] ? `${head} (${tr(forged[1])})` : head;
    }
    const reused = seg.match(/^复用 (.+) 的签名$/);
    if (reused) return tr("复用 {source} 的签名", { source: reused[1] });
    const mismatch = seg.match(/^签名型号 (.+) 与请求不符（-2）$/);
    if (mismatch) return tr("签名型号 {model} 与请求不符（-2）", { model: mismatch[1] });
    const summary = seg.match(/^摘要 (\d+)\/(\d+)$/);
    if (summary) return tr("摘要 {a}/{b}", { a: summary[1], b: summary[2] });
    const sig = seg.match(/^签名 (\d+)\/(\d+)$/);
    if (sig) return tr("签名 {a}/{b}", { a: sig[1], b: sig[2] });
    const replay = seg.match(/^原始续轮 (\d+)\/(\d+)$/);
    if (replay) return tr("原始续轮 {a}/{b}", { a: replay[1], b: replay[2] });
    const tamper = seg.match(/^篡改拒绝 (\d+)\/(\d+)$/);
    if (tamper) return tr("篡改拒绝 {a}/{b}", { a: tamper[1], b: tamper[2] });
    const selfReport = seg.match(/^自述：([\s\S]+)$/);
    if (selfReport) return tr("自述：{text}", { text: selfReport[1] });
    const struct = seg.match(/^签名结构 (.+?)(?:（(\d+) 字段(?:，([^）]+))?）)?$/);
    if (struct) {
      const cls = tr(sigShort(struct[1]));
      if (struct[2] && struct[3]) {
        return tr("签名结构 {cls}（{n} 字段，{infra}）", { cls, n: struct[2], infra: struct[3] });
      }
      if (struct[2]) {
        return tr("签名结构 {cls}（{n} 字段）", { cls, n: struct[2] });
      }
      return tr("签名结构 {cls}", { cls });
    }
    const strict = seg.match(/^协议严格性 (\d+)\/(\d+)(?:（未拒绝：(.+)）)?$/);
    if (strict) {
      if (strict[3]) {
        const items = strict[3]
          .replace(/ 等 (\d+) 项$/, (_, n) => tr(" 等 {n} 项", { n }))
          .replace(/、/g, ", ");
        return tr("协议严格性 {a}/{b}（未拒绝：{items}）", { a: strict[1], b: strict[2], items });
      }
      return tr("协议严格性 {a}/{b}", { a: strict[1], b: strict[2] });
    }
    return tr(seg);
  });
  return mapped.every((m, idx) => m === segs[idx]) ? reason : mapped.join("; ");
}

function trCapabilityReason(reason: string, tr: Translator): string {
  if (!reason) return "";
  if (reason.startsWith("目标域名命中已确认针对本站作假规则")) {
    return trAntiCheatSummary(reason, tr);
  }
  const auth = reason.match(/^Search 接口鉴权失败（HTTP (\d+)）。$/);
  if (auth) return tr("Search 接口鉴权失败（HTTP {status}）。", { status: auth[1] });
  const unavail = reason.match(/^Search 接口暂时不可用（HTTP (\d+)）。$/);
  if (unavail) return tr("Search 接口暂时不可用（HTTP {status}）。", { status: unavail[1] });
  const http = reason.match(/^Search 接口返回 HTTP (\d+)。$/);
  if (http) return tr("Search 接口返回 HTTP {status}。", { status: http[1] });
  const ok = reason.match(/^DeepSeek Search API 返回 (\d+) 条有效结果，含标题、摘要和来源链接。$/);
  if (ok) return tr("DeepSeek Search API 返回 {n} 条有效结果，含标题、摘要和来源链接。", { n: ok[1] });
  return tr(reason);
}
function fmtSignedPct(value?: number | null): string {
  if (typeof value !== "number" || !Number.isFinite(value)) return "—";
  return (value >= 0 ? "+" : "") + value.toFixed(1) + "%";
}

function tokenUsageReason(usage: TokenInflationVerdict, tr: Translator): string {
  if (!['normal', 'elevated', 'inflated'].includes(usage.status)) return tr(usage.reason || "");
  const difference = (value: number | null) => {
    if (typeof value !== "number" || !Number.isFinite(value)) return tr("差异无法计算");
    if (value === 0) return tr("与估算相同");
    return tr(value > 0 ? "高 {n}%" : "低 {n}%", { n: Math.abs(value).toFixed(1) });
  };
  return tr("与文本估算相比，上游报告的输入{input}，输出{output}。", {
    input: difference(usage.input_inflation_pct),
    output: difference(usage.output_inflation_pct),
  });
}

// One heading per kind of evidence, so a long report reads as chapters
// instead of a flat pile of cards.
function Group({ id, title, children }: { id: string; title: string; children: ReactNode }) {
  const { t: tr, locale } = useI18n();
  return (
    <section className="result-group" aria-labelledby={id}>
      <h2 className="group-title" id={id}>
        {tr(title)}
      </h2>
      <div className="group-cards">{children}</div>
    </section>
  );
}
function ScoreShare({ verdict, part, finished = false }: { verdict: DetectVerdict; part: string; finished?: boolean }) {
  const { t: tr, locale } = useI18n();
  const row = verdict.total?.parts?.find((item) => item.key === part && item.applicable);
  if (!row) return null;
  const savedContribution = visibleHubV14Score(verdict.scoring_version, verdict.total?.score, finished) || finished && part === "strictness" &&
    hasSavedPartialHubScore(verdict.scoring_version, verdict.total?.score, verdict.total?.complete);
  if (!row.known && !savedContribution) return <b className="score-chip">{tr(isHubV14(verdict.scoring_version) ? "未完成验证" : "尚未确认")}</b>;
  return (
    <b className={"score-chip" + (row.contribution === 0 ? " is-zero" : "")} title={tr("计入总分 / 系数")}>
      {row.contribution}/{row.coefficient}
    </b>
  );
}
function CardTitle({ title, label, text }: { title: string; label?: string; text?: string }) {
  const { t: tr, locale } = useI18n();
  return (
    <div className="rc-title">
      <h3>{tr(title)}</h3>
      {text ? <Hint label={label || title} text={text} /> : null}
    </div>
  );
}
function Details({ label, value }: { label: string; value: unknown }) {
  const { t: tr, locale } = useI18n();
  return (
    <details className="fold">
      <summary>{tr(label)}</summary>
      <pre>
        {typeof value === "string"
          ? value || tr("未回传")
          : JSON.stringify(value, null, 2)}
      </pre>
    </details>
  );
}


function sigShort(cls: string): string {
  if (cls.startsWith("伪造")) return "伪造签名";
  if (cls.startsWith("真签")) return "真签";
  if (cls.startsWith("历史")) return "历史缓存";
  if (cls.startsWith("标准信封")) return "标准信封";
  if (cls.startsWith("空信封")) return "空信封";
  if (cls.startsWith("半成品")) return "半成品";
  if (cls.startsWith("未识别")) return "未识别";
  if (cls.startsWith("无签")) return "无签";
  return cls;
}

const STRICT_POSITIVE_CHECKS = new Set([
  "response_fields",
  "context_injection",
  "count_tokens",
  "error_language",
]);

function strictStatusLabel(
  c: { name: string; status: number; pass: boolean; skipped?: boolean },
  tr: Translator, scoringVersion?: string,
): string {
  if (isHubV14(scoringVersion)) {
    const state = hubV14CheckState(c, "strictness");
    const positive = STRICT_POSITIVE_CHECKS.has(c.name) || c.name === "zero_max_tokens" && c.status === 200;
    const label = tr(state.label);
    const detail = !positive && c.status === 400 && state.label === "通过" ? tr("上游按预期拒绝该请求") : !positive && c.status === 200 && state.label === "未通过" ? tr("上游接受了本应拒绝的请求") : "";
    return label + (detail ? "：" + detail : "") + (c.status ? ` (HTTP ${c.status})` : "");
  }
  if (c.skipped) return tr("跳过");
  if (STRICT_POSITIVE_CHECKS.has(c.name) || (c.name === "zero_max_tokens" && c.status === 200)) {
    return c.pass ? tr("通过") : tr("未通过") + (c.status ? " " + c.status : "");
  }
  return c.pass ? tr("已拒绝") : tr("未拒绝") + " " + c.status;
}

const ANTICHEAT_SECTION_LABEL: Record<string, string> = {
  domain: "站点规则",
  fingerprint: "模型指纹",
  thinking: "思维链",
  iq: "推理表现",
  vision: "识图能力",
  tools: "工具调用",
};

function sigBytes(cls: string): string {
  const m = cls.match(/密文\s*(\d+)\s*字节/);
  return m ? m[1] + " B" : "";
}

// Only a 200 on the tampered signature proves it was accepted. A 429, 5xx,
// timeout or a 400 that is not about the signature says nothing either way.
function tamperView(t: { tamper_rejected?: boolean; tamper_status?: number }, tr: (source: string) => string) {
  if (t.tamper_rejected) return { cls: "ok", text: tr("被拒") };
  if (t.tamper_status === 200) return { cls: "no", text: tr("被接受") };
  return { cls: "skip", text: t.tamper_status ? "HTTP " + t.tamper_status : tr("不定") };
}

function knowledgeMark(row: { kind?: string; ok: boolean; unsure: boolean; error?: string }, tr: (source: string) => string) {
  if (row.kind === "know" || (row.ok && row.kind !== "wrong" && row.kind !== "error" && row.kind !== "invalid")) {
    return { text: tr("知道"), cls: "good" };
  }
  if (row.kind === "wrong" || (!row.ok && !row.unsure && !row.error && row.kind !== "unknown")) {
    return { text: tr("答错"), cls: "warn" };
  }
  if (row.kind === "invalid") return { text: tr("无效"), cls: "warn" };
  if (row.kind === "error" || row.error) return { text: tr("失败"), cls: "warn" };
  return { text: tr("不知道"), cls: "muted" };
}

function knowledgeLabel(k: { label?: string; cutoff?: string; correct?: number; total?: number }, tr: (source: string, vars?: Record<string, string | number>) => string) {
  if (k.label) {
    const range = k.label.match(/^知识≈(\S+) 至 (\S+)（(\d+) 问）$/);
    if (range) return tr("知识≈{lo} 至 {hi}（{n} 问）", { lo: range[1], hi: range[2], n: range[3] });
    const ge = k.label.match(/^知识≥(\S+)$/);
    if (ge) return tr("知识≥{lo}", { lo: ge[1] });
    const lt = k.label.match(/^知识＜(\S+)$/);
    if (lt) return tr("知识＜{hi}", { hi: lt[1] });
    return tr(k.label);
  }
  if (k.cutoff && /^\d{4}-\d{2}$/.test(k.cutoff)) return tr("旧报告自报 {cutoff}", { cutoff: k.cutoff });
  if (k.cutoff && k.total) return tr("知识≈{cutoff}（{a}/{b}）", { cutoff: k.cutoff, a: k.correct ?? 0, b: k.total });
  if (k.cutoff) return tr("知识≈{cutoff}", { cutoff: k.cutoff });
  return tr("知识≈未知");
}
function GPTChecks({ verdict, finished }: { verdict: DetectVerdict; finished: boolean }) {
  const { t: tr } = useI18n();
  const gpt = verdict.gpt_official;
  if (!gpt) return null;
  const saved = verdict.total?.parts?.find(p => p.key === "gpt_official" && p.applicable);
  const additionalFailure = gpt.checks?.some(check => check.soft && check.skipped && !check.not_applicable);
  const skipped = gpt.status === "not_applicable";
  return <section className="result-card">
    <div className="rc-head">
      <CardTitle title="GPT 协议核对" text={tr(GPT_PROTOCOL_NOTE)} />
      {!skipped && <ScoreShare verdict={verdict} part="gpt_official" finished={finished} />}
    </div>
    {skipped ? <span className="basis-chip">{tr("不适用")}</span> : saved && <div className="metric-line">
      <strong>{saved.points} / {saved.max_points}</strong><span>{tr("本项得分")}</span>
    </div>}
    <p className="muted">{gptSummaryText(gpt.summary, tr)}</p>
    {additionalFailure && <p className="tone-warn">{tr("已保留核心检查得分。部分附加请求未完成，请查看各项提示，可补测本项。")}</p>}
    {gpt.checks?.map(check => {
      const state = hubV14CheckState(check, "gpt_official");
      return <details className="fold" key={check.name}>
        <summary><span className="check-item"><i>{tr(check.title || check.name)}</i><b className={state.cls}>{tr(state.label)}</b></span></summary>
        {check.detail && <p>{translateError(check.detail, tr)}</p>}
      </details>;
    })}
    {gpt.error && gpt.error !== gpt.summary && <ErrorFold text={gpt.error} compact />}
  </section>;
}

const usageRoles: Record<string, string> = {
  anchor: "固定开销", generate: "生成文本", echo: "核对输出", payload: "核对输入", confirm: "复核输入",
};
const usageStates: Record<string, string> = {
  normal: "在参考范围内", elevated: "偏高", inflated: "明显偏高",
  pool_hop: "跨轮用量不一致", unattributed_reasoning: "含未拆分思考",
};

function MultiTurnUsage({ usage }: { usage: TokenInflationVerdict }) {
  const { t: tr, locale } = useI18n();
  const rounds = usage.rounds ?? [];
  const concern = usageConcern(usage);
  const fmt = (value?: number) => typeof value === "number" ? value.toLocaleString(locale) : "—";
  const metrics = [
    {label:"输入增量偏差", status:usage.payload_status, pct:usage.input_inflation_pct, reported:usage.payload_reported_delta, estimated:usage.payload_expected_input},
    {label:"可见输出偏差", status:usage.echo_status, pct:usage.output_inflation_pct, reported:usage.echo_effective_output, estimated:usage.echo_visible_tokens},
  ];
  return <>
    <div className="mini-stats">
      <span>{tr("已记录 {n} 轮", { n:rounds.length })}</span>
      <span>{tr("固定开销")} <b>{fmt(usage.fixed_overhead)}</b> Token</span>
    </div>
    <div className="inflation-kpis">
      {metrics.map(metric => <div key={metric.label}>
        <span>{tr(metric.label)} · {tr(usageStates[metric.status || ""] || "无法判断")}</span>
        <strong>{fmtSignedPct(metric.pct)}</strong>
        <small className="inflation-kpi-sub">{tr("实报 {rep} / 估算 {est}", { rep:fmt(metric.reported), est:fmt(metric.estimated) })}</small>
      </div>)}
    </div>
    {concern && <p className="tone-warn">{tr(concern)}</p>}
    {usage.echo_status === "unattributed_reasoning" && <p className="muted">{tr("上游未拆分思考用量，本次不判断这部分输出是否偏高。")}</p>}
    {usage.pool_hop_detected && <p className="muted">{tr("相邻轮次的输入或缓存用量不一致，无法确认是否切换了上游账号。")}</p>}
    {usage.status === "unknown" && <p className="muted">{tr(usage.reason)}</p>}
    {usage.error && <ErrorFold text={usage.error} compact />}
    {rounds.length > 0 && <>
      <p className="inflation-scroll-hint">{tr("左右滑动查看完整表格")}</p>
      <div className="table-wrap inflation-table-wrap">
        <table className="cache-table inflation-table">
          <thead><tr>{["轮次","实报输入","新增输入 / 估算","实报输出","思考用量","状态"].map(label => <th key={label}>{tr(label)}</th>)}</tr></thead>
          <tbody>{rounds.map(row => <tr key={row.index}>
            <td>{row.index} · {tr(usageRoles[row.role || row.range] || row.range)}</td>
            <td>{row.input_reported ? fmt(row.reported_input) : "—"}</td>
            <td>{row.input_reported && row.delta_estimated_input != null ? fmt(row.delta_reported_input) + " / " + fmt(row.delta_estimated_input) : "—"}</td>
            <td>{row.output_reported ? fmt(row.reported_output) : "—"}</td>
            <td>{row.reasoning_unattributed ? tr("含未拆分思考") : row.thinking_tokens_reported ? fmt(row.thinking_tokens ?? 0) : "—"}</td>
            <td className={row.error ? "inflation-row-err" : ""}>{row.error ? translateError(row.error, tr) :
              tr(row.pool_hop ? "跨轮用量不一致" : !row.input_reported || !row.output_reported ? "未提供完整用量" : row.reasoning_unattributed ? "含未拆分思考" : "已记录")}</td>
          </tr>)}</tbody>
        </table>
      </div>
    </>}
    {usage.formula && <p className="muted inflation-formula">{tr(usage.formula)}</p>}
    <p className="muted">{tr("估算只供核对，实际计费请向上游核实。本项不计分，不会改主站。")}</p>
    <Details label="查看轮次原始计量" value={usage} />
  </>;
}

export default function HubSpecialCards({verdict:v,model,loading=false,finished=false}:{verdict:DetectVerdict;model?:string;loading?:boolean;finished?:boolean}){
 const probes:Probe[]=[];
  const { t: tr, locale } = useI18n();
  const a = v.injection,
    f = v.fingerprint,
    t = v.thinking,
    q = v.iq;
  // v0.1.27/28 落库的报告里 signals/asks 可能是 null（后端 nil 切片），
  // 旧报告不会被重写，所以前端必须兜底。
  const knowledge = v.knowledge;
  const inflation = v.token_inflation;
  const vision = v.vision;
  const integrity = v.integrity;
  const dso = v.deepseek_official;
  const kvv = v.kimi_kvv;
  const cache = v.cache;
  const conversationCache = Boolean(v.conversation && cache?.samples?.length);
  const cacheSamples = cache?.samples ?? [];
  const cacheTransitions = cache?.transitions ?? [];
  const effInj = effectiveInjection(a);
  const isClaudeScan = a?.mode === "cache_threshold" || a?.mode === "visible_injection";
  const isVisibleInjection = Boolean(effInj?.visible);
  const injectionFirstWrite =
    isClaudeScan && a?.points?.length
      ? Math.min(...a.points.filter((point) => (point.write ?? 0) > 0).map((point) => point.n))
      : null;
  const thirdCache = cacheSamples.length ? cacheSamples[cacheSamples.length - 1] : undefined;
  const previousCache = cacheSamples.length > 1 ? cacheSamples[cacheSamples.length - 2] : undefined;
  const thirdTotal = thirdCache && thirdCache.read_reported !== false ? thirdCache.total : null;
  const previousCacheTotal = previousCache
    ? cache?.third_read_baseline != null
      ? cache.third_read_baseline
      : previousCache.read_reported !== false
        ? previousCache.write_reported === true
          ? previousCache.read + previousCache.write
          : previousCache.read
        : null
    : null;
  const cacheKnown = cache?.status !== "unknown" && cache?.third_read_ratio != null;
  const reportedReads = cacheSamples.filter(
    (row) => row.read_reported !== false && !row.error,
  ).length;
  const readOnlyCache =
    cacheSamples.length > 1 &&
    cacheSamples.every((row) => row.write_reported === false && !row.error) &&
    reportedReads >= 2;
  const cacheToken = (value?: number | null, reported?: boolean) =>
    reported === false || value == null || !Number.isFinite(value) ? "—" : value;
  const cacheRate = (value?: number | null) =>
    value == null || !Number.isFinite(value) ? "—" : value.toFixed(2) + "%";
  const behavioral = f?.basis === "behavioral";
  const sampleLimit =
    f?.sample_limit ?? (f?.confidence_reached === undefined ? 3 : 10);
  const fpState =
    !f || f.error || f.low_confidence
      ? "match"
      : fingerprintState(model || "", f.family || "", f.top_model || "", {
          behavioral,
          prob: f.top_prob,
        });
  const diluted = fpState === "fake";
  const suspicious = fpState === "suspicious";
  const strictChecks = t?.strictness ?? [];
  const v14 = isHubV14(v.scoring_version);
  const savedDS = v.total?.parts?.find(p=>p.key==="deepseek_official" && p.applicable);
  const savedKVV = v.total?.parts?.find(p=>p.key==="kimi_kvv" && p.applicable);
  const savedStrict = v.total?.parts?.find(p=>p.key==="strictness" && p.applicable);
  const strictAnswered = v14 ? savedStrict?.max_points ?? strictChecks.filter(c=>!["不适用","仅供参考"].includes(hubV14CheckState(c,"strictness").label)).length : strictChecks.filter((c) => !c.skipped).length;
  const strictPassed = v14 ? savedStrict?.points ?? strictChecks.filter(c=>hubV14CheckState(c,"strictness").label==="通过").length : strictChecks.filter((c) => c.pass && !c.skipped).length;
  const scored: DetectVerdict = v;
  const anticheat = v.anticheat;
  const sectionSet = v.sections && v.sections.length > 0 ? new Set(v.sections) : null;
  const showFingerprint = false;
  const showInjection = false;
  const showThinking = false;
  const showStrictness = strictChecks.length > 0;
  const showClaudeDeep = Boolean(v.claude_deep);
  const hasInflationProbe = Boolean(probes?.some((p) => p.id === "token_inflation"));
  const showTokenInflation =
    Boolean(inflation) ||
    (hasInflationProbe && loading) ||
    (Boolean(sectionSet?.has("token_inflation")) && loading);
  const showIntegrity = false;
  const showIQ = false;
  const showVision = false;
  const showTools = false;
  const showWeb = false;
  const showKnowledge = false;
  const showAbilityGroup = showIQ || showVision || showTools || showWeb || showKnowledge;
 return <div className="results hub-special-results">      {anticheat?.detected && (anticheat.signals?.length ?? 0) > 0 && (
        <section className="result-card anticheat-card" aria-labelledby="anticheat-title">
          <div className="rc-head">
            <div className="rc-title">
              <h3 id="anticheat-title">{tr("反作弊实锤证据")}</h3>
              <span className="ac-badge">{tr("{n} 项命中", { n: anticheat.signals.length })}</span>
            </div>
          </div>
          {anticheat.summary && <p className="muted">{trAntiCheatSummary(anticheat.summary, tr)}</p>}
          <ul className="ac-signals">
            {anticheat.signals.map((sig) => (
              <li key={sig.code}>
                <div className="ac-signal-head">
                  <span className="ac-section">{tr(ANTICHEAT_SECTION_LABEL[sig.section] || sig.section)}</span>
                  <strong>{tr(sig.title)}</strong>
                </div>
                <p>{tr(sig.detail)}</p>
              </li>
            ))}
          </ul>
        </section>
      )}
      {showStrictness && (
        <section className="result-card">
          <div className="rc-head">
            <CardTitle
              title="协议校验"
              label="协议校验说明"
              text={v14 ? "协议检查根据实际响应判定。验证失败的适用项本次计0，不代表能力不支持；不适用与参考项不计分。检查不修改主站。" : "向所选上游发送 17 项 Messages 协议检查。要求输出 0 token 时，上游按要求返回空内容并标明达到输出上限，或者按旧接口返回 HTTP 400，均通过。其他异常请求仍检查是否被拒绝，也会核查计数、响应格式和报错语言。上游不可用、限流、超时或证据不足时暂不判分。检查不修改主站。"}
            />
            <span className="rc-score">
              <ScoreShare verdict={scored} part="strictness" finished={finished} />
            </span>
          </div>
          <div className="metric-line">
            <strong className={strictPassed === strictAnswered ? "good" : "warn"}>
              {strictPassed} / {strictAnswered}
            </strong>
          </div>
          <div className="check-rows strict-check-rows">
            {strictChecks.map((c) => (
              <span key={c.name} className="check-row" title={c.detail ? translateError(c.detail, tr) : ""}>
                <i>{tr(c.title || c.name)}</i>
                <b className={v14 ? hubV14CheckState(c, "strictness").cls : c.skipped ? "skip" : c.pass ? "ok" : "no"}>
                  {strictStatusLabel(c, tr, v.scoring_version)}
                </b>
              </span>
            ))}
          </div>
          {strictChecks.some((c) => Boolean(c.detail)) && (
            <Details
              label={tr("查看逐项依据")}
              value={strictChecks
                .filter((c) => Boolean(c.detail))
                .map((c) => `${tr(c.title || c.name)} [${strictStatusLabel(c, tr, v.scoring_version)}]: ${translateError(c.detail || "", tr)}`)
                .join("\n")}
            />
          )}
        </section>
      )}
      {v.claude_deep && (() => {
        const deepChecks = effectiveClaudeDeepChecks(v);
        const checkStatus = (check: typeof deepChecks[number]) => {
          if (v14) return hubV14CheckState(check, "deep").label;
          if (!check.skipped) return check.pass ? "通过" : "未通过";
          if (v.scoring_version === HUB_SCORING_VERSION_V13 && !check.not_observable &&
              !(check.name === "thinking_binding" && !check.status && check.detail?.startsWith("没有可用签名"))) return "尚未确认";
          return "跳过";
        };
        return (
        <section className="result-card">
          <div className="rc-head">
            <h3>{tr("Claude 深度体检")}</h3>
            <span className="rc-score">
              <ScoreShare verdict={scored} part="deep" finished={finished} />
            </span>
          </div>
          <div className="check-list">
            {deepChecks.map((c) => (
              <span key={c.name} className="check-item" title={c.detail ? translateError(c.detail, tr) : ""}>
                <i>{tr(c.title || c.name)}</i>
                <b className={v14 ? hubV14CheckState(c, "deep").cls : c.skipped ? "skip" : c.pass ? "ok" : "no"}>
                  {tr(checkStatus(c))}
                </b>
              </span>
            ))}
          </div>
          {v.claude_deep.note ? <p className="muted">{tr(v.claude_deep.note)}</p> : null}
          {deepChecks.some((c) => Boolean(c.detail)) && (
            <Details
              label={tr("查看体检明细")}
              value={deepChecks
                .filter((c) => Boolean(c.detail))
                .map((c) => `${tr(c.title || c.name)} [${tr(checkStatus(c))}]: ${translateError(c.detail || "", tr)}`)
                .join("\n")}
            />
          )}
          {v.claude_deep.error ? <ErrorFold text={v.claude_deep.error} /> : null}
        </section>
        );
      })()}
      {dso && (
        <section className="result-card">
          <div className="rc-head">
            <CardTitle
              title="DeepSeek 原厂鉴定"
              label="DeepSeek 原厂鉴定说明"
              text={
                dso?.note
                  ? tr(dso.note)
                  : tr("通过 Logprobs 透传、官方缓存计费字段、工具调用 ID 规范、非法参数严格性与 SSE 原生帧，鉴别是否为 DeepSeek 官方原厂 API Key。")
              }
            />
            <span className="rc-score">
              <ScoreShare verdict={scored} part="deepseek_official" finished={finished} />
            </span>
          </div>
          {dso.error && !(dso.checks?.length) ? (
            <ErrorFold text={dso.error} />
          ) : (
            (() => {
              const statusMeta =
                (hubV14ChannelHasFailure(v.scoring_version,dso.checks,"deepseek_official") || v14 && savedDS?.known === false) && !dso.softland_detected ? {label:"含验证失败",cls:"muted"} : dso.status === "official"
                  ? { label: "原厂官方 API", cls: "good" }
                  : dso.status === "unofficial"
                    ? { label: "非官方渠道", cls: "bad" }
                    : dso.status === "suspicious"
                      ? { label: "疑似非官方", cls: "warn" }
                      : { label: "证据不足", cls: "muted" };
              const fpShort = dso.system_fingerprint
                ? dso.system_fingerprint.length > 14
                  ? dso.system_fingerprint.slice(0, 12) + "…"
                  : dso.system_fingerprint
                : "";
              const tidShort = dso.tool_call_id
                ? dso.tool_call_id.length > 18
                  ? dso.tool_call_id.slice(0, 16) + "…"
                  : dso.tool_call_id
                : "";
              return (
                <>
                  <div className="metric-line">
                    <strong className={statusMeta.cls}>{tr(statusMeta.label)}</strong>
                    {(v14 && savedDS ? savedDS.max_points : dso.hard_total) > 0 && (
                      <>
                        <span>{tr("核心校验")}</span>
                        <b className={"score-chip" + (dso.hard_passed === 0 || dso.softland_detected ? " is-zero" : "")}>
                          {v14 && savedDS ? savedDS.points : dso.hard_passed} / {v14 && savedDS ? savedDS.max_points : dso.hard_total}
                        </b>
                      </>
                    )}
                  </div>
                  {(fpShort || tidShort) && (
                    <div className="mini-stats">
                      {fpShort && (
                        <span title={dso.system_fingerprint}>
                          {tr("系统指纹")} <b>{fpShort}</b>
                        </span>
                      )}
                      {tidShort && (
                        <span title={dso.tool_call_id}>
                          {tr("工具 ID")} <b>{tidShort}</b>
                        </span>
                      )}
                    </div>
                  )}
                  <div className="check-list">
                    {(dso.checks ?? []).map((c) => {
                      const state = deepSeekCheckState(c, v.scoring_version);
                      return (
                        <span key={c.name} className="check-item" title={c.detail ? translateError(c.detail, tr) : ""}>
                          <i>{tr(c.title || c.name)}</i>
                          <b className={state.cls}>{tr(state.label)}</b>
                        </span>
                      );
                    })}
                  </div>
                  {hubV14ChannelHasFailure(v.scoring_version,dso.checks,"deepseek_official") && !dso.softland_detected ? <p className="muted">{tr("含验证失败")}；{tr("请查看本项已保存的结果。")}</p> : dso.reason ? <p className="muted">{tr(dso.reason)}</p> : null}
                  {(dso.checks ?? []).some((c) => Boolean(c.detail)) && (
                    <Details
                      label={tr("查看原厂鉴定明细")}
                      value={(dso.checks ?? [])
                        .filter((c) => Boolean(c.detail))
                        .map((c) => {
                          const tag = tr(deepSeekCheckState(c, v.scoring_version).label);
                          return `${tr(c.title || c.name)} [${tag}]: ${translateError(c.detail || "", tr)}`;
                        })
                        .join("\n")}
                    />
                  )}
                  {dso.error ? <ErrorFold text={dso.error} compact /> : null}
                </>
              );
            })()
          )}
        </section>
      )}
      {kvv && (
        <section className="result-card">
          <div className="rc-head">
            <CardTitle
              title="Kimi KVV 校验"
              label="Kimi KVV 校验说明"
              text={
                kvv?.note
                  ? tr(kvv.note)
                  : tr("依据官方 MoonshotAI/Kimi-Vendor-Verifier（KVV）独立 API 校验套件，核验参数边界与 1P 不可变参数锁、128 字符工具名、Schema 正则防截断、异常工具请求拒收、tool_choice 约束、严格 json_schema、流式 Prompt Token 基准、思考与 stop 隔离及 K3 动态工具。")
              }
            />
            <span className="rc-score">
              <ScoreShare verdict={scored} part="kimi_kvv" finished={finished} />
            </span>
          </div>
          {kvv.error && !(kvv.checks?.length) ? (
            <ErrorFold text={kvv.error} />
          ) : (
            (() => {
              const statusMeta =
                (hubV14ChannelHasFailure(v.scoring_version,kvv.checks,"kimi_kvv") || v14 && savedKVV?.known === false) && !kvv.softland_detected ? {label:"含验证失败",cls:"muted"} : kvv.status === "verified"
                  ? { label: "通过 KVV", cls: "good" }
                  : kvv.status === "failed"
                    ? { label: "未通过 KVV", cls: "bad" }
                    : kvv.status === "suspicious"
                      ? { label: "疑似异常", cls: "warn" }
                      : { label: "证据不足", cls: "muted" };
              const genLabel =
                kvv.model_generation === "k3"
                  ? "K3"
                  : kvv.model_generation === "k2.5+"
                    ? "K2.5+"
                    : kvv.model_generation === "moonshot-v1"
                      ? "Moonshot v1"
                      : kvv.model_generation === "k2"
                        ? "K2"
                        : "";
              const modeLabel =
                hubV14ChannelHasFailure(v.scoring_version,kvv.checks,"kimi_kvv") && !kvv.softland_detected ? "" : kvv.vendor_mode === "official_1p"
                  ? tr("1P 官方")
                  : kvv.vendor_mode === "opensource_3p"
                    ? tr("开源 3P")
                    : "";
              const ptText =
                kvv.prompt_tokens_observed && kvv.prompt_tokens_expected
                  ? `${kvv.prompt_tokens_observed} / ${kvv.prompt_tokens_expected}`
                  : kvv.prompt_tokens_observed
                    ? `${kvv.prompt_tokens_observed}`
                    : "";
              return (
                <>
                  <div className="metric-line">
                    <strong className={statusMeta.cls}>{tr(statusMeta.label)}</strong>
                    {(v14 && savedKVV ? savedKVV.max_points : kvv.hard_total) > 0 && (
                      <>
                        <span>{tr("核心校验")}</span>
                        <b className={"score-chip" + (kvv.hard_passed === 0 || kvv.softland_detected ? " is-zero" : "")}>
                          {v14 && savedKVV ? savedKVV.points : kvv.hard_passed} / {v14 && savedKVV ? savedKVV.max_points : kvv.hard_total}
                        </b>
                      </>
                    )}
                  </div>
                  {(genLabel || modeLabel || ptText) && (
                    <div className="mini-stats">
                      {genLabel && (
                        <span>
                          {tr("型号代数")} <b>{genLabel}</b>
                        </span>
                      )}
                      {modeLabel && (
                        <span>
                          {tr("部署口径")} <b>{modeLabel}</b>
                        </span>
                      )}
                      {ptText && (
                        <span>
                          {tr("分词实测")} <b>{ptText}</b>
                        </span>
                      )}
                    </div>
                  )}
                  <div className="check-list">
                    {(kvv.checks ?? []).map((c) => {
                      const stateCls = v14 ? hubV14CheckState(c, "kimi_kvv").cls : c.skipped
                        ? "skip"
                        : c.pass
                          ? "ok"
                          : c.soft
                            ? "skip"
                            : "no";
                      const stateLabel = v14 ? tr(hubV14CheckState(c, "kimi_kvv").label) : c.skipped
                        ? tr("跳过")
                        : c.pass
                          ? tr("通过")
                          : c.soft
                            ? tr("参考")
                            : tr("未通过");
                      return (
                        <span key={c.name} className="check-item" title={c.detail ? translateError(c.detail, tr) : ""}>
                          <i>{tr(c.title || c.name)}</i>
                          <b className={stateCls}>{stateLabel}</b>
                        </span>
                      );
                    })}
                  </div>
                  {hubV14ChannelHasFailure(v.scoring_version,kvv.checks,"kimi_kvv") && !kvv.softland_detected ? <p className="muted">{tr("含验证失败")}；{tr("请查看本项已保存的结果。")}</p> : kvv.reason ? <p className="muted">{translateError(kvv.reason, tr)}</p> : null}
                  {(kvv.checks ?? []).some((c) => Boolean(c.detail)) && (
                    <Details
                      label={tr("查看 KVV 校验明细")}
                      value={(kvv.checks ?? [])
                        .filter((c) => Boolean(c.detail))
                        .map((c) => {
                          const tag = v14 ? tr(hubV14CheckState(c, "kimi_kvv").label) : c.skipped ? tr("跳过") : c.pass ? tr("通过") : c.soft ? tr("参考") : tr("未通过");
                          return `${tr(c.title || c.name)} [${tag}]: ${translateError(c.detail || "", tr)}`;
                        })
                        .join("\n")}
                    />
                  )}
                  {kvv.error ? <ErrorFold text={kvv.error} compact /> : null}
                </>
              );
            })()
          )}
        </section>
      )}
      {v.gpt_official && <GPTChecks verdict={v} finished={finished} />}
      {showTokenInflation && (
        <section className="result-card inflation-card">
          <div className="rc-head">
            <CardTitle
              title="Token 用量对比"
              label="Token 用量对比说明"
              text={tr(v.scoring_version === HUB_SCORING_VERSION_V15 ? USAGE_COMPARISON_NOTE : "用可见文本估算三轮对话的 Token 用量，与上游报告对比。分词方式、额外上下文、缓存读写和隐藏思考都可能影响差异。差值仅供核对用量，本项不计分。")}
            />
            <span className="rc-score">
              <span className="basis-chip">{tr("仅供参考，不计分")}</span>
            </span>
          </div>
          {!inflation ? (
            <ResultSkeleton label={loading ? tr("正在比较 Token 用量…") : tr("暂无结果")} />
          ) : inflation.method === "multiturn_conservation_v2" ? (
            <MultiTurnUsage usage={inflation} />
          ) : inflation.error && !(inflation.rounds?.length) ? (
            <ErrorFold text={inflation.error} />
          ) : (
            (() => {
              const explanation = tokenUsageReason(inflation, tr);
              const rounds = inflation.rounds ?? [];
              const hasHidden = rounds.some((row) => row.hidden_reasoning);
              return (
                <>
                  <div className="metric-line">
                    <span>{tr("连续 3 轮多轮对话")}</span>
                  </div>
                  {rounds.length > 0 && (
                    <div className="inflation-kpis">
                      <div>
                        <span>{tr("总输入差异")}</span>
                        <strong>
                          {fmtSignedPct(inflation.input_inflation_pct)}
                        </strong>
                        <small className="inflation-kpi-sub">
                          {tr("实报 {rep} / 估算 {est}", {
                            rep: inflation.total_reported_input.toLocaleString(),
                            est: inflation.total_estimated_input.toLocaleString(),
                          })}
                        </small>
                      </div>
                      <div>
                        <span>{tr("总输出差异")}</span>
                        <strong>
                          {fmtSignedPct(inflation.output_inflation_pct)}
                        </strong>
                        <small className="inflation-kpi-sub">
                          {tr("实报 {rep} / 估算 {est}", {
                            rep: inflation.total_reported_output.toLocaleString(),
                            est: inflation.total_estimated_output.toLocaleString(),
                          })}
                        </small>
                      </div>
                      {inflation.delta_input_inflation_pct != null && (
                        <div>
                          <span>{tr("增量输入差异")}</span>
                          <strong>
                            {fmtSignedPct(inflation.delta_input_inflation_pct)}
                          </strong>
                          <small className="inflation-kpi-sub">{tr("比较首末轮增量")}</small>
                        </div>
                      )}
                    </div>
                  )}
                  {explanation && <p className="muted">{explanation}</p>}
                  {inflation.error ? <ErrorFold text={inflation.error} compact /> : null}
                  {rounds.length > 0 && (
                    <>
                      <p className="inflation-scroll-hint">{tr("左右滑动查看完整表格")}</p>
                      <div className="table-wrap inflation-table-wrap">
                        <table className="cache-table inflation-table">
                          <thead>
                            <tr>
                              <th title={tr("连续 3 轮多轮对话，每轮在对应 token 区间内随机采样")}>{tr("Token 区间")}</th>
                              <th title={tr("按 DeepSeek 换算规则估算的累计发送 token")}>{tr("输入估算")}</th>
                              <th title={tr("上游返回的输入 token（含缓存读写）")}>{tr("上游输入")}</th>
                              <th title={tr("(上游输入 - 输入估算) ÷ 输入估算")}>{tr("输入差异")}</th>
                              <th title={tr("按 DeepSeek 换算规则估算的回复文本 token")}>{tr("输出估算")}</th>
                              <th title={tr("上游返回的输出 token")}>{tr("上游输出")}</th>
                              <th title={tr("(上游输出 - 输出估算) ÷ 输出估算")}>{tr("输出差异")}</th>
                            </tr>
                          </thead>
                          <tbody>
                            {rounds.map((row) => (
                              <tr key={row.index}>
                                <td>
                                  <span className="inflation-range-tag">
                                    <i>#{row.index}</i>
                                    {row.range}
                                  </span>
                                </td>
                                <td>{row.estimated_input.toLocaleString()}</td>
                                {row.error ? (
                                  <td colSpan={5} className="inflation-row-err">
                                    <span className="bad">{tr("请求失败")}</span>
                                    <span>{translateError(row.error, tr)}</span>
                                  </td>
                                ) : (
                                  <>
                                    <td
                                      title={
                                        row.cache_read || row.cache_write
                                          ? `cache_read=${row.cache_read ?? 0}, cache_write=${row.cache_write ?? 0}`
                                          : undefined
                                      }
                                    >
                                      {row.input_reported ? row.reported_input.toLocaleString() : "—"}
                                    </td>
                                    <td>
                                      <span
                                        className="inflation-pct is-pill"
                                        title={
                                          row.delta_input_inflation_pct != null
                                            ? `Δ ${fmtSignedPct(row.delta_input_inflation_pct)}`
                                            : undefined
                                        }
                                      >
                                        {fmtSignedPct(row.input_inflation_pct)}
                                      </span>
                                    </td>
                                    <td>{row.estimated_output.toLocaleString()}</td>
                                    <td
                                      title={
                                        row.hidden_reasoning && row.thinking_tokens
                                          ? `thinking_tokens=${row.thinking_tokens}`
                                          : undefined
                                      }
                                    >
                                      {row.output_reported ? row.reported_output.toLocaleString() : "—"}
                                    </td>
                                    <td>
                                      <span
                                        className="inflation-pct is-pill"
                                      >
                                        {fmtSignedPct(row.output_inflation_pct)}
                                      </span>
                                    </td>
                                  </>
                                )}
                              </tr>
                            ))}
                          </tbody>
                        </table>
                      </div>
                      {hasHidden && (
                        <p className="muted">
                          {tr("部分轮次的上游用量含未展示的隐藏思考 Token，表格保留上游报告值。")}
                        </p>
                      )}
                    </>
                  )}
                  <p className="muted inflation-formula">
                    {tr("估算口径：英文字符 ≈ 0.3 token、中文字符 ≈ 0.6 token（参考")}
                    {" "}
                    <a
                      href="https://api-docs.deepseek.com/zh-cn/quick_start/token_usage/"
                      target="_blank"
                      rel="noopener noreferrer"
                    >
                      {tr("DeepSeek 官方换算")}
                    </a>
                    {tr("，各模型实际分词方式可能不同）。")}
                  </p>
                  <Details label={tr("查看轮次原始计量")} value={inflation} />
                </>
              );
            })()
          )}
        </section>
      )}
      {v.force_cache && (
        <section className="result-card">
          <div className="rc-head">
            <h3>{tr("强制缓存检测")}</h3>
            <span className="rc-score">
              <ScoreShare verdict={scored} part="forcecache" finished={finished} />
            </span>
          </div>
          {(v14 || typeof v.force_cache.forced === "boolean") && (
            <div className="check-list">
              <span className="check-item">
                <i>{tr("无参数写缓存")}</i>
                <b className={v14 && typeof v.force_cache.forced !== "boolean" || v.force_cache.forced ? "no" : "ok"}>{v14 && typeof v.force_cache.forced !== "boolean" ? tr("验证失败") : v.force_cache.forced ? tr("会（强制）") : tr("不会")}</b>
              </span>
              {(v14 || typeof v.force_cache.tier_5m === "boolean") && (
                <span className="check-item">
                  <i>{tr("5 分钟档")}</i>
                  <b className={v.force_cache.tier_5m ? "ok" : "no"}>{v14 && typeof v.force_cache.tier_5m !== "boolean" ? tr("验证失败") : v.force_cache.tier_5m ? tr("生效") : tr("未生效")}</b>
                </span>
              )}
              {(v14 || typeof v.force_cache.tier_1h === "boolean") && (
                <span className="check-item">
                  <i>{tr("1 小时档")}</i>
                  <b className={v.force_cache.tier_1h ? "ok" : "no"}>{v14 && typeof v.force_cache.tier_1h !== "boolean" ? tr("验证失败") : v.force_cache.tier_1h ? tr("生效") : tr("未生效")}</b>
                </span>
              )}
            </div>
          )}
          {v.force_cache.conclusion ? <p className="muted">{trForceCacheConclusion(v.force_cache.conclusion, tr)}</p> : null}
          <div className="check-rows force-cache-rows">
            {(v.force_cache.steps??[]).map((s, index) => (
              <span key={s.key + "-" + index} className="check-row">
                <i>{tr(s.label) + " · " + (index % 2 === 0 ? tr("首写") : tr("重放"))}</i>
                <b>
                  input {s.input} · 5m {s.write_5m} · 1h {s.write_1h} · read {s.read}
                </b>
              </span>
            ))}
          </div>
          {v.force_cache.note ? <p className="muted">{tr(v.force_cache.note)}</p> : null}
          {v.force_cache.error ? <ErrorFold text={v.force_cache.error} /> : null}
        </section>
      )}
  </div>;
}
