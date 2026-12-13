package gateway

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"
)

var (
	claudeGateCNRe = regexp.MustCompile(`(?i)(只允许|仅允许|仅限|仅支持|请使用(?:官方)?)\s*(?:官方\s*)?claude\s*code`)
	codexGateCNRe  = regexp.MustCompile(`(?i)(只允许|仅允许|仅限|仅支持|请使用(?:官方)?)\s*(?:官方\s*)?codex`)
)

func collapseSpaceLower(s string) string {
	return strings.ToLower(strings.Join(strings.Fields(strings.TrimSpace(s)), " "))
}

// IsClaudeCodeClientGateText reports whether text explicitly restricts access
// to official Claude Code clients (or rejects non-Claude-Code OAuth usage).
func IsClaudeCodeClientGateText(text string) bool {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return false
	}
	if claudeGateCNRe.MatchString(trimmed) {
		return true
	}
	lower := collapseSpaceLower(trimmed)
	for _, needle := range []string{
		"please use the official claude code",
		"use the official claude code",
		"official claude code client",
		"only allows claude code",
		"only allow claude code",
		"restricted to claude code",
		"claude code client only",
		"claude code clients only",
		"claude code cli only",
		"claude code only",
		"requires official claude code",
		"requires the official claude code",
		"must use claude code",
		"must use the official claude code",
		"only authorized for use with claude code",
		"third-party apps now draw from your extra usage",
	} {
		if strings.Contains(lower, needle) {
			return true
		}
	}
	return false
}

// IsCodexClientGateText reports whether text explicitly restricts access to
// official Codex clients or enforces a Codex client version gate.
func IsCodexClientGateText(text string) bool {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return false
	}
	if codexGateCNRe.MatchString(trimmed) {
		return true
	}
	lower := collapseSpaceLower(trimmed)
	for _, needle := range []string{
		"only allows codex official clients",
		"only allow codex official clients",
		"only allows codex",
		"only allow codex",
		"codex official client",
		"codex cli only",
		"codex_cli_only",
		"restricted to codex",
		"please use the official codex",
		"use the official codex",
	} {
		if strings.Contains(lower, needle) {
			return true
		}
	}
	if strings.Contains(lower, "your codex version") &&
		(strings.Contains(lower, "minimum required version") || strings.Contains(lower, "maximum allowed version")) {
		return true
	}
	return false
}

// IsClientGateReply reports whether a short response text is a synthetic
// official-client restriction reply (HTTP 200 gate stub).
func IsClientGateReply(text string) bool {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" || len(trimmed) > 240*utf8.UTFMax || utf8.RuneCountInString(trimmed) > 240 {
		return false
	}
	return IsClaudeCodeClientGateText(trimmed) || IsCodexClientGateText(trimmed)
}

// Only consider a short plain-text refusal when decoding the protocol failed.
func isGatePayload(raw []byte) bool {
	if len(raw) > 240*utf8.UTFMax {
		return false
	}
	s := strings.TrimSpace(string(raw))
	return !strings.HasPrefix(s, "{") && !strings.HasPrefix(s, "[") &&
		!strings.HasPrefix(s, "event:") && !strings.HasPrefix(s, "data:") && IsClientGateReply(s)
}

func (c *Client) clientGateError(status int, answer, reason string) error {
	if status == 200 && IsClientGateReply(answer) {
		reason = answer
	} else if (status != 200 && status < 400) || !(IsClaudeCodeClientGateText(reason) || IsCodexClientGateText(reason)) {
		return nil
	}
	return NoAutomaticRetry(fmt.Errorf("上游限制了可用客户端，已停止本次请求。上游提示为“%s”。请核对账号支持的客户端后补测", UpstreamErrorDetail(reason, c.Key)))
}

// Raw probes bypass CallMessages. Notify the same Hub observer when an
// explicit client restriction should stop subsequent admissions for this run.
func (c *Client) rawClientGate(ctx context.Context, body map[string]any, status int, answer, reason string) error {
	gate := c.clientGateError(status, answer, reason)
	if gate != nil && c.AfterCall != nil {
		model, _ := body["model"].(string)
		m := Metrics{Status: status, Err: gate.Error(), Attempts: LogicalRequestAttempts(ctx)}
		if err := c.AfterCall(ctx, CallRequest{Model: model}, m, gate); err != nil {
			return NoAutomaticRetry(err)
		}
	}
	return gate
}
