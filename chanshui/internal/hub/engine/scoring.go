package engine

import (
	"encoding/json"
	"fmt"

	"github.com/kiss-kedaya/chanshui/internal/api"
	"github.com/kiss-kedaya/chanshui/internal/hub/questions"
	"github.com/kiss-kedaya/chanshui/internal/hub/store"
	"github.com/kiss-kedaya/chanshui/internal/integrity"
	"github.com/kiss-kedaya/chanshui/internal/iq"
)

const hubV12TotalReason = "总分按本报告适用项目的分数汇总。展开项目可查看依据。"
const hubV12AntiCheatSummary = "已记录回包异常。展开可查看依据，分数以报告中保存的结果为准。"

// RescoreSummary uses only the report's saved questions and item results.
func RescoreSummary(defs []questions.Generated, items map[string]store.Item, model, scoringVersion, reportStatus string) (map[string]any, error) {
	if scoringVersion == "" {
		scoringVersion = api.DefaultScoringVersion
	}
	results := make(map[string]itemResult, len(items))
	for _, q := range defs {
		id := q.Definition.ID
		item, ok := items[id]
		if !ok {
			return nil, fmt.Errorf("报告缺少题目 %s 的记录，请核查原报告数据", id)
		}
		r, err := savedResult(item.Result)
		if err != nil {
			return nil, fmt.Errorf("题目 %s 的判分记录无法读取：%w", id, err)
		}
		if item.Status != "done" {
			r.Judgment.Status = "unknown"
			r.scoringPending = !api.UsesHubV14Scoring(scoringVersion) || item.Status != "error"
		}
		results[id] = compactResult(q.Definition.Kind, r)
	}
	return finishedScores(defs, results, model, scoringVersion, reportStatus == "done" || reportStatus == "partial"), nil
}

func finishedScores(defs []questions.Generated, results map[string]itemResult, model, scoringVersion string, normalFinish bool) map[string]any {
	summary := summarizeForVersion(defs, results, model, scoringVersion, normalFinish)
	total, _ := summary["total"].(map[string]any)
	complete := !api.SupportsHubScoringVersion(scoringVersion) || total["complete"] != false
	for _, result := range results {
		if result.Error != "" || result.Judgment.Status == "unknown" {
			complete = false
			break
		}
	}
	summary["complete"] = complete
	return summary
}

func boolJudgment(pass *bool, reason string) questions.Judgment {
	j := questions.Judgment{Status: "unknown", Max: 1, Reason: reason}
	if pass != nil {
		n := 0
		if *pass {
			n = 1
		}
		j.Status = "known"
		j.Earned = &n
	}
	return j
}

// Keep public score identifiers at the service-generated paths when
// a short credential matches part of an identifier. Other text stays redacted.
func restoreScorePartKeys(source, cleaned map[string]any) {
	sourceTotal, _ := source["total"].(map[string]any)
	cleanTotal, _ := cleaned["total"].(map[string]any)
	sourceVerdict, _ := source["verdict"].(map[string]any)
	cleanVerdict, _ := cleaned["verdict"].(map[string]any)
	sourceVerdictTotal, _ := sourceVerdict["total"].(map[string]any)
	sourceChannel, _ := sourceVerdict["channel"].(map[string]any)
	cleanChannel, _ := cleanVerdict["channel"].(map[string]any)
	cleanVerdictTotal, _ := cleanVerdict["total"].(map[string]any)
	for _, pair := range [][2]map[string]any{{source, cleaned}, {sourceTotal, cleanTotal}, {sourceVerdictTotal, cleanVerdictTotal}, {sourceChannel, cleanChannel}} {
		original, _ := pair[0]["parts"].([]any)
		redacted, _ := pair[1]["parts"].([]any)
		if len(original) != len(redacted) {
			continue
		}
		for i, raw := range original {
			before, _ := raw.(map[string]any)
			after, ok := redacted[i].(map[string]any)
			if !ok {
				continue
			}
			switch key, _ := before["key"].(string); key {
			case "fingerprint", "iq", "vision", "injection", "tools", "web", "thinking", "cache", "strictness", "deep", "forcecache", "deepseek_official", "kimi_kvv", "gpt_official":
				after["key"] = key
			}
		}
	}
}

// Only the fixed code and section vocabulary may be restored after redaction.
func restoreNumericSignalKeys(source api.HubAntiCheatEvidence, cleaned map[string]any) {
	signals := slice(cleaned["signals"])
	for i, sig := range source.Signals {
		if i < len(signals) && sig.Section == "fingerprint" && api.IsNumericFingerprintSignal(sig.Code) {
			if after, ok := signals[i].(map[string]any); ok {
				after["code"], after["section"] = sig.Code, sig.Section
			}
		}
	}
}

func restoreSummaryNumericSignalKeys(source, cleaned map[string]any) {
	sourceVerdict, _ := source["verdict"].(map[string]any)
	cleanedVerdict, _ := cleaned["verdict"].(map[string]any)
	before, _ := sourceVerdict["anticheat"].(map[string]any)
	after, _ := cleanedVerdict["anticheat"].(map[string]any)
	if before == nil || after == nil {
		return
	}
	var evidence api.HubAntiCheatEvidence
	raw, _ := json.Marshal(before["signals"])
	if json.Unmarshal(raw, &evidence.Signals) == nil {
		restoreNumericSignalKeys(evidence, after)
	}
	parts := slice(after["penalized_parts"])
	for i, part := range slice(before["penalized_parts"]) {
		if i < len(parts) && part == "fingerprint" {
			parts[i] = part
		}
	}
}

// summarize delegates IQ, integrity and total calculation to the original API.
func summarize(defs []questions.Generated, results map[string]itemResult, models ...string) map[string]any {
	model := "fixture"
	if len(models) > 0 {
		model = models[0]
	}
	return summarizeForVersion(defs, results, model, api.DefaultScoringVersion, true)
}

func summarizeForVersion(defs []questions.Generated, results map[string]itemResult, model, scoringVersion string, normalFinish bool) map[string]any {
	v := api.Verdict{ScoringVersion: scoringVersion}
	verifiedCache := api.SupportsHubScoringVersion(scoringVersion)
	currentScoring := scoringVersion == api.HubScoringVersionV13
	v14 := api.UsesHubV14Scoring(scoringVersion)
	selected := map[string]bool{}
	paper := []iq.Question{}
	answers := map[string]api.QuestionResult{}
	identityPending := false
	cachePending := false
	unknownParts := map[string]bool{}
	observations := map[string]api.HubAntiCheatEvidence{}
	earned := map[string]int{}
	conversationTurns := []any{}
	var strictnessPoints, strictnessMax int
	var thinkingID, strictnessFailure string
	thinkingItems := 0
	conversationComplete := true
	var video map[string]string
	for _, q := range defs {
		kind := q.Definition.Kind
		r := results[q.Definition.ID]
		if kind == questions.AstraVideo {
			if scoringVersion == api.HubScoringVersionV15 && normalFinish && !r.scoringPending {
				ev := asMap(r.Evidence)
				read, _ := ev["read"].(string)
				joint, _ := ev["joint"].(string)
				if (read == "pass" || read == "unsupported" || read == "unknown") &&
					(joint == "pass" || joint == "fail" || joint == "unknown") {
					video = map[string]string{"read": read, "joint": joint}
				}
			}
			continue
		}
		if v14 {
			// Static applicability is determined from the frozen definition,
			// not from a missing response or a previous retry's evidence.
			if !questions.AppliesToModel(q.Definition, model) {
				continue
			}
			if r.scoringPending {
				r = itemResult{Judgment: questions.Judgment{Status: "unknown"}, Error: "本轮尚未取得结果"}
			}
		}
		scoringStatus := r.Judgment.Status
		var points, max int
		var failure string
		if currentScoring && kind == "thinking" && !r.scoringPending && r.Error == "" && scoringStatus == "unknown" {
			ev := asMap(r.Evidence)
			score, hasScore := ev["score"].(float64)
			maxScore, _ := ev["max_score"].(float64)
			if hasScore && maxScore > 0 && score >= 0 && score <= maxScore {
				points, max, failure = api.HubCountTokens404Score(ev)
			}
			if failure != "" && !questions.Compatible(q.Definition) {
				// The saved unknown judgment enables retry. The custom probe's
				// main score and observations still count under the old policy.
				scoringStatus = "known"
			}
		}
		if !v14 && (r.Error != "" || scoringStatus == "unknown") && !((kind == "iq" || kind == "vision") && q.Definition.Judge.Type == "manual") && scoringStatus != "not_applicable" {
			for _, part := range api.HubItemParts(kind) {
				unknownParts[part] = true
			}
		}

		if (r.Error == "" && (scoringStatus != "unknown" || (v14 && kind == "thinking"))) || (scoringVersion == api.HubScoringVersionV15 && kind == "fingerprint_numeric" && len(r.AntiCheat.Signals) > 0) {
			observations[q.Definition.ID] = r.AntiCheat
			if r.Judgment.Earned != nil {
				earned[q.Definition.ID] = *r.Judgment.Earned
			}
		}
		if isConversationQuestion(q.Definition, model) {
			ev := asMap(r.Evidence)
			turns := slice(ev["conversation_turns"])
			conversationTurns = append(conversationTurns, turns...)
			conversationComplete = conversationComplete && len(turns) > 0 && r.Error == "" && r.Judgment.Status != "unknown"
		}
		if q.Definition.Judge.Type == questions.ModelIdentityJudge {
			if !questions.ModelIdentityApplies(model) {
				continue
			}
			identityPending = identityPending || r.Error != "" || r.Judgment.Status != "known" || r.Judgment.Earned == nil
		}
		if kind == "fingerprint_behavior" || kind == "knowledge" {
			continue
		}
		if scoringVersion == api.HubScoringVersionV15 && kind == "fingerprint_numeric" && r.Error != "" && !questions.Compatible(q.Definition) {
			// Edited prompts are sample-only even when collection fails.
			continue
		}
		if (kind == "iq" || kind == "vision") && q.Definition.Judge.Type == "manual" {
			continue
		}
		if r.Judgment.Status == "not_applicable" && kind != "vision" && (!v14 || r.Error == "") {
			continue
		}
		key := kind
		if key == "fingerprint_numeric" {
			key = "fingerprint"
		}
		selected[key] = true
		if v14 {
			failed := r.Error != "" || scoringStatus == "" || scoringStatus == "unknown" || scoringStatus == "unreviewed"
			for _, part := range api.HubItemParts(kind) {
				// Repeated non-IQ definitions use the last applicable
				// result; IQ is the sum of all applicable paper items.
				if kind == "iq" {
					unknownParts[part] = unknownParts[part] || failed
				} else {
					unknownParts[part] = failed
				}
			}
		}
		ev := asMap(r.Evidence)
		if ev == nil {
			ev = map[string]any{}
		}
		if r.Error != "" {
			ev["error"] = r.Error
		}
		switch key {
		case "iq":
			item := q.IQ()
			paper = append(paper, item)
			var answer api.QuestionResult
			raw, _ := json.Marshal(ev)
			_ = json.Unmarshal(raw, &answer)
			if answer.ID == "" {
				answer = api.QuestionResult{ID: item.ID, Title: item.Title, Max: item.MaxScore, Error: r.Error, Half: r.Judgment.Half, Tags: r.Judgment.Tags}
				if r.Judgment.Earned != nil {
					answer.Earned = *r.Judgment.Earned
				}
				if r.Judgment.Status != "known" && answer.Error == "" {
					answer.Error = "请求未完成"
					if q.Definition.Judge.Type == questions.ModelIdentityJudge && r.Judgment.Reason != "" {
						answer.Error = r.Judgment.Reason
					}
				}
			}
			if v14 {
				answer.Max = item.MaxScore
				if r.Error != "" || answer.Error != "" || scoringStatus != "known" || (q.Definition.Judge.Type == questions.ModelIdentityJudge && r.Judgment.Earned == nil) {
					answer.Earned, answer.Half, answer.Skipped = 0, false, false
					if answer.Error == "" {
						answer.Error = r.Error
						if answer.Error == "" {
							answer.Error = "本项未取得可计分结果"
						}
					}
					unknownParts["iq"] = true
				}
			}
			answers[item.ID] = answer
		case "vision":
			if len(ev) == 0 {
				item := q.IQ()
				answer := api.QuestionResult{ID: item.ID, Max: item.MaxScore, Error: r.Error}
				if r.Judgment.Earned != nil {
					answer.Earned = *r.Judgment.Earned
				}
				answer.Answer = ""
				if r.Recognized {
					answer.Answer = "0"
				}
				ev = api.VisionResult(item, answer, nil)
			}
			v.Vision = ev
		case "fingerprint":
			v.Fingerprint = ev
		case "injection":
			v.Injection = ev
		case "tools":
			v.Tools = ev
		case "web":
			v.Web = ev
		case "cache":
			if verifiedCache && r.ManualJudgment && r.Error == "" && r.Judgment.Status == "known" && r.Judgment.Earned != nil {
				ev["pass"] = *r.Judgment.Earned > 0
			}
			_, hasPass := ev["pass"].(bool)
			evidenceError, _ := ev["error"].(string)
			pending := verifiedCache && (r.Judgment.Status != "known" || !hasPass || evidenceError != "")
			if v14 {
				cachePending = pending
			} else {
				cachePending = cachePending || pending
			}
			v.Cache = ev
		case "claude_deep":
			v.ClaudeDeep = ev
		case "cache_force":
			v.ForceCache = ev
		case "deepseek_official":
			v.DeepSeekOfficial = ev
		case "gpt_official":
			v.GPTOfficial = ev
		case "kimi_kvv":
			v.KimiKVV = ev
		case "token_inflation":
			v.TokenInflation = ev
		case "thinking":
			thinkingItems++
			if normalFinish && thinkingItems > 1 && (strictnessFailure != "" || failure != "") {
				// Several thinking items use one displayed score. A later result
				// cannot resolve an unverified check in that group.
				unknownParts["thinking"], unknownParts["strictness"] = true, true
			}
			v.Thinking = ev
			thinkingID, strictnessPoints, strictnessMax, strictnessFailure = q.Definition.ID, points, max, failure
		}
	}
	if cachePending {
		v.Cache = map[string]any{"pass": nil}
	}
	if len(conversationTurns) > 0 {
		v.Conversation = conversationSummary(conversationTurns, conversationComplete)
	}
	original := v
	assemble := func() api.Verdict {
		value := original
		antiCheat := api.AssembleHubAntiCheat(observations, earned, model, scoringVersion)
		if api.UsesHubV12ProbeRules(scoringVersion) && antiCheat != nil {
			antiCheat.Summary = hubV12AntiCheatSummary
		}
		value.AntiCheat = antiCheat
		return api.AssembleVerdict(value, paper, answers, model, selected)
	}
	v = assemble()
	if v14 {
		summary := summarizeV14(v, selected, unknownParts, identityPending, normalFinish)
		if video != nil {
			summary["astraVideo"] = video
		}
		return summary
	}
	composed := v.Total.(integrity.Total)
	canScoreStrictness := normalFinish && thinkingItems == 1 && strictnessFailure != "" && !identityPending && !cachePending
	if canScoreStrictness {
		for _, part := range composed.Parts {
			if part.Applicable && part.Key != "strictness" && (!part.Known || (part.Key != "thinking" && unknownParts[part.Key])) {
				canScoreStrictness = false
				break
			}
		}
	}
	partialStrictness := false
	if canScoreStrictness {
		if _, observed := observations[thinkingID]; !observed && len(results[thinkingID].AntiCheat.Signals) > 0 {
			observations[thinkingID] = results[thinkingID].AntiCheat
			v = assemble()
			composed = v.Total.(integrity.Total)
		}
		for i := range composed.Parts {
			p := &composed.Parts[i]
			if p.Key == "strictness" && p.Applicable {
				delete(unknownParts, "thinking")
				delete(unknownParts, "strictness")
				p.Points, p.MaxPoints, p.Known = strictnessPoints, strictnessMax, true
				composed = integrity.Compose(composed.Parts)
				// The calculation can retain earned points without confirming this probe.
				composed.Parts[i].Known = false
				partialStrictness = true
				break
			}
		}
	}
	if api.UsesHubV12ProbeRules(scoringVersion) {
		composed.Reason = hubV12TotalReason
	}
	if identityPending {
		if m, ok := v.IQ.(map[string]any); ok {
			m["score"], m["complete"], m["note"] = nil, false, questions.ModelIdentityPending
		}
		for i := range composed.Parts {
			if composed.Parts[i].Key == "iq" {
				composed.Parts[i].Known, composed.Parts[i].Points = false, 0
			}
		}
		composed = integrity.Compose(composed.Parts)
		composed.Reason = questions.ModelIdentityPending
	}
	v.Total = composed
	// Original question bodies live once in each item, then the frontend joins
	// those DTOs into per_question. This summary stays below the 64KiB channel.
	if iqMap, ok := v.IQ.(map[string]any); ok {
		delete(iqMap, "per_question")
	}
	verdict := asMap(v)
	for _, key := range []string{"fingerprint", "vision", "injection", "tools", "web", "cache", "thinking", "claude_deep", "force_cache", "deepseek_official", "kimi_kvv", "token_inflation"} {
		verdict[key] = nil
	}
	iqMap := asMap(v.IQ)
	total := asMap(v.Total)
	if currentScoring && normalFinish {
		hasApplicable := false
		for _, part := range composed.Parts {
			hasApplicable = hasApplicable || part.Applicable
		}
		if hasApplicable {
			total["complete"] = true
		} else if len(unknownParts) == 0 {
			total["complete"], total["score"] = true, nil
		}
	}
	if cachePending {
		total["complete"] = false
		if identityPending {
			total["score"] = nil
		} else {
			total["reason"] = api.HubCacheUnconfirmedReason
		}
		verdict["total"] = total
	}
	if api.SupportsHubScoringVersion(scoringVersion) {
		for _, raw := range slice(total["parts"]) {
			p, _ := raw.(map[string]any)
			key, _ := p["key"].(string)
			if unknownParts[key] {
				p["known"], p["points"], p["contribution"] = false, 0, 0
			}
			if p["applicable"] == true && p["known"] != true {
				total["complete"] = false
				if !(partialStrictness && key == "strictness") {
					total["score"] = nil
				}
			}
		}
		if partialStrictness && total["score"] != nil {
			total["reason"] = strictnessFailure
		}
		verdict["total"] = total
	}
	var totalScore any = total["score"]
	if identityPending {
		totalScore = nil
	}
	return map[string]any{"verdict": verdict, "total": total, "totalScore": totalScore, "parts": total["parts"], "iqMax": iqMap["paper_max"], "iqScore": iqMap["score"]}
}

// The common assembler preserves the existing weights, anti-cheat rules and
// IQ algorithm. V14 independently retains partial measured points and the
// actual evidence-completeness flags instead of erasing failed sections.
func summarizeV14(v api.Verdict, selected, failed map[string]bool, identityPending, normalFinish bool) map[string]any {
	parts := v.Total.(integrity.Total).Parts
	known := make([]bool, len(parts))
	complete, hasApplicable := true, false
	for i := range parts {
		p := &parts[i]
		if p.Key == "web" && selected["web"] {
			// A selected applicable item remains owed its share even if the
			// probe has no result. Explicit not_applicable was excluded above.
			p.Applicable = true
		}
		if !p.Applicable {
			continue
		}
		switch p.Key {
		case "thinking":
			evidence := asMap(v.Thinking)
			score, hasScore := evidence["score"].(float64)
			maxScore, _ := evidence["max_score"].(float64)
			evidenceError, _ := evidence["error"].(string)
			if !hasScore || maxScore <= 0 || score < 0 || score > maxScore || evidenceError != "" {
				p.Points, p.Known = 0, false
			}
			// An existing measurement failure can coexist with an already
			// computed seed score. Preserve the number but do not say every
			// part of the measurement was obtained.
			if status, ok := evidence["tamper_status"].(float64); ok &&
				(status == 0 || status == 401 || status == 403 || status == 404 || status == 408 ||
					status == 409 || status == 425 || status == 429 || status >= 500) {
				p.Known = false
			}
		case "strictness", "deep", "forcecache", "deepseek_official", "kimi_kvv", "gpt_official":
			// Already assembled from the independent applicable subchecks.
			// A failed sibling check must not erase earned subpoints.
		case "iq":
			if failed[p.Key] || identityPending {
				p.Known = false // Other successfully answered questions still count.
			}
		default:
			if failed[p.Key] {
				p.Points, p.Known = 0, false
			}
			if p.Key == "tools" || p.Key == "web" {
				ev := asMap(v.Tools)
				if p.Key == "web" {
					ev = asMap(v.Web)
				}
				if _, ok := ev["pass"].(bool); !ok {
					p.Known = false
				}
			}
		}
		complete = complete && p.Known
		hasApplicable = true
		known[i] = p.Known
		// Compose ordinarily excludes unknown points; this calculation
		// copy uses the actual measured points even in a partially verified
		// section, then restores Known for the saved evidence presentation.
		p.Known = true
	}
	total := integrity.Compose(parts)
	for i := range total.Parts {
		if total.Parts[i].Applicable {
			total.Parts[i].Known = known[i]
		}
	}
	total.Reason = "本次得分按实际取得的结果计算；验证失败的适用项本次计0，不代表已证明模型不具备该能力。"
	var channel, capability map[string]any
	if v.ScoringVersion == api.HubScoringVersionV15 && normalFinish {
		channel, capability = diagnosticScores(v, total)
	}
	v.Total = total
	if m, ok := v.IQ.(map[string]any); ok {
		delete(m, "per_question")
		if identityPending {
			m["complete"] = false
			m["note"] = "按已取得的逐题分数计算；未取得判定的模型自报题本次计0，可选择人工判定或补测。"
		}
	}
	verdict := asMap(v)
	for _, key := range []string{"fingerprint", "vision", "injection", "tools", "web", "cache", "thinking", "claude_deep", "force_cache", "deepseek_official", "kimi_kvv", "token_inflation"} {
		verdict[key] = nil
	}
	iqMap := asMap(v.IQ)
	if v.ScoringVersion == api.HubScoringVersionV15 {
		delete(verdict, "gpt_official")
		if channel != nil {
			verdict["channel"] = channel
		}
		if capability != nil {
			verdict["capability"] = capability
		}
	}
	totalMap := asMap(total)
	totalMap["complete"] = complete
	if !hasApplicable {
		totalMap["score"] = nil
		totalMap["reason"] = "本次不计总分（没有选择适用的计分项）。"
	}
	verdict["total"] = totalMap
	summary := map[string]any{"verdict": verdict, "total": totalMap, "totalScore": totalMap["score"], "parts": totalMap["parts"], "iqMax": iqMap["paper_max"], "iqScore": iqMap["score"]}
	if !normalFinish {
		store.ClearV14FinalScore(summary)
	}
	return summary
}
