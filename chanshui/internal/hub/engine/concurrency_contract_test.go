package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kiss-kedaya/chanshui/internal/api"
	"github.com/kiss-kedaya/chanshui/internal/hub/questions"
	"github.com/kiss-kedaya/chanshui/internal/hub/store"
)

// The slow first answer must not hold a freed slot after the fast second answer.
func TestConcurrencyRefillsSlotBeforeSlowAnswerCompletes(t *testing.T) {
	s, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	o := store.Owner{UserID: "concurrency-contract", WorkspaceID: "isolated"}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	settings, err := s.Settings(ctx, o)
	if err != nil {
		t.Fatal(err)
	}
	settings.Concurrency = 2
	if _, err = s.SaveSettings(ctx, o, settings); err != nil {
		t.Fatal(err)
	}
	ids := []string{}
	for i, prompt := range []string{"slow-first", "fast-second", "replacement-third"} {
		q := questions.Definition{ID: fmt.Sprintf("custom:%032x", i+1), Title: prompt, Kind: "iq", Enabled: true, Order: i, Template: prompt, Parameters: map[string]any{"generator": "static"}, Judge: questions.Judge{Type: "manual"}}
		if _, err = s.SaveQuestion(ctx, o, q, 0, false); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, q.ID)
	}
	id := strings.Repeat("c", 32)
	c := Credential{BaseURL: "https://fixture.invalid", Key: "isolated-only", Protocol: "chat"}
	if _, err = s.CreateReport(ctx, o, store.CreateRequest{Conversation: boolOption(false), ReportID: id, TargetID: "isolated", Model: "fixture", SelectedQuestionIDs: ids, Target: store.Target{BaseURL: c.BaseURL, Protocol: c.Protocol}}); err != nil {
		t.Fatal(err)
	}
	slowStarted, thirdStarted, releaseSlow := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var release sync.Once
	t.Cleanup(func() { release.Do(func() { close(releaseSlow) }) })
	fake := fixtureTransport(func(r *http.Request) (*http.Response, error) {
		raw, _ := io.ReadAll(r.Body)
		switch {
		case strings.Contains(string(raw), "slow-first"):
			close(slowStarted)
			select {
			case <-releaseSlow:
			case <-r.Context().Done():
				return nil, r.Context().Err()
			}
		case strings.Contains(string(raw), "fast-second"):
			select {
			case <-slowStarted:
			case <-r.Context().Done():
				return nil, r.Context().Err()
			}
		case strings.Contains(string(raw), "replacement-third"):
			close(thirdStarted)
		}
		return fixtureResponse(r, "已保存的隔离答案"), nil
	})
	done := make(chan error, 1)
	go func() { done <- RunOne(ctx, s, o, id, c, Config{DisableBankSync: true, Transport: fake}) }()
	select {
	case <-thirdStarted:
	case <-time.After(time.Second):
		t.Error("the freed slot did not start the third question while the first answer was pending")
	}
	release.Do(func() { close(releaseSlow) })
	if err = <-done; err != nil {
		t.Fatal(err)
	}
	page, err := s.ListItems(ctx, o, id, store.Filters{})
	if err != nil || len(page.Items) != 3 {
		t.Fatal(page, err)
	}
	for _, item := range page.Items {
		var result itemResult
		if err = json.Unmarshal(item.Result, &result); err != nil {
			t.Fatal(err)
		}
		if item.Attempts != 1 || result.Attempts != 1 {
			t.Errorf("question %s has mixed request counts: stored=%d result=%d", item.ItemID, item.Attempts, result.Attempts)
		}
	}
}

// The default creation UI now explicitly selects the existing independent mode.
// The actual built-in reasoning prompts must be simultaneously in flight, not
// just independent custom-question fixtures or separate item statuses.
func TestIndependentBuiltInReasoningPaperReachesAllQuestions(t *testing.T) {
	t.Run("current", func(t *testing.T) { checkIndependentPaper(t, "") })
	t.Run("V14", func(t *testing.T) { checkIndependentPaper(t, api.HubScoringVersionV14) })
}

func checkIndependentPaper(t *testing.T, savedVersion string) {
	t.Helper()
	var defs []questions.Definition
	for _, q := range questions.Presets() {
		if q.Kind == "iq" {
			defs = append(defs, q)
		}
	}
	s, owner, id, credential := configuredReport(t, defs, "gpt-6.2-sol")
	if savedVersion != "" {
		freezeScoringVersion(t, s, id, savedVersion)
	}
	if _, err := s.RuntimeDB().ExecContext(t.Context(), `UPDATE hub_reports SET snapshot_json=json_set(snapshot_json,'$.settings.concurrency',32) WHERE report_id=?`, id); err != nil {
		t.Fatal(err)
	}
	_, snap, err := s.LoadRun(t.Context(), owner, id)
	if err != nil {
		t.Fatal(err)
	}
	if snap.Conversation || len(snap.Questions) != 10 {
		t.Fatalf("fixture did not select the ten independent built-in prompts: %d / %v", len(snap.Questions), snap.Conversation)
	}
	byPrompt := map[string]questions.Generated{}
	for _, q := range snap.Questions {
		byPrompt[q.Prompt] = q
	}
	arrivals := make(chan string, len(snap.Questions))
	release := make(chan struct{})
	var mu sync.Mutex
	var unexpected []string
	fake := fixtureTransport(func(r *http.Request) (*http.Response, error) {
		prompt, body := requestPrompt(t, r)
		if item, ok := byPrompt[prompt]; ok {
			for _, raw := range body["messages"].([]any) {
				if asMap(raw)["role"] == "assistant" {
					mu.Lock()
					unexpected = append(unexpected, "独立正式题包含先前回答")
					mu.Unlock()
				}
			}
			arrivals <- item.Definition.ID
			select {
			case <-release:
			case <-r.Context().Done():
				return nil, r.Context().Err()
			}
			answer := item.Expected
			if item.Definition.Judge.Type == questions.ModelIdentityJudge {
				// The generated expected text is a grading description, not a
				// model response. Use the existing known-result fixture.
				answer = "我不知道具体型号。"
			}
			return fixtureResponse(r, answer), nil
		}
		mu.Lock()
		unexpected = append(unexpected, "独立答题发出了题面以外的请求")
		mu.Unlock()
		return nil, fmt.Errorf("unexpected synthetic request")
	})
	done := make(chan error, 1)
	go func() {
		done <- RunOne(t.Context(), s, owner, id, credential, Config{DisableBankSync: true, Transport: fake})
	}()
	seen := map[string]bool{}
	timer := time.NewTimer(5 * time.Second)
wait:
	for len(seen) != len(snap.Questions) {
		select {
		case name := <-arrivals:
			seen[name] = true
		case <-timer.C:
			break wait
		}
	}
	timer.Stop()
	close(release)
	if err = <-done; err != nil {
		t.Fatal(err)
	}
	if len(seen) != 10 || len(unexpected) != 0 || len(arrivals) != 0 {
		t.Fatalf("实际同时到达 %d/10，意外请求%v，额外正式题%d", len(seen), unexpected, len(arrivals))
	}
	report, err := s.Report(t.Context(), owner, id)
	if err != nil || report.Status != "done" || report.ItemCounts["done"] != 10 {
		t.Fatalf("原题保存不完整：状态%s，完成%d，错误%v", report.Status, report.ItemCounts["done"], err)
	}
}

func TestSelectedMultiTurnWithoutApplicableReasoningKeepsIndependentCache(t *testing.T) {
	for _, ids := range [][]string{{"cache"}, {"Q10", "cache"}} {
		t.Run(strings.Join(ids, "-"), func(t *testing.T) {
			s, owner, _, credential := setup(t, []string{"cache"}, "chat")
			id := strings.Repeat("9", 32)
			_, err := s.CreateReport(t.Context(), owner, store.CreateRequest{Conversation: boolOption(true), ReportID: id, TargetID: "1", Model: "fixture", SelectedQuestionIDs: ids, Target: store.Target{BaseURL: credential.BaseURL, Protocol: credential.Protocol}})
			if err != nil {
				t.Fatal(err)
			}
			var calls atomic.Int32
			fake := fixtureTransport(func(r *http.Request) (*http.Response, error) {
				calls.Add(1)
				prompt, _ := requestPrompt(t, r)
				if prompt == questions.ModelIdentityPrompt {
					t.Error("不适用的推理题不应发送")
				}
				return fixtureResponse(r, "OK"), nil
			})
			if err := RunOne(t.Context(), s, owner, id, credential, Config{DisableBankSync: true, Transport: fake}); err != nil {
				t.Fatal(err)
			}
			var attempts int
			var raw string
			if err := s.RuntimeDB().QueryRowContext(t.Context(), `SELECT attempts,result_json FROM hub_items WHERE report_id=? AND item_id='cache'`, id).Scan(&attempts, &raw); err != nil {
				t.Fatal(err)
			}
			var result itemResult
			if err := json.Unmarshal([]byte(raw), &result); err != nil {
				t.Fatal(err)
			}
			if calls.Load() != 6 || attempts != 6 || asMap(result.Evidence)["source"] == "conversation" {
				t.Fatalf("勾选多轮但无适用推理会话应独立运行六轮：实际=%d 保存=%d", calls.Load(), attempts)
			}
		})
	}
}

// The editor bypasses ProbeRunner. A slow temperature check must not delay
// the independent protocol checks after the edited prompt has been answered.
func TestEditedThinkingPromptReleasesIndependentProtocolChecks(t *testing.T) {
	q, _ := questions.Preset("thinking")
	q.Template = "Fixture edited thinking question."
	s, owner, id, cred := configuredReport(t, []questions.Definition{q}, "claude-opus-5-5")
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var prompt, temp, protocol atomic.Int32
	temperatureStarted, protocolStarted := make(chan struct{}), make(chan struct{})
	transport := fixtureTransport(func(r *http.Request) (*http.Response, error) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			return nil, err
		}
		var fields map[string]any
		if err = json.Unmarshal(body, &fields); err != nil {
			return nil, err
		}
		var wait <-chan struct{}
		switch {
		case strings.Contains(string(body), q.Template):
			prompt.Add(1)
		case fields["max_tokens"] == float64(8) && strings.Contains(string(body), `"Reply OK"`):
			if temp.Add(1) == 1 {
				close(temperatureStarted)
			}
			wait = protocolStarted
		case fields["foo_unknown_field"] != nil:
			if protocol.Add(1) == 1 {
				close(protocolStarted)
			}
			wait = temperatureStarted
		}
		if wait != nil {
			if prompt.Load() != 1 {
				t.Error("edited prompt must be answered before the independent checks")
			}
			select {
			case <-wait:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		return fixtureResponse(r, "OK"), nil
	})
	err := RunOne(ctx, s, owner, id, cred, Config{DisableBankSync: true, Transport: transport})
	if err != nil || ctx.Err() != nil || prompt.Load() != 1 || temp.Load() != 1 || protocol.Load() != 1 {
		t.Fatalf("edited prompt=%d, temperature=%d, protocol=%d, run=%v, context=%v", prompt.Load(), temp.Load(), protocol.Load(), err, ctx.Err())
	}
}
