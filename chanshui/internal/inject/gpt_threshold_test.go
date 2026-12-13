package inject

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/kiss-kedaya/chanshui/internal/gateway"
)

type gptBody struct {
	Stream    bool
	Input     []struct{ Role, Content string }
	Key       string `json:"prompt_cache_key"`
	Reasoning struct{ Effort string }
}

func gptFixture(t *testing.T, response func(gptBody, int) (int, string)) gateway.Client {
	t.Helper()
	calls := 0
	return gateway.Client{BaseURL: "https://fixture.invalid", Key: "synthetic-inject-fixture", Mode: "openai", UseV15ProbeRules: true, Usage: &gateway.UsageTracker{},
		HTTP: &http.Client{Transport: thresholdTransport(func(req *http.Request) (*http.Response, error) {
			gateway.RecordLogicalAttempt(req.Context())
			calls++
			var b gptBody
			if err := json.NewDecoder(req.Body).Decode(&b); err != nil {
				return nil, err
			}
			status, data := response(b, calls)
			ct := "application/json"
			if status == 200 && b.Stream {
				data = `data: {"type":"response.completed","response":` + data + "}\n\n"
				ct = "text/event-stream"
			}
			return &http.Response{StatusCode: status, Request: req, Header: http.Header{"Content-Type": []string{ct}}, Body: io.NopCloser(strings.NewReader(data))}, nil
		})}}
}
func gptUsage(total, read, write int) (int, string) {
	return 200, fmt.Sprintf(`{"output":[{"type":"message","content":[{"type":"output_text","text":"OK"}]}],"usage":{"input_tokens":%d,"output_tokens":2,"input_tokens_details":{"cached_tokens":%d,"cached_creation_tokens":%d}}}`, total, read, write)
}
func TestV15GPTThresholdPreservesBothReferencePoints(t *testing.T) {
	oldDelay := gptWarmDelay
	gptWarmDelay = 0
	t.Cleanup(func() { gptWarmDelay = oldDelay })
	for _, tc := range []struct {
		mode            string
		min, max, score int
		reliable        bool
	}{
		{"cold", 0, 0, 10, true}, {"warm", 220, 270, 8, true}, {"no-cache", 3471, 3472, 4, false}, {"visible", 4320, 4370, 4, true}, {"leaked-read", 1380, 1410, 6, true}, {"aborted", 3471, 3472, 4, false},
		{"client-gate", 3471, 3472, 4, false},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			seen := map[string]int{}
			key := ""
			c := gptFixture(t, func(b gptBody, call int) (int, string) {
				if !b.Stream {
					t.Fatal("nonstream GPT request")
				}
				if call <= 2 {
					if len(b.Input) != 1 || b.Key != "" || b.Input[0].Role != "user" {
						t.Fatal("reference points must remain independent")
					}
					return gptUsage(3471+len(strings.Fields(b.Input[0].Content)), 0, 0)
				}
				if tc.mode == "aborted" {
					return 403, `{"error":{"message":"disabled synthetic-inject-fixture"}}`
				}
				if tc.mode == "client-gate" {
					return 403, `{"error":{"message":"Only allows Codex official clients"}}`
				}
				if len(b.Input) != 2 || b.Input[0].Role != "system" || b.Reasoning.Effort != "low" || len(b.Key) < 16 {
					t.Fatal("wrong threshold request")
				}
				if key == "" {
					key = b.Key
				}
				if key != b.Key {
					t.Fatal("changed key within scan")
				}
				sys := b.Input[0].Content
				seen[sys]++
				tokens := 12 + 3*((len(strings.Fields(sys))-4)/3)
				switch tc.mode {
				case "cold":
					if tokens >= 1024 {
						return gptUsage(tokens, 0, 1024)
					}
				case "warm":
					if seen[sys] >= 2 && tokens+250 >= 1024 {
						return gptUsage(tokens, tokens, 0)
					}
				case "visible":
					return gptUsage(tokens+4338, 4224, 0)
				case "leaked-read":
					return gptUsage(tokens, 1408, 0)
				}
				return gptUsage(tokens, 0, 0)
			})
			r, err := Measure(gateway.WithHubV14RetryPolicy(t.Context(), 0), c, "openai/gpt-6.3-astra", 2)
			if err != nil || !r.Reliable || r.ThresholdProbe == nil || r.ThresholdProbe.Reliable != tc.reliable || len(r.Points) != 2 || r.Points[0].N != 1 || r.Points[1].N != 1599 || r.Points[0].Total != 3472 || r.Inj < tc.min || r.Inj > tc.max || r.Score == nil || *r.Score != tc.score {
				t.Fatalf("got %+v threshold=%+v err=%v", r, r.ThresholdProbe, err)
			}
			counts := c.Usage.Snapshot()
			switch tc.mode {
			case "visible":
				if counts.Requests != 4 || r.Mode != "visible_injection" {
					t.Fatal(counts, r)
				}
			case "leaked-read":
				if counts.Requests != 4 || counts.KnownRequests != 2 {
					t.Fatal(counts)
				}
			case "aborted", "client-gate":
				reason := "disabled"
				if tc.mode == "client-gate" {
					reason = "Only allows Codex official clients"
				}
				if !strings.Contains(r.Note, reason) || strings.Contains(r.Note, c.Key) || counts.Requests != 3 {
					t.Fatal("missing reason or leaked secret")
				}
				for _, note := range []string{r.Note, r.ThresholdProbe.Note} {
					if !strings.Contains(note, "不能在原报告补测") || !strings.Contains(note, "新建检测，只选“注入大小”") ||
						strings.Contains(note, "选择补测") || strings.Contains(note, "后补测") {
						t.Fatalf("incorrect retry guidance for saved score: %s", note)
					}
				}
			case "no-cache":
				if counts.Requests != 5 || !strings.Contains(r.Note, "原两次") {
					t.Fatal(counts, r)
				}
			}
		})
	}
}
func TestV15GPTThresholdCancellationAndLegacyTemplate(t *testing.T) {
	for _, tc := range []struct {
		name, template string
		v15, cancel    bool
	}{
		{"legacy", "{{sample}}", false, false}, {"custom", "custom {{sample}}", true, false}, {"cancel", "{{sample}}", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(gateway.WithHubV14RetryPolicy(t.Context(), 1))
			defer cancel()
			c := gptFixture(t, func(b gptBody, call int) (int, string) {
				if b.Stream != tc.cancel {
					t.Fatal("legacy/custom stream changed")
				}
				if tc.cancel && call == 3 {
					cancel()
				}
				return gptUsage(call*100+200, 0, 0)
			})
			c.UseV15ProbeRules = tc.v15
			r, err := MeasureWithTemplate(ctx, c, "gpt-6", tc.template, 1)
			if tc.cancel {
				if !errors.Is(err, context.Canceled) || c.Usage.Snapshot().Requests != 3 {
					t.Fatal(err, c.Usage.Snapshot())
				}
			} else if err != nil || len(r.Points) != 2 || r.ThresholdProbe != nil || c.Usage.Snapshot().Requests != 2 {
				t.Fatal(r, err)
			}
		})
	}
}
