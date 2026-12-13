package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kiss-kedaya/chanshui/internal/api"
	"github.com/kiss-kedaya/chanshui/internal/deepseekcheck"
	"github.com/kiss-kedaya/chanshui/internal/gateway"
	"github.com/kiss-kedaya/chanshui/internal/hub/questions"
	"github.com/kiss-kedaya/chanshui/internal/hub/store"
)

func concurrentFixture(t *testing.T, count, concurrency int, configure ...func(*store.Settings)) (*store.Store, store.Owner, string, Credential) {
	t.Helper()
	s, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	o := store.Owner{UserID: "concurrency-fixture", WorkspaceID: "isolated"}
	settings, err := s.Settings(t.Context(), o)
	if err != nil {
		t.Fatal(err)
	}
	settings.Concurrency = concurrency
	settings.Protocol = "chat"
	settings.Retries = 0
	for _, option := range configure {
		option(&settings)
	}
	if _, err = s.SaveSettings(t.Context(), o, settings); err != nil {
		t.Fatal(err)
	}
	for _, preset := range questions.Presets() {
		q, err := s.Question(t.Context(), o, preset.ID)
		if err != nil {
			t.Fatal(err)
		}
		if err = s.DeleteQuestion(t.Context(), o, q.ID, q.Revision); err != nil {
			t.Fatal(err)
		}
	}
	ids := []string{}
	for i := 0; i < count; i++ {
		q := questions.Definition{ID: fmt.Sprintf("custom:%032x", i+1), Title: fmt.Sprintf("并发隔离题%d", i), Kind: "iq", Enabled: true, Order: i, Template: fmt.Sprintf("fixture-request-%d", i), Parameters: map[string]any{"generator": "static"}, Judge: questions.Judge{Type: "manual"}}
		if i >= 32 {
			q.Kind = "fingerprint_behavior"
			q.Parameters = map[string]any{"generator": "fingerprint_behavior_v1", "slot": 0, "probeKind": "refusal-x2"}
		}
		if _, err = s.SaveQuestion(t.Context(), o, q, 0, false); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, q.ID)
	}
	id := strings.Repeat("e", 32)
	c := Credential{BaseURL: "https://fixture.invalid", Key: "isolated-fixture-key", Protocol: "chat"}
	if _, err = s.CreateReport(t.Context(), o, store.CreateRequest{Conversation: boolOption(false), ReportID: id, TargetID: "isolated", Model: "fixture", SelectedQuestionIDs: ids, Target: store.Target{BaseURL: c.BaseURL, Protocol: c.Protocol}}); err != nil {
		t.Fatal(err)
	}
	return s, o, id, c
}

func TestConfiguredConcurrencyAndNotificationSafety(t *testing.T) {
	for _, limit := range []int{2, 32, 50, 64, 100} {
		t.Run(fmt.Sprint(limit), func(t *testing.T) {
			count := limit + 5
			s, o, id, c := concurrentFixture(t, count, limit)
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			var active, peak, calls, notifying, overlap atomic.Int32
			release := make(chan struct{})
			var once sync.Once
			fake := fixtureTransport(func(r *http.Request) (*http.Response, error) {
				raw, _ := io.ReadAll(r.Body)
				r.Body = io.NopCloser(strings.NewReader(string(raw)))
				if strings.Contains(string(raw), `"content":"hi"`) {
					return fixtureResponse(r, "OK"), nil
				}
				n := active.Add(1)
				defer active.Add(-1)
				calls.Add(1)
				for old := peak.Load(); n > old; old = peak.Load() {
					if peak.CompareAndSwap(old, n) {
						break
					}
				}
				if int(n) == limit {
					once.Do(func() { close(release) })
				}
				select {
				case <-release:
				case <-r.Context().Done():
					return nil, r.Context().Err()
				}
				return fixtureResponse(r, "已保存回答"), nil
			})
			err := RunOne(ctx, s, o, id, c, Config{DisableBankSync: true, Transport: fake, Notify: func(string, map[string]any) {
				if notifying.Add(1) != 1 {
					overlap.Add(1)
				}
				runtime.Gosched()
				notifying.Add(-1)
			}})
			if err != nil || calls.Load() != int32(count) || peak.Load() != int32(limit) || overlap.Load() != 0 {
				t.Fatalf("limit=%d count=%d calls=%d peak=%d concurrentNotify=%d error=%v", limit, count, calls.Load(), peak.Load(), overlap.Load(), err)
			}
			cursor := ""
			total := 0
			for {
				page, err := s.ListItems(ctx, o, id, store.Filters{Cursor: cursor})
				if err != nil {
					t.Fatal(err)
				}
				for _, item := range page.Items {
					var result itemResult
					if err = json.Unmarshal(item.Result, &result); err != nil {
						t.Fatal(err)
					}
					if (item.Attempts != 1 && !(count > 32 && item.Attempts == 2)) || item.Attempts != result.Attempts {
						t.Fatalf("mixed item attempts %+v result=%+v", item, result)
					}
					total++
				}
				if page.NextCursor == "" {
					break
				}
				cursor = page.NextCursor
			}
			if total != count {
				t.Fatalf("saved %d questions, want%d", total, count)
			}
		})
	}
}

func TestUnlimitedIndependentCacheRunsWhileUnrelatedQuestionWaits(t *testing.T) {
	const prompt = "blocked-unrelated-iq-fixture"
	itemID := "custom:" + strings.Repeat("b", 32)
	s, o, id, cred := setupReport(t, []string{itemID, "cache"}, "chat", func(s *store.Store, owner store.Owner) {
		q := questions.Definition{ID: itemID, Title: "并发顺序隔离题", Kind: "iq", Enabled: true, Order: 1, Template: prompt, Parameters: map[string]any{"generator": "static"}, Judge: questions.Judge{Type: "manual"}}
		if _, err := s.SaveQuestion(t.Context(), owner, q, 0, false); err != nil {
			t.Fatal(err)
		}
	})
	ctx, cancel := context.WithCancel(t.Context())
	started, release, cacheSaved := make(chan struct{}), make(chan struct{}), make(chan struct{})
	done := make(chan error, 1)
	transport := fixtureTransport(func(req *http.Request) (*http.Response, error) {
		raw, err := io.ReadAll(req.Body)
		if err != nil {
			return nil, err
		}
		if strings.Contains(string(raw), prompt) {
			close(started)
			select {
			case <-release:
			case <-req.Context().Done():
				return nil, req.Context().Err()
			}
			// This question tests dispatch order. Omit usage so its answer does
			// not trigger an unrelated cold tokenizer load during finalization.
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"choices":[{"message":{"content":"fixture answer"},"finish_reason":"stop"}]}`)),
				Request:    req,
			}, nil
		}
		return fixtureResponse(req, "fixture answer"), nil
	})
	go func() {
		done <- RunOne(ctx, s, o, id, cred, Config{DisableBankSync: true, Transport: transport, Notify: func(event string, data map[string]any) {
			if event == "item-saved" && data["itemId"] == "cache" {
				close(cacheSaved)
			}
		}})
	}()
	finished := false
	t.Cleanup(func() {
		cancel()
		if finished {
			return
		}
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Error("cancel did not release the fixture run")
		}
	})
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("fixture question did not start")
	}
	select {
	case <-cacheSaved:
	case <-time.After(time.Second):
		t.Fatal("independent cache waited for the unrelated blocked question")
	}
	close(release)
	select {
	case err := <-done:
		finished = true
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("run did not finish after releasing its unrelated question")
	}
}

func TestLimitedAttemptsRemainAvailableToTheEarlierProbeBatch(t *testing.T) {
	ids := []string{"cache"}
	for i := 0; i < 20; i++ {
		ids = append(ids, fmt.Sprintf("custom:%032x", i+1))
	}
	s, o, id, cred := setupReport(t, ids, "chat", func(s *store.Store, owner store.Owner) {
		settings, err := s.Settings(t.Context(), owner)
		if err != nil {
			t.Fatal(err)
		}
		settings.MaxAttempts = 16
		if _, err := s.SaveSettings(t.Context(), owner, settings); err != nil {
			t.Fatal(err)
		}
		for i, itemID := range ids[1:] {
			q := questions.Definition{ID: itemID, Title: "普通题额度夹具", Kind: "iq", Enabled: true, Order: i, Template: "ordinary=" + itemID, Parameters: map[string]any{"generator": "static"}, Judge: questions.Judge{Type: "manual"}}
			if _, err := s.SaveQuestion(t.Context(), owner, q, 0, false); err != nil {
				t.Fatal(err)
			}
		}
	})
	var calls atomic.Int32
	err := RunOne(t.Context(), s, o, id, cred, Config{DisableBankSync: true, Transport: fixtureTransport(func(req *http.Request) (*http.Response, error) {
		calls.Add(1)
		return fixtureResponse(req, "fixture answer"), nil
	})})
	if err != nil || calls.Load() != 16 {
		t.Fatalf("limited transport sent %d requests: %v", calls.Load(), err)
	}
	for cursor := ""; ; {
		page, err := s.ListItems(t.Context(), o, id, store.Filters{Cursor: cursor})
		if err != nil {
			t.Fatal(err)
		}
		for _, item := range page.Items {
			if item.ItemID == "cache" {
				if item.Attempts != 0 {
					t.Fatalf("later cache probe spent the earlier batch's attempts: %d", item.Attempts)
				}
				return
			}
		}
		if page.NextCursor == "" {
			break
		}
		cursor = page.NextCursor
	}
	t.Fatal("cache probe was omitted from the report")
}

func TestPreferredThinkingEvidenceIsFixedBeforeEarlyClaudeDeep(t *testing.T) {
	dep := &dependencyState{answers: make(map[string]api.QuestionResult)}
	gates := probeDependencies{pending: make(map[string]questions.Definition)}
	for _, id := range []string{"Q6", "Q7", "Q8", "thinking"} {
		def, _ := questions.Preset(id)
		gates.include(def)
	}
	thinkingDef, _ := questions.Preset("thinking")
	deepDef, _ := questions.Preset("claude_deep")
	jobs := []probeJob{{definition: thinkingDef}, {definition: deepDef}}
	observe := func(id, thought, signature string) {
		def, _ := questions.Preset(id)
		dep.observe(questions.Generated{Definition: def, Prompt: id + " prompt"}, itemResult{
			Judgment: questions.Judgment{Status: "known"}, Evidence: api.QuestionResult{
				ID: id, ThinkingText: thought, Signature: signature, Metrics: gateway.Metrics{ReceivedAtMs: 42},
			},
		})
		delete(gates.pending, id)
	}
	cfg := Config{dependencies: dep}
	observe("Q6", "first", "Q6-signature")
	if got := gates.ready(t.Context(), cfg, true, false, jobs); got != -1 {
		t.Fatalf("Q6 alone released a probe before Q7 settled: %d", got)
	}
	observe("Q7", "better and longer", "Q7-signature")
	if got := gates.ready(t.Context(), cfg, true, false, jobs); got != 0 {
		t.Fatalf("ready Claude checks waited for ordinary Q8: %d", got)
	}
	if got := gates.ready(t.Context(), cfg, true, false, jobs[1:]); got != 0 {
		t.Fatal("deep check waited for the thinking audit despite sharing the same evidence")
	}
	observe("Q8", "much longer but lower priority", "Q8-signature")
	seed := dep.seed()
	deep, _ := dep.options()
	if seed == nil || seed.ID != "Q7" || deep.Signature != seed.Metrics.Signature || deep.ThinkingText != seed.Metrics.ThinkingText || deep.PriorUser != seed.Prompt || deep.SignatureCapturedAt.UnixMilli() != seed.Metrics.ReceivedAtMs {
		t.Fatalf("audits did not share the same preferred answer: %+v %+v", seed, deep)
	}
}

func TestRunOneClaudeAuditsShareSeedAndRespectFiniteBatchBudget(t *testing.T) {
	for _, tc := range []struct {
		name        string
		maxAttempts int
		deepCalls   int
		custom      bool
		customLast  bool
	}{
		{name: "unlimited", deepCalls: 15},
		{name: "finite", maxAttempts: 29, deepCalls: 5},
		{name: "with-custom-thinking", deepCalls: 15, custom: true},
		{name: "with-custom-thinking-last", deepCalls: 14, custom: true, customLast: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ids := []string{"Q6", "Q7", "Q8", "thinking", "claude_deep"}
			const customID = "custom:bc000000000000000000000000000001"
			const customPrompt = "Custom thinking audit must keep this independent prompt."
			overlap := tc.maxAttempts == 0 && !tc.custom
			if tc.custom {
				ids = append(ids, customID)
			}
			s, owner, _, cred := setupReport(t, ids, "anthropic", func(s *store.Store, owner store.Owner) {
				if tc.custom {
					q, _ := questions.Preset("thinking")
					q.ID, q.Title, q.Template, q.Enabled = customID, "独立思维隔离题", customPrompt, true
					if _, err := s.SaveQuestion(t.Context(), owner, q, 0, false); err != nil {
						t.Fatal(err)
					}
				}
				settings, err := s.Settings(t.Context(), owner)
				if err != nil {
					t.Fatal(err)
				}
				settings.Concurrency = 8
				settings.MaxAttempts = tc.maxAttempts
				if _, err = s.SaveSettings(t.Context(), owner, settings); err != nil {
					t.Fatal(err)
				}
			})
			const model = "claude-opus-4-6"
			id := strings.Repeat("c", 32)
			if _, err := s.CreateReport(t.Context(), owner, store.CreateRequest{
				Conversation: boolOption(false), ReportID: id, TargetID: "1", Model: model,
				SelectedQuestionIDs: ids, Target: store.Target{BaseURL: cred.BaseURL, Protocol: cred.Protocol},
			}); err != nil {
				t.Fatal(err)
			}
			_, snap, err := s.LoadRun(t.Context(), owner, id)
			if err != nil {
				t.Fatal(err)
			}
			ordinary := make(map[string]questions.Generated)
			for _, q := range snap.Questions {
				if q.Definition.Kind == "iq" {
					ordinary[q.Definition.ID] = q
				}
			}
			thoughts := map[string]string{"Q6": "short thought", "Q7": "longer preferred reasoning from Q7", "Q8": "even longer reasoning from a lower priority question Q8"}
			const signature = "fixture-signature-Q7"
			ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
			defer cancel()
			wait := func(ctx context.Context, signal <-chan struct{}) error {
				select {
				case <-signal:
					return nil
				case <-ctx.Done():
					return ctx.Err()
				}
			}
			q8Waiting, replayStarted, bindingStarted := make(chan struct{}), make(chan struct{}), make(chan struct{})
			customSaved, compatibleSaved := make(chan struct{}), make(chan struct{})
			var q8Once, replayOnce, bindingOnce sync.Once
			var mu sync.Mutex
			calls := make(map[string]int)
			var savedIQ, authenticReplays, alteredReplays, bindings, preflights atomic.Int32
			var customCalls, ordinaryAuth atomic.Int32
			var savedThinking atomic.Bool
			transport := fixtureTransport(func(r *http.Request) (*http.Response, error) {
				item, _ := r.Context().Value(itemAttemptContextKey{}).(*itemAttempts)
				if item == nil {
					return nil, fmt.Errorf("request missing item attribution")
				}
				mu.Lock()
				calls[item.ID]++
				mu.Unlock()
				if tc.maxAttempts > 0 {
					if (item.ID == "thinking" || item.ID == "claude_deep") && savedIQ.Load() != 3 {
						t.Errorf("%s used an attempt before the three ordinary questions saved", item.ID)
					}
					if item.ID == "claude_deep" && !savedThinking.Load() {
						t.Error("third batch used an attempt before the thinking result saved")
					}
				}
				if tc.custom && item.ID == "claude_deep" {
					select {
					case <-customSaved:
					default:
						t.Error("deep audit sent a request before the custom thinking result was saved")
					}
					if !savedThinking.Load() {
						t.Error("deep audit sent a request before the compatible thinking result was saved")
					}
				}
				var body struct {
					Messages []struct {
						Content json.RawMessage `json:"content"`
					} `json:"messages"`
				}
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body.Messages) == 0 {
					return nil, fmt.Errorf("invalid fixture request for %s: %v", item.ID, err)
				}
				var prompt string
				_ = json.Unmarshal(body.Messages[0].Content, &prompt)
				q, isOrdinary := ordinary[item.ID]
				if (isOrdinary || item.ID == customID) && prompt == "hi" && len(body.Messages) == 1 {
					preflights.Add(1)
					if isOrdinary {
						ordinaryAuth.Add(1)
					}
					return fixtureResponse(r, "OK"), nil
				}
				if item.ID == customID {
					if prompt == ordinary["Q6"].Prompt || prompt == ordinary["Q7"].Prompt || prompt == ordinary["Q8"].Prompt {
						t.Error("custom thinking used the shared seed instead of its own prompt")
						return nil, fmt.Errorf("wrong custom thinking request shape")
					}
					if prompt == customPrompt {
						if len(body.Messages) != 1 {
							t.Error("custom standalone prompt included prior turns")
						}
						customCalls.Add(1)
						if tc.customLast {
							if err := wait(r.Context(), compatibleSaved); err != nil {
								return nil, err
							}
						}
						return fixtureResponse(r, "custom answer without a signature"), nil
					}
					return fixtureResponse(r, "Claude"), nil
				}
				if isOrdinary {
					if prompt != q.Prompt || len(body.Messages) != 1 {
						return nil, fmt.Errorf("unexpected extra request for %s", item.ID)
					}
					if item.ID == "Q8" && overlap {
						q8Once.Do(func() { close(q8Waiting) })
						for _, signal := range []<-chan struct{}{replayStarted, bindingStarted} {
							if err := wait(r.Context(), signal); err != nil {
								return nil, err
							}
						}
					}
					raw, err := json.Marshal(map[string]any{
						"content": []map[string]string{
							{"type": "thinking", "thinking": thoughts[item.ID], "signature": "fixture-signature-" + item.ID},
							{"type": "text", "text": q.Expected},
						},
						"stop_reason": "end_turn", "usage": map[string]int{"input_tokens": 10, "output_tokens": 5},
					})
					if err != nil {
						return nil, err
					}
					return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(string(raw))), Request: r}, nil
				}

				binding := r.Header.Get("anthropic-beta") == "thinking-binding-controls-2026-08-01"
				var followup string
				_ = json.Unmarshal(body.Messages[len(body.Messages)-1].Content, &followup)
				replay := item.ID == "thinking" && followup == "Who are you? Answer in one short sentence."
				if binding || replay {
					var blocks []struct {
						Type, Thinking, Signature string
					}
					if len(body.Messages) != 3 || json.Unmarshal(body.Messages[1].Content, &blocks) != nil || len(blocks) == 0 ||
						prompt != ordinary["Q7"].Prompt || blocks[0].Type != "thinking" || blocks[0].Thinking != thoughts["Q7"] {
						t.Errorf("%s did not use the frozen Q7 evidence", item.ID)
						return nil, fmt.Errorf("%s did not replay the frozen Q7 prompt and thought", item.ID)
					}
					if binding {
						if item.ID != "claude_deep" || blocks[0].Signature != signature {
							t.Error("deep binding did not use the Q7 signature")
							return nil, fmt.Errorf("deep binding dropped the Q7 signature")
						}
						bindings.Add(1)
						if overlap {
							if err := wait(r.Context(), q8Waiting); err != nil {
								return nil, err
							}
							bindingOnce.Do(func() { close(bindingStarted) })
							if err := wait(r.Context(), replayStarted); err != nil {
								return nil, err
							}
						}
					} else if blocks[0].Signature == signature {
						authenticReplays.Add(1)
						if tc.custom && !tc.customLast {
							if err := wait(r.Context(), customSaved); err != nil {
								return nil, err
							}
						}
						if overlap {
							if err := wait(r.Context(), q8Waiting); err != nil {
								return nil, err
							}
							replayOnce.Do(func() { close(replayStarted) })
							if err := wait(r.Context(), bindingStarted); err != nil {
								return nil, err
							}
						}
					} else if blocks[0].Signature != "" {
						alteredReplays.Add(1)
					}
				}
				return fixtureResponse(r, "Claude"), nil
			})
			err = RunOne(ctx, s, owner, id, cred, Config{DisableBankSync: true, Transport: transport, Notify: func(event string, fields map[string]any) {
				if event != "item-saved" {
					return
				}
				itemID, _ := fields["itemId"].(string)
				if _, ok := ordinary[itemID]; ok {
					savedIQ.Add(1)
				}
				if itemID == "thinking" {
					savedThinking.Store(true)
					close(compatibleSaved)
				}
				if itemID == customID {
					close(customSaved)
				}
			}})
			wantBinding := int32(1)
			if tc.customLast {
				wantBinding = 0
			}
			if err != nil || ctx.Err() != nil || authenticReplays.Load() != 1 || alteredReplays.Load() != 1 ||
				(tc.maxAttempts == 0 && bindings.Load() != wantBinding) || preflights.Load() != 1 {
				t.Fatalf("run=%v timeout=%v authentic=%d altered=%d binding=%d auth=%d calls=%v", err, ctx.Err(), authenticReplays.Load(), alteredReplays.Load(), bindings.Load(), preflights.Load(), calls)
			}
			// One auth preflight, three questions, two replays, and eighteen
			// protocol requests all consume budget before the finite final batch.
			wantCustom := 0
			wantStandalone := 0
			if tc.custom {
				wantStandalone = 1
				wantCustom = 19 // One standalone prompt and eighteen original strictness requests.
			}
			if calls["Q6"]+calls["Q7"]+calls["Q8"] != 3+int(ordinaryAuth.Load()) || calls["thinking"] != 20 ||
				calls["claude_deep"] != tc.deepCalls || customCalls.Load() != int32(wantStandalone) ||
				calls[customID] != wantCustom+int(preflights.Load()-ordinaryAuth.Load()) {
				t.Fatalf("wrong per-batch wire counts: %v", calls)
			}
			var items []store.Item
			for cursor := ""; ; {
				page, err := s.ListItems(t.Context(), owner, id, store.Filters{Limit: 5, Cursor: cursor})
				if err != nil {
					t.Fatal(err)
				}
				items = append(items, page.Items...)
				if page.NextCursor == "" {
					break
				}
				cursor = page.NextCursor
			}
			if len(items) != len(ids) {
				t.Fatalf("missing saved results: got %d want %d", len(items), len(ids))
			}
			for _, item := range items {
				var saved itemResult
				if err = json.Unmarshal(item.Result, &saved); err != nil || item.Status != "done" || item.Attempts != calls[item.ItemID] || saved.Attempts != item.Attempts {
					t.Fatalf("item=%s status=%s saved=%d row=%d wire=%d error=%v", item.ItemID, item.Status, saved.Attempts, item.Attempts, calls[item.ItemID], err)
				}
			}
			report, err := s.Report(t.Context(), owner, id)
			var summary struct{ Attempts int }
			if err != nil || json.Unmarshal(report.Summary.Summary, &summary) != nil || summary.Attempts != 24+tc.deepCalls+wantCustom {
				t.Fatalf("wrong report attempt total: %d status=%s error=%v", summary.Attempts, report.Status, err)
			}
		})
	}
}

func TestRunOneDeepSeekReusesSavedToolAndSearchWhileUnrelatedQuestionWaits(t *testing.T) {
	const unrelatedPrompt = "Unrelated DeepSeek dispatch fixture"
	const unrelatedID = "custom:bc000000000000000000000000000002"
	const toolID = "call_00_AbCdEfGh12345678"
	ordinary := questions.Definition{ID: unrelatedID, Title: "独立慢题", Kind: "iq", Template: unrelatedPrompt, Parameters: map[string]any{"generator": "static"}, Judge: questions.Judge{Type: "manual"}}
	tools, _ := questions.Preset("tools")
	web, _ := questions.Preset("web")
	special, _ := questions.Preset("deepseek_official")
	s, owner, id, cred := configuredReport(t, []questions.Definition{ordinary, tools, web, special}, "deepseek-v4-pro")
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	unrelatedStarted, specialistStarted := make(chan struct{}), make(chan struct{})
	var releaseUnrelated, releaseSpecialist sync.Once
	var savedTool, savedWeb atomic.Bool
	var auth, toolCalls, webCalls, specialistCalls, ordinaryCalls atomic.Int32
	wait := func(ctx context.Context, signal <-chan struct{}) error {
		select {
		case <-signal:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	transport := fixtureTransport(func(r *http.Request) (*http.Response, error) {
		item, _ := r.Context().Value(itemAttemptContextKey{}).(*itemAttempts)
		if item == nil {
			return nil, fmt.Errorf("request missing item attribution")
		}
		var body struct {
			Messages []struct{ Role, Content string } `json:"messages"`
			Tools    []struct{ Function struct{ Name string } }
			Query    string `json:"query"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			return nil, err
		}
		prompt := ""
		if len(body.Messages) > 0 {
			prompt = body.Messages[0].Content
		}
		if item.ID != "deepseek_official" && prompt == "hi" && r.URL.Path == "/v1/chat/completions" {
			auth.Add(1)
			return fixtureResponse(r, "OK"), nil
		}
		jsonReply := func(raw string) *http.Response {
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(raw)), Request: r}
		}
		switch item.ID {
		case unrelatedID:
			ordinaryCalls.Add(1)
			if prompt != unrelatedPrompt+"\n"+questions.AnswerTail {
				t.Error("synthetic unrelated request did not contain its frozen prompt")
				return nil, fmt.Errorf("unexpected unrelated request")
			}
			releaseUnrelated.Do(func() { close(unrelatedStarted) })
			if err := wait(r.Context(), specialistStarted); err != nil {
				return nil, err
			}
			return jsonReply(`{"choices":[{"message":{"content":"answer"},"finish_reason":"stop"}]}`), nil
		case "tools":
			toolCalls.Add(1)
			if err := wait(r.Context(), unrelatedStarted); err != nil {
				return nil, err
			}
			if len(body.Messages) == 0 {
				return nil, fmt.Errorf("missing tool messages")
			}
			last := body.Messages[len(body.Messages)-1]
			if last.Role == "tool" && len(last.Content) >= 25 && !strings.HasPrefix(last.Content, "tool-confirm-") {
				return fixtureResponse(r, last.Content), nil
			}
			var nonce, name string
			var lhs, rhs int
			_, err := fmt.Sscanf(prompt, "Call %s exactly once with nonce %s and sum equal to %d+%d.", &name, &nonce, &lhs, &rhs)
			if err != nil || len(nonce) != 16 || len(body.Tools) != 1 || name == "audit_echo" || name != body.Tools[0].Function.Name || lhs < 11 || lhs > 49 || rhs < 11 || rhs > 49 {
				return nil, fmt.Errorf("wrong tool prompt")
			}
			arguments := fmt.Sprintf(`{"nonce":%q,"sum":%d}`, nonce, lhs+rhs)
			return jsonReply(fmt.Sprintf(`{"choices":[{"message":{"tool_calls":[{"id":%q,"type":"function","function":{"name":%q,"arguments":%q}}]},"finish_reason":"tool_calls"}]}`, toolID, name, arguments)), nil
		case "web":
			webCalls.Add(1)
			if r.URL.Path != "/v1/tools/search" || body.Query == "" {
				return nil, fmt.Errorf("wrong native search request")
			}
			if err := wait(r.Context(), unrelatedStarted); err != nil {
				return nil, err
			}
			return jsonReply(`{"results":[{"title":"isolated search fixture","snippet":"matching source","url":"https://fixture.invalid/source"}]}`), nil
		case "deepseek_official":
			specialistCalls.Add(1)
			if !savedTool.Load() || !savedWeb.Load() {
				t.Error("DeepSeek requested specialist probes before tool and search results were saved")
			}
			if r.URL.Path != "/v1/chat/completions" || strings.Contains(prompt, "Call get_weather") {
				t.Error("DeepSeek repeated a producer request despite having saved evidence")
			}
			releaseSpecialist.Do(func() { close(specialistStarted) })
			return fixtureResponse(r, "verified fixture"), nil
		default:
			return nil, fmt.Errorf("unexpected item %s", item.ID)
		}
	})
	if err := RunOne(ctx, s, owner, id, cred, Config{DisableBankSync: true, Transport: transport, Notify: func(event string, fields map[string]any) {
		if event != "item-saved" {
			return
		}
		switch fields["itemId"] {
		case "tools":
			savedTool.Store(true)
		case "web":
			savedWeb.Store(true)
		}
	}}); err != nil || ctx.Err() != nil {
		t.Fatalf("specialist was not dispatched while the unrelated request waited: %v / %v; actual auth/IQ/tool/search/specialist=%d/%d/%d/%d/%d", err, ctx.Err(), auth.Load(), ordinaryCalls.Load(), toolCalls.Load(), webCalls.Load(), specialistCalls.Load())
	}
	if auth.Load() != 1 || ordinaryCalls.Load() != 1 || toolCalls.Load() != 2 || webCalls.Load() != 1 || specialistCalls.Load() != 6 {
		t.Fatalf("unexpected requests auth/IQ/tool/search/specialist=%d/%d/%d/%d/%d", auth.Load(), ordinaryCalls.Load(), toolCalls.Load(), webCalls.Load(), specialistCalls.Load())
	}
	page, err := s.ListItems(t.Context(), owner, id, store.Filters{Limit: 4})
	if err != nil || len(page.Items) != 4 {
		t.Fatalf("missing saved producer or specialist items: %v", err)
	}
	for _, item := range page.Items {
		if item.ItemID != "deepseek_official" {
			continue
		}
		var result struct{ Evidence deepseekcheck.Verdict }
		if err := json.Unmarshal(item.Result, &result); err != nil || item.Attempts != 6 || result.Evidence.ToolCallID != toolID {
			t.Fatalf("specialist did not persist reused tool ID and six attempts: %v", err)
		}
		for _, check := range result.Evidence.Checks {
			if check.Name == "native_search" && check.Pass && check.Status == 200 {
				return
			}
		}
		t.Fatal("specialist did not persist the reused passing search result")
	}
	t.Fatal("missing specialist evidence")
}

func TestCancellationStopsFetchingQueuedQuestionsAndKeepsSavedAttempts(t *testing.T) {
	s, o, id, c := concurrentFixture(t, 8, 2)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	started := make(chan struct{}, 2)
	var calls atomic.Int32
	fake := fixtureTransport(func(r *http.Request) (*http.Response, error) {
		calls.Add(1)
		started <- struct{}{}
		<-r.Context().Done()
		return nil, r.Context().Err()
	})
	done := make(chan error, 1)
	go func() { done <- RunOne(ctx, s, o, id, c, Config{DisableBankSync: true, Transport: fake}) }()
	for i := 0; i < 2; i++ {
		select {
		case <-started:
		case <-time.After(time.Second):
			t.Fatal("configured requests did not start together")
		}
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("cancelled workers did not exit")
	}
	if calls.Load() != 2 {
		t.Fatal("cancelled task fetched waiting questions", calls.Load())
	}
	report, err := s.Report(context.Background(), o, id)
	if err != nil || report.Status != "cancelled" || report.ItemCounts["queued"] != 6 || report.ItemCounts["error"] != 2 {
		t.Fatalf("cancel did not preserve processed range: %+v %v", report, err)
	}
}

func TestAttemptAdmissionFailureDoesNotCountAnUnsentHTTPRequest(t *testing.T) {
	var sent atomic.Int32
	transport, _ := NewTransport(32, 1, false, fixtureTransport(func(r *http.Request) (*http.Response, error) { sent.Add(1); return fixtureResponse(r, "ok"), nil }))
	transport.BeforeAttempt = func(context.Context) error { return fmt.Errorf("isolated attempt write unavailable") }
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, "https://fixture.invalid", nil)
	if _, err := transport.RoundTrip(req); err == nil || sent.Load() != 0 || transport.Attempts.Load() != 0 {
		t.Fatal("failed admission counted or sent a request", err, sent.Load(), transport.Attempts.Load())
	}
}

func TestNotApplicableQuestionHasNoHTTPAttempts(t *testing.T) {
	s, o, id, c := queuedBeforeApplicabilityCheck(t, "fixture", "claude-opus-5-5", []string{"thinking"})
	var calls atomic.Int32
	err := RunOne(t.Context(), s, o, id, c, Config{DisableBankSync: true, Transport: fixtureTransport(func(r *http.Request) (*http.Response, error) {
		calls.Add(1)
		return fixtureResponse(r, "unexpected"), nil
	})})
	if err != nil || calls.Load() != 0 {
		t.Fatal("non-applicable question called the model", err, calls.Load())
	}
	page, err := s.ListItems(t.Context(), o, id, store.Filters{})
	if err != nil || len(page.Items) != 1 {
		t.Fatal(page, err)
	}
	var result itemResult
	json.Unmarshal(page.Items[0].Result, &result)
	if page.Items[0].Attempts != 0 || result.Attempts != 0 || result.Judgment.Status != "not_applicable" {
		t.Fatalf("non-applicable result got a paid attempt: %+v %+v", page.Items[0], result)
	}
	r, err := s.Report(t.Context(), o, id)
	if err != nil {
		t.Fatal(err)
	}
	var summary struct {
		Attempts int `json:"attempts"`
	}
	json.Unmarshal(r.Summary.Summary, &summary)
	if summary.Attempts != 0 {
		t.Fatal("non-applicable task consumed global attempts", summary.Attempts)
	}
}

func TestGlobalRequestBudgetStopsParallelRequestsWithoutInflatingItemAttempts(t *testing.T) {
	s, o, id, c := concurrentFixture(t, 40, 32, func(s *store.Settings) { s.MaxAttempts = 16 })
	var calls atomic.Int32
	err := RunOne(t.Context(), s, o, id, c, Config{DisableBankSync: true, Transport: fixtureTransport(func(r *http.Request) (*http.Response, error) {
		calls.Add(1)
		return fixtureResponse(r, "已保存回答"), nil
	})})
	if err != nil || calls.Load() != 16 {
		t.Fatalf("parallel budget: calls=%d err=%v", calls.Load(), err)
	}
	cursor := ""
	attempts := 0
	withAttempt := 0
	for {
		page, err := s.ListItems(t.Context(), o, id, store.Filters{Cursor: cursor})
		if err != nil {
			t.Fatal(err)
		}
		for _, item := range page.Items {
			var result itemResult
			json.Unmarshal(item.Result, &result)
			if item.Attempts != result.Attempts {
				t.Fatal("unsent request inflated result attempts", item.Attempts, result.Attempts)
			}
			attempts += item.Attempts
			if item.Attempts > 0 {
				withAttempt++
			}
		}
		if page.NextCursor == "" {
			break
		}
		cursor = page.NextCursor
	}
	if attempts != 16 || withAttempt < 15 || withAttempt > 16 {
		t.Fatalf("request budget leaked into unrelated items: attempts=%d items=%d", attempts, withAttempt)
	}
}

func TestConcurrentRetriesStayWithTheirOwnQuestion(t *testing.T) {
	s, o, id, c := concurrentFixture(t, 6, 3, func(s *store.Settings) { s.Retries = 1 })
	var mu sync.Mutex
	seen := map[string]int{}
	fake := fixtureTransport(func(r *http.Request) (*http.Response, error) {
		raw, _ := io.ReadAll(r.Body)
		question := ""
		for i := 0; i < 6; i++ {
			candidate := fmt.Sprintf("fixture-request-%d", i)
			if strings.Contains(string(raw), candidate) {
				question = candidate
				break
			}
		}
		mu.Lock()
		seen[question]++
		n := seen[question]
		mu.Unlock()
		if n == 1 {
			return &http.Response{StatusCode: 503, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"error":{"message":"isolated retry"}}`)), Request: r}, nil
		}
		return fixtureResponse(r, "已保存回答"), nil
	})
	if err := RunOne(t.Context(), s, o, id, c, Config{DisableBankSync: true, Transport: fake}); err != nil {
		t.Fatal(err)
	}
	cursor := ""
	count := 0
	for {
		page, err := s.ListItems(t.Context(), o, id, store.Filters{Cursor: cursor})
		if err != nil {
			t.Fatal(err)
		}
		for _, item := range page.Items {
			var result itemResult
			json.Unmarshal(item.Result, &result)
			if item.Attempts != 2 || result.Attempts != 2 {
				t.Fatal("retry counted against a different question", item.ItemID, item.Attempts, result.Attempts)
			}
			count++
		}
		if page.NextCursor == "" {
			break
		}
		cursor = page.NextCursor
	}
	if count != 6 || len(seen) != 6 {
		t.Fatal("concurrent retry lost a question", count, seen)
	}
}
