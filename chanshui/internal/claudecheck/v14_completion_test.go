package claudecheck

import (
	"context"
	"strings"
	"testing"

	"github.com/kiss-kedaya/chanshui/internal/gateway"
)

func TestV14HiUsesOnlyCompleteInputEvidence(t *testing.T) {
	for _, tc := range []struct {
		name, stop  string
		valid, pass bool
	}{
		{"intentional length", "max_tokens", true, true},
		{"intentional length missing input", "max_tokens", false, false},
		{"refused", "refusal", true, false},
		{"incomplete", "incomplete", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			c := funcCaller(func(_ context.Context, body map[string]any, _ string, _ int) (Result, error) {
				calls++
				if body["max_tokens"] != 8 {
					t.Fatalf("changed intentional budget: %v", body["max_tokens"])
				}
				return Result{Status: 200, StopReason: tc.stop, InputTokens: 10, InputCacheUsageValid: tc.valid}, nil
			})
			check := hiUsage(gateway.WithHubV14RetryPolicy(t.Context(), 1), c, "claude-opus-5-5", 1)
			if calls != 1 || check.Pass != tc.pass || check.Skipped == tc.pass {
				t.Fatalf("calls=%d check=%+v", calls, check)
			}
		})
	}
}

func TestV14StructuredCompletionRetriedButWrongAnswerNot(t *testing.T) {
	for _, tc := range []struct {
		name, first string
		recover     bool
		wantCalls   int
	}{
		{"recover", "max_tokens", true, 2},
		{"exhaust", "length", false, 2},
		{"refused", "refusal", false, 1},
		{"valid wrong JSON", "end_turn", false, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			c := funcCaller(func(ctx context.Context, body map[string]any, _ string, _ int) (Result, error) {
				gateway.RecordLogicalAttempt(ctx)
				calls++
				if body["max_tokens"] != 64 {
					t.Fatalf("changed budget")
				}
				stop, answer := tc.first, `{"status":"ok","sum":41}`
				if calls == 2 && tc.recover {
					stop, answer = "end_turn", `{"status":"ok","sum":42}`
				}
				return Result{Status: 200, Answer: answer, StopReason: stop, OutputReported: true, OutputTokens: 64}, nil
			})
			check := structuredOutput(gateway.WithHubV14RetryPolicy(t.Context(), 1), c, "claude-opus-5-5", 1, true)
			if calls != tc.wantCalls || check.Pass != tc.recover {
				t.Fatalf("calls=%d check=%+v", calls, check)
			}
			if tc.name == "exhaust" && (!check.Skipped || !strings.Contains(check.Detail, "第1次") || !strings.Contains(check.Detail, "第2次")) {
				t.Fatal(check)
			}
			if tc.name == "valid wrong JSON" && check.Skipped {
				t.Fatal("valid negative answer was treated as validation error")
			}
		})
	}
}

func TestV14StructuredFormatFallbackPreservesBothRejectionReasons(t *testing.T) {
	calls := 0
	c := funcCaller(func(ctx context.Context, _ map[string]any, _ string, _ int) (Result, error) {
		gateway.RecordLogicalAttempt(ctx)
		calls++
		if calls == 1 {
			return Result{Status: 400, Err: "unknown field output_config"}, nil
		}
		return Result{Status: 422, Err: "second format unavailable"}, nil
	})
	check := structuredOutput(gateway.WithHubV14RetryPolicy(t.Context(), 1), c, "claude-opus-5-5", 1, true)
	if calls != 2 || check.Pass || !strings.Contains(check.Detail, "第1次") || !strings.Contains(check.Detail, "unknown field output_config") || !strings.Contains(check.Detail, "第2次") || !strings.Contains(check.Detail, "second format unavailable") {
		t.Fatalf("calls=%d outcome=%+v", calls, check)
	}
}
