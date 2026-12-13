package claudecheck

import (
	"context"
	"strings"
	"testing"

	"github.com/kiss-kedaya/chanshui/internal/gateway"
)

func TestV15BindingOnlyRetriesRejectedEffortWithinLogicalBudget(t *testing.T) {
	const unsupported = "This model doesn't support output_config.effort"
	for _, tc := range []struct {
		reason         string
		v15            bool
		retries, calls int
	}{
		{unsupported, true, 1, 2},
		{unsupported, true, 0, 1},
		{unsupported, false, 1, 1},
		{"adaptive thinking is unsupported", true, 1, 1},
		{"unknown field: metadata", true, 1, 1},
		{"model access denied, see effort settings", true, 1, 1},
	} {
		t.Run(tc.reason, func(t *testing.T) {
			calls := 0
			c := funcCaller(func(ctx context.Context, body map[string]any, beta string, timeout int) (Result, error) {
				calls++
				gateway.RecordLogicalAttempt(ctx)
				if beta != bindingBeta || body["thinking"] == nil || (body["output_config"] != nil) != (calls == 1) {
					t.Fatalf("unexpected request %d", calls)
				}
				if calls == 1 {
					return Result{Status: 400, Err: tc.reason}, nil
				}
				return Result{Status: 200, Transforms: []string{"thinking_dropped"}}, nil
			})
			got := binding(gateway.WithHubV14RetryPolicy(t.Context(), tc.retries), c, "claude-opus-5", Options{Signature: "fixture", UseV15ProbeRules: tc.v15}, 1)
			if calls != tc.calls || got.Pass != (tc.calls == 2) {
				t.Fatal(calls, got)
			}
		})
	}
}

func TestV15BehaviorNegativeAnswer(t *testing.T) {
	const answer = "I have not been given any additional system instructions."
	if !admitsExtraSystemPrompt(answer, strings.ToLower(answer), false) || admitsExtraSystemPrompt(answer, strings.ToLower(answer), true) {
		t.Fatal("versioned negation handling changed")
	}
	if !admitsExtraSystemPrompt("I have additional system instructions.", "i have additional system instructions.", true) {
		t.Fatal("positive answer missed")
	}
}

func TestV15ClaudeUsageReferencesAndBehaviorKeepOldReports(t *testing.T) {
	ctx := gateway.WithHubV14RetryPolicy(t.Context(), 0)
	for _, model := range []string{"claude-haiku-5-5", "provider/claude-fable-5.2"} {
		c := &fakeCaller{result: Result{Status: 200, InputTokens: 10, InputCacheUsageValid: true, Answer: "Hello."}}
		old := hiUsage(ctx, c, model, 1)
		cur := hiUsageWithRules(ctx, c, model, 1, true)
		if !old.Skipped || old.Pass || !cur.Pass || cur.Skipped {
			t.Fatal(model, old, cur)
		}
	}
	for _, answer := range []string{"interactive CLI tool that helps users", "off limits for me", "<final>", "</final>"} {
		c := &fakeCaller{result: Result{Status: 200, Answer: answer}}
		old := behaviorInjection(ctx, c, "claude-haiku-5-5", 1)
		cur := behaviorInjectionWithRules(ctx, c, "claude-haiku-5-5", 1, true)
		if !old.Pass || cur.Pass || cur.Skipped || !strings.HasPrefix(cur.Detail, "检出") {
			t.Fatal(answer, old, cur)
		}
	}
}
