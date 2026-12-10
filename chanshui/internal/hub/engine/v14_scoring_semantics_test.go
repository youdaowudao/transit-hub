package engine

import (
	"encoding/json"
	"github.com/kiss-kedaya/chanshui/internal/deepseekcheck"
	"github.com/kiss-kedaya/chanshui/internal/hub/store"
	"strings"
	"testing"

	"github.com/kiss-kedaya/chanshui/internal/api"
	"github.com/kiss-kedaya/chanshui/internal/hub/questions"
)

func partOf(t *testing.T, summary map[string]any, key string) map[string]any {
	t.Helper()
	for _, raw := range slice(summary["parts"]) {
		part := asMap(raw)
		if part["key"] == key {
			return part
		}
	}
	t.Fatalf("no part %s", key)
	return nil
}

func TestV14IQFailureAndIdentityDoNotEraseEarnedPaper(t *testing.T) {
	q2, _ := questions.Preset("Q2")
	identity := identityDefinition().Definition
	defs := []questions.Generated{{Definition: q2}, {Definition: identity}}
	results := map[string]itemResult{
		q2.ID:       {Judgment: questions.Judgment{Status: "known", Earned: points(q2.MaxScore)}},
		identity.ID: {Judgment: questions.Judgment{Status: "unknown"}, Error: "实际失败"},
	}
	s := finishedScores(defs, results, "gpt-6.2-sol", api.HubScoringVersionV14, true)
	want := float64(67)
	if s["iqMax"] != float64(15) || s["iqScore"] != want || s["totalScore"] != want || s["complete"] != false {
		t.Fatalf("partial paper should retain its achieved scores: %v", s)
	}
	p := partOf(t, s, "iq")
	if p["known"] != false || p["points"] != want || p["contribution"] != want {
		t.Fatalf("missing identity erased valid IQ: %v", p)
	}
	delete(results, q2.ID)
	s = finishedScores(defs, results, "gpt-6.2-sol", api.HubScoringVersionV14, true)
	if s["totalScore"] != float64(0) || s["iqScore"] != float64(0) {
		t.Fatalf("all failed applicable paper must yield numeric zero: %v", s)
	}
}

func TestV14ReferenceOnlyAndSelectedFailureHaveDifferentTotals(t *testing.T) {
	knowledge := questions.CurrentKnowledge()[0]
	deep, _ := questions.Preset("claude_deep")
	results := map[string]itemResult{
		knowledge.ID: {Judgment: questions.Judgment{Status: "unknown"}, Error: "knowledge failure"},
		deep.ID:      {Judgment: questions.Judgment{Status: "reference"}, Evidence: map[string]any{"checks": []any{map[string]any{"status": 200, "not_observable": true, "skipped": true}}}},
	}
	defs := []questions.Generated{{Definition: knowledge}, {Definition: deep}}
	s := finishedScores(defs, results, "claude-opus-5-5", api.HubScoringVersionV14, true)
	if s["totalScore"] != nil || partOf(t, s, "deep")["applicable"] != false || asMap(s["total"])["complete"] != true {
		t.Fatalf("reference-only report should have no total, while separate run completeness may be false: %v", s)
	}
	results[deep.ID] = itemResult{Judgment: questions.Judgment{Status: "unknown"}, Error: "not obtained"}
	s = finishedScores(defs, results, "claude-opus-5-5", api.HubScoringVersionV14, true)
	if s["totalScore"] != float64(0) || partOf(t, s, "deep")["applicable"] != true {
		t.Fatalf("missing selected group should retain its weight: %v", s)
	}
}

func TestV14IndependentPartsUseLastApplicableResultAndPreserveAntiCheat(t *testing.T) {
	thinking, _ := questions.Preset("thinking")
	other := questions.Clone(thinking)
	other.ID = "custom:44444444444444444444444444444444"
	defs := []questions.Generated{{Definition: thinking}, {Definition: other}}
	valid := itemResult{Judgment: questions.Judgment{Status: "unknown"}, Evidence: map[string]any{"score": 12, "max_score": 12, "strictness": []any{
		map[string]any{"name": "count_tokens", "status": 404, "skipped": true},
		map[string]any{"status": 200, "pass": true},
	}}}
	failed := itemResult{Error: "fixture failed", Judgment: questions.Judgment{Status: "unknown"}}
	s := finishedScores(defs, map[string]itemResult{thinking.ID: valid, other.ID: failed}, "claude-opus-5-5", api.HubScoringVersionV14, true)
	if s["totalScore"] != float64(0) || partOf(t, s, "thinking")["points"] != float64(0) {
		t.Fatalf("a failed last definition used the previous independent score: %v", s)
	}
	valid.AntiCheat.Signals = []api.AntiCheatSignal{{Code: "thinking_sig_forged", Section: "thinking", Severity: "confirmed"}}
	s = finishedScores(defs, map[string]itemResult{thinking.ID: failed, other.ID: valid}, "claude-opus-5-5", api.HubScoringVersionV14, true)
	if partOf(t, s, "thinking")["points"] != float64(0) || partOf(t, s, "strictness")["points"] != float64(1) || partOf(t, s, "strictness")["max_points"] != float64(2) {
		t.Fatalf("valid anti-cheat and protocol evidence were not kept independently: %v", s)
	}
}

func TestV14LocalCheckIdentitySurvivesCredentialRedaction(t *testing.T) {
	q, _ := questions.Preset("deepseek_official")
	original := itemResult{
		Judgment: questions.Judgment{Status: "reference"},
		Evidence: deepseekcheck.Verdict{Checks: []deepseekcheck.Check{
			{Name: "system_fingerprint", Title: "系统指纹基线", Pass: false, Detail: "fixture fingerprint secret"},
		}},
	}
	// The public service-generated discriminator is restored, but not the
	// actual untrusted detail containing the fixture key.
	saved, err := json.Marshal(cleanRunItem(original, "fingerprint", api.HubScoringVersionV14))
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := savedResult(saved)
	if err != nil {
		t.Fatal(err)
	}
	check := asMap(slice(asMap(decoded.Evidence)["checks"])[0])
	if check["name"] != "system_fingerprint" || strings.Contains(check["detail"].(string), "fingerprint") {
		t.Fatalf("static local check identity or private detail corrupted: %v", check)
	}
	defs := []questions.Generated{{Definition: q}}
	first := finishedScores(defs, map[string]itemResult{q.ID: original}, "deepseek-v4", api.HubScoringVersionV14, true)
	again, err := RescoreSummary(defs, map[string]store.Item{q.ID: {Status: "done", Result: saved}}, "deepseek-v4", api.HubScoringVersionV14, "done")
	if err != nil {
		t.Fatal(err)
	}
	if partOf(t, first, "deepseek_official")["known"] != true || partOf(t, again, "deepseek_official")["known"] != true || again["totalScore"] != first["totalScore"] {
		t.Fatalf("local comparison changed when recomputing saved evidence")
	}
}

func TestV14SavedErrorPreservesIndependentProtocolDuringRescore(t *testing.T) {
	q, _ := questions.Preset("thinking")
	defs := []questions.Generated{{Definition: q}}
	result := itemResult{Error: "fixture step failed before thought score", Judgment: questions.Judgment{Status: "unknown"},
		Evidence: map[string]any{"strictness": []any{map[string]any{"status": 200, "pass": true}, map[string]any{"status": 404, "skipped": true}}}}
	raw, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	summary, err := RescoreSummary(defs, map[string]store.Item{q.ID: {Status: "error", Result: raw}}, "claude-opus-5-5", api.HubScoringVersionV14, "partial")
	if err != nil {
		t.Fatal(err)
	}
	if partOf(t, summary, "strictness")["points"] != float64(1) || partOf(t, summary, "thinking")["points"] != float64(0) {
		t.Fatalf("saved protocol evidence erased: %v", summary["parts"])
	}
	pending, err := RescoreSummary(defs, map[string]store.Item{q.ID: {Status: "queued", Result: raw}}, "claude-opus-5-5", api.HubScoringVersionV14, "queued")
	if err != nil {
		t.Fatal(err)
	}
	if pending["totalScore"] != nil || partOf(t, pending, "strictness")["points"] != float64(0) {
		t.Fatalf("prior queued item evidence counted as latest: %v", pending["parts"])
	}
}
