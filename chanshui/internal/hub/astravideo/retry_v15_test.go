package astravideo

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/kiss-kedaya/chanshui/internal/gateway"
)

func TestV15VideoRetriesSameRoundWithoutCommittingPartialInstructions(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ch := Generate(0)
		var sends int
		var initial, replay []byte
		g := client(t, func(id string, input []obj, raw []byte) *http.Response {
			sends++
			switch sends {
			case 1:
				initial = raw
				return reply(false, full(id, "same-call"), obj{"type": "function_call"})
			case 2:
				if !bytes.Equal(initial, raw) || bytes.Contains(raw, []byte("base64,")) {
					t.Fatal("partial read committed")
				}
				return reply(true, full(id, "same-call"))
			}
			if len(input) != 3 || bytes.Count(raw, []byte("video_read_call_output")) != 1 || input[2]["call_id"] != "same-call" {
				t.Fatal("replayed wrong media")
			}
			if sends == 3 {
				replay = raw
			}
			if !bytes.Equal(replay, raw) {
				t.Fatal("retry changed submitted input")
			}
			switch sends {
			case 3:
				return responseBody(200, "text/event-stream", "data: {\"type\":\"response.failed\",\"response\":{\"error\":{\"code\":\"rate_limit_exceeded\",\"message\":\"retry later\"}}}\n\n")
			case 4:
				return responseBody(200, "application/json", `{"status":"incomplete","incomplete_details":{"reason":"max_output_tokens"}}`)
			case 5:
				return responseBody(200, "text/event-stream", "data: {\"type\":\"response.output_text.delta\",\"delta\":\"partial answer\"}\n\n")
			case 6:
				return reply(true, message(ch.Expected))
			default:
				t.Fatal("exceeded this round's final attempt")
				return nil
			}
		})
		var waits []bool
		ctx := gateway.WithHubV15RetryPolicy(t.Context(), 3, func(until int64, limited bool) {
			waits = append(waits, limited)
			ms := until - time.Now().UnixMilli()
			base := int64(5000)
			if limited {
				base = 30000
			}
			if ms < base || ms > base+1000 {
				t.Errorf("incorrect wait %d ms", ms)
			}
		})
		started := time.Now()
		answer, e, err := Run(ctx, g, "gpt-6.3-astra", ch, 30, 8192, 256)
		if err != nil || sends != 6 || answer != ch.Expected || !slices.Equal(waits, []bool{false, true, false, false}) || e.Read != "pass" || e.Joint != "pass" || len(e.Reads) != 1 || e.Reads[0].State != "confirmed" || g.Usage.Snapshot().Requests != 6 || time.Since(started) < 45*time.Second || time.Since(started) > 49*time.Second {
			t.Fatal(answer, e, err, waits, sends, time.Since(started))
		}
	})
}

func TestV15VideoFailureRetainsOnlyAdmittedSafeEvidence(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		sends := 0
		g := client(t, func(id string, input []obj, raw []byte) *http.Response {
			sends++
			switch sends {
			case 1:
				return reply(false, full(id, "private-media-id"))
			case 2:
				return reply(false, full(id, "failed-call-id"), obj{"type": "reasoning", "encrypted_content": "failed-private-thought"}, obj{"type": "unknown"})
			case 3:
				return responseBody(400, "application/json", `{"error":{"message":"unsupported video_read: Client.Timeout failed-private-thought failed-call-id private-media-id synthetic-key failed-private… data:audio/wav;base64,echoaudio"}}`)
			case 4:
				return responseBody(400, "application/json", `{"error":{"type":"upstream_error","message":"Upstream request failed"}}`)
			default:
				t.Fatal("extra request")
				return nil
			}
		})
		ctx := gateway.WithHubV15RetryPolicy(t.Context(), 2, nil)
		_, e, err := Run(ctx, g, "gpt-6.3-astra", Generate(0), 30, 8192, 256)
		if err == nil || sends != 4 || len(e.Reads) != 1 || e.Reads[0].State != "sent" || e.Read != "unknown" || e.Joint != "unknown" || strings.Contains(err.Error(), "等待超过") {
			t.Fatal(e, err, sends)
		}
		for _, want := range []string{"第 2 轮", "第1次", "第2次", "第3次", "HTTP 200", "HTTP 400", "未允许", "unsupported video_read", "upstream_error", "已用完", "已尝试回传画面和声音"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("missing %s in %s", want, err)
			}
		}
		saved, _ := json.Marshal(e)
		for _, leak := range []string{"failed-private", "failed-call", "private-media", "synthetic-key", "echoaudio", "base64,"} {
			if strings.Contains(string(saved)+err.Error(), leak) {
				t.Error("private data in failure", leak)
			}
		}
	})
}

func TestV15VideoStoppedBeforeRetryPreservesLastFailure(t *testing.T) {
	for _, cancelled := range []bool{true, false} {
		synctest.Test(t, func(t *testing.T) {
			sends := 0
			g := client(t, func(id string, input []obj, raw []byte) *http.Response {
				sends++
				return reply(false, message(""))
			})
			base := g.HTTP.Transport
			g.HTTP.Transport = mockTransport(func(r *http.Request) (*http.Response, error) {
				if sends > 0 {
					return nil, gateway.NoAutomaticRetry(errors.New("已达到总次数上限"))
				}
				return base.RoundTrip(r)
			})
			parent, cancel := context.WithCancel(t.Context())
			defer cancel()
			ctx := gateway.WithHubV15RetryPolicy(parent, 3, func(int64, bool) {
				if cancelled {
					cancel()
				}
			})
			_, e, err := Run(ctx, g, "gpt-6.3-astra", Generate(0), 30, 8192, 256)
			want := "总次数上限"
			if cancelled {
				want = "取消"
			}
			if err == nil || sends != 1 || len(e.Reads) != 0 || !strings.Contains(err.Error(), "第1次") || !strings.Contains(err.Error(), "正文回答") || !strings.Contains(err.Error(), want) || !strings.Contains(err.Error(), "未发送画面和声音") || strings.Contains(err.Error(), "第2次") {
				t.Fatal(e, err, sends)
			}
		})
	}
}
