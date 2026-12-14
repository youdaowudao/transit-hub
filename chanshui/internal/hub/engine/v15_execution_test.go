package engine

import (
	"encoding/json"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/kiss-kedaya/chanshui/internal/api"
	"github.com/kiss-kedaya/chanshui/internal/hub/questions"
	"github.com/kiss-kedaya/chanshui/internal/hub/store"
)

func TestV15ClientGateStopsDependentRequests(t *testing.T) {
	mixed := []string{"Q2"}
	for _, q := range questions.ModelKnowledge() {
		mixed = append(mixed, q.ID)
	}
	for _, tc := range []struct {
		name         string
		ids          []string
		conversation bool
	}{
		{"knowledge-preflight", mixed, false},
		{"knowledge-only", mixed[1:], false},
		{"conversation-opener", []string{"Q2", "Q6"}, true},
		{"forbidden-preflight", []string{"Q2", "tools"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, o, id, c := astraReport(t, "chat", tc.conversation, tc.ids...)
			const reason = "Please use the official Codex client"
			var calls atomic.Int32
			tr := fixtureTransport(func(req *http.Request) (*http.Response, error) {
				calls.Add(1)
				if tc.name == "forbidden-preflight" {
					return upstreamFixtureResponse(req, 403, "application/json", `{"error":{"message":"`+reason+`"}}`), nil
				}
				return fixtureResponse(req, reason), nil
			})
			if err := RunOne(t.Context(), s, o, id, c, Config{DisableBankSync: true, Transport: tr}); err != nil {
				t.Fatal(err)
			}
			var detail bool
			var rows int
			var cursor string
			for {
				page, err := s.ListItems(t.Context(), o, id, store.Filters{Cursor: cursor})
				if err != nil {
					t.Fatal(err)
				}
				for _, item := range page.Items {
					if item.Status == "running" || item.Status == "queued" {
						t.Errorf("unfinished item %s", item.Status)
					}
					detail = detail || strings.Contains(string(item.Result), reason)
					rows++
				}
				cursor = page.NextCursor
				if cursor == "" {
					break
				}
			}
			_, m := readScoringReport(t, s, o, id)
			if calls.Load() != 1 || m["attempts"] != float64(1) || !detail || rows != len(tc.ids) {
				t.Errorf("calls=%d attempts=%v reason=%t rows=%d/%d", calls.Load(), m["attempts"], detail, rows, len(tc.ids))
			}
		})
	}
}

func TestV15ProtocolScoringAndRetry(t *testing.T) {
	for _, tc := range []struct {
		name        string
		strict      int
		pass        float64
		score       float64
		retry       bool
		softFailure bool
	}{
		{"rate-limited", 429, 2, 66, true, false},
		{"accepted-invalid", 200, 0, 0, false, false},
		{"rejected-invalid", 400, 3, 100, false, false},
		{"encrypted-check-limited", 400, 3, 100, true, true},
	} {
		t.Run(tc.name, withRetryClock(func(t *testing.T) {
			s, o, id, c := astraReport(t, "openai", false, "gpt_official")
			var calls atomic.Int32
			tr := fixtureTransport(func(req *http.Request) (*http.Response, error) {
				calls.Add(1)
				var body map[string]any
				if e := json.NewDecoder(req.Body).Decode(&body); e != nil {
					return nil, e
				}
				if body["include"] != nil && tc.softFailure {
					return upstreamFixtureResponse(req, 429, "application/json", `{"error":{"message":"too many requests"}}`), nil
				}
				if body["temperature"] != nil && tc.strict != 200 {
					return upstreamFixtureResponse(req, tc.strict, "application/json", `{"error":{"message":"fixture temperature rejection"}}`), nil
				}
				if body["reasoning"] != nil && body["include"] == nil {
					return upstreamFixtureResponse(req, 400, "application/json", `{"error":{"message":"reasoning effort invalid"}}`), nil
				}
				const stream = `data: {"type":"response.created","response":{"id":"resp_test","object":"response"}}

data: {"type":"response.completed","response":{"id":"resp_test","object":"response","status":"completed","service_tier":"default","usage":{"input_tokens":20,"output_tokens":4},"output":[{"type":"message","content":[{"type":"output_text","text":"OK"}]}]}}

`
				return upstreamFixtureResponse(req, 200, "text/event-stream", stream), nil
			})
			if e := RunOne(t.Context(), s, o, id, c, Config{DisableBankSync: true, Transport: tr}); e != nil {
				t.Fatal(e)
			}
			_, summary := readScoringReport(t, s, o, id)
			v := asMap(summary["verdict"])
			p := partOf(t, summary, "gpt_official")
			usage := asMap(v["usage"])
			wantCalls := int32(4)
			if tc.retry {
				wantCalls++
			}
			if calls.Load() != wantCalls || usage["requests"] != float64(wantCalls) || summary["attempts"] != float64(wantCalls) ||
				p["known"] != (tc.strict != 429) || p["max_points"] != float64(3) || p["points"] != tc.pass ||
				asMap(v["channel"])["score"] != tc.score || summary["totalScore"] != tc.score || v["capability"] != nil {
				t.Errorf("calls %d usage %v part %v scores %v %v", calls.Load(), usage, p, summary["totalScore"], asMap(v["channel"])["score"])
			}
			wantUsage := float64(48)
			if tc.strict == 200 {
				wantUsage += 24
			}
			if tc.softFailure {
				wantUsage -= 24
			}
			if usage["total_tokens"] != wantUsage {
				t.Errorf("actual usage %v, want %v", usage, wantUsage)
			}
			if tc.retry {
				if _, e := s.RetryReport(t.Context(), o, store.RetryRequest{ReportID: id, RetryID: strings.Repeat("b", 32), ItemIDs: []string{"gpt_official"}}); e != nil {
					t.Fatal(e)
				}
				_, pending := readScoringReport(t, s, o, id)
				if pending["totalScore"] != nil || asMap(pending["verdict"])["channel"] != nil {
					t.Error("pending retry still displays final scores")
				}
			}
		}))
	}
}

func TestV15ProtocolInapplicableMakesNoRequest(t *testing.T) {
	for _, protocol := range []string{"chat", "anthropic"} {
		s, o, id, c := astraReport(t, protocol, false, "gpt_official")
		tr := fixtureTransport(func(req *http.Request) (*http.Response, error) {
			t.Error("request despite incompatible protocol", protocol)
			return fixtureResponse(req, "OK"), nil
		})
		if e := RunOne(t.Context(), s, o, id, c, Config{DisableBankSync: true, Transport: tr}); e != nil {
			t.Fatal(e)
		}
		_, summary := readScoringReport(t, s, o, id)
		if summary["attempts"] != float64(0) || summary["totalScore"] != nil || asMap(summary["verdict"])["channel"] != nil {
			t.Errorf("protocol %q unexpectedly scored", protocol)
		}
	}
}

func TestV15ManualJudgmentRecomputesSavedDiagnosticScores(t *testing.T) {
	s, o, id, c := astraReport(t, "chat", false, "Q10", "vision", "tools")
	_, snap, err := s.LoadRun(t.Context(), o, id)
	if err != nil {
		t.Fatal(err)
	}
	var answer string
	for _, item := range snap.Questions {
		if item.Definition.ID == "vision" {
			answer = item.Expected
		}
	}
	var calls atomic.Int32
	tr := fixtureTransport(func(req *http.Request) (*http.Response, error) {
		calls.Add(1)
		var body map[string]any
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
			return nil, err
		}
		b, _ := json.Marshal(body["messages"])
		if strings.Contains(string(b), "image_url") {
			return fixtureResponse(req, answer), nil
		}
		return fixtureResponse(req, "这是合成的模型自报"), nil
	})
	if e := RunOne(t.Context(), s, o, id, c, Config{DisableBankSync: true, Transport: tr}); e != nil {
		t.Fatal(e)
	}
	before := calls.Load()
	for _, tc := range []struct {
		verdict string
		score   float64
		alert   bool
	}{
		{"pass", 100, false},
		{"fail", 38, true},
	} {
		r, e := s.JudgeItem(t.Context(), o, store.JudgeRequest{ReportID: id, ItemID: "Q10", Verdict: tc.verdict}, RescoreSummary)
		if e != nil {
			t.Fatal(e)
		}
		var summary map[string]any
		if e := json.Unmarshal(r.Summary.Summary, &summary); e != nil {
			t.Fatal(e)
		}
		v := asMap(summary["verdict"])
		cap, channel := asMap(v["capability"]), asMap(v["channel"])
		if cap["score"] != tc.score || cap["vision_read"] != float64(50) || cap["vision_score"] != float64(100) || cap["low_alert"] != tc.alert || channel["score"] != float64(44) || calls.Load() != before {
			t.Errorf("%s capability=%v channel=%v calls=%d/%d", tc.verdict, cap, channel["score"], calls.Load(), before)
		}
	}
}

func TestV15LowScoreNeedsMeasurementAndNoNumericSupport(t *testing.T) {
	var defs []questions.Generated
	results := map[string]itemResult{}
	for _, id := range []string{"Q2", "Q3", "fingerprint:numeric"} {
		def, _ := questions.Preset(id)
		defs = append(defs, questions.Generated{Definition: def})
		results[id] = itemResult{Judgment: questions.Judgment{Status: "known", Earned: points(0)}}
	}
	results["Q2"] = itemResult{Judgment: questions.Judgment{Status: "unknown"}, Error: "timed out"}
	for _, state := range []string{"match", "mismatch", "unconfirmed", "unavailable"} {
		results["fingerprint:numeric"] = itemResult{Judgment: questions.Judgment{Status: "reference"}, Evidence: map[string]any{"match_state": state, "basis": "numeric"}}
		m := finishedScores(defs, results, astraModel, astraV15, true)
		v := asMap(m["verdict"])
		if asMap(v["capability"])["low_alert"] != (state != "match") || (v["channel"] == nil) != (state == "unavailable") {
			t.Errorf("unexpected diagnostic for %s: %v", state, asMap(v["capability"]))
		}
	}
	v := asMap(finishedScores(defs, results, astraModel, api.HubScoringVersionV14, true)["verdict"])
	if v["capability"] != nil || v["channel"] != nil {
		t.Error("old report gained V15 scoring")
	}
}

func TestV15ZeroUsageReplayNeedsTwoScoredAnswers(t *testing.T) {
	var defs []questions.Generated
	results := map[string]itemResult{}
	for _, id := range []string{"Q2", "Q3", "tools"} {
		def, _ := questions.Preset(id)
		defs = append(defs, questions.Generated{Definition: def})
		r := itemResult{Judgment: questions.Judgment{Status: "known", Earned: points(def.MaxScore)}}
		if id == "tools" {
			r.Evidence = map[string]any{"pass": true}
		} else {
			r.AntiCheat.IQ = &api.IQObservation{AnswerPresent: true, ZeroTokenConfirmed: true, Ms: 42}
		}
		results[id] = r
	}
	check := func(version string, want bool) {
		v := asMap(finishedScores(defs, results, astraModel, version, true)["verdict"])
		if (asMap(v["anticheat"])["detected"] == true) != want {
			t.Errorf("unexpected replay: %v", v["anticheat"])
		}
		if version == astraV15 {
			ch := asMap(v["channel"])
			if want && (ch["score"] != float64(29) || asMap(v["capability"])["score"] != float64(0)) || !want && ch["score"] != float64(100) {
				t.Errorf("incorrect channel after penalty %v", ch["score"])
			}
		}
	}
	check(astraV15, true)
	r := results["Q3"]
	r.Judgment.Earned = points(0)
	results["Q3"] = r
	check(astraV15, false)
	check(api.HubScoringVersionV14, true)
}

func TestV15EditedNumericNeverContributesToScore(t *testing.T) {
	q, _ := questions.Preset("fingerprint:numeric")
	q.Template += " 编辑过的提示"
	if err := questions.Validate(q); err != nil {
		t.Fatal(err)
	}
	defs := []questions.Generated{{Definition: q}}
	for _, r := range []itemResult{
		{Judgment: questions.Judgment{Status: "not_applicable"}},
		{Error: "sample failed", Judgment: questions.Judgment{Status: "unknown"}},
	} {
		summary := finishedScores(defs, map[string]itemResult{q.ID: r}, astraModel, astraV15, true)
		if summary["totalScore"] != nil || asMap(summary["verdict"])["channel"] != nil || partOf(t, summary, "fingerprint")["applicable"] != false {
			t.Error("edited sampling contributed to score")
		}
	}
}
