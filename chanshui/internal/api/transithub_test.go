package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kiss-kedaya/chanshui/internal/fingerprint"
	"github.com/kiss-kedaya/chanshui/internal/history"
	"github.com/kiss-kedaya/chanshui/internal/pelican"
)

type hubRoundTrip func(*http.Request) (*http.Response, error)

func (f hubRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// Exercise the handlers and their upstream clients without starting workers or a listener.
func hubHandlerTestServer(t *testing.T, rt http.RoundTripper) *Server {
	t.Helper()
	store, err := history.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	keys, err := newSealerWithStore(store)
	if err != nil {
		store.Close()
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(context.Background())
	t.Cleanup(func() { stop(); store.Close() })
	return &Server{
		store: store, keys: keys, ctx: ctx,
		queue: make(chan queuedJob, 1), tasks: map[string]*Task{}, activeByIP: map[string]int{},
		detectLimiter: newSlidingLimiter(defaultDetectRatePerMin, time.Minute),
		modelsLimiter: newSlidingLimiter(defaultModelsRatePerMin, time.Minute),
		askLimiter:    newSlidingLimiter(defaultAskRatePerMin, time.Minute),
		httpClient:    &http.Client{Transport: rt},
	}
}

func TestTransitHubTaggedModelProbes(t *testing.T) {
	for _, tc := range []struct {
		model    string
		protocol string
		probes   []string
	}{
		{"anthropic/[vip]claude-sonnet-5-6", "messages", []string{"identity_signals", "thinking", "claude_deep", "cache_force"}},
		{"openai/[vip]gpt-6.3-astra", "responses", []string{"identity_signals", "gpt_official"}},
	} {
		t.Run(tc.model, func(t *testing.T) {
			s := hubHandlerTestServer(t, nil)
			w := post(t, s, "/api/detect", map[string]any{
				"base_url": "https://gateway.invalid", "key": "fixture-key", "model": tc.model, "preset": "deep",
			})
			if w.Code != http.StatusAccepted {
				t.Fatalf("detect returned %d", w.Code)
			}
			job := <-s.queue
			defer job.task.cancel()
			client, err := s.client(job.request)
			if err != nil {
				t.Fatal(err)
			}
			if got := client.ProtocolFor(job.request.Model); got != tc.protocol {
				t.Errorf("protocol = %s, want %s", got, tc.protocol)
			}
			read := httptest.NewRecorder()
			s.Handler().ServeHTTP(read, httptest.NewRequest("GET", "/api/detect/"+job.task.ID, nil))
			var report struct {
				Model  string  `json:"model"`
				Probes []Probe `json:"probes"`
			}
			if read.Code != http.StatusOK || json.Unmarshal(read.Body.Bytes(), &report) != nil || report.Model != tc.model {
				t.Fatalf("report returned %d, model %q", read.Code, report.Model)
			}
			present := make(map[string]bool)
			for _, p := range report.Probes {
				present[p.ID] = true
			}
			for _, id := range tc.probes {
				if !present[id] {
					t.Errorf("missing probe %s", id)
				}
			}
		})
	}
}

func TestTransitHubTaggedModelBudgets(t *testing.T) {
	s, _, _, _ := testSetup(t)
	for model, want := range map[string]int{
		"claude-opus-4-5":                16384,
		"anthropic/[vip]claude-opus-4-5": 16384,
		"google/[vip]gemini-2.0-flash":   4096,
		"alibaba/[vip]qwen4-max":         16384,
		"tencent/[vip]hy4-preview":       16384,
	} {
		if got := numericProbeMaxTokens(s.currentBank(), model); got != want {
			t.Errorf("numericProbeMaxTokens(%q) = %d, want %d", model, got, want)
		}
	}
}

func TestTransitHubRetryFailedClaudeSpecialists(t *testing.T) {
	for _, failed := range []string{"cache_force", "claude_deep"} {
		t.Run(failed, func(t *testing.T) {
			const model = "anthropic/[vip]claude-opus-4-8[1m]"
			var calls atomic.Int32
			fail := failed == "cache_force"
			s := hubHandlerTestServer(t, hubRoundTrip(func(r *http.Request) (*http.Response, error) {
				calls.Add(1)
				var body struct{ Model string }
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Model != model || r.URL.Path != "/v1/messages" {
					t.Errorf("unexpected retry request: %s, model %q", r.URL.Path, body.Model)
				}
				if fail {
					return nil, context.DeadlineExceeded
				}
				reply := `{"content":[{"type":"text","text":"OK"}],"usage":{"input_tokens":8000,"output_tokens":1},"stop_reason":"end_turn"}`
				return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(reply))}, nil
			}))
			w := post(t, s, "/api/detect", Request{BaseURL: "https://gateway.invalid", Key: "fixture", Model: model, Protocol: "chat", Preset: "deep"})
			if w.Code != http.StatusAccepted {
				t.Fatal(w.Code)
			}
			job := <-s.queue
			job.task.cancel()
			id := job.task.ID
			var created struct {
				ControlToken string `json:"control_token"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &created); err != nil {
				t.Fatal(err)
			}
			job.task.Status = "partial"
			for i := range job.task.Probes {
				p := &job.task.Probes[i]
				p.Status = "done"
				if p.ID == failed {
					p.Status, p.Error = "error", "fixture timeout"
				}
			}
			job.task.Verdict.Timing = &Timing{Runs: 1}
			job.task.Verdict.ForceCache = map[string]any{"conclusion": "fixture previous result"}
			job.task.Verdict.ClaudeDeep = map[string]any{"note": "fixture previous result"}
			if failed == "cache_force" {
				job.task.Verdict.ForceCache = map[string]any{"error": "fixture timeout"}
			} else {
				job.task.Verdict.ClaudeDeep = map[string]any{"checks": []any{}}
			}
			s.persist(job.task)
			delete(s.tasks, id)
			retry := func() *Task {
				w := postToken(t, s, "/api/detect/"+id+"/retry", map[string]string{"key": "fixture", "anthropic_auth": "bearer"}, created.ControlToken)
				if w.Code != http.StatusAccepted {
					t.Fatal(w.Code)
				}
				job := <-s.queue
				job.task.Status = "running"
				s.run(job.ctx, job.task, job.request, job.selected)
				record, err := s.store.GetByReportID(id)
				if err != nil {
					t.Fatal(err)
				}
				return s.fromRecord(record)
			}
			if fail {
				report := retry()
				if report.Status != "partial" || calls.Load() != 1 {
					t.Fatalf("failed retry: status %s, calls %d", report.Status, calls.Load())
				}
				for _, p := range report.Probes {
					if p.ID == failed && (p.Status != "error" || p.Error == "") {
						t.Fatal("failed probe lost its retryable error")
					}
				}
				fail = false
				calls.Store(0)
			}
			report := retry()
			if calls.Load() == 0 || report.Status != "done" || report.Verdict.Protocol != "chat" {
				t.Errorf("calls = %d, status = %s, protocol = %s", calls.Load(), report.Status, report.Verdict.Protocol)
			}
			for _, p := range report.Probes {
				if p.Status != "done" || p.Error != "" {
					t.Errorf("unexpected persisted probe %s status %s", p.ID, p.Status)
				}
			}
			force, _ := report.Verdict.ForceCache.(map[string]any)
			deep, _ := report.Verdict.ClaudeDeep.(map[string]any)
			if failed == "cache_force" {
				steps, _ := force["steps"].([]any)
				if len(steps) != 6 || calls.Load() != 6 || force["error"] != nil || deep["note"] != "fixture previous result" {
					t.Error("force-cache retry did not replace only the failed result")
				}
			} else if checks, _ := deep["checks"].([]any); len(checks) == 0 || force["conclusion"] != "fixture previous result" {
				t.Error("deep retry did not replace only the failed result")
			}
		})
	}
}

func TestTransitHubTaggedAsk(t *testing.T) {
	for _, tc := range []struct {
		model, protocol, path, thinking string
		budget                          int
	}{
		{"anthropic/[vip]claude-sonnet-5-6", "anthropic", "/v1/messages", "disabled", 0},
		{"anthropic/[vip]claude-sonnet-5-6", "auto", "/v1/messages", "enabled", 1024},
		{"openai/[vip]gpt-6.3-astra", "auto", "/v1/responses", "", 0},
		{"openai/[vip]gpt-6.3-astra", "chat", "/v1/chat/completions", "", 0},
	} {
		t.Run(tc.protocol+"/"+tc.model, func(t *testing.T) {
			var calls int
			s := hubHandlerTestServer(t, hubRoundTrip(func(r *http.Request) (*http.Response, error) {
				calls++
				var body struct {
					Model    string `json:"model"`
					Thinking struct {
						Type   string `json:"type"`
						Budget int    `json:"budget_tokens"`
					} `json:"thinking"`
				}
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Fatal(err)
				}
				if r.URL.Path != tc.path || body.Model != tc.model || body.Thinking.Type != tc.thinking || body.Thinking.Budget != tc.budget {
					t.Errorf("path=%s model=%q thinking=%q budget=%d", r.URL.Path, body.Model, body.Thinking.Type, body.Thinking.Budget)
				}
				reply := `{"content":[{"type":"text","text":"OK"}],"stop_reason":"end_turn"}`
				if tc.path == "/v1/responses" {
					reply = `{"status":"completed","output":[{"content":[{"type":"output_text","text":"OK"}]}]}`
				} else if tc.path == "/v1/chat/completions" {
					reply = `{"choices":[{"message":{"content":"OK"},"finish_reason":"stop"}]}`
				}
				return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(reply))}, nil
			}))
			input := map[string]any{"base_url": "https://gateway.invalid", "key": "fixture-key", "model": tc.model, "protocol": tc.protocol, "prompt": "fixture question"}
			if tc.thinking != "" {
				input["thinking"] = map[string]any{"type": tc.thinking, "budget_tokens": tc.budget}
			}
			w := post(t, s, "/api/ask", input)
			if w.Code != http.StatusOK || calls != 1 || !strings.Contains(w.Body.String(), "OK") {
				t.Fatalf("ask returned %d, calls=%d", w.Code, calls)
			}
		})
	}
}

func TestTransitHubAnthropicAuthentication(t *testing.T) {
	const key = "synthetic-auth-fixture"
	for _, scheme := range []string{"bearer", ""} {
		t.Run("scheme="+scheme, func(t *testing.T) {
			var calls int
			server := hubHandlerTestServer(t, hubRoundTrip(func(r *http.Request) (*http.Response, error) {
				calls++
				good := r.Header.Get("Authorization") == "Bearer "+key && r.Header.Get("x-api-key") == ""
				if scheme == "" {
					good = r.Header.Get("Authorization") == "" && r.Header.Get("x-api-key") == key
				}
				if !good || r.Header.Get("anthropic-version") == "" {
					t.Errorf("incorrect Anthropic authentication on %s", r.URL.Path)
				}
				body := `{"content":[{"type":"text","text":"OK"}],"usage":{"input_tokens":1,"output_tokens":1},"stop_reason":"end_turn"}`
				if r.URL.Path == "/v1/models" {
					body = `{"data":[{"id":"z-model"},{"id":"a-model"}]}`
				}
				return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}, nil
			}))
			q := map[string]any{"base_url": "https://gateway.invalid", "protocol": "anthropic", "key": key, "model": "claude-opus-5", "preset": "fast"}
			if scheme != "" {
				q["anthropic_auth"] = scheme
			}
			models := post(t, server, "/api/models", q)
			if models.Code != 200 || !strings.Contains(models.Body.String(), `["a-model","z-model"]`) || calls != 1 {
				t.Fatalf("models returned %d, upstream calls %d", models.Code, calls)
			}
			created := post(t, server, "/api/detect", q)
			if created.Code != 202 {
				t.Fatalf("detect returned %d", created.Code)
			}
			var id struct {
				TaskID string `json:"task_id"`
				Token  string `json:"control_token"`
			}
			if err := json.Unmarshal(created.Body.Bytes(), &id); err != nil || id.TaskID == "" {
				t.Fatal("missing detect id")
			}
			checkJob := func(j queuedJob) {
				t.Helper()
				client, err := server.client(j.request)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := client.PostMessagesRaw(j.ctx, map[string]any{"model": j.request.Model, "stream": false}, "", 10); err != nil {
					t.Fatal(err)
				}
			}
			j := <-server.queue
			checkJob(j)
			j.task.cancel()
			server.releaseActiveJob(j.clientIP)
			j.task.Status = "partial"
			j.task.Probes[0].Status = "error"
			retry := map[string]string{"key": key}
			if scheme != "" {
				retry["anthropic_auth"] = scheme
			}
			retried := postToken(t, server, "/api/detect/"+id.TaskID+"/retry", retry, id.Token)
			if retried.Code != 202 {
				t.Fatalf("retry returned %d", retried.Code)
			}
			checkJob(<-server.queue)
			if calls != 3 {
				t.Fatalf("expected one upstream request each for list/detect/retry, got %d", calls)
			}
		})
	}
}

func TestTransitHubReportConcurrency(t *testing.T) {
	cases := []struct {
		name  string
		input *int
		want  int
	}{
		{"omitted", nil, 32},
	}
	for _, v := range []int{0, 64, 65, -1} {
		want := v
		if v == 0 {
			want = 32
		}
		if v < 0 || v > 64 {
			want = -1
		}
		cases = append(cases, struct {
			name  string
			input *int
			want  int
		}{strconv.Itoa(v), &v, want})
	}
	for _, tc := range cases {
		for _, retry := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/retry=%v", tc.name, retry), func(t *testing.T) {
				s := hubHandlerTestServer(t, nil)
				q := map[string]any{"base_url": "https://gateway.invalid", "model": "fixture-model", "key": "fixture-key", "preset": "fast"}
				if tc.input != nil {
					q["concurrency"] = *tc.input
				}
				var w *httptest.ResponseRecorder
				if retry {
					const id = "test-retry"
					s.tasks[id] = &Task{ID: id, Model: "fixture-model", BaseURL: "https://gateway.invalid", Status: "partial", ExpiresAt: time.Now().Add(time.Minute).Unix(), controlHash: controlHash("fixture-token"), Probes: []Probe{{ID: "tools", Status: "error"}}}
					w = postToken(t, s, "/api/detect/"+id+"/retry", q, "fixture-token")
				} else {
					w = post(t, s, "/api/detect", q)
				}
				if tc.want == -1 {
					if w.Code != 400 || len(s.queue) != 0 {
						t.Fatalf("invalid concurrency returned %d, queue size %d", w.Code, len(s.queue))
					}
					return
				}
				if w.Code != 202 || len(s.queue) != 1 {
					t.Fatalf("valid concurrency returned %d, queue size %d", w.Code, len(s.queue))
				}
				if got := (<-s.queue).request.Concurrency; got != tc.want {
					t.Fatalf("queued concurrency = %d, want %d", got, tc.want)
				}
			})
		}
	}
}

func TestTransitHubBankCheckOnlyAfterSevenDays(t *testing.T) {
	s := hubHandlerTestServer(t, nil)
	const sha = "abcdef1234567890abcdef1234567890abcdef12"
	s.bank = &fingerprint.Bank{Source: map[string]string{"commit": sha}}
	calls := 0
	status := 500
	client := &http.Client{Transport: hubRoundTrip(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.URL.String() != latestBankCommitURL {
			t.Errorf("unexpected download after unchanged commit")
		}
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(`{"sha":"` + sha + `"}`))}, nil
	})}
	ctx := t.Context()
	now := time.Now()
	if _, err := s.checkBankIfDue(ctx, client, now); err == nil {
		t.Fatal("failed check accepted")
	}
	if raw, _ := s.store.LoadRuntimeState(ctx, bankCheckState); len(raw) != 0 {
		t.Fatal("failed check recorded")
	}
	status = 200
	if _, err := s.checkBankIfDue(ctx, client, now); err != nil {
		t.Fatal(err)
	}
	// A new server instance adopts the successful check from SQLite, not memory.
	fresh := &Server{store: s.store, bank: s.bank}
	if delay, err := fresh.checkBankIfDue(ctx, client, now.Add(6*24*time.Hour)); err != nil || delay <= 0 || calls != 2 {
		t.Fatalf("check repeated inside seven days: calls=%d delay=%v err=%v", calls, delay, err)
	}
	if _, err := fresh.checkBankIfDue(ctx, client, now.Add(7*24*time.Hour+time.Minute)); err != nil || calls != 3 {
		t.Fatalf("due check not run: calls=%d err=%v", calls, err)
	}
}

func TestTransitHubAllowPlainPreservesSealedRequests(t *testing.T) {
	s := hubHandlerTestServer(t, hubRoundTrip(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"data":[{"id":"demo-model"}]}`))}, nil
	}))
	plain := func() *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/api/models", strings.NewReader(`{"base_url":"https://gateway.invalid","key":"fixture-key"}`))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		return w
	}
	if w := plain(); w.Code != 400 || !strings.Contains(w.Body.String(), "加密") {
		t.Fatalf("unconfigured plain request: %d", w.Code)
	}
	s.opts.AllowPlain = true
	if w := plain(); w.Code != 200 {
		t.Fatalf("configured plain request: %d", w.Code)
	}
	if w := post(t, s, "/api/models", Request{BaseURL: "https://gateway.invalid", Key: "fixture-key"}); w.Code != 200 {
		t.Fatalf("configured sealed request: %d", w.Code)
	}
}

func TestTransitHubTaggedReferenceTrapVerdict(t *testing.T) {
	bank, err := fingerprint.LoadBank()
	if err != nil {
		t.Fatal(err)
	}
	first := buildBankTrapRun(t, bank, "numeric-trap-1", "glm-5.3-flash", "GZHZ", 21, 340, 9101, true)
	second := buildBankTrapRun(t, bank, "numeric-trap-2", "glm-5.3-flashx", "EZ46", 16, 306, 9102, true)
	for _, tc := range []struct {
		model   string
		exposed bool
	}{
		{"deepseek-flash", false},
		{"deepseek/[vip]deepseek-flash", false},
		{"[relay]deepseek/[vip][fast]deepseek-v4.1-flash-1214[1m]", false},
		{"deepseek/[vip]deepseek-v4.1-flash", true},
	} {
		t.Run(tc.model, func(t *testing.T) {
			j := newTrapJudge(tc.model, bank, fingerprint.Attribution{LowConfidence: true}, 40000)
			got := j.exposure([]*dynamicTrapRun{&first, &second})
			if (got != nil) != tc.exposed {
				t.Errorf("exposed = %t, want %t", got != nil, tc.exposed)
			}
		})
	}
}

func TestTransitHubLegacyModelReadBoundaries(t *testing.T) {
	s := hubHandlerTestServer(t, nil)
	s.certSecret = "fixture-only"
	ctx := t.Context()
	const synthetic = "Authorization: fixture-legacy-model"
	const valid = "vendor/[vip]kimi-k3-thinking"
	art := samplePelicanHTML("1234", "#e0f2fe", "#dc2626")
	for i, model := range []string{synthetic, valid, synthetic} {
		id := strings.Repeat(strconv.Itoa(i+1), 32)
		via := "web"
		if i == 2 {
			via = "api"
		}
		verdict := json.RawMessage(fmt.Sprintf(`{"fingerprint":{"reference":{"source":"internal-fixture-source"}},"gpt_official":{"model":%q},"pelican":{"best_match":{"model":%q,"similarity":0.99}},"total":{"score":92,"max":100},"scoring_version":"fixture"}`, model, synthetic))
		histID, err := s.store.CreateJob(ctx, history.Record{ReportID: id, Source: via, Model: model, BaseURL: "https://fixture.invalid", CreatedAt: time.Now().UTC().Format(time.RFC3339), Verdict: verdict, Questions: json.RawMessage(`[]`)}, json.RawMessage(`[]`), "", "")
		if err != nil {
			t.Fatal(err)
		}
		score := 92
		if err = s.store.UpdateJob(ctx, history.Record{ReportID: id, Status: "done", Verdict: verdict, TotalScore: &score}, json.RawMessage(`[]`)); err != nil {
			t.Fatal(err)
		}
		if via == "web" {
			seedPelicanArtwork(t, s, id, model, via, art, score)
		}
		prefix := "/api/reports/" + id
		paths := []string{prefix, prefix + "/badge.svg", prefix + "/verify"}
		if via == "api" {
			paths = append(paths, "/api/v1/audits/"+id)
		} else {
			paths = append(paths, "/api/history/"+strconv.FormatInt(histID, 10), "/api/detect/"+id)
		}
		for _, path := range paths {
			w := getJSON(t, s.Handler(), path)
			if w.Code != 200 || strings.Contains(w.Body.String(), synthetic) || strings.Contains(w.Body.String(), "internal-fixture-source") || !strings.Contains(w.Body.String(), sanitizePublicModel(model)) {
				t.Errorf("legacy model projection %s: status %d or invalid model", path, w.Code)
			}
			if path == prefix {
				var report struct {
					Cert *CertMeta `json:"cert"`
				}
				if json.Unmarshal(w.Body.Bytes(), &report) != nil || report.Cert == nil {
					t.Fatal("missing certificate")
				}
				check := getJSON(t, s.Handler(), prefix+"/verify?sig="+report.Cert.Sig)
				if !strings.Contains(check.Body.String(), `"verified":true`) {
					t.Error("certificate from the displayed model did not verify")
				}
			}
		}
	}
	for _, id := range []string{strings.Repeat("1", 32), strings.Repeat("2", 32)} {
		w := getJSON(t, s.Handler(), "/api/reports/"+id+"/pelican")
		var gallery pelicanGalleryResponse
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &gallery) != nil || strings.Contains(w.Body.String(), synthetic) || !strings.Contains(w.Body.String(), valid) || gallery.BestMatch == nil {
			t.Errorf("gallery failed to protect the model or lost the match: %d", w.Code)
		}
	}
	row, err := s.store.GetPelicanArtwork(ctx, strings.Repeat("1", 32))
	if err != nil || row == nil || row.Model != synthetic {
		t.Fatal("read unexpectedly modified stored model")
	}
	best, _, _ := rankPelicanCandidates(pelican.ExtractFeatures(row.HTML), row.ModelCanon, row.ElementCount, []history.PelicanArtwork{*row}, nil)
	if best == nil || best.Model != sanitizePublicModel(synthetic) {
		t.Error("new report inherited original model from old artwork")
	}
}

func TestTransitHubLegacyScoreBeforeModelMask(t *testing.T) {
	s := hubHandlerTestServer(t, nil)
	s.certSecret = "fixture-only"
	const synthetic = "Bearer fixture/gpt-5.4"
	id := strings.Repeat("c", 32)
	raw := json.RawMessage(`{"sections":["tools","gpt_official"],"tools":{"pass":false},"gpt_official":{"status":"unofficial","model":"Bearer fixture/gpt-5.4","checks":[{"name":"responses_wire","pass":true,"status":200},{"name":"param_strictness","pass":true,"status":400}]},"total":{"score":0,"max":100,"mode":"channel"}}`)
	seedLegacyReport(t, s.store, id, time.Now().UTC().Format(time.RFC3339), synthetic, raw, 0)
	path := "/api/reports/" + id
	w := getJSON(t, s.Handler(), path)
	var report struct {
		Cert    *CertMeta `json:"cert"`
		Verdict struct {
			Total struct {
				Score *int `json:"score"`
			} `json:"total"`
		} `json:"verdict_json"`
	}
	if json.Unmarshal(w.Body.Bytes(), &report) != nil || report.Cert == nil || report.Verdict.Total.Score == nil {
		t.Fatal("missing legacy report score or certificate")
	}
	if *report.Verdict.Total.Score != 50 {
		t.Errorf("displayed score = %d, want 50", *report.Verdict.Total.Score)
	}
	if strings.Contains(w.Body.String(), synthetic) {
		t.Error("original model reached the legacy report")
	}
	verified := getJSON(t, s.Handler(), path+"/verify?sig="+report.Cert.Sig)
	if !strings.Contains(verified.Body.String(), `"verified":true`) || !strings.Contains(verified.Body.String(), `"score":50`) {
		t.Fatal("legacy score and verification disagree")
	}
}
