package api

import (
	"encoding/json"
	"strings"

	"github.com/kiss-kedaya/chanshui/internal/gateway"
	"github.com/kiss-kedaya/chanshui/internal/integrity"
)

// claudeChannelParts scores the Claude-only channel evidence: the protocol
// strictness probes that ride along with the thinking audit, the opt-in deep
// audit, and the opt-in forced-cache measurement.
//
// Selected applicable checks retain their denominator when evidence is missing
// because of a temporary failure. A partial or wholly unavailable section is
// unknown, and must not reweight the remaining successes into a perfect total.
func checkedPart(key, label string, value any, listKey string, hard bool) integrity.Part {
	part, _ := scoreChecks(key, label, value, listKey, hard, false)
	return part
}

// HubCountTokens404Score retains the missing endpoint in the denominator
// without treating it as verified. Other unknown checks keep their old rules.
func HubCountTokens404Score(value map[string]any) (points, max int, reason string) {
	part, reason := scoreChecks("strictness", "", value, "strictness", false, true)
	if !part.Known || part.MaxPoints < 2 || reason == "" {
		return 0, 0, ""
	}
	return part.Points, part.MaxPoints, reason
}

func scoreChecks(key, label string, value any, listKey string, hard, scoreCountTokens404 bool) (integrity.Part, string) {
	p := integrity.Part{Key: key, Label: label, Applicable: true, MaxPoints: 1}
	m, _ := value.(map[string]any)
	if m == nil {
		return p, ""
	}
	list, _ := m[listKey].([]any)
	unknown := len(list) == 0
	points, max := 0, 0
	countTokens404 := ""
	for _, raw := range list {
		check, _ := raw.(map[string]any)
		if check == nil {
			unknown = true
			continue
		}
		status, _ := asInt(check["status"])
		skipped, _ := check["skipped"].(bool)
		soft, _ := check["soft"].(bool)
		if hard && soft {
			continue
		}
		if skipped {
			if notObservable, _ := check["not_observable"].(bool); key == "deep" && status == 200 && notObservable {
				continue
			}
			detail, _ := check["detail"].(string)
			explicit := status == 0 && (strings.Contains(detail, "没有可用签名") || strings.Contains(detail, "未提供") || strings.Contains(detail, "不适用") || strings.Contains(detail, "仅适用") || strings.Contains(detail, "仅在") || strings.Contains(detail, "K3") || strings.Contains(detail, "第三方") || strings.Contains(detail, "无需"))
			if !explicit {
				unknown = true
			}
			continue
		}
		if scoreCountTokens404 && status == 404 && check["name"] == gateway.CountTokensCheckName && check["pass"] == false {
			if countTokens404 != "" {
				unknown = true
				continue
			}
			max++
			countTokens404, _ = check["detail"].(string)
			if countTokens404 == "" {
				countTokens404 = "HTTP 404"
			}
			continue
		}
		if status == 0 || status == 404 || status == 408 || status == 429 || status >= 500 {
			unknown = true
			continue
		}
		max++
		if pass, _ := check["pass"].(bool); pass {
			points++
		}
	}
	if max > 0 {
		p.Points, p.MaxPoints = points, max
	}
	p.Known = max > 0 && !unknown
	if softland, _ := m["softland_detected"].(bool); softland {
		p.Points = 0
	}
	return p, countTokens404
}

// V14 counts actual applicable results, including failed validation, rather
// than discarding a section's verified subchecks. The Known flag remains the
// evidence-completeness flag; the engine composes the finished report's
// actual points independently of it.
func v14CheckedPart(key, label string, value any, listKey string) integrity.Part {
	p := integrity.Part{Key: key, Label: label, Applicable: true, MaxPoints: 1}
	m, _ := value.(map[string]any)
	list, _ := m[listKey].([]any)
	if len(list) == 0 {
		return p
	}
	p.Known = true
	p.Points, p.MaxPoints = 0, 0
	for _, raw := range list {
		check, _ := raw.(map[string]any)
		if check == nil {
			p.MaxPoints++
			p.Known = false
			continue
		}
		status, _ := asInt(check["status"])
		if check["not_applicable"] == true || check["soft"] == true ||
			(status == 200 && check["not_observable"] == true) {
			continue
		}
		p.MaxPoints++
		pass, _ := check["pass"].(bool)
		// The DeepSeek fingerprint comparison is evaluated from already
		// collected evidence, not from a separate HTTP request.
		local := key == "deepseek_official" && check["name"] == "system_fingerprint"
		// An explicit Responses 404/405 is a verified failure. The auto
		// protocol path marks the same endpoint not_applicable above.
		closedResponses := key == "gpt_official" && check["name"] == "responses_wire" && (status == 404 || status == 405)
		networkFailure := !local && !closedResponses && (status == 401 || status == 403 || (!pass &&
			(status == 0 || status == 404 || status == 408 || status == 409 ||
				status == 425 || status == 429 || status >= 500)))
		if check["skipped"] == true || networkFailure {
			p.Known = false
			continue
		}
		if pass {
			p.Points++
		}
	}
	if p.MaxPoints == 0 {
		p.Applicable = false
	}
	if m["softland_detected"] == true {
		p.Points = 0
	}
	return p
}

func checkedPartForVersion(version, key, label string, value any, listKey string, hard bool) integrity.Part {
	if UsesHubV14Scoring(version) {
		return v14CheckedPart(key, label, value, listKey)
	}
	return checkedPart(key, label, value, listKey, hard)
}

func claudeChannelParts(v Verdict, model string, thinkingSelected bool) []integrity.Part {
	if !gateway.IsClaude(model) {
		return nil
	}
	var parts []integrity.Part
	if thinkingSelected {
		parts = append(parts, checkedPartForVersion(v.ScoringVersion, "strictness", "协议校验", v.Thinking, "strictness", false))
	}
	if v.ClaudeDeep != nil {
		parts = append(parts, checkedPartForVersion(v.ScoringVersion, "deep", "深度体检", v.ClaudeDeep, "checks", false))
	}
	if v.ForceCache != nil {
		points, max, ok := forceCachePoints(v.ForceCache)
		if UsesHubV14Scoring(v.ScoringVersion) {
			points, max, ok = forceCachePointsV14(v.ForceCache)
		}
		parts = append(parts, integrity.Part{Key: "forcecache", Label: "强制缓存", Applicable: true, Known: ok, Points: points, MaxPoints: max})
	}
	return parts
}
func deepseekChannelParts(v Verdict, model string, selected map[string]bool) []integrity.Part {
	if !gateway.IsDeepSeek(model) || selected != nil && !selected["deepseek_official"] {
		return nil
	}
	return []integrity.Part{checkedPartForVersion(v.ScoringVersion, "deepseek_official", "DeepSeek 渠道校验", v.DeepSeekOfficial, "checks", true)}
}
func kimiChannelParts(v Verdict, model string, selected map[string]bool) []integrity.Part {
	if !gateway.IsKimi(model) || selected != nil && !selected["kimi_kvv"] {
		return nil
	}
	return []integrity.Part{checkedPartForVersion(v.ScoringVersion, "kimi_kvv", "Kimi KVV 校验", v.KimiKVV, "checks", true)}
}
func HubSpecialUnknown(kind string, evidence any, model string) bool {
	return HubSpecialUnknownForVersion(kind, evidence, model, "")
}

func HubSpecialUnknownForVersion(kind string, evidence any, model, version string) bool {
	m, ok := evidence.(map[string]any)
	if !ok {
		raw, _ := json.Marshal(evidence)
		_ = json.Unmarshal(raw, &m)
	}
	var p integrity.Part
	switch kind {
	case "cache_force":
		_, _, known := forceCachePoints(m)
		if UsesHubV14Scoring(version) {
			_, _, known = forceCachePointsV14(m)
		}
		return !known
	case "claude_deep":
		p = checkedPartForVersion(version, "deep", "", m, "checks", false)
	case "deepseek_official", "kimi_kvv", "gpt_official":
		p = checkedPartForVersion(version, kind, "", m, "checks", true)
	case "thinking":
		p = checkedPartForVersion(version, "strictness", "", m, "strictness", false)
	default:
		return false
	}
	return p.Applicable && !p.Known
}

// countHardChecks counts passes among non-skipped, non-soft checks.
func countHardChecks(list any) (points, max int) {
	items, _ := list.([]any)
	for _, item := range items {
		check, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if skipped, _ := check["skipped"].(bool); skipped {
			continue
		}
		if soft, _ := check["soft"].(bool); soft {
			continue
		}
		max++
		if pass, _ := check["pass"].(bool); pass {
			points++
		}
	}
	return points, max
}

// countChecks counts passes among the checks that were not skipped.
func countChecks(list any) (points, max int) {
	items, _ := list.([]any)
	for _, item := range items {
		check, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if skipped, _ := check["skipped"].(bool); skipped {
			continue
		}
		max++
		if pass, _ := check["pass"].(bool); pass {
			points++
		}
	}
	return points, max
}

// forceCachePoints scores the forced-cache measurement out of 3: the upstream
// does not write cache on its own (1), an explicit 5-minute cache_control lands
// in the 5-minute tier (1) and an explicit 1-hour one lands in the 1-hour tier
// (1). A forced upstream scores 0. No verdict (outage, odd sample) is not scored.
func forceCachePoints(v any) (points, max int, ok bool) {
	m, isMap := v.(map[string]any)
	if !isMap {
		return 0, 0, false
	}
	forced, known := m["forced"].(bool)
	if !known {
		return 0, 0, false
	}
	if forced {
		return 0, 3, true
	}
	points = 1
	for _, key := range []string{"tier_5m", "tier_1h"} {
		hit, exists := m[key].(bool)
		if !exists {
			return 0, 3, false
		}
		if hit {
			points++
		}
	}
	return points, 3, true
}

// The three independent pieces of forced-cache evidence retain any points
// already obtained. A proved forced upstream still scores zero for the group.
func forceCachePointsV14(v any) (points, max int, ok bool) {
	m, _ := v.(map[string]any)
	forced, known := m["forced"].(bool)
	if forced {
		return 0, 3, true
	}
	if known {
		points = 1
	}
	for _, key := range []string{"tier_5m", "tier_1h"} {
		hit, exists := m[key].(bool)
		known = known && exists
		if hit {
			points++
		}
	}
	return points, 3, known
}
