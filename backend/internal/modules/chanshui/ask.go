package chanshui

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
)

type AskThinking struct {
	Type         string `json:"type"`
	Display      string `json:"display,omitempty"`
	BudgetTokens int    `json:"budget_tokens,omitempty"`
}

type AskInput struct {
	DetectInput
	Prompt   string       `json:"prompt"`
	Thinking *AskThinking `json:"thinking"`
	Effort   string       `json:"effort,omitempty"`
}

func unknownAsk(cause string) *Problem {
	p := problem(502, "ask", cause+"，不能确认问题是否已发送或产生费用，请检查网络及后端日志，避免重复发送。")
	p.OperationResult, p.Retryable = "unknown", false
	return p
}

func (s *Service) ask(ctx context.Context, owner Owner, input AskInput) (json.RawMessage, error) {
	if err := normalizeChoice(&input.Model, &input.Preset); err != nil {
		return nil, err
	}
	if err := input.DetectionOptions.normalize(); err != nil {
		return nil, err
	}
	if strings.TrimSpace(input.Prompt) == "" {
		return nil, problem(422, "ask", "请填写要发送的问题；尚未发送问答请求")
	}
	audit, err := s.targets.ResolveAuditContext(ctx, owner.UserID, input.TargetID, input.GroupID, true)
	if err != nil {
		return nil, problem(409, "account", err.Error())
	}
	if err = validateTaskContext(owner, input.DetectInput, audit); err != nil {
		return nil, err
	}
	input.Protocol = input.DetectionOptions.protocolFor(input.Model, audit)
	audit.Protocol = input.Protocol
	cred, err := detectionCredential(audit, input.Model)
	if err != nil {
		return nil, err
	}
	body := struct {
		DetectionOptions
		BaseURL       string       `json:"base_url"`
		Key           string       `json:"key"`
		AnthropicAuth string       `json:"anthropic_auth"`
		Model         string       `json:"model"`
		Prompt        string       `json:"prompt"`
		Thinking      *AskThinking `json:"thinking"`
		Effort        string       `json:"effort,omitempty"`
	}{
		input.DetectionOptions, cred.BaseURL, cred.Key, cred.AnthropicAuth,
		input.Model, input.Prompt, input.Thinking, input.Effort,
	}
	var response json.RawMessage
	if err := s.callAuthor(ctx, http.MethodPost, "/api/ask", "发送问题", body, cred.Key, 200, &response, nil); err != nil {
		return nil, err
	}
	return response, nil
}
