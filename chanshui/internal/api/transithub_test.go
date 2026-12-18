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
	"testing"
	"time"

	"github.com/kiss-kedaya/chanshui/internal/fingerprint"
	"github.com/kiss-kedaya/chanshui/internal/history"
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
		httpClient:    &http.Client{Transport: rt},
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
