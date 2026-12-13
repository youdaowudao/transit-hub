package tokeninflation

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

type conservationTransport func(*http.Request) (*http.Response, error)

func (f conservationTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	gateway.RecordLogicalAttempt(r.Context())
	return f(r)
}

func TestV15ConservationAndUnchangedLegacyRounds(t *testing.T) {
	for _, tc := range []struct {
		name, status, echo, payload string
		calls                       int
	}{
		{"normal", "normal", "normal", "normal", 4},
		{"inflated", "inflated", "normal", "inflated", 5},
		{"unattributed", "normal", "unattributed_reasoning", "normal", 4},
		{"partial", "elevated", "normal", "elevated", 5},
		{"no usage", "unknown", "unknown", "unknown", 4},
		{"pool change", "normal", "normal", "pool_hop", 5},
		{"client gate", "unknown", "unknown", "unknown", 1},
		{"legacy", "", "", "", 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			legacy := tc.name == "legacy"
			c := gateway.Client{BaseURL: "https://fixture.invalid", Mode: "openai", UseV15ProbeRules: !legacy, Usage: &gateway.UsageTracker{}}
			c.HTTP = &http.Client{Transport: conservationTransport(func(r *http.Request) (*http.Response, error) {
				calls++
				var b struct {
					Stream    bool
					Input     []struct{ Role, Content string }
					Reasoning struct{ Effort string }
				}
				if err := json.NewDecoder(r.Body).Decode(&b); err != nil {
					return nil, err
				}
				if !b.Stream || len(b.Input) != 2*calls-1 || (!legacy && b.Reasoning.Effort != "low") {
					t.Fatalf("unexpected history length %d or settings at round %d", len(b.Input), calls)
				}
				if !legacy && calls == 3 && (b.Input[4].Content != "OK" || !strings.Contains(b.Input[3].Content, "harbor")) {
					t.Fatal("generated visible text missing from echo turn")
				}
				status := 200
				in, out := 11, 1
				answer := "OK"
				thinking := ""
				details := ""
				switch calls {
				case 2:
					answer = strings.Repeat("quiet harbor. ", 75)
					in, out = 56, 300
					if tc.name == "unattributed" {
						thinking = `{"type":"reasoning","summary":[]},`
					} else {
						details = `,"output_tokens_details":{"reasoning_tokens":100}`
					}
				case 3:
					in = 262
				case 4:
					in = 1762
					if tc.calls == 5 {
						in = 2612
					}
				case 5:
					in = 4022
					if tc.name == "pool change" {
						in = 3512
					}
					if tc.name == "partial" {
						status = 503
					}
				}
				usage := fmt.Sprintf(`,"usage":{"input_tokens":%d,"output_tokens":%d%s}`, in, out, details)
				if tc.name == "no usage" {
					usage = ""
				}
				if tc.name == "client gate" {
					answer = "仅限官方 Codex 客户端"
				}
				data := fmt.Sprintf(`{"output":[%s{"type":"message","content":[{"type":"output_text","text":%q}]}]%s}`, thinking, answer, usage)
				if status != 200 {
					data = `{"error":{"message":"confirmation unavailable"}}`
				}
				return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(data)), Request: r}, nil
			})}
			got, err := RunWithRand(gateway.WithHubV14RetryPolicy(t.Context(), 0), c, "openai/gpt-6.3-astra", 3, nil)
			if calls != tc.calls || len(got.Rounds) != tc.calls || c.Usage.Snapshot().Requests != tc.calls {
				t.Fatal("wrong number of requests", calls, got, err)
			}
			if legacy {
				if got.Method != "deepseek_heuristic_v1" || got.Rounds[0].Role != "" {
					t.Fatal("legacy probe changed", got)
				}
				return
			}
			if (err != nil) != (tc.name == "client gate") || got.Method != "multiturn_conservation_v2" || got.TokenizerFamily != "gpt" || got.Status != tc.status || got.EchoStatus != tc.echo || got.PayloadStatus != tc.payload || got.ConfirmTurnUsed != (tc.calls == 5) {
				t.Fatalf("unexpected result %+v, err=%v", got, err)
			}
			switch tc.name {
			case "normal":
				if got.FixedOverhead == nil || *got.FixedOverhead != 10 || got.EchoEffectiveOutput == nil || *got.EchoEffectiveOutput != 200 || !got.Rounds[1].ThinkingTokensReported || got.EchoOutputInflationPct == nil || *got.EchoOutputInflationPct != 0 {
					t.Fatal(got)
				}
			case "unattributed":
				if !got.Rounds[1].ReasoningUnattributed || got.EchoOutputInflationPct != nil {
					t.Fatal(got)
				}
			case "no usage":
				if got.FixedOverhead != nil || got.EchoOutputInflationPct != nil || got.PayloadInputInflationPct != nil {
					t.Fatal("invented usage", got)
				}
			case "partial":
				if !strings.Contains(got.Error, "confirmation unavailable") || got.Rounds[4].Error == "" {
					t.Fatal("missing failure detail", got)
				}
			case "pool change":
				if !got.PoolHopDetected || got.PayloadInputInflationPct != nil {
					t.Fatal(got)
				}
			}
		})
	}
}
func TestV15ConservationFamilyAndCancel(t *testing.T) {
	for model, want := range map[string]string{"provider/codex": "gpt", "openai/gpt-6.3-astra": "gpt", "o3-mini": "gpt", "o11-other": "generic_bpe", "deepseek-r1": "deepseek", "vendor/claude-opus-4-6": "claude_legacy", "claude-sonnet-5-5": "claude_new"} {
		if got, _ := calibrateFamily(model); got != want {
			t.Errorf("family %s: %s", model, got)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	got, err := Run(ctx, gateway.Client{UseV15ProbeRules: true}, "gpt-6")
	if !errors.Is(err, context.Canceled) || len(got.Rounds) != 0 {
		t.Fatalf("cancelled: %+v %v", got, err)
	}
}
