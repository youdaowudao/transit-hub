package astravideo

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/kiss-kedaya/chanshui/internal/gateway"
)

func TestInvalidToolCallsNeverSendPartialResults(t *testing.T) {
	for name, change := range map[string]obj{
		"unknown tool": {"type": "function_call"}, "not complete": {"status": "in_progress"},
		"server": {"execution": "server"}, "wrong reference": {"video_id": "another"}, "file": {"file_id": "/private/hidden"},
		"malformed compression": {"compression": obj{"unexpected": "data"}},
		"missing ID":            {"call_id": ""}, "duplicate": {"call_id": "first"}, "no modes": {"modalities": []string{}},
		"unknown mode": {"modalities": []string{"frames", "text"}}, "missing fps": {"frames": obj{}},
		"audio with frames": {"modalities": []string{"audio"}}, "missing frames": {"frames": nil},
		"negative start": {"start_seconds": -1}, "before start": {"start_seconds": 1, "end_seconds": 0.5},
		"past end": {"start_seconds": 8, "end_seconds": 12}, "missing start": {"start_seconds": nil}, "short sound": {"end_seconds": 299.0 / 24000},
		"bad fps": {"frames": obj{"fps": -1}}, "bad size": {"frames": obj{"fps": 1, "size": obj{"width": 0, "height": 1}}},
		"unsafe crop":           {"frames": obj{"fps": 1, "crop": obj{"x": math.MaxInt, "y": 1, "width": 2, "height": 2}}},
		"no metadata execution": {"type": "video_metadata_call"}, "injected ID": {"file_id": "ignored", "execution": "client"},
	} {
		t.Run(name, func(t *testing.T) {
			requests := 0
			g := client(t, func(id string, input []obj, raw []byte) *http.Response {
				requests++
				if requests > 1 {
					t.Fatal("returned media for invalid group")
				}
				c := full(id, "second")
				for k, v := range change {
					c[k] = v
				}
				return reply(false, full(id, "first"), c)
			})
			a, e, err := run(t.Context(), g, Generate(0))
			if requests != 1 || a != "" || err == nil || e.Read != "unknown" || e.Joint != "unknown" || len(e.Reads) == 0 || e.Reads[0].State != "requested" || e.Reads[0].Frames != nil || strings.Contains(err.Error(), "/private") {
				t.Fatalf("%+v, %v", e, err)
			}
		})
	}
}

func TestIncompleteResponseNeverConfirms(t *testing.T) {
	for _, budget := range []int{128, 8192, 16384} {
		for _, stream := range []bool{false, true} {
			for _, reason := range []string{"max_output_tokens", "content_filter", ""} {
				t.Run(fmt.Sprintf("%d/%t/%s", budget, stream, reason), func(t *testing.T) {
					n := 0
					g := client(t, func(id string, input []obj, raw []byte) *http.Response {
						if !bytes.Contains(raw, []byte(fmt.Sprintf(`"max_output_tokens":%d`, budget))) {
							t.Fatal("lost budget")
						}
						n++
						if n == 1 {
							return reply(!stream, full(id, "call1"))
						}
						if n > 2 {
							t.Fatal("retried incomplete response or executed partial tool")
						}
						body, _ := json.Marshal(obj{"status": "incomplete", "incomplete_details": obj{"reason": reason}, "output": []obj{message("72 19 38 46"), full(id, "call2")}, "usage": obj{"input_tokens": 11, "output_tokens": 3}})
						if stream {
							return responseBody(200, "text/event-stream", "data: {\"type\":\"response.incomplete\",\"response\":"+string(body)+"}\n\n")
						}
						return responseBody(200, "application/json", string(body))
					})
					a, e, err := Run(gateway.WithHubV14RetryPolicy(t.Context(), 1), g, "gpt-6.3-astra", Generate(0), 30, budget, 128)
					if err == nil || n != 2 || a != "" || e.Read != "unknown" || e.Joint != "unknown" || e.Reads[0].State != "sent" || g.Usage.Snapshot().TotalTokens != 39 {
						t.Fatalf("incomplete %q, %+v, %v, %+v", a, e, err, g.Usage.Snapshot())
					}
					if limited := reason == "max_output_tokens"; strings.Contains(err.Error(), fmt.Sprintf("本轮达到 %d Token 上限", budget)) != limited || strings.Contains(err.Error(), "核对输出预算") != limited || reason == "content_filter" && !strings.Contains(err.Error(), "内容过滤") {
						t.Fatal(err)
					}
				})
			}
		}
	}
}

func TestFailedEnvelopeAndRefusals(t *testing.T) {
	for _, tc := range []struct {
		name, body, want, reason string
		code                     int
	}{
		{"missing end", "data: {\"type\":\"response.output_text.delta\",\"delta\":\"72 19 38 46\"}\n\ndata: [DONE]\n\n", "unknown", "缺少", 200},
		{"nested error", `{"status":"completed","output":[{"type":"message"}],"error":{"message":"account suspended"}}`, "unknown", "account suspended", 200},
		{"unsupported", `{"error":{"message":"Tool video_read is not supported here"}}`, "unsupported", "video_read", 400},
		{"reference", `{"error":{"type":"invalid_request_error","message":"unsupported input_video_reference"}}`, "unsupported", "input_video_reference", 200},
		{"denied", `{"error":{"message":"only paid accounts allowed"}}`, "unknown", "paid accounts", 403},
		{"gate error", `{"error":{"message":"gateway unavailable: unknown video_read response format"}}`, "unknown", "gateway unavailable", 503},
		{"wrong parameter", `{"error":{"message":"unknown video_read_call call_id"}}`, "unknown", "unknown video_read_call", 400},
		{"refusal", `{"status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"refusal","refusal":"restricted"}]}]}`, "unknown", "restricted", 200},
		{"unstructured", `{"status":"completed","output":[null]}`, "unknown", "输出", 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n := 0
			g := client(t, func(id string, input []obj, raw []byte) *http.Response {
				n++
				if n == 1 {
					return reply(false, full(id, "call1"))
				}
				return responseBody(tc.code, "application/json", tc.body)
			})
			a, e, err := run(t.Context(), g, Generate(0))
			if n != 2 || err == nil || a != "" || e.Read != tc.want || e.Joint != "unknown" || !strings.Contains(err.Error(), tc.reason) || e.Reads[0].State != "sent" {
				t.Fatalf("state=%s answer=%q err=%v", e.Read, a, err)
			}
		})
	}
}

func TestRetryOnlyCurrentRequest(t *testing.T) {
	var pending []byte
	n := 0
	g := client(t, func(id string, input []obj, raw []byte) *http.Response {
		n++
		switch n {
		case 1:
			return reply(false, full(id, "call1"))
		case 2:
			pending = raw
			return responseBody(503, "application/json", `{"error":{"message":"temporarily busy"}}`)
		case 3:
			if !bytes.Equal(raw, pending) {
				t.Fatal("changed retry payload")
			}
			return reply(true, metadata(id))
		case 4:
			return reply(false, full(id, "call1"))
		default:
			t.Fatal("reused an earlier call ID")
			return nil
		}
	})
	_, e, err := Run(gateway.WithHubV14RetryPolicy(t.Context(), 1), g, "gpt-6.3-astra", Generate(0), 30, 128, 128)
	if err == nil || !strings.Contains(err.Error(), "重复") || n != 4 || e.Read != "pass" || e.Joint != "unknown" || e.Reads[0].State != "confirmed" || g.Usage.Snapshot().KnownRequests != 3 || g.Usage.Snapshot().Requests != 4 {
		t.Fatal(e, err, g.Usage.Snapshot())
	}
}

func TestStopAndResourceFailures(t *testing.T) {
	for _, name := range []string{"oversized dimensions", "huge fps", "oversized response", "cancelled", "no admission", "time limit", "timeout"} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			g := client(t, func(id string, input []obj, raw []byte) *http.Response {
				c := full(id, "requested")
				switch name {
				case "oversized dimensions":
					c["frames"] = obj{"fps": 1, "size": obj{"width": math.MaxInt, "height": math.MaxInt}}
				case "huge fps":
					c["frames"] = obj{"fps": 1e300}
				case "oversized response":
					return responseBody(200, "application/json", strings.Repeat(" ", 8<<20+1))
				case "cancelled":
					cancel()
				}
				if len(input) != 1 {
					t.Fatal("request after limit")
				}
				return reply(false, c)
			})
			if name == "time limit" {
				expired, stop := context.WithDeadline(ctx, time.Now().Add(-time.Second))
				defer stop()
				ctx = expired
			}
			if name == "no admission" || name == "timeout" {
				prev := g.HTTP.Transport
				first := true
				g.HTTP.Transport = mockTransport(func(r *http.Request) (*http.Response, error) {
					if first {
						first = false
						return prev.RoundTrip(r)
					}
					if name == "timeout" {
						gateway.RecordLogicalAttempt(r.Context())
						return nil, context.DeadlineExceeded
					}
					return nil, gateway.NoAutomaticRetry(errors.New("未发起请求"))
				})
			}
			_, e, err := run(ctx, g, Generate(0))
			if err == nil || e.Read != "unknown" || e.Joint != "unknown" {
				t.Fatal(e, err)
			}
			reason := map[string]string{"oversized dimensions": "内存", "huge fps": "内存", "oversized response": "8MiB", "cancelled": "已取消", "time limit": "总时限", "no admission": "未发起请求", "timeout": "等待超过 30 秒"}[name]
			if name == "no admission" && (e.Reads[0].State != "requested" || len(e.Reads[0].Frames) > 0 || e.Reads[0].AudioStart != nil) {
				t.Fatal("recorded media that was never sent")
			}
			if name == "timeout" && e.Reads[0].State != "sent" {
				t.Fatal("missed admitted attempt")
			}
			if !strings.Contains(err.Error(), reason) {
				t.Fatal(err)
			}
		})
	}
}

func TestDiagnosticPrivacy(t *testing.T) {
	ch := Generate(0)
	const secret = "synthetic-key"
	for _, entry := range []string{
		"synthetic-key", `synthetic\u002dkey`, "data:image/jpeg;base64,hiddenbytes", "data:audio/wav;base64,hiddenbytes", "https://private.invalid/hiddenbytes",
		"path=/home/ss/hiddenbytes", `C:\Users\hiddenbytes`, "Authorization: Bearer hiddenbytes", "Cookie: test=hiddenbytes", "api_key=hiddenbytes",
		"Token hiddenbytes", "sk-hiddenbytes", "request_body={\"text\":\"hiddenbytes\"}", "encrypted_content: hiddenbytes", "reasoning: hiddenbytes", strings.Repeat("hiddenbytes", 10),
	} {
		for _, where := range []string{"reply", "error", "gate"} {
			n := 0
			var observer, videoID string
			g := client(t, func(id string, input []obj, raw []byte) *http.Response {
				n++
				videoID = id
				if n == 1 {
					return reply(false, obj{"type": "reasoning", "encrypted_content": "temporary-private-reason", "summary": []obj{{"type": "summary_text", "text": "private-thought"}}}, full(id, "temporary-private-call"))
				}
				text := "specific cause " + entry + " " + id + " temporary-private-reason temporary-private-call private-thought"
				switch where {
				case "gate":
					return reply(true, message("Codex CLI only. "+text))
				case "error":
					body, _ := json.Marshal(obj{"error": obj{"message": text}})
					return responseBody(400, "application/json", string(body))
				default:
					return reply(false, message(text))
				}
			})
			g.AfterCall = func(_ context.Context, _ gateway.CallRequest, m gateway.Metrics, err error) error {
				observer = m.Err + err.Error()
				return nil
			}
			answer, e, err := run(t.Context(), g, ch)
			raw, _ := json.Marshal(e)
			diagnostic := fmt.Sprint(err) + answer + observer + string(raw)
			if err == nil || n != 2 || e.Joint != "unknown" || where == "gate" && !gateway.IsCodexClientGateText(observer) || !strings.Contains(diagnostic, "specific cause") {
				t.Fatalf("failed to keep safe cause for %s", where)
			}
			for _, leak := range []string{"hiddenbytes", secret, videoID, "temporary-private", "private-thought", "private.invalid", "base64,", "/home/ss", "synthetic\\u002dkey"} {
				if strings.Contains(diagnostic, leak) {
					t.Fatalf("%s leaked %q from %q", where, leak, entry)
				}
			}
		}
	}
}

func TestPreserveLongAnswerAndNoArtificialMediaCaps(t *testing.T) {
	ch := Generate(0)
	n := 0
	text := strings.Repeat(" ", 320) + ch.Expected
	g := client(t, func(id string, input []obj, raw []byte) *http.Response {
		n++
		if n == 1 {
			calls := make([]obj, 9)
			for i := range calls {
				calls[i] = full(id, fmt.Sprint(i))
			}
			calls[0]["frames"] = obj{"fps": 1, "size": obj{"width": 2304, "height": 1600}}
			calls[0]["end_seconds"] = 1
			return reply(false, calls...)
		}
		if n != 2 || len(input) != 19 || len(raw) <= 4<<20 || bytes.Count(raw, []byte("audio/wav")) != 9 || bytes.Count(raw, []byte("image/jpeg")) != 65 {
			t.Fatal("media artificially limited")
		}
		return reply(false, obj{"type": "reasoning", "summary": []obj{{"type": "summary_text", "text": ch.Expected}}}, message(text))
	})
	answer, e, err := run(t.Context(), g, ch)
	if n != 2 || err != nil || e.Read != "pass" || e.Joint != "pass" || answer != text {
		t.Fatalf("long answer was changed or evidence incomplete: %q %s %s %v", answer, e.Read, e.Joint, err)
	}
}

func TestClientRestrictionAfterBodyEcho(t *testing.T) {
	for _, gate := range []string{"Codex CLI only", "Claude Code only"} {
		observed := false
		g := client(t, func(id string, input []obj, raw []byte) *http.Response {
			body, _ := json.Marshal(obj{"error": obj{"message": "request_body={\"hiddenbytes\":1}; " + gate}})
			return responseBody(403, "application/json", string(body))
		})
		g.AfterCall = func(_ context.Context, _ gateway.CallRequest, m gateway.Metrics, err error) error {
			observed = (gateway.IsCodexClientGateText(m.Err) || gateway.IsClaudeCodeClientGateText(m.Err)) && !strings.Contains(m.Err, "hiddenbytes")
			return nil
		}
		_, e, err := run(t.Context(), g, Generate(0))
		if err == nil || e.Read != "unknown" || !observed || strings.Contains(err.Error(), "hiddenbytes") {
			t.Fatal("client restriction was lost or exposed the echoed body")
		}
	}
}

func TestRoundRetryAndLimits(t *testing.T) {
	for _, kind := range []string{"temporary timeout", "exhausted", "rate-limited"} {
		t.Run(kind, func(t *testing.T) {
			count := 0
			ch := Generate(0)
			g := client(t, func(id string, input []obj, raw []byte) *http.Response {
				if len(input) == 1 {
					return reply(false, full(id, "read-it"))
				}
				return reply(false, message(ch.Expected))
			})
			prev := g.HTTP.Transport
			g.HTTP.Transport = mockTransport(func(r *http.Request) (*http.Response, error) {
				count++
				if count == 1 || count == 3 && kind == "temporary timeout" {
					return prev.RoundTrip(r)
				}
				if count > 3 {
					t.Fatal("too many attempts")
				}
				gateway.RecordLogicalAttempt(r.Context())
				if kind == "rate-limited" {
					return responseBody(429, "application/json", `{"error":{"message":"too many requests"}}`), nil
				}
				return nil, context.DeadlineExceeded
			})
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			_, e, err := Run(gateway.WithHubV14RetryPolicy(ctx, 1), g, "gpt-6.3-astra", ch, 30, 8192, 128)
			if kind == "rate-limited" {
				if err == nil || count != 2 || e.Read != "unknown" || !strings.Contains(err.Error(), "不足30秒") {
					t.Fatal(count, e, err)
				}
				return
			}
			wantPass := kind == "temporary timeout"
			if count != 3 || (err == nil) != wantPass || (e.Joint == "pass") != wantPass || (e.Read == "pass") != wantPass {
				t.Fatal(count, e, err)
			}
		})
	}
}
