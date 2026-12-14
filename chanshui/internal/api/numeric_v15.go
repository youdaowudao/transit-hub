package api

import (
	"context"
	"fmt"
	"math/rand"
	"strings"
	"sync"
	"time"

	"github.com/kiss-kedaya/chanshui/internal/fingerprint"
	"github.com/kiss-kedaya/chanshui/internal/gateway"
	"github.com/kiss-kedaya/chanshui/internal/hub/prefixcheck"
	"github.com/kiss-kedaya/chanshui/internal/integrity"
)

const (
	numericMaxRequests    = 10
	numericGroupSize      = 3
	numericMaxGroups      = 3
	numericMatchTarget    = .90
	numericMismatchTarget = .999
)

type numericSampleV15 struct {
	output            fingerprint.Output
	evidence          map[string]any
	completeMessages  bool
	failed, permanent bool
}

func sampleNumericV15(ctx context.Context, g gateway.Client, q Request, ch fingerprint.Challenge, budget, minimum int) numericSampleV15 {
	req := gateway.CallRequest{
		Model: q.Model, Prompt: ch.Prompt, MaxTokens: budget, Stream: g.ProtocolFor(q.Model) != "messages",
		TimeoutSeconds: q.Timeout, SuppressDefaultEffort: true,
	}
	if gateway.UsesHubV15RetryPolicy(ctx) {
		req.Validate = func(m gateway.Metrics) error { return gateway.RequiredAnswerError(m, budget) }
	}
	m, err := g.CallMessages(ctx, req)
	reason := m.Err
	if err != nil {
		reason = err.Error()
	}
	failed := reason != ""
	last := reason
	if gateway.UsesHubV15RetryPolicy(ctx) {
		last = m.LastFailure()
	}
	permanent := failed && (gateway.PermanentRequestError(m.Status) ||
		gateway.ConfirmedUpstreamRejection(m.Status, last) || gateway.IsClientGateReply(m.Answer))
	count := len(fingerprint.ParseNumbers(m.Answer))
	if !failed {
		if incomplete := gateway.IncompleteAnswerError(m, budget); incomplete != nil {
			reason = incomplete.Error()
		} else if need := fingerprint.MinimumNumbers(ch.ExpectedCount, minimum); count < need {
			reason = fmt.Sprintf("回答中只有 %d 个连续有效数字，本题至少需要 %d 个，未纳入排名", count, need)
		}
	}
	reason = gateway.Redact(gateway.RedactSecret(reason, g.Key))
	answer := gateway.RedactSecret(m.Answer, g.Key)
	ok := reason == ""
	slot := numericSampleV15{
		evidence: map[string]any{
			"id": ch.ID, "expected_count": ch.ExpectedCount, "parsed_count": count,
			"answer": answer, "error": reason, "ms": m.Ms, "usable": ok,
			"http_status": m.Status, "attempts": m.Attempts, "protocol": m.Protocol,
		},
		completeMessages: completeNumericMessages(m, ok),
		failed:           failed, permanent: permanent,
	}
	if ok {
		slot.output = fingerprint.Output{Text: m.Answer, ExpectedCount: ch.ExpectedCount}
	}
	return slot
}

// Return the weakest complete group's original ranking. Disagreement and
// rejected shapes remain visible even when another group is very confident.
func numericDecisionV15(selected string, groups []fingerprint.Attribution) (state string, weakest int, reason string) {
	weakest = -1
	invalid, conflict := false, false
	for i, a := range groups {
		if a.TopModel == "" {
			invalid = true
			continue
		}
		if weakest >= 0 && groups[weakest].TopModel != a.TopModel {
			conflict = true
		}
		if weakest < 0 || a.TopProb < groups[weakest].TopProb {
			weakest = i
		}
	}
	switch {
	case selected == "":
		return "unavailable", weakest, "所选型号没有独立数字参考，只展示库内候选，本项不计分。"
	case integrity.GPTFingerprintOverlap(selected, selected):
		return "unavailable", weakest, "GPT-6 Astra 和 GPT-6.1 Sol 共用数字参考，目前无法区分，本项不计分。"
	case len(groups) == 0:
		return "unconfirmed", weakest, "有效样本不足 3 条，无法计算置信度。"
	case invalid:
		return "unconfirmed", weakest, "部分数字序列与库内语言模型的回答形态不符，异常组没有排名，本轮未确认。"
	case conflict:
		return "unconfirmed", weakest, "各组首选型号不一致，本轮未确认。"
	case selected == groups[weakest].TopModel && groups[weakest].TopProb >= numericMatchTarget:
		return "match", weakest, "所选型号与首选一致，达到 90% 的匹配门槛。"
	case selected != groups[weakest].TopModel && groups[weakest].TopProb >= numericMismatchTarget:
		return "mismatch", weakest, "首选与所选型号明显不同，达到 99.9% 的偏离门槛，不能据此断定造假。"
	default:
		return "unconfirmed", weakest, "匹配需达到 90%，偏离需达到 99.9%，本轮未达到对应门槛。"
	}
}

// NumericV15 is used only for the unchanged numeric challenge. The Hub still
// owns transport admission, retries, usage, redaction and report persistence.
func (r *ProbeRunner) NumericV15(ctx context.Context, g gateway.Client, q Request) (evidence any, complete []int, err error) {
	complete = []int{}
	out := map[string]any{
		"basis": "numeric", "match_state": "unconfirmed", "family": "unknown", "family_name": "暂无有效排名",
		"top_model": "", "top_display": "", "results": []map[string]any{}, "low_confidence": true,
		"used_outputs": 0, "requests": 0, "sample_min": numericGroupSize, "sample_limit": numericGroupSize * numericMaxGroups,
		"confidence_target": numericMatchTarget, "confidence_reached": false, "groups": []map[string]any{}, "evidence": []any{},
	}
	defer func() {
		if ctx.Err() != nil {
			const message = "数字指纹检测已中止，本项未完成。已保存样本可查看，报告结束后可补测本项。"
			out["note"], out["match_state"], out["low_confidence"], out["confidence_reached"] = message, "unconfirmed", true, false
			err = fmt.Errorf("%s（%w）", message, ctx.Err())
		}
		if err != nil {
			out["error"] = err.Error()
		}
	}()
	if ctx.Err() != nil {
		return out, complete, ctx.Err()
	}
	bank, err := fingerprint.DubiasBank()
	if err != nil {
		return out, complete, err
	}
	name := strings.ToLower(strings.TrimSpace(q.Model))
	name = name[strings.LastIndexByte(name, '/')+1:]
	if integrity.ModelFamily(name) == "gpt" {
		name = prefixcheck.Canon(name)
	}
	if name == "deepseek-flash" {
		name = "deepseek-v4.1-flash-1017"
	}
	if !familyHasNumericBaseline(bank, name) {
		b, e := fingerprint.CompareBehavior(ctx, behaviorAdapter{g, q.Timeout}, q.Model, bank, fingerprint.Attribution{LowConfidence: true})
		out["basis"], out["match_state"], out["requests"] = "behavioral", "unavailable", len(fingerprint.BehaviorProbes)
		out["note"] = "所选家族没有数字参考。行为相似度只供参考，无法确认型号，本项不计分。"
		if e != nil {
			return out, complete, fmt.Errorf("行为参考采样失败，未能比较行为，请核对响应后补测。上游提示为“%s”", gateway.UpstreamErrorDetail(e.Error(), g.Key))
		}
		out["behavioral_top3"], out["behavior_note"], out["behavioral_total"] = b.Top3, b.Note, len(bank.Behavioral.Models)
		if len(b.Top3) > 0 {
			top := b.Top3[0]
			out["family"], out["family_name"] = top.Family, behaviorFamilyName(top.Family)
			out["top_model"], out["top_display"], out["top_similarity"] = top.ModelID, top.DisplayName, top.Similarity
		}
		return out, complete, nil
	}
	selected := ""
	budget := 4096
	if ref := bank.NumericModel(name); ref != nil {
		selected = ref.ID
	}
	if selected != "" || integrity.ModelFamily(name) == "deepseek" {
		budget = 16384
	}
	challenges := fingerprint.GenerateChallenges(numericMaxRequests, rand.New(rand.NewSource(time.Now().UnixNano())))
	outputs := make([]fingerprint.Output, 0, numericGroupSize*numericMaxGroups)
	samples := make([]any, 0, numericMaxRequests)
	groups := make([]fingerprint.Attribution, 0, numericMaxGroups)
	firstError := ""
	stopped := false
	for len(groups) < numericMaxGroups && len(samples) < numericMaxRequests && ctx.Err() == nil {
		// Only fill the current group. Do not send extra challenges before
		// checking whether a replacement sample already makes it decisive.
		batch := min(numericGroupSize-len(outputs)%numericGroupSize, numericMaxRequests-len(samples))
		slots := make([]numericSampleV15, batch)
		var wg sync.WaitGroup
		for i := range slots {
			ch := challenges[len(samples)+i]
			wg.Go(func() { slots[i] = sampleNumericV15(ctx, g, q, ch, budget, bank.Numeric.MinimumValidNumbers) })
		}
		wg.Wait()
		failed := 0
		for _, slot := range slots {
			if slot.completeMessages {
				complete = append(complete, len(samples))
			}
			samples = append(samples, slot.evidence)
			if slot.failed {
				failed++
				stopped = stopped || slot.permanent
				if failed == 1 || slot.permanent {
					firstError, _ = slot.evidence["error"].(string)
				}
			}
			if slot.output.Text != "" {
				outputs = append(outputs, slot.output)
			} else if firstError == "" {
				firstError, _ = slot.evidence["error"].(string)
			}
		}
		stopped = stopped || failed == batch
		if ctx.Err() != nil || stopped {
			break
		}
		if len(outputs) == (len(groups)+1)*numericGroupSize {
			var a fingerprint.Attribution
			a, err = fingerprint.AttributeDubias(outputs[len(outputs)-numericGroupSize:])
			if err != nil {
				break
			}
			groups = append(groups, a)
			state, _, _ := numericDecisionV15(selected, groups)
			if state == "match" || state == "mismatch" {
				break
			}
		}
	}
	out["evidence"], out["requests"], out["used_outputs"] = samples, len(samples), len(outputs)
	if err != nil {
		return out, complete, err
	}
	rows := make([]map[string]any, 0, len(groups))
	for _, a := range groups {
		row := map[string]any{"top_model": a.TopModel, "top_prob": nil, "valid": a.TopModel != ""}
		if a.TopModel != "" {
			row["top_prob"] = a.TopProb
		}
		rows = append(rows, row)
	}
	out["groups"] = rows
	state, weakest, note := numericDecisionV15(selected, groups)
	decided := state == "match" || state == "mismatch"
	out["match_state"], out["low_confidence"], out["confidence_reached"] = state, !decided, decided
	if weakest >= 0 {
		a := groups[weakest]
		out["top_model"], out["top_display"], out["top_prob"] = a.TopModel, a.Results[0].DisplayName, a.TopProb
		out["family"], out["family_name"], out["family_prob"] = a.Family, a.FamilyName, a.FamilyProb
		if a.TopModel != selected {
			out["confidence_target"] = numericMismatchTarget
		}
		results := make([]map[string]any, 0, len(a.Results))
		for _, v := range a.Results {
			results = append(results, map[string]any{"model": v.ModelID, "display": v.DisplayName, "probability": v.Prob, "similarity": v.JSSimilarity})
		}
		out["results"] = results
		note += fmt.Sprintf(" 展示第 %d 组的原排名和概率，这是有效组中首选概率最低的一组。", weakest+1)
		if a.LowConfidence && !stopped && ctx.Err() == nil {
			b, e := fingerprint.CompareBehavior(ctx, behaviorAdapter{g, q.Timeout}, q.Model, bank, a)
			if e != nil {
				out["behavior_note"] = "行为参考采样失败，不影响数字结果。请核对响应后复测。上游提示为“" + gateway.UpstreamErrorDetail(e.Error(), g.Key) + "”"
			} else {
				out["behavioral_top3"], out["behavior_note"] = b.Top3, "行为相似度只供参考，不参与数字排名和计分。"
			}
		}
	}
	if extra := len(outputs) % numericGroupSize; extra > 0 && len(groups) > 0 {
		note += fmt.Sprintf(" 另有 %d 条有效样本不足一组，未参与排名。", extra)
	}
	if stopped && len(groups) > 0 {
		note += " 已停止后续采样，保留已有结果。上游提示为“" + firstError + "”。"
	}
	out["note"] = note + " 每组按 3 条有效回答校准。百分比只比较 Dubias 库内候选，不能单独验明型号。结果不一致时请换时段复测。"
	if len(outputs) < numericGroupSize {
		return out, complete, fmt.Errorf("数字指纹采样未完成，本轮取得 %d/3 条有效样本。%s。请核对响应后补测本项", len(outputs), firstError)
	}
	return out, complete, nil
}
