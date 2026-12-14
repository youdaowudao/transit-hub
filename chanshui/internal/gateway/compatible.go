package gateway

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

func (c *Client) callCompatibleOnce(ctx context.Context, q CallRequest) (Metrics, error) {
	protocol := c.ProtocolFor(q.Model)
	if q.protocolOverride != "" {
		protocol = q.protocolOverride
	}
	base := apiBase(c.BaseURL)
	messages := []map[string]any{}
	var system strings.Builder
	for _, b := range q.System {
		system.WriteString(b.Text)
		system.WriteByte('\n')
	}
	if system.Len() > 0 {
		messages = append(messages, map[string]any{"role": "system", "content": system.String()})
	}
	for _, message := range q.History {
		messages = append(messages, map[string]any{"role": message.Role, "content": message.Content})
	}
	messages = append(messages, map[string]any{"role": "user", "content": userWireContent(q, protocol)})
	body := map[string]any{"model": q.Model, "stream": q.Stream}
	if q.Temperature != nil {
		body["temperature"] = *q.Temperature
	}
	path := "/chat/completions"
	if protocol == "responses" {
		path = "/responses"
		body["input"] = messages
		body["max_output_tokens"] = q.MaxTokens
		if q.PromptCacheKey != "" {
			body["prompt_cache_key"] = q.PromptCacheKey
		}
		if q.Effort != "" {
			body["reasoning"] = map[string]string{"effort": q.Effort}
		}
	} else {
		body["messages"] = messages
		body["max_tokens"] = q.MaxTokens
		if q.Stream {
			body["stream_options"] = map[string]bool{"include_usage": true}
		}
		if q.Effort != "" {
			body["reasoning_effort"] = q.Effort
		}
	}
	if defs, choice := toolWire(q, protocol); len(defs) > 0 {
		body["tools"] = defs
		if choice != nil {
			body["tool_choice"] = choice
		}
	}
	if q.ToolReply != nil {
		r := q.ToolReply
		if protocol == "responses" {
			items := []any{}
			for _, msg := range messages {
				items = append(items, msg)
			}
			call := map[string]any{"type": "function_call", "call_id": r.Call.ID, "name": r.Call.Name, "arguments": string(r.Call.Arguments)}
			if r.Call.ResponseID != "" {
				call["id"] = r.Call.ResponseID
			}
			if r.Call.ResponseState != "" {
				call["status"] = r.Call.ResponseState
			}
			items = append(items, call, map[string]any{"type": "function_call_output", "call_id": r.Call.ID, "output": r.Output})
			body["input"] = items
		} else {
			items := []any{}
			for _, msg := range messages {
				items = append(items, msg)
			}
			items = append(items, map[string]any{"role": "assistant", "content": "", "tool_calls": []any{map[string]any{"type": "function", "id": r.Call.ID, "function": map[string]string{"name": r.Call.Name, "arguments": string(r.Call.Arguments)}}}}, map[string]string{"role": "tool", "tool_call_id": r.Call.ID, "content": r.Output})
			body["messages"] = items
		}
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return Metrics{}, err
	}
	if q.TimeoutSeconds > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Duration(q.TimeoutSeconds)*time.Second)
		defer cancel()
	}
	req, err := http.NewRequestWithContext(ctx, "POST", base+path, bytes.NewReader(raw))
	if err != nil {
		return Metrics{}, err
	}
	req.Header.Set("Authorization", "Bearer "+c.Key)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", c.ua())
	start := time.Now()
	resp, err := c.http().Do(req)
	if err != nil {
		return Metrics{}, safeRequestError(err, Redact(redactKey(err.Error(), c.Key)))
	}
	defer resp.Body.Close()
	m := Metrics{Status: resp.StatusCode, Protocol: protocol, Via: "direct", FirstByteMs: time.Since(start).Milliseconds()}
	m.logicalErrors = UsesLogicalRetryPolicy(ctx)
	m.hubV14Completion = UsesHubV14RetryPolicy(ctx)
	m.hubV15Retry = UsesHubV15RetryPolicy(ctx)
	m.checkClientGate = c.UseV15ProbeRules
	defer func() {
		m.reportError(ctx)
		c.recordMetrics(finishUsage(m))
	}()
	if resp.StatusCode != 200 {
		errBody, readErr := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		if m.hubV15Retry {
			m.observeResponseError(errBody, protocol)
			if readErr != nil {
				m.Err = "读取上游错误响应中断：" + logicalErrorDetail(readErr.Error(), c.Key, 200)
				return finishUsage(m), safeRequestError(readErr, m.Err)
			}
		}
		if !c.UseV15ProbeRules && resp.StatusCode == http.StatusForbidden && strings.Contains(strings.ToLower(resp.Header.Get("content-type")), "text/html") && strings.Contains(strings.ToLower(resp.Header.Get("server")), "cloudflare") {
			m.Err = "HTTP 403 Cloudflare WAF blocked the source address"
			return finishUsage(m), nil
		}
		structured := ""
		if m.logicalErrors {
			detail, present := projectRawAPIError(errBody, protocol)
			if apiErrorForStatus(detail, present, m.Status) {
				structured = detail.logicalDetail(1200, c.Key)
			}
		} else {
			var legacy struct {
				Type  string
				Error *apiErrorInner
			}
			if json.Unmarshal(errBody, &legacy) == nil && legacy.Error != nil {
				structured = legacy.Error.detail(1200, c.Key)
			}
		}
		if structured != "" {
			m.Err = fmt.Sprintf("HTTP %d %s", resp.StatusCode, structured)
		} else if c.PreserveErrorReason || m.hubV15Retry {
			var detail struct {
				Message string          `json:"message"`
				Detail  string          `json:"detail"`
				Error   json.RawMessage `json:"error"`
			}
			message := ""
			if json.Unmarshal(errBody, &detail) == nil {
				parts := []string{}
				for _, v := range []string{detail.Message, detail.Detail} {
					if strings.TrimSpace(v) != "" {
						parts = append(parts, v)
					}
				}
				var stringError string
				if json.Unmarshal(detail.Error, &stringError) == nil && strings.TrimSpace(stringError) != "" {
					parts = append(parts, stringError)
				}
				message = strings.Join(parts, "；")
			} else if !strings.Contains(strings.ToLower(string(errBody)), "<html") && !strings.Contains(strings.ToLower(string(errBody)), "<!doctype") {
				message = strings.TrimSpace(string(errBody))
			}
			if message == "" {
				message = "上游没有提供可读取的具体错误原因，请检查上游请求日志后补测"
			}
			reason := trunc(Redact(RedactSecret(message, c.Key)), 1200)
			if m.logicalErrors {
				reason = logicalErrorDetail(message, c.Key, 1200)
			}
			m.Err = fmt.Sprintf("HTTP %d：%s", resp.StatusCode, reason)
		} else {
			m.Err = fmt.Sprintf("HTTP %d", resp.StatusCode)
		}
		return finishUsage(m), nil
	}
	m.CacheUsage = &CacheUsage{}
	m.StreamExpected = q.Stream && strings.Contains(resp.Header.Get("Content-Type"), "text/event-stream")
	m.CacheRequired = q.CaptureCacheUsage
	if q.Stream && strings.Contains(resp.Header.Get("Content-Type"), "text/event-stream") {
		err = parseCompatibleEvents(resp.Body, protocol, &m, c.DiscardSSEFrames, nil, c.Key)
	} else {
		raw, err = readResponseBody(ctx, resp.Body)
		if err == nil {
			err = parseCompatibleReply(raw, protocol, &m, c.Key, "")
		} else if m.hubV15Retry {
			m.observeResponseError(raw, protocol)
			err = fmt.Errorf("读取上游响应中断，未完整结束：%w", err)
		}
	}
	if err != nil {
		m.Err = Redact(redactKey(err.Error(), c.Key))
		if c.UseV15ProbeRules && isGatePayload(raw) {
			m.Err = UpstreamResponseDetail(raw, c.Key)
		}
		if UsesLogicalRetryPolicy(ctx) && isFinalRequestError(err) {
			return finishUsage(m), safeRequestError(err, m.Err)
		}
	}
	m.Ms = time.Since(start).Milliseconds()
	return finishUsage(m), nil
}
func compatibleUsage(u map[string]json.RawMessage, m *Metrics) {
	if len(u) == 0 {
		return
	}
	var inputDetails, promptDetails map[string]json.RawMessage
	json.Unmarshal(u["input_tokens_details"], &inputDetails)
	json.Unmarshal(u["prompt_tokens_details"], &promptDetails)
	next := compatibleCacheUsage(u, inputDetails, promptDetails)
	var split json.RawMessage
	if compatibleNestedWrite(inputDetails, promptDetails).State == CacheCountMissing {
		split = u["cache_creation"]
	}
	// A relay may report both an aggregate and its TTL breakdown. Use the
	// larger observation once, so the billed input remains inclusive.
	for _, details := range []map[string]json.RawMessage{inputDetails, promptDetails} {
		if tiers := details["cache_write_tokens_details"]; tiers != nil {
			split = tiers
			next.Write = cacheCreationCount(next.Write, tiers)
			break
		}
	}
	m.applyUsage(u, next, split, true, false, false)
}

type compatibleContent struct {
	Content          string
	Role             string
	ReasoningContent string `json:"reasoning_content"`
	Reasoning        json.RawMessage
	ToolCalls        json.RawMessage `json:"tool_calls"`
}

func (c compatibleContent) hasReasoning() bool {
	switch strings.TrimSpace(string(c.Reasoning)) {
	case "", "null", `""`, "[]", "{}":
		return c.ReasoningContent != ""
	default:
		return true
	}
}

// Some Gemini-compatible replies report thoughts separately from usage.
func (m *Metrics) observeThoughts(metadata map[string]json.RawMessage) {
	count := cacheCount(metadata["thoughtsTokenCount"])
	if count.State == CacheCountMissing {
		return
	}
	if count.State == CacheCountInvalid {
		m.UsageInvalid = true
		return
	}
	if m.CacheUsage == nil || m.CacheUsage.Thinking.State == CacheCountMissing || count.Value > m.ThinkingTokens {
		compatibleUsage(map[string]json.RawMessage{"thoughtsTokenCount": metadata["thoughtsTokenCount"]}, m)
	}
}

type compatibleChoice struct {
	Usage        map[string]json.RawMessage
	Message      compatibleContent
	Delta        compatibleContent
	FinishReason *string `json:"finish_reason"`
	Logprobs     json.RawMessage
}

func (c compatibleChoice) hasSample() bool {
	if c.FinishReason != nil && *c.FinishReason != "" {
		return true
	}
	if len(c.Logprobs) > 0 {
		var logprobs map[string]json.RawMessage
		if json.Unmarshal(c.Logprobs, &logprobs) == nil && len(logprobs) > 0 {
			return true
		}
	}
	for _, content := range [...]compatibleContent{c.Message, c.Delta} {
		if content.Content != "" || content.ReasoningContent != "" || content.Role == "assistant" {
			return true
		}
		if len(content.ToolCalls) > 0 {
			var calls []struct {
				ID       string
				Function struct{ Name, Arguments string }
			}
			if json.Unmarshal(content.ToolCalls, &calls) == nil {
				for _, call := range calls {
					if call.ID != "" || call.Function.Name != "" || call.Function.Arguments != "" {
						return true
					}
				}
			}
		}
	}
	return false
}

func compatibleErrorDetail(raw, nested json.RawMessage, topLevel bool, key string) string {
	detail := apiErrorDetail(nested, 1200, key)
	if detail == "" && topLevel {
		detail = apiErrorDetail(raw, 1200, key)
	}
	return detail
}

func parseCompatibleJSON(raw []byte, protocol string, m *Metrics) error {
	return parseCompatibleReply(raw, protocol, m, "", "")
}

type compatibleReply struct {
	ID                string
	Type              string
	Code              json.RawMessage
	Error             json.RawMessage
	Status            string
	Response          json.RawMessage
	IncompleteDetails struct{ Reason string } `json:"incomplete_details"`
	Fingerprint       string                  `json:"system_fingerprint"`
	Results           json.RawMessage
	Usage             map[string]json.RawMessage
	UsageMetadata     map[string]json.RawMessage
	Output            []struct {
		Type    string
		Content []struct{ Type, Text string }
	}
	Choices []compatibleChoice
}

func parseCompatibleReply(raw []byte, protocol string, m *Metrics, key, rawPath string) error {
	m.Protocol = protocol
	var d *compatibleReply
	decodeErr := json.Unmarshal(raw, &d)
	if d == nil {
		return fmt.Errorf("invalid upstream JSON")
	}
	usage := d.Usage
	if len(usage) == 0 && len(d.Choices) > 0 {
		usage = d.Choices[0].Usage
	}
	compatibleUsage(usage, m)
	m.observeThoughts(d.UsageMetadata)
	failed := d.Type == "error" || len(d.Error) > 0 && string(d.Error) != "null"
	reason := ""
	if m.hubV15Retry && len(d.Response) != 0 {
		if nested, present := projectRawAPIError(d.Response, "responses"); present {
			m.observeError(nested)
			m.Err = nested.logicalDetail(1200, key)
			return fmt.Errorf("upstream error: %s", m.Err)
		}
	}
	explicitError := m.hubV15Retry && errorCode(d.Type, d.Code)
	if m.logicalErrors && (m.Status >= 400 || hasAPIError(d.Type, d.Code, d.Error) || explicitError) {
		successProtocol := protocol
		if decodeErr != nil {
			successProtocol = ""
		} else if rawPath == "/tools/search" {
			successProtocol = "search"
		}
		projected, present := projectRawAPIError(raw, successProtocol)
		failed = apiErrorForStatus(projected, present, m.Status) || explicitError
		if failed {
			m.observeError(projected)
			reason = projected.logicalDetail(1200, key)
		}
	} else if failed {
		reason = compatibleErrorDetail(raw, d.Error, d.Type == "error", key)
	}
	if failed {
		if reason != "" {
			m.Err = reason
			return fmt.Errorf("upstream error: %s", reason)
		}
		return fmt.Errorf("upstream error")
	}
	if decodeErr != nil {
		return fmt.Errorf("invalid upstream JSON")
	}
	extractToolEvidence(raw, protocol, m)
	if protocol == "responses" {
		if rawPath != "/responses" && d.Output == nil && !(m.hubV14Completion && d.Status == "incomplete") {
			return fmt.Errorf("missing response output")
		}
		for _, o := range d.Output {
			if o.Type == "reasoning" {
				m.HasReasoningBlock = true
			}
			for _, b := range o.Content {
				if b.Type == "output_text" {
					m.Answer += b.Text
				} else if b.Type == "reasoning_text" || b.Type == "summary_text" {
					m.HasReasoningBlock = true
				}
			}
		}
		m.StopReason = "end_turn"
		if d.Status == "incomplete" {
			m.StopReason = "max_tokens"
			if m.hubV14Completion {
				m.StopReason = "incomplete"
				m.incompleteReason = logicalErrorDetail(d.IncompleteDetails.Reason, key, 120)
				switch strings.TrimSpace(d.IncompleteDetails.Reason) {
				case "max_output_tokens", "max_tokens", "length":
					m.StopReason = "max_tokens"
				case "content_filter":
					m.StopReason = "content_filter"
				}
			}
		}
	} else {
		if rawPath != "" {
			// An explicit empty list with an ID is evidence for parameter
			// probes. Native search uses its results array instead.
			// A completion fingerprint without its choice list is not a
			// well-formed completion. Usage-only objects may omit the list.
			if rawPath == "/chat/completions" && d.Fingerprint != "" && d.Choices == nil {
				return fmt.Errorf("missing choices")
			}
			sampleSeen := m.hasReportedUsage(usage) || d.Fingerprint != "" ||
				d.ID != "" && d.Choices != nil && len(d.Choices) == 0
			if rawPath == "/tools/search" {
				var results []json.RawMessage
				sampleSeen = sampleSeen || json.Unmarshal(d.Results, &results) == nil && results != nil
			}
			for _, choice := range d.Choices {
				sampleSeen = sampleSeen || choice.hasSample()
			}
			if !sampleSeen {
				return fmt.Errorf("upstream response has no usable content or usage")
			}
		}
		if len(d.Choices) == 0 {
			if rawPath != "" {
				return nil
			}
			return fmt.Errorf("missing choices")
		}
		m.Answer = d.Choices[0].Message.Content
		m.HasReasoningBlock = m.HasReasoningBlock || d.Choices[0].Message.hasReasoning()
		if reason := d.Choices[0].FinishReason; reason != nil {
			m.StopReason = *reason
		}
		if m.StopReason == "length" {
			m.StopReason = "max_tokens"
		}
	}
	return nil
}
func parseCompatibleStream(body io.Reader, protocol string, m *Metrics) error {
	return parseCompatibleStreamWithOptions(body, protocol, m, false)
}
func parseCompatibleStreamWithOptions(body io.Reader, protocol string, m *Metrics, bounded bool) error {
	return parseCompatibleEvents(body, protocol, m, bounded, nil, "")
}
func parseCompatibleEvents(body io.Reader, protocol string, m *Metrics, bounded bool, onFrame func(string), key string) (streamErr error) {
	m.Protocol = protocol
	var observed Metrics
	invalidObservation := false
	// Keep at most one independently usable report for a failed attempt.
	// Successful streams still use the normal streaming accounting path.
	rememberUsage := func(usage map[string]json.RawMessage) bool {
		if len(usage) == 0 {
			return false
		}
		candidate := Metrics{Protocol: protocol, Status: http.StatusOK}
		compatibleUsage(usage, &candidate)
		candidate = finishUsage(candidate)
		invalidObservation = invalidObservation || candidate.UsageInvalid
		if !candidate.UsageKnown {
			return false
		}
		observed = candidate
		return true
	}
	if m.logicalErrors {
		defer func() {
			if streamErr == nil {
				return
			}
			m.UsageInvalid = m.UsageInvalid || invalidObservation
			m.reportedThinkingOrTotal = observed.reportedThinkingOrTotal
			m.CacheUsage = observed.CacheUsage
			if m.CacheUsage == nil {
				m.CacheUsage = &CacheUsage{}
			}
			m.cacheWriteFive, m.cacheWriteHour = observed.cacheWriteFive, observed.cacheWriteHour
			m.projectUsage(true)
		}()
	}
	scanner := bufio.NewScanner(boundedResponseReader(body))
	scanner.Buffer(make([]byte, 65536), 4<<20)
	var lines []string
	var eventName string
	rawResponses := protocol == "responses" && onFrame != nil
	sampleSeen := false
	var answerBuilder strings.Builder
	appendText := func(text string) {
		if bounded {
			answerBuilder.WriteString(text)
			m.Answer = answerBuilder.String()
		} else {
			m.Answer += text
		}
	}
	flush := func() error {
		name := eventName
		eventName = ""
		if len(lines) == 0 {
			return nil
		}
		raw := strings.Join(lines, "\n")
		lines = nil
		// A relay can put the event type only in the SSE event line.
		// Keep the wire and accounting projections on the same event.
		if (rawResponses || m.hubV15Retry && (name == "error" || isResponsesTerminalEvent(name))) && name != "" && raw != "[DONE]" {
			var fields map[string]json.RawMessage
			if json.Unmarshal([]byte(raw), &fields) == nil && fields != nil && fields["type"] == nil {
				fields["type"], _ = json.Marshal(name)
				typed, _ := json.Marshal(fields)
				raw = string(typed)
			}
		}
		if onFrame != nil {
			onFrame(raw)
		}
		if raw == "[DONE]" {
			if !sampleSeen {
				return fmt.Errorf("upstream stream ended without a usable event or usage")
			}
			m.StreamComplete = true
			return nil
		}
		var d struct {
			Type          string
			Delta         string
			Response      json.RawMessage
			Usage         map[string]json.RawMessage
			UsageMetadata map[string]json.RawMessage
			Item          struct{ Type string }
			Code          json.RawMessage
			Error         json.RawMessage
			Fingerprint   string `json:"system_fingerprint"`
			Choices       []compatibleChoice
		}
		if err := json.Unmarshal([]byte(raw), &d); err != nil {
			if m.logicalErrors {
				if upstream := UpstreamResponseError(http.StatusOK, []byte(raw), key, ""); upstream != nil {
					m.observeResponseError([]byte(raw), "")
					visitCompatibleErrorUsage([]byte(raw), protocol, rememberUsage)
					return upstream
				}
			}
			return fmt.Errorf("invalid SSE JSON")
		}
		if m.hubV15Retry && len(d.Response) > 0 && !isResponsesTerminalEvent(d.Type) {
			if nested, present := projectRawAPIError(d.Response, "responses"); present {
				m.observeError(nested)
				visitCompatibleErrorUsage([]byte(raw), protocol, rememberUsage)
				return compatibleStreamError(nested.logicalDetail(1200, key))
			}
		}
		failedEvent := m.hubV15Retry && errorCode(d.Type, d.Code) || d.Type == "error" || d.Type == "response.failed" || len(d.Error) > 0 && string(d.Error) != "null"
		if m.logicalErrors && (failedEvent || hasAPIError(d.Type, d.Code, d.Error) || protocol == "responses" && isResponsesTerminalEvent(d.Type)) {
			projected, present := projectRawAPIError([]byte(raw), protocol)
			if failedEvent || present {
				m.observeError(projected)
				if protocol == "responses" && (d.Type == "response.completed" || d.Type == "response.incomplete") {
					m.Answer = ""
				}
				visitCompatibleErrorUsage([]byte(raw), protocol, rememberUsage)
				return compatibleStreamError(projected.logicalDetail(1200, key))
			}
		}
		usage := d.Usage
		if len(usage) == 0 {
			for _, choice := range d.Choices {
				if len(choice.Usage) > 0 {
					usage = choice.Usage
					break
				}
			}
		}
		// Responses normally reports usage in the response envelope. A
		// standalone usage sample or explicit error may report it directly.
		if protocol != "responses" || d.Type == "" || failedEvent {
			compatibleUsage(usage, m)
			if m.logicalErrors {
				rememberUsage(usage)
			}
			sampleSeen = sampleSeen || m.hasReportedUsage(usage) || d.Fingerprint != ""
		}
		if failedEvent {
			detail := compatibleErrorDetail(json.RawMessage(raw), d.Error, d.Type == "error", key)
			if protocol == "responses" && d.Type == "response.failed" {
				var failed struct {
					Error json.RawMessage
					Usage map[string]json.RawMessage
				}
				if json.Unmarshal(d.Response, &failed) == nil {
					compatibleUsage(failed.Usage, m)
					if detail == "" {
						detail = apiErrorDetail(failed.Error, 1200, key)
					}
				}
			}
			return compatibleStreamError(detail)
		}
		m.observeThoughts(d.UsageMetadata)
		if protocol == "responses" {
			if d.Item.Type == "reasoning" {
				m.HasReasoningBlock = true
			}
			switch d.Type {
			case "response.reasoning_summary_text.delta", "response.reasoning_text.delta":
				m.HasReasoningBlock = true
			case "response.output_text.delta":
				sampleSeen = sampleSeen || d.Delta != ""
				appendText(d.Delta)
			case "response.completed", "response.incomplete":
				streamed := m.Answer
				m.Answer = ""
				reply := d.Response
				if m.hubV14Completion && d.Type == "response.incomplete" {
					var fields map[string]json.RawMessage
					if json.Unmarshal(reply, &fields) == nil && fields != nil {
						fields["status"] = json.RawMessage(`"incomplete"`)
						reply, _ = json.Marshal(fields)
					}
				}
				rawPath := ""
				if rawResponses {
					rawPath = "/responses"
				}
				err := parseCompatibleReply(reply, protocol, m, key, rawPath)
				// A terminal event can omit the refusal already streamed in
				// deltas. Do not promote ordinary unfinished text to an answer.
				if m.checkClientGate && m.Answer == "" && IsClientGateReply(streamed) {
					m.Answer = streamed
				}
				if err != nil {
					if m.logicalErrors {
						visitCompatibleErrorUsage([]byte(raw), protocol, rememberUsage)
					}
					return err
				}
				m.StreamComplete = true
			}
		} else {
			for _, c := range d.Choices {
				sampleSeen = sampleSeen || c.hasSample()
				m.HasReasoningBlock = m.HasReasoningBlock || c.Delta.hasReasoning()
				appendText(c.Delta.Content)
				if c.FinishReason != nil {
					m.StopReason = *c.FinishReason
					if m.StopReason == "length" {
						m.StopReason = "max_tokens"
					}
				}
			}
		}
		return nil
	}
	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			if err := flush(); err != nil {
				return err
			}
			if m.StreamComplete {
				return nil
			}
		} else if (rawResponses || m.hubV15Retry) && strings.HasPrefix(line, "event:") {
			if err := flush(); err != nil || m.StreamComplete {
				return err
			}
			eventName = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
		} else if strings.HasPrefix(line, "data:") {
			// Detect adjacent complete frames without breaking multi-line JSON.
			if rawResponses && len(lines) == 1 && json.Valid([]byte(lines[0])) {
				if err := flush(); err != nil || m.StreamComplete {
					return err
				}
			}
			lines = append(lines, strings.TrimSpace(strings.TrimPrefix(line, "data:")))
		}
	}
	if err := scanner.Err(); err != nil {
		if m.hubV15Retry {
			_ = flush()
			return v15ReadError(err)
		}
		return err
	}
	if err := flush(); err != nil {
		return err
	}
	if !m.StreamComplete {
		return fmt.Errorf("upstream stream interrupted")
	}
	return nil
}

func compatibleStreamError(detail string) error {
	if detail == "" {
		return fmt.Errorf("upstream stream error")
	}
	return fmt.Errorf("upstream stream error: %s", detail)
}

// Offer standalone reports in priority order, stopping at the first usable one.
func visitCompatibleErrorUsage(raw []byte, protocol string, accept func(map[string]json.RawMessage) bool) {
	var frame struct {
		Usage    json.RawMessage
		Response json.RawMessage
		Choices  json.RawMessage
	}
	if json.Unmarshal(raw, &frame) != nil {
		return
	}
	tryUsage := func(rawUsage json.RawMessage) bool {
		var usage map[string]json.RawMessage
		return json.Unmarshal(rawUsage, &usage) == nil && accept(usage)
	}
	if protocol == "responses" {
		var response struct{ Usage json.RawMessage }
		if json.Unmarshal(frame.Response, &response) == nil && tryUsage(response.Usage) {
			return
		}
	}
	if tryUsage(frame.Usage) {
		return
	}
	if protocol == "chat" {
		var choices []json.RawMessage
		if json.Unmarshal(frame.Choices, &choices) == nil {
			for _, rawChoice := range choices {
				var choice struct{ Usage json.RawMessage }
				if json.Unmarshal(rawChoice, &choice) == nil && tryUsage(choice.Usage) {
					return
				}
			}
		}
	}
}

// userWireContent renders the prompt plus any inline images in the shape the
// selected OpenAI-compatible protocol expects.
func userWireContent(q CallRequest, protocol string) any {
	text := userPlain(q)
	if len(q.Images) == 0 {
		return text
	}
	parts := []any{}
	if protocol == "responses" {
		if strings.TrimSpace(text) != "" {
			parts = append(parts, map[string]any{"type": "input_text", "text": text})
		}
		for _, img := range q.Images {
			parts = append(parts, map[string]any{"type": "input_image", "image_url": dataURL(img)})
		}
		return parts
	}
	if strings.TrimSpace(text) != "" {
		parts = append(parts, map[string]any{"type": "text", "text": text})
	}
	for _, img := range q.Images {
		parts = append(parts, map[string]any{"type": "image_url", "image_url": map[string]string{"url": dataURL(img)}})
	}
	return parts
}

func dataURL(img Image) string {
	return "data:" + img.MIME + ";base64," + base64.StdEncoding.EncodeToString(img.Data)
}
