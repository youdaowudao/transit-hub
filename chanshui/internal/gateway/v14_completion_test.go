package gateway

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestV14IncompleteResponsesClassification(t *testing.T) {
	for _, tc := range []struct {
		reason, stop, text string
		permanent          bool
	}{
		{"max_output_tokens", "max_tokens", "长度预算截断", false},
		{"content_filter", "content_filter", "内容过滤", true},
		{"other_reason", "incomplete", "other_reason", false},
		{"", "incomplete", "原因：未提供", false},
	} {
		for _, stream := range []bool{false, true} {
			t.Run(tc.reason+"/"+map[bool]string{true: "SSE", false: "JSON"}[stream], func(t *testing.T) {
				response := `{"output":[{"content":[{"type":"output_text","text":"partial"}]}],"usage":{"input_tokens":6,"output_tokens":3,"output_tokens_details":{"reasoning_tokens":0}},"incomplete_details":{"reason":"` + tc.reason + `"}`
				m := Metrics{Status: 200, logicalErrors: true, hubV14Completion: true}
				var err error
				if stream {
					// The incomplete event is authoritative even without nested status.
					err = parseCompatibleEvents(strings.NewReader("data: "+`{"type":"response.incomplete","response":`+response+"}}\n\n"), "responses", &m, true, nil, "")
				} else {
					err = parseCompatibleReply([]byte(response+`,"status":"incomplete"}`), "responses", &m, "", "")
				}
				if err != nil || m.StopReason != tc.stop {
					t.Fatalf("stop=%q err=%v", m.StopReason, err)
				}
				detail := RequiredAnswerError(m, 8192)
				if detail == nil || !strings.Contains(detail.Error(), tc.text) || !strings.Contains(detail.Error(), "允许输出8192 Token") || !strings.Contains(detail.Error(), "输出3、思考0") || isFinalRequestError(detail) != tc.permanent {
					t.Fatalf("detail=%v", detail)
				}
			})
		}
	}
}

type v14ClosedBody struct {
	io.Reader
	closed *bool
}

func (b v14ClosedBody) Close() error { *b.closed = true; return nil }

func TestV14Fixed429WaitAndRecovery(t *testing.T) {
	for _, raw := range []bool{false, true} {
		t.Run(map[bool]string{false: "typed", true: "raw"}[raw], func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var calls int
				var closed bool
				start := time.Now()
				client := Client{BaseURL: "https://fixture.invalid", Mode: "chat", HTTP: &http.Client{Transport: logicalFixtureTransport(func(req *http.Request) (*http.Response, error) {
					RecordLogicalAttempt(req.Context())
					calls++
					status := http.StatusTooManyRequests
					body := `{"error":{"message":"temporary request limit"}}`
					if calls == 2 {
						if elapsed := time.Since(start); elapsed != 30*time.Second || !closed {
							t.Fatalf("wait=%s closed=%t", elapsed, closed)
						}
						status = 200
						body = `{"choices":[{"message":{"content":"fixture answer"},"finish_reason":"stop"}],"usage":{"prompt_tokens":5,"completion_tokens":2}}`
					}
					return &http.Response{StatusCode: status, Header: make(http.Header), Body: v14ClosedBody{strings.NewReader(body), &closed}, Request: req}, nil
				})}}
				ctx := WithHubV14RetryPolicy(t.Context(), 3)
				if raw {
					m, err := client.PostChatRaw(ctx, "/chat/completions", map[string]any{"model": "fixture"}, 1)
					if err != nil || m.Status != 200 {
						t.Fatalf("raw result=%+v err=%v", m, err)
					}
				} else {
					m, err := client.CallMessages(ctx, CallRequest{Model: "fixture", Prompt: "question", MaxTokens: 32})
					if err != nil || m.Err != "" || m.Answer != "fixture answer" {
						t.Fatalf("typed result=%+v err=%v", m, err)
					}
				}
				if calls != 2 {
					t.Fatalf("calls=%d", calls)
				}
			})
		})
	}
}

func TestV14AttemptsAndFailureReasons(t *testing.T) {
	for _, tc := range []struct {
		name                    string
		firstError, secondError bool
		limit                   int
		expect                  int
	}{
		{"first success", false, false, 1, 1},
		{"recover after truncation", true, false, 1, 2},
		{"both fail", true, true, 1, 2},
		{"no retry", true, true, 0, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls int
			client := Client{BaseURL: "https://fixture.invalid", Mode: "chat", RetryDelay: time.Millisecond, HTTP: &http.Client{Transport: logicalFixtureTransport(func(req *http.Request) (*http.Response, error) {
				RecordLogicalAttempt(req.Context())
				calls++
				if calls == 2 && tc.secondError {
					return nil, errors.New("fixture-second-connection")
				}
				stop := "stop"
				if calls == 1 && tc.firstError {
					stop = "length"
				}
				body := `{"choices":[{"message":{"content":"fixture answer"},"finish_reason":"` + stop + `"}],"usage":{"prompt_tokens":5,"completion_tokens":2}}`
				return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
			})}}
			ctx := WithHubV14RetryPolicy(t.Context(), tc.limit)
			m, err := client.CallMessages(ctx, CallRequest{Model: "fixture", Prompt: "question", MaxTokens: 32, Validate: func(m Metrics) error { return RequiredAnswerError(m, 32) }})
			if calls != tc.expect || m.Attempts != tc.expect || err != nil {
				t.Fatalf("calls=%d attempts=%d err=%v", calls, m.Attempts, err)
			}
			if !tc.firstError || !tc.secondError {
				if m.Err != "" {
					t.Fatal(m.Err)
				}
			} else {
				if !strings.Contains(m.Err, "第1次") || !strings.Contains(m.Err, "允许输出32 Token") || !strings.Contains(m.Err, "思考未提供") {
					t.Fatal(m.Err)
				}
				want := "第2次："
				if tc.expect == 1 {
					want = "第2次未执行"
				}
				if !strings.Contains(m.Err, want) {
					t.Fatal(m.Err)
				}
				if tc.expect == 2 && !strings.Contains(m.Err, "fixture-second-connection") {
					t.Fatal(m.Err)
				}
			}
		})
	}
}

func TestV14RateLimitWaitCancelledOrBeyondDeadline(t *testing.T) {
	for _, cancelled := range []bool{false, true} {
		t.Run(map[bool]string{true: "cancelled", false: "remaining budget"}[cancelled], func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var ctx context.Context
				var cancel context.CancelFunc
				if cancelled {
					ctx, cancel = context.WithCancel(WithHubV14RetryPolicy(t.Context(), 1))
					go func() { time.Sleep(time.Second); cancel() }()
				} else {
					ctx, cancel = context.WithTimeout(WithHubV14RetryPolicy(t.Context(), 1), time.Second)
				}
				defer cancel()
				calls := 0
				m, err := RetryRawRequest(ctx, false, func(ctx context.Context) (string, int, error) {
					RecordLogicalAttempt(ctx)
					calls++
					return "limited", 429, nil
				}, func(s string) string { return s })
				if m != "limited" || calls != 1 || err == nil || !strings.Contains(err.Error(), "第2次未执行") {
					t.Fatalf("result=%q calls=%d err=%v", m, calls, err)
				}
			})
		})
	}
}

func TestV14RawCompatibilityAdmissionStopPreservesConcreteReason(t *testing.T) {
	ctx := WithLogicalRequest(WithHubV14RetryPolicy(t.Context(), 1))
	_, err := RetryRawRequest(ctx, false, func(ctx context.Context) (string, int, error) {
		RecordLogicalAttempt(ctx)
		return "first format rejected", 400, nil
	}, func(s string) string { return s })
	if err != nil {
		t.Fatal(err)
	}
	_, err = RetryRawRequest(ctx, false, func(context.Context) (string, int, error) {
		return "", 0, NoAutomaticRetry(errors.New("已达到本次16次上游尝试上限，未再发送请求"))
	})
	if LogicalRequestAttempts(ctx) != 1 || err == nil || !strings.Contains(err.Error(), "first format rejected") || !strings.Contains(err.Error(), "第2次未执行") || !strings.Contains(err.Error(), "16次上游尝试上限") || strings.Contains(err.Error(), "不符合自动补试条件") {
		t.Fatalf("actual stop reason lost: %v", err)
	}
}
