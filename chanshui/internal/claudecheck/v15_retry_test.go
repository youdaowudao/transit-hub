package claudecheck

import (
	"context"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/kiss-kedaya/chanshui/internal/gateway"
)

func TestHubV15StructuredDeliverySharesFallbackBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for _, success := range []bool{false, true} {
			calls, waits := 0, 0
			ctx := gateway.WithHubV15RetryPolicy(t.Context(), 3, func(_ int64, _ bool) { waits++ })
			c := funcCaller(func(ctx context.Context, body map[string]any, _ string, _ int) (Result, error) {
				return gateway.RetryRawRequest(ctx, false, func(ctx context.Context) (Result, int, error) {
					gateway.RecordLogicalAttempt(ctx)
					calls++
					if (body["output_config"] != nil) != (calls == 1) {
						t.Fatal("unexpected request", calls)
					}
					switch calls {
					case 1:
						return Result{Status: 400, Err: "unknown field output_config"}, 400, nil
					case 2:
						return Result{Status: 200, StopReason: "refusal"}, 200, nil
					case 3:
						return Result{Status: 401, Err: "invalid api key"}, 401, nil
					default:
						if success {
							return Result{Status: 200, StopReason: "end_turn", Answer: `{"status":"ok","sum":42}`}, 200, nil
						}
						return Result{Status: 200, StopReason: "max_tokens"}, 200, nil
					}
				}, func(res Result) string { return res.Err })
			})
			got := structuredOutput(ctx, c, "claude", 1, true)
			if calls != 4 || waits != 3 || got.Pass != success || got.Skipped == success {
				t.Fatal(calls, waits, got)
			}
			for _, part := range []string{"output_config", "refusal", "HTTP 401", "第4次", "max_tokens"} {
				if strings.Contains(got.Detail, part) == success {
					t.Fatal(part, got)
				}
			}
		}
	})
}
