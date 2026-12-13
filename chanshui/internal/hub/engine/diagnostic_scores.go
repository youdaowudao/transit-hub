package engine

import (
	"math"
	"slices"

	"github.com/kiss-kedaya/chanshui/internal/api"
	"github.com/kiss-kedaya/chanshui/internal/integrity"
)

// diagnosticScores consumes the Hub score's actual points, including partial
// results and confirmed penalties, before the aggregate drops the IQ rows.
func diagnosticScores(v api.Verdict, total integrity.Total) (channel, capability map[string]any) {
	ac, _ := v.AntiCheat.(*api.AntiCheatVerdict)
	penalized := func(key string) bool { return ac != nil && slices.Contains(ac.PenalizedParts, key) }
	iq, _ := v.IQ.(map[string]any)
	vision, _ := v.Vision.(map[string]any)
	lines, _ := iq["per_question"].([]api.QuestionResult)
	var attempted, errors int
	for _, line := range lines {
		if !line.Skipped {
			attempted++
			if line.Error != "" {
				errors++
			}
		}
	}
	parts := slices.Clone(total.Parts)
	var iqScore, visionScore, weight, weighted int
	var hasIQ, hasVision, hasChannel, hasFingerprint bool
	for i := range parts {
		p := &parts[i]
		if !p.Applicable {
			continue
		}
		switch p.Key {
		case "iq":
			hasIQ, iqScore = true, p.Points
			p.Applicable = penalized("iq")
			p.Points = 0
		case "vision":
			hasVision, visionScore = true, p.Points
			p.Label, p.Weight, p.Points, p.MaxPoints = "识图连通", 8, 0, 1
			if p.Known && !penalized("vision") && vision["recognized"] == true && vision["plausible"] == true {
				p.Points = 1
			}
		default:
			hasChannel = true
			if p.Key == "fingerprint" {
				hasFingerprint = p.Known && p.Points == p.MaxPoints
			}
		}
		// Compose counts earned points on partially completed checks. Restore
		// the original completeness flags on the returned breakdown below.
		p.Known = true
	}
	if hasChannel {
		score := integrity.Compose(parts)
		complete := true
		for i := range score.Parts {
			p := &score.Parts[i]
			p.Known = p.Applicable && total.Parts[i].Known
			if p.Applicable && !p.Known {
				complete = false
			}
		}
		score.Reason = "渠道表现看接口、数字指纹和识图连通情况。普通推理得分不影响这一项，已确认的回放仍计 0 分。"
		channel = asMap(score)
		channel["complete"] = complete
	}
	if !hasIQ && !hasVision {
		return channel, nil
	}
	capability = map[string]any{"max": float64(100), "low_alert": false}
	if hasIQ {
		weight += 24
		weighted += 24 * iqScore
		capability["iq_score"] = float64(iqScore)
		capability["iq_complete"] = iq["complete"] == true
		measured, measuredIQ := iq["score"].(int)
		capability["low_alert"] = measuredIQ && attempted > errors && errors*2 <= attempted && measured < 40 && !hasFingerprint
	}
	if hasVision {
		weight += 15
		weighted += 15 * visionScore
		read, _ := vision["answer_score"].(float64)
		if visionScore == 0 {
			read = 0
		}
		capability["vision_score"] = float64(visionScore)
		capability["vision_read"], capability["vision_read_max"] = read, float64(50)
	}
	capability["score"] = math.Round(float64(weighted) / float64(weight))
	return channel, capability
}
