package api

import (
	"fmt"
	"github.com/kiss-kedaya/chanshui/internal/gateway"
	"sort"
	"strings"
	"unicode/utf8"
)

// IQObservation is bounded physical evidence. The current score is supplied
// separately when assembling a report, including after a manual judgment.
type IQObservation struct {
	AnswerPresent      bool  `json:"answerPresent"`
	ThinkingPresent    bool  `json:"thinkingPresent"`
	SignaturePresent   bool  `json:"signaturePresent"`
	ZeroTokenConfirmed bool  `json:"zeroTokenConfirmed"`
	Ms                 int64 `json:"ms"`
	FirstByteMs        int64 `json:"firstByteMs"`
}
type HubAntiCheatEvidence struct {
	Signals []AntiCheatSignal `json:"signals,omitempty"`
	IQ      *IQObservation    `json:"iq,omitempty"`
}

func ObserveHubAntiCheat(kind string, evidence any, answer, thinking, signature string, m *gateway.Metrics, model string, completeNumericSamples []int, version ...string) HubAntiCheatEvidence {
	v15 := len(version) > 0 && version[0] == HubScoringVersionV15
	out := HubAntiCheatEvidence{}
	if kind == "iq" && m != nil {
		if v15 && gateway.IsClientGateReply(answer) {
			return out
		}
		out.IQ = &IQObservation{AnswerPresent: strings.TrimSpace(answer) != "", ThinkingPresent: strings.TrimSpace(thinking) != "", SignaturePresent: strings.TrimSpace(signature) != "", ZeroTokenConfirmed: gateway.ZeroTokenConfirmed(*m), Ms: m.Ms, FirstByteMs: m.FirstByteMs}
		return out
	}
	v := Verdict{}
	switch kind {
	case "fingerprint_numeric":
		if v15 && completeNumericSamples == nil {
			completeNumericSamples = []int{}
		}
		v.Fingerprint = evidence
	case "thinking":
		v.Thinking = evidence
	case "vision":
		v.Vision = evidence
	case "tools":
		v.Tools = evidence
	}
	if ac := evaluateAntiCheatWithNumericSamples(v, model, completeNumericSamples); ac != nil {
		out.Signals = ac.Signals
	}
	return out
}
func AssembleHubAntiCheat(observations map[string]HubAntiCheatEvidence, earned map[string]int, model string, version ...string) *AntiCheatVerdict {
	v15 := len(version) > 0 && version[0] == HubScoringVersionV15
	signals := map[string]AntiCheatSignal{}
	suspects := []string{}
	for id, ev := range observations {
		for _, sig := range ev.Signals {
			sig.Detail = boundedSignal(sig.Detail)
			signals[sig.Code+"/"+sig.Section] = sig
		}
		q := ev.IQ
		if q == nil || !q.AnswerPresent || !q.ZeroTokenConfirmed || (v15 && earned[id] <= 0) {
			continue
		}
		delta := q.Ms - q.FirstByteMs
		if delta < 0 {
			delta = -delta
		}
		if q.Ms > 0 && q.FirstByteMs > 0 && delta <= 10 || q.Ms > 0 && q.Ms < 500 || gateway.IsClaude(model) && !q.ThinkingPresent && !q.SignaturePresent && earned[id] > 0 {
			suspects = append(suspects, id)
		}
	}
	if len(suspects) >= 2 {
		sort.Strings(suspects)
		signals["iq_zero_token_replay/iq"] = AntiCheatSignal{Code: "iq_zero_token_replay", Section: "iq", Severity: "confirmed", Title: "推理题零 token 本地回放", Detail: boundedSignal(fmt.Sprintf("%d 道题（%s）回传的输入和输出均为0，其他已报告的用量也为0，且呈现瞬发或缺失思维链。", len(suspects), strings.Join(suspects, "、")))}
	}
	if len(signals) == 0 {
		return nil
	}
	keys := []string{}
	parts := map[string]bool{}
	for key, sig := range signals {
		keys = append(keys, key)
		parts[sig.Section] = true
	}
	sort.Strings(keys)
	ac := &AntiCheatVerdict{Detected: true, ConfirmedCount: len(keys)}
	for _, key := range keys {
		if len(ac.Signals) < 32 {
			ac.Signals = append(ac.Signals, signals[key])
		}
	}
	for p := range parts {
		ac.PenalizedParts = append(ac.PenalizedParts, p)
	}
	sort.Strings(ac.PenalizedParts)
	ac.Summary = fmt.Sprintf("检测到%d项作假证据，对应板块已按0分计入；人工判题不会移除原回包证据。", ac.ConfirmedCount)
	return ac
}
func boundedSignal(s string) string {
	if len(s) <= 512 {
		return s
	}
	s = s[:509]
	for !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s + "…"
}
