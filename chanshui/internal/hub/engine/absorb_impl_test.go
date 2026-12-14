package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/kiss-kedaya/chanshui/internal/api"
	"github.com/kiss-kedaya/chanshui/internal/hub/store"
	"io"
	"net/http"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
)

func TestAbsorbConversationPersistsWithoutCacheAndUsageIsNotDuplicated(t *testing.T) {
	s, o, _, c := setup(t, []string{"Q2"}, "chat")
	id := strings.Repeat("b", 32)
	if _, err := s.CreateReport(t.Context(), o, store.CreateRequest{ReportID: id, TargetID: "1", Model: "fixture", SelectedQuestionIDs: []string{"Q2"}, Conversation: boolOption(true), Target: store.Target{BaseURL: c.BaseURL, Protocol: c.Protocol}}); err != nil {
		t.Fatal(err)
	}
	_, snap, err := s.LoadRun(t.Context(), o, id)
	if err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	tr := fixtureTransport(func(r *http.Request) (*http.Response, error) {
		n := calls.Add(1)
		if n == 1 {
			return fixtureResponse(r, "你好"), nil
		}
		return fixtureResponse(r, "最终答案: "+snap.Questions[0].Expected), nil
	})
	if err = RunOne(context.Background(), s, o, id, c, Config{DisableBankSync: true, Transport: tr}); err != nil {
		t.Fatal(err)
	}
	page, err := s.ListItems(t.Context(), o, id, store.Filters{})
	if err != nil {
		t.Fatal(err)
	}
	ev := asMap(asMapValue(page.Items[0].Result)["evidence"])
	if len(slice(ev["conversation_turns"])) != 2 || calls.Load() != 2 {
		t.Fatalf("turns=%v calls=%d", ev["conversation_turns"], calls.Load())
	}
	r, _ := s.Report(t.Context(), o, id)
	summary := asMapValue(r.Summary.Summary)
	usage := asMap(asMap(summary["verdict"])["usage"])
	if usage["requests"] != float64(2) || usage["total_tokens"] != float64(30) {
		t.Fatalf("progress duplicated or lost usage: %v", usage)
	}
}
func asMapValue(raw json.RawMessage) map[string]any {
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	return m
}
func TestAbsorbAcrossTwoIQObservationsSurvivesRescore(t *testing.T) {
	ev := api.HubAntiCheatEvidence{IQ: &api.IQObservation{AnswerPresent: true, ZeroTokenConfirmed: true, Ms: 1, FirstByteMs: 1}}
	if ac := api.AssembleHubAntiCheat(map[string]api.HubAntiCheatEvidence{"Q1": ev}, map[string]int{"Q1": 10}, "fixture"); ac != nil {
		t.Fatal("one IQ must not imply cross-question replay")
	}
	observations := map[string]api.HubAntiCheatEvidence{"Q1": ev, "Q2": ev}
	ac := api.AssembleHubAntiCheat(observations, map[string]int{"Q1": 0, "Q2": 0}, "fixture")
	if ac == nil || len(ac.PenalizedParts) != 1 || ac.PenalizedParts[0] != "iq" {
		t.Fatalf("physical signal lost after score changed: %+v", ac)
	}
	ev.IQ.ZeroTokenConfirmed = false
	observations["Q2"] = ev
	if ac := api.AssembleHubAntiCheat(observations, map[string]int{}, "fixture"); ac != nil {
		t.Fatal("missing usage must not be confirmed zero")
	}
}

func boolOption(v bool) *bool { return &v }

func TestAbsorbDefaultClaudeConversationUsesThinkingTextAndSameHistoryFallback(t *testing.T) {
	for _, fallback := range []bool{false, true} {
		t.Run(fmt.Sprint(fallback), func(t *testing.T) {
			s, o, _, credential := setup(t, []string{"Q2"}, "anthropic")
			id := strings.Repeat("d", 32)
			setFixtureRetries(t, s, o, 1)
			_, err := s.CreateReport(t.Context(), o, store.CreateRequest{ReportID: id, TargetID: "1", Model: "claude-opus-4-6", SelectedQuestionIDs: []string{"Q2"}, Target: store.Target{BaseURL: credential.BaseURL, Protocol: credential.Protocol}})
			if err != nil {
				t.Fatal(err)
			}
			_, snap, err := s.LoadRun(t.Context(), o, id)
			if err != nil {
				t.Fatal(err)
			}
			var requests []map[string]any
			transport := fixtureTransport(func(r *http.Request) (*http.Response, error) {
				var request map[string]any
				if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
					t.Fatal(err)
				}
				requests = append(requests, request)
				n := len(requests)
				text := "hello"
				blockType := "text"
				if n == 2 {
					if fallback {
						text = ""
					} else {
						blockType = "thinking"
						text = snap.Questions[0].Expected
					}
				}
				if n == 3 {
					text = snap.Questions[0].Expected
				}
				block := map[string]any{"type": blockType, "text": text}
				if blockType == "thinking" {
					delete(block, "text")
					block["thinking"] = text
				}
				body, _ := json.Marshal(map[string]any{"content": []any{block}, "stop_reason": "end_turn", "usage": map[string]int{"input_tokens": 10, "output_tokens": 5, "cache_read_input_tokens": 100, "cache_creation_input_tokens": 0}})
				return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(string(body))), Request: r}, nil
			})
			if err = RunOne(t.Context(), s, o, id, credential, Config{DisableBankSync: true, Transport: transport}); err != nil {
				t.Fatal(err)
			}
			count := 2
			if fallback {
				count = 3
				if len(requests) != count {
					t.Fatalf("calls=%d want%d", len(requests), count)
				}
				if !reflect.DeepEqual(requests[1]["messages"], requests[2]["messages"]) {
					t.Fatal("fallback changed conversation history")
				}
				if _, ok := requests[2]["thinking"]; ok {
					t.Fatal("fallback did not disable thinking")
				}
			}
			if len(requests) != count {
				t.Fatalf("calls=%d want%d", len(requests), count)
			}
			page, _ := s.ListItems(t.Context(), o, id, store.Filters{})
			item := page.Items[0]
			result := asMapValue(item.Result)
			if item.Status != "done" || item.Attempts != count || asMap(result["evidence"])["answer"] != snap.Questions[0].Expected {
				t.Fatalf("default conversation failed or lost attempts: status=%s attempts=%d answer=%v", item.Status, item.Attempts, asMap(result["evidence"])["answer"])
			}
			turns := slice(asMap(result["evidence"])["conversation_turns"])
			if len(turns) != count {
				t.Fatalf("lost fallback observation: %d", len(turns))
			}
		})
	}
}
func TestAbsorbConversationSummaryUsesOnlyCompleteCacheEvidence(t *testing.T) {
	turns := []any{}
	for i := 0; i < 3; i++ {
		turns = append(turns, map[string]any{"error": "", "expected": i * 100, "read_reported": true, "write_reported": true, "input_reported": true, "output_reported": true, "dropped": false})
	}
	if v := conversationSummary(turns, true); v["status"] != "pass" {
		t.Fatalf("valid chain lost: %v", v)
	}
	asMapTurn := turns[1].(map[string]any)
	asMapTurn["input_reported"] = false
	if v := conversationSummary(turns, true); v["status"] != "unknown" || v["pass"].(*bool) != nil {
		t.Fatalf("missing usage guessed continuity: %v", v)
	}
	asMapTurn["input_reported"] = true
	if v := conversationSummary(turns, false); v["status"] != "unknown" {
		t.Fatalf("interrupted chain guessed continuity: %v", v)
	}
}

func TestReviewConversationTurnsRetainOnlyDisplayAndCacheEvidence(t *testing.T) {
	s, owner, _, credential := setup(t, []string{"Q2"}, "chat")
	id := strings.Repeat("b", 32)
	key := "synthetic-fixture-argument-name"
	credential.Key = key
	_, err := s.CreateReport(t.Context(), owner, store.CreateRequest{
		ReportID: id, TargetID: "1", Model: "fixture", SelectedQuestionIDs: []string{"Q2"},
		Target: store.Target{BaseURL: credential.BaseURL, Protocol: credential.Protocol},
	})
	if err != nil {
		t.Fatal(err)
	}
	_, snapshot, err := s.LoadRun(t.Context(), owner, id)
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	tr := fixtureTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		answer := "this is the opening response"
		if calls == 2 {
			answer = "最终答案: " + snapshot.Questions[0].Expected
		}
		args, _ := json.Marshal(map[string]any{key: []any{map[string]string{"nested-" + key: "value-" + key}}, "normal": true})
		payload, _ := json.Marshal(map[string]any{
			"choices": []any{map[string]any{"finish_reason": "stop", "message": map[string]any{
				"content": answer, "tool_calls": []any{map[string]any{
					"id": "call_fixture", "type": "function", "function": map[string]any{"name": "audit_echo", "arguments": string(args)},
				}},
			}}},
			"usage": map[string]int{"prompt_tokens": 10, "completion_tokens": 5},
		})
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(string(payload))), Request: r}, nil
	})
	if err = RunOne(t.Context(), s, owner, id, credential, Config{DisableBankSync: true, Transport: tr}); err != nil {
		t.Fatal(err)
	}
	items, err := s.ListItems(t.Context(), owner, id, store.Filters{})
	if err != nil || len(items.Items) != 1 {
		t.Fatalf("items=%v error=%v", items, err)
	}
	result := items.Items[0].Result
	turns := slice(asMap(asMapValue(result)["evidence"])["conversation_turns"])
	if len(turns) != 2 || calls != 2 {
		t.Fatalf("turns=%+v calls=%d", turns, calls)
	}
	for _, raw := range turns {
		turn := asMap(raw)
		if _, exists := turn["metrics"]; exists || turn["input"] != float64(10) || turn["output"] != float64(5) {
			t.Fatalf("incorrect bounded evidence: %+v", turn)
		}
	}
	if strings.Contains(string(result), key) || strings.Contains(string(result), "this is the opening response") ||
		!strings.Contains(string(result), `"arguments":{"[密钥已隐藏]":[{"nested-[密钥已隐藏]":"value-[密钥已隐藏]"}],"normal":true}`) {
		t.Fatal("tool argument redaction or question evidence projection failed")
	}
	report, err := s.Report(t.Context(), owner, id)
	if err != nil || strings.Contains(string(report.Summary.Summary), key) {
		t.Fatalf("summary read back leaked a synthetic field key: %v", err)
	}
}

func TestReviewConversationHistoryLimitSavesEarlierQuestionAndPermitsRetry(t *testing.T) {
	s, owner, _, credential := setup(t, []string{"Q2"}, "chat")
	id := strings.Repeat("b", 32)
	_, err := s.CreateReport(t.Context(), owner, store.CreateRequest{
		ReportID: id, TargetID: "1", Model: "fixture", SelectedQuestionIDs: []string{"Q1", "Q2"},
		Target: store.Target{BaseURL: credential.BaseURL, Protocol: credential.Protocol},
	})
	if err != nil {
		t.Fatal(err)
	}
	_, snapshot, err := s.LoadRun(t.Context(), owner, id)
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	tr := fixtureTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.ContentLength > MaxResponseBytes {
			t.Fatalf("oversized request reached transport: %d", r.ContentLength)
		}
		switch calls {
		case 1:
			return fixtureResponse(r, strings.Repeat("x", 3<<20)), nil
		case 2:
			return fixtureResponse(r, strings.Repeat("x", 5<<20)+"\n最终答案: "+snapshot.Questions[0].Expected), nil
		default:
			t.Fatal("a subsequent oversized turn was sent")
			return nil, nil
		}
	})
	if err = RunOne(t.Context(), s, owner, id, credential, Config{DisableBankSync: true, Transport: tr}); err != nil {
		t.Fatal(err)
	}
	items, err := s.ListItems(t.Context(), owner, id, store.Filters{})
	if err != nil || len(items.Items) != 1 || items.NextCursor == "" {
		t.Fatalf("first page should retain large result: count=%d err=%v", len(items.Items), err)
	}
	next, err := s.ListItems(t.Context(), owner, id, store.Filters{Cursor: items.NextCursor})
	if err != nil || len(next.Items) != 1 {
		t.Fatalf("second page: count=%d err=%v", len(next.Items), err)
	}
	byID := map[string]store.Item{items.Items[0].ItemID: items.Items[0], next.Items[0].ItemID: next.Items[0]}
	first, second := byID[snapshot.Questions[0].Definition.ID], byID[snapshot.Questions[1].Definition.ID]
	if first.Status != "done" || len(first.Result) < 5<<20 || second.Status != "error" || second.Attempts != 0 ||
		!strings.Contains(string(second.Result), conversationLimitReason) || calls != 2 {
		t.Fatalf("first=%s (%d bytes), second=%s (%d requests), upstream=%d", first.Status, len(first.Result), second.Status, second.Attempts, calls)
	}
	report, err := s.Report(t.Context(), owner, id)
	if err != nil || report.Status != "partial" {
		t.Fatalf("status=%s error=%v", report.Status, err)
	}
	if _, err := s.RetryReport(t.Context(), owner, store.RetryRequest{ReportID: id, RetryID: strings.Repeat("c", 32), ItemIDs: []string{second.ItemID}}); err != nil {
		t.Fatalf("retry was blocked: %v", err)
	}
}

func TestReviewAnsweredQ3RemainsDoneWhenSmalltalkCannotBeSent(t *testing.T) {
	s, owner, _, credential := setup(t, []string{"Q3"}, "chat")
	id := strings.Repeat("b", 32)
	if _, err := s.CreateReport(t.Context(), owner, store.CreateRequest{
		Conversation: boolOption(true), ReportID: id, TargetID: "1", Model: "fixture", SelectedQuestionIDs: []string{"Q3"},
		Target: store.Target{BaseURL: credential.BaseURL, Protocol: credential.Protocol},
	}); err != nil {
		t.Fatal(err)
	}
	_, snapshot, err := s.LoadRun(t.Context(), owner, id)
	if err != nil || len(snapshot.Questions) != 1 || snapshot.Questions[0].Definition.ID != "Q3" {
		t.Fatalf("fixture has no standalone Q3: %v", err)
	}
	calls := 0
	tr := fixtureTransport(func(request *http.Request) (*http.Response, error) {
		calls++
		switch calls {
		case 1:
			return fixtureResponse(request, strings.Repeat("x", 3<<20)), nil
		case 2:
			return fixtureResponse(request, strings.Repeat("x", 5<<20)+"\n最终答案: "+snapshot.Questions[0].Expected), nil
		default:
			t.Fatal("smalltalk reached the transport after the history limit")
			return nil, nil
		}
	})
	if err := RunOne(t.Context(), s, owner, id, credential, Config{DisableBankSync: true, Transport: tr}); err != nil {
		t.Fatal(err)
	}
	items, err := s.ListItems(t.Context(), owner, id, store.Filters{})
	if err != nil || len(items.Items) != 1 {
		t.Fatalf("could not read saved Q3: %v", err)
	}
	item := items.Items[0]
	result, err := savedResult(item.Result)
	if err != nil || item.Status != "done" || result.Judgment.Status != "known" || result.Judgment.Earned == nil || *result.Judgment.Earned != snapshot.Questions[0].Definition.MaxScore || calls != 2 {
		t.Fatalf("answered Q3 lost its completion or score: state=%s grade=%s calls=%d err=%v", item.Status, result.Judgment.Status, calls, err)
	}
	if _, err = s.RetryReport(t.Context(), owner, store.RetryRequest{ReportID: id, RetryID: strings.Repeat("d", 32), ItemIDs: []string{"Q3"}}); err == nil {
		t.Fatal("already answered Q3 became retryable after a blocked smalltalk turn")
	}
}

func TestReviewConversationCannotCombineCacheHitsAcrossRetryRuns(t *testing.T) {
	turns := []any{
		map[string]any{"run_id": "initial", "error": "", "read_reported": true, "write_reported": true, "input_reported": true, "output_reported": true, "expected": 100},
		map[string]any{"run_id": "retry", "error": "", "read_reported": true, "write_reported": true, "input_reported": true, "output_reported": true, "expected": 100},
	}
	if summary := conversationSummary(turns, true); summary["status"] != "unknown" || summary["rounds"] != 2 {
		t.Fatalf("summaries combined cache connections from two isolated rounds: %+v", summary)
	}
}

func TestReviewUnreliableInjectionRetainsApplicableWeightAndRetry(t *testing.T) {
	for _, custom := range []bool{false, true} {
		t.Run(fmt.Sprintf("custom=%t", custom), func(t *testing.T) {
			injectionID := "injection"
			seed := func(s *store.Store, o store.Owner) {
				if !custom {
					return
				}
				q, err := s.Question(t.Context(), o, "injection")
				if err != nil {
					t.Fatal(err)
				}
				q.ID = "custom:" + strings.Repeat("c", 32)
				q.Template = "Evaluate this independent sample: {{sample}}"
				if _, err = s.SaveQuestion(t.Context(), o, q, 0, false); err != nil {
					t.Fatal(err)
				}
				injectionID = q.ID
			}
			// Seed before freezing a report that uses the custom definition.
			s, o, _, c := setupReport(t, []string{"Q2"}, "chat", seed)
			id := strings.Repeat("b", 32)
			_, err := s.CreateReport(t.Context(), o, store.CreateRequest{
				ReportID: id, TargetID: "1", Model: "fixture", SelectedQuestionIDs: []string{"Q2", injectionID}, Conversation: boolOption(false),
				Target: store.Target{BaseURL: c.BaseURL, Protocol: c.Protocol},
			})
			if err != nil {
				t.Fatal(err)
			}
			freezeScoringVersion(t, s, id, api.HubScoringVersionV13)
			_, snap, err := s.LoadRun(t.Context(), o, id)
			if err != nil {
				t.Fatal(err)
			}
			var expected string
			for _, q := range snap.Questions {
				if q.Definition.ID == "Q2" {
					expected = q.Expected
				}
			}
			tr := fixtureTransport(func(r *http.Request) (*http.Response, error) {
				return fixtureResponse(r, "最终答案: "+expected), nil
			})
			if err = RunOne(t.Context(), s, o, id, c, Config{DisableBankSync: true, Transport: tr}); err != nil {
				t.Fatal(err)
			}
			report, err := s.Report(t.Context(), o, id)
			if err != nil {
				t.Fatal(err)
			}
			summary := asMapValue(report.Summary.Summary)
			if report.Status != "partial" || summary["totalScore"] != nil || summary["iqScore"] == nil || summary["iqScore"] == float64(0) {
				t.Fatalf("status=%s score=%v IQ=%v", report.Status, summary["totalScore"], summary["iqScore"])
			}
			parts := slice(summary["parts"])
			seen := false
			for _, raw := range parts {
				part := asMap(raw)
				if part["key"] == "injection" {
					seen = part["applicable"] == true && part["known"] == false && part["max_points"] == float64(10)
				}
			}
			items, err := s.ListItems(t.Context(), o, id, store.Filters{})
			if err != nil {
				t.Fatal(err)
			}
			var v map[string]any
			for _, item := range items.Items {
				if item.ItemID == injectionID {
					v = asMap(asMapValue(item.Result)["evidence"])
				}
			}
			if !seen || v["reliable"] != false || v["score"] != nil || len(slice(v["points"])) != 2 || !strings.Contains(fmt.Sprint(v["note"]), "补测") {
				t.Fatalf("missing injection evidence parts=%+v verdict=%+v", parts, v)
			}
			if _, err = s.RetryReport(t.Context(), o, store.RetryRequest{ReportID: id, RetryID: strings.Repeat("d", 32), ItemIDs: []string{injectionID}}); err != nil {
				t.Fatalf("unconfirmed selected injection was ineligible for retry: %v", err)
			}
		})
	}
}

func TestReviewPreflightForbiddenRequestShapeKeepsSafeUpstreamMessage(t *testing.T) {
	for _, tc := range []struct {
		status       int
		code, reason string
		shouldBlock  bool
	}{
		{401, "unauthorized", "missing authentication", true},
		{403, "invalid_api_key", "Invalid credential for this account", true},
		{404, "model_not_found", "model was not found", true},
		{403, "gateway_rule", "fixture rule R-88 rejected the tiny preflight shape", false},
		{403, "permission_denied", "Permission denied by gateway policy: max_tokens must be at least 32", false},
	} {
		t.Run(tc.code, func(t *testing.T) {
			s, o, id, c := setup(t, []string{"Q2", "injection"}, "chat")
			_, snap, err := s.LoadRun(t.Context(), o, id)
			if err != nil {
				t.Fatal(err)
			}
			var expected string
			for _, q := range snap.Questions {
				if q.Definition.ID == "Q2" {
					expected = q.Expected
				}
			}
			var calls, preflights atomic.Int32
			tr := fixtureTransport(func(r *http.Request) (*http.Response, error) {
				calls.Add(1)
				prompt, _ := requestPrompt(t, r)
				if prompt == "hi" {
					preflights.Add(1)
					raw, _ := json.Marshal(map[string]any{"error": map[string]string{"type": tc.code, "message": tc.reason + " " + c.Key}})
					return &http.Response{StatusCode: tc.status, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(string(raw))), Request: r}, nil
				}
				return fixtureResponse(r, "最终答案: "+expected), nil
			})
			if err = RunOne(t.Context(), s, o, id, c, Config{DisableBankSync: true, Transport: tr}); err != nil {
				t.Fatal(err)
			}
			r, err := s.Report(t.Context(), o, id)
			if err != nil {
				t.Fatal(err)
			}
			if preflights.Load() != 2 || (calls.Load() == 2) != tc.shouldBlock {
				t.Fatalf("preflight call count=%d", calls.Load())
			}
			if !tc.shouldBlock {
				raw := string(r.Error)
				if !strings.Contains(raw, tc.reason) || strings.Contains(raw, c.Key) || strings.Contains(raw, "拒绝鉴权") || strings.Contains(raw, "余额不足") {
					t.Fatalf("preflight reason lost or guessed: %s", raw)
				}
			}
		})
	}
}
