package claudecheck

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/kiss-kedaya/chanshui/internal/gateway"
)

// Result mirrors the fields the deep checks read from a Messages response.
type Result struct {
	CacheUsageValid      bool
	InputCacheUsageValid bool
	Status               int
	Err                  string
	Answer               string
	StopReason           string
	Transforms           []string
	// HasInputTransformations reports whether the upstream sent the field at
	// all; official Anthropic does not, so absence cannot mean "dropped".
	HasInputTransformations bool
	InputTokens             int
	OutputTokens            int
	ThinkingTokens          int
	OutputReported          bool
	ThinkingReported        bool
	ThinkingLen             int
	CacheRead               int
	CacheCreation5m         int
	CacheCreation1h         int
	Signature               string
	HasCompaction           bool
	AppliedEdits            int
	ClearedInputTokens      int
}

// Caller posts one Messages body with an optional beta header.
type Caller interface {
	PostMessagesRaw(ctx context.Context, body map[string]any, beta string, timeoutSeconds int) (Result, error)
}

// Check is one deep-check outcome.
type Check struct {
	Name          string `json:"name"`
	Title         string `json:"title"`
	Pass          bool   `json:"pass"`
	Skipped       bool   `json:"skipped,omitempty"`
	NotObservable bool   `json:"not_observable,omitempty"`
	Status        int    `json:"status,omitempty"`
	Detail        string `json:"detail,omitempty"`
}

// Verdict is the deep Claude audit.
type Verdict struct {
	Checks []Check `json:"checks"`
	Note   string  `json:"note"`
	Error  string  `json:"error,omitempty"`
}

// Options carries optional prior thinking turn context into RunWithOptions.
type Options struct {
	Signature           string
	SignatureCapturedAt time.Time
	ThinkingText        string
	PriorUser           string
	EffortMaxTokens     int
	UseV12ProbeRules    bool
	UseV15ProbeRules    bool
}

const (
	bindingBeta       = "thinking-binding-controls-2026-08-01"
	compactBeta       = "compact-2026-01-12"
	compactEdit       = "compact_20260112"
	contextMgmtBeta   = "context-management-2025-06-27"
	structuredBeta    = "structured-outputs-2025-11-13"
	effortBeta        = "effort-2025-11-24"
	compactTriggerTok = 50000
	deepConcurrency   = 3
)

// Run executes the channel-fingerprint and beta/capability Claude checks.
// Kept for backwards compatibility; callers with verbatim ThinkingText can use
// RunWithOptions.
func Run(ctx context.Context, c Caller, model, signature, priorUser string, timeoutSeconds int) (Verdict, error) {
	return RunWithOptions(ctx, c, model, Options{Signature: signature, PriorUser: priorUser}, timeoutSeconds)
}

// RunWithOptions executes all deep Claude checks with bounded concurrency while
// preserving deterministic check order.
func RunWithOptions(ctx context.Context, c Caller, model string, opts Options, timeoutSeconds int) (Verdict, error) {
	return runWithOptions(ctx, c, model, opts, timeoutSeconds, false)
}

// RunHubWithOptions schedules both signature samples alongside other deep checks.
func RunHubWithOptions(ctx context.Context, c Caller, model string, opts Options, timeoutSeconds int) (Verdict, error) {
	return runWithOptions(ctx, c, model, opts, timeoutSeconds, true)
}

func runWithOptions(ctx context.Context, c Caller, model string, opts Options, timeoutSeconds int, parallelSignatures bool) (Verdict, error) {
	v := Verdict{Note: "深度体检跑渠道指纹（hi 用量、行为注入、现签/复签、system 透传）加高级能力与 beta 项（结构化输出、effort 实效、上下文清理、PDF 按页计费、thinking 绑定、上下文压缩）。签名解码和协议严格性在常规检测里。"}
	tasks := []func() Check{
		func() Check { return hiUsageWithRules(ctx, c, model, timeoutSeconds, opts.UseV15ProbeRules) },
		func() Check { return behaviorInjectionWithRules(ctx, c, model, timeoutSeconds, opts.UseV15ProbeRules) },
		func() Check { return signatureFresh(ctx, c, model, opts, timeoutSeconds) },
		func() Check { return systemPassthrough(ctx, c, model, timeoutSeconds) },
		func() Check { return structuredOutput(ctx, c, model, timeoutSeconds, opts.UseV12ProbeRules) },
		func() Check { return effortScaling(ctx, c, model, timeoutSeconds, opts.EffortMaxTokens) },
		func() Check { return contextManagement(ctx, c, model, timeoutSeconds) },
		func() Check { return pdfBilling(ctx, c, model, timeoutSeconds) },
		func() Check { return binding(ctx, c, model, opts, timeoutSeconds) },
		func() Check { return compact(ctx, c, model, timeoutSeconds) },
	}
	checks := make([]Check, len(tasks))
	sem := make(chan struct{}, deepConcurrency)
	var wg sync.WaitGroup
	schedule := func(fn func()) {
		wg.Go(func() {
			sem <- struct{}{}
			defer func() { <-sem }()
			fn()
		})
	}
	const signatureIndex = 2
	var replies [len(signaturePrompts)]signatureReply
	for i, fn := range tasks {
		if parallelSignatures && i == signatureIndex {
			// Each sample occupies one slot. No slot is held while waiting for both.
			for j, prompt := range signaturePrompts {
				schedule(func() { replies[j] = askSignature(ctx, c, model, prompt, timeoutSeconds) })
			}
			continue
		}
		schedule(func() { checks[i] = fn() })
	}
	wg.Wait()
	if parallelSignatures {
		checks[signatureIndex] = signatureFreshResult(ctx, opts, replies[0], replies[1])
	}
	v.Checks = checks
	return v, nil
}

func binding(ctx context.Context, c Caller, model string, opts Options, timeoutSeconds int) Check {
	check := Check{Name: "thinking_binding", Title: "thinking block 绑定"}
	if strings.TrimSpace(opts.Signature) == "" {
		check.Skipped = true
		check.Detail = "没有可用签名，跳过绑定校验"
		return check
	}
	priorUser := opts.PriorUser
	if strings.TrimSpace(priorUser) == "" {
		priorUser = "请仔细分析后，必须调用 get_weather 查询北京天气。"
	}
	body := map[string]any{
		"model":      model,
		"max_tokens": 4096,
		"system":     "你是天气助手 v2（system 已变更）。",
		"thinking": map[string]any{
			"type":          "adaptive",
			"block_binding": map[string]string{"prefix_mismatch_behavior": "drop_block"},
		},
		"output_config": map[string]string{"effort": "high"},
		"tools": []any{map[string]any{
			"name":        "get_weather",
			"description": "Get the current weather for a city.",
			"input_schema": map[string]any{
				"type":       "object",
				"properties": map[string]any{"city": map[string]string{"type": "string"}},
				"required":   []string{"city"},
			},
		}},
		"messages": []any{
			map[string]any{"role": "user", "content": priorUser},
			map[string]any{"role": "assistant", "content": []any{
				map[string]any{"type": "thinking", "thinking": opts.ThinkingText, "signature": opts.Signature},
				map[string]any{"type": "tool_use", "id": "toolu_bdrk_01EbDQrcMUtxWVRDawp6yUfx", "name": "get_weather", "input": map[string]string{"city": "北京"}},
			}},
			map[string]any{"role": "user", "content": []any{
				map[string]any{"type": "tool_result", "tool_use_id": "toolu_bdrk_01EbDQrcMUtxWVRDawp6yUfx", "content": "sunny, 26C"},
			}},
		},
	}
	ctx = gateway.WithLogicalRequest(ctx)
	fallback := func(status int, reason string) bool {
		return opts.UseV15ProbeRules && gateway.ParameterRejection(status, reason) &&
			!gateway.RejectsAdaptiveThinking(status, reason) && gateway.RejectsRequestOption(reason, "effort", "output_config")
	}
	res, err := c.PostMessagesRaw(gateway.WithRetryFallback(ctx, fallback), body, bindingBeta, timeoutSeconds)
	if err == nil && gateway.LogicalRequestAllowed(ctx) && fallback(res.Status, res.Err) {
		gateway.RecordLogicalFailure(ctx, res.httpFailure())
		delete(body, "output_config")
		res, err = c.PostMessagesRaw(ctx, body, bindingBeta, timeoutSeconds)
	}
	if err != nil {
		check.Skipped = true
		check.Detail = err.Error()
		return check
	}
	check.Status = res.Status
	switch {
	case res.Status != 200:
		check.rejectHTTP(ctx, res)
	case contains(res.Transforms, "thinking_dropped"):
		check.Pass = true
		check.Detail = "前缀变更后思维链被丢弃（thinking_dropped）"
	case !res.HasInputTransformations:
		check.Skipped = true
		check.Detail = "响应没有 input_transformations 字段（官方直连口径），这项无法用该字段判定"
	default:
		check.Detail = "响应有 input_transformations 但没有 thinking_dropped：" + strings.Join(res.Transforms, ",")
	}
	return check
}

func compact(ctx context.Context, c Caller, model string, timeoutSeconds int) Check {
	check := Check{Name: "context_compact", Title: "上下文压缩"}
	body := map[string]any{
		"model":      model,
		"max_tokens": 2048,
		"system":     "你是一个智能助理",
		"messages": []any{map[string]any{
			"role":    "user",
			"content": compactCorpus(compactTriggerTok),
		}},
		"context_management": map[string]any{
			"edits": []any{map[string]any{
				"type":                   compactEdit,
				"trigger":                map[string]any{"type": "input_tokens", "value": compactTriggerTok},
				"pause_after_compaction": true,
			}},
		},
	}
	res, err := postWithCompletionValidation(ctx, c, body, compactBeta, timeoutSeconds, func(res Result) error {
		if strings.EqualFold(res.StopReason, "compaction") || res.HasCompaction {
			return nil
		}
		return res.completionError(2048)
	})
	if err != nil {
		check.Skipped = true
		check.Detail = err.Error()
		return check
	}
	check.Status = res.Status
	switch {
	case res.Status != 200:
		check.rejectHTTP(ctx, res)
	case strings.EqualFold(res.StopReason, "compaction"):
		check.Pass = true
		check.Detail = fmt.Sprintf("stop_reason=compaction（输入 %d tokens）", res.InputTokens)
	case res.HasCompaction:
		check.Pass = true
		check.Detail = fmt.Sprintf("返回 compaction 块（输入 %d tokens）", res.InputTokens)
	case gateway.UsesLogicalRetryPolicy(ctx):
		check.Skipped = true
		interruption := res.interruption()
		total, valid := res.totalInput()
		switch {
		case interruption != "":
			check.Detail = "本次未观察到压缩事件：" + interruption + "。请核查上游回包后补测。"
		case !valid || !res.CacheUsageValid:
			check.Detail = "本次未观察到压缩事件，回包没有完整输入用量。请核查上游回包后补测。"
		case total < compactTriggerTok:
			check.NotObservable = true
			check.Detail = fmt.Sprintf("本次输入 %d tokens，未达到 %d tokens 的压缩触发条件。", total, compactTriggerTok)
		default:
			check.Detail = fmt.Sprintf("本次输入 %d tokens，未观察到压缩事件。请核查上游回包后补测。", total)
		}
	default:
		check.Detail = "stop_reason=" + res.StopReason
	}
	return check
}

func (res Result) totalInput() (int, bool) {
	cache, valid := gateway.AddCacheCounts(res.CacheCreation5m, res.CacheCreation1h)
	if !valid {
		return 0, false
	}
	cache, valid = gateway.AddCacheCounts(cache, res.CacheRead)
	if !valid {
		return 0, false
	}
	return gateway.AddCacheCounts(res.InputTokens, cache)
}

func (res Result) httpFailure() string {
	reason := gateway.UpstreamErrorDetail(res.Err, "")
	if reason == "" {
		reason = "上游未说明原因"
	}
	return fmt.Sprintf("HTTP %d %s", res.Status, reason)
}

// completionError is limited to checks that require a completed benign
// response. A valid measurement or event may not require a complete answer.
func (res Result) completionError(budget int) error {
	m := gateway.Metrics{StopReason: res.StopReason, Answer: res.Answer, OutputTokens: res.OutputTokens, OutputReported: res.OutputReported}
	if res.ThinkingReported {
		m.CacheUsage = &gateway.CacheUsage{Thinking: gateway.CacheCount{State: gateway.CacheCountValid, Value: res.ThinkingTokens}}
	}
	return gateway.IncompleteAnswerError(m, budget)
}

// postWithCompletionValidation shares the original logical attempt scope and
// retries only delivery failures already identified by the named benign check.
// It does not change the request body or seek a different verdict.
func postWithCompletionValidation(ctx context.Context, c Caller, body map[string]any, beta string, timeoutSeconds int, validate func(Result) error) (Result, error) {
	ctx = gateway.WithLogicalRequest(ctx)
	for retry := false; ; retry = true {
		before := gateway.LogicalRequestAttempts(ctx)
		res, err := c.PostMessagesRaw(ctx, body, beta, timeoutSeconds)
		if !gateway.UsesHubV14RetryPolicy(ctx) || err != nil || res.Status != 200 {
			if retry && !gateway.UsesHubV15RetryPolicy(ctx) && err == nil && res.Status != 200 {
				return res, fmt.Errorf("%s", gateway.LogicalFailureDetail(ctx, res.httpFailure(), ""))
			}
			return res, err
		}
		completionErr := validate(res)
		if completionErr == nil {
			return res, nil
		}
		reason := completionErr.Error()
		if gateway.UsesHubV15RetryPolicy(ctx) {
			reason = "HTTP 200：" + reason
		}
		gateway.RecordLogicalFailure(ctx, reason)
		stop := ""
		if gateway.LogicalRequestAttempts(ctx) == before {
			stop = "后续请求未获准发送"
		} else if gateway.ShouldRetryLogicalRequest(ctx, res.Status, completionErr) {
			if waitErr := gateway.WaitHubV15Retry(ctx, res.Status); waitErr == nil {
				continue
			} else {
				stop = waitErr.Error()
			}
		}
		return res, fmt.Errorf("%s", gateway.LogicalFailureDetail(ctx, reason, stop))
	}
}

func (res Result) interruption() string {
	switch strings.ToLower(strings.TrimSpace(res.StopReason)) {
	case "refusal":
		return "模型拒绝生成回答"
	case "max_tokens", "length":
		return "回答达到输出上限"
	case "incomplete":
		return "上游标记回答未完成"
	default:
		return ""
	}
}

func (check *Check) rejectHTTP(ctx context.Context, res Result) {
	check.Status = res.Status
	check.Skipped = unstable(ctx, res.Status)
	switch {
	case gateway.UsesLogicalRetryPolicy(ctx):
		check.Detail = fmt.Sprintf("上游请求未完成（%s）。请核查该接口的回包后补测。", res.httpFailure())
	case check.Skipped:
		check.Detail = "上游不可用/限流（HTTP " + fmt.Sprint(res.Status) + "），按不定处理"
	default:
		check.Detail = "HTTP " + fmt.Sprint(res.Status) + " " + clip(res.Err, 160)
	}
}

// compactCorpus builds a record list long enough to cross the trigger. About
// four characters per token keeps the estimate within ~10% of the real count.
func compactCorpus(tokens int) string {
	target := tokens * 4
	var b strings.Builder
	b.Grow(target + 256)
	line := 0
	for b.Len() < target {
		line++
		fmt.Fprintf(&b, "Record %d: the quick brown fox jumps over the lazy dog near warehouse %d, shipment status pending, priority level %d.\n", line, line%97, line%5)
	}
	return b.String()
}

// unstable marks statuses that say nothing about the channel: outages, rate
// limits and timeouts. The fingerprint spec calls these 不定 instead of fail.
func unstable(ctx context.Context, status int) bool {
	if gateway.UsesLogicalRetryPolicy(ctx) && status >= 400 && status < 500 {
		return !gateway.PermanentRequestError(status)
	}
	return status >= 500 || status == 429 || status == 408
}

func contains(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func clip(s string, n int) string {
	r := []rune(s)
	if len(r) > n {
		return string(r[:n])
	}
	return s
}
