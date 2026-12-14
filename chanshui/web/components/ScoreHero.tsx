"use client";
import type { CSSProperties, ReactNode } from "react";
import AnimatedNumber from "./AnimatedNumber";
import Hint from "./Hint";
import { DetectVerdict } from "../lib/api";
import { translateError } from "../lib/error-i18n";
import { channelChips, deepseekChannelChips, FingerprintState, hasSavedPartialHubScore, HUB_SCORING_VERSION_V13, HUB_SCORING_VERSION_V15, isHubV14, visibleHubV14Score, kimiChannelChips, reportVerdict, usesHubV12ProbeRules } from "../lib/report-view";
import { formatLocaleNumber, useI18n } from "../lib/i18n";
import { formatTokenTotal } from "../lib/token-usage";

const HEADLINE = {
  ok: "未发现掺水迹象",
  caution: "存在 {n} 处疑点",
  fake: "疑似掺水",
  unknown: "证据不足",
} as const;
const LEDE = {
  ok: "本次范围内指纹、注入和工具都没有异常。这不是型号证明。",
  caution: "总分只是加权平均，下面这些发现值得你再看一眼。",
  fake: "指纹在 99.9% 以上置信度下指向另一个模型，总分已扣掉指纹分。",
  unknown: "多项请求失败，分数只反映拿到的部分，建议重新检测后再看结论。",
} as const;
const SHOWN = 4;

function translateFindingVars(
  vars: Record<string, string | number> | undefined,
  tr: (source: string, vars?: Record<string, string | number>) => string,
): Record<string, string | number> | undefined {
  if (!vars) return vars;
  const out: Record<string, string | number> = {};
  for (const [key, value] of Object.entries(vars)) {
    if (typeof value === "string" && key !== "model") {
      out[key] = key === "detail" ? translateError(value, tr) : tr(value);
    } else {
      out[key] = value;
    }
  }
  return out;
}

// Verdict first, number second, evidence third: the score is a weighted
// average, so the headline says how far to trust it and the rows show where
// the points went.
export default function ScoreHero({
  verdict,
  fp,
  claude,
  loading,
  finished = false,
  videoScore = "",
}: {
  verdict: DetectVerdict;
  fp: FingerprintState;
  claude: boolean;
  loading: boolean;
  finished?: boolean;
  videoScore?: string;
}) {
  const { t: tr, lang, locale } = useI18n();
  const blocked = Boolean(verdict.blacklist);
  const hubV12 = !blocked && usesHubV12ProbeRules(verdict.scoring_version);
  const total = verdict.total;
  const usage = verdict.usage;
  const result = reportVerdict(verdict, fp);
  if (!total || !result) {
    if (!loading) return null;
    // ProbeTimeline is the single source of visible progress.
    return (
      <section className="result-card score-hero is-pending" aria-busy="true">
        <h2 className="sh-kicker">{tr("检测结论")}</h2>
        <p className="sh-lede">{tr("检测完成后在这里给出结论")}</p>
      </section>
    );
  }
  const v14 = isHubV14(verdict.scoring_version);
  const finalV14 = visibleHubV14Score(verdict.scoring_version, total.score, finished);
  const showDiagnostics = finalV14 && !blocked && verdict.scoring_version === HUB_SCORING_VERSION_V15;
  const channel = showDiagnostics && typeof verdict.channel?.score === "number" ? verdict.channel : null;
  const capability = showDiagnostics && typeof verdict.capability?.score === "number" ? verdict.capability : null;
  const partialScore = finished && hasSavedPartialHubScore(verdict.scoring_version, total.score, total.complete);
  const withVideo = (score: ReactNode) => videoScore
    ? <div className="hub-score-line">{score}<strong className="sh-chip hub-video-score">{videoScore}</strong></div> : score;
  if ((verdict.scoring_version === HUB_SCORING_VERSION_V13 || v14) && total.complete === true && finished &&
      total.score === null && total.parts.every(part => !part.applicable)) {
    return <section className="result-card score-hero">{withVideo(<h2>{tr("本次不计总分")}</h2>)}{v14 && <p>{tr("没有选择适用的计分项。")}</p>}</section>;
  }
  if (v14 && !finalV14 || total.score === null || (!finalV14 && !partialScore && (total.complete === false || total.parts.some(p => p.applicable && !p.known)))) {
    return <section className="result-card score-hero is-pending">
      {withVideo(<h2>{tr(v14 ? "本轮不公布最终分" : "总分尚未确认")}</h2>)}
      <p>{tr(v14 ? "已保存的逐项结果仍可查看。" : "仍有已选且适用的项目未完成或证据不足，请查看逐题明细；未知不当作通过。")}</p>
      <p className="muted">{hubV12 ? tr(total.reason) : total.reason}</p>
      <ul className="sh-parts">{total.parts.filter(p => p.applicable).map(p => (
        <li key={p.key} className="sh-part"><span>{tr(p.label)}</span><b>{p.known ? p.contribution + " / " + p.coefficient : tr(v14 ? "未完成验证" : "尚未确认")}</b></li>
      ))}</ul>
    </section>;
  }
  const real = result.findings.filter((item) => item.tone !== "note").length;
  const shown = blocked ? [] : result.findings.slice(0, SHOWN);
  const more = blocked ? 0 : result.findings.length - shown.length;
  const parts = (total.parts ?? []).filter((item) => item.applicable);
  const sectionSet = verdict.sections && verdict.sections.length > 0 ? new Set(verdict.sections) : null;
  const scopedAbilityOnly = Boolean(
    sectionSet &&
      !sectionSet.has("fingerprint") &&
      !sectionSet.has("injection") &&
      !sectionSet.has("tools") &&
      !sectionSet.has("thinking"),
  );
  const showClaudeChannel =
    !blocked && claude && (!sectionSet || sectionSet.has("thinking") || Boolean(verdict.thinking || verdict.claude_deep || verdict.force_cache));
  const chips = showClaudeChannel ? channelChips(verdict) : [];
  const dsChips = verdict.deepseek_official ? deepseekChannelChips(verdict) : [];
  const kimiChips = verdict.kimi_kvv ? kimiChannelChips(verdict) : [];
  const cheated = Boolean(verdict.anticheat?.detected || verdict.thinking?.sig_forged || verdict.thinking?.replay_confessed);
  const headlineText = blocked ? tr("名单判零、未发检测请求") : cheated
    ? tr("检测到针对性作假")
    : tr(HEADLINE[result.level], { n: Math.max(1, real) });
  let lede: string = LEDE[result.level];
  if (blocked) lede = "此地址命中上游项目列出的作假名单；本次未向该地址发送检测请求，0分来自名单规则。";
  else if (hubV12 && (cheated || result.level === "fake")) lede = "已记录回包异常。展开可查看依据，分数以报告中保存的结果为准。";
  else if (cheated) lede = "探针原始证据命中回放、伪造签名或查表特征，对应作假板块已按 0 分计入。";
  else if (showDiagnostics && result.level === "ok") lede = "本次仅汇总已检测项目，请结合逐项结果核实型号。";
  else if (result.level === "ok" && scopedAbilityOnly) lede = "本次仅检测识图与推理，未发现异常。这不是型号证明。";
  const scoreExplanation = blocked
    ? "本报告按上游名单规则判0分，不代表已执行各项探测；名单来源和原因保存在逐题明细。"
    : hubV12
      ? total.reason || "总分按本报告适用项目的分数汇总。展开项目可查看依据。"
      : "总分按各板块权重加权，没有适用的板块不占分，其余按比例补足到 100。指纹只在数字基线 99.9% 以上确认是别的模型时才扣分。知识截止日期与 Token 用量对比只展示，不计分。";
  const scoreMax = total.max || 100;
  const scoreRatio = Math.min(1, Math.max(0, total.score / scoreMax));
  const gaugeR = 58;
  const gaugeC = 2 * Math.PI * gaugeR;
  const gaugeArc = 0.75 * gaugeC;
  return (
    <section className="result-card score-hero" data-level={result.level} aria-labelledby="score-hero-title">
      <div className="sh-top">
        <h2 className="sh-kicker" id="score-hero-title">
          {tr("检测结论")}
          <Hint
            label="总分说明"
            text={scoreExplanation}
          />
        </h2>
      </div>
      <div className="sh-body">
        <div className="sh-gauge" data-gauge-tone={result.tone}>
          <svg className="sh-gauge-svg" viewBox="0 0 144 144" aria-hidden="true">
            <circle
              className="sh-arc-track"
              cx="72"
              cy="72"
              r={gaugeR}
              fill="none"
              strokeWidth="7"
              strokeLinecap="round"
              strokeDasharray={`${gaugeArc} ${gaugeC}`}
              transform="rotate(135 72 72)"
            />
            <circle
              className="sh-arc-ticks"
              cx="72"
              cy="72"
              r={49}
              fill="none"
              strokeWidth="1"
              strokeDasharray="1.5 6"
            />
            <circle
              className="sh-arc-fill"
              cx="72"
              cy="72"
              r={gaugeR}
              fill="none"
              strokeWidth="7"
              strokeLinecap="round"
              strokeDasharray={`${gaugeArc} ${gaugeC}`}
              strokeDashoffset={gaugeArc * (1 - scoreRatio)}
              transform="rotate(135 72 72)"
              style={{ opacity: total.score <= 0 ? 0 : 1 }}
            />
          </svg>
          <div className="sh-score">
            <strong className={"sh-number tone-" + result.tone}>
              <AnimatedNumber value={total.score} />
            </strong>
            <span className="sh-max">/ {scoreMax}</span>
          </div>
        </div>
        <div className="sh-summary">
          {withVideo(<p className="sh-headline">{finalV14 ? tr("检测已结束，本次得分 {n}/{max}", {n:total.score,max:scoreMax}) : partialScore ? tr("本次得分含未验证项") : headlineText}</p>)}
          {finalV14 && total.complete === false && <p className="sh-lede">{tr(showDiagnostics
            ? "请求失败或证据不足的计分项本次计 0 分。请在下方查看原因，已完成未通过的项目会单独标明。"
            : "本次已结束，以下项目未通过或验证失败；验证失败项本次计0，不代表已经证实能力不支持。")}</p>}{!partialScore && <>{!(finalV14 && total.complete === false) && <p className="sh-lede">{tr(lede)}</p>}<p className="muted">{tr(total.reason)}</p></>}
          {shown.length > 0 && (
            <ul className="sh-findings">
              {shown.map((item, index) => (
                <li key={index} data-tone={item.tone}>
                  {tr(item.text, translateFindingVars(item.vars, tr))}
                </li>
              ))}
              {more > 0 && (
                <li data-tone="note">{tr("另有 {n} 项，见下方各卡片", { n: more })}</li>
              )}
            </ul>
          )}
        </div>
      </div>
      {(channel || capability) && (
        <div className="sh-channel">
          {channel && <span className="sh-chip is-pill"><i>{tr("渠道表现")}</i><b>{channel.score} / {channel.max}</b></span>}
          {capability && <span className="sh-chip is-pill"><i>{tr("能力实测")}</i><b>{capability.score} / {capability.max}</b></span>}
          <p className="sh-hint">{tr(channel
            ? "渠道表现查看接口、指纹和识图连通情况。能力实测看推理和读图精度。仅供排查，不会改主站。"
            : "能力实测看推理和读图精度。仅供排查，不会改主站。")}</p>
          {capability?.low_alert && <p className="tone-warn">{tr("推理得分较低，数字指纹也未确认，请复测。")}</p>}
        </div>
      )}
      {parts.length > 0 && (
        <ul className="sh-parts">
          {parts.map((item, index) => {
            const ratio = item.coefficient > 0 ? Math.min(1, Math.max(0, item.contribution / item.coefficient)) : 0;
            const showContribution = finalV14 || item.known || (partialScore && item.key === "strictness");
            const state = !showContribution ? "none" : ratio >= 1 ? "full" : ratio >= 0.5 ? "half" : "low";
            return (
              <li
                className="sh-part"
                key={item.key}
                data-state={state}
                style={{ "--r": ratio, "--n": index } as CSSProperties}
              >
                <span>{tr(item.label)}</span>
                <b>{showContribution ? item.contribution + "/" + item.coefficient : "—"}</b>
                <i className="is-pill" aria-hidden="true" />
              </li>
            );
          })}
        </ul>
      )}
      {!v14 && usage && usage.total_tokens > 0 && (
        <div className="sh-usage" aria-label={tr("实测 token 消耗")}>
          <span className="sh-usage-label">
            {tr("实测消耗")}
            <Hint
              label={tr("实测消耗说明")}
              text={tr("统计本次检测向上游发出的全部请求（含自动重试）返回的 token 之和；输入已扣除缓存读写，避免重复计算。")}
            />
          </span>
          <strong className="sh-usage-total">
            {formatTokenTotal(usage.total_tokens, lang, locale)}
          </strong>
          <div className="sh-usage-breakdown">
            <span>
              {tr("输入")} <b>{formatLocaleNumber(usage.input_tokens, locale)}</b>
            </span>
            <span>
              {tr("输出")} <b>{formatLocaleNumber(usage.output_tokens, locale)}</b>
            </span>
            {usage.cache_read_tokens ? (
              <span>
                {tr("缓存读取")} <b>{formatLocaleNumber(usage.cache_read_tokens, locale)}</b>
              </span>
            ) : null}
            {usage.cache_write_tokens ? (
              <span>
                {tr("缓存写入")} <b>{formatLocaleNumber(usage.cache_write_tokens, locale)}</b>
              </span>
            ) : null}
            {usage.requests > 0 ? (
              <span className="sh-usage-req">{tr("{n} 次请求", { n: usage.requests })}</span>
            ) : null}
          </div>
        </div>
      )}
      {showClaudeChannel && (
        <div className="sh-channel">
          <span className="sh-channel-label">{tr("Claude 渠道")}</span>
          {chips.map((chip) => (
            <span className="sh-chip is-pill" key={chip.key} data-state={chip.state}>
              <i>{tr(chip.label)}</i>
              <b>{tr(chip.value)}</b>
            </span>
          ))}
          {!verdict.claude_deep && (
            <p className="sh-hint">{tr("勾选「Claude 深度体检」可得到现签、0 注入、ccmax 结论。")}</p>
          )}
        </div>
      )}
      {dsChips.length > 0 && (
        <div className="sh-channel">
          <span className="sh-channel-label">{tr("DeepSeek 渠道")}</span>
          {dsChips.map((chip) => (
            <span className="sh-chip is-pill" key={chip.key} data-state={chip.state}>
              <i>{tr(chip.label)}</i>
              <b>{tr(chip.value)}</b>
            </span>
          ))}
        </div>
      )}
      {kimiChips.length > 0 && (
        <div className="sh-channel">
          <span className="sh-channel-label">{tr("Kimi KVV")}</span>
          {kimiChips.map((chip) => (
            <span className="sh-chip is-pill" key={chip.key} data-state={chip.state}>
              <i>{tr(chip.label)}</i>
              <b>{tr(chip.value)}</b>
            </span>
          ))}
        </div>
      )}
    </section>
  );
}
