"use client";
import { boundaryReviewText } from "@/lib/knowledge-dates";
import { useRef, type ReactNode } from "react";
import { cacheToken as formatCacheToken, cacheRate as formatCacheRate, capabilityLabel, cacheRoundInput, cacheSampleHitRate, cacheValidationReason, CacheTransitionNote } from "@/components/ProbeEvidence";
import AnimatedNumber from "@/components/AnimatedNumber";
import ResultSkeleton from "@/components/ResultSkeleton";
import ErrorFold from "@/components/ErrorFold";
import Hint from "@/components/Hint";
import { canonModel, fingerprintState, presentedTotal, probabilityVisible, hasUnconfirmedIQ, usesHubV12ProbeRules, isVerifiedHubScoringVersion, isHubV14, HUB_SCORING_VERSION_V15 } from "@/lib/report-view";
import { DetectVerdict } from "@/lib/api";
import { useI18n } from "@/lib/i18n";
function ScoreShare({ verdict, part, preserve = false }: { verdict: DetectVerdict; part: string; preserve?: boolean }) {
  const { t: tr } = useI18n();
  const row = verdict.total?.parts?.find((item) => item.key === part && item.applicable);
  if (!row) return null;
  if (preserve && !row.known && !(isHubV14(verdict.scoring_version) && typeof verdict.total?.score==="number")) return <b className="score-chip">{tr(isHubV14(verdict.scoring_version) ? "未完成验证" : "尚未确认")}</b>;
  return (
    <b className={"score-chip" + (row.contribution === 0 ? " is-zero" : "")} title={tr("计入总分 / 系数")}>
      {row.contribution}/{row.coefficient}
    </b>
  );
}
function CardTitle({ title, label, text }: { title: string; label?: string; text?: string }) {
  const { t: tr } = useI18n();
  return (
    <div className="rc-title">
      <h3>{tr(title)}</h3>
      {text ? <Hint label={label || title} text={text} /> : null}
    </div>
  );
}
function Details({ label, value, children }: { label: string; value: unknown; children?: ReactNode }) {
  const { t: tr } = useI18n();
  return (
    <details className="fold">
      <summary>{tr(label)}</summary>
      {children}
      <pre>
        {typeof value === "string"
          ? value || tr("未回传")
          : JSON.stringify(value, null, 2)}
      </pre>
    </details>
  );
}


function candidatePercent(value?: number | null, numeric = true) {
  if (typeof value !== "number" || !Number.isFinite(value)) return "—";
  if (value > 0 && value < .001) return "<0.1%";
  if (value > .999 && value < 1) return ">99.9%";
  const label = (value * 100).toFixed(1) + "%";
  // The decision compares unrounded probabilities. Keep a near miss below the cutoff.
  if (numeric && value < .9 && label === "90.0%") return "<90%";
  if (numeric && value < .999 && label === "99.9%") return "<99.9%";
  return label;
}

const candidateScope = "百分比只比较 Dubias 库内候选，不能单独验明型号。结果不一致时请换时段复测。";
function FingerprintGroups({ f, model }: { f: NonNullable<DetectVerdict["fingerprint"]>; model?: string }) {
  const { t: tr } = useI18n();
  const numeric = f.basis !== "behavioral";
  const state = f.match_state === "match" ? "数字指纹吻合" : f.match_state === "mismatch" ? "数字指纹明显偏离"
    : f.match_state === "unavailable" ? "无独立参考，不计分" : "型号未确认";
  const notes = (f.note || "").replace(candidateScope, "").trim().split(/(?<=。)\s+/).map(line => {
    const rank = line.match(/^展示第 (\d+) 组的原排名和概率，这是有效组中首选概率最低的一组。$/);
    if (rank) return tr("展示第 {n} 组的原排名和概率，这是有效组中首选概率最低的一组。", {n:rank[1]});
    const rest = line.match(/^另有 (\d+) 条有效样本不足一组，未参与排名。$/);
    if (rest) return tr("另有 {n} 条有效样本不足一组，未参与排名。", {n:rest[1]});
    return tr(line);
  });
  return <>
    <div className="model-claim">
      <p><span>{tr("所选型号")}</span><b>{model || tr("未填写")}</b></p>
      {numeric && <p><span>{tr("首选候选")}</span><b>{f.top_display || f.top_model || tr("暂无有效排名")}</b></p>}
    </div>
    <p className="basis-line"><span className="basis-chip">{tr(state)}</span></p>
    {f.error && <ErrorFold text={f.error} />}
    {numeric && <>
      <p className="muted">{tr("有效样本 {a} / {b}", {a:f.used_outputs, b:f.sample_limit ?? 9})}
        {typeof f.requests === "number" && tr(" · 请求 {n} / 10", {n:f.requests})}</p>
      {f.results?.slice(0, 3).map(candidate => <div className="candidate" key={candidate.model}>
        <div><span>{candidate.display || candidate.model}</span><b>{candidatePercent(candidate.probability)}</b></div>
        <div className="prob-bar"><div style={{transform:"scaleX(" + candidate.probability + ")"}} /></div>
      </div>)}
      {Boolean(f.groups?.length) && <div className="table-wrap"><table>
        <thead><tr><th>{tr("分组")}</th><th>{tr("首选候选")}</th><th>{tr("候选内概率")}</th></tr></thead>
        <tbody>{f.groups?.map((group,i) => <tr key={i}>
          <td>{tr("第 {n} 组", {n:i+1})}</td>
          <td>{group.valid ? group.top_model : tr("暂无有效排名")}</td>
          <td>{group.valid ? candidatePercent(group.top_prob) : "—"}</td>
        </tr>)}</tbody>
      </table></div>}
    </>}
    <p className="muted">{notes.join(" ")}</p>
    {numeric && <p className="muted">{tr(candidateScope)}</p>}
    {(f.behavioral_top3?.length || f.behavior_note) ? <>
      <h4>{tr("行为参考")}</h4>
      <p className="muted">{tr("行为相似度只供参考，不参与数字排名和计分。")}</p>
      {f.behavioral_top3?.map(row => <p key={row.modelId}>{row.displayName || row.modelId} · {tr("相似度")} {candidatePercent(row.similarity, false)}</p>)}
      {f.behavior_note && f.behavior_note !== "行为相似度只供参考，不参与数字排名和计分。" && <p className="muted">{tr(f.behavior_note)}</p>}
    </> : null}
    {f.evidence?.length ? <Details label={tr("数字挑战原始证据")} value={f.evidence} /> : null}
  </>;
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
  return { text: tr("不知道"), cls: "warn" };
}

function knowledgeLabel(k: { label?: string; cutoff?: string; correct?: number; total?: number }, tr: (source: string, vars?: Record<string, string | number>) => string) {
  if (k.label) return tr(k.label);
  if (k.cutoff && /^\d{4}-\d{2}$/.test(k.cutoff)) return tr("旧报告自报 {cutoff}", { cutoff: k.cutoff });
  if (k.cutoff && k.total) return tr("知识≈{cutoff}（{a}/{b}）", { cutoff: k.cutoff, a: k.correct ?? 0, b: k.total });
  if (k.cutoff) return tr("知识≈{cutoff}", { cutoff: k.cutoff });
  return tr("知识≈未知");
}
export default function ResultCards({
  verdict: v,
  model,
  loading = false,
  showCache = false,
  savedScore = false, preserveTotalScore = false,hideTotal=false, totalLabel = "", questions, sectionContent, questionExtra, onQuestionOpen, collapseVision = false, video, questionTail, knowledgeExtra,
  injectionNote, injectionDetail, knowledgeAskLimit, showThinking,
}: {
  verdict: DetectVerdict;
  model?: string;
  loading?: boolean;
  showCache?: boolean;
  showThinking?: boolean;
  savedScore?: boolean;hideTotal?:boolean;
  preserveTotalScore?: boolean;
  totalLabel?: string;
  questions?: Partial<Record<string, ReactNode>>;
  sectionContent?: Partial<Record<string, ReactNode>>;
  questionExtra?: (id:string) => ReactNode;
  onQuestionOpen?: (id:string) => void;
  collapseVision?: boolean;
  video?: ReactNode;
  questionTail?: ReactNode;
  knowledgeExtra?: (id:string)=>ReactNode;
  injectionNote?: string;
  injectionDetail?: ReactNode;
  knowledgeAskLimit?: 10 | 16;
}) {
  const { t: tr } = useI18n();
  const a = v.injection,
    f = v.fingerprint,
    t = v.thinking,
    q = v.iq;
  // v0.1.27/28 落库的报告里 signals/asks 可能是 null（后端 nil 切片），
  // 旧报告不会被重写，所以前端必须兜底。
  const knowledge = v.knowledge;
  const eventList = useRef<HTMLUListElement>(null);
  const eventRows = [...(knowledge?.rows ?? [])].sort((a, b) =>
    (a.happened_at || a.quarter || '\uffff').localeCompare(b.happened_at || b.quarter || '\uffff'));
  const review = knowledge?.boundary_review;
  const legacyUnknownPair = review?.status === "two_unknown" && review.method !== "cross_year";
  const crossYearEstimate = review?.method === "cross_year" && knowledge?.status === "estimated" && review.status === "two_unknown";
  const preliminaryRange = review?.method === "cross_year" && review.status === "unconfirmed" && review.from && review.to;
  const reviewedIds = [review?.anchor_id, review?.check_id].filter(Boolean);
  const reviewedRows = review && review.status !== "not_needed" && review.reason !== "retry_pending"
    ? eventRows.filter(row => reviewedIds.includes(row.id)) : [];
  function openReviewedEvents() {
    const details = Array.from(eventList.current?.querySelectorAll<HTMLDetailsElement>(".knowledge-answer") ?? [])
      .filter(row => reviewedRows.some(event => event.id === row.dataset.itemId));
    for (const row of details) row.open = true;
    details[0]?.querySelector("summary")?.focus({ preventScroll: true });
    details[0]?.scrollIntoView?.({ block: "nearest" });
  }
  const vision = v.vision;
  const showVision = sectionContent?.vision !== null && Boolean(vision || loading || questions?.vision || sectionContent?.vision);
  const visionOpen = useRef(false);
  const integrity = v.integrity;
  const claude = (model || "").toLowerCase().startsWith("claude-");
  const cache = v.cache;
  const v14 = isHubV14(v.scoring_version);
  const verifiedHub = isVerifiedHubScoringVersion(v.scoring_version);
  const unconfirmedIQ = hasUnconfirmedIQ(v);
  const cacheSamples = cache?.samples ?? [];
  const thirdCache = cacheSamples.length ? cacheSamples[cacheSamples.length - 1] : undefined;
  const previousCache = cacheSamples.length > 1 ? cacheSamples[cacheSamples.length - 2] : undefined;
  const thirdTotal = cacheRoundInput(thirdCache);
  const lastHitRate = cacheSampleHitRate(thirdCache);
  const reportedReads = cacheSamples.filter(
    (row) => row.read_reported !== false && !row.error,
  ).length;
  const readOnlyCache =
    cacheSamples.length > 1 &&
    cacheSamples.every((row) => row.write_reported === false && !row.error) &&
    reportedReads >= 2;
  const readOnlyReference = readOnlyCache
    ? cacheSamples.slice(0, -1).reverse().find(row => row.read_reported !== false && Number.isFinite(row.read))
    : undefined;
  const previousCacheTotal = readOnlyCache ? readOnlyReference?.read
    : previousCache && !previousCache.error && previousCache.read_reported !== false && previousCache.write_reported !== false
      ? previousCache.read + previousCache.write
      : undefined;
  const cacheToken = formatCacheToken;
  const cacheRate = formatCacheRate;
  const behavioral = f?.basis === "behavioral";
  const v15 = v.scoring_version === HUB_SCORING_VERSION_V15;
  const sampleLimit =
    f?.sample_limit ?? (f?.confidence_reached === undefined ? 3 : 10);
  const fpState =
    v15 || !f || f.error
      ? "match"
      : fingerprintState(model || "", f.family || "", f.top_model || "", {
          behavioral,
          numericEvidence: f.basis === "numeric" && Number.isInteger(f.used_outputs) && f.used_outputs > 0,
          lowConfidence: f.low_confidence,
          prob: f.top_prob,
        });
  const diluted = fpState === "fake";
  const suspicious = fpState === "suspicious";
  const unconfirmed = fpState === "unconfirmed" && f?.basis === "numeric" &&
    Number.isInteger(f.used_outputs) && f.used_outputs > 0;
  const astraUnconfirmed = unconfirmed && canonModel(model || "") === "gpt6astra";
  const unknownCache = verifiedHub && v.total?.parts.some(part => part.key === 'cache' && part.applicable && !part.known);
  const scored: DetectVerdict = v;
  const score = scored.total?.score;
  const totalText = totalLabel || (score === null ? tr("总分尚未确认") : "");
  return (
    <div
      className={"results " + (loading ? "results-loading" : "results-settled")}
    >
      {!hideTotal && scored.total && (
        <section className="result-card total-card">
          <div className="rc-head">
            <h3>{tr("总分")}</h3>
            <b className="score-chip">{totalText || `${score} / 100`}</b>
          </div>
          <div className="metric-line">
            <strong className={typeof score !== 'number' ? undefined : score >= 90 ? "good" : score >= 60 ? "score-mid" : "bad"}>
              {totalText || (typeof score === 'number' && <AnimatedNumber value={score} />)}
            </strong>
            {!totalText && <span>/ 100</span>}
          </div>
          {totalText && <p className="muted">{totalText === '本次不计总分' ? '本次没有自动计分项，请展开题目人工查看。' : (unknownCache || score === null && unconfirmedIQ) && scored.total.reason ? scored.total.reason : '仍有计分项未确认，请查看对应题目；未知不当0分。'}</p>}
          {!totalText && typeof score === 'number' && unknownCache && scored.total.reason && <p className="muted">{scored.total.reason}</p>}
          <div className="integrity-signals">
            {scored.total.parts.filter((item) => item.applicable).map((item) => (
              <div className="integrity-signal" key={item.key}>
                <span>{tr(item.label)}</span>
                <b className={verifiedHub && item.key === 'cache' && !item.known ? undefined : item.contribution === item.coefficient ? "good" : "bad"}>
                  {(savedScore || unconfirmedIQ && item.key === 'iq' || verifiedHub && item.key === 'cache') && !item.known ? tr("尚未确认") : `${item.contribution}/${item.coefficient}`}
                </b>
              </div>
            ))}
          </div>
        </section>
      )}
      <section className={"result-card is-half" + (diluted ? " fingerprint-bad" : "")}>
        <div className="rc-head">
          <CardTitle title={tr("模型指纹归因")} label={tr("指纹归因说明")} text={unconfirmed ? tr("数字指纹只在现有参考之间比较。这两款暂时分不开，当前无法确认具体型号。") : f?.note} />
          <span className="rc-score">
            <ScoreShare preserve={savedScore} verdict={scored} part="fingerprint" />
            <span className="card-number">01</span>
          </span>
        </div>
        {(diluted || suspicious) && (
          <div className={"fake-seal" + (suspicious ? " suspicious" : "")} aria-hidden="true">
            <span>{tr(diluted ? "假" : "可疑")}</span>
          </div>
        )}
        {usesHubV12ProbeRules(v.scoring_version) && !v.blacklist && f?.basis === "numeric" &&
          <p className="muted">{tr("新版四项异常判定只使用完整的非流式 Messages 回包。其他回包仍可用原指纹归因查看。")}</p>}
        {sectionContent?.fingerprint !== undefined ? sectionContent.fingerprint : !f ? (
          <ResultSkeleton label={loading ? tr("指纹检测中…") : tr("暂无结果")} />
        ) : v15 ? (
          <FingerprintGroups f={f} model={model} />
        ) : (
          <>
            {f.error ? (
              <ErrorFold text={f.error} />
            ) : (
              <>
                <div className="model-claim">
                  <p>
                    <span>{tr("声称")}</span>
                    <b>{model || tr("未填写")}</b>
                  </p>
                  <p>
                    <span>{tr("实际")}</span>
                    <b className={diluted ? "bad" : suspicious ? "warn" : ""}>
                      {unconfirmed ? tr(astraUnconfirmed ? "Astra 未验明" : "型号未确认") : f.top_display || f.top_model || f.family_name || tr("未归因")}
                    </b>
                  </p>
                  {unconfirmed && <p>
                    <span>{tr("最接近的候选")}</span>
                    <b>{f.top_display || f.top_model}</b>
                  </p>}
                </div>
                {unconfirmed && <p className="muted">{tr(astraUnconfirmed ? "数字指纹接近 GPT-6 Astra 或 GPT-6.1 Sol，无法排除 GPT-6.1 Sol。" : "数字指纹接近 GPT-6 Astra 或 GPT-6.1 Sol。")}</p>}
                <p className="basis-line">
                  <span className={"basis-chip" + (behavioral ? " behavioral" : "")}>
                    {behavioral ? tr("行为归因") : tr("数字归因")}
                  </span>
                  <span className="muted">
                    {behavioral
                      ? tr("数字库没有该家族，已用行为库 {n} 个候选直接比对。", {
                          n: f.behavioral_total ?? 34,
                        })
                      : tr("按数字基线候选比较。")}
                    {f.low_confidence ? " " + tr("证据不足，不判掺水。") : ""}
                  </span>
                </p>
                <div className="metric-line">
                  <strong className={diluted ? "bad family-title" : suspicious ? "warn family-title" : "family-title"}>
                    {f.family_name || f.family}
                  </strong>
                  <span>
                    {behavioral
                      ? tr("行为相似度 {n}%", {
                          n: ((f.top_similarity ?? f.top_prob ?? 0) * 100).toFixed(1),
                        })
                      : tr("家族概率 {n}%", {
                          n: (f.family_prob * 100).toFixed(1),
                        })}
                  </span>
                </div>
                {f.results
                  ?.filter((r) => probabilityVisible(r.probability))
                  .slice(0, 3)
                  .map((r) => (
                    <div className="candidate" key={r.model}>
                      <div>
                        <span>{r.display || r.model}</span>
                        <b>{(r.probability * 100).toFixed(1)}%</b>
                      </div>
                      <div className="prob-bar">
                        <div
                          style={{ transform: "scaleX(" + r.probability + ")" }}
                        />
                      </div>
                    </div>
                  ))}
                <p className="muted">
                  {behavioral
                    ? tr("行为探针 3 个 · 相似度按 6 维特征比对")
                    : <>
                        {tr("有效样本 {a} / {b}", {
                          a: f.used_outputs,
                          b: sampleLimit,
                        })}
                        {typeof f.requests === "number"
                          ? tr(" · 请求 {n} / 10", { n: f.requests })
                          : ""}
                      </>}
                </p>
                {!behavioral &&
                  f.confidence_reached === true &&
                  (f.used_outputs ?? 0) < sampleLimit && (
                    <p className="muted">
                      {tr("顶部概率达到 90%，已提前停止采样。")}
                    </p>
                  )}
                {!behavioral &&
                  f.confidence_reached === false &&
                  (f.used_outputs ?? 0) >= sampleLimit && (
                    <p className="muted">
                      {tr("已取满 {n} 个样本，顶部概率未达到 90%。", {
                        n: sampleLimit,
                      })}
                    </p>
                  )}
                {!behavioral && f.behavioral_top3 && (
                  <Details
                    label={tr("行为相似候选（探索性参考）")}
                    value={{
                      candidates: f.behavioral_top3,
                      note: f.behavior_note,
                    }}
                  />
                )}
              </>
            )}
            {!behavioral && f.evidence?.length ? (
              <Details label={tr("数字挑战原始证据")} value={f.evidence} />
            ) : null}
          </>
        )}
      {questions?.fingerprint}
      </section>
      <section className="result-card is-half">
        <div className="rc-head">
          <CardTitle title={tr("注入大小")} label={tr("注入估计说明")} text={injectionNote ?? a?.note} />
          <span className="rc-score">
            <ScoreShare preserve={savedScore} verdict={scored} part="injection" />
            <span className="card-number">02</span>
          </span>
        </div>
        {sectionContent?.injection !== undefined ? <>{sectionContent.injection}{injectionDetail}</> : !a ? (
          <ResultSkeleton label={loading ? tr("采样中…") : tr("暂无结果")} />
        ) : a.error ? (
          <><ErrorFold text={a.error} />{injectionDetail}</>
        ) : (
          <>
            <div className="metric-line">
              <strong>
                ≈ {a.inj == null ? "—" : <AnimatedNumber value={a.inj} />}
              </strong>
              <span>{tr("token / 请求")}</span>
              <b className="score-chip">
                {a.score == null ? tr("待定") : a.score + " / 10"}
              </b>
            </div>
            <div className="mini-stats">
              <span>
                {tr("斜率")} <b>{a.slope?.toFixed(3) ?? "—"}</b>
              </span>
              <span>
                {tr("复用采样")} <b>{tr("{n} 次", { n: (a.points ?? []).length })}</b>
              </span>
              {(a.points ?? []).length > 2 && a.max_residual != null && (
                <span>
                  {tr("最大残差")} <b>{a.max_residual.toFixed(1)}</b>
                </span>
              )}
            </div>
            {!a.reliable && <p className="muted">{a.note}</p>}
            {injectionDetail ?? <details className="fold">
              <summary>{tr("采样明细与评分标准")}</summary>
              <div className="table-wrap">
                <table>
                  <thead>
                    <tr>
                      <th>{tr("轮次")}</th>
                      <th>{tr("样本字符")}</th>
                      <th>{tr("输入")}</th>
                      <th>{tr("合计")}</th>
                    </tr>
                  </thead>
                  <tbody>
                    {a.points.map((p, index) => (
                      <tr key={p.round || p.n}>
                        {[
                          p.round || index + 1, p.n, p.input, p.total,
                        ].map((n, i) => (
                          <td key={i} title={JSON.stringify(p)}>
                            {n}
                          </td>
                        ))}
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
              {a.round_overhead != null && (
                <p className="muted">{tr("每轮新增包装修正 {n} token", { n: a.round_overhead.toFixed(2) })}</p>
              )}
              <p className="muted">
                {tr("<50：10分 · 50～1000：8分 · 1001～3000：6分 · 3001～6000：4分 · 6001～10000：2分 · >10000：0分")}
              </p>
            </details>}
            <Details
              label={
                a.probe
                  ? tr("SSE 与缓存头诊断（不计分）")
                  : tr("缓存头诊断（不增加请求）")
              }
              value={{ ...a.probe, cache_header: a.cache_header }}
            />
          </>
        )}
      {questions?.injection}
      </section>
      {!v.total && integrity && (
        <section className="result-card integrity-card">
          <div className="rc-head">
            <CardTitle title={tr("接口完整性")} label={tr("接口完整性说明")} text={tr("只评价协议和证据链，不代表模型智力。未支持或缺字段会降低覆盖率，不会伪判为失败。")} />
            <span className="card-number">API</span>
          </div>
          <div className="metric-line">
            <strong className={integrity.score == null ? "warn" : "good"}>
              {integrity.score == null ? "—" : <AnimatedNumber value={integrity.score} />}
            </strong>
            <span>/ 100</span>
            <b className="score-chip">{tr("覆盖 {n}%", { n: integrity.coverage.toFixed(0) })}</b>
          </div>
          <p className="muted">{tr(integrity.reason || "")}</p>
          <div className="integrity-signals">
            {integrity.signals.filter(s => s.applicable).map(signal => (
              <div className="integrity-signal" key={signal.key}>
                <span>{tr(signal.label)}</span>
                <b className={!signal.known ? "warn" : signal.points && signal.points > 0 ? "good" : "bad"}>
                  {!signal.known ? tr("未验证") : signal.points && signal.max_points > 1 ? `${signal.points}/${signal.max_points}` : signal.points ? tr("通过") : tr("未通过")}
                </b>
              </div>
            ))}
          </div>
        </section>
      )}
      {(showThinking ?? claude) && (
        <section className="result-card">
          <div className="rc-head">
            <h3>{tr("思维链回传")}</h3>
            <span className="rc-score">
              <ScoreShare preserve={savedScore} verdict={scored} part="thinking" />
              <span className="card-number">03</span>
            </span>
          </div>
          {sectionContent?.thinking !== undefined ? sectionContent.thinking : !t ? (
            <ResultSkeleton label={loading ? tr("等待思维链…") : tr("暂无结果")} />
          ) : t.error || t.err ? (
            <ErrorFold text={t.error || t.err || ""} />
          ) : (
            <>
              <div className="metric-line">
                <strong className={(t.summary_score ?? (t.think_len > 0 ? 5 : 0)) === 5 ? "good" : "warn"}>
                  {(t.summary_score ?? (t.think_len > 0 ? 5 : 0))} / 5
                </strong>
              </div>
              <Details label={tr("查看思维链全文")} value={t.thinking_text} />
              <Details label={tr("探针回答")} value={t.answer} />
            </>
          )}
        {questions?.thinking}
      </section>
      )}
      <section className="result-card knowledge-card">
        <div className="rc-head">
          <h3>{tr(review?.method === "model_group" ? "知识检测按型号核对" : "知识截止日期")}</h3>
          <span className="card-number">{tr("说明")}</span>
        </div>
        {sectionContent?.knowledge !== undefined ? sectionContent.knowledge : !knowledge ? (
          <ResultSkeleton label={loading ? tr("知识截止探针中…") : tr("暂无结果")} />
        ) : knowledge.error && !eventRows.length ? (
          <ErrorFold text={knowledge.error} />
        ) : (
          <>
            <div className="metric-line">
              <strong className={review?.method === "model_group" ? knowledge.status === "matched" && review.reason !== "retry_pending" ? "good" : "warn" : knowledge.correct && !legacyUnknownPair ? "good" : "warn"}>
                {legacyUnknownPair ? tr("两道事件均回答不知道") : knowledgeLabel(knowledge, tr)}
              </strong>
              <span>{tr("客观事件")}</span>
            </div>
            <p className="muted">{tr(knowledge.reason || "")}</p>
            {knowledge.guessed?.map(row => <p key={row.id} className="muted">{row.happened_at} {row.event} 答对了，但 30 天内没有另一类事件也答对，可能是蒙对的，没有用来估计范围。</p>)}
            {knowledge.error && <ErrorFold text={knowledge.error} />}
            {preliminaryRange && <p className="knowledge-note">{review.to} 之后 30 天内缺少第二道明确回答「不知道」的题，{v14 ? "本次未能推定日期范围。" : "日期范围尚未确认。"}</p>}
            {review && (!preliminaryRange || review.reason === "limit") && review.status !== "not_needed" && review.reason !== "retry_pending" && reviewedRows.length === 0 && <p className="knowledge-note">{boundaryReviewText(review.reason, review.method, knowledgeAskLimit)}</p>}
            {reviewedRows.length > 0 && <div>
              <p className="knowledge-note">
                {tr("用于核查日期边界的事件")} · {reviewedRows.map(row => `${row.happened_at || row.quarter} ${row.event}`).join("；")}
              </p>
              <p className="muted">{legacyUnknownPair ? tr("已收到两道题的回答，现有结果还不能确定知识日期边界。") : boundaryReviewText(review?.reason || "", review?.method, knowledgeAskLimit)}</p>
              <button type="button" className="btn-secondary" onClick={openReviewedEvents}>
                {reviewedRows.length === 2 ? tr("查看这两道题的回答") : tr("查看这道题的回答")}
              </button>
              <p className="muted">{tr("展开已保存的题目和回答，不重新提问或修改主站。")}</p>
            </div>}
            {knowledge.web_suspect && <p className="knowledge-note">{tr(knowledge.web_suspect)}</p>}
            {knowledge.gap_note && <p className="knowledge-note">{tr(knowledge.gap_note)}</p>}
            {eventRows.length > 0 && (
              <ul className="knowledge-ladder" ref={eventList}>
                {eventRows.map(row => {
                  const mark = knowledgeMark(row, tr);
                  if (review?.method === "model_group" && row.kind === "know") mark.text = tr("答对");
                  const needsReview = reviewedRows.includes(row);
                  const guessed = knowledge.guessed?.some(candidate => candidate.id === row.id);
                  return <li key={row.id}>
                    <details className="knowledge-answer" data-item-id={row.id}>
                      <summary title={tr("展开已保存的题目和回答，不重新提问或修改主站。")}>
                        <b className={mark.cls}>{mark.text}{guessed && <small className="score-chip">可能蒙对</small>}</b>
                        <span>{row.happened_at || row.quarter || "—"}</span>
                        <span>{row.event}{needsReview && <small className="score-chip">{tr(crossYearEstimate ? "估计范围依据" : "边界待核查")}</small>}</span>
                      </summary>
                      {knowledgeExtra?.(row.id) ?? <>
                        {row.error ? <ErrorFold text={row.error} /> : <>
                          <p className="muted">{tr("这份报告没有保存模型原话。")}</p>
                          {row.answer && <><h4>{tr("已保存的判定摘录")}</h4><pre>{row.answer}</pre></>}
                        </>}
                      </>}
                    </details>
                  </li>;
                })}
              </ul>
            )}
          </>
        )}
      {questions?.knowledge}
      </section>
      <section className="result-card">
        <div className="rc-head">
          <CardTitle title={tr("推理表现")} label={tr("评分说明")} text={verifiedHub ? undefined : q?.note} />
          <span className="rc-score">
            <ScoreShare preserve={savedScore || unconfirmedIQ} verdict={scored} part="iq" />
            <span className="card-number">04</span>
          </span>
        </div>
        {!q ? (
          sectionContent?.iq ?? <ResultSkeleton label={loading ? tr("推理测试中…") : tr("暂无结果")} />
        ) : (
          <>
            {sectionContent?.iq ?? <div className="metric-line">
              <strong>
                {q.score == null ? "—" : <AnimatedNumber value={q.score} />}
              </strong>
              <span>/ 100</span>
              <b className="score-chip">
                {q.complete || v14 && typeof v.total?.score==="number" ? tr("本次测评") : tr("尚未完成")}
              </b>
            </div>}
            {verifiedHub && q.note && <p className="muted">{tr(q.note)}</p>}
            <div className="question-list">
              {questions?.iq ?? q.per_question.map((x, index) => (
                <details key={x.id} className="question" data-item-id={x.id} onToggle={e => { if(e.currentTarget.open) onQuestionOpen?.(x.id); }}>
                  <summary>
                    <span>
                      Q{index + 1} · {tr(x.title)}
                    </span>
                    <b
                      className={
                        x.skipped
                          ? "warn"
                          : x.error
                            ? "bad"
                            : x.earned === x.max
                              ? "good"
                              : "warn"
                      }
                    >
                      {x.skipped
                        ? tr("不适用")
                        : x.error
                          ? tr(v14 ? "验证失败" : "请求失败")
                          : x.earned + " / " + x.max + (x.half ? tr("（半分）") : "")}
                    </b>
                  </summary>
                  {questionExtra?.(x.id)}
                  {x.skipped && <p>{x.error}</p>}
                  {x.error && !x.skipped && <ErrorFold text={x.error} />}
                  <h4>{tr("题目")}</h4>
                  <pre>{x.prompt}</pre>
                  {x.image && <img className="question-image" src={x.image} alt="" />}
                  <h4>{tr("标准结论")}</h4>
                  <pre>{x.expected}</pre>
                  <h4>{tr("模型回答")}</h4>
                  <pre>{x.answer || tr("正文为空，使用已返回思考文本判分")}</pre>
                  {claude && (
                    <Details
                      label={tr("思维链全文与签名")}
                      value={{
                        thinking: x.thinking_text,
                        signature: x.signature,
                      }}
                    />
                  )}
                  <Details
                    label={tr("用量与耗时")}
                    value={{
                      [tr("输入")]: x.metrics.InputTokens,
                      [tr("输出")]: x.metrics.OutputTokens,
                      [tr("思考程度")]: x.metrics.EffortFallback
                        ? tr("high 被上游拒绝，回退不指定")
                        : x.metrics.Effort || tr("不指定"),
                      [tr("缓存读")]: x.metrics.CacheRead,
                      [tr("缓存写")]: x.metrics.CacheCreation5m + x.metrics.CacheCreation1h,
                      [tr("耗时")]: x.ms,
                    }}
                  />
                  {x.tags?.length > 0 && <p>{x.tags.join(" · ")}</p>}
                </details>
              ))}
              {questionTail}
            </div>
          </>
        )}
      </section>
      {(showVision || video) && (
        <section className="result-card vision-card">
          <div className="rc-head">
            <CardTitle
              title={tr(video ? showVision ? "识图与视频" : "视频专项" : "识图能力")}
              label={tr("评分说明")}
              text={showVision ? vision?.note : undefined}
            />
            <span className="rc-score">
              {showVision && <ScoreShare preserve={savedScore} verdict={scored} part="vision" />}
              <span className="card-number">05</span>
            </span>
          </div>
          {showVision && <>
          {video && <h4>{tr("识图能力")}</h4>}
          {sectionContent?.vision !== undefined ? sectionContent.vision : !vision ? (
            <ResultSkeleton label={loading ? tr("识图测试中…") : tr("暂无结果")} />
          ) : (
            <>
              <div className="metric-line">
                <strong className={vision.recognized ? "good" : "bad"}>
                  {vision.recognized ? tr("识图成功") : tr("识图失败")}
                </strong>
                <span>{tr("识图")}</span>
                <b className="score-chip">
                  {vision.recognized_score} / {vision.recognized_max}
                </b>
              </div>
              <div className="metric-line">
                <strong
                  className={
                    vision.correct ? "good" : vision.answer_score > 0 ? "warn" : "bad"
                  }
                >
                  {vision.correct
                    ? tr("答对")
                    : vision.answer_score > 0
                      ? tr("部分正确")
                      : tr("答错")}
                </strong>
                <span>{tr("答对")}</span>
                <b className="score-chip">
                  {vision.answer_score} / {vision.answer_max}
                </b>
              </div>
              {v15 && vision.note && <p className="muted">{tr(vision.note)}</p>}
              {vision.error && <p className="muted">{tr(vision.error)}</p>}
              {vision.question && (
                <details className="question" data-item-id="vision" open={collapseVision ? visionOpen.current || undefined : true} onToggle={e => {visionOpen.current=e.currentTarget.open; if(e.currentTarget.open) onQuestionOpen?.("vision");}}>
                  <summary>
                    <span>{tr("K线读数")}</span>
                    <b
                      className={
                        vision.correct
                          ? "good"
                          : vision.answer_score > 0
                            ? "warn"
                            : "bad"
                      }
                    >
                      {vision.earned ?? 0} / {vision.question_max ?? vision.question.max}
                    </b>
                  </summary>
                  {questionExtra?.("vision")}
                  {vision.question.image && (
                    <img className="question-image" src={vision.question.image} alt="" />
                  )}
                  <h4>{tr("标准结论")}</h4>
                  <pre>{vision.question.expected}</pre>
                  <h4>{tr("模型回答")}</h4>
                  <pre>{vision.question.answer || tr("正文为空，使用已返回思考文本判分")}</pre>
                </details>
              )}
            </>
          )}
        {questions?.vision}
          </>}
          {video}
      </section>
      )}
      {(showCache || cache) && <section className="result-card cache-card">
        <div className="rc-head">
          <h3>{tr("缓存读写验证")}</h3>
          <span className="rc-score">
            <ScoreShare preserve={savedScore || verifiedHub} verdict={scored} part="cache" />
            <span className="card-number">{tr("缓存")}</span>
          </span>
        </div>
        {sectionContent?.cache !== undefined ? sectionContent.cache : !v.cache ? (
          <ResultSkeleton label={loading ? tr("缓存验证中…") : tr("暂无结果")} />
        ) : v.cache.error ? (
          <ErrorFold text={v.cache.error} />
        ) : (
          <>
            <div className="metric-line">
              <strong className={v.cache.pass ? "good" : "warn"}>
                {v.cache.pass === true
                  ? tr("通过")
                  : v.cache.pass === false
                    ? tr("未对齐")
                    : tr("无法验证")}
              </strong>
            </div>
            <p className="muted">{tr(cacheValidationReason(v.cache.reason || ""))}</p>
            {v.cache.samples ? (
              <>
                <div className="cache-rates">
                  <div>
                    <span>{tr("末轮缓存命中率")}</span>
                    <strong>{cacheRate(lastHitRate)}</strong>
                  </div>
                  <div>
                    <span>{tr("末轮读取")}</span>
                    <strong>{cacheToken(thirdCache?.read, thirdCache?.read_reported)}</strong>
                  </div>
                  <div>
                    <span>{tr("末轮总输入")}</span>
                    <strong>{cacheToken(thirdTotal)}</strong>
                  </div>
                  <div>
                    <span>{readOnlyCache ? tr(readOnlyReference && readOnlyReference !== previousCache ? "此前最近一次读取" : "上一轮读取") : tr("上一轮读 ＋ 写")}</span>
                    <strong>{cacheToken(previousCacheTotal)}</strong>
                  </div>
                </div>
                <p className="muted">
                  {lastHitRate == null ? "—" : `${thirdCache?.read} ÷ ${thirdTotal} × 100%`}
                  <Hint label={tr("末轮缓存命中率")} text={tr("命中率按当轮缓存读取除以当轮总输入计算。“—”表示没有提供或无法计算。")} />
                </p>
                <div className="table-wrap">
                  <table className="cache-table">
                    <thead>
                      <tr>
                        <th>{tr("请求")}</th>
                        <th>{tr("读")}</th>
                        <th>{tr("写")}</th>
                        <th>{tr("输入")}</th>
                        <th>{tr("输出")}</th>
                        <th>{tr("命中率")}</th>
                        <th>{tr("状态")}</th>
                      </tr>
                    </thead>
                    <tbody>
                      {v.cache.samples.map((row) => (
                        <tr key={row.index}>
                          <td>#{row.index}</td>
                          <td>{cacheToken(row.read, row.read_reported)}</td>
                          <td>{cacheToken(row.write, row.write_reported)}</td>
                          <td>{cacheToken(row.input, row.input_reported)}</td>
                          <td>{cacheToken(row.output, row.output_reported)}</td>
                          <td>{cacheRate(cacheSampleHitRate(row))}</td>
                          <td>{row.index > 1 && !row.error && row.read === 0 && row.write > 64 ? tr("整段重写") : ""}</td>
                        </tr>
                      ))}
                    </tbody>
                  </table>
                </div>
              </>
            ) : (
              <div className="cache-equation">
                <span>
                  {tr("前次读")} <b>{v.cache.first?.read ?? "—"}</b>
                </span>
                <span>
                  {tr("＋ 写")} <b>{v.cache.first?.write ?? "—"}</b>
                </span>
                <span>
                  {tr("→ 后次读")} <b>{v.cache.second?.read ?? "—"}</b>
                </span>
              </div>
            )}
            <Details
              label={v.cache.samples ? tr("多轮缓存明细与衔接") : tr("旧报告缓存明细")}
              value={v.cache}
            >
              <CacheTransitionNote samples={v.cache.samples} ratio={v.cache.third_read_ratio} baseline={v.cache.third_read_baseline} />
            </Details>
          </>
        )}
      {questions?.cache}
      </section>}
      {(
        [
          [tr("工具调用检测"), v.tools],
          [tr("联网检测"), v.web],
        ] as const
      ).map(([title, result]) => (
        <section className="result-card is-half" key={title}>
          <div className="rc-head">
            <h3>{title}</h3>
            <span className="rc-score">
              {result?.protocol === "deepseek_search" && (
                <span className="basis-chip behavioral">DeepSeek Search API</span>
              )}
              <ScoreShare
                preserve={savedScore}
                verdict={scored}
                part={title === tr("工具调用检测") ? "tools" : "web"}
              />
            </span>
          </div>
          {sectionContent?.[title === tr("工具调用检测") ? "tools" : "web"] !== undefined ? sectionContent[title === tr("工具调用检测") ? "tools" : "web"] : !result ? (
            <ResultSkeleton label={loading ? tr("检测中…") : tr("暂无结果")} />
          ) : result.error ? (
            <ErrorFold text={result.error} />
          ) : (
            <>
              <div className="metric-line">
                <strong className={result.pass === true ? "good" : "warn"}>
                  {tr(capabilityLabel(result.pass))}
                </strong>
              </div>
              <p className="muted">{tr(result.reason || "")}</p>
              {result.evidence != null && (
                <Details label={tr("检测证据")} value={result.evidence} />
              )}
            </>
          )}
          {questions?.[title === tr("工具调用检测") ? "tools" : "web"]}
        </section>
      ))}
    </div>
  );
}
