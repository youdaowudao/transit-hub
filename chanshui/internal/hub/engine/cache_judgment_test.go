package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kiss-kedaya/chanshui/internal/api"
	"github.com/kiss-kedaya/chanshui/internal/gateway"
	"github.com/kiss-kedaya/chanshui/internal/hub/questions"
	"github.com/kiss-kedaya/chanshui/internal/hub/store"
)

const cacheAutoReason = "原缓存读数未确认"

func cacheScorePart(t *testing.T, summary map[string]any) map[string]any {
	t.Helper()
	parts, _ := asMap(summary["total"])["parts"].([]any)
	for _, raw := range parts {
		if part := asMap(raw); part["key"] == "cache" {
			return part
		}
	}
	t.Fatal("report is missing the cache score")
	return nil
}

func savedCacheJudgment(t *testing.T, s *store.Store, owner store.Owner, id string) (store.Item, json.RawMessage, map[string]any) {
	t.Helper()
	page, err := s.ListItems(t.Context(), owner, id, store.Filters{})
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range page.Items {
		if item.ItemID == "cache" {
			var saved struct {
				Evidence json.RawMessage
				Judgment map[string]any
			}
			if err := json.Unmarshal(item.Result, &saved); err != nil {
				t.Fatal(err)
			}
			return item, saved.Evidence, saved.Judgment
		}
	}
	t.Fatal("report is missing the saved cache item")
	return store.Item{}, nil, nil
}

func cacheJudgmentFixture(t *testing.T, model, scoringVersion string, defs []questions.Definition, results map[string]itemResult, states map[string]string) (*store.Store, store.Owner, string, Credential) {
	t.Helper()
	s, owner, id, cred := configuredReport(t, defs, model)
	if err := s.BeginRun(t.Context(), owner, id); err != nil {
		t.Fatal(err)
	}
	_, snapshot, err := s.LoadRun(t.Context(), owner, id)
	if err != nil {
		t.Fatal(err)
	}
	for key, result := range results {
		if key == "cache" {
			ev := asMap(result.Evidence)
			if ev == nil {
				ev = map[string]any{}
			}
			rows := []any{}
			for i := 1; i <= 6; i++ {
				rows = append(rows, map[string]any{"index": i, "attempts": 1})
			}
			ev["samples"] = rows
			result.Evidence = ev
			results[key] = result
		}

		if err := s.SaveItem(t.Context(), owner, id, key, states[key], result, 6); err != nil {
			t.Fatal(err)
		}
	}
	initial := finishedScores(snapshot.Questions, results, model, scoringVersion, true)
	if err := s.Finish(t.Context(), owner, id, "partial", initial, nil); err != nil {
		t.Fatal(err)
	}
	return s, owner, id, cred
}

func TestCacheManualJudgmentRescoresTotal(t *testing.T) {
	cache, _ := questions.Preset("cache")
	iq, _ := questions.Preset("Q5")
	results := map[string]itemResult{
		"cache": {Judgment: boolJudgment(nil, cacheAutoReason), Evidence: map[string]any{"pass": nil, "reason": cacheAutoReason, "samples": []int{0, 1, 0, 1, 0, 1}}},
		"Q5":    {Judgment: questions.Judgment{Status: "known", Earned: points(iq.MaxScore), Max: iq.MaxScore}},
	}
	s, owner, id, _ := cacheJudgmentFixture(t, "fixture", api.HubScoringVersion, []questions.Definition{cache, iq}, results, map[string]string{"cache": "done", "Q5": "done"})
	_, initial := readScoringReport(t, s, owner, id)
	before := asMap(initial["total"])["parts"].([]any)[1].(map[string]any)["contribution"].(float64)
	_, numeric := initial["totalScore"].(float64)
	part := cacheScorePart(t, initial)
	if numeric || initial["totalScore"] != nil || part["known"] != false || part["contribution"] != float64(0) {
		t.Errorf("unconfirmed cache must leave total unknown: total=%v cache=%v", initial["totalScore"], part)
	}
	_, evidenceBefore, _ := savedCacheJudgment(t, s, owner, id)
	for _, verdict := range []string{"pass", "fail"} {
		_, err := s.JudgeItem(t.Context(), owner, store.JudgeRequest{ReportID: id, ItemID: "cache", Verdict: verdict}, RescoreSummary)
		if err != nil {
			t.Fatalf("manual cache %s: %v", verdict, err)
		}
		report, summary := readScoringReport(t, s, owner, id)
		part := cacheScorePart(t, summary)
		wantPoints, wantContribution := float64(0), float64(0)
		if verdict == "pass" {
			wantPoints = 1
			wantContribution = part["coefficient"].(float64)
		}
		if report.Status != "done" || part["known"] != true || part["points"] != wantPoints || part["contribution"] != wantContribution ||
			summary["totalScore"] != before+wantContribution || asMap(summary["total"])["score"] != summary["totalScore"] || asMap(asMap(summary["verdict"])["total"])["score"] != summary["totalScore"] {
			t.Errorf("manual cache %s should rescore the existing report: status=%s total=%v cache=%v", verdict, report.Status, summary["totalScore"], part)
		}
		item, evidence, judgment := savedCacheJudgment(t, s, owner, id)
		if string(evidence) != string(evidenceBefore) || item.Attempts != 6 || item.Status != "done" || judgment["autoReason"] != cacheAutoReason ||
			judgment["source"] != "manual" || judgment["earned"] != wantPoints || judgment["max"] != float64(1) {
			t.Errorf("manual cache %s changed automatic evidence or saved the wrong judgment: evidence=%s judgment=%v", verdict, evidence, judgment)
		}
	}
}

func TestV12ManualJudgmentKeepsSavedNumericEvidenceAndReasons(t *testing.T) {
	cache, _ := questions.Preset("cache")
	numeric, _ := questions.Preset("fingerprint:numeric")
	signal := api.AntiCheatSignal{Code: "fp_cyclic_wrap", Section: "fingerprint", Severity: "confirmed", Detail: "保留的数字证据"}
	results := map[string]itemResult{
		cache.ID:   {Judgment: boolJudgment(nil, cacheAutoReason), Evidence: map[string]any{"pass": nil}},
		numeric.ID: {Judgment: questions.Judgment{Status: "reference"}, AntiCheat: api.HubAntiCheatEvidence{Signals: []api.AntiCheatSignal{signal}}},
	}
	s, owner, id, _ := cacheJudgmentFixture(t, "gpt-6.1-sol", api.HubScoringVersionV12, []questions.Definition{cache, numeric}, results, map[string]string{cache.ID: "done", numeric.ID: "done"})
	verify := func(summary map[string]any, reason string, known bool) {
		t.Helper()
		verdict := asMap(summary["verdict"])
		top, nested := asMap(summary["total"]), asMap(verdict["total"])
		ac := asMap(verdict["anticheat"])
		signals, parts := slice(ac["signals"]), slice(ac["penalized_parts"])
		if verdict["scoring_version"] != api.HubScoringVersionV12 || top["reason"] != reason || nested["reason"] != reason || (summary["totalScore"] != nil) != known {
			t.Fatalf("wrong saved reasons or score: top=%v nested=%v", top, nested)
		}
		if ac["summary"] != hubV12AntiCheatSummary || len(parts) != 1 || parts[0] != "fingerprint" || len(signals) != 1 || asMap(signals[0])["code"] != signal.Code || asMap(signals[0])["detail"] != signal.Detail {
			t.Fatalf("saved numeric evidence changed: %v", ac)
		}
	}
	_, before := readScoringReport(t, s, owner, id)
	verify(before, api.HubCacheUnconfirmedReason, false)
	if _, err := s.JudgeItem(t.Context(), owner, store.JudgeRequest{ReportID: id, ItemID: cache.ID, Verdict: "pass"}, RescoreSummary); err != nil {
		t.Fatal(err)
	}
	_, after := readScoringReport(t, s, owner, id)
	verify(after, hubV12TotalReason, true)
}

func TestCacheManualJudgmentSurvivesRetryOfOtherItem(t *testing.T) {
	cache, _ := questions.Preset("cache")
	iq, _ := questions.Preset("Q5")
	results := map[string]itemResult{
		"cache": {Judgment: boolJudgment(nil, cacheAutoReason), Evidence: map[string]any{"pass": nil, "reason": cacheAutoReason}},
		"Q5":    {Judgment: questions.Judgment{Status: "unknown", Max: iq.MaxScore}, Error: "隔离推理请求失败"},
	}
	s, owner, id, cred := cacheJudgmentFixture(t, "fixture", api.HubScoringVersion, []questions.Definition{cache, iq}, results, map[string]string{"cache": "done", "Q5": "error"})
	if _, err := s.JudgeItem(t.Context(), owner, store.JudgeRequest{ReportID: id, ItemID: "cache", Verdict: "pass"}, RescoreSummary); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RetryReport(t.Context(), owner, store.RetryRequest{ReportID: id, RetryID: strings.Repeat("e", 32), ItemIDs: []string{"Q5"}}); err != nil {
		t.Fatal(err)
	}
	calls := 0
	transport := fixtureTransport(func(req *http.Request) (*http.Response, error) {
		calls++
		return fixtureResponse(req, "最终答案: "+frozenIQAnswer(t, s, owner, id, "Q5")), nil
	})
	if err := RunOne(t.Context(), s, owner, id, cred, Config{DisableBankSync: true, Transport: transport}); err != nil {
		t.Fatal(err)
	}
	report, summary := readScoringReport(t, s, owner, id)
	item, _, judgment := savedCacheJudgment(t, s, owner, id)
	part := cacheScorePart(t, summary)
	if calls != 1 || report.Status != "done" || part["known"] != true || part["points"] != float64(1) || part["contribution"] != part["coefficient"] || item.Attempts != 6 || judgment["source"] != "manual" {
		t.Errorf("retry did not retain the manual cache pass: calls=%d status=%s cache=%v judgment=%v", calls, report.Status, part, judgment)
	}
}

func TestCacheAndModelIdentityUnconfirmedKeepAllTotalsEmpty(t *testing.T) {
	cache, _ := questions.Preset("cache")
	defs := []questions.Generated{{Definition: cache}, identityDefinition()}
	results := map[string]itemResult{
		"cache": {Judgment: boolJudgment(nil, cacheAutoReason)},
		"Q10":   {Judgment: questions.Judgment{Status: "unknown", Max: 5}},
	}
	check := func(t *testing.T, summary map[string]any) {
		t.Helper()
		total := asMap(summary["total"])
		verdictTotal := asMap(asMap(summary["verdict"])["total"])
		if summary["totalScore"] != nil || total["score"] != nil || verdictTotal["score"] != nil || total["reason"] != questions.ModelIdentityPending || verdictTotal["reason"] != questions.ModelIdentityPending {
			t.Fatalf("pending model identity should hide all totals: %v", summary)
		}
	}
	t.Run("finished", func(t *testing.T) {
		check(t, finishedScores(defs, results, "gpt-6.2-sol", api.HubScoringVersion, true))
	})
	t.Run("rescored", func(t *testing.T) {
		items := map[string]store.Item{}
		for key, result := range results {
			raw, err := json.Marshal(result)
			if err != nil {
				t.Fatal(err)
			}
			items[key] = store.Item{ItemID: key, Status: "done", Result: raw}
		}
		summary, err := RescoreSummary(defs, items, "gpt-6.2-sol", api.HubScoringVersion, "partial")
		if err != nil {
			t.Fatal(err)
		}
		check(t, summary)
	})
}

func TestFailedCacheStillPublishesPartialTotal(t *testing.T) {
	s, owner, created, cred := scoringReport(t, "cache")
	id := created.Summary.ReportID
	freezeScoringVersion(t, s, id, api.HubScoringVersionV13)
	transport := fixtureTransport(func(*http.Request) (*http.Response, error) {
		return nil, fmt.Errorf("隔离缓存请求失败")
	})
	if err := RunOne(t.Context(), s, owner, id, cred, Config{DisableBankSync: true, Transport: transport}); err != nil {
		t.Fatal(err)
	}
	report, summary := readScoringReport(t, s, owner, id)
	item, _, _ := savedCacheJudgment(t, s, owner, id)
	part := cacheScorePart(t, summary)
	if report.Status != "partial" || item.Status != "error" || summary["totalScore"] != nil || part["known"] != false || part["contribution"] != float64(0) {
		t.Fatalf("failed cache must keep total unconfirmed with a partial status, got %s/%s total=%v cache=%v", report.Status, item.Status, summary["totalScore"], part)
	}
}

func TestSavedAutomaticCacheGradeWithoutPassRemainsUnconfirmed(t *testing.T) {
	cache, _ := questions.Preset("cache")
	items := map[string]store.Item{"cache": {ItemID: "cache", Status: "done", Result: json.RawMessage(`{"judgment":{"status":"known","earned":1,"max":1},"evidence":{}}`)}}
	summary, err := RescoreSummary([]questions.Generated{{Definition: cache}}, items, "fixture", api.HubScoringVersion, "partial")
	if err != nil {
		t.Fatal(err)
	}
	part := cacheScorePart(t, summary)
	if summary["complete"] != false || part["known"] != false || part["contribution"] != float64(0) {
		t.Fatalf("automatic judgment without a pass became a cache score: %v", summary)
	}
}

func TestMultipleCacheItemsUseLastApplicableResultAfterManualJudgment(t *testing.T) {
	cache, _ := questions.Preset("cache")
	for _, manualLast := range []bool{false, true} {
		t.Run(fmt.Sprintf("manual_last_%t", manualLast), func(t *testing.T) {
			other := cache
			other.ID, other.Title = "custom:0123456789abcdef0123456789abcdef", "隔离缓存副本"
			if manualLast {
				other.Order = cache.Order - 1
			} else {
				other.Order = cache.Order + 1
			}
			failed := false
			results := map[string]itemResult{
				"cache":  {Judgment: boolJudgment(nil, cacheAutoReason), Evidence: map[string]any{"pass": nil}},
				other.ID: {Judgment: boolJudgment(&failed, "自动未通过"), Evidence: map[string]any{"pass": false}},
			}
			s, owner, id, _ := cacheJudgmentFixture(t, "fixture", api.HubScoringVersion, []questions.Definition{cache, other}, results, map[string]string{"cache": "done", other.ID: "done"})
			_, before := readScoringReport(t, s, owner, id)
			if cacheScorePart(t, before)["known"] != false {
				t.Fatal("one unconfirmed item must leave the category unconfirmed")
			}
			if _, err := s.JudgeItem(t.Context(), owner, store.JudgeRequest{ReportID: id, ItemID: "cache", Verdict: "pass"}, RescoreSummary); err != nil {
				t.Fatal(err)
			}
			report, summary := readScoringReport(t, s, owner, id)
			part := cacheScorePart(t, summary)
			want := float64(0)
			if manualLast {
				want = 100
			}
			if report.Status != "done" || part["known"] != true || part["contribution"] != want || summary["totalScore"] != want {
				t.Errorf("cache category did not score the last applicable item: status=%s total=%v cache=%v", report.Status, summary["totalScore"], part)
			}
		})
	}
}

func TestReviewConversationMatchesVerifiedUsageAndApplicableQuestions(t *testing.T) {
	for _, test := range []struct {
		name, model, want  string
		input, drop        int
		malformed, missing bool
	}{
		{name: "complete full reasoning selection without Q10", model: "fixture", want: "pass", input: 150},
		{name: "Q10 applies to GPT-6", model: "gpt-6.1-sol", want: "pass", input: 150},
		{name: "reported cache read exceeds inclusive input", model: "fixture", want: "unknown", input: 10},
		{name: "malformed cache frame followed by valid values", model: "fixture", want: "unknown", input: 150, malformed: true},
		{name: "missing cache write", model: "fixture", want: "unknown", input: 150, missing: true},
		{name: "confirmed cache break", model: "fixture", want: "mismatch", input: 150, drop: 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			s, owner, _, credential := setup(t, []string{"Q1"}, "chat")
			id := strings.Repeat("b", 32)
			ids := []string{"Q1", "Q2", "Q3", "Q4", "Q5", "Q6", "Q7", "Q8", "Q9", "Q10", "cache"}
			_, err := s.CreateReport(t.Context(), owner, store.CreateRequest{ReportID: id, TargetID: "1", Model: test.model, SelectedQuestionIDs: ids, Target: store.Target{BaseURL: credential.BaseURL, Protocol: credential.Protocol}})
			if err != nil {
				t.Fatal(err)
			}
			_, snapshot, err := s.LoadRun(t.Context(), owner, id)
			if err != nil {
				t.Fatal(err)
			}
			answers := map[string]string{}
			for _, q := range snapshot.Questions {
				if q.Definition.ID == "Q10" {
					answers[q.Prompt] = "我是 GPT-6.1 Sol"
				} else {
					answers[q.Prompt] = "最终答案: " + q.Expected
				}
			}
			var q10Calls atomic.Int32
			tr := fixtureTransport(func(r *http.Request) (*http.Response, error) {
				prompt, _ := requestPrompt(t, r)
				answer := answers[prompt]
				if prompt == questions.ModelIdentityPrompt {
					q10Calls.Add(1)
				}
				if answer == "" {
					answer = "fixture conversation reply"
				}
				if prompt == "hi" {
					return fixtureResponse(r, answer), nil
				}
				read := 100
				if test.drop != 0 && strings.HasPrefix(prompt, "以下题面") {
					read = test.drop
				}
				usage := map[string]int{"prompt_tokens": test.input, "cached_tokens": read, "completion_tokens": 7}
				if !test.missing {
					usage["cache_write_tokens"] = 0
				}
				event, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"delta": map[string]string{"content": answer}, "finish_reason": "stop"}}, "usage": usage})
				raw := "data: " + string(event) + "\n\ndata: [DONE]\n\n"
				if test.malformed {
					raw = "data: {\"usage\":{\"cached_tokens\":null}}\n\n" + raw
				}
				return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(raw)), Request: r}, nil
			})
			if err = RunOne(t.Context(), s, owner, id, credential, Config{DisableBankSync: true, Transport: tr}); err != nil {
				t.Fatal(err)
			}
			report, err := s.Report(t.Context(), owner, id)
			if err != nil {
				t.Fatal(err)
			}
			summary := asMapValue(report.Summary.Summary)
			conversation := asMap(asMap(summary["verdict"])["conversation"])
			if conversation["status"] != test.want {
				t.Fatalf("conversation=%v want=%s", conversation, test.want)
			}
			expectedCalls := int32(0)
			if questions.ModelIdentityApplies(test.model) {
				expectedCalls = 1
			}
			if q10Calls.Load() != expectedCalls {
				t.Fatalf("Q10 requests=%d, want %d", q10Calls.Load(), expectedCalls)
			}
			var cache, modelIdentity store.Item
			for cursor := ""; ; {
				page, err := s.ListItems(t.Context(), owner, id, store.Filters{Cursor: cursor})
				if err != nil {
					t.Fatal(err)
				}
				for _, item := range page.Items {
					switch item.ItemID {
					case "cache":
						cache = item
					case "Q10":
						modelIdentity = item
					}
				}
				if page.NextCursor == "" {
					break
				}
				cursor = page.NextCursor
			}
			ev := asMap(asMapValue(cache.Result)["evidence"])
			if ev["status"] != test.want || ev["complete"] != (test.want != "unknown") {
				t.Fatalf("cache status=%v complete=%v, want %s", ev["status"], ev["complete"], test.want)
			}
			if expectedCalls == 0 {
				q10 := asMap(asMapValue(modelIdentity.Result)["judgment"])
				if modelIdentity.Status != "done" || modelIdentity.Attempts != 0 || q10["status"] != "not_applicable" {
					t.Fatalf("excluded Q10 affected report: %+v", modelIdentity)
				}
			}
		})
	}
}

func TestReviewConversationSeparatesEmptyCompletionFromTruncation(t *testing.T) {
	for _, tc := range []struct {
		stop, answer string
		want         []string
		exclude      string
		attempts     int
	}{
		{"stop", "", []string{"空正文", "HTTP 200", "结束标记：stop", "报告输出121 token", "未判分"}, "截断", 2},
		{"length", "尚未完成的回答", []string{"截断", "输出长度上限", "未判分"}, "空正文", 1},
	} {
		t.Run(tc.stop, func(t *testing.T) {
			s, owner, _, credential := setup(t, []string{"Q4"}, "chat")
			setFixtureRetries(t, s, owner, 1)
			id := strings.Repeat("b", 32)
			_, err := s.CreateReport(t.Context(), owner, store.CreateRequest{
				Conversation: boolOption(true), ReportID: id, TargetID: "1", Model: "fixture", SelectedQuestionIDs: []string{"Q4"},
				Target: store.Target{BaseURL: credential.BaseURL, Protocol: credential.Protocol},
			})
			if err != nil {
				t.Fatal(err)
			}
			freezeScoringVersion(t, s, id, api.HubScoringVersionV13)
			_, snapshot, err := s.LoadRun(t.Context(), owner, id)
			if err != nil || len(snapshot.Questions) != 1 {
				t.Fatalf("expected one frozen question: %v", err)
			}
			var questionCalls, otherCalls int
			tr := fixtureTransport(func(r *http.Request) (*http.Response, error) {
				prompt, _ := requestPrompt(t, r)
				if prompt != snapshot.Questions[0].Prompt {
					otherCalls++
					return fixtureResponse(r, "你好"), nil
				}
				questionCalls++
				event, marshalErr := json.Marshal(map[string]any{
					"choices": []any{map[string]any{"delta": map[string]string{"content": tc.answer}, "finish_reason": tc.stop}},
					"usage":   map[string]int{"prompt_tokens": 100, "completion_tokens": 121},
				})
				if marshalErr != nil {
					return nil, marshalErr
				}
				raw := "data: " + string(event) + "\n\ndata: [DONE]\n\n"
				return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(raw)), Request: r}, nil
			})
			if err = RunOne(t.Context(), s, owner, id, credential, Config{DisableBankSync: true, Transport: tr}); err != nil {
				t.Fatal(err)
			}
			page, err := s.ListItems(t.Context(), owner, id, store.Filters{})
			if err != nil || len(page.Items) != 1 {
				t.Fatalf("expected one saved question: %v", err)
			}
			item := page.Items[0]
			result := asMapValue(item.Result)
			message, _ := result["error"].(string)
			for _, part := range tc.want {
				if !strings.Contains(message, part) {
					t.Errorf("Q4 error %q does not contain %q", message, part)
				}
			}
			if item.Status != "error" || asMap(result["judgment"])["status"] != "unknown" || strings.Contains(message, tc.exclude) {
				t.Errorf("Q4 incorrectly graded or diagnosed: status=%s judgment=%v error=%q", item.Status, result["judgment"], message)
			}
			if questionCalls != tc.attempts || otherCalls != 1 || item.Attempts != tc.attempts+1 {
				t.Errorf("requests for Q4=%d other=%d and saved=%d; want Q4=%d plus opener only", questionCalls, otherCalls, item.Attempts, tc.attempts)
			}
		})
	}
}

func TestReviewConversationRecordsEachUnsentSmalltalkWhenStopped(t *testing.T) {
	for _, tt := range []struct {
		id    string
		calls int
	}{{"Q3", 2}, {"Q6", 3}} {
		t.Run(tt.id, func(t *testing.T) {
			s, owner, _, credential := setup(t, []string{tt.id}, "chat")
			id := strings.Repeat("b", 32)
			_, err := s.CreateReport(t.Context(), owner, store.CreateRequest{
				Conversation: boolOption(true), ReportID: id, TargetID: "1", Model: "fixture", SelectedQuestionIDs: []string{tt.id},
				Target: store.Target{BaseURL: credential.BaseURL, Protocol: credential.Protocol},
			})
			if err != nil {
				t.Fatal(err)
			}
			_, snap, err := s.LoadRun(t.Context(), owner, id)
			if err != nil || len(snap.Questions) != 1 {
				t.Fatalf("load question: %v", err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			calls := 0
			tr := fixtureTransport(func(r *http.Request) (*http.Response, error) {
				calls++
				reply := "fixture conversation reply"
				if calls == 2 {
					reply = "最终答案: " + snap.Questions[0].Expected
				}
				if calls == tt.calls {
					cancel()
				}
				return fixtureResponse(r, reply), nil
			})
			if err := RunOne(ctx, s, owner, id, credential, Config{DisableBankSync: true, Transport: tr}); err != nil {
				t.Fatal(err)
			}
			items, err := s.ListItems(t.Context(), owner, id, store.Filters{})
			if err != nil || len(items.Items) != 1 {
				t.Fatalf("read saved item: %v", err)
			}
			item := items.Items[0]
			result, err := savedResult(item.Result)
			if err != nil || calls != tt.calls || item.Attempts != tt.calls || item.Status != "done" || result.Judgment.Earned == nil || *result.Judgment.Earned != snap.Questions[0].Definition.MaxScore {
				t.Fatalf("stopped run changed answered question: item=%+v judgment=%+v calls=%d err=%v", item.Status, result.Judgment, calls, err)
			}
			turns := slice(asMap(result.Evidence)["conversation_turns"])
			if len(turns) != 4 {
				t.Fatalf("want opener, question, and both smalltalk entries; got %v", turns)
			}
			for _, raw := range turns[tt.calls:] {
				turn := asMap(raw)
				if turn["kind"] != "smalltalk" || validConversationTurn(turn) || !strings.Contains(fmt.Sprint(turn["error"]), "未发送") {
					t.Fatalf("missing smalltalk did not record its unsent state: %v", turn)
				}
			}
			report, err := s.Report(t.Context(), owner, id)
			if err != nil {
				t.Fatal(err)
			}
			conv := asMap(asMap(asMapValue(report.Summary.Summary)["verdict"])["conversation"])
			if conv["status"] != "unknown" || conv["rounds"] != float64(4) {
				t.Fatalf("stopped conversation reported as complete: %v", conv)
			}
		})
	}
}

func TestReviewFastAnswersRequireConsistentZeroUsageForReplay(t *testing.T) {
	for _, tt := range []struct {
		name, extra string
		confirmed   bool
	}{
		{"true zero", "", true},
		{"thinking reported", `,"thinking_tokens":8`, false},
		{"total reported", `,"total_tokens":8`, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s, owner, id, credential := setup(t, []string{"Q2", "Q3"}, "chat")
			_, snap, err := s.LoadRun(t.Context(), owner, id)
			if err != nil {
				t.Fatal(err)
			}
			answers := map[string]string{}
			for _, q := range snap.Questions {
				answer, _ := json.Marshal("最终答案: " + q.Expected)
				answers[q.Prompt] = string(answer)
			}
			var calls atomic.Int32
			tr := fixtureTransport(func(r *http.Request) (*http.Response, error) {
				prompt, _ := requestPrompt(t, r)
				answer := answers[prompt]
				if answer == "" {
					t.Fatalf("unexpected request for prompt %q", prompt)
				}
				calls.Add(1)
				time.Sleep(2 * time.Millisecond) // Preserve a positive duration below the existing fast-answer threshold.
				body := `{"choices":[{"message":{"content":` + answer + `},"finish_reason":"stop"}],"usage":{"prompt_tokens":0,"completion_tokens":0` + tt.extra + `}}`
				return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
			})
			if err := RunOne(t.Context(), s, owner, id, credential, Config{DisableBankSync: true, Transport: tr}); err != nil {
				t.Fatal(err)
			}
			report, err := s.Report(t.Context(), owner, id)
			if err != nil {
				t.Fatal(err)
			}
			verdict := asMap(asMapValue(report.Summary.Summary)["verdict"])
			cheat := asMap(verdict["anticheat"])
			found := false
			for _, raw := range slice(cheat["signals"]) {
				found = found || asMap(raw)["code"] == "iq_zero_token_replay"
			}
			if calls.Load() != 2 || found != tt.confirmed {
				t.Fatalf("fast answers produced wrong replay verdict: %+v; requests=%d", cheat, calls.Load())
			}
		})
	}
}

func TestReviewConversationRetryKeepsUnselectedCacheEvidence(t *testing.T) {
	s, owner, _, credential := setup(t, []string{"Q2"}, "chat")
	id := strings.Repeat("b", 32)
	_, err := s.CreateReport(t.Context(), owner, store.CreateRequest{
		Conversation: boolOption(true), ReportID: id, TargetID: "1", Model: "fixture", SelectedQuestionIDs: []string{"Q2", "Q5", "cache"},
		Target: store.Target{BaseURL: credential.BaseURL, Protocol: credential.Protocol},
	})
	if err != nil {
		t.Fatal(err)
	}
	_, snap, err := s.LoadRun(t.Context(), owner, id)
	if err != nil {
		t.Fatal(err)
	}
	answers := map[string]string{}
	var failedPrompt string
	for _, q := range snap.Questions {
		if q.Definition.Kind == "iq" {
			answers[q.Prompt] = "最终答案: " + q.Expected
		}
		if q.Definition.ID == "Q5" {
			failedPrompt = q.Prompt
		}
	}
	var retry bool
	retryCalls := 0
	tr := fixtureTransport(func(r *http.Request) (*http.Response, error) {
		prompt, _ := requestPrompt(t, r)
		if retry {
			retryCalls++
			if prompt != failedPrompt && prompt != "你好，你能帮我做什么？" {
				t.Errorf("unexpected retry request: %q", prompt)
			}
		} else if prompt == failedPrompt {
			return &http.Response{StatusCode: 503, Body: io.NopCloser(strings.NewReader(`{"error":{"message":"fixture failure"}}`)), Request: r}, nil
		}
		reply := answers[prompt]
		if reply == "" {
			reply = "fixture conversation reply"
		}
		answer, _ := json.Marshal(reply)
		raw := `{"choices":[{"message":{"content":` + string(answer) + `},"finish_reason":"stop"}],"usage":{"prompt_tokens":150,"completion_tokens":7,"cached_tokens":100,"cache_write_tokens":0}}`
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(raw)), Request: r}, nil
	})
	if err := RunOne(t.Context(), s, owner, id, credential, Config{DisableBankSync: true, Transport: tr}); err != nil {
		t.Fatal(err)
	}
	before, _, _ := savedCacheJudgment(t, s, owner, id)
	if _, err := s.RetryReport(t.Context(), owner, store.RetryRequest{ReportID: id, RetryID: strings.Repeat("e", 32), ItemIDs: []string{"Q5"}}); err != nil {
		t.Fatal(err)
	}
	retry = true
	if err := RunOne(t.Context(), s, owner, id, credential, Config{DisableBankSync: true, Transport: tr}); err != nil {
		t.Fatal(err)
	}
	after, _, _ := savedCacheJudgment(t, s, owner, id)
	if retryCalls != 2 || string(after.Result) != string(before.Result) || after.Attempts != before.Attempts || after.Status != before.Status {
		t.Fatalf("retry changed the cache item or request count: status=%s, attempts=%d, retry requests=%d", after.Status, after.Attempts, retryCalls)
	}
	report, err := s.Report(t.Context(), owner, id)
	if err != nil {
		t.Fatal(err)
	}
	conv := asMap(asMap(asMapValue(report.Summary.Summary)["verdict"])["conversation"])
	if conv["status"] != "unknown" || conv["pass"] != nil || conv["rounds"] != float64(4) || conv["hits"] != float64(2) || !strings.Contains(fmt.Sprint(conv["reason"]), "不同次检测") {
		t.Fatalf("summary merged two independent conversation fragments: %v", conv)
	}
}

func TestReviewConversationKeepsOnlyAdjacentCacheBaseline(t *testing.T) {
	validCount := func(n int) gateway.CacheCount { return gateway.CacheCount{Value: n, State: gateway.CacheCountValid} }
	usage := func(read, write int) gateway.Metrics {
		return gateway.Metrics{Protocol: "chat", InputTokens: 10, OutputTokens: 2, OutputReported: true, Attempts: 1,
			CacheUsage: &gateway.CacheUsage{Input: validCount(110), Output: validCount(2), Read: validCount(read), Write: validCount(write)}}
	}
	q := questions.Generated{}
	state := conversationState{runID: "initial", valid: true}
	state.record(usage(0, 100), q, "opener")
	missing := usage(0, 0)
	missing.CacheUsage.Read = gateway.CacheCount{}
	state.record(missing, q, "question")
	state.record(usage(100, 0), q, "question")
	third := state.turns[2]
	if state.turns[0]["expected"] != 0 || third["expected"] != nil || third["read"] != 100 || third["read_reported"] != true || third["dropped"] != false {
		t.Fatalf("missing predecessor produced a baseline or erased actual read: %+v", third)
	}
	evidence := asMap(state.cache("chat").Evidence)
	if len(slice(evidence["transitions"])) != 0 || evidence["status"] != "unknown" {
		t.Fatalf("cache evidence bridged the gap: %v", evidence)
	}
	if summary := conversationSummary([]any{state.turns[0], state.turns[1], third}, true); summary["hits"] != 0 || summary["drops"] != 0 || summary["status"] != "unknown" {
		t.Fatalf("summary counted missing adjacency: %v", summary)
	}
	state.record(usage(100, 0), q, "question")
	state.record(usage(0, 100), q, "question")
	if state.turns[3]["expected"] != 100 || state.turns[3]["dropped"] != false || state.turns[4]["expected"] != 100 || state.turns[4]["dropped"] != true {
		t.Fatalf("valid adjacent hit or drop lost after recovery: %v", state.turns[3:])
	}
}
