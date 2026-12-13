package gateway

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestV15ProbeAdjustsOnlyTheRejectedOption(t *testing.T) {
	for _, tc := range []struct {
		mode, reason, field string
	}{
		{"openai", "This route doesn't support prompt_cache_key", "prompt_cache_key"},
		{"openai", "The model does not support reasoning.effort", "reasoning"},
		{"anthropic", "Messages does not support adaptive thinking", "adaptive"},
		{"anthropic", "Unknown field: metadata. Supported fields: tool_choice, thinking.", ""},
		{"anthropic", "Invalid thinking signature", ""},
	} {
		t.Run(tc.reason, func(t *testing.T) {
			calls := 0
			c := Client{BaseURL: "https://fixture.invalid", Mode: tc.mode, PreserveErrorReason: true, UseV15ProbeRules: true,
				HTTP: &http.Client{Transport: logicalFixtureTransport(func(req *http.Request) (*http.Response, error) {
					RecordLogicalAttempt(req.Context())
					calls++
					var body map[string]any
					if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
						return nil, err
					}
					if body["tool_choice"] == nil || body["tools"] == nil {
						t.Fatal("dropped forced tool")
					}
					if tc.mode == "openai" {
						for _, key := range []string{"prompt_cache_key", "reasoning"} {
							if (body[key] == nil) != (calls == 2 && tc.field == key) {
								t.Fatal("unexpected field", key, calls)
							}
						}
					} else {
						v, ok := body["thinking"].(map[string]any)
						if !ok || body["output_config"] == nil || (calls == 1 && v["type"] != "adaptive") || (calls == 2 && (v["type"] != "enabled" || v["budget_tokens"] != float64(1024))) {
							t.Fatal("thinking mismatch", body)
						}
					}
					code, reply := 200, `{"content":[{"type":"text","text":"OK"}],"output":[{"type":"message","content":[{"type":"output_text","text":"OK"}]}]}`
					if calls == 1 {
						code, reply = 422, `{"error":{"message":"`+tc.reason+`"}}`
					}
					return &http.Response{StatusCode: code, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(reply)), Request: req}, nil
				})}}
			q := CallRequest{Model: "gpt-6", Prompt: "fixture", MaxTokens: 32, Effort: "high", PromptCacheKey: "fixture", Thinking: &ThinkingConfig{Type: "adaptive"}, ForceTool: "fixture", Tools: []ToolDefinition{{Name: "fixture", Parameters: map[string]any{"type": "object"}}}}
			if tc.mode == "anthropic" {
				q.Model = "claude-opus-5-5"
			}
			got, err := c.CallMessages(WithHubV14RetryPolicy(t.Context(), 1), q)
			if err != nil || got.Attempts != calls || tc.field != "" && (calls != 2 || got.Answer != "OK") || tc.field == "" && (calls != 1 || !strings.Contains(got.Err, tc.reason)) {
				t.Fatal(calls, got, err)
			}
		})
	}
}

func TestV15ClientGateEndsSuccessfulStubWithoutRetry(t *testing.T) {
	const msg = "Only allows Codex official clients"
	if !IsClientGateReply(msg) || !IsClientGateReply("请使用官方 Claude Code") || IsClientGateReply("HTTP 403") || IsClientGateReply(strings.Repeat("例", 241)+msg) {
		t.Fatal("wrong gate classification")
	}
	calls := 0
	c := Client{BaseURL: "https://fixture.invalid", Key: "synthetic-gate-fixture", UseV15ProbeRules: true, Mode: "auto", HTTP: &http.Client{Transport: logicalFixtureTransport(func(req *http.Request) (*http.Response, error) {
		calls++
		RecordLogicalAttempt(req.Context())
		raw := `{"output":[{"type":"message","content":[{"type":"output_text","text":"` + msg + ` synthetic-gate-fixture"}]}]}`
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(raw)), Request: req}, nil
	})}}
	got, err := c.CallMessages(WithHubV14RetryPolicy(t.Context(), 1), CallRequest{Model: "vendor/OpenAI/Codex", Prompt: "fixture", MaxTokens: 10})
	if err != nil || calls != 1 || got.Protocol != "responses" || !strings.Contains(got.Err, msg) || strings.Contains(got.Err+got.Answer, c.Key) {
		t.Fatal(calls, got, err)
	}
}

func TestV15CacheWriteAndReasoningAliases(t *testing.T) {
	const raw = `{"choices":[{"message":{"content":"OK","reasoning_content":"thought"}}],"usage":{"prompt_tokens":120,"completion_tokens":11,"prompt_tokens_details":{"cached_tokens":10,"cached_creation_tokens":18,"cache_write_tokens_details":{"ttl_30m_tokens":16,"ttl_12h_tokens":5}},"reasoning_tokens":3},"usageMetadata":{"thoughtsTokenCount":6}}`
	var m Metrics
	if err := parseCompatibleJSON([]byte(raw), "chat", &m); err != nil || !m.HasReasoningBlock || m.ThinkingTokens != 6 || m.InputTokens != 89 || m.CacheRead != 10 || m.CacheCreation5m != 16 || m.CacheCreation1h != 5 || m.UsageInvalid {
		t.Fatal(m, err)
	}
	for _, tc := range []struct{ old, bad string }{
		{`"ttl_12h_tokens":5`, `"ttl_12h_tokens":-1`},
		{`"reasoning_tokens":3`, `"reasoning_tokens":null`},
	} {
		var invalid Metrics
		if err := parseCompatibleJSON([]byte(strings.Replace(raw, tc.old, tc.bad, 1)), "chat", &invalid); err != nil || !invalid.UsageInvalid {
			t.Errorf("invalid alias lost: %s (%v)", tc.bad, err)
		}
	}
}

func TestV15GateStopsRawAndTypedProbesAndNotifiesHub(t *testing.T) {
	const msg = "Only allows Claude Code"
	const raw = "Only allows Claude Code synthetic-gate-fixture"
	for _, tc := range []struct {
		route   string
		code    int
		payload string
	}{
		{"messages", 200, raw},
		{"responses", 200, raw},
		{"raw messages", 403, raw},
		{"raw messages", 200, `{"content":[{"type":"text","text":"` + raw + `"}]}`},
		{"raw responses", 200, raw},
		{"raw chat", 200, `{"choices":[{"message":{"content":"` + raw + `"}}]}`},
		{"strict", 400, `{"error":{"message":"` + raw + `"}}`},
	} {
		t.Run(tc.route, func(t *testing.T) {
			calls, observations := 0, 0
			c := Client{BaseURL: "https://fixture.invalid", Key: "synthetic-gate-fixture", UseV15ProbeRules: true, Mode: "anthropic", PreserveErrorReason: true,
				HTTP: &http.Client{Transport: logicalFixtureTransport(func(req *http.Request) (*http.Response, error) {
					calls++
					RecordLogicalAttempt(req.Context())
					return &http.Response{StatusCode: tc.code, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(tc.payload)), Request: req}, nil
				})}}
			c.AfterCall = func(_ context.Context, q CallRequest, m Metrics, _ error) error {
				observations++
				if q.Model != "fixture" || !strings.Contains(m.Err, msg) || strings.Contains(m.Answer+m.Err, c.Key) {
					t.Fatal(m.Err)
				}
				return nil
			}
			ctx := WithHubV14RetryPolicy(t.Context(), 1)
			body := map[string]any{"model": "fixture", "stream": true}
			var err error
			switch tc.route {
			case "raw messages":
				_, err = c.PostMessagesRaw(ctx, body, "", 1)
			case "raw responses":
				_, err = c.PostChatRaw(ctx, "/responses", body, 1)
			case "raw chat":
				_, err = c.PostChatRaw(ctx, "/chat/completions", body, 1)
			case "strict":
				_, err = c.strictPostPath(ctx, "/messages", body, "", 1)
			default:
				if tc.route == "responses" {
					c.Mode = "openai"
				}
				got, e := c.CallMessages(ctx, CallRequest{Model: "fixture", Prompt: "fixture", Stream: true, MaxTokens: 10})
				if got.Err == "" || e != nil {
					t.Fatal(got.Err, e)
				}
			}
			if calls != 1 || observations != 1 || (strings.HasPrefix(tc.route, "raw") || tc.route == "strict") && (err == nil || !strings.Contains(err.Error(), msg) || strings.Contains(err.Error(), c.Key)) {
				t.Fatal(calls, observations, err)
			}
		})
	}
}

func TestV15ForbiddenReportsSuppliedReasonWithoutInferringCause(t *testing.T) {
	for _, mode := range []string{"anthropic", "chat", "openai"} {
		c := Client{BaseURL: "https://fixture.invalid", Mode: mode, UseV15ProbeRules: true, PreserveErrorReason: true, Key: "synthetic-plain-fixture", HTTP: &http.Client{Transport: logicalFixtureTransport(func(req *http.Request) (*http.Response, error) {
			RecordLogicalAttempt(req.Context())
			return &http.Response{StatusCode: 403, Request: req, Header: http.Header{"Content-Type": {"text/html"}, "Server": {"Cloudflare"}}, Body: io.NopCloser(strings.NewReader("endpoint disabled for synthetic-plain-fixture"))}, nil
		})}}
		m, err := c.CallMessages(WithHubV14RetryPolicy(t.Context(), 1), CallRequest{Model: "fixture", Prompt: "fixture", MaxTokens: 10})
		if err != nil || m.Attempts != 1 || !strings.Contains(m.Err, "endpoint disabled") || strings.Contains(m.Err, c.Key) || strings.Contains(m.Err, "blocked the source") || strings.Contains(m.Err, "余额") || strings.Contains(m.Err, "权限") {
			t.Fatal(mode, m, err)
		}
	}
}

func TestV15ResponsesStreamOnlyPreservesExplicitGate(t *testing.T) {
	const gate = "Only allows Codex official clients"
	for _, tc := range []struct {
		delta, terminal, want string
		v15                   bool
	}{
		{gate, "", gate, true},
		{gate, "", "", false},
		{"unfinished answer", "", "", true},
		{gate, "final answer", "final answer", true},
	} {
		payload := `data: {"type":"response.output_text.delta","delta":"` + tc.delta + `"}` + "\n\n" +
			`data: {"type":"response.completed","response":{"output":[{"type":"message","content":[{"type":"output_text","text":"` + tc.terminal + `"}]}]}}` + "\n\n"
		m := Metrics{checkClientGate: tc.v15}
		if err := parseCompatibleStream(strings.NewReader(payload), "responses", &m); err != nil || m.Answer != tc.want {
			t.Fatal(tc, m.Answer, err)
		}
	}
}
