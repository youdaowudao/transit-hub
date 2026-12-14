package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"
)

// RawResult is the subset of a Messages response the deep Claude checks need.
type RawResult struct {
	CacheUsageValid      bool
	InputCacheUsageValid bool
	Status               int
	Err                  string
	Answer               string
	StopReason           string
	Transforms           []string
	// HasInputTransformations reports whether the upstream sent the field at
	// all; official Anthropic does not, so absence must not read as "dropped".
	HasInputTransformations bool
	Fields                  []string
	InputTokens             int
	OutputTokens            int
	ThinkingTokens          int
	OutputReported          bool
	ThinkingReported        bool
	ThinkingLen             int
	Signature               string
	CacheCreation5m         int
	CacheCreation1h         int
	CacheRead               int
	HasCompaction           bool
	AppliedEdits            int
	ClearedInputTokens      int
}

type rawMessagesEvidence struct {
	RawResult
	requestedEdits map[string]bool
}

// PostMessagesRaw POSTs an arbitrary Messages body. The deep checks need
// request shapes the typed client does not model: block_binding, context
// management edits, assistant tool_use turns and extra beta headers.
func (c *Client) PostMessagesRaw(ctx context.Context, body map[string]any, beta string, timeoutSeconds int, requireCache ...bool) (RawResult, error) {
	return RetryRawRequest(ctx, false, func(attemptCtx context.Context) (RawResult, int, error) {
		result, err := c.postMessagesRawOnce(attemptCtx, body, beta, timeoutSeconds, requireCache...)
		err = rawRejectionError(attemptCtx, result.Status, result.Err, err)
		return result, result.Status, err
	}, func(result RawResult) string { return result.Err })
}

func (c *Client) postMessagesRawOnce(ctx context.Context, body map[string]any, beta string, timeoutSeconds int, requireCache ...bool) (RawResult, error) {
	var out RawResult
	raw, err := json.Marshal(body)
	if err != nil {
		return out, err
	}
	callCtx := ctx
	if timeoutSeconds > 0 {
		var cancel context.CancelFunc
		callCtx, cancel = context.WithTimeout(ctx, time.Duration(timeoutSeconds)*time.Second)
		defer cancel()
	}
	req, err := http.NewRequestWithContext(callCtx, http.MethodPost, apiBase(c.BaseURL)+"/messages", bytes.NewReader(raw))
	if err != nil {
		return out, err
	}
	if c.Key != "" {
		if c.AnthropicAuth == "bearer" {
			req.Header.Set("Authorization", "Bearer "+c.Key)
		} else {
			req.Header.Set("x-api-key", c.Key)
		}
	}
	req.Header.Set("anthropic-version", "2023-06-01")
	req.Header.Set("content-type", "application/json")
	req.Header.Set("User-Agent", c.ua())
	if beta != "" {
		req.Header.Set("anthropic-beta", beta)
	}
	resp, err := c.http().Do(req)
	if err != nil {
		return out, safeRequestError(err, Redact(redactKey(err.Error(), c.Key)))
	}
	defer resp.Body.Close()
	payload, readErr := readResponseBody(ctx, resp.Body)
	out.Status = resp.StatusCode
	stream := rawEventStream(resp.Header.Get("Content-Type"), payload, body, out.Status)
	usage := Metrics{
		Status: out.Status, Protocol: "messages", StreamExpected: stream,
		CacheRequired: len(requireCache) > 0 && requireCache[0],
		logicalErrors: UsesLogicalRetryPolicy(ctx),
	}
	usage.hubV15Retry = UsesHubV15RetryPolicy(ctx)
	var evidence rawMessagesEvidence
	if _, hasContext := body["context_management"]; hasContext {
		var sent struct {
			ContextManagement struct {
				Edits []json.RawMessage
			} `json:"context_management"`
		}
		if json.Unmarshal(raw, &sent) == nil {
			evidence.requestedEdits = make(map[string]bool, len(sent.ContextManagement.Edits))
			for _, entry := range sent.ContextManagement.Edits {
				var edit struct{ Type string }
				if json.Unmarshal(entry, &edit) == nil && edit.Type != "" {
					evidence.requestedEdits[edit.Type] = true
				}
			}
		}
	}
	if stream {
		err = parseMessagesStream(bytes.NewReader(payload), &usage, false, &evidence, c.Key)
	} else {
		_, err = parseMessagesJSON(payload, &usage, &evidence, c.Key)
		if err == nil && usage.Err != "" && out.Status == http.StatusOK {
			err = fmt.Errorf("%s", usage.Err)
		}
	}
	if usage.hubV15Retry {
		if !stream && out.Status != http.StatusOK {
			usage.observeResponseError(payload, usage.Protocol)
		}
		usage.reportError(ctx)
	}
	if readErr != nil {
		readErr = c.rawBodyReadError(usage, err, readErr)
	}
	usage = c.finishRawUsage(usage, err, readErr)
	if c.UseV15ProbeRules {
		reason := usage.Err
		if out.Status >= 400 || err != nil && isGatePayload(payload) {
			reason = UpstreamResponseDetail(payload, c.Key)
		}
		if gate := c.rawClientGate(ctx, body, out.Status, evidence.Answer, reason); gate != nil {
			out.Err = gate.Error()
			return out, gate
		}
	}
	if readErr != nil {
		out.Err = readErr.Error()
		return out, readErr
	}
	if err != nil && (stream || out.Status == http.StatusOK) {
		out.Err = rawParseError(err, stream, c.Key)
		if usage.hubV15Retry {
			return out, safeRequestError(err, out.Err)
		}
		return out, fmt.Errorf("%s", out.Err)
	}
	if out.Status != http.StatusOK {
		out.Err = usage.Err
		if usage.hubV15Retry && (out.Err == "" || err != nil) {
			out.Err = UpstreamResponseDetail(payload, c.Key)
		} else if out.Err == "" || err != nil {
			out.Err = trunc(Redact(RedactSecret(strings.TrimSpace(string(payload)), c.Key)), 300)
			if usage.logicalErrors {
				out.Err = logicalErrorDetail(string(payload), c.Key, 300)
			}
		}
		return out, nil
	}
	out = evidence.RawResult
	out.Status = usage.Status
	out.CacheUsageValid = usage.UsageKnown && usage.CacheUsage != nil && usage.CacheUsage.Read.State == CacheCountValid && usage.CacheUsage.Write.State == CacheCountValid
	out.InputCacheUsageValid = usage.CacheUsage != nil && usage.CacheUsage.Input.State == CacheCountValid && usage.CacheUsage.Read.State == CacheCountValid && usage.CacheUsage.Write.State == CacheCountValid
	out.InputTokens, out.OutputTokens, out.ThinkingTokens = usage.InputTokens, usage.OutputTokens, usage.ThinkingTokens
	out.OutputReported = usage.OutputReported
	out.ThinkingReported = usage.CacheUsage != nil && usage.CacheUsage.Thinking.State == CacheCountValid
	out.CacheRead, out.CacheCreation5m, out.CacheCreation1h = usage.CacheRead, usage.CacheCreation5m, usage.CacheCreation1h
	return out, nil
}

// readMessagesFields projects the extra evidence from an already valid reply.
func (out *rawMessagesEvidence) readMessagesFields(obj map[string]json.RawMessage, content []contentBlock) {
	var answer strings.Builder
	for _, block := range content {
		switch block.Type {
		case "text":
			answer.WriteString(block.Text)
		case "thinking", "redacted_thinking":
			if block.Type == "thinking" {
				out.ThinkingLen += utf8.RuneCountInString(block.Thinking)
			}
			if block.Signature != "" {
				out.Signature = block.Signature
			}
		case "compaction":
			out.HasCompaction = true
		}
	}
	out.Answer = answer.String()
	out.readContextManagement(obj["context_management"])
	if field := obj["input_transformations"]; len(field) > 0 && string(field) != "null" {
		out.HasInputTransformations = true
		var transforms []struct {
			Type string `json:"type"`
		}
		if json.Unmarshal(field, &transforms) == nil {
			for _, t := range transforms {
				out.Transforms = append(out.Transforms, t.Type)
			}
		}
	}
	for key := range obj {
		out.Fields = append(out.Fields, key)
	}
}

func (out *rawMessagesEvidence) readContextManagement(raw json.RawMessage) {
	var contextManagement struct {
		AppliedEdits []json.RawMessage `json:"applied_edits"`
	}
	if json.Unmarshal(raw, &contextManagement) != nil || len(contextManagement.AppliedEdits) == 0 {
		return
	}
	const clearTools = "clear_tool_uses_20250919"
	const clearThinking = "clear_thinking_20251015"
	toolEditRequested := len(out.requestedEdits) == 0 || out.requestedEdits[clearTools]
	thinkingEditRequested := len(out.requestedEdits) == 0 || out.requestedEdits[clearThinking]
	edits, tokens := 0, 0
	tokensExact := true
	for _, record := range contextManagement.AppliedEdits {
		var edit struct {
			Type                 json.RawMessage `json:"type"`
			ClearedToolUses      json.RawMessage `json:"cleared_tool_uses"`
			ClearedThinkingTurns json.RawMessage `json:"cleared_thinking_turns"`
			ClearedInputTokens   json.RawMessage `json:"cleared_input_tokens"`
		}
		if json.Unmarshal(record, &edit) != nil {
			continue
		}
		input := cacheCount(edit.ClearedInputTokens)
		tools := cacheCount(edit.ClearedToolUses)
		thinking := cacheCount(edit.ClearedThinkingTurns)
		if input.State == CacheCountInvalid || tools.State == CacheCountInvalid || thinking.State == CacheCountInvalid {
			continue
		}
		clearedTools, clearedThinking := tools.Value > 0, thinking.Value > 0
		// A positive edit-specific count identifies the kind of clearing.
		if !clearedTools && !clearedThinking {
			clearedTools, clearedThinking = input.Value > 0, input.Value > 0
		}
		if edit.Type != nil {
			var kind string
			if json.Unmarshal(edit.Type, &kind) != nil {
				continue
			}
			clearedTools = clearedTools && kind == clearTools
			clearedThinking = clearedThinking && kind == clearThinking
		}
		if !(toolEditRequested && clearedTools || thinkingEditRequested && clearedThinking) {
			continue
		}
		edits++
		if tokensExact {
			// Leave an unrepresentable aggregate unset while retaining the
			// count of edits verified individually.
			tokens, tokensExact = AddCacheCounts(tokens, input.Value)
		}
	}
	if edits > 0 {
		out.AppliedEdits, out.ClearedInputTokens = edits, tokens
	}
}

// ChatRawResult holds the unparsed response payload and SSE frames for
// OpenAI-compatible protocol audits such as DeepSeek official channel verification.
type ChatRawResult struct {
	Status      int
	ContentType string
	Body        []byte
	SSEData     []string
	Ms          int64
	Err         string
}

// PostChatRaw sends a raw JSON body to an OpenAI-compatible path. Responses
// probes share transport admission, retries and usage accounting with Chat.
func (c *Client) PostChatRaw(ctx context.Context, path string, body map[string]any, timeoutSeconds int) (ChatRawResult, error) {
	result, err := RetryRawRequest(ctx, false, func(attemptCtx context.Context) (ChatRawResult, int, error) {
		result, err := c.postChatRawOnce(attemptCtx, path, body, timeoutSeconds)
		if path == "/responses" && result.Status == http.StatusOK && err != nil && !hardStop(err) {
			// An explicit rejection in an HTTP 200 error envelope is not
			// evidence that the malformed input was accepted. Repeating the
			// same deliberately invalid input cannot improve its delivery.
			reason := strings.ToLower(err.Error())
			if strings.Contains(reason, "invalid_request_error") ||
				RejectsRequestOption(reason, "temperature", "top_p", "reasoning.effort") {
				err = rejectUpstream(err)
			}
		}
		err = rawRejectionError(attemptCtx, result.Status, result.Err, err)
		return result, result.Status, err
	}, func(result ChatRawResult) string { return result.Err })
	if err == nil && UsesLogicalRetryPolicy(ctx) && retryableHTTPStatus(result.Status) {
		err = fmt.Errorf("HTTP %d，上游请求未完成：%s", result.Status, UpstreamResponseDetail(result.Body, c.Key))
	}
	return result, err
}

func rawRejectionError(ctx context.Context, status int, reason string, err error) error {
	if err == nil && UsesLogicalRetryPolicy(ctx) && retryableHTTPStatus(status) && ConfirmedUpstreamRejection(status, reason) {
		return rejectUpstream(fmt.Errorf("%s", reason))
	}
	return err
}

func (c *Client) postChatRawOnce(ctx context.Context, path string, body map[string]any, timeoutSeconds int) (ChatRawResult, error) {
	var out ChatRawResult
	if path == "" {
		path = "/chat/completions"
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return out, err
	}
	callCtx := ctx
	if timeoutSeconds > 0 {
		var cancel context.CancelFunc
		callCtx, cancel = context.WithTimeout(ctx, time.Duration(timeoutSeconds)*time.Second)
		defer cancel()
	}
	req, err := http.NewRequestWithContext(callCtx, http.MethodPost, apiBase(c.BaseURL)+path, bytes.NewReader(raw))
	if err != nil {
		return out, err
	}
	if c.Key != "" {
		req.Header.Set("Authorization", "Bearer "+c.Key)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", c.ua())
	start := time.Now()
	resp, err := c.http().Do(req)
	if err != nil {
		out.Ms = time.Since(start).Milliseconds()
		return out, safeRequestError(err, Redact(redactKey(err.Error(), c.Key)))
	}
	defer resp.Body.Close()
	payload, readErr := readResponseBody(ctx, resp.Body)
	out.Ms = time.Since(start).Milliseconds()
	out.Status = resp.StatusCode
	out.ContentType = resp.Header.Get("Content-Type")
	stream := rawEventStream(out.ContentType, payload, body, out.Status)
	usage := Metrics{Status: out.Status, Protocol: "chat", StreamExpected: stream}
	usage.logicalErrors = UsesLogicalRetryPolicy(ctx)
	usage.hubV15Retry = UsesHubV15RetryPolicy(ctx)
	if path == "/responses" {
		usage.Protocol = "responses"
		usage.hubV14Completion = true
		usage.checkClientGate = c.UseV15ProbeRules
		payload = bytes.TrimPrefix(payload, []byte{0xef, 0xbb, 0xbf})
		// Some relays keep the stream content type for a JSON parameter
		// rejection. A 400/422 is evidence, not a broken answer to retry.
		if out.Status != http.StatusOK {
			stream, usage.StreamExpected = false, false
		}
	}
	var parseErr error
	if stream {
		parseErr = parseCompatibleEvents(bytes.NewReader(payload), usage.Protocol, &usage, true, func(frame string) {
			out.SSEData = append(out.SSEData, frame)
		}, c.Key)
	} else {
		parseErr = parseCompatibleReply(payload, usage.Protocol, &usage, c.Key, path)
	}
	if usage.hubV15Retry {
		if !stream && out.Status != http.StatusOK {
			usage.observeResponseError(payload, usage.Protocol)
		}
		usage.reportError(ctx)
	}
	if readErr != nil {
		readErr = c.rawBodyReadError(usage, parseErr, readErr)
	}
	recorded := c.finishRawUsage(usage, parseErr, readErr)
	if c.UseV15ProbeRules {
		reason := recorded.Err
		if out.Status >= 400 || parseErr != nil && isGatePayload(payload) {
			reason = UpstreamResponseDetail(payload, c.Key)
		}
		if gate := c.rawClientGate(ctx, body, out.Status, usage.Answer, reason); gate != nil {
			out.Err = gate.Error()
			return out, gate
		}
	}
	if readErr != nil {
		out.SSEData = nil
		out.Err = readErr.Error()
		return out, readErr
	}
	if parseErr != nil && (stream || out.Status == http.StatusOK) {
		out.SSEData = nil
		out.Err = rawParseError(parseErr, stream, c.Key)
		if usage.hubV15Retry {
			return out, safeRequestError(parseErr, out.Err)
		}
		return out, fmt.Errorf("%s", out.Err)
	}
	// Only Kimi's positive schema probe requires an answer. Leave schema
	// correctness and the deliberately invalid format to the probe.
	if usage.hubV15Retry && path == "/chat/completions" && out.Status == http.StatusOK {
		if format, _ := body["response_format"].(map[string]any); format["type"] == "json_schema" {
			budget, ok := body["max_tokens"].(int)
			if !ok {
				budget, _ = body["max_completion_tokens"].(int)
			}
			if err := RequiredAnswerError(usage, budget); err != nil {
				out.Err = Redact(redactKey(err.Error(), c.Key))
				return out, safeRequestError(err, out.Err)
			}
		}
	}
	out.Body = payload
	if out.Status != http.StatusOK {
		out.Err = usage.Err
		if usage.hubV15Retry || out.Err == "" && usage.logicalErrors {
			out.Err = fmt.Sprintf("HTTP %d：%s", out.Status, UpstreamResponseDetail(payload, c.Key))
		}
		if out.Err == "" {
			out.Err = fmt.Sprintf("HTTP %d", out.Status)
		}
		if c.Key != "" && bytes.Contains(payload, []byte(c.Key)) {
			out.Body = []byte(redactKey(string(payload), c.Key))
		}
	}
	return out, nil
}

func (c *Client) recordRawUsage(payload []byte, protocol string, stream bool, status int) Metrics {
	m := Metrics{Status: status, CacheUsage: &CacheUsage{}, StreamExpected: stream, Protocol: protocol}
	var err error
	if protocol == "messages" {
		if stream {
			err = c.readStream(bytes.NewReader(payload), &m)
		} else {
			_, err = parseMessagesJSON(payload, &m, nil, c.Key)
		}
	} else {
		if stream {
			err = parseCompatibleEvents(bytes.NewReader(payload), protocol, &m, false, nil, c.Key)
		} else {
			err = parseCompatibleReply(payload, protocol, &m, c.Key, "")
		}
	}
	return c.finishRawUsage(m, err, nil)
}

func (c *Client) finishRawUsage(m Metrics, parseErr, readErr error) Metrics {
	if readErr != nil {
		m.Err = readErr.Error()
	} else if parseErr != nil {
		m.Err = parseErr.Error()
	}
	m = finishUsage(m)
	c.recordMetrics(m)
	return m
}

func rawEventStream(contentType string, payload []byte, request map[string]any, status int) bool {
	if strings.Contains(strings.ToLower(contentType), "text/event-stream") {
		return true
	}
	payload = bytes.TrimSpace(payload)
	requested, _ := request["stream"].(bool)
	return bytes.HasPrefix(payload, []byte("data:")) || bytes.HasPrefix(payload, []byte("event:")) ||
		bytes.HasPrefix(payload, []byte(":")) || status == http.StatusOK && requested && !json.Valid(payload)
}

func rawParseError(err error, stream bool, key string) string {
	reason := Redact(redactKey(err.Error(), key))
	if stream {
		return "上游流式响应未完整结束：" + reason + "；本项结果和完整用量尚未确认，请核查后补测"
	}
	return "上游原始响应无法解析：" + reason + "；本项结果和完整用量尚未确认，请核查后补测"
}

func (c *Client) rawBodyReadError(m Metrics, parseErr, readErr error) error {
	reason := "读取上游原始响应中断：" + Redact(redactKey(readErr.Error(), c.Key)) +
		"；本项结果和完整用量尚未确认，请核查后补测"
	if m.logicalErrors && !isFinalRequestError(readErr) {
		refusal := m.Err
		if parseErr != nil {
			refusal = parseErr.Error()
		}
		if ConfirmedUpstreamRejection(m.Status, refusal) {
			return rejectUpstream(fmt.Errorf("上游明确拒绝请求：%s；%s", logicalErrorDetail(refusal, c.Key, 220), reason))
		}
	}
	return safeRequestError(readErr, reason)
}
