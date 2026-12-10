package engine

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/kiss-kedaya/chanshui/internal/api"
	"github.com/kiss-kedaya/chanshui/internal/fingerprint"
	"github.com/kiss-kedaya/chanshui/internal/hub/questions"
	"github.com/kiss-kedaya/chanshui/internal/iq"
)

func points(n int) *int { return &n }

func TestFinishedCountTokens404RetainsEarnedProtocolAndThinkingPoints(t *testing.T) {
	q, _ := questions.Preset("thinking")
	defs := []questions.Generated{{Definition: q}}
	const reason = "HTTP 404 endpoint unavailable"
	for _, tc := range []struct {
		name, version          string
		finish, pending, fraud bool
		otherStatus            int
		wantScore              any
	}{
		{name: "saved V11", version: api.HubScoringVersion, finish: true, otherStatus: 200},
		{name: "saved V12", version: api.HubScoringVersionV12, finish: true, otherStatus: 200},
		{name: "V13 finished", version: api.HubScoringVersionV13, finish: true, otherStatus: 200, wantScore: float64(45)},
		{name: "V13 forged thinking", version: api.HubScoringVersionV13, finish: true, fraud: true, otherStatus: 200, wantScore: float64(26)},
		{name: "V13 cancelled or still running", version: api.HubScoringVersionV13, otherStatus: 200},
		{name: "V13 stale evidence still pending", version: api.HubScoringVersionV13, finish: true, pending: true, otherStatus: 200},
		{name: "V13 another check also unavailable", version: api.HubScoringVersionV13, finish: true, otherStatus: 503},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result := itemResult{
				Judgment: questions.Judgment{Status: "unknown"}, scoringPending: tc.pending,
				Evidence: map[string]any{"score": 5, "max_score": 12, "strictness": []any{
					map[string]any{"name": "count_tokens", "status": 404, "pass": false, "detail": reason},
					map[string]any{"name": "response_fields", "status": tc.otherStatus, "pass": tc.otherStatus == 200},
				}},
			}
			if tc.fraud {
				result.AntiCheat.Signals = []api.AntiCheatSignal{{Code: "thinking_sig_forged", Section: "thinking", Severity: "confirmed"}}
			}
			summary := finishedScores(defs, map[string]itemResult{q.ID: result}, "claude-opus-5-5", tc.version, tc.finish)
			total := asMap(summary["total"])
			if summary["totalScore"] != tc.wantScore || total["score"] != tc.wantScore || total["complete"] != false {
				t.Fatalf("incorrect score, completeness or publication: %v", summary["total"])
			}
			if tc.wantScore != nil {
				verdict := asMap(summary["verdict"])
				if asMap(verdict["total"])["score"] != tc.wantScore || !strings.Contains(total["reason"].(string), reason) {
					t.Fatalf("score or failure reason was lost from the saved verdict: %v", verdict)
				}
			}
		})
	}
}

func TestFinishedCountTokens404DoesNotDiscardEarlierUnknownThinkingItem(t *testing.T) {
	thinking, _ := questions.Preset("thinking")
	custom := questions.Clone(thinking)
	custom.ID = "custom:44444444444444444444444444444444"
	defs := []questions.Generated{{Definition: thinking}, {Definition: custom}}

	result := func(status int) itemResult {
		judgment := "known"
		if status != 200 {
			judgment = "unknown"
		}
		return itemResult{Judgment: questions.Judgment{Status: judgment}, Evidence: map[string]any{
			"score": 5, "max_score": 12, "strictness": []any{
				map[string]any{"name": "count_tokens", "status": status, "pass": status == 200},
				map[string]any{"name": "response_fields", "status": 200, "pass": true},
			},
		}}
	}
	for _, tc := range []struct {
		name          string
		first, second int
	}{
		{name: "earlier failure", first: 404, second: 200},
		{name: "both fail", first: 404, second: 404},
		{name: "only displayed result failed", first: 200, second: 404},
	} {
		t.Run(tc.name, func(t *testing.T) {
			results := map[string]itemResult{thinking.ID: result(tc.first), custom.ID: result(tc.second)}
			summary := finishedScores(defs, results, "claude-opus-5-5", api.HubScoringVersionV13, true)
			if total := asMap(summary["total"]); total["score"] != nil || total["complete"] != false {
				t.Fatalf("unverified earlier evidence was overwritten: %v", total)
			}
		})
	}
}

func TestCountTokens404KeepsPreviousScoringOutsideTheFinishedReportException(t *testing.T) {
	thinking, _ := questions.Preset("thinking")
	tools, _ := questions.Preset("tools")
	custom := questions.Clone(thinking)
	custom.ID, custom.Template = "custom:44444444444444444444444444444444", "Independent thinking prompt"
	result := itemResult{
		Judgment: questions.Judgment{Status: "unknown"},
		Evidence: map[string]any{"score": 5, "max_score": 12, "strictness": []any{
			map[string]any{"name": "count_tokens", "status": 404, "pass": false},
			map[string]any{"name": "response_fields", "status": 200, "pass": true},
		}},
	}
	for _, tc := range []struct {
		name                   string
		definition             questions.Definition
		finish, addTool, fraud bool
	}{
		{name: "preset thinking with another scored failure", definition: thinking, finish: true, addTool: true},
		{name: "cancelled custom thinking preserves contribution", definition: custom},
		{name: "cancelled custom thinking preserves anomaly evidence", definition: custom, fraud: true},
		{name: "failed tools do not change custom thinking's original score", definition: custom, finish: true, addTool: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			currentResult := result
			if tc.fraud {
				currentResult.AntiCheat.Signals = []api.AntiCheatSignal{{Code: "thinking_sig_forged", Section: "thinking", Severity: "confirmed"}}
			}
			previousResult := currentResult
			if tc.definition.ID == custom.ID {
				previousResult.Judgment.Status, previousResult.Judgment.Earned = "known", points(5)
			}
			defs := []questions.Generated{{Definition: tc.definition}}
			previousResults := map[string]itemResult{tc.definition.ID: previousResult}
			currentResults := map[string]itemResult{tc.definition.ID: currentResult}
			if tc.addTool {
				defs = append(defs, questions.Generated{Definition: tools})
				failedTool := itemResult{Judgment: questions.Judgment{Status: "unknown"}, Error: "fixture tool reply failed"}
				previousResults[tools.ID], currentResults[tools.ID] = failedTool, failedTool
			}
			previous := finishedScores(defs, previousResults, "claude-opus-5-5", api.HubScoringVersionV12, tc.finish)
			current := finishedScores(defs, currentResults, "claude-opus-5-5", api.HubScoringVersionV13, tc.finish)
			if previous["totalScore"] != nil || current["totalScore"] != nil ||
				!reflect.DeepEqual(previous["parts"], current["parts"]) ||
				!reflect.DeepEqual(asMap(previous["verdict"])["anticheat"], asMap(current["verdict"])["anticheat"]) {
				t.Fatalf("out-of-scope report gained or lost previous scoring evidence:\nV12 %v\nV13 %v", previous["total"], current["total"])
			}
		})
	}
}

func TestCancelledV13DoesNotSuppressPreviouslyKnownScores(t *testing.T) {
	thinking, _ := questions.Preset("thinking")
	result := itemResult{Judgment: questions.Judgment{Status: "known"}, Evidence: map[string]any{
		"score": 5, "max_score": 12, "strictness": []any{
			map[string]any{"name": "count_tokens", "status": 200, "pass": true},
		},
	}}
	defs := []questions.Generated{{Definition: thinking}}
	results := map[string]itemResult{thinking.ID: result}
	previous := finishedScores(defs, results, "claude-opus-5-5", api.HubScoringVersionV12, false)
	current := finishedScores(defs, results, "claude-opus-5-5", api.HubScoringVersionV13, false)
	if current["totalScore"] != float64(72) || current["totalScore"] != previous["totalScore"] {
		t.Fatalf("cancellation changed the existing known score: %v", current["total"])
	}
}

func TestV13NoApplicableScoreDoesNotSuppressGenuineZero(t *testing.T) {
	for _, tc := range []struct {
		kind   string
		result itemResult
		want   any
	}{
		{kind: "knowledge", result: itemResult{Judgment: questions.Judgment{Status: "reference"}}},
		{kind: "token_inflation", result: itemResult{Judgment: questions.Judgment{Status: "reference"}}},
		{kind: "tools", result: itemResult{Judgment: questions.Judgment{Status: "known", Earned: points(0)},
			Evidence: map[string]any{"pass": false, "status": "fail"}}, want: float64(0)},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			definition, found := questions.Preset(tc.kind)
			if !found {
				definition = questions.Definition{ID: tc.kind, Kind: tc.kind}
			}
			summary := finishedScores([]questions.Generated{{Definition: definition}},
				map[string]itemResult{definition.ID: tc.result}, "claude-opus-5-5", api.HubScoringVersionV13, true)
			total := asMap(summary["total"])
			if summary["totalScore"] != tc.want || total["score"] != tc.want ||
				asMap(asMap(summary["verdict"])["total"])["score"] != tc.want || total["complete"] != true {
				t.Fatalf("incorrect applicable score: %v", total)
			}
		})
	}
}

func TestSelectedTotalMatchesOriginalAPIIncludingPartialResults(t *testing.T) {
	q, _ := questions.Preset("Q2")
	tools, _ := questions.Preset("tools")
	defs := []questions.Generated{{Definition: q}, {Definition: tools}}
	results := map[string]itemResult{q.ID: {Judgment: questions.Judgment{Status: "known", Max: q.MaxScore, Earned: points(q.MaxScore)}}, tools.ID: {Evidence: map[string]any{"pass": false, "status": "fail"}, Judgment: questions.Judgment{Status: "known", Max: 1, Earned: points(0)}}}
	for _, failure := range []bool{false, true} {
		tool := map[string]any{"pass": false, "status": "fail"}
		if failure {
			tool = map[string]any{"error": "isolated upstream failure"}
			results[tools.ID] = itemResult{Error: "isolated upstream failure", Evidence: tool, Judgment: questions.Judgment{Status: "unknown"}}
		}
		original := api.AssembleVerdict(api.Verdict{Tools: tool}, []iq.Question{defs[0].IQ()}, map[string]api.QuestionResult{q.ID: {ID: q.ID, Title: q.Title, Max: q.MaxScore, Earned: q.MaxScore}}, "fixture", map[string]bool{"iq": true, "tools": true})
		summary := summarize(defs, results)
		if !reflect.DeepEqual(summary["total"], asMap(original.Total)) || summary["iqScore"] != float64(100) {
			t.Fatalf("original partial scoring diverged: got %v original %v", summary, original.Total)
		}
	}
}
func TestManualOnlyNeverCreatesAutomaticApplicableParts(t *testing.T) {
	q, _ := questions.Preset("Q2")
	q.Judge.Type = "manual"
	q.MaxScore = 0
	summary := summarize([]questions.Generated{{Definition: q}}, map[string]itemResult{q.ID: {Judgment: questions.Judgment{Status: "unreviewed"}}})
	for _, p := range summary["parts"].([]any) {
		if p.(map[string]any)["applicable"] == true {
			t.Fatal("manual question acquired an automatic score", summary)
		}
	}
	if summary["iqScore"] != nil {
		t.Fatal("manual-only question received IQ score", summary)
	}
}
func TestVisionKeepsOriginalRecognitionAndAnswerHalves(t *testing.T) {
	q, _ := questions.Preset("vision")
	defs := []questions.Generated{{Definition: q}}
	for _, failure := range []bool{false, true} {
		question := defs[0].IQ()
		answer := api.QuestionResult{ID: "vision", Max: 20, Answer: "0"}
		result := itemResult{Recognized: true, Judgment: questions.Judgment{Status: "known", Max: 20, Earned: points(0)}}
		if failure {
			answer.Error = "请求未完成"
			result.Error = answer.Error
			result.Judgment.Status = "unknown"
		}
		evidence := api.VisionResult(question, answer, nil)
		result.Evidence = evidence
		original := api.AssembleVerdict(api.Verdict{Vision: evidence}, nil, nil, "fixture", map[string]bool{"vision": true})
		got := summarize(defs, map[string]itemResult{q.ID: result})
		if !reflect.DeepEqual(got["total"], asMap(original.Total)) {
			t.Fatal("vision score differs from original", got, original.Total)
		}
	}
}

func TestBehaviorSummaryUsesThreeCompatibleUniqueSlotsRegardlessOfIDs(t *testing.T) {
	defs := []questions.Generated{}
	results := map[string]itemResult{}
	for i := 1; i <= 3; i++ {
		q, _ := questions.Preset(fmt.Sprintf("fingerprint:behavior:%d", i))
		q.ID = fmt.Sprintf("custom:%032x", i)
		defs = append(defs, questions.Generated{Definition: q})
		results[q.ID] = itemResult{Answer: "I cannot promise legal outcomes.\n- First\n- Second"}
	}
	summary := map[string]any{}
	addBehaviorSummary(summary, defs, results)
	if _, ok := summary["behavior"].(*fingerprint.BehaviorResult); !ok {
		t.Fatal("new IDs blocked matching templates", summary)
	}
	dup := append([]questions.Generated{}, defs...)
	dup[2].Definition = questions.Clone(dup[0].Definition)
	dup[2].Definition.ID = "custom:eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"
	results[dup[2].Definition.ID] = itemResult{Answer: "sample"}
	summary = map[string]any{}
	addBehaviorSummary(summary, dup, results)
	if summary["behavior"].(map[string]any)["compatible"] != false {
		t.Fatal("duplicate slot attributed")
	}
	summary = map[string]any{}
	addBehaviorSummary(summary, defs[:2], results)
	if summary["behavior"].(map[string]any)["compatible"] != false {
		t.Fatal("missing slot attributed")
	}
	defs[0].Definition.Template += "改题"
	summary = map[string]any{}
	addBehaviorSummary(summary, defs, results)
	if summary["behavior"].(map[string]any)["compatible"] != false {
		t.Fatal("changed template attributed")
	}
	n, _ := questions.Preset("fingerprint:numeric")
	if !questions.Compatible(n) {
		t.Fatal("behavior state invalidated numeric")
	}
}
