package gptcheck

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

	"github.com/kiss-kedaya/chanshui/internal/gateway"
)

const wireOK = `data: {"type":"response.created","response":{"id":"resp_test","object":"response","service_tier":"priority"}}

data: {"type":"response.output_item.done","item":{"type":"reasoning","encrypted_content":"private-content"}}

data: {"type":"response.completed","response":{"id":"resp_test","object":"response","status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"OK"}]}],"usage":{"input_tokens":120,"input_tokens_details":{"cached_tokens":80,"cached_creation_tokens":9},"output_tokens":3}}}

`

type probeTransport func(*http.Request) (*http.Response, error)

func (f probeTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	gateway.RecordLogicalAttempt(r.Context())
	return f(r)
}

func fixtureClient(t *testing.T, fn func(map[string]any) (int, string)) gateway.Client {
	t.Helper()
	const key = "synthetic-probe-fixture"
	return gateway.Client{BaseURL: "https://fixture.invalid/v1", Mode: "openai", Key: key, Usage: &gateway.UsageTracker{}, UA: "fixture-hub",
		HTTP: &http.Client{Transport: probeTransport(func(r *http.Request) (*http.Response, error) {
			if r.URL.Path != "/v1/responses" || r.Header.Get("Authorization") != "Bearer "+key || r.Header.Get("User-Agent") != "fixture-hub" || r.Header.Get("originator") != "" || r.Header.Get("session_id") != "" {
				t.Error("changed endpoint or request identity")
			}
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				return nil, err
			}
			if body["stream"] != true {
				t.Error("nonstream request")
			}
			code, data := fn(body)
			ct := "application/json"
			if strings.HasPrefix(data, "data:") || strings.HasPrefix(data, "event:") || code == 422 {
				ct = "text/event-stream"
			}
			return &http.Response{StatusCode: code, Header: http.Header{"Content-Type": []string{ct}}, Body: io.NopCloser(strings.NewReader(data)), Request: r}, nil
		})}}
}

func TestV15GPTProtocolChecksShareTransportAndUsage(t *testing.T) {
	var calls, strict, effort, encrypted atomic.Int32
	c := fixtureClient(t, func(q map[string]any) (int, string) {
		calls.Add(1)
		if q["temperature"] == float64(99) && q["top_p"] == float64(5) {
			strict.Add(1)
			return 400, `{"error":{"message":"invalid temperature from https://private.example.com/ synthetic-probe-fixture"}}`
		}
		if q["include"] != nil {
			encrypted.Add(1)
			if q["store"] != false || q["max_output_tokens"] != float64(64) {
				t.Error("missing encrypted probe fields")
			}
			return 200, wireOK
		}
		if v, ok := q["reasoning"].(map[string]any); ok && v["effort"] == "ultra_invalid_tier" {
			effort.Add(1)
			return 422, `{"error":{"message":"invalid reasoning.effort"}}`
		}
		return 200, wireOK
	})
	v := Run(gateway.WithHubV14RetryPolicy(t.Context(), 1), c, "openai/gpt-6.3-astra", 8)
	if calls.Load() != 4 || strict.Load() != 1 || effort.Load() != 1 || encrypted.Load() != 1 || v.HardPassed != 3 || v.HardTotal != 3 || len(v.Checks) != 5 || v.ServiceTier != "priority" || v.Status != "official" || v.SoftlandDetected {
		t.Fatalf("unexpected verdict %+v, calls=%d", v, calls.Load())
	}
	for _, check := range v.Checks {
		if !check.Pass || check.Skipped || check.NotApplicable {
			t.Errorf("failed check: %+v", check)
		}
	}
	raw, _ := json.Marshal(v)
	if strings.Contains(string(raw), c.Key) || strings.Contains(string(raw), "private.example") || strings.Contains(string(raw), "private-content") || !strings.Contains(string(raw), "invalid temperature") {
		t.Fatal("missing reason or retained sensitive fields")
	}
	if got := c.Usage.Snapshot(); got.Requests != 4 || got.KnownRequests != 2 || got.InputTokens != 62 || got.CacheReadTokens != 160 || got.CacheWriteTokens != 18 || got.OutputTokens != 6 || got.TotalTokens != 246 {
		t.Fatalf("wrong usage: %+v", got)
	}
}

func TestV15GPTProtocolApplicabilityAndTerminalRejections(t *testing.T) {
	for _, tc := range []struct {
		model, mode        string
		code, calls, total int
		skipped            bool
	}{
		{"gpt-6.3-astra", "chat", 200, 0, 0, true}, {"gpt-6", "anthropic", 200, 0, 0, true}, {"claude-opus-5", "openai", 200, 0, 0, true},
		{"openai/codex", "auto", 404, 1, 0, true}, {"o3-mini", "openai", 405, 1, 1, false}, {"gpt-5", "openai", 404, 1, 1, false},
		{"gpt-6", "openai", 403, 1, 3, true}, {"gpt-6", "openai", 401, 1, 3, true},
	} {
		t.Run(fmt.Sprintf("%s-%s-%d", tc.model, tc.mode, tc.code), func(t *testing.T) {
			var calls atomic.Int32
			c := fixtureClient(t, func(q map[string]any) (int, string) {
				calls.Add(1)
				return tc.code, `{"error":{"message":"route disabled synthetic-probe-fixture"}}`
			})
			c.Mode = tc.mode
			v := Run(gateway.WithHubV14RetryPolicy(t.Context(), 1), c, tc.model, 1)
			if calls.Load() != int32(tc.calls) || v.HardTotal != tc.total || v.HardPassed != 0 || v.Checks[0].Skipped != tc.skipped || v.Checks[0].NotApplicable != (tc.total == 0) {
				t.Fatal(calls.Load(), v)
			}
			if tc.total <= 1 {
				for _, chk := range v.Checks[1:] {
					if !chk.Skipped || !chk.NotApplicable {
						t.Fatal(chk)
					}
				}
			}
			if tc.calls > 0 && (!strings.Contains(v.Checks[0].Detail, "route disabled") || strings.Contains(v.Checks[0].Detail, c.Key) || strings.Contains(v.Checks[0].Detail, "余额") || strings.Contains(v.Checks[0].Detail, "权限")) {
				t.Fatal("wrong reason", v.Checks[0].Detail)
			}
		})
	}
}

func TestV15GPTProtocolDistinguishesPartialUnavailableAndAccepted(t *testing.T) {
	for _, tc := range []struct {
		name           string
		code           int
		data, status   string
		skip, softland bool
	}{
		{"429", 429, `{"error":{"message":"try later"}}`, "unknown", true, false},
		{"rate limit", 400, `{"error":{"message":"rate limit reached"}}`, "unknown", true, false},
		{"wrapped rejection", 422, `{"error":{"code":"invalid_api_key"}}`, "unknown", true, false},
		{"accepted", 200, wireOK, "unofficial", false, true},
		{"SSE error", 200, "data: " + `{"type":"response.failed","response":{"error":{"code":"rate_limit_exceeded","message":"Rate limit reached"}}}` + "\n\n", "unknown", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := fixtureClient(t, func(q map[string]any) (int, string) {
				if q["temperature"] != nil {
					return tc.code, tc.data
				}
				return 200, wireOK
			})
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			v := Run(gateway.WithHubV14RetryPolicy(ctx, 0), c, "gpt-4o", 1)
			if v.Status != tc.status || v.Checks[1].Skipped != tc.skip || v.SoftlandDetected != tc.softland || v.HardPassed != 1 || v.HardTotal != 2 || !v.Checks[2].NotApplicable || !v.Checks[4].NotApplicable || c.Usage.Snapshot().Requests != 2 {
				t.Fatal(v)
			}
		})
	}
}

func TestV15GPTWireRetryMalformedAndClientGate(t *testing.T) {
	for _, tc := range []struct {
		name, wire          string
		code, calls, passed int
		status              string
	}{
		{"transient", `{"error":{"message":"overloaded"}}`, 503, 3, 2, "official"},
		{"bad wire", `{"id":"bad","object":"wrong"}`, 200, 2, 1, "suspicious"},
		{"incomplete", strings.ReplaceAll(wireOK, "completed", "incomplete"), 200, 2, 2, "official"},
		{"joined", strings.ReplaceAll(wireOK, "\n\n", "\n"), 200, 2, 2, "official"},
		{"event line", strings.NewReplacer(
			`data: {"type":"response.created",`, "event: response.created\ndata: {",
			`data: {"type":"response.completed",`, "event: response.completed\ndata: {",
		).Replace(wireOK), 200, 2, 2, "official"},
		{"gate", strings.Replace(wireOK, `"text":"OK"`, `"text":"only allows Codex official clients"`, 1), 200, 1, 0, "unknown"},
		{"stream gate", strings.NewReplacer(
			`"text":"OK"`, `"text":""`,
			`data: {"type":"response.completed"`, `data: {"type":"response.output_text.delta","delta":"only allows Codex official clients"}`+"\n\n"+`data: {"type":"response.completed"`,
		).Replace(wireOK), 200, 1, 0, "unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			c := fixtureClient(t, func(q map[string]any) (int, string) {
				if calls.Add(1) == 1 {
					return tc.code, tc.wire
				}
				if q["temperature"] != nil {
					return 400, `{"error":{"message":"bad temperature"}}`
				}
				return 200, wireOK
			})
			v := Run(gateway.WithHubV14RetryPolicy(t.Context(), 1), c, "gpt-4o", 5)
			if int(calls.Load()) != tc.calls || v.HardPassed != tc.passed || v.Status != tc.status || c.Usage.Snapshot().Requests != tc.calls {
				t.Fatal(v, calls.Load())
			}
		})
	}
}

func TestV15GPTProtocolExplicitRejectionNeverConsumesRetry(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
		pass   bool
	}{
		{"400", 400, `{"error":{"type":"invalid_request_error","message":"invalid temperature"}}`, true},
		{"422", 422, `{"error":{"message":"unsupported temperature"}}`, true},
		{"wrapped rejection", 200, `{"error":{"type":"invalid_request_error","message":"invalid temperature"}}`, false},
		{"stream rejection", 200, "data: " + `{"type":"response.failed","response":{"error":{"type":"invalid_request_error","message":"invalid temperature"}}}` + "\n\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			c := fixtureClient(t, func(q map[string]any) (int, string) {
				calls.Add(1)
				if q["temperature"] != nil {
					return tc.status, tc.body
				}
				return 200, wireOK
			})
			got := Run(gateway.WithHubV14RetryPolicy(t.Context(), 1), c, "gpt-4o", 1)
			if calls.Load() != 2 || got.SoftlandDetected || got.Checks[1].Pass != tc.pass || !strings.Contains(got.Checks[1].Detail, "temperature") {
				t.Fatal(calls.Load(), got)
			}
		})
	}
}
