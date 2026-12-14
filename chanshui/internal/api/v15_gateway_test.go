package api

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"github.com/kiss-kedaya/chanshui/internal/fingerprint"
	"github.com/kiss-kedaya/chanshui/internal/gateway"
	"github.com/kiss-kedaya/chanshui/internal/thinking"
)

func TestHubV15NumericRetriesTruncationOnly(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		calls := 0
		g := numericV15Fixture(t, func(i, _ int) (int, string, string) {
			calls++
			if i < 3 {
				return 200, "1,2,3", "length"
			}
			return 200, "1", "end_turn"
		})
		ctx := gateway.WithHubV15RetryPolicy(t.Context(), 3, nil)
		got := sampleNumericV15(ctx, g, Request{Model: "claude"}, fingerprint.Challenge{ExpectedCount: 100}, 4096, 50)
		if calls != 3 || got.failed || got.evidence["usable"] != false || got.evidence["attempts"] != 3 {
			t.Fatal(got, calls)
		}
	})
}

func TestHubV15ThinkingRejectionEvidence(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for _, fault := range []bool{false, true} {
			var calls atomic.Int32
			const sig = "c3ludGhldGljLXNpZ25hdHVyZQ=="
			c := gateway.Client{BaseURL: "https://fixture.invalid", Mode: "anthropic", UseV15ProbeRules: true, HTTP: &http.Client{Transport: hubGradeTransport(func(r *http.Request) (*http.Response, error) {
				input, _ := io.ReadAll(r.Body)
				gateway.RecordLogicalAttempt(r.Context())
				if strings.Contains(string(input), "test-prior-123") && !strings.Contains(string(input), sig) || strings.Contains(string(input), `"temperature":0.1`) {
					calls.Add(1)
				}
				reason := "invalid signature, temperature not supported"
				if fault {
					reason = "Upstream request failed: " + reason
				}
				data := fmt.Sprintf(`{"error":{"message":%q}}`, reason)
				return &http.Response{Request: r, StatusCode: 400, Body: io.NopCloser(strings.NewReader(data)), Header: make(http.Header)}, nil
			})}}
			ctx := gateway.WithHubV15RetryPolicy(t.Context(), 2, nil)
			seed := thinking.Seed{ID: "Q1", Prompt: "test-prior-123", Metrics: thinking.Metrics{Signature: sig, ThinkingText: "summary", Answer: "answer"}}
			got, err := thinking.CheckHubWithSeed(ctx, thinkAdapter{g: c, timeout: 1}, "claude-opus-5-5", &seed)
			want := int32(2)
			if fault {
				want = 6
			}
			if err != nil || calls.Load() != want || got.TamperRejected == fault || got.TemperatureRejected == fault {
				t.Fatal(err, calls.Load(), got.TamperError, got.TemperatureError)
			}
		}
	})
}

func TestHubV15OnlyLastFailureCanStopProbes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for _, lastAuth := range []bool{false, true} {
			client := func() gateway.Client {
				return numericV15Fixture(t, func(i, _ int) (int, string, string) {
					if (i == 2) == lastAuth {
						return 403, "invalid api key", ""
					}
					return 524, "gateway timeout", ""
				})
			}
			ctx := gateway.WithHubV15RetryPolicy(t.Context(), 1, nil)
			blocked, _ := (&Server{}).preflight(ctx, client(), Request{Model: "claude"})
			if (blocked != "") != lastAuth {
				t.Error("unexpected preflight decision", blocked)
			}
			got := sampleNumericV15(ctx, client(), Request{Model: "claude"}, fingerprint.Challenge{ExpectedCount: 100}, 4096, 50)
			if !got.failed || got.permanent != lastAuth {
				t.Error("unexpected numeric decision", got.evidence["error"])
			}
		}
	})
}

func TestHubV15FingerprintRequiresCompleteText(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for _, behavior := range []bool{false, true} {
			for _, stop := range []string{"end_turn", "max_tokens"} {
				calls := 0
				valid := strings.Repeat("247,83,319,", 90)
				g := numericV15Fixture(t, func(i, _ int) (int, string, string) {
					calls++
					if i == 1 {
						if stop == "end_turn" {
							return 200, "", stop
						}
						return 200, "truncated", stop
					}
					return 200, valid, "end_turn"
				})
				ctx := gateway.WithHubV15RetryPolicy(t.Context(), 1, nil)
				var answer string
				if behavior {
					var err error
					answer, err = (behaviorAdapter{g, 1}).Call(ctx, "claude", "test", 2048)
					if err != nil {
						t.Fatal(err)
					}
				} else {
					sample := sampleNumericV15(ctx, g, Request{Model: "claude"}, fingerprint.Challenge{Prompt: "test", ExpectedCount: 100}, 4096, 50)
					answer = sample.output.Text
				}
				if calls != 2 || answer != valid {
					t.Errorf("behavior=%v first=%s calls=%d used complete reply=%v", behavior, stop, calls, answer == valid)
				}
			}
		}
	})
}
