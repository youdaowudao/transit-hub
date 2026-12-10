package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/iotest"
)

func TestLogicalCompatibilityRequiresMatchingRejection(t *testing.T) {
	tests := []struct {
		model, reason string
		code, want    int
	}{
		{"claude-opus-5-5", "model not found", 400, 1},
		{"claude-opus-5-5", "model access denied; please check tool_choice settings", 400, 1},
		{"claude-opus-5-5", "Unrecognized field: metadata. Supported fields: tool_choice.", 400, 1},
		{"claude-opus-5-5", "Unknown field: output_config.effort", 422, 2},
		{"gpt-6", "model not found", 404, 1},
		{"gpt-6", "missing endpoint", 404, 2},
		{"gpt-6", "unsupported endpoint /v1/responses", 404, 2},
	}
	for _, tc := range tests {
		t.Run(tc.reason, func(t *testing.T) {
			calls := 0
			c := Client{BaseURL: "https://fixture.invalid", Mode: "auto", DefaultEffort: "medium", PreserveErrorReason: true, HTTP: &http.Client{Transport: logicalFixtureTransport(func(req *http.Request) (*http.Response, error) {
				calls++
				RecordLogicalAttempt(req.Context())
				body, _ := json.Marshal(map[string]any{"error": map[string]any{"message": tc.reason}})
				return &http.Response{StatusCode: tc.code, Body: io.NopCloser(strings.NewReader(string(body))), Header: make(http.Header), Request: req}, nil
			})}}
			request := CallRequest{Model: tc.model, Prompt: "fixture", MaxTokens: 32, ForceTool: "fixture",
				Tools: []ToolDefinition{{Name: "fixture", Parameters: map[string]any{"type": "object"}}}}
			got, err := c.CallMessages(WithLogicalRetryPolicy(t.Context(), 3), request)
			if calls != tc.want || got.Attempts != tc.want || err != nil || !strings.Contains(got.Err, tc.reason) {
				t.Fatalf("sent %d times, want %d: %+v, %v", calls, tc.want, got, err)
			}
		})
	}
}

func TestLogicalCompatibilityKeepsTheSpecificReasonAlongsideStringError(t *testing.T) {
	var paths []string
	c := Client{BaseURL: "https://fixture.invalid", Mode: "auto", PreserveErrorReason: true,
		HTTP: &http.Client{Transport: logicalFixtureTransport(func(req *http.Request) (*http.Response, error) {
			paths = append(paths, req.URL.Path)
			RecordLogicalAttempt(req.Context())
			body := `{"error":"request_failed","message":"The /v1/responses route is not supported"}`
			status := http.StatusNotFound
			if req.URL.Path == "/v1/chat/completions" {
				status = http.StatusOK
				body = `{"choices":[{"message":{"content":"OK"},"finish_reason":"stop"}]}`
			}
			return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header), Request: req}, nil
		})}}
	ctx := WithLogicalRetryPolicy(t.Context(), 1)
	got, err := c.CallMessages(ctx, CallRequest{Model: "gpt-6", Prompt: "fixture", MaxTokens: 16})
	if err != nil || got.Answer != "OK" || strings.Join(paths, ",") != "/v1/responses,/v1/chat/completions" {
		t.Fatalf("fallback requests %v, answer %q, detail %q, error %v", paths, got.Answer, got.Err, err)
	}
}

func TestLogicalResponseFieldsRequiresReadableEvidence(t *testing.T) {
	tests := []struct {
		name   string
		bodies []string
		pass   bool
		skip   bool
	}{
		{"unreadable", []string{`{"id":`, `{"id":`}, false, true},
		{"recovers", []string{`{"id":`, `{"id":"msg_fixture","usage":{"input_tokens":1,"output_tokens":0}}`}, true, false},
		{"recovers from error envelope", []string{`{"type":"error","error":{"message":"fixture overloaded"}}`, `{"id":"msg_fixture","usage":{"input_tokens":1,"output_tokens":0}}`}, true, false},
		{"absent", []string{`{}`}, false, true},
		{"wrong protocol", []string{`{"id":"chatcmpl-fixture","choices":[]}`}, false, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			c := Client{BaseURL: "https://fixture.invalid", HTTP: &http.Client{Transport: logicalFixtureTransport(func(req *http.Request) (*http.Response, error) {
				body := tc.bodies[min(calls, len(tc.bodies)-1)]
				calls++
				RecordLogicalAttempt(req.Context())
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header), Request: req}, nil
			})}}
			got := c.responseFields(WithLogicalRetryPolicy(t.Context(), 1), "claude-fixture", 0).check
			if calls != len(tc.bodies) || got.Pass != tc.pass || got.Skipped != tc.skip || got.Detail == "" {
				t.Fatalf("sent %d times, want %d; got %+v", calls, len(tc.bodies), got)
			}
		})
	}
}

func TestLogicalMissingEndpointKeepsResponseLimitError(t *testing.T) {
	ctx := WithLogicalRetryPolicy(t.Context(), 1)
	calls := 0
	want := errors.New("协议响应超过读取上限")
	_, err := RetryRawRequest(ctx, true, func(attemptCtx context.Context) (int, int, error) {
		calls++
		RecordLogicalAttempt(attemptCtx)
		return 0, http.StatusNotFound, NoAutomaticRetry(want)
	})
	if calls != 1 || !errors.Is(err, want) {
		t.Fatalf("sent %d times, want 1; got %v", calls, err)
	}
}

func TestLogicalStrictnessUnverifiedResponses(t *testing.T) {
	tests := []struct {
		name, probe, reason string
		code, calls         int
	}{
		{"count conflict", "count", "fixture conflict", 409, 2},
		{"count early", "count", "fixture early", 425, 2},
		{"count error envelope", "count", `{"type":"error","error":{"message":"fixture overloaded"}}`, 200, 2},
		{"count wrapped authentication", "count", `{"type":"error","error":{"message":"invalid API key"}}`, 200, 1},
		{"count message-only authentication", "count", `{"type":"error","error":{"message":"Authentication failed"}}`, 200, 1},
		{"count typed authentication", "count", `{"type":"error","error":{"type":"authentication_error","message":"Authentication failed"}}`, 200, 1},
		{"count coded authentication", "count", `{"type":"error","error":{"code":"invalid_api_token","message":"Request not permitted"}}`, 200, 1},
		{"count missing model code", "count", `{"error":{"code":"model_not_found","message":"Selected model is not available"}}`, 404, 1},
		{"count missing model code only", "count", `{"error":{"code":"model_not_found"}}`, 404, 1},
		{"count model rejection in detail only", "count", `{"detail":"model not found"}`, 404, 1},
		{"count HTTP 200 with only model code", "count", `{"code":"model_not_found"}`, 200, 1},
		{"count HTTP 200 with zero tokens and model code", "count", `{"code":"model_not_found","input_tokens":0,"data":{}}`, 200, 1},
		{"count HTTP 200 with only request metadata and model code", "count", `{"code":"model_not_found","data":{"request_id":"r1"},"input_tokens":0}`, 200, 1},
		{"count HTTP 200 with malformed counters and model code", "count", `{"code":"model_not_found","input_tokens":5,"usage":[]}`, 200, 1},
		{"negative probe wrapped authentication", "reject", `{"type":"error","error":{"type":"authentication_error","message":"Authentication failed"}}`, 200, 1},
		{"negative probe invalid credentials", "reject", `{"error":{"type":"authentication_error","message":"Authentication failed"}}`, 400, 1},
		{"response fields error envelope", "fields", `{"type":"error","error":{"message":"fixture overloaded"}}`, 200, 2},
		{"invalid parameter unavailable", "reject", "fixture unavailable", 503, 2},
		{"HTTP 503 wraps confirmed credentials rejection", "reject", `{"error":{"code":"invalid_api_key","message":"Authentication failed"}}`, 503, 1},
		{"HTTP 429 wraps confirmed model rejection", "count", `{"error":{"code":"model_not_found","message":"Selected model is not available"}}`, 429, 1},
		{"wrapped transient parameter error", "reject", `{"error":{"type":"overloaded_error","message":"Service temporarily overloaded"}}`, 200, 2},
		{"wrapped transient beta error", "beta", `{"error":{"type":"overloaded_error","message":"Service temporarily overloaded"}}`, 200, 2},
		{"zero tokens malformed envelope", "zero", `{"content":`, 200, 2},
		{"context malformed envelope", "context", `{"content":`, 200, 2},
		{"context missing content", "context", `{}`, 200, 2},
		{"context explicit refusal", "context", `{"content":[{"type":"text","text":"no"}],"stop_reason":"refusal"}`, 200, 1},
		{"random signature unrelated rejection", "signature", "malformed messages in adaptive thinking request", 400, 1},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			c := Client{BaseURL: "https://fixture.invalid", HTTP: &http.Client{Transport: logicalFixtureTransport(func(req *http.Request) (*http.Response, error) {
				calls++
				RecordLogicalAttempt(req.Context())
				body := tc.reason
				if tc.code != 200 && !json.Valid([]byte(body)) {
					encoded, _ := json.Marshal(map[string]any{"error": map[string]string{"message": tc.reason}})
					body = string(encoded)
				}
				return &http.Response{StatusCode: tc.code, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header), Request: req}, nil
			})}}
			ctx := WithLogicalRetryPolicy(t.Context(), 1)
			var got StrictnessCheck
			switch tc.probe {
			case "count":
				got = c.countTokens(ctx, "claude-fixture", 0).check
			case "fields":
				got = c.responseFields(ctx, "claude-fixture", 0).check
			case "reject":
				got = c.strictStatus(ctx, strictSpec{name: "missing_max_tokens"}, 0).check
			case "beta":
				got = c.betaDocs(ctx, "claude-fixture", 0).check
			case "zero":
				got = c.zeroMaxTokens(ctx, "claude-fixture", nil, 0).check
			case "context":
				got = c.contextInjection(ctx, "claude-fixture", 0).check
			case "signature":
				got = c.randomThinkingSig(ctx, "claude-fixture", 0).check
			}
			detail := tc.reason
			var envelope struct {
				Code   string
				Detail string
				Error  struct{ Message, Code string }
			}
			if json.Unmarshal([]byte(tc.reason), &envelope) == nil && envelope.Error.Message != "" {
				detail = envelope.Error.Message
			} else if envelope.Error.Code != "" {
				detail = envelope.Error.Code
			} else if envelope.Code != "" {
				detail = envelope.Code
			} else if envelope.Detail != "" {
				detail = envelope.Detail
			} else if tc.code == 200 {
				detail = "HTTP 200"
			}
			if calls != tc.calls || !got.Skipped || got.Pass || got.Status != tc.code || !strings.Contains(got.Detail, detail) {
				t.Fatalf("sent %d times, want %d; got %+v", calls, tc.calls, got)
			}
		})
	}
}

func TestLogicalChatExhaustedTemporaryStatusPreservesReason(t *testing.T) {
	calls := 0
	c := Client{BaseURL: "https://fixture.invalid", HTTP: &http.Client{Transport: logicalFixtureTransport(func(req *http.Request) (*http.Response, error) {
		calls++
		RecordLogicalAttempt(req.Context())
		body := `{"error":{"message":"fixture is still preparing the response"}}`
		return &http.Response{StatusCode: 425, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header), Request: req}, nil
	})}}
	got, err := c.PostChatRaw(WithLogicalRetryPolicy(t.Context(), 1), "", map[string]any{}, 0)
	if calls != 2 || got.Status != 425 || err == nil || !strings.Contains(err.Error(), "fixture is still preparing the response") {
		t.Fatalf("sent %d times, want 2; status %d, error %v", calls, got.Status, err)
	}
}

func TestLogicalAuthenticationEnvelopesDoNotRetry(t *testing.T) {
	for _, method := range []string{"typed", "raw messages", "raw chat"} {
		for _, tc := range []struct {
			body, reason string
			want         int
		}{
			{`{"type":"error","error":{"type":"authentication_error","message":"fixture response"}}`, "authentication_error fixture response", 1},
			{`{"type":"error","error":{"message":"Authentication failed"}}`, "Authentication failed", 1},
			{`{"error":{"type":"invalid_request_error","message":"` + strings.Repeat("诊断细节", 400) + ` invalid api key"}}`, "invalid api key", 1},
			{`{"code":"model_not_found","data":null,"choices":[]}`, "model_not_found", 1},
			{`{"code":"permission_denied"}`, "permission_denied", 1},
			{`{"code":"model_not_found","data":{"request_id":"r1"},"choices":[{"message":{"role":"assistant","content":""},"index":0}]}`, "model_not_found", 1},
			{`{"type":"error","error":{"type":"overloaded_error","message":"fixture response"}}`, "overloaded_error fixture response", 2},
		} {
			t.Run(method+"/"+tc.reason, func(t *testing.T) {
				calls := 0
				c := Client{BaseURL: "https://fixture.invalid", Mode: "anthropic", PreserveErrorReason: true, RetryDelay: 1,
					HTTP: &http.Client{Transport: logicalFixtureTransport(func(req *http.Request) (*http.Response, error) {
						calls++
						RecordLogicalAttempt(req.Context())
						return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(tc.body)), Header: make(http.Header), Request: req}, nil
					})}}
				ctx := WithLogicalRetryPolicy(t.Context(), 1)
				var reason string
				switch method {
				case "typed":
					got, err := c.CallMessages(ctx, CallRequest{Model: "claude-fixture", Prompt: "fixture", MaxTokens: 32})
					if err != nil {
						t.Fatal(err)
					}
					reason = got.Err
				case "raw messages":
					_, err := c.PostMessagesRaw(ctx, map[string]any{}, "", 0)
					if err != nil {
						reason = err.Error()
					}
				case "raw chat":
					_, err := c.PostChatRaw(ctx, "", map[string]any{}, 0)
					if err != nil {
						reason = err.Error()
					}
				}
				if calls != tc.want || !strings.Contains(reason, tc.reason) {
					t.Fatalf("sent %d times, want %d; reason: %s", calls, tc.want, reason)
				}
			})
		}
	}
	ctx := WithLogicalRequest(WithLogicalRetryPolicy(t.Context(), 1))
	RecordLogicalAttempt(ctx)
	if !ShouldRetryLogicalRequest(ctx, 0, errors.New("socket: permission denied")) {
		t.Fatal("local transport error was treated as upstream authentication")
	}
}

func TestLogicalMessagesPreservesExplicitErrorFields(t *testing.T) {
	for _, tc := range []struct{ body, reason string }{
		{`{"type":"error","code":"model_not_found","message":"Selected model is not available"}`, "Selected model is not available"},
		{`{"error":"model_not_found"}`, "model_not_found"},
		{`{"code":"model_not_found"}`, "model_not_found"},
	} {
		t.Run(tc.reason, func(t *testing.T) {
			calls := 0
			c := Client{BaseURL: "https://fixture.invalid", Mode: "anthropic", PreserveErrorReason: true, RetryDelay: 1,
				HTTP: &http.Client{Transport: logicalFixtureTransport(func(req *http.Request) (*http.Response, error) {
					calls++
					RecordLogicalAttempt(req.Context())
					return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(tc.body)), Header: make(http.Header), Request: req}, nil
				})}}
			ctx := WithLogicalRetryPolicy(t.Context(), 1)
			got, err := c.CallMessages(ctx, CallRequest{Model: "claude-fixture", Prompt: "fixture", MaxTokens: 32})
			if err != nil || calls != 1 || !strings.Contains(got.Err, "model_not_found") || !strings.Contains(got.Err, tc.reason) {
				t.Fatalf("explicit model rejection sent %d requests, reason %q, error %v", calls, got.Err, err)
			}
		})
	}
}

func TestLogicalCodeOnlyRejectionDoesNotConsumeOrdinarySuccess(t *testing.T) {
	for _, tc := range []struct {
		protocol, body string
		wantAnswer     string
	}{
		{"anthropic", `{"code":"model_not_found"}`, ""},
		{"anthropic", `{"code":"model_not_found","data":null}`, ""},
		{"anthropic", `{"code":"model_not_found","content":[{"type":"text","text":"OK"}],"usage":[]}`, ""},
		{"anthropic", `{"code":"model_not_found","content":[null,{}],"usage":{"input_tokens":1}}`, ""},
		{"chat", `{"code":"model_not_found"}`, ""},
		{"chat", `{"code":"model_not_found","choices":[],"output":null,"usage":{}}`, ""},
		{"chat", `{"code":"model_not_found","choices":[{"message":{"content":"OK"}}],"usage":[]}`, ""},
		{"openai", `{"code":"model_not_found","output":[{"type":"message","id":"msg_1","status":"completed","content":[]}]}`, ""},
		{"openai", `{"code":"model_not_found","output":[{"type":"message","content":[{"type":"output_text","text":"OK"}]}],"usage":[]}`, ""},
		{"anthropic", `{"code":"model_not_found","content":[{"type":"text","text":"OK"}],"stop_reason":"end_turn"}`, "OK"},
		{"chat", `{"code":"model_not_found","choices":[{"message":{"content":"OK"},"finish_reason":"stop"}]}`, "OK"},
		{"openai", `{"code":"model_not_found","status":"completed","output":[{"type":"message","id":"msg_1","content":[{"type":"output_text","text":"OK"}]}]}`, "OK"},
	} {
		t.Run(tc.protocol+"/"+tc.wantAnswer, func(t *testing.T) {
			calls := 0
			c := Client{BaseURL: "https://fixture.invalid", Mode: tc.protocol, PreserveErrorReason: true, RetryDelay: 1,
				HTTP: &http.Client{Transport: logicalFixtureTransport(func(req *http.Request) (*http.Response, error) {
					calls++
					RecordLogicalAttempt(req.Context())
					return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(tc.body)), Header: make(http.Header), Request: req}, nil
				})}}
			got, err := c.CallMessages(WithLogicalRetryPolicy(t.Context(), 1), CallRequest{Model: "claude-fixture", Prompt: "fixture", MaxTokens: 32})
			validResult := got.Err == ""
			if tc.wantAnswer == "" {
				validResult = strings.Contains(got.Err, "model_not_found")
			}
			if err != nil || calls != 1 || got.Answer != tc.wantAnswer || !validResult {
				t.Fatalf("requests=%d answer=%q detail=%q error=%v", calls, got.Answer, got.Err, err)
			}
		})
	}
}

func TestLogicalRejectionTakesPrecedenceOverTemporaryHTTPStatus(t *testing.T) {
	for _, protocol := range []string{"anthropic", "chat", "raw-messages", "raw-chat"} {
		for _, tc := range []struct {
			status       int
			body, reason string
			want         int
		}{
			{503, `{"error":{"code":"invalid_api_key","message":"Authentication failed"}}`, "Authentication failed", 1},
			{503, "invalid api key", "invalid api key", 1},
			{429, `{"error":{"code":"model_not_found","message":"Selected model is not available"}}`, "Selected model is not available", 1},
			{503, `{"error":{"type":"overloaded_error","message":"fixture unavailable"}}`, "fixture unavailable", 2},
			{503, "<html><body>Service Unavailable</body></html>", "", 2},
		} {
			t.Run(protocol+"/"+tc.reason, func(t *testing.T) {
				calls := 0
				ctx := WithLogicalRetryPolicy(t.Context(), 1)
				c := Client{BaseURL: "https://fixture.invalid", Mode: protocol, PreserveErrorReason: true, RetryDelay: 1,
					HTTP: &http.Client{Transport: logicalFixtureTransport(func(req *http.Request) (*http.Response, error) {
						calls++
						RecordLogicalAttempt(req.Context())
						return &http.Response{StatusCode: tc.status, Body: io.NopCloser(strings.NewReader(tc.body)), Header: make(http.Header), Request: req}, nil
					})}}
				var reason string
				switch protocol {
				case "raw-messages":
					r, err := c.PostMessagesRaw(ctx, map[string]any{}, "", 0)
					reason = r.Err
					if err != nil {
						reason += " " + err.Error()
					}
				case "raw-chat":
					r, err := c.PostChatRaw(ctx, "/chat/completions", map[string]any{}, 0)
					reason = r.Err
					if err != nil {
						reason += " " + err.Error()
					}
				default:
					m, err := c.CallMessages(ctx, CallRequest{Model: "claude-fixture", Prompt: "fixture", MaxTokens: 32})
					if err != nil {
						t.Fatal(err)
					}
					reason = m.Err
				}
				if calls != tc.want || !strings.Contains(reason, tc.reason) {
					t.Errorf("requests=%d, want %d; reason=%q, want %q", calls, tc.want, reason, tc.reason)
				}
			})
		}
	}
}

func TestLogicalStreamKeepsReportedUsageOnFailedFrame(t *testing.T) {
	for _, tc := range []struct {
		protocol, frame   string
		wantUnknownCounts bool
	}{
		{"anthropic", `{"type":"message_start","message":{"type":"message","content":[],"usage":{"input_tokens":7,"output_tokens":1}},"error":{"type":"authentication_error","message":"Authentication failed"}}`, false},
		{"anthropic", `{"type":"message_start","content_block":false,"message":{"usage":{"input_tokens":7,"output_tokens":1}},"error":{"type":"authentication_error","message":"Authentication failed"}}`, false},
		{"openai", `{"type":"response.failed","usage":[],"response":{"usage":{"input_tokens":7,"output_tokens":1},"error":{"code":"invalid_api_key","message":"Authentication failed"}}}`, false},
		{"openai", `{"type":"response.failed","choices":false,"usage":{"input_tokens":7,"output_tokens":1},"response":[],"error":{"code":"invalid_api_key","message":"Authentication failed"}}`, false},
		{"chat", `{"usage":[],"choices":[{"usage":{"prompt_tokens":7,"completion_tokens":1}}],"error":{"code":"invalid_api_key","message":"Authentication failed"}}`, false},
		{"anthropic", `{"type":"message_start","message":{"usage":{"input_tokens":7,"output_tokens":1}},"usage":{"input_tokens":null,"output_tokens":null},"error":{"type":"authentication_error","message":"Authentication failed"}}`, false},
		{"anthropic", `{"type":"message_start","usage":{"input_tokens":7,"output_tokens":1},"message":{"usage":{"input_tokens":"bad","output_tokens":null},"error":{"type":"authentication_error","message":"Authentication failed"}}}`, false},
		{"anthropic", `{"type":"message_start","content_block":false,"usage":{"input_tokens":7,"output_tokens":1},"message":{"usage":[],"error":{"type":"authentication_error","message":"Authentication failed"}}}`, false},
		{"anthropic", `{"type":"message_start","usage":{"input_tokens":7,"output_tokens":1},"message":{"code":"invalid_api_key","message":"Authentication failed","content":[{"type":"text","text":"provisional"}],"usage":[]}}`, false},
		{"openai", `{"type":"response.failed","usage":{"input_tokens":7,"output_tokens":1},"response":{"usage":{"input_tokens":null,"output_tokens":false},"error":{"code":"invalid_api_key","message":"Authentication failed"}}}`, false},
		{"openai", `{"type":"response.incomplete","usage":{"input_tokens":7,"output_tokens":1},"response":{"status":"incomplete","usage":[],"error":{"code":"invalid_api_key","message":"Authentication failed"}}}`, false},
		{"openai", `{"type":"response.incomplete","error":{"code":"invalid_api_key","message":"Authentication failed"},"response":{"status":"incomplete","usage":{"input_tokens":7,"output_tokens":1}}}`, false},
		{"openai", `{"type":"response.completed","usage":{"input_tokens":7,"output_tokens":1},"response":{"status":"completed","usage":{"input_tokens":null,"output_tokens":null},"error":{"code":"invalid_api_key","message":"Authentication failed"}}}`, false},
		{"openai", `{"type":"response.incomplete","usage":{"input_tokens":7,"output_tokens":1},"response":{"status":"incomplete","code":"invalid_api_key","message":"Authentication failed","usage":[],"output":[{"content":[{"type":"output_text","text":"provisional"}]}]}}`, false},
		{"chat", `{"usage":{"prompt_tokens":null,"completion_tokens":1},"choices":[{"usage":{"prompt_tokens":7,"completion_tokens":null}}],"error":{"code":"invalid_api_key","message":"Authentication failed"}}`, true},
		{"chat", `{"choices":[{"usage":{"prompt_tokens":7,"completion_tokens":1}},false],"error":{"code":"invalid_api_key","message":"Authentication failed"}}`, false},
		{"chat", `{"choices":[{"usage":{"prompt_tokens":null,"completion_tokens":false}},{"usage":{"prompt_tokens":7,"completion_tokens":1}}],"error":{"code":"invalid_api_key","message":"Authentication failed"}}`, false},
		{"chat", `{"choices":[{"usage":{"total_tokens":12}},{"usage":{"prompt_tokens":7,"completion_tokens":1}}],"error":{"code":"invalid_api_key","message":"Authentication failed"}}`, false},
		{"chat", `{"choices":[{"usage":{"reasoning_tokens":4,"thinking_tokens":4}},{"usage":{"prompt_tokens":7,"completion_tokens":1}}],"error":{"code":"invalid_api_key","message":"Authentication failed"}}`, false},
		{"chat", `{"choices":[null,false,{"usage":{}},{"usage":[]},{"usage":{"prompt_tokens":7,"completion_tokens":1}},{"usage":{"prompt_tokens":99,"completion_tokens":99}}],"error":{"code":"invalid_api_key","message":"Authentication failed"}}`, false},
		{"chat", `{"usage":{"prompt_tokens":7,"completion_tokens":1},"choices":[false,{"usage":{"prompt_tokens":99,"completion_tokens":99}}],"error":{"code":"invalid_api_key","message":"Authentication failed"}}`, false},
		{"chat", `{"usage":{"prompt_tokens":7,"completion_tokens":1},"choices":{"usage":{"prompt_tokens":99,"completion_tokens":99}},"error":{"code":"invalid_api_key","message":"Authentication failed"}}`, false},
	} {
		t.Run(tc.protocol, func(t *testing.T) {
			usage := &UsageTracker{}
			c := Client{BaseURL: "https://fixture.invalid", Mode: tc.protocol, Usage: usage, PreserveErrorReason: true,
				HTTP: &http.Client{Transport: logicalFixtureTransport(func(req *http.Request) (*http.Response, error) {
					RecordLogicalAttempt(req.Context())
					body := io.NopCloser(strings.NewReader("data: " + tc.frame + "\n\n"))
					return &http.Response{StatusCode: 200, Body: body, Header: http.Header{"Content-Type": []string{"text/event-stream"}}, Request: req}, nil
				})}}
			ctx := WithLogicalRetryPolicy(t.Context(), 1)
			m, err := c.CallMessages(ctx, CallRequest{Model: "claude-fixture", Prompt: "fixture", MaxTokens: 32, Stream: true})
			got := usage.Snapshot()
			wantInput, wantOutput := 7, 1
			if tc.wantUnknownCounts {
				wantInput, wantOutput = 0, 0
			}
			if err != nil || !strings.Contains(m.Err, "Authentication failed") || got.Requests != 1 || got.KnownRequests != 0 ||
				got.InputTokens != wantInput || got.OutputTokens != wantOutput || m.StreamComplete || m.UsageKnown {
				t.Errorf("failed frame result %+v, usage %+v, error %v", m, got, err)
			}
		})
	}
}

func TestErrorFrameUsageKeepsAttemptAccountingRules(t *testing.T) {
	for _, tc := range []struct {
		name, protocol string
		frames         []string
		want           UsageSnapshot
		cacheWriteHour int
		invalid        bool
		legacy         bool
	}{
		{
			name:     "real zero supersedes an earlier count",
			protocol: "responses",
			frames:   []string{`{"type":"response.failed","usage":{"input_tokens":7,"output_tokens":1},"response":{"usage":{"input_tokens":0,"output_tokens":0},"error":{"code":"invalid_api_key","message":"Authentication failed"}}}`},
			want:     UsageSnapshot{Requests: 1},
		},
		{
			name:     "malformed error frame keeps earlier cache and token counts",
			protocol: "messages",
			frames: []string{
				`{"type":"message_start","message":{"type":"message","content":[],"usage":{"input_tokens":7,"output_tokens":1,"cache_read_input_tokens":2,"cache_creation":{"ephemeral_5m_input_tokens":1,"ephemeral_1h_input_tokens":3}}}}`,
				`{"type":"message_delta","usage":{"output_tokens":4}}`,
				`{"type":"message_delta","content_block":false,"usage":{"input_tokens":null,"output_tokens":-1,"cache_read_input_tokens":0,"cache_creation":{"ephemeral_5m_input_tokens":null}},"error":{"type":"authentication_error","message":"Authentication failed"}}`,
			},
			want:           UsageSnapshot{Requests: 1, InputTokens: 7, OutputTokens: 4, CacheReadTokens: 2, CacheWriteTokens: 4, TotalTokens: 17},
			cacheWriteHour: 3,
			invalid:        true,
		},
		{
			name:     "compatible inclusive input and retained cache",
			protocol: "responses",
			frames:   []string{`{"type":"response.failed","usage":{"input_tokens":7,"output_tokens":1,"input_tokens_details":{"cached_tokens":2,"cache_write_tokens":1}},"response":{"usage":{"input_tokens":null,"input_tokens_details":{"cached_tokens":null,"cache_write_tokens":null}},"error":{"code":"invalid_api_key","message":"Authentication failed"}}}`},
			want:     UsageSnapshot{Requests: 1, InputTokens: 4, OutputTokens: 1, CacheReadTokens: 2, CacheWriteTokens: 1, TotalTokens: 8},
			invalid:  true,
		},
		{
			name:     "chat first readable choice keeps inclusive cache accounting",
			protocol: "chat",
			frames:   []string{`{"choices":[false,{"usage":{"prompt_tokens":7,"completion_tokens":1,"prompt_tokens_details":{"cached_tokens":2,"cache_write_tokens":1}}}],"usage":{"prompt_tokens":null},"error":{"code":"invalid_api_key","message":"Authentication failed"}}`},
			want:     UsageSnapshot{Requests: 1, InputTokens: 4, OutputTokens: 1, CacheReadTokens: 2, CacheWriteTokens: 1, TotalTokens: 8},
			invalid:  true,
		},
		{
			name:     "chat zero is a usable choice",
			protocol: "chat",
			frames:   []string{`{"choices":[{"usage":{"prompt_tokens":0,"completion_tokens":0}},{"usage":{"prompt_tokens":99,"completion_tokens":99}}],"error":{"code":"invalid_api_key","message":"Authentication failed"}}`},
			want:     UsageSnapshot{Requests: 1},
		},
		{
			name:     "chat skips an incomplete higher-priority choice",
			protocol: "chat",
			frames:   []string{`{"choices":[{"usage":{"prompt_tokens":7,"completion_tokens":null}},{"usage":{"prompt_tokens":9,"completion_tokens":1}}],"error":{"code":"invalid_api_key","message":"Authentication failed"}}`},
			want:     UsageSnapshot{Requests: 1, InputTokens: 9, OutputTokens: 1, TotalTokens: 10},
			invalid:  true,
		},
		{
			name:     "chat does not attach a cache-only choice to a complete choice",
			protocol: "chat",
			frames:   []string{`{"choices":[{"usage":{"prompt_tokens_details":{"cached_tokens":3}}},{"usage":{"prompt_tokens":7,"completion_tokens":1}}],"error":{"code":"invalid_api_key","message":"Authentication failed"}}`},
			want:     UsageSnapshot{Requests: 1, InputTokens: 7, OutputTokens: 1, TotalTokens: 8},
		},
		{
			name:     "chat rejected fallback write does not erase higher priority read",
			protocol: "chat",
			frames:   []string{`{"choices":[{"usage":{"prompt_tokens":7,"completion_tokens":1,"prompt_tokens_details":{"cached_tokens":3}}},{"usage":{"prompt_tokens":100,"completion_tokens":1,"prompt_tokens_details":{"cache_write_tokens":95}}}],"error":{"code":"invalid_api_key","message":"Authentication failed"}}`},
			want:     UsageSnapshot{Requests: 1, InputTokens: 4, OutputTokens: 1, CacheReadTokens: 3, TotalTokens: 8},
		},
		{
			name:     "chat rejected fallback read does not erase higher priority write",
			protocol: "chat",
			frames:   []string{`{"choices":[{"usage":{"prompt_tokens":7,"completion_tokens":1,"prompt_tokens_details":{"cache_write_tokens":3}}},{"usage":{"prompt_tokens":100,"completion_tokens":1,"prompt_tokens_details":{"cached_tokens":95}}}],"error":{"code":"invalid_api_key","message":"Authentication failed"}}`},
			want:     UsageSnapshot{Requests: 1, InputTokens: 4, OutputTokens: 1, CacheWriteTokens: 3, TotalTokens: 8},
		},
		{
			name:     "responses rejected outer cache addition does not erase the nested read",
			protocol: "responses",
			frames:   []string{`{"type":"response.failed","usage":{"input_tokens":100,"input_tokens_details":{"cache_write_tokens":95}},"response":{"usage":{"input_tokens":7,"output_tokens":1,"input_tokens_details":{"cached_tokens":3}},"error":{"code":"invalid_api_key","message":"Authentication failed"}}}`},
			want:     UsageSnapshot{Requests: 1, InputTokens: 4, OutputTokens: 1, CacheReadTokens: 3, TotalTokens: 8},
		},
		{
			name:     "chat keeps the first complete choice without borrowing cache writes",
			protocol: "chat",
			frames:   []string{`{"choices":[{"usage":{"prompt_tokens":7,"completion_tokens":1,"prompt_tokens_details":{"cached_tokens":3}}},{"usage":{"prompt_tokens":7,"prompt_tokens_details":{"cache_write_tokens":2}}}],"error":{"code":"invalid_api_key","message":"Authentication failed"}}`},
			want:     UsageSnapshot{Requests: 1, InputTokens: 4, OutputTokens: 1, CacheReadTokens: 3, TotalTokens: 8},
		},
		{
			name:     "chat keeps a complete cache write without borrowing a cached read",
			protocol: "chat",
			frames:   []string{`{"choices":[{"usage":{"prompt_tokens":100,"completion_tokens":1,"prompt_tokens_details":{"cache_write_tokens":95}}},{"usage":{"prompt_tokens":7,"prompt_tokens_details":{"cached_tokens":3}}}],"error":{"code":"invalid_api_key","message":"Authentication failed"}}`},
			want:     UsageSnapshot{Requests: 1, InputTokens: 5, OutputTokens: 1, CacheWriteTokens: 95, TotalTokens: 101},
		},
		{
			name:     "chat cache write tiers stay with their reported aggregate",
			protocol: "chat",
			frames:   []string{`{"choices":[{"usage":{"prompt_tokens":7,"completion_tokens":1,"cache_creation":{"ephemeral_5m_input_tokens":1}}},{"usage":{"prompt_tokens":100,"cache_creation":{"ephemeral_1h_input_tokens":95}}}],"error":{"code":"invalid_api_key","message":"Authentication failed"}}`},
			want:     UsageSnapshot{Requests: 1, InputTokens: 6, OutputTokens: 1, CacheWriteTokens: 1, TotalTokens: 8},
		},
		{
			name:     "chat directly inconsistent cache stays unverified",
			protocol: "chat",
			frames:   []string{`{"usage":{"prompt_tokens":7,"completion_tokens":1,"prompt_tokens_details":{"cached_tokens":30}},"error":{"code":"invalid_api_key","message":"Authentication failed"}}`},
			want:     UsageSnapshot{Requests: 1},
			invalid:  true,
		},
		{
			name:     "responses uses a self-contained terminal sample",
			protocol: "responses",
			frames:   []string{`{"type":"response.failed","usage":{"input_tokens":7,"input_tokens_details":{"cached_tokens":30}},"response":{"usage":{"input_tokens":100,"output_tokens":1},"error":{"code":"invalid_api_key","message":"Authentication failed"}}}`},
			want:     UsageSnapshot{Requests: 1, InputTokens: 100, OutputTokens: 1, TotalTokens: 101},
		},
		{
			name:           "chat picks one complete tiered cache write with its hour breakdown",
			protocol:       "chat",
			frames:         []string{`{"choices":[{"usage":{"prompt_tokens":100}},{"usage":{"prompt_tokens":7,"prompt_tokens_details":{"cached_tokens":3}}},{"usage":{"prompt_tokens":100,"completion_tokens":1,"cache_creation":{"ephemeral_5m_input_tokens":60,"ephemeral_1h_input_tokens":35}}}],"error":{"code":"invalid_api_key","message":"Authentication failed"}}`},
			want:           UsageSnapshot{Requests: 1, InputTokens: 5, OutputTokens: 1, CacheWriteTokens: 95, TotalTokens: 101},
			cacheWriteHour: 35,
		},
		{
			name:     "chat retains an earlier complete sample as reported",
			protocol: "chat",
			frames: []string{
				`{"usage":{"prompt_tokens":100,"completion_tokens":0,"prompt_tokens_details":{"cached_tokens":20}}}`,
				`{"usage":{"completion_tokens":1},"error":{"code":"invalid_api_key","message":"Authentication failed"}}`,
			},
			want: UsageSnapshot{Requests: 1, InputTokens: 80, CacheReadTokens: 20, TotalTokens: 100},
		},
		{
			name:     "chat confirmed zero input leaves no unverified earlier cache",
			protocol: "chat",
			frames: []string{
				`{"usage":{"prompt_tokens":100,"completion_tokens":0,"prompt_tokens_details":{"cached_tokens":20}}}`,
				`{"usage":{"prompt_tokens":0,"completion_tokens":1},"error":{"code":"invalid_api_key","message":"Authentication failed"}}`,
			},
			want: UsageSnapshot{Requests: 1, OutputTokens: 1, TotalTokens: 1},
		},
		{
			name:     "chat cannot revive inconsistent cache from an earlier frame",
			protocol: "chat",
			frames: []string{
				`{"usage":{"prompt_tokens":7,"prompt_tokens_details":{"cached_tokens":30}}}`,
				`{"usage":{"prompt_tokens":100,"completion_tokens":1},"error":{"code":"invalid_api_key","message":"Authentication failed"}}`,
			},
			want:    UsageSnapshot{Requests: 1, InputTokens: 100, OutputTokens: 1, TotalTokens: 101},
			invalid: true,
		},
		{
			name:     "chat skips an inconsistent earlier choice and reads one complete sample",
			protocol: "chat",
			frames:   []string{`{"choices":[{"usage":{"prompt_tokens":7,"completion_tokens":1,"prompt_tokens_details":{"cached_tokens":4,"cache_write_tokens":4}}},{"usage":{"prompt_tokens":7,"completion_tokens":1,"prompt_tokens_details":{"cached_tokens":3}}}],"error":{"code":"invalid_api_key","message":"Authentication failed"}}`},
			want:     UsageSnapshot{Requests: 1, InputTokens: 4, OutputTokens: 1, CacheReadTokens: 3, TotalTokens: 8},
			invalid:  true,
		},
		{
			name:     "legacy error frame keeps original merge",
			protocol: "messages",
			frames:   []string{`{"type":"message_start","message":{"usage":{"input_tokens":7,"output_tokens":1}},"usage":{"input_tokens":null,"output_tokens":null},"error":{"type":"authentication_error","message":"Authentication failed"}}`},
			want:     UsageSnapshot{Requests: 1},
			invalid:  true,
			legacy:   true,
		},
		{
			name:     "legacy chat keeps its existing streaming counters",
			protocol: "chat",
			frames: []string{
				`{"usage":{"prompt_tokens":7,"prompt_tokens_details":{"cached_tokens":30}}}`,
				`{"usage":{"prompt_tokens":100}}`,
				`{"usage":{"completion_tokens":1},"error":{"code":"invalid_api_key","message":"Authentication failed"}}`,
			},
			want:   UsageSnapshot{Requests: 1, InputTokens: 70, OutputTokens: 1, CacheReadTokens: 30, TotalTokens: 101},
			legacy: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tracker := &UsageTracker{}
			m := Metrics{Protocol: tc.protocol, Status: 200, StreamExpected: true, logicalErrors: !tc.legacy}
			body := strings.NewReader("data: " + strings.Join(tc.frames, "\n\ndata: ") + "\n\n")
			var err error
			if tc.protocol == "messages" {
				err = parseMessagesStream(body, &m, false, nil, "")
			} else {
				err = parseCompatibleEvents(body, tc.protocol, &m, true, nil, "")
			}
			if err == nil || !strings.Contains(err.Error(), "Authentication failed") {
				t.Fatalf("error frame did not preserve reason: %v", err)
			}
			m.Err = err.Error()
			m = finishUsage(m)
			(&Client{Usage: tracker}).recordMetrics(m)
			if got := tracker.Snapshot(); got != tc.want || m.StreamComplete || m.UsageInvalid != tc.invalid || m.CacheCreation1h != tc.cacheWriteHour {
				t.Errorf("usage=%+v, want %+v; completed=%t, invalid=%t, write1h=%d", got, tc.want, m.StreamComplete, m.UsageInvalid, m.CacheCreation1h)
			}
		})
	}
}

func TestLogicalRawChatRecordsOnlyOneObservedReportOnFailure(t *testing.T) {
	tracker := &UsageTracker{}
	requests := 0
	client := Client{BaseURL: "https://fixture.invalid", Usage: tracker, HTTP: &http.Client{
		Transport: logicalFixtureTransport(func(req *http.Request) (*http.Response, error) {
			requests++
			RecordLogicalAttempt(req.Context())
			body := "data: " + `{"usage":{"prompt_tokens":7,"prompt_tokens_details":{"cached_tokens":30}}}` + "\n\n" +
				"data: " + `{"usage":{"prompt_tokens":100}}` + "\n\n" +
				"data: " + `{"usage":{"completion_tokens":1},"error":{"code":"invalid_api_key","message":"Authentication failed"}}` + "\n\n"
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)),
				Header: http.Header{"Content-Type": {"text/event-stream"}}, Request: req}, nil
		}),
	}}
	ctx := WithLogicalRetryPolicy(t.Context(), 1)
	got, err := client.PostChatRaw(ctx, "/chat/completions", map[string]any{"stream": true}, 0)
	if err == nil || !strings.Contains(got.Err, "Authentication failed") ||
		requests != 1 || tracker.Snapshot() != (UsageSnapshot{Requests: 1}) {
		t.Fatalf("raw refusal or accounting changed: calls=%d, usage=%+v, reason=%q, error=%v", requests, tracker.Snapshot(), got.Err, err)
	}
}

func TestLogicalResponsesStillCompletesWithoutAnError(t *testing.T) {
	stream := "data: " + `{"type":"response.incomplete","response":{"status":"incomplete","error":null,"output":[{"content":[{"type":"output_text","text":"partial answer"}]}],"usage":{"input_tokens":7,"output_tokens":1}}}` + "\n\n"
	m := Metrics{Status: 200, StreamExpected: true, logicalErrors: true}
	err := parseCompatibleEvents(strings.NewReader(stream), "responses", &m, true, nil, "")
	if err != nil || !finishUsage(m).UsageKnown || !m.StreamComplete || m.StopReason != "max_tokens" || m.Answer != "partial answer" {
		t.Errorf("expected an ordinary truncated response, got %+v (%v)", m, err)
	}
}

func TestProjectedModelRejectionDistinguishesEmptyAndValidPayloads(t *testing.T) {
	for _, tc := range []struct {
		protocol, payload string
		reject            bool
	}{
		{"messages", `"data":null`, true},
		{"messages", `"data":{}`, true},
		{"messages", `"data":[]`, true},
		{"messages", `"data":{"result": [null,{},[]]}`, true},
		{"messages", `"data":{"request_id":"r1","trace_id":"tr1","model":"fixture","created":1733789900}`, true},
		{"messages", `"data":{"message":"model not found"}`, true},
		{"messages", `"data":{"result":{"answer":"gateway placeholder"}}`, true},
		{"chat", `"choices":[{"message":{"message":"model not found"}}]`, true},
		{"messages", `"data":"error placeholder"`, true},
		{"messages", `"content":[{"type":"text","text":""}]`, true},
		{"messages", `"content":[{"type":"tool_use","id":"tool_1","name":"","input":{}}]`, true},
		{"messages", `"content":"not a Messages block array"`, true},
		{"responses", `"output":[null,{}]`, true},
		{"responses", `"output":[{"type":"message","id":"msg_1","status":"completed","content":[]}]`, true},
		{"responses", `"output":[true]`, true},
		{"chat", `"choices":[{"index":0,"message":{}}]`, true},
		{"search", `"results":[]`, true},
		{"search", `"results":[{"rank":2,"site_name":"fixture","url":""}]`, true},
		{"messages", `"usage":{"input_tokens":1}`, true},
		{"count_tokens", `"input_tokens":0`, true},
		{"count_tokens", `"input_tokens":5`, false},
		{"messages", `"content":[{"type":"text","text":"OK"}]`, false},
		{"messages", `"content":[{"type":"tool_use","id":"tool_1","name":"get_status","input":{}}]`, false},
		{"chat", `"choices":[{"message":{"content":"OK"}}]`, false},
		{"chat", `"choices":[{"message":{"tool_calls":[{"type":"function","id":"call_1","function":{"name":"get_status","arguments":"{}"}}]}}]`, false},
		{"responses", `"output":[{"content":[{"type":"output_text","text":"OK"}]}]`, false},
		{"search", `"results":[{"title":"result","url":"https://fixture.invalid","snippet":"model information"}]`, false},
		{"chat", `"choices":[{"delta":{"content":"OK"}}]`, false},
		{"responses", `"type":"response.output_text.delta","delta":"OK"`, false},
		{"messages", `"type":"content_block_delta","delta":{"type":"text_delta","text":"OK"}`, false},
	} {
		t.Run(tc.payload, func(t *testing.T) {
			result := []byte(`{"code":"model_not_found",` + tc.payload + `}`)
			detail, present := projectRawAPIError(result, tc.protocol)
			if present != tc.reject || (UpstreamResponseError(200, result, "", tc.protocol) != nil) != tc.reject || detail.Code != "model_not_found" {
				t.Fatalf("payload classification: error present=%t, want %t, detail=%+v", present, tc.reject, detail)
			}
			if !tc.reject {
				for _, other := range []string{"messages", "chat", "responses", "search", "count_tokens"} {
					if other != tc.protocol && UpstreamResponseError(200, result, "", other) == nil {
						t.Errorf("the %s answer masked explicit rejection on %s", tc.protocol, other)
					}
				}
			}
		})
	}
}

func TestLogicalRawChatPreservesPermanentErrorDetail(t *testing.T) {
	for _, tc := range []struct {
		logical    bool
		body, want string
	}{
		{false, `{"detail":"model not found"}`, "HTTP 404"},
		{true, `{"detail":"model not found"}`, "model not found"},
		{false, "model not found", "HTTP 404"},
		{true, "model not found", "model not found"},
	} {
		ctx := t.Context()
		if tc.logical {
			ctx = WithLogicalRetryPolicy(ctx, 1)
		}
		calls := 0
		c := Client{BaseURL: "https://fixture.invalid", HTTP: &http.Client{Transport: logicalFixtureTransport(func(req *http.Request) (*http.Response, error) {
			calls++
			RecordLogicalAttempt(req.Context())
			return &http.Response{StatusCode: 404, Body: io.NopCloser(strings.NewReader(tc.body)), Header: make(http.Header), Request: req}, nil
		})}}
		result, err := c.PostChatRaw(ctx, "/chat/completions", map[string]any{}, 0)
		if calls != 1 || result.Status != 404 || err != nil || !strings.Contains(result.Err, tc.want) || (!tc.logical && result.Err != tc.want) {
			t.Errorf("logical=%t, calls=%d, result=%+v, err=%v, want detail %q", tc.logical, calls, result, err, tc.want)
		}
	}
}

func TestLogicalErrorDetailKeepsAConfirmedCauseThroughClipping(t *testing.T) {
	const key = "synthetic/key"
	message := "Permission denied by gateway policy. " + strings.Repeat("诊断", 180) + " invalid api key: synthetic/key"
	raw := apiErrorInner{Type: "invalid_request_error", Message: message}
	legacy := raw.detail(200, key)
	if strings.Contains(legacy, "invalid api key") {
		t.Fatalf("legacy detail unexpectedly contains the discarded suffix: %q", legacy)
	}
	for _, detail := range []string{raw.logicalDetail(200, key), UpstreamErrorDetail(raw.logicalDetail(1200, key), key)} {
		if !strings.Contains(detail, "invalid api key") || strings.Contains(detail, key) || !ConfirmedUpstreamRejection(403, detail) {
			t.Errorf("specific confirmation was lost, or sensitive input was exposed: %q", detail)
		}
	}
	generic := "Permission denied by gateway policy: max_tokens must be at least 32"
	if !RejectsCredentialsOrModel(generic) || ConfirmedUpstreamRejection(403, generic) {
		t.Fatal("the policy should stop repeating this request while allowing independent probes")
	}
}

func TestLogicalStreamKeepsRejectionsAndRetriesOnlyTemporaryFailures(t *testing.T) {
	for _, protocol := range []string{"anthropic", "chat", "openai", "raw-messages", "raw-chat"} {
		type streamCase struct {
			body, reason string
			want         int
		}
		testCases := []streamCase{
			{`{"code":"model_not_found","data":null}`, "model_not_found", 1},
			{`{"code":"model_access_denied"}`, "model_access_denied", 1},
			{`{"error":"model not found"}`, "model not found", 1},
			{`{"type":"error","code":"invalid_api_key","message":"fixture refusal"}`, "invalid_api_key", 1},
			{`{"error":{"type":"invalid_request_error","message":"` + strings.Repeat("诊断细节", 400) + ` invalid api key"}}`, "invalid api key", 1},
			{`{"type":"error","error":{"type":"overloaded_error","message":"fixture temporary"}}`, "fixture temporary", 2},
		}
		if protocol == "anthropic" || protocol == "raw-messages" {
			testCases = append(testCases,
				streamCase{`{"code":"model_not_found","content_block":false}`, "model_not_found", 1},
				streamCase{`{"type":"message_start","code":"model_not_found","message":[]}`, "model_not_found", 1},
			)
		} else {
			testCases = append(testCases,
				streamCase{`{"code":"model_not_found","choices":"invalid"}`, "model_not_found", 1},
				streamCase{`{"code":"model_not_found","choices":[{"delta":{"content":"OK"}}],"usage":[]}`, "model_not_found", 1},
			)
		}
		if protocol == "openai" {
			testCases = append(testCases,
				streamCase{`{"type":"response.failed","response":{"code":"model_not_found"}}`, "model_not_found", 1},
				streamCase{`{"type":"response.failed","usage":[],"response":{"error":{"code":"invalid_api_key","message":"fixture authentication refusal"}}}`, "fixture authentication refusal", 1},
				streamCase{`{"type":"response.failed","response":{"usage":[],"error":{"code":"invalid_api_key","message":"fixture authentication refusal"}}}`, "fixture authentication refusal", 1},
				streamCase{`{"type":"response.failed","message":"failed","response":{"error":{"code":"invalid_api_key","message":"fixture authentication refusal"}}}`, "fixture authentication refusal", 1},
				streamCase{`{"type":"response.failed","response":{"usage":[],"error":{"type":"overloaded_error","message":"fixture nested overload"}}}`, "fixture nested overload", 2},
			)
		}
		for _, tc := range testCases {
			t.Run(protocol+"/"+tc.reason, func(t *testing.T) {
				ctx := WithLogicalRetryPolicy(t.Context(), 1)
				calls := 0
				c := Client{BaseURL: "https://fixture.invalid", Mode: protocol, RetryDelay: 1,
					HTTP: &http.Client{Transport: logicalFixtureTransport(func(req *http.Request) (*http.Response, error) {
						calls++
						RecordLogicalAttempt(req.Context())
						return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("data: " + tc.body + "\n\n")),
							Header: http.Header{"Content-Type": []string{"text/event-stream"}}, Request: req}, nil
					})}}
				var reason string
				switch protocol {
				case "raw-messages":
					_, err := c.PostMessagesRaw(ctx, map[string]any{"stream": true}, "", 0)
					if err != nil {
						reason = err.Error()
					}
				case "raw-chat":
					_, err := c.PostChatRaw(ctx, "/chat/completions", map[string]any{"stream": true}, 0)
					if err != nil {
						reason = err.Error()
					}
				default:
					got, err := c.CallMessages(ctx, CallRequest{Model: "claude-fixture", Prompt: "fixture", MaxTokens: 32, Stream: true})
					if err != nil {
						t.Fatal(err)
					}
					reason = got.Err
				}
				if calls != tc.want || !strings.Contains(reason, tc.reason) {
					t.Errorf("requests=%d, want %d; reason=%q, want %q", calls, tc.want, reason, tc.reason)
				}
			})
		}
	}
}

func TestStrictLegacyDetailKeepsOnlyThePrimaryMessage(t *testing.T) {
	for _, tc := range []struct {
		logical bool
		want    string
	}{
		{false, "HTTP 422 invalid parameter"},
		{true, "HTTP 422 invalid_request_error (bad_request) invalid parameter；outer diagnostic；additional detail"},
	} {
		ctx := t.Context()
		if tc.logical {
			ctx = WithLogicalRetryPolicy(ctx, 1)
		}
		calls := 0
		c := Client{BaseURL: "https://fixture.invalid", UseV12ProbeRules: !tc.logical,
			HTTP: &http.Client{Transport: logicalFixtureTransport(func(req *http.Request) (*http.Response, error) {
				calls++
				RecordLogicalAttempt(req.Context())
				body := `{"type":"error","error":{"type":"invalid_request_error","code":"bad_request","message":"invalid parameter"},"message":"outer diagnostic","detail":"additional detail"}`
				return &http.Response{StatusCode: 422, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header), Request: req}, nil
			})}}
		got := c.strictStatus(ctx, strictSpec{name: "missing_max_tokens"}, 0).check
		if calls != 1 || got.Status != 422 || got.Pass || got.Skipped || got.Detail != tc.want {
			t.Errorf("logical=%t, calls=%d, check=%+v, want detail %q", tc.logical, calls, got, tc.want)
		}
	}
}

func TestLegacyMessagesKeepsTheOriginalErrorInputForRetryDecisions(t *testing.T) {
	for _, tc := range []struct {
		name, body, wantDetail, absent string
		status                         int
	}{
		{"primary error controls compatibility", `{"error":{"message":"bad value"},"message":"thinking not supported"}`, "bad value", "thinking not supported", 400},
		{"no model evidence added to a plain 404", `{"code":"model_not_found","message":"model not found"}`, "content missing", "model_not_found", 404},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			c := Client{BaseURL: "https://fixture.invalid", Mode: "anthropic", PreserveErrorReason: true, UseV12ProbeRules: true,
				HTTP: &http.Client{Transport: logicalFixtureTransport(func(req *http.Request) (*http.Response, error) {
					calls++
					return &http.Response{StatusCode: tc.status, Body: io.NopCloser(strings.NewReader(tc.body)), Header: make(http.Header), Request: req}, nil
				})}}
			result, err := c.CallMessages(t.Context(), CallRequest{Model: "claude-fixture", Prompt: "fixture", MaxTokens: 32, Thinking: &ThinkingConfig{Type: "adaptive"}})
			if err != nil || calls != 1 || !strings.Contains(result.Err, tc.wantDetail) || strings.Contains(result.Err, tc.absent) {
				t.Fatalf("legacy requests=%d, result error %q, HTTP error %v", calls, result.Err, err)
			}
		})
	}
}

func TestStrictBetaScoringKeepsThePrimaryErrorMessage(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		want       bool
	}{
		{"document link only in outer diagnostic", `{"error":{"message":"unknown beta flag"},"message":"See https://docs.anthropic.com/messages"}`, false},
		{"document link in primary evidence", `{"error":{"message":"See https://docs.anthropic.com/messages"},"message":"unknown beta flag"}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := Client{BaseURL: "https://fixture.invalid", HTTP: &http.Client{Transport: logicalFixtureTransport(func(req *http.Request) (*http.Response, error) {
				RecordLogicalAttempt(req.Context())
				return &http.Response{StatusCode: 400, Body: io.NopCloser(strings.NewReader(tc.body)), Header: make(http.Header), Request: req}, nil
			})}}
			for _, ctx := range []context.Context{t.Context(), WithLogicalRetryPolicy(t.Context(), 1)} {
				got := c.betaDocs(ctx, "claude-fixture", 0).check
				if got.Status != 400 || got.Skipped || got.Pass != tc.want {
					t.Fatalf("beta scoring changed when the outer diagnostic differs: %+v", got)
				}
			}
		})
	}
}

type logicalFixtureTransport func(*http.Request) (*http.Response, error)

func (f logicalFixtureTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestLogicalRawRequestsKeepIndependentAttempts(t *testing.T) {
	tests := []struct {
		name string
		path string
		code int
		want int
	}{
		{"messages temporary response", "messages", 503, 2},
		{"chat temporary response", "chat", 503, 2},
		{"strict transport failure", "strict", 429, 2},
		{"ordinary strict 404", "strict", 404, 1},
		{"count tokens 404", "count", 404, 2},
		{"expected malformed parameter refusal", "strict", 400, 1},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			client := Client{BaseURL: "https://fixture.invalid", HTTP: &http.Client{Transport: logicalFixtureTransport(func(req *http.Request) (*http.Response, error) {
				if !LogicalRequestAllowed(req.Context()) {
					t.Fatal("attempt beyond the logical limit reached transport")
				}
				RecordLogicalAttempt(req.Context())
				calls++
				return &http.Response{StatusCode: tc.code, Body: io.NopCloser(strings.NewReader("{\"error\":{\"message\":\"isolated response\"}}")), Header: make(http.Header), Request: req}, nil
			})}}
			ctx := WithLogicalRetryPolicy(t.Context(), 3)
			for i := 0; i < 2; i++ {
				switch tc.path {
				case "messages":
					_, _ = client.PostMessagesRaw(ctx, map[string]any{}, "", 0)
				case "chat":
					_, _ = client.PostChatRaw(ctx, "", map[string]any{}, 0)
				case "strict":
					_, _ = client.strictPost(ctx, map[string]any{}, "", 0)
				case "count":
					_ = client.countTokens(ctx, "claude-fixture", 0)
				}
				if calls != (i+1)*tc.want {
					t.Fatalf("after %d independent requests sent %d times, want %d", i+1, calls, (i+1)*tc.want)
				}
			}
		})
	}
}

func TestLogicalFallbackUsesSameProtocolAndRemovesRejectedOptions(t *testing.T) {
	for _, rejection := range []string{"tool_choice forced tool is unsupported", "adaptive thinking is unsupported"} {
		t.Run(rejection, func(t *testing.T) {
			var requests []map[string]json.RawMessage
			client := Client{BaseURL: "https://fixture.invalid", Mode: "auto", DefaultEffort: "medium", PreserveErrorReason: true, HTTP: &http.Client{Transport: logicalFixtureTransport(func(req *http.Request) (*http.Response, error) {
				if req.URL.Path != "/v1/messages" {
					t.Fatalf("compatibility fallback changed path: %s", req.URL.Path)
				}
				var body map[string]json.RawMessage
				if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
					t.Fatal(err)
				}
				requests = append(requests, body)
				RecordLogicalAttempt(req.Context())
				message := rejection
				code := 400
				if len(requests) == 2 {
					code = 503
					message = "second call unavailable"
				}
				result, _ := json.Marshal(map[string]any{"type": "error", "error": map[string]any{"message": message}})
				return &http.Response{StatusCode: code, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(string(result))), Request: req}, nil
			})}}
			req := CallRequest{Model: "claude-opus-5-5", Prompt: "test", MaxTokens: 32, Thinking: &ThinkingConfig{Type: "adaptive"}}
			if strings.Contains(rejection, "tool_choice") {
				req.Tools = []ToolDefinition{{Name: "fixture", Parameters: map[string]any{"type": "object"}}}
				req.ForceTool = "fixture"
			}
			ctx := WithLogicalRetryPolicy(t.Context(), 3)
			metrics, err := client.CallMessages(ctx, req)
			if err != nil || len(requests) != 2 || metrics.Attempts != 2 || !strings.Contains(metrics.Err, "second call unavailable") {
				t.Fatalf("fallback outcome: %d requests, %+v, %v", len(requests), metrics, err)
			}
			next := requests[1]
			if next["thinking"] != nil || strings.Contains(string(next["output_config"]), "effort") {
				t.Fatalf("second send retained adaptive thinking or effort: %v", next)
			}
			if req.ForceTool != "" && (next["tools"] == nil || strings.Contains(string(next["tool_choice"]), "\"type\":\"tool\"")) {
				t.Fatalf("second send lost tool definitions or kept the forced selector: %v", next)
			}
		})
	}
}

func TestLogicalBufferedReadRetainsConfirmedRejection(t *testing.T) {
	const key = "synthetic-interrupted-response-key"
	denial := `{"type":"error","error":{"type":"authentication_error","code":"invalid_api_key","message":"Authentication failed ` + key + `"}}`
	transient := `{"type":"error","error":{"type":"overloaded_error","message":"upstream busy"}}`
	incomplete := `{"type":"error","error":{"code":"invalid_api_key"`
	type reply struct {
		name, body        string
		temporary, legacy bool
	}
	for _, tc := range []reply{
		{name: "confirmed refusal", body: denial},
		{name: "temporary error", body: transient, temporary: true},
		{name: "incomplete error is not interpreted", body: incomplete, temporary: true},
		{name: "legacy read error", body: denial, legacy: true},
	} {
		for _, protocol := range []string{"chat", "messages"} {
			for _, stream := range []bool{true, false} {
				name := protocol + "/json/" + tc.name
				if stream {
					name = protocol + "/sse/" + tc.name
				}
				t.Run(name, func(t *testing.T) {
					body, contentType := tc.body, "application/json"
					if stream {
						body, contentType = "data: "+body+"\n\n", "text/event-stream"
					}
					ctx := t.Context()
					if !tc.legacy {
						ctx = WithLogicalRetryPolicy(ctx, 1)
					}
					var calls int
					tracker := &UsageTracker{}
					client := Client{BaseURL: "https://fixture.invalid", Key: key, Usage: tracker, RetryDelay: 1, HTTP: &http.Client{
						Transport: logicalFixtureTransport(func(req *http.Request) (*http.Response, error) {
							calls++
							RecordLogicalAttempt(req.Context())
							parts := io.MultiReader(strings.NewReader(body), iotest.ErrReader(io.ErrUnexpectedEOF))
							return &http.Response{StatusCode: 200, Body: io.NopCloser(parts), Header: http.Header{"Content-Type": {contentType}}, Request: req}, nil
						}),
					}}
					request := map[string]any{"stream": stream}
					var reason string
					var err error
					if protocol == "messages" {
						out, callErr := client.PostMessagesRaw(ctx, request, "", 0)
						reason, err = out.Err, callErr
					} else {
						out, callErr := client.PostChatRaw(ctx, "/chat/completions", request, 0)
						reason, err = out.Err, callErr
					}
					wantCalls := 1
					wantDenial := !tc.temporary && !tc.legacy
					if tc.temporary {
						wantCalls = 2
					}
					if calls != wantCalls || tracker.Snapshot() != (UsageSnapshot{Requests: wantCalls}) || err == nil ||
						strings.Contains(reason, "Authentication failed") != wantDenial || !strings.Contains(reason, "unexpected EOF") ||
						strings.Contains(reason, key) || strings.Contains(err.Error(), key) {
						t.Fatalf("requests=%d, usage=%+v, want %d; error=%v, reason=%q", calls, tracker.Snapshot(), wantCalls, err, reason)
					}
				})
			}
		}
	}
}
