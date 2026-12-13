package api

import (
	"context"
	"encoding/json"
	"github.com/kiss-kedaya/chanshui/internal/cacheforce"
	"github.com/kiss-kedaya/chanshui/internal/claudecheck"
	"github.com/kiss-kedaya/chanshui/internal/deepseekcheck"
	"github.com/kiss-kedaya/chanshui/internal/gateway"
	"github.com/kiss-kedaya/chanshui/internal/gptcheck"
	"github.com/kiss-kedaya/chanshui/internal/iq"
	"github.com/kiss-kedaya/chanshui/internal/kimicheck"
	"github.com/kiss-kedaya/chanshui/internal/thinking"
	"github.com/kiss-kedaya/chanshui/internal/tokeninflation"
	"time"
)

func (r *ProbeRunner) Preflight(ctx context.Context, g gateway.Client, q Request) (string, string) {
	return r.server.preflight(ctx, g, q)
}
func (r *ProbeRunner) FinishQuestion(ctx context.Context, g gateway.Client, q Request, item iq.Question, m gateway.Metrics, err error) (QuestionResult, error) {
	text := m.Answer
	if text == "" && gateway.IsClaude(q.Model) {
		text = m.ThinkingText
	}
	return r.server.finishQuestion(ctx, g, q, item, m, err, text)
}
func (r *ProbeRunner) ThinkingWithSeed(ctx context.Context, g gateway.Client, q Request, seed *thinking.Seed) (any, error) {
	g.Mode = "anthropic"
	if seed != nil {
		return thinking.CheckWithSeed(ctx, thinkAdapter{g, q.Timeout}, q.Model, *seed)
	}
	return thinking.Check(ctx, thinkAdapter{g, q.Timeout}, q.Model)
}
func (r *ProbeRunner) Special(ctx context.Context, g gateway.Client, q Request, kind string, opts claudecheck.Options, ds deepseekcheck.Options) (any, error) {
	switch kind {
	case "claude_deep":
		opts.EffortMaxTokens = q.OutputTokens
		opts.UseV12ProbeRules = g.UseV12ProbeRules
		opts.UseV15ProbeRules = g.UseV15ProbeRules
		return claudecheck.RunWithOptions(ctx, deepAdapter{g, q.Timeout}, q.Model, opts, q.Timeout)
	case "cache_force":
		return cacheforce.RunWithProbeRules(ctx, cacheForceAdapter{g}, q.Model, q.Timeout, g.UseV12ProbeRules), nil
	case "deepseek_official":
		ds.UseV12ProbeRules = g.UseV12ProbeRules
		return deepseekcheck.Run(ctx, deepseekAdapter{g}, q.Model, ds, q.Timeout), nil
	case "gpt_official":
		return gptcheck.Run(ctx, g, q.Model, q.Timeout), ctx.Err()
	case "kimi_kvv":
		return kimicheck.Run(ctx, kimiAdapter{g}, q.Model, q.Timeout), nil
	case "token_inflation":
		return tokeninflation.Run(ctx, g, q.Model, q.Timeout)
	}
	return nil, nil
}
func HubThinkingSeed(paper []iq.Question, answers map[string]QuestionResult) (thinking.Seed, bool) {
	return bestQuestionSeed(paper, answers)
}
func HubDeepOptions(v thinking.Verdict) claudecheck.Options {
	return claudecheck.Options{Signature: v.Signature, ThinkingText: v.ThinkingText, PriorUser: v.PriorUser, SignatureCapturedAt: capturedAt(v.ReceivedAtMs)}
}
func HubConversationWarmup(model string) string { return convSystem + "\n\n" + convWarmup(model) }
func HubToolID(v any) string {
	raw, _ := json.Marshal(v)
	var root struct {
		Evidence json.RawMessage `json:"evidence"`
	}
	_ = json.Unmarshal(raw, &root)
	var list []gateway.ToolCall
	if json.Unmarshal(root.Evidence, &list) == nil && len(list) > 0 {
		return list[0].ID
	}
	var obj struct {
		Calls []gateway.ToolCall `json:"calls"`
	}
	if json.Unmarshal(root.Evidence, &obj) == nil && len(obj.Calls) > 0 {
		return obj.Calls[0].ID
	}
	return ""
}

func capturedAt(ms int64) time.Time {
	if ms <= 0 {
		return time.Time{}
	}
	return time.UnixMilli(ms)
}
