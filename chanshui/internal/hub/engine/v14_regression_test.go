package engine

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/kiss-kedaya/chanshui/internal/hub/questions"
	"github.com/kiss-kedaya/chanshui/internal/hub/store"
)

func TestV14ProductionCombinationKeepsValidSubscores(t *testing.T) {
	thinking, _ := questions.Preset("thinking")
	cache, _ := questions.Preset("cache")
	deep, _ := questions.Preset("claude_deep")
	defs := []questions.Generated{{Definition: thinking}, {Definition: cache}, {Definition: deep}}
	checks := make([]any, 0, 17)
	for i := 0; i < 17; i++ {
		check := map[string]any{"name": "fixture", "status": 200, "pass": i < 3}
		if i == 16 {
			check["name"], check["status"], check["skipped"] = "count_tokens", 404, true
		}
		checks = append(checks, check)
	}
	results := map[string]itemResult{
		thinking.ID: {Judgment: questions.Judgment{Status: "unknown"}, Evidence: map[string]any{"score": 3, "max_score": 12, "strictness": checks}},
		cache.ID:    {Judgment: questions.Judgment{Status: "unknown"}, Evidence: map[string]any{"pass": nil}},
		deep.ID:     {Judgment: questions.Judgment{Status: "unknown"}, Evidence: map[string]any{"checks": []any{map[string]any{"name": "hi_usage", "status": 200, "pass": false, "skipped": true}}}},
	}
	version := "2026-12-10-v14-hub"
	summary := finishedScores(defs, results, "claude-opus-5-5", version, true)
	total := asMap(summary["total"])
	if summary["totalScore"] == nil || total["score"] != summary["totalScore"] {
		t.Fatalf("normal completion lost total: %v", total)
	}
	parts := map[string]map[string]any{}
	sum := float64(0)
	for _, raw := range slice(total["parts"]) {
		p := asMap(raw)
		parts[p["key"].(string)] = p
		if c, ok := p["contribution"].(float64); ok {
			sum += c
		}
	}
	if parts["thinking"]["points"] != float64(3) || parts["thinking"]["max_points"] != float64(12) || parts["strictness"]["points"] != float64(3) || parts["strictness"]["max_points"] != float64(17) || parts["cache"]["points"] != float64(0) || parts["deep"]["points"] != float64(0) || sum != summary["totalScore"] {
		t.Fatalf("valid contributions lost or changed denominator: %v", parts)
	}
	stopped := finishedScores(defs, results, "claude-opus-5-5", version, false)
	if stopped["totalScore"] != nil {
		t.Fatalf("interrupted report published final score: %v", stopped["totalScore"])
	}
}

func TestV14KnowledgeTruncationRetriesWithin8192(t *testing.T) {
	for _, failTwice := range []bool{false, true} {
		t.Run(map[bool]string{false: "recovered", true: "exhausted"}[failTwice], func(t *testing.T) {
			defs := eventDefinitions([]string{"2020-01-01"})
			s, o, id, c := configuredReport(t, defs, "fixture")
			if _, err := s.RuntimeDB().ExecContext(t.Context(), `UPDATE hub_reports SET snapshot_json=json_set(snapshot_json,'$.settings.retries',1) WHERE report_id=?`, id); err != nil {
				t.Fatal(err)
			}
			calls := 0
			var budgets []float64
			fake := fixtureTransport(func(r *http.Request) (*http.Response, error) {
				calls++
				var request map[string]any
				if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
					t.Fatal(err)
				}
				budget, _ := request["max_tokens"].(float64)
				budgets = append(budgets, budget)
				if calls == 1 || failTwice {
					return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"choices":[{"message":{"content":"A"},"finish_reason":"length"}],"usage":{"prompt_tokens":10,"completion_tokens":8192}}`)), Request: r}, nil
				}
				return fixtureResponse(r, "A"), nil
			})
			if err := RunOne(t.Context(), s, o, id, c, Config{DisableBankSync: true, Transport: fake}); err != nil {
				t.Fatal(err)
			}
			page, err := s.ListItems(t.Context(), o, id, store.Filters{Limit: 5})
			if err != nil || len(page.Items) != 1 {
				t.Fatalf("read items: %v %v", page, err)
			}
			item := page.Items[0]
			if calls != 2 || item.Attempts != 2 || len(budgets) != 2 || budgets[0] != 8192 || budgets[1] != 8192 || ((item.Status == "error") != failTwice) {
				t.Fatalf("calls=%d budgets=%v item=%s attempts=%d", calls, budgets, item.Status, item.Attempts)
			}
			if failTwice && (!strings.Contains(string(item.Result), "第1次") || !strings.Contains(string(item.Result), "第2次") || !strings.Contains(string(item.Result), "8192")) {
				t.Fatalf("actual attempts/budget missing: %s", item.Result)
			}
		})
	}
}

func TestV14ConfiguredConcurrencyReaches100(t *testing.T) {
	settings := store.DefaultSettings()
	if settings.Concurrency != 50 {
		t.Errorf("default=%d, want 50", settings.Concurrency)
	}
	settings.Concurrency = 100
	if err := settings.Validate(); err != nil {
		t.Errorf("100 rejected: %v", err)
	}
	tr, httpTransport := NewTransport(100, 0, false, nil)
	defer httpTransport.CloseIdleConnections()
	if cap(tr.sem) != 100 || httpTransport.MaxConnsPerHost != 100 {
		t.Fatalf("actual admission=%d, pool=%d", cap(tr.sem), httpTransport.MaxConnsPerHost)
	}
	settings.Concurrency = 101
	if settings.Validate() == nil {
		t.Fatal("101 accepted")
	}
}

func TestV14ConversationAuxiliaryBudgetAndRecoveredHistory(t *testing.T) {
	s, o, _, c := setup(t, []string{"Q2"}, "chat")
	settings, err := s.Settings(t.Context(), o)
	if err != nil {
		t.Fatal(err)
	}
	settings.Retries = 1
	settings.MaxOutputTokens = 16384
	if _, err = s.SaveSettings(t.Context(), o, settings); err != nil {
		t.Fatal(err)
	}
	id := strings.Repeat("b", 32)
	if _, err = s.CreateReport(t.Context(), o, store.CreateRequest{Conversation: boolOption(true), ReportID: id, TargetID: "1", Model: "fixture", SelectedQuestionIDs: []string{"Q2"}, Target: store.Target{BaseURL: c.BaseURL, Protocol: c.Protocol}}); err != nil {
		t.Fatal(err)
	}
	_, snap, err := s.LoadRun(t.Context(), o, id)
	if err != nil {
		t.Fatal(err)
	}
	correct := frozenIQAnswer(t, s, o, id, "Q2")
	opener, formal := 0, 0
	fake := fixtureTransport(func(r *http.Request) (*http.Response, error) {
		prompt, body := requestPrompt(t, r)
		if prompt == snap.Questions[0].Prompt {
			formal++
			if body["max_tokens"] != float64(16384) {
				t.Fatalf("formal output budget changed: %v", body["max_tokens"])
			}
			raw, _ := json.Marshal(body["messages"])
			if !strings.Contains(string(raw), "完整开场回复") || strings.Contains(string(raw), "未完成开场片段") {
				t.Fatalf("history must contain only recovered complete opener")
			}
			return fixtureResponse(r, "最终答案: "+correct), nil
		}
		opener++
		if body["max_tokens"] != float64(8192) {
			t.Fatalf("auxiliary output budget=%v", body["max_tokens"])
		}
		if opener == 1 {
			return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"choices":[{"message":{"content":"未完成开场片段"},"finish_reason":"length"}],"usage":{"prompt_tokens":10,"completion_tokens":8192}}`)), Request: r}, nil
		}
		return fixtureResponse(r, "完整开场回复"), nil
	})
	if err := RunOne(t.Context(), s, o, id, c, Config{DisableBankSync: true, Transport: fake}); err != nil {
		t.Fatal(err)
	}
	page, err := s.ListItems(t.Context(), o, id, store.Filters{Limit: 5})
	if err != nil || len(page.Items) != 1 {
		t.Fatalf("items=%v err=%v", page, err)
	}
	if opener != 2 || formal != 1 || page.Items[0].Attempts != 3 || page.Items[0].Status != "done" {
		t.Fatalf("opener=%d formal=%d item=%+v", opener, formal, page.Items[0])
	}
}

func TestV14ConcurrentSettingsPreserveExistingSnapshot(t *testing.T) {
	s, o, _, c := setup(t, []string{"Q2"}, "chat")
	settings, err := s.Settings(t.Context(), o)
	if err != nil {
		t.Fatal(err)
	}
	if settings.Concurrency != 50 {
		t.Fatalf("new default=%d", settings.Concurrency)
	}
	settings.Concurrency = 16
	settings, err = s.SaveSettings(t.Context(), o, settings)
	if err != nil {
		t.Fatal(err)
	}
	oldID := strings.Repeat("b", 32)
	if _, err = s.CreateReport(t.Context(), o, store.CreateRequest{ReportID: oldID, TargetID: "1", Model: "fixture", SelectedQuestionIDs: []string{"Q2"}, Target: store.Target{BaseURL: c.BaseURL, Protocol: c.Protocol}}); err != nil {
		t.Fatal(err)
	}
	// Existing saved values are authoritative until explicitly changed.
	got, err := s.Settings(t.Context(), o)
	if err != nil || got.Concurrency != 16 {
		t.Fatalf("previous saved setting overwritten: %+v %v", got, err)
	}
	settings.Concurrency = 100
	if _, err = s.SaveSettings(t.Context(), o, settings); err != nil {
		t.Fatal(err)
	}
	_, snapshot, err := s.LoadRun(t.Context(), o, oldID)
	if err != nil || snapshot.Settings.Concurrency != 16 {
		t.Fatalf("old queued snapshot changed: %v %v", snapshot.Settings, err)
	}
}
