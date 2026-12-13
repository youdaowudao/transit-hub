package api

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"

	"github.com/kiss-kedaya/chanshui/internal/claudecheck"
	"github.com/kiss-kedaya/chanshui/internal/deepseekcheck"
	"github.com/kiss-kedaya/chanshui/internal/gateway"
	"github.com/kiss-kedaya/chanshui/internal/kimicheck"
	"github.com/kiss-kedaya/chanshui/internal/thinking"
)

// Hold actual outgoing requests until all runnable goroutines are blocked.
// The standalone callers must still wait for the preceding reply in each pair.
func TestHubIndependentProbeRequests(t *testing.T) {
	for _, tc := range []struct {
		kind, model string
		order       []string
		limit       int
	}{
		{"kimi_kvv", "kimi-k2.5", []string{"top_p", "presence_penalty"}, 4},
		{"claude_deep", "claude-opus-5-5", []string{"17*19", "41*43"}, 3},
		{"thinking", "claude-opus-5-5", []string{"original", "modified", "temperature", "protocol"}, 7},
	} {
		for _, hub := range []bool{false, true} {
			t.Run(tc.kind+"/"+map[bool]string{true: "Hub", false: "standalone"}[hub], func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					release := make(chan struct{})
					var mu sync.Mutex
					var arrived []string
					active, peak := 0, 0
					const prior = "probe-test-prior-question"
					const signature = "c3ludGhldGljLXNpZ25hdHVyZQ=="
					transport := hubGradeTransport(func(r *http.Request) (*http.Response, error) {
						mu.Lock()
						active++
						peak = max(peak, active)
						mu.Unlock()
						defer func() { mu.Lock(); active--; mu.Unlock() }()
						raw, err := io.ReadAll(r.Body)
						if err != nil {
							return nil, err
						}
						var body map[string]any
						if err = json.Unmarshal(raw, &body); err != nil {
							return nil, err
						}
						label := ""
						switch tc.kind {
						case "kimi_kvv":
							if body["max_tokens"] == float64(8) {
								if body["top_p"] == 0.8 {
									label = "top_p"
								}
								if body["presence_penalty"] == 0.5 {
									label = "presence_penalty"
								}
							}
						case "claude_deep":
							for _, q := range tc.order {
								if strings.Contains(string(raw), q) {
									label = q
								}
							}
						case "thinking":
							switch {
							case strings.Contains(string(raw), prior):
								label = "modified"
								if strings.Contains(string(raw), signature) {
									label = "original"
								}
							case body["temperature"] == 0.1:
								label = "temperature"
							case body["foo_unknown_field"] != nil:
								label = "protocol"
							}
						}
						if label != "" {
							mu.Lock()
							arrived = append(arrived, label)
							mu.Unlock()
							<-release
						}
						status := 400
						if label == "17*19" {
							status = 418
						}
						if label == "41*43" {
							status = 422
						}
						return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"error":{"message":"fixture parameter rejected"}}`)), Request: r}, nil
					})
					client := gateway.Client{BaseURL: "https://fixture.invalid", HTTP: &http.Client{Transport: transport}, NoRetry: true, Mode: "anthropic"}
					if tc.kind == "kimi_kvv" {
						client.Mode = "chat"
					}
					q := Request{Model: tc.model, Timeout: 10}
					seed := thinking.Seed{ID: "Q1", Prompt: prior, Metrics: thinking.Metrics{Signature: signature, ThinkingText: "summary", Answer: "answer"}}
					var result any
					var err error
					done := make(chan struct{})
					go func() {
						defer close(done)
						var runner ProbeRunner
						ctx := context.Background()
						if hub {
							ctx = gateway.WithHubV14RetryPolicy(ctx, 0)
							if tc.kind == "thinking" {
								result, err = runner.ThinkingWithSeed(ctx, client, q, &seed)
							} else {
								result, err = runner.Special(ctx, client, q, tc.kind, claudecheck.Options{}, deepseekcheck.Options{})
							}
							return
						}
						switch tc.kind {
						case "kimi_kvv":
							result = kimicheck.Run(ctx, kimiAdapter{client}, q.Model, q.Timeout)
						case "claude_deep":
							result, err = claudecheck.RunWithOptions(ctx, deepAdapter{client, q.Timeout}, q.Model, claudecheck.Options{}, q.Timeout)
						case "thinking":
							result, err = thinking.CheckWithSeed(ctx, thinkAdapter{client, q.Timeout}, q.Model, seed)
						}
					}()
					synctest.Wait()
					beforeReply := slices.Clone(arrived)
					close(release)
					<-done
					if err != nil {
						t.Fatal(err)
					}
					if !hub {
						if !slices.Equal(beforeReply, tc.order[:1]) || !slices.Equal(arrived, tc.order) {
							t.Fatalf("独立程序改变了顺序，首个回答前 %v，完整顺序 %v", beforeReply, arrived)
						}
						return
					}
					want := slices.Clone(tc.order)
					slices.Sort(want)
					slices.Sort(beforeReply)
					if !slices.Equal(beforeReply, want) || len(arrived) != len(want) || peak > tc.limit {
						t.Fatalf("独立请求未全部同时发出或超出限制，首个回答前 %v，全程 %v，期望 %v，峰值 %d", beforeReply, arrived, want, peak)
					}
					switch v := result.(type) {
					case kimicheck.Verdict:
						check := v.Checks[1]
						if check.Name != "immutable_params" || !check.Soft || !strings.Contains(check.Detail, "top_p=0.8:400(锁定)；presence_penalty=0.5:400(锁定)") {
							t.Fatal(check)
						}
					case claudecheck.Verdict:
						check := v.Checks[2]
						if len(v.Checks) != 10 || check.Name != "signature_fresh" || check.Status != 422 || !strings.Contains(check.Detail, "第一个签名样本请求失败") || !strings.Contains(check.Detail, "第二个签名样本请求失败") {
							t.Fatal(check)
						}
					case thinking.Verdict:
						if v.Source != "Q1" || v.TamperStatus != 400 || len(v.Strictness) == 0 || v.OriginalReplay {
							t.Fatalf("丢失回答或检查结果 %+v", v)
						}
					default:
						t.Fatalf("未取得专项结果 %T", result)
					}
				})
			})
		}
	}
}
