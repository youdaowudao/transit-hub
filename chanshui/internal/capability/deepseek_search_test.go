package capability

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"time"

	"github.com/kiss-kedaya/chanshui/internal/gateway"
)

func TestDeepSeekSearchValidatesResponse(t *testing.T) {
	var gotPath, gotAuth, gotQuery string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		var body struct {
			Query       string `json:"query"`
			Count       int    `json:"count"`
			NeedContent bool   `json:"need_content"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		gotQuery = body.Query
		if body.Count != 3 || body.NeedContent {
			t.Errorf("request body %+v", body)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"results": []any{
			map[string]any{"rerank_score": 2.1, "title": "DeepSeek V4", "url": "https://example.com/a", "snippet": "summary", "summary": "long summary"},
			map[string]any{"rerank_score": 1.8, "title": "Missing URL", "url": "not-a-url", "snippet": "summary"},
		}})
	}))
	defer srv.Close()
	res, err := DeepSeekSearch(context.Background(), gateway.Client{
		BaseURL: srv.URL,
		Key:     "fixture-key",
		HTTP:    srv.Client(),
	}, 10)
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != "pass" || res.Pass == nil || !*res.Pass {
		t.Fatalf("result %+v", res)
	}
	if gotPath != "/v1/tools/search" || gotAuth != "Bearer fixture-key" || gotQuery == "" {
		t.Fatalf("path=%q auth=%q query=%q", gotPath, gotAuth, gotQuery)
	}
	evidence, _ := res.Evidence.(map[string]any)
	sources, _ := evidence["sources"].([]string)
	if len(sources) != 1 || sources[0] != "https://example.com/a" {
		t.Fatalf("evidence %+v", res.Evidence)
	}
}

func TestDeepSeekSearchUnsupportedAndEmpty(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
		want   string
	}{
		{"unsupported", http.StatusNotFound, `{}`, "unsupported"},
		{"method not allowed", http.StatusMethodNotAllowed, `{}`, "unsupported"},
		{"request timeout", http.StatusRequestTimeout, `{}`, "fail"},
		{"forbidden", http.StatusForbidden, `{}`, "fail"},
		{"rate limited", http.StatusTooManyRequests, `{}`, "unknown"},
		{"upstream error", http.StatusServiceUnavailable, `{}`, "unknown"},
		{"empty", http.StatusOK, `{"results":[]}`, "fail"},
		{"malformed", http.StatusOK, `not-json`, "fail"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var hits atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			res, err := DeepSeekSearch(context.Background(), gateway.Client{
				BaseURL: srv.URL + "/v1",
				Key:     "fixture",
				HTTP:    srv.Client(),
			}, 10)
			if err != nil {
				t.Fatal(err)
			}
			if res.Status != tc.want {
				t.Fatalf("status %q want %q (%+v)", res.Status, tc.want, res)
			}
			if hits.Load() != 1 || res.Attempts != 1 {
				t.Fatalf("legacy Search retried: calls=%d result=%+v", hits.Load(), res)
			}
			if tc.want == "unsupported" && res.Pass != nil {
				t.Fatalf("unsupported pass %+v", res.Pass)
			}
		})
	}
}

func TestDeepSeekSearchEndpoint(t *testing.T) {
	for _, tc := range []struct{ base, want string }{
		{"https://api.deepseek.com", "https://api.deepseek.com/v1/tools/search"},
		{"https://api.deepseek.com/v1", "https://api.deepseek.com/v1/tools/search"},
		{"https://api.deepseek.com/v1/chat/completions", "https://api.deepseek.com/v1/tools/search"},
		{"https://gateway.example/openai/v1", "https://gateway.example/openai/v1/tools/search"},
	} {
		got, err := deepSeekSearchEndpoint(tc.base)
		if err != nil || got != tc.want {
			t.Fatalf("%s -> %s, %v", tc.base, got, err)
		}
	}
	if _, err := deepSeekSearchEndpoint("file:///tmp"); err == nil {
		t.Fatal("file URL accepted")
	}
}

func TestDeepSeekSearchLogicalRetry(t *testing.T) {
	const key = "fixture-search-credential"
	type response struct {
		status int
		body   string
		err    error
	}
	pass := response{status: 200, body: `{"results":[{"title":"Search result","url":"https://example.com/result","snippet":"summary"}]}`}
	missing := response{status: 404, body: `{"error":{"message":"first route missing"}}`}
	limited := response{status: 429, body: `{"error":{"message":"search busy"}}`}
	overloadedReply := response{status: 200, body: `{"error":{"type":"overloaded_error","message":"Service temporarily overloaded"}}`}
	brokenRead := response{status: 200, err: io.ErrUnexpectedEOF}
	brokenJSON := response{status: 200, body: `{"results":`}
	reset := response{err: errors.New("search connection reset")}
	for _, test := range []struct {
		name         string
		responses    []response
		retries      int
		wantStatus   string
		wantReason   string
		wantAttempts int
		wantUsage    int
	}{
		{"success", []response{pass}, 1, "pass", "1 条有效结果", 1, 1},
		{"missing then pass", []response{missing, pass}, 1, "pass", "1 条有效结果", 2, 2},
		{"model unavailable", []response{{status: 404, body: `{"error":{"code":"model_not_found","message":"Selected model is not available"}}`}}, 1, "unknown", "Selected model is not available", 1, 1},
		{"model unavailable code only", []response{{status: 404, body: `{"error":{"code":"model_not_found"}}`}}, 1, "unknown", "model_not_found", 1, 1},
		{"model rejection in detail only", []response{{status: 404, body: `{"detail":"model not found"}`}}, 1, "unknown", "model not found", 1, 1},
		{"HTTP 200 with only model code", []response{{status: 200, body: `{"code":"model_not_found"}`}}, 1, "unknown", "model_not_found", 1, 1},
		{"HTTP 200 model code with empty results", []response{{status: 200, body: `{"code":"model_not_found","results":[],"data":null}`}}, 1, "unknown", "model_not_found", 1, 1},
		{"HTTP 200 model code with only metadata", []response{{status: 200, body: `{"code":"model_not_found","results":[{"site_name":"fixture","rerank_score":2}],"data":{"request_id":"r1"}}`}}, 1, "unknown", "model_not_found", 1, 1},
		{"HTTP 200 model code with a diagnostic wrapper", []response{{status: 200, body: `{"code":"model_not_found","data":{"message":"model not found"}}`}}, 1, "unknown", "model_not_found", 1, 1},
		{"HTTP 200 model code with unrelated chat body", []response{{status: 200, body: `{"code":"model_not_found","choices":[{"message":{"content":"wrong protocol"}}]}`}}, 1, "unknown", "model_not_found", 1, 1},
		{"HTTP 200 model code with result missing summary", []response{{status: 200, body: `{"code":"model_not_found","results":[{"title":"Search result","url":"https://example.com/result"}]}`}}, 1, "unknown", "model_not_found", 1, 1},
		{"HTTP 200 model code with invalid result URL", []response{{status: 200, body: `{"code":"model_not_found","results":[{"title":"Search result","url":"ftp://example.com/result","snippet":"summary"}]}`}}, 1, "unknown", "model_not_found", 1, 1},
		{"HTTP 200 model code with wrong type of rerank score", []response{{status: 200, body: `{"code":"model_not_found","results":[{"title":"Search result","url":"https://example.com/result","snippet":"summary","rerank_score":"bad"}]}`}}, 1, "unknown", "model_not_found", 1, 1},
		{"HTTP 200 model code with wrong site name type", []response{{status: 200, body: `{"code":"model_not_found","results":[{"title":"Search result","url":"https://example.com/result","snippet":"summary","site_name":[]}]}`}}, 1, "unknown", "model_not_found", 1, 1},
		{"HTTP 200 actual results with a code string", []response{{status: 200, body: `{"code":"model_not_found","results":[{"title":"Search result","url":"https://example.com/result","snippet":"summary"}]}`}}, 1, "pass", "1 条有效结果", 1, 1},
		{"wrapped authentication", []response{{status: 200, body: `{"type":"error","error":{"message":"Authentication failed"}}`}}, 1, "unknown", "Authentication failed", 1, 1},
		{"HTTP 503 wraps confirmed credentials rejection", []response{{status: 503, body: `{"error":{"code":"invalid_api_key","message":"Authentication failed"}}`}}, 1, "unknown", "Authentication failed", 1, 1},
		{"HTTP 429 wraps confirmed model rejection", []response{{status: 429, body: `{"error":{"code":"model_not_found","message":"Selected model is not available"}}`}}, 1, "unknown", "Selected model is not available", 1, 1},
		{"wrapped transient then succeeds", []response{overloadedReply, pass}, 1, "pass", "1 条有效结果", 2, 2},
		{"wrapped transient exhausted", []response{overloadedReply, overloadedReply}, 1, "unknown", "Service temporarily overloaded", 2, 2},
		{"successful metadata mentions authentication", []response{{status: 200, body: `{"message":"Authentication failed is documented in the help center","results":[{"title":"Search result","url":"https://example.com/result","snippet":"summary"}]}`}}, 1, "pass", "1 条有效结果", 1, 1},
		{"missing exhausted", []response{missing, {status: 404, body: `{"message":"last route missing at https://fixture.invalid.dev/ ` + key + `"}`}}, 3, "unknown", "last route missing", 2, 2},
		{"zero retries", []response{missing}, 0, "unknown", "first route missing", 1, 1},
		{"timeout status", []response{{status: 408}, pass}, 1, "pass", "1 条有效结果", 2, 2},
		{"conflict status", []response{{status: 409}, pass}, 1, "pass", "1 条有效结果", 2, 2},
		{"too early status", []response{{status: 425}, pass}, 1, "pass", "1 条有效结果", 2, 2},
		{"limited then pass", []response{limited, pass}, 1, "pass", "1 条有效结果", 2, 2},
		{"upstream error then pass", []response{{status: 503}, pass}, 1, "pass", "1 条有效结果", 2, 2},
		{"temporary exhausted", []response{limited, {status: 503, body: `{"error":{"message":"last service failure"}}`}}, 1, "unknown", "last service failure", 2, 2},
		{"network then pass", []response{reset, pass}, 1, "pass", "1 条有效结果", 2, 1},
		{"last network error", []response{limited, reset}, 1, "unknown", "search connection reset", 2, 1},
		{"read interruption", []response{brokenRead, pass}, 1, "pass", "1 条有效结果", 2, 2},
		{"last read interruption", []response{limited, brokenRead}, 1, "unknown", "unexpected EOF", 2, 2},
		{"invalid JSON", []response{brokenJSON, pass}, 1, "pass", "1 条有效结果", 2, 2},
		{"last invalid JSON", []response{limited, brokenJSON}, 1, "unknown", "unexpected end of JSON input", 2, 2},
		{"valid empty result", []response{{status: 200, body: `{"results":[]}`}}, 1, "fail", "没有有效", 1, 1},
		{"valid JSON wrong schema", []response{{status: 200, body: `{"results":{}}`}}, 1, "fail", "搜索结果字段格式有误", 1, 1},
		{"valid JSON wrong rerank type without a rejection", []response{{status: 200, body: `{"results":[{"title":"Search result","url":"https://example.com/result","snippet":"summary","rerank_score":"bad"}]}`}}, 1, "fail", "搜索结果字段格式有误", 1, 1},
		{"unauthorized", []response{{status: 401, body: `{"message":"key rejected"}`}}, 1, "fail", "key rejected", 1, 1},
		{"forbidden", []response{{status: 403, body: `{"message":"gateway policy rejected search"}`}}, 1, "fail", "gateway policy rejected search", 1, 1},
		{"method not allowed", []response{{status: 405}}, 1, "unsupported", "不接受原生 Search 接口的 POST 请求", 1, 1},
		{"permanent transport error", []response{{err: gateway.NoAutomaticRetry(errors.New("target refused"))}}, 1, "unknown", "target refused", 1, 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			var calls int
			var lastContext context.Context
			var lastBody *searchTestBody
			usage := &gateway.UsageTracker{}
			client := &http.Client{Transport: searchTestTransport(func(req *http.Request) (*http.Response, error) {
				if lastContext != nil && lastContext.Err() != context.Canceled {
					t.Fatal("first timeout context was not released before retry")
				}
				if lastBody != nil && !lastBody.closed {
					t.Fatal("first response body was not closed before retry")
				}
				lastContext = req.Context()
				if deadline, ok := lastContext.Deadline(); !ok || time.Until(deadline) > 30*time.Second || time.Until(deadline) < 25*time.Second {
					t.Fatalf("unexpected request deadline %v", deadline)
				}
				var requestBody map[string]any
				if err := json.NewDecoder(req.Body).Decode(&requestBody); err != nil {
					t.Fatal(err)
				}
				_ = req.Body.Close()
				if req.URL.Path != "/v1/tools/search" || req.Method != http.MethodPost || req.Header.Get("Authorization") != "Bearer "+key || len(requestBody) != 3 || requestBody["query"] != "fixed query" || requestBody["count"] != float64(3) || requestBody["need_content"] != false {
					t.Fatalf("unexpected Search request %s %s, body %+v", req.Method, req.URL.Path, requestBody)
				}
				if calls >= len(test.responses) {
					t.Fatal("unexpected additional Search request")
				}
				step := test.responses[calls]
				calls++
				gateway.RecordLogicalAttempt(req.Context())
				if step.status == 0 {
					return nil, step.err
				}
				var reader io.Reader = strings.NewReader(step.body)
				if step.err != nil {
					reader = iotest.ErrReader(step.err)
				}
				lastBody = &searchTestBody{Reader: reader}
				return &http.Response{StatusCode: step.status, Body: lastBody}, nil
			})}
			ctx := gateway.WithLogicalRequest(gateway.WithLogicalRetryPolicy(context.Background(), test.retries))
			result, err := DeepSeekSearchWithQuery(ctx, gateway.Client{BaseURL: "https://fixture.invalid", Key: key, HTTP: client, Usage: usage}, 90, "fixed query")
			if err != nil || result.Status != test.wantStatus || result.Attempts != test.wantAttempts || gateway.LogicalRequestAttempts(ctx) != test.wantAttempts || calls != test.wantAttempts {
				t.Fatalf("result=%+v err=%v actual calls=%d scope attempts=%d", result, err, calls, gateway.LogicalRequestAttempts(ctx))
			}
			if !strings.Contains(result.Reason, test.wantReason) || strings.Contains(result.Reason, key) || strings.Contains(result.Reason, "fixture.invalid.dev") || (calls > 1 && strings.Contains(result.Reason, "first route missing")) {
				t.Fatalf("unexpected reason %q", result.Reason)
			}
			if (test.wantStatus == "unknown" || test.wantStatus == "unsupported") && result.Pass != nil || test.wantStatus == "pass" && (result.Pass == nil || !*result.Pass) || test.wantStatus == "fail" && (result.Pass == nil || *result.Pass) {
				t.Fatalf("unexpected pass state for %s: %+v", test.wantStatus, result)
			}
			if got := usage.Snapshot().Requests; got != test.wantUsage {
				t.Fatalf("usage request count=%d want %d", got, test.wantUsage)
			}
			if lastBody != nil && !lastBody.closed {
				t.Fatal("last response body was not closed")
			}
		})
	}
}

func TestDeepSeekSearchLogicalRetryAdmissionAndCancellation(t *testing.T) {
	for _, test := range []struct {
		name       string
		failBefore int
		cancelAt   int
		wantCalls  int
		wantTries  int
		wantReason string
	}{
		{name: "first admission timeout", failBefore: 1, wantCalls: 1, wantReason: "等待 Search 请求机会超时，未发起请求"},
		{name: "second admission timeout", failBefore: 2, wantCalls: 2, wantTries: 1, wantReason: "first service failure"},
		{name: "already canceled", cancelAt: -1, wantReason: "未继续发送"},
		{name: "parent canceled after first response", cancelAt: 1, wantCalls: 1, wantTries: 1, wantReason: "first service failure"},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(gateway.WithLogicalRetryPolicy(context.Background(), 1))
			defer cancel()
			if test.cancelAt == -1 {
				cancel()
			}
			calls := 0
			client := &http.Client{Transport: searchTestTransport(func(req *http.Request) (*http.Response, error) {
				_ = req.Body.Close()
				calls++
				if calls == test.failBefore {
					return nil, context.DeadlineExceeded
				}
				gateway.RecordLogicalAttempt(req.Context())
				if calls == test.cancelAt {
					cancel()
				}
				return &http.Response{StatusCode: 503, Body: io.NopCloser(strings.NewReader(`{"message":"first service failure"}`))}, nil
			})}
			result, err := DeepSeekSearch(ctx, gateway.Client{BaseURL: "https://fixture.invalid", HTTP: client}, 1)
			if err != nil || result.Status != "unknown" || result.Pass != nil || result.Attempts != test.wantTries || calls != test.wantCalls || !strings.Contains(result.Reason, test.wantReason) {
				t.Fatalf("result=%+v err=%v calls=%d", result, err, calls)
			}
		})
	}
}

type searchTestTransport func(*http.Request) (*http.Response, error)

func (f searchTestTransport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

type searchTestBody struct {
	io.Reader
	closed bool
}

func (b *searchTestBody) Close() error {
	b.closed = true
	return nil
}
