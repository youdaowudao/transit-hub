package gateway

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/iotest"
	"testing/synctest"
	"time"
)

const v15Answer = `{"choices":[{"message":{"content":"wrong answer"},"finish_reason":"stop"}]}`

func v15Client(send logicalFixtureTransport) Client {
	return Client{BaseURL: "https://fixture.invalid", Mode: "chat", Key: "fixture-hidden-key",
		UseV15ProbeRules: true, HTTP: &http.Client{Transport: send}}
}

func v15Reply(r *http.Request, status int, data string) *http.Response {
	RecordLogicalAttempt(r.Context())
	header := make(http.Header)
	if strings.HasPrefix(data, "data:") {
		header.Set("Content-Type", "text/event-stream")
	}
	return &http.Response{Request: r, StatusCode: status, Header: header, Body: io.NopCloser(strings.NewReader(data))}
}

func v15Send(ctx context.Context, c Client, raw bool) (int, string) {
	if raw {
		r, err := c.PostChatRaw(ctx, "/chat/completions", map[string]any{"stream": true}, 1)
		if err != nil {
			return r.Status, err.Error()
		}
		return r.Status, r.Err
	}
	m, err := c.CallMessages(ctx, CallRequest{Stream: true, MaxTokens: 32, TimeoutSeconds: 1,
		Validate: func(m Metrics) error { return RequiredAnswerError(m, 32) }})
	if err != nil {
		return m.Status, err.Error()
	}
	return m.Status, m.Err
}

func TestHubV15BudgetSuccessAndFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for _, raw := range []bool{false, true} {
			for retries, budget := range []int{2, 2, 3, 4} {
				for success := 0; success <= budget; success++ {
					calls, waits := 0, 0
					c := v15Client(func(r *http.Request) (*http.Response, error) {
						calls++
						if calls == success {
							return v15Reply(r, 200, v15Answer), nil
						}
						return v15Reply(r, 400, fmt.Sprintf(`{"error":{"type":"upstream_error","message":"fault-%d fixture-hidden-key"}}`, calls)), nil
					})
					ctx := WithHubV15RetryPolicy(t.Context(), retries, func(_ int64, _ bool) { waits++ })
					code, detail := v15Send(ctx, c, raw)
					if success != 0 {
						if code != 200 || detail != "" || calls != success || waits != success-1 {
							t.Fatal(raw, retries, success, code, detail, calls, waits)
						}
						continue
					}
					if code != 400 || calls != budget || waits != budget-1 || strings.Contains(detail, c.Key) {
						t.Fatal(raw, retries, code, calls, waits, detail)
					}
					for i := 1; i <= budget; i++ {
						if strings.Count(detail, fmt.Sprintf("第%d次", i)) != 1 || !strings.Contains(detail, fmt.Sprintf("fault-%d", i)) {
							t.Fatal(detail)
						}
					}
				}
			}
		}
	})
}

func TestHubV15RetryCauseAndWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for _, raw := range []bool{false, true} {
			var calls, waits int
			var closed bool
			var due int64
			var limited bool
			var slow, normal int
			c := v15Client(func(r *http.Request) (*http.Response, error) {
				if due != 0 && time.Now().UnixMilli() != due {
					t.Fatalf("resend at %d, expected %d", time.Now().UnixMilli(), due)
				}
				calls++
				status, data := 200, v15Answer
				limited = false
				switch {
				case calls%2 == 0:
				case calls <= 27:
					limited = true
					data = "data: " + `{"type":"response.failed","response":{"error":{"type":"rate_limit_error","message":"denied"}}}` + "\n\n"
				case calls <= 33:
					limited, status, data = true, 429, "busy"
				case calls <= 37:
					status, data = 524, "read timeout"
				default:
					t.Fatal("extra request", calls)
				}
				next := v15Reply(r, status, data)
				closed = false
				next.Body = v14ClosedBody{strings.NewReader(data), &closed}
				return next, nil
			})
			ctx := WithHubV15RetryPolicy(t.Context(), 0, func(until int64, got bool) {
				base := int64(5000)
				if got {
					base = 30000
					slow++
				} else {
					normal++
				}
				if delta := until - time.Now().UnixMilli(); delta < base || delta > base+1000 || got != limited || !closed {
					t.Fatalf("raw=%t call=%d delta=%d limited=%t closed=%t", raw, calls, delta, got, closed)
				}
				due = until
				waits++
			})
			for range 19 {
				if code, detail := v15Send(ctx, c, raw); code != 200 || detail != "" {
					t.Fatal(code, detail)
				}
			}
			if slow != 17 || normal != 2 || waits != 19 || calls != 38 {
				t.Fatal(slow, normal, waits, calls)
			}
		}
	})
}

func TestHubV15PerAttemptLimitClassification(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for _, raw := range []bool{false, true} {
			for _, reason := range []string{`"type":"rate_limit"`, `"code":"rate_limit_exceeded"`, `"code":"too_many_requests"`, `"message":"Too Many Requests"`, `"message":"refused rate_limit_error now"`} {
				var calls int
				var waits []bool
				c := v15Client(func(r *http.Request) (*http.Response, error) {
					calls++
					switch calls {
					case 1:
						return v15Reply(r, 200, `{"error":{`+reason+`}}`), nil
					case 2:
						return v15Reply(r, 400, `{"error":{"message":"not_rate_limit_exceeded_text"}}`), nil
					case 3:
						reply := v15Reply(r, 200, "")
						reply.Body = io.NopCloser(io.MultiReader(strings.NewReader(`{"response":{"error":{`+reason+`}}}`), iotest.ErrReader(io.ErrUnexpectedEOF)))
						return reply, nil
					default:
						return v15Reply(r, 200, `{"choices":[{"message":{"content":"rate_limit_exceeded"},"finish_reason":"stop"}]}`), nil
					}
				})
				ctx := WithHubV15RetryPolicy(t.Context(), 3, func(_ int64, limited bool) { waits = append(waits, limited) })
				status, detail := v15Send(ctx, c, raw)
				if calls != 4 || status != 200 || detail != "" || fmt.Sprint(waits) != "[true false true]" {
					t.Fatal(raw, reason, calls, status, detail, waits)
				}
			}
		}
	})
}

func TestHubV15FailuresAndHardStops(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for _, raw := range []bool{false, true} {
			for _, reason := range []string{"401", "403", "404", "422", "503", "network", "timeout", "refusal", "truncated", "empty", "stream", "private", "client", "read limit", "admission", "admission retry", "remaining", "cancel"} {
				if raw && (reason == "empty" || reason == "refusal" || reason == "truncated") {
					continue
				}
				calls, waits, want := 0, 0, 2
				timeout, cancel := context.WithCancel(t.Context())
				if reason == "remaining" {
					timeout, cancel = context.WithTimeout(timeout, 5*time.Second)
				}
				ctx := WithHubV15RetryPolicy(timeout, 1, func(_ int64, limited bool) {
					waits++
					if reason == "cancel" {
						cancel()
					}
				})
				c := v15Client(func(r *http.Request) (*http.Response, error) {
					calls++
					switch reason {
					case "network":
						RecordLogicalAttempt(r.Context())
						return nil, errors.New("connection lost")
					case "timeout":
						RecordLogicalAttempt(r.Context())
						<-r.Context().Done()
						return nil, r.Context().Err()
					case "stream":
						return v15Reply(r, 200, "data: "+v15Answer+"\n\n"), nil
					case "refusal", "truncated", "empty":
						finish := map[string]string{"refusal": "refusal", "truncated": "length", "empty": "stop"}[reason]
						return v15Reply(r, 200, `{"choices":[{"message":{"content":""},"finish_reason":"`+finish+`"}]}`), nil
					case "private":
						want = 1
						RecordLogicalAttempt(r.Context())
						return nil, NoAutomaticRetry(errors.New("private host"))
					case "read limit":
						want = 1
						reply := v15Reply(r, 200, "")
						reply.Body = io.NopCloser(iotest.ErrReader(NoAutomaticRetry(errors.New("8MiB"))))
						return reply, nil
					case "client":
						want = 1
						return v15Reply(r, 400, `{"error":{"message":"restricted to codex"}}`), nil
					case "admission", "admission retry":
						want = 1
						if reason == "admission retry" {
							want = 2
							if calls == 1 {
								return v15Reply(r, 401, "denied"), nil
							}
						}
						return nil, NoAutomaticRetry(errors.New("storage refusal"))
					case "cancel", "remaining":
						want = 1
						return v15Reply(r, 401, "denied"), nil
					default:
						var status int
						fmt.Sscan(reason, &status)
						return v15Reply(r, status, `{"error":{"message":"invalid api key"}}`), nil
					}
				})
				_, detail := v15Send(ctx, c, raw)
				cancel()
				expectedWaits := want - 1
				if reason == "cancel" {
					expectedWaits = 1
				}
				if calls != want || detail == "" || waits != expectedWaits || strings.Contains(reason, "admission") && (!strings.Contains(detail, "storage refusal") || strings.Contains(detail, "第2次")) {
					t.Fatalf("case=%s raw=%v calls=%d waits=%d detail=%s", reason, raw, calls, waits, detail)
				}
			}
		}
	})
}

func TestHubV15PlainAndStrictnessFallbacks(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for _, kind := range []string{"plain", "random signature", "count_tokens", "strict failure", "strict rejection", "accepted"} {
			calls, waits := 0, 0
			ctx := WithLogicalRequest(WithHubV15RetryPolicy(t.Context(), 3, func(_ int64, _ bool) { waits++ }))
			c := v15Client(func(r *http.Request) (*http.Response, error) {
				calls++
				body, _ := io.ReadAll(r.Body)
				switch kind {
				case "plain":
					if calls == 1 {
						return v15Reply(r, 200, `{"choices":[{"message":{"content":""}}]}`), nil
					}
					if calls == 4 {
						return v15Reply(r, 200, v15Answer), nil
					}
				case "random signature":
					if strings.Contains(string(body), "adaptive") != (calls == 1) {
						t.Fatal(string(body))
					}
					if calls == 1 {
						return v15Reply(r, 400, `{"error":{"message":"adaptive not supported"}}`), nil
					}
					if calls == 4 {
						return v15Reply(r, 422, `{"error":{"message":"invalid signature"}}`), nil
					}
				case "count_tokens":
					if calls == 2 {
						return v15Reply(r, 200, `{"type":"rate_limit_error","message":"busy"}`), nil
					}
					if calls == 4 {
						return v15Reply(r, 200, `{"input_tokens":15}`), nil
					}
					if calls == 3 {
						return v15Reply(r, 200, "{"), nil
					}
					return v15Reply(r, 404, "not found"), nil
				case "strict rejection":
					return v15Reply(r, 400, `{"error":{"message":"invalid temperature"}}`), nil
				case "accepted":
					return v15Reply(r, 200, `{"content":[]}`), nil
				}
				return v15Reply(r, 400, `{"error":{"type":"upstream_error","message":"Upstream request failed"}}`), nil
			})
			want := 4
			switch kind {
			case "plain":
				if _, err := c.CallMessages(ctx, CallRequest{Validate: func(Metrics) error { return ErrPlainAnswerRequired }}); !errors.Is(err, ErrPlainAnswerRequired) {
					t.Fatal(err)
				}
				if status, detail := v15Send(ctx, c, false); status != 200 || detail != "" {
					t.Fatal(status, detail)
				}
			case "random signature":
				if got := c.randomThinkingSig(ctx, "claude", 1).check; !got.Pass {
					t.Fatal(got)
				}
			case "count_tokens":
				if got := c.countTokens(ctx, "claude", 1).check; !got.Pass {
					t.Fatal(got)
				}
			default:
				if kind != "strict failure" {
					want = 1
				}
				if got := c.temperatureRange(ctx, "claude", 1).check; got.Pass != (kind == "strict rejection") || got.Skipped != (kind == "strict failure") {
					t.Fatal(got)
				}
			}
			if calls != want || waits != want-1 {
				t.Fatal(kind, calls, waits)
			}
		}
	})
}

func TestHubV15LimitsAndMixedDelivery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for _, raw := range []bool{false, true} {
			for _, kind := range []string{"limit", "messages", "responses"} {
				calls, waits := 0, 0
				ctx := WithHubV15RetryPolicy(t.Context(), 3, func(_ int64, limited bool) {
					waits++
					if !limited {
						t.Fatal("missing limit reason", kind, raw)
					}
				})
				c := v15Client(func(r *http.Request) (*http.Response, error) {
					calls++
					switch kind {
					case "limit":
						response := v15Reply(r, 200, "")
						response.Body = io.NopCloser(iotest.ErrReader(errResponseLimit))
						return response, nil
					case "messages":
						if calls == 1 {
							return v15Reply(r, 200, "data: "+`{"type":"error","error":{"code":"rate_limit_error"}}`+"\n\n"), nil
						}
						return v15Reply(r, 200, `{"content":[{"type":"text","text":"answer"}],"stop_reason":"end_turn"}`), nil
					default:
						if calls == 1 {
							return v15Reply(r, 200, "data: "+`{"type":"error","response":{"error":{"code":"rate_limit_exceeded"}}}`+"\n\n"), nil
						}
						return v15Reply(r, 200, `{"output":[{"type":"message","content":[{"type":"output_text","text":"answer"}]}],"status":"completed"}`), nil
					}
				})
				switch kind {
				case "limit":
					_, detail := v15Send(ctx, c, raw)
					if calls != 1 || waits != 0 || !strings.Contains(detail, "8MiB") {
						t.Fatal(raw, calls, waits, detail)
					}
					continue
				case "messages":
					c.Mode = "anthropic"
				case "responses":
					c.Mode = "openai"
				}
				if !raw {
					if status, detail := v15Send(ctx, c, false); status != 200 || detail != "" {
						t.Fatal(kind, status, detail)
					}
				} else if kind == "messages" {
					if res, err := c.PostMessagesRaw(ctx, map[string]any{"stream": true}, "", 1); err != nil || res.Status != 200 {
						t.Fatal(kind, res, err)
					}
				} else {
					if res, err := c.PostChatRaw(ctx, "/responses", map[string]any{"stream": true}, 1); err != nil || res.Status != 200 {
						t.Fatal(kind, res, err)
					}
				}
				if calls != 2 || waits != 1 {
					t.Fatal(kind, calls, waits)
				}
			}
		}
	})
}
