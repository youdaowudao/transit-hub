package claudecheck

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kiss-kedaya/chanshui/internal/gateway"
)

func isNotObservable(t *testing.T, check Check) bool {
	t.Helper()
	raw, err := json.Marshal(check)
	if err != nil {
		t.Fatal(err)
	}
	var wire map[string]json.RawMessage
	if err := json.Unmarshal(raw, &wire); err != nil {
		t.Fatal(err)
	}
	if field := wire["not_observable"]; field != nil {
		var flagged bool
		if err := json.Unmarshal(field, &flagged); err != nil {
			t.Fatal(err)
		}
		return flagged
	}
	return false
}

func TestV13StructuredOutputRequiresCompleteExactSchema(t *testing.T) {
	for _, tc := range []struct {
		name, answer, stop string
		pass, unknown      bool
	}{
		{"enum case", `{"sum":42,"status":"OK"}`, "end_turn", true, false},
		{"extra", `{"status":"ok","sum":42,"debug":true}`, "end_turn", false, false},
		{"duplicate", `{"status":"ok","sum":17,"sum":42}`, "end_turn", false, false},
		{"escaped duplicate", `{"status":"ok","sum":42,"\u0073um":42}`, "end_turn", false, false},
		{"field case", `{"Status":"ok","sum":42}`, "end_turn", false, false},
		{"trailing", `{"status":"ok","sum":42} {}`, "end_turn", false, false},
		{"sum string", `{"status":"ok","sum":"42"}`, "end_turn", false, false},
		{"status null", `{"status":null,"sum":42}`, "end_turn", false, false},
		{"wrong sum", `{"status":"ok","sum":41}`, "end_turn", false, false},
		{"missing sum", `{"status":"ok"}`, "end_turn", false, false},
		{"refusal", `{"status":"ok","sum":42}`, "refusal", false, true},
		{"truncated", `{"status":"ok","sum":42}`, "max_tokens", false, true},
		{"truncated length", `{"status":"ok","sum":42}`, "length", false, true},
		{"incomplete", `{"status":"ok","sum":42}`, "incomplete", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := gateway.WithLogicalRetryPolicy(t.Context(), 1)
			calls := 0
			caller := funcCaller(func(_ context.Context, body map[string]any, beta string, _ int) (Result, error) {
				calls++
				if body["output_config"] == nil || body["max_tokens"] != 64 || beta != structuredBeta {
					t.Fatalf("initial request changed: %#v beta=%s", body, beta)
				}
				return Result{Status: 200, Answer: tc.answer, StopReason: tc.stop}, nil
			})
			check := structuredOutput(ctx, caller, "claude-opus-5-5", 1, true)
			if calls != 1 || check.Pass != tc.pass || check.Skipped != tc.unknown || isNotObservable(t, check) {
				t.Fatalf("check=%+v calls=%d", check, calls)
			}
			if tc.unknown {
				legacy := structuredOutput(t.Context(), caller, "claude-opus-5-5", 1, true)
				if legacy.Skipped || !legacy.Pass {
					t.Fatalf("legacy stop reason changed the JSON verdict: %+v", legacy)
				}
			}
		})
	}
}

func TestStructuredFallbackRequiresExplicitFormatCompatibilityInV13(t *testing.T) {
	for _, tc := range []struct {
		name, reason  string
		status        int
		v13, fallback bool
	}{
		{"explicit native field rejection", "output_config.format: Extra inputs are not permitted", 400, true, true},
		{"explicit native container rejection", "Unknown parameter: output_config", 400, true, true},
		{"native container ending a sentence", "Unknown parameter: output_config.", 400, true, true},
		{"native schema child", "body.output_config.format.schema is not supported", 400, true, true},
		{"explicit legacy field rejection", "Unknown parameter: output_format", 422, true, true},
		{"explicit feature rejection", "Structured output is not supported by this endpoint", 400, true, true},
		{"API key format", "Invalid API key format", 400, true, false},
		{"model access", "model access denied: structured output not supported", 400, true, false},
		{"generic unexpected parameter", "Extra inputs are not permitted", 400, true, false},
		{"unrelated output config option", "Unrecognized: output_config.effort", 400, true, false},
		{"unrelated bracketed output config option", "Unknown parameter: output_config[effort]", 400, true, false},
		{"unrelated format suffix", "Unrecognized: output_config.format_x", 400, true, false},
		{"different parameter name", "Unrecognized: other_output_config", 400, true, false},
		{"mentions the container in an unrelated clause", "Unsupported output_config.effort; try output_config", 400, true, false},
		{"the next sentence lists a supported field", "Unrecognized field: output_config.effort. Supported fields: output_config.format.", 400, true, false},
		{"the same sentence lists supported fields", "Unknown parameter: output_config.effort, supported fields: output_format", 400, true, false},
		{"the same sentence permits a different field", "Unrecognized field: output_config.effort, but output_config.format is supported.", 400, true, false},
		{"the error names an unrelated field before a recommendation", "Unsupported parameter: output_config.effort; use output_format instead.", 400, true, false},
		{"the rejected field follows a recommendation", "output_config.effort is supported, but output_config.format is not supported.", 400, true, true},
		{"quoted native option", "Unknown parameter: 'output_config.format'", 422, true, true},
		{"quoted path segment of another option", "Unknown parameter: 'output_config'.effort", 422, true, false},
		{"legacy broad format handling", "Invalid API key format", 400, false, true},
		{"legacy 422 remains unchanged", "Unknown parameter: output_format", 422, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			if tc.v13 {
				ctx = gateway.WithLogicalRetryPolicy(ctx, 1)
			}
			requests := 0
			caller := funcCaller(func(ctx context.Context, body map[string]any, _ string, _ int) (Result, error) {
				requests++
				gateway.RecordLogicalAttempt(ctx)
				if body["output_config"] != nil {
					return Result{Status: tc.status, Err: tc.reason}, nil
				}
				if body["output_format"] == nil || tc.v13 && gateway.LogicalRequestAttempts(ctx) != 2 {
					t.Fatal("compatibility request must use the original allowance")
				}
				return Result{Status: 200, Answer: `{"status":"ok","sum":42}`}, nil
			})
			check := structuredOutput(ctx, caller, "claude-opus-5-5", 1, true)
			wantRequests := 1
			if tc.fallback {
				wantRequests++
			}
			if requests != wantRequests || check.Pass != tc.fallback || !tc.fallback && !strings.Contains(check.Detail, tc.reason) {
				t.Fatalf("check=%+v requests=%d", check, requests)
			}
		})
	}
}

func TestV13StructuredFallbackSharesAttemptsAndPreservesFinalReason(t *testing.T) {
	for _, tc := range []struct {
		name             string
		retries, first   int
		fallback, legacy bool
	}{
		{"retry disabled", 0, 1, false, false},
		{"budget already used", 1, 2, false, false},
		{"with remaining attempt", 3, 1, true, false},
		{"old report", 0, 1, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			if !tc.legacy {
				ctx = gateway.WithLogicalRetryPolicy(ctx, tc.retries)
			}
			calls := 0
			caller := funcCaller(func(ctx context.Context, body map[string]any, _ string, _ int) (Result, error) {
				calls++
				if body["output_config"] != nil {
					for range tc.first {
						gateway.RecordLogicalAttempt(ctx)
					}
					return Result{Status: 400, Err: "output_config.format was rejected"}, nil
				}
				if gateway.UsesLogicalRetryPolicy(ctx) && gateway.LogicalRequestAttempts(ctx) != 1 {
					t.Fatalf("fallback received independent scope")
				}
				gateway.RecordLogicalAttempt(ctx)
				return Result{}, errors.New("回包读取失败：连接关闭")
			})
			check := structuredOutput(ctx, caller, "claude-opus-5-5", 1, true)
			if tc.fallback && !tc.legacy {
				if calls != 2 || !check.Skipped || !strings.Contains(check.Detail, "连接关闭") {
					t.Fatalf("lost actual fallback error: check=%+v calls=%d", check, calls)
				}
			} else if calls != 1 && !tc.legacy || calls != 2 && tc.legacy || !strings.Contains(check.Detail, "output_config.format was rejected") {
				t.Fatalf("changed blocked or old fallback: check=%+v calls=%d", check, calls)
			}
		})
	}
}

func TestV13DeepUsageOnlyExcludesExplicitlyUnobservableChecks(t *testing.T) {
	ctx := gateway.WithLogicalRetryPolicy(t.Context(), 0)
	for _, tc := range []struct {
		name                         string
		run                          func(context.Context, Caller, string, int) Check
		result                       Result
		pass, skipped, notObservable bool
		detail                       string
	}{
		{"PDF cache read and both writes", pdfBilling, Result{Status: 200, InputTokens: 1, CacheRead: 500, CacheCreation5m: 100, CacheCreation1h: 199, CacheUsageValid: true}, true, false, false, "800"},
		{"PDF sufficient partial usage", pdfBilling, Result{Status: 200, InputTokens: 1, CacheRead: 801}, true, false, false, "802"},
		{"PDF insufficient partial usage", pdfBilling, Result{Status: 200, InputTokens: 1, CacheRead: 50}, false, true, false, "完整"},
		{"PDF lower complete usage", pdfBilling, Result{Status: 200, InputTokens: 51, CacheUsageValid: true}, false, false, false, "51"},
		{"compression complete input below trigger", compact, Result{Status: 200, InputTokens: 1, CacheRead: 200, CacheUsageValid: true}, false, true, true, "未达到"},
		{"compression complete above trigger", compact, Result{Status: 200, InputTokens: 1, CacheRead: 50000, CacheUsageValid: true}, false, true, false, "未观察到"},
		{"compression missing usage", compact, Result{Status: 200, InputTokens: 1}, false, true, false, "完整"},
		{"compression event despite missing usage", compact, Result{Status: 200, HasCompaction: true}, true, false, false, "compaction"},
		{"compression refused with low usage", compact, Result{Status: 200, InputTokens: 1, CacheUsageValid: true, StopReason: "refusal"}, false, true, false, "拒绝"},
		{"compression event despite refusal", compact, Result{Status: 200, HasCompaction: true, StopReason: "refusal"}, true, false, false, "compaction"},
		{"cleanup event despite missing usage", contextManagement, Result{Status: 200, AppliedEdits: 1}, true, false, false, "applied_edits=1"},
		{"cleanup event not observed", contextManagement, Result{Status: 200, InputTokens: 3700}, false, true, false, "未观察到"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			caller := funcCaller(func(context.Context, map[string]any, string, int) (Result, error) {
				calls++
				return tc.result, nil
			})
			check := tc.run(ctx, caller, "claude-opus-5-5", 1)
			if calls != 1 || check.Pass != tc.pass || check.Skipped != tc.skipped ||
				isNotObservable(t, check) != tc.notObservable || !strings.Contains(check.Detail, tc.detail) {
				t.Fatalf("check=%+v calls=%d", check, calls)
			}
		})
	}
}

func TestHiUsageRejectsIncompleteV13ResponseBeforeUsingKnownOrUnknownReference(t *testing.T) {
	for _, sample := range []struct {
		stop, text, detail string
	}{
		{"refusal", "Hello", "拒绝"},
		{"length", "Hello", "输出上限"},
		{"max_tokens", "Hello", "输出上限"},
		{"incomplete", "Hello", "未完成"},
		{"end_turn", " ", "没有返回"},
	} {
		for _, baseline := range []struct {
			model         string
			total, cached int
		}{
			{"claude-opus-5-5", 10, 0},
			{"claude-opus-5-5", 80, 15},
			{"claude-unknown", 10, 5},
			{"claude-unknown", 80, 15},
		} {
			t.Run(fmt.Sprintf("%s/%s/%d", sample.stop, baseline.model, baseline.total), func(t *testing.T) {
				c := &fakeCaller{result: Result{Status: 200, Answer: sample.text, StopReason: sample.stop, InputTokens: baseline.total - baseline.cached, CacheRead: baseline.cached, CacheUsageValid: true}}
				ctx := gateway.WithLogicalRetryPolicy(t.Context(), 1)
				if check := hiUsage(ctx, c, baseline.model, 1); check.Pass || !check.Skipped || check.NotObservable || !strings.Contains(check.Detail, sample.detail) {
					t.Fatalf("incomplete hi response became scoring evidence: %+v", check)
				}
				if check := hiUsage(t.Context(), c, baseline.model, 1); baseline.model == "claude-opus-5-5" && baseline.total == 10 && !check.Pass {
					t.Fatalf("legacy hi response rule changed: %+v", check)
				}
			})
		}
	}
}

func TestV13HiAndSignatureRequireUsableEvidenceToExclude(t *testing.T) {
	ctx := gateway.WithLogicalRetryPolicy(t.Context(), 0)
	hi := func(model string, result Result) Check {
		return hiUsage(ctx, &fakeCaller{result: result}, model, 1)
	}
	if check := hi("claude-unknown", Result{Status: 200, Answer: "Hello", InputTokens: 10, CacheUsageValid: true}); !check.Skipped || !isNotObservable(t, check) {
		t.Fatalf("valid hi without reference should be excluded: %+v", check)
	}
	for _, check := range []Check{
		hi("claude-unknown", Result{Status: 200, Answer: "Hello"}),
		hi("claude-opus-5-5", Result{Status: 200, Answer: "Hello", InputTokens: 9, CacheUsageValid: true}),
	} {
		if !check.Skipped || isNotObservable(t, check) {
			t.Fatalf("insufficient hi evidence must remain unknown: %+v", check)
		}
	}
	if check := hi("claude-unknown", Result{Status: 200, Answer: "Hello", InputTokens: 100}); check.Skipped || check.Pass {
		t.Fatalf("strong hi anomaly was discarded: %+v", check)
	}
	for _, tc := range []struct {
		name, first, second    string
		skipped, notObservable bool
	}{
		{"two authentic undated signatures", buildTestV4Sig(1), buildTestV4Sig(2), true, true},
		{"one authentic undated signature", buildTestV4Sig(1), "", true, false},
		{"identical signature", buildTestV4Sig(1), buildTestV4Sig(1), false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			caller := funcCaller(func(ctx context.Context, _ map[string]any, _ string, _ int) (Result, error) {
				if gateway.LogicalRequestAttempts(ctx) != 0 {
					t.Fatal("two independent signature samples share a budget")
				}
				gateway.RecordLogicalAttempt(ctx)
				calls++
				if calls == 1 {
					return Result{Status: 200, Signature: tc.first}, nil
				}
				return Result{Status: 200, Signature: tc.second}, nil
			})
			check := signatureFresh(ctx, caller, "claude-opus-5-5", Options{UseV12ProbeRules: true}, 1)
			if calls != 2 || check.Pass || check.Skipped != tc.skipped || isNotObservable(t, check) != tc.notObservable {
				t.Fatalf("check=%+v calls=%d", check, calls)
			}
		})
	}
}

func TestV13SignatureLimitsCompatibilityFallbackAndReportsActualFailure(t *testing.T) {
	for _, tc := range []struct {
		name, reason string
		firstSends   int
		stale        bool
	}{
		{"compatibility attempt fails", "读取旧格式回包时连接关闭", 1, false},
		{"no third attempt after gateway retry", "不支持 adaptive thinking", 2, false},
		{"confirmed stale signature with failed other sample", "读取旧格式回包时连接关闭", 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := gateway.WithLogicalRetryPolicy(t.Context(), 3)
			calls := 0
			caller := funcCaller(func(ctx context.Context, body map[string]any, _ string, _ int) (Result, error) {
				calls++
				prompt := body["messages"].([]any)[0].(map[string]any)["content"].(string)
				if strings.HasPrefix(prompt, "41") {
					if gateway.LogicalRequestAttempts(ctx) != 0 {
						t.Fatal("second sample must start with an independent budget")
					}
					gateway.RecordLogicalAttempt(ctx)
					at := time.Now()
					if tc.stale {
						at = at.Add(-time.Hour)
					}
					return Result{Status: 200, Signature: buildTestAnthropicSig(2, "claude-opus-5-5", at.Unix(), 1)}, nil
				}
				if body["thinking"].(map[string]any)["type"] == "adaptive" {
					for range tc.firstSends {
						gateway.RecordLogicalAttempt(ctx)
					}
					return Result{Status: 400, Err: "不支持 adaptive thinking"}, nil
				}
				if gateway.LogicalRequestAttempts(ctx) != 1 {
					t.Fatal("compatibility request used a fresh scope or exceeded the budget")
				}
				gateway.RecordLogicalAttempt(ctx)
				return Result{}, errors.New("读取旧格式回包时连接关闭")
			})
			check := signatureFresh(ctx, caller, "claude-opus-5-5", Options{UseV12ProbeRules: true}, 1)
			wantCalls := 2
			if tc.firstSends == 1 {
				wantCalls++
			}
			if calls != wantCalls || check.Pass || check.Skipped == tc.stale ||
				!strings.Contains(check.Detail, tc.reason) || !strings.Contains(check.Detail, "已尝试 2 次") {
				t.Fatalf("check=%+v calls=%d", check, calls)
			}
			if tc.stale && !strings.Contains(check.Detail, "历史/缓存复签") {
				t.Fatalf("lost confirmed stale signature: %+v", check)
			}
		})
	}
}

func TestHubSignatureSamplesOwnTheirCompatibilityAttempts(t *testing.T) {
	var calls atomic.Int32
	caller := funcCaller(func(ctx context.Context, body map[string]any, beta string, timeout int) (Result, error) {
		switch prompt := content(body); {
		case strings.HasPrefix(prompt, "17*19"):
			calls.Add(1)
			previous := gateway.LogicalRequestAttempts(ctx)
			gateway.RecordLogicalAttempt(ctx)
			if body["thinking"].(map[string]any)["type"] == "adaptive" {
				if previous != 0 {
					t.Error("first sample inherited another budget")
				}
				return Result{Status: 400, Err: "不支持 adaptive thinking"}, nil
			}
			if previous != 1 {
				t.Error("the fallback did not share the first sample's budget")
			}
			return Result{Status: 200, Signature: buildTestAnthropicSig(2, "claude-opus-5-5", time.Now().Add(-time.Hour).Unix(), 1)}, nil
		case strings.HasPrefix(prompt, "41*43"):
			calls.Add(1)
			if gateway.LogicalRequestAttempts(ctx) != 0 {
				t.Error("second sample inherited another budget")
			}
			gateway.RecordLogicalAttempt(ctx)
			return Result{}, errors.New("fixture second sample unavailable")
		default:
			return scriptedCaller{}.PostMessagesRaw(ctx, body, beta, timeout)
		}
	})
	v, err := RunHubWithOptions(gateway.WithHubV14RetryPolicy(t.Context(), 1), caller, "claude-opus-5-5", Options{UseV12ProbeRules: true}, 1)
	if err != nil || len(v.Checks) != 10 {
		t.Fatal(err, len(v.Checks))
	}
	check := v.Checks[2]
	if calls.Load() != 3 || check.Pass || check.Skipped || check.Status != 200 || !strings.Contains(check.Detail, "历史/缓存复签") || !strings.Contains(check.Detail, "第二个签名样本请求失败") || !strings.Contains(check.Detail, "fixture second sample unavailable") {
		t.Fatalf("attempts %d, signature result %+v", calls.Load(), check)
	}
}

func TestV13EffortSameSamplesDescribeObservationAndRemainFailed(t *testing.T) {
	ctx := gateway.WithLogicalRetryPolicy(t.Context(), 0)
	check := effortScaling(ctx, &fakeCaller{result: Result{Status: 200, OutputTokens: 28}}, "claude-opus-5-5", 1, 0)
	if check.Pass || check.Skipped || !strings.Contains(check.Detail, "28 和 28") || !strings.Contains(check.Detail, "未观察到") {
		t.Fatalf("same effort samples = %+v", check)
	}
}

func TestSignatureCompatibilityRequiresAnExplicitV13ModeRejection(t *testing.T) {
	for _, tc := range []struct {
		name, reason  string
		status        int
		v13, fallback bool
	}{
		{"explicit adaptive rejection", "adaptive thinking is not supported on this model", 400, true, true},
		{"explicit required mode", "thinking.type: Input should be 'enabled' or 'disabled'", 422, true, true},
		{"unrelated validation error", "system is required", 400, true, false},
		{"adaptive label without compatibility evidence", "adaptive thinking request has malformed messages", 400, true, false},
		{"invalid signature", "Invalid signature in adaptive thinking block", 400, true, false},
		{"old arbitrary 400", "system is required", 400, false, true},
		{"old 422 unchanged", "adaptive thinking is not supported", 422, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			if tc.v13 {
				ctx = gateway.WithLogicalRetryPolicy(ctx, 1)
			}
			fallbacks := 0
			c := funcCaller(func(ctx context.Context, body map[string]any, _ string, _ int) (Result, error) {
				gateway.RecordLogicalAttempt(ctx)
				if content(body) == "41*43 等于多少？直接给结果。" {
					return Result{Status: 200, Signature: buildTestV4Sig(2)}, nil
				}
				mode := body["thinking"].(map[string]any)["type"]
				if mode == "enabled" {
					fallbacks++
					return Result{Status: 200, Signature: buildTestV4Sig(1)}, nil
				}
				return Result{Status: tc.status, Err: tc.reason}, nil
			})
			check := signatureFresh(ctx, c, "claude-opus-5-5", Options{UseV12ProbeRules: true}, 1)
			if (fallbacks == 1) != tc.fallback || fallbacks > 1 {
				t.Fatalf("fallbacks=%d check=%+v", fallbacks, check)
			}
			if tc.v13 && !tc.fallback && (!check.Skipped || !strings.Contains(check.Detail, tc.reason)) {
				t.Fatalf("lost original rejection: %+v", check)
			}
		})
	}
}

func TestV13StaleSignatureRemainsConfirmedWhenLaterSampleIsUnavailable(t *testing.T) {
	ctx := gateway.WithLogicalRetryPolicy(t.Context(), 1)
	c := funcCaller(func(_ context.Context, body map[string]any, _ string, _ int) (Result, error) {
		if strings.HasPrefix(content(body), "17*19") {
			return Result{Status: 200, Signature: buildTestAnthropicSig(2, "claude-opus-5", time.Now().Add(-time.Hour).Unix(), 1)}, nil
		}
		return Result{Status: 503, Err: "second sample unavailable"}, nil
	})
	check := signatureFresh(ctx, c, "claude-opus-5", Options{UseV12ProbeRules: true}, 1)
	if check.Pass || check.Skipped || check.Status != 200 ||
		!strings.Contains(check.Detail, "历史/缓存复签") || !strings.Contains(check.Detail, "HTTP 503 second sample unavailable") {
		t.Fatalf("later failure overrode confirmed signature evidence: %+v", check)
	}
}

func TestDeepV13KeepsTemporaryStatusesAndLastUpstreamReason(t *testing.T) {
	probes := map[string]func(context.Context, Caller, string, int) Check{
		"binding": func(ctx context.Context, c Caller, model string, timeout int) Check {
			return binding(ctx, c, model, Options{Signature: "fixture"}, timeout)
		},
		"compact": compact, "cleanup": contextManagement, "pdf": pdfBilling, "hi": hiUsage, "system": systemPassthrough, "injection": behaviorInjection,
		"effort": func(ctx context.Context, c Caller, model string, timeout int) Check {
			return effortScaling(ctx, c, model, timeout, 0)
		},
		"structured": func(ctx context.Context, c Caller, model string, timeout int) Check {
			return structuredOutput(ctx, c, model, timeout, true)
		},
		"signature": func(ctx context.Context, c Caller, model string, timeout int) Check {
			return signatureFresh(ctx, c, model, Options{UseV12ProbeRules: true}, timeout)
		},
	}
	for name, run := range probes {
		t.Run(name, func(t *testing.T) {
			for _, status := range []int{408, 409, 425, 429, 503} {
				t.Run(fmt.Sprint(status), func(t *testing.T) {
					ctx := gateway.WithLogicalRetryPolicy(t.Context(), 1)
					res := Result{Status: status, Err: "last reported reason from https://relay.example.com/route"}
					check := run(ctx, &fakeCaller{result: res}, "claude-opus-5-5", 1)
					if check.Pass || !check.Skipped || check.NotObservable || check.Status != status ||
						!strings.Contains(check.Detail, "last reported reason") || strings.Contains(check.Detail, "relay.example.com") {
						t.Fatalf("temporary probe result: %+v", check)
					}
				})
			}
		})
	}
	ctx := gateway.WithLogicalRetryPolicy(t.Context(), 1)
	highOnly := funcCaller(func(_ context.Context, body map[string]any, _ string, _ int) (Result, error) {
		if body["output_config"].(map[string]string)["effort"] == "high" {
			return Result{Status: 425, Err: "high effort sample not ready"}, nil
		}
		return Result{Status: 200, OutputTokens: 20}, nil
	})
	if check := effortScaling(ctx, highOnly, "claude-opus-5-5", 1, 0); !check.Skipped || !strings.Contains(check.Detail, "high effort sample not ready") {
		t.Fatalf("lost high sample response: %+v", check)
	}
	for _, run := range []func(context.Context, Caller, string, int) Check{compact, contextManagement, pdfBilling} {
		stableError := &fakeCaller{result: Result{Status: 422, Err: "block type rejected"}}
		if check := run(ctx, stableError, "claude-opus-5-5", 1); check.Pass || check.Skipped || !strings.Contains(check.Detail, "block type rejected") {
			t.Fatalf("lost definitive rejection: %+v", check)
		}
		oldErr := &fakeCaller{result: Result{Status: 409, Err: "old conflict detail"}}
		if check := run(t.Context(), oldErr, "claude-opus-5-5", 1); check.Pass || check.Skipped {
			t.Fatalf("legacy conflict handling changed: %+v", check)
		}
	}
	if check := pdfBilling(ctx, &fakeCaller{result: Result{Status: 503}}, "claude-opus-5-5", 1); !strings.Contains(check.Detail, "上游未说明原因") {
		t.Fatalf("missing upstream reason did not get a fallback: %+v", check)
	}
}
