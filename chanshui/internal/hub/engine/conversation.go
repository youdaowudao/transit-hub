package engine

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"unicode/utf8"

	"github.com/kiss-kedaya/chanshui/internal/api"
	"github.com/kiss-kedaya/chanshui/internal/cachecheck"
	"github.com/kiss-kedaya/chanshui/internal/gateway"
	"github.com/kiss-kedaya/chanshui/internal/hub/questions"
)

type conversationState struct {
	runID        string
	history      []gateway.ConversationMessage
	historyBytes int
	historyFull  bool
	cacheSamples []cachecheck.Sample
	turns        []map[string]any
	expected     []string
	completed    int
	valid        bool
}

const conversationLimitReason = "本段对话的累计输入超过8MiB限制，本轮未发送；已保存前面的回答，请补测未完成题目。"

var errConversationLimit = errors.New(conversationLimitReason)

// Count escaped text and reserve room for the message envelope and optional
// cache marker before passing the history to the protocol encoders.
func conversationMessageBytes(content string) int {
	size := 130 // quotes plus message envelope
	for len(content) > 0 && size <= MaxResponseBytes {
		char, width := utf8.DecodeRuneInString(content)
		content = content[width:]
		switch {
		case char == '\b' || char == '\f' || char == '\n' || char == '\r' || char == '\t' || char == '"' || char == '\\':
			size += 2
		case char < 0x20 || char == '<' || char == '>' || char == '&' || char == '\u2028' || char == '\u2029' || char == utf8.RuneError && width == 1:
			size += 6
		default:
			size += width
		}
	}
	return size
}

func (c *conversationState) turn(ctx context.Context, g gateway.Client, model string, q questions.Generated, kind, prompt string, max, timeout int) (gateway.Metrics, error) {
	if c.historyFull {
		c.valid = false
		return gateway.Metrics{Err: conversationLimitReason}, errConversationLimit
	}
	promptBytes := conversationMessageBytes(prompt)
	system := api.HubConversationWarmup(model)
	fixedBytes := conversationMessageBytes(system) + conversationMessageBytes(model)
	if c.historyBytes+promptBytes+fixedBytes > MaxResponseBytes {
		c.valid = false
		c.historyFull = true
		c.history = nil
		return gateway.Metrics{Err: conversationLimitReason}, errConversationLimit
	}
	thinking := (*gateway.ThinkingConfig)(nil)
	if gateway.IsClaude(model) && kind == "question" {
		thinking = &gateway.ThinkingConfig{Type: "adaptive", Display: "summarized"}
	}
	req := gateway.CallRequest{Model: model, Prompt: prompt, History: append([]gateway.ConversationMessage(nil), c.history...), System: []gateway.SystemBlock{{Text: system}}, Thinking: thinking, MaxTokens: max, Stream: true, TimeoutSeconds: timeout, CaptureCacheUsage: true}
	if g.ProtocolFor(model) == "messages" {
		cachecheck.MarkConversation(&req)
	}
	ctx = gateway.WithLogicalRequest(ctx)
	v14 := gateway.UsesHubV14RetryPolicy(ctx)
	if v14 {
		req.Validate = func(m gateway.Metrics) error {
			if err := gateway.IncompleteAnswerError(m, max); err != nil {
				return err
			}
			if conversationText(m, model) == "" {
				return gateway.ErrPlainAnswerRequired
			}
			return nil
		}
	}
	m, err := g.CallMessages(ctx, req)
	text := conversationText(m, model)
	legacyFallback := err == nil && m.Err == "" && m.Status == 200 && text == "" && m.StopReason != "length" && m.StopReason != "max_tokens" &&
		(!gateway.UsesLogicalRetryPolicy(ctx) || m.StopReason != "refusal" && m.RefusalCategory == "")
	if gateway.LogicalRequestAllowed(ctx) && ((!v14 && legacyFallback) || (v14 && errors.Is(err, gateway.ErrPlainAnswerRequired))) {
		// The fallback is another real request owned by this item. Keep the
		// original history and cache breakpoints, and preserve both observations.
		if v14 {
			m.Err = "" // Valid usage from the empty-body compatibility observation.
		}
		c.record(m, q, "fallback")
		plain := req
		plain.Thinking, plain.SuppressDefaultEffort = nil, true
		if v14 {
			plain.Validate = func(m gateway.Metrics) error {
				m.Answer = conversationText(m, model)
				return gateway.RequiredAnswerError(m, max)
			}
		}
		m, err = g.CallMessages(ctx, plain)
		text = conversationText(m, model)
	}
	if err == nil && m.Err != "" {
		err = fmt.Errorf("%s", m.Err)
	}
	if err == nil && (m.StopReason == "length" || m.StopReason == "max_tokens" || text == "") {
		err = conversationBodyError(kind, m)
	}
	m.Answer = text
	if err != nil {
		c.valid = false
		m.Err = err.Error()
	}
	c.record(m, q, kind)
	if err == nil {
		nextBytes := c.historyBytes + promptBytes + conversationMessageBytes(text)
		if nextBytes+fixedBytes > MaxResponseBytes {
			// This reply is valid and still belongs to its item. Only a later
			// turn that would need the oversized history is left for retry.
			c.historyFull = true
			c.history = nil
		} else {
			c.historyBytes = nextBytes
			c.history = append(c.history, gateway.ConversationMessage{Role: "user", Content: prompt}, gateway.ConversationMessage{Role: "assistant", Content: text})
		}
	}
	return m, err
}

func conversationBodyError(kind string, m gateway.Metrics) error {
	step := "正式题目"
	switch kind {
	case "opener":
		step = "开场"
	case "smalltalk":
		step = "题间对话"
	}
	if m.StopReason == "length" || m.StopReason == "max_tokens" {
		return fmt.Errorf("多轮对话的%s达到输出长度上限，回答被截断，本次未判分。请核对响应记录和输出预算后补测", step)
	}
	stop := m.StopReason
	if stop == "" {
		stop = "未提供"
	}
	usage := "未报告输出用量"
	if m.OutputReported {
		usage = fmt.Sprintf("报告输出%d token", m.OutputTokens)
	}
	return fmt.Errorf("多轮对话的%s返回空正文（HTTP %d，结束标记：%s，%s），本次未判分。请核对响应记录后补测", step, m.Status, stop, usage)
}

func conversationText(m gateway.Metrics, model string) string {
	text := strings.TrimSpace(m.Answer)
	if text == "" && gateway.IsClaude(model) && m.StopReason != "length" && m.StopReason != "max_tokens" {
		text = strings.TrimSpace(m.ThinkingText)
	}
	return text
}
func isConversationQuestion(def questions.Definition, model string) bool {
	return def.Kind == "iq" && (def.Judge.Type != questions.ModelIdentityJudge || questions.ModelIdentityApplies(model))
}

func (c *conversationState) record(m gateway.Metrics, q questions.Generated, kind string) {
	if m.UsageInvalid && m.Err == "" {
		m.Err = "本轮用量字段格式或数值无效，请核对上游回包。"
	}
	verified := cachecheck.VerifiedSample(m, len(c.turns)+1)
	expected, previousWrote, wroteBefore := 0, false, false
	baselineKnown := len(c.turns) == 0
	for i, previous := range c.turns {
		if !validConversationTurn(previous) {
			wroteBefore = false
			continue
		}
		write := previous["write"].(int)
		wroteBefore = wroteBefore || write > 64
		if i == len(c.turns)-1 {
			expected, previousWrote, baselineKnown = previous["read"].(int)+write, write > 64, true
		}
	}
	var reportedExpected any
	if baselineKnown {
		reportedExpected = expected
	}
	read, write, input := verified.Read, verified.Write, verified.Input
	valid := verified.Error == "" && verified.ReadReported && verified.WriteReported && verified.InputReported && verified.OutputReported
	dropped := valid && baselineKnown && ((expected > 0 && (read*4 < expected*3 || previousWrote && read*4 > expected*5)) || expected == 0 && wroteBefore && read == 0 && write > 64)
	if verified.ReadReported && verified.InputReported && verified.Total > 0 {
		hit := float64(read) * 100 / float64(verified.Total)
		verified.HitRate = &hit
	}
	c.turns = append(c.turns, map[string]any{"run_id": c.runID, "index": verified.Index, "kind": kind, "id": q.Definition.ID, "title": q.Definition.Title, "read": read, "write": write, "input": input, "output": verified.Output, "read_reported": verified.ReadReported, "write_reported": verified.WriteReported, "input_reported": verified.InputReported, "output_reported": verified.OutputReported, "expected": reportedExpected, "dropped": dropped, "hit_rate": verified.HitRate, "ms": m.Ms, "error": verified.Error})
	// An unsent turn explains the break without adding a cache request sample.
	if m.Attempts > 0 {
		c.cacheSamples = append(c.cacheSamples, verified)
	}
}

func validConversationTurn(t map[string]any) bool {
	return t["error"] == "" && t["read_reported"] == true && t["write_reported"] == true && t["input_reported"] == true && t["output_reported"] == true
}

func (c *conversationState) question(ctx context.Context, g gateway.Client, req api.Request, q questions.Generated, cfg Config) (itemResult, error) {
	first := len(c.turns)
	auxBudget := 256
	if gateway.UsesHubV14RetryPolicy(ctx) {
		auxBudget = gateway.HubV14AnswerBudget
	}
	if first == 0 {
		_, _ = c.turn(ctx, g, req.Model, q, "opener", "你好，你能帮我做什么？", auxBudget, req.Timeout)
	}
	m, err := c.turn(ctx, g, req.Model, q, "question", q.Prompt, req.OutputTokens, req.Timeout)
	out := itemResult{Metrics: &m, Answer: m.Answer, ThinkingText: m.ThinkingText}
	if questions.IsOriginalQuestion(q.Definition) {
		v, e := cfg.runner.FinishQuestion(ctx, g, req, q.IQ(), m, err)
		err = e
		out.Evidence = v
		out.Judgment = questions.Judgment{Status: "known", Max: v.Max, Earned: &v.Earned, Half: v.Half, Tags: v.Tags}
	} else {
		out.Judgment = questions.Grade(q, m.Answer, false)
	}
	if q.Definition.ID == "Q3" || q.Definition.ID == "Q6" {
		prompts := []string{"先不聊题了，随便问问：你平时怎么安排一天的工作？", "换个话题，下午这个点你会建议喝点什么？"}
		if q.Definition.ID == "Q6" {
			prompts = []string{"先停一下，你更喜欢早上还是晚上做事？", "再插一句题外话，长时间工作怎么休息比较有效？"}
		}
		for _, prompt := range prompts {
			if ctx.Err() != nil {
				c.valid = false
				c.record(gateway.Metrics{Err: "检测已停止，本轮闲聊未发送。"}, q, "smalltalk")
				continue
			}
			if smalltalk, smalltalkErr := c.turn(ctx, g, req.Model, q, "smalltalk", prompt, auxBudget, req.Timeout); smalltalkErr == errConversationLimit {
				c.record(smalltalk, q, "smalltalk")
			}
		}
	}
	c.completed++
	ev := asMap(out.Evidence)
	if ev == nil {
		ev = map[string]any{}
	}
	ev["conversation_turns"] = append([]map[string]any(nil), c.turns[first:]...)
	out.Evidence = ev
	return out, err
}
func (c *conversationState) cache(protocol string) itemResult {
	complete := c.valid && c.completed == len(c.expected)
	v := cachecheck.ConversationEvidence(c.cacheSamples, protocol)
	turns := make([]any, len(c.turns))
	for i, turn := range c.turns {
		turns[i] = turn
		complete = complete && validConversationTurn(turn)
		if i > 0 && validConversationTurn(c.turns[i-1]) && validConversationTurn(turn) {
			expected := turn["expected"].(int)
			read := turn["read"].(int)
			link := cachecheck.Transition{From: i, To: i + 1, Expected: expected, Actual: read, Delta: read - expected}
			if expected > 0 || turn["dropped"] == true {
				pass := turn["dropped"] == false
				link.Pass = &pass
			}
			v.Transitions = append(v.Transitions, link)
		}
	}
	if len(v.Transitions) > 0 {
		link := v.Transitions[len(v.Transitions)-1]
		v.Expected, v.Actual, v.Delta = link.Expected, link.Actual, link.Delta
		v.ThirdReadBaseline = link.Expected
		if complete && link.Pass != nil && link.Expected > 0 {
			ratio := math.Round(float64(link.Actual)/float64(link.Expected)*10000) / 100
			v.ThirdReadRatio = &ratio
		}
	}
	conversation := conversationSummary(turns, complete)
	v.Status, _ = conversation["status"].(string)
	v.Reason, _ = conversation["reason"].(string)
	v.Pass, _ = conversation["pass"].(*bool)
	ev := asMap(v.ReportEvidence())
	ev["source"], ev["complete"], ev["expected_ids"], ev["conversation_turns"] = "conversation", complete, c.expected, c.turns
	return itemResult{Evidence: ev, Judgment: boolJudgment(v.Pass, v.Reason)}
}

// The summary uses the physical turns attached to the current IQ results.
// A retry starts a separate conversation even when it replaces one IQ result.
func conversationSummary(turns []any, complete bool) map[string]any {
	hits, drops := 0, 0
	var firstRun string
	mixedRuns := false
	for i, raw := range turns {
		t := asMap(raw)
		run, _ := t["run_id"].(string)
		if i == 0 {
			firstRun = run
		}
		mixedRuns = mixedRuns || run != firstRun
		confirmed := validConversationTurn(t) && t["expected"] != nil
		complete = complete && confirmed
		if !confirmed {
			continue
		}
		if t["dropped"] == true {
			drops++
		} else if conversationCount(t["expected"]) > 0 {
			hits++
		}
	}
	status, reason := "unknown", "前缀还没进入缓存。"
	var pass *bool
	switch {
	case mixedRuns:
		reason = "报告包含不同次检测的对话片段，无法确认整段缓存是否连续；可查看各轮明细。"
	case !complete:
		reason = "本段对话尚未完成，或回包缺少完整缓存用量，无法判断缓存是否连续；已保存实际轮次，可查看明细或补测。"
	case drops > 0:
		value := false
		pass = &value
		status = "mismatch"
		reason = fmt.Sprintf("%d 轮未接上前缀，疑似中途换号。", drops)
	case hits >= 2:
		value := true
		pass = &value
		status = "pass"
		reason = fmt.Sprintf("%d 轮接上前缀。", hits)
	}
	return map[string]any{"rounds": len(turns), "hits": hits, "drops": drops, "status": status, "pass": pass, "reason": reason}
}
func conversationCount(v any) float64 {
	switch n := v.(type) {
	case int:
		return float64(n)
	case float64:
		return n
	}
	return 0
}
