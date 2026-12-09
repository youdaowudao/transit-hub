"use client";
import { ReactNode } from "react";
import AnimatedNumber from "./AnimatedNumber";
import ResultSkeleton from "./ResultSkeleton";
import ConversationPanel, { trConvReason } from "./ConversationPanel";
import ErrorFold from "./ErrorFold";
import Hint from "./Hint";
import ScoreHero from "./ScoreHero";
import {
  effectiveClaudeDeepChecks,
  effectiveInjection,
  fingerprintState,
  formatSigAgeParts,
  HUB_SCORING_VERSION_V12,
  modelFamily,
  presentedTotal,
  probabilityVisible,
  thinkingHasFreshSignature,
  thinkingHasStaleSignature,
} from "../lib/report-view";
import { DeepSeekOfficialCheck, DetectVerdict, Probe, TokenInflationVerdict } from "../lib/api";
import { translateError } from "../lib/error-i18n";
import { formatLocaleDate, useI18n } from "../lib/i18n";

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
  if (check.skipped) return { label: "跳过", cls: "skip" };
  // A valid V12 fingerprint format without a matching snapshot is reference evidence.
  const fingerprintReference = scoringVersion === HUB_SCORING_VERSION_V12 && check.name === "system_fingerprint" && check.soft;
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

function inflationTone(value?: number | null): "good" | "warn" | "bad" | "muted" {
  if (typeof value !== "number" || !Number.isFinite(value)) return "muted";
  if (value >= 35) return "bad";
  if (value >= 20) return "warn";
  return "good";
}

function trInflationStatus(status: string | undefined, tr: Translator): { text: string; cls: string } {
  switch (status) {
    case "normal":
      return { text: tr("正常"), cls: "good" };
    case "elevated":
      return { text: tr("偏高"), cls: "warn" };
    case "inflated":
      return { text: tr("明显膨胀"), cls: "bad" };
    case "blocked":
      return { text: tr("已拦截"), cls: "bad" };
    default:
      return { text: tr("无法判断"), cls: "muted" };
  }
}

function trInflationReason(ti: TokenInflationVerdict, tr: Translator): string {
  const reason = ti.reason || "";
  if (!reason) return "";
  if (reason.startsWith("目标域名命中已确认针对本站作假规则")) {
    return trAntiCheatSummary(reason, tr);
  }
  const inPct = fmtSignedPct(ti.input_inflation_pct);
  const outPct = fmtSignedPct(ti.output_inflation_pct);
  if (ti.status === "inflated") {
    return tr("总输入 {inPct}，总输出 {outPct}；存在明显 token 膨胀（暂不计分）。", { inPct, outPct });
  }
  if (ti.status === "elevated") {
    return tr("总输入 {inPct}，总输出 {outPct}；部分区间高于估算参考（暂不计分）。", { inPct, outPct });
  }
  if (ti.status === "normal") {
    return tr("总输入 {inPct}，总输出 {outPct}；三档区间均在正常分词误差范围内（暂不计分）。", { inPct, outPct });
  }
  return tr(reason);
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
function ScoreShare({ verdict, part }: { verdict: DetectVerdict; part: string }) {
  const { t: tr, locale } = useI18n();
  const row = verdict.total?.parts?.find((item) => item.key === part && item.applicable);
  if (!row) return null;
 if(!row.known)return <b className="score-chip">{tr("尚未确认")}</b>;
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
  tr: Translator,
): string {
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
export default function HubSpecialCards({verdict:v,model,loading=false}:{verdict:DetectVerdict;model?:string;loading?:boolean}){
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
  const claude = (model || "").toLowerCase().startsWith("claude-");
  const deepseek = (model || "").toLowerCase().includes("deepseek");
  const kimi = modelFamily(model || "") === "kimi";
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
  const strictAnswered = strictChecks.filter((c) => !c.skipped).length;
  const strictPassed = strictChecks.filter((c) => c.pass && !c.skipped).length;
  const scored: DetectVerdict = v;
  const anticheat = v.anticheat;
  const sectionSet = v.sections && v.sections.length > 0 ? new Set(v.sections) : null;
  const wantSection = (id: string) => !sectionSet || sectionSet.has(id);
  const showFingerprint = false;
  const showInjection = false;
  const showThinking = false;
  const showStrictness = claude && strictChecks.length > 0;
  const showClaudeDeep = claude && Boolean(v.claude_deep);
  const showDeepSeekOfficial =
    Boolean(dso) ||
    (deepseek && (!sectionSet || sectionSet.has("deepseek_official")) && loading);
  const showKimiKVV =
    Boolean(kvv) ||
    (kimi && (!sectionSet || sectionSet.has("kimi_kvv")) && loading);
  const hasInflationProbe = Boolean(probes?.some((p) => p.id === "token_inflation"));
  const showTokenInflation =
    Boolean(inflation) ||
    (hasInflationProbe && loading) ||
    (Boolean(sectionSet?.has("token_inflation")) && loading);
  const showIntegrity = false;
  const showIdentityGroup =
    showFingerprint ||
    showInjection ||
    showIntegrity ||
    showThinking ||
    showStrictness ||
    showClaudeDeep ||
    showDeepSeekOfficial ||
    showKimiKVV ||
    showTokenInflation;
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
      {claude && strictChecks.length > 0 && (
        <section className="result-card">
          <div className="rc-head">
            <CardTitle
              title="协议校验"
              label="协议校验说明"
              text="向所选上游发送 17 项 Messages 协议检查。要求输出 0 token 时，上游按要求返回空内容并标明达到输出上限，或者按旧接口返回 HTTP 400，均通过。其他异常请求仍检查是否被拒绝，也会核查计数、响应格式和报错语言。上游不可用、限流、超时或证据不足时暂不判分。检查不修改主站。"
            />
            <span className="rc-score">
              <ScoreShare verdict={scored} part="strictness" />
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
                <b className={c.skipped ? "skip" : c.pass ? "ok" : "no"}>
                  {strictStatusLabel(c, tr)}
                </b>
              </span>
            ))}
          </div>
          {strictChecks.some((c) => Boolean(c.detail)) && (
            <Details
              label={tr("查看逐项依据")}
              value={strictChecks
                .filter((c) => Boolean(c.detail))
                .map((c) => `${tr(c.title || c.name)} [${strictStatusLabel(c, tr)}]: ${translateError(c.detail || "", tr)}`)
                .join("\n")}
            />
          )}
        </section>
      )}
      {claude && v.claude_deep && (() => {
        const deepChecks = effectiveClaudeDeepChecks(v);
        return (
        <section className="result-card">
          <div className="rc-head">
            <h3>{tr("Claude 深度体检")}</h3>
            <span className="rc-score">
              <ScoreShare verdict={scored} part="deep" />
            </span>
          </div>
          <div className="check-list">
            {deepChecks.map((c) => (
              <span key={c.name} className="check-item" title={c.detail ? translateError(c.detail, tr) : ""}>
                <i>{tr(c.title || c.name)}</i>
                <b className={c.skipped ? "skip" : c.pass ? "ok" : "no"}>
                  {c.skipped ? tr("跳过") : c.pass ? tr("通过") : tr("未通过")}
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
                .map((c) => `${tr(c.title || c.name)} [${c.skipped ? tr("跳过") : c.pass ? tr("通过") : tr("未通过")}]: ${translateError(c.detail || "", tr)}`)
                .join("\n")}
            />
          )}
          {v.claude_deep.error ? <ErrorFold text={v.claude_deep.error} /> : null}
        </section>
        );
      })()}
      {showDeepSeekOfficial && (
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
              <ScoreShare verdict={scored} part="deepseek_official" />
            </span>
          </div>
          {!dso ? (
            <ResultSkeleton label={loading ? tr("原厂通道鉴定中…") : tr("暂无结果")} />
          ) : dso.error && !(dso.checks?.length) ? (
            <ErrorFold text={dso.error} />
          ) : (
            (() => {
              const statusMeta =
                dso.status === "official"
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
                    {dso.hard_total > 0 && (
                      <>
                        <span>{tr("核心校验")}</span>
                        <b className={"score-chip" + (dso.hard_passed === 0 || dso.softland_detected ? " is-zero" : "")}>
                          {dso.hard_passed} / {dso.hard_total}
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
                  {dso.reason ? <p className="muted">{tr(dso.reason)}</p> : null}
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
      {showKimiKVV && (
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
              <ScoreShare verdict={scored} part="kimi_kvv" />
            </span>
          </div>
          {!kvv ? (
            <ResultSkeleton label={loading ? tr("Kimi KVV 校验中…") : tr("暂无结果")} />
          ) : kvv.error && !(kvv.checks?.length) ? (
            <ErrorFold text={kvv.error} />
          ) : (
            (() => {
              const statusMeta =
                kvv.status === "verified"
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
                kvv.vendor_mode === "official_1p"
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
                    {kvv.hard_total > 0 && (
                      <>
                        <span>{tr("核心校验")}</span>
                        <b className={"score-chip" + (kvv.hard_passed === 0 || kvv.softland_detected ? " is-zero" : "")}>
                          {kvv.hard_passed} / {kvv.hard_total}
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
                      const stateCls = c.skipped
                        ? "skip"
                        : c.pass
                          ? "ok"
                          : c.soft
                            ? "skip"
                            : "no";
                      const stateLabel = c.skipped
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
                  {kvv.reason ? <p className="muted">{translateError(kvv.reason, tr)}</p> : null}
                  {(kvv.checks ?? []).some((c) => Boolean(c.detail)) && (
                    <Details
                      label={tr("查看 KVV 校验明细")}
                      value={(kvv.checks ?? [])
                        .filter((c) => Boolean(c.detail))
                        .map((c) => {
                          const tag = c.skipped ? tr("跳过") : c.pass ? tr("通过") : c.soft ? tr("参考") : tr("未通过");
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
      {showTokenInflation && (
        <section className="result-card inflation-card">
          <div className="rc-head">
            <CardTitle
              title="Token 膨胀检测"
              label="Token 膨胀估算说明"
              text="按 DeepSeek 官方换算（英文字符 ≈ 0.3 token、中文字符 ≈ 0.6 token）估算连续 3 轮多轮对话（10–100 / 100–1000 / 1000–10000 区间）的输入输出 token，与上游实际返回的 usage 对比。不同分词器存在约 ±15% 正常误差，本板块暂不计分。"
            />
            <span className="rc-score">
              <span className="basis-chip">{tr("暂不计分")}</span>
            </span>
          </div>
          {!inflation ? (
            <ResultSkeleton label={loading ? tr("Token 膨胀检测中…") : tr("暂无结果")} />
          ) : inflation.error && !(inflation.rounds?.length) ? (
            <ErrorFold text={inflation.error} />
          ) : (
            (() => {
              const st = trInflationStatus(inflation.status, tr);
              const rounds = inflation.rounds ?? [];
              const hasHidden = rounds.some((row) => row.hidden_reasoning);
              return (
                <>
                  <div className="metric-line">
                    <strong className={st.cls}>{st.text}</strong>
                    <span>{tr("连续 3 轮多轮对话")}</span>
                  </div>
                  {rounds.length > 0 && (
                    <div className="inflation-kpis">
                      <div>
                        <span>{tr("总输入膨胀")}</span>
                        <strong className={inflationTone(inflation.input_inflation_pct)}>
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
                        <span>{tr("总输出膨胀")}</span>
                        <strong className={inflationTone(inflation.output_inflation_pct)}>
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
                          <span>{tr("增量输入膨胀")}</span>
                          <strong className={inflationTone(inflation.delta_input_inflation_pct)}>
                            {fmtSignedPct(inflation.delta_input_inflation_pct)}
                          </strong>
                          <small className="inflation-kpi-sub">{tr("剔除固定系统提示偏移")}</small>
                        </div>
                      )}
                    </div>
                  )}
                  {inflation.reason ? <p className="muted">{trInflationReason(inflation, tr)}</p> : null}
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
                              <th title={tr("(上游输入 - 输入估算) ÷ 输入估算")}>{tr("输入膨胀")}</th>
                              <th title={tr("按 DeepSeek 换算规则估算的回复文本 token")}>{tr("输出估算")}</th>
                              <th title={tr("上游返回的输出 token")}>{tr("上游输出")}</th>
                              <th title={tr("(上游输出 - 输出估算) ÷ 输出估算")}>{tr("输出膨胀")}</th>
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
                                        className={
                                          "inflation-pct is-pill is-" + inflationTone(row.input_inflation_pct)
                                        }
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
                                        className={
                                          "inflation-pct is-pill is-" + inflationTone(row.output_inflation_pct)
                                        }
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
                          {tr("部分轮次上游计入了未展示的隐藏思考 token，已在状态判定中剔除以免误报。")}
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
                    {tr("，不同分词器约有 ±15% 误差）。")}
                  </p>
                  <Details label={tr("查看轮次原始计量")} value={inflation} />
                </>
              );
            })()
          )}
        </section>
      )}
      {claude && v.force_cache && (
        <section className="result-card">
          <div className="rc-head">
            <h3>{tr("强制缓存检测")}</h3>
            <span className="rc-score">
              <ScoreShare verdict={scored} part="forcecache" />
            </span>
          </div>
          {typeof v.force_cache.forced === "boolean" && (
            <div className="check-list">
              <span className="check-item">
                <i>{tr("无参数写缓存")}</i>
                <b className={v.force_cache.forced ? "no" : "ok"}>{v.force_cache.forced ? tr("会（强制）") : tr("不会")}</b>
              </span>
              {typeof v.force_cache.tier_5m === "boolean" && (
                <span className="check-item">
                  <i>{tr("5 分钟档")}</i>
                  <b className={v.force_cache.tier_5m ? "ok" : "no"}>{v.force_cache.tier_5m ? tr("生效") : tr("未生效")}</b>
                </span>
              )}
              {typeof v.force_cache.tier_1h === "boolean" && (
                <span className="check-item">
                  <i>{tr("1 小时档")}</i>
                  <b className={v.force_cache.tier_1h ? "ok" : "no"}>{v.force_cache.tier_1h ? tr("生效") : tr("未生效")}</b>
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
