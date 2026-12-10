package cacheforce

import (
	"context"
	"math"
	"strings"
	"testing"
)

type fakeCaller struct{ forced bool }

func hasBlock(body map[string]any) (string, bool) {
	msgs, _ := body["messages"].([]any)
	if len(msgs) == 0 {
		return "", false
	}
	first, _ := msgs[0].(map[string]any)
	blocks, ok := first["content"].([]any)
	if !ok || len(blocks) == 0 {
		return "", false
	}
	block, _ := blocks[0].(map[string]any)
	cc, ok := block["cache_control"].(map[string]any)
	if !ok {
		return "", false
	}
	ttl, _ := cc["ttl"].(string)
	return ttl, true
}

func (f fakeCaller) PostMessagesRaw(ctx context.Context, body map[string]any, beta string, timeoutSeconds int) (Result, error) {
	if stream, _ := body["stream"].(bool); !stream {
		return Result{Status: 500, Err: "forced cache probe must stream"}, nil
	}
	if f.forced {
		if _, ok := hasBlock(body); !ok {
			return Result{UsageComplete: true, Status: 200, InputTokens: 2, CacheRead: 7000}, nil
		}
		return Result{UsageComplete: true, Status: 200, InputTokens: 2, CacheRead: 7000}, nil
	}
	ttl, ok := hasBlock(body)
	if !ok {
		return Result{UsageComplete: true, Status: 200, InputTokens: 8000}, nil
	}
	if ttl == "1h" {
		return Result{UsageComplete: true, Status: 200, InputTokens: 2, CacheCreation1h: 7000}, nil
	}
	return Result{UsageComplete: true, Status: 200, InputTokens: 2, CacheCreation5m: 7000}, nil
}

func TestForcedWriteDetected(t *testing.T) {
	v := Run(context.Background(), fakeCaller{forced: true}, "claude-opus-5", 10)
	if v.Forced == nil || !*v.Forced {
		t.Fatalf("verdict = %+v", v)
	}
}

func TestPassthroughKeepsTtl(t *testing.T) {
	v := Run(context.Background(), fakeCaller{}, "claude-opus-5", 10)
	if v.Forced == nil || *v.Forced {
		t.Fatalf("verdict = %+v", v)
	}
	if !strings.Contains(v.Conclusion, "5 分钟档生效") || !strings.Contains(v.Conclusion, "1 小时档生效") {
		t.Fatalf("conclusion = %q", v.Conclusion)
	}
}

func TestTierFlagsOnlyWhenNotForced(t *testing.T) {
	pass := Run(context.Background(), fakeCaller{}, "claude-opus-5", 10)
	if pass.Tier5m == nil || !*pass.Tier5m || pass.Tier1h == nil || !*pass.Tier1h {
		t.Fatalf("passthrough tiers = %v %v", pass.Tier5m, pass.Tier1h)
	}
	forced := Run(context.Background(), fakeCaller{forced: true}, "claude-opus-5", 10)
	if forced.Tier5m != nil || forced.Tier1h != nil {
		t.Fatalf("forced upstream must not report tiers: %v %v", forced.Tier5m, forced.Tier1h)
	}
}

type missingUsageCaller struct{}

func (missingUsageCaller) PostMessagesRaw(context.Context, map[string]any, string, int) (Result, error) {
	return Result{Status: 200, InputTokens: 8000}, nil
}
func TestMissingCacheFieldsNeverProvePassthrough(t *testing.T) {
	v := Run(context.Background(), missingUsageCaller{}, "claude-opus-5", 10)
	if v.Forced != nil || v.Tier5m != nil || v.Tier1h != nil {
		t.Fatalf("missing fields became measured zeros: %+v", v)
	}
}

type firstUsageCaller struct {
	first Result
	calls int
}

func (c *firstUsageCaller) PostMessagesRaw(ctx context.Context, body map[string]any, beta string, timeout int) (Result, error) {
	c.calls++
	if c.calls == 1 {
		return c.first, nil
	}
	return (fakeCaller{}).PostMessagesRaw(ctx, body, beta, timeout)
}

func TestV12ForcedCacheUsesFirstUsageAndStrictRatio(t *testing.T) {
	for _, tc := range []struct {
		name                 string
		input, read, written int
		complete, v12        bool
		want                 string
	}{
		{"v11 keeps tiny-input rule", 499, 1000, 1000, true, false, "unknown"},
		{"V12 above four times", 499, 1000, 1000, true, true, "forced"},
		{"V12 equal to four times", 500, 1000, 1000, true, true, "unknown"},
		{"V12 below write threshold", 2, 1999, 0, true, true, "unknown"},
		{"V12 large input", math.MaxInt, 2000, 0, true, true, "unknown"},
		{"V12 normal passthrough", 4000, 0, 0, true, true, "passthrough"},
		{"V12 missing usage", 2, 2000, 0, false, true, "unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			caller := &firstUsageCaller{first: Result{Status: 200, UsageComplete: tc.complete, InputTokens: tc.input, CacheRead: tc.read, CacheCreation5m: tc.written}}
			got := RunWithProbeRules(t.Context(), caller, "claude-opus-5", 1, tc.v12)
			kind := "unknown"
			if got.Forced != nil && *got.Forced {
				kind = "forced"
			} else if got.Forced != nil {
				kind = "passthrough"
			}
			if kind != tc.want || tc.complete && caller.calls != 6 || !tc.complete && caller.calls != 1 {
				t.Fatalf("verdict=%+v calls=%d", got, caller.calls)
			}
		})
	}
}
