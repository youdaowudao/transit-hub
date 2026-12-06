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
		return Metrics{}, fmt.Errorf("%s", Redact(err.Error()))
	}
	defer resp.Body.Close()
	m := Metrics{Status: resp.StatusCode, Protocol: protocol, Via: "direct", FirstByteMs: time.Since(start).Milliseconds()}
	defer func() {
		c.recordMetrics(finishUsage(m))
	}()
	if resp.StatusCode != 200 {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		if resp.StatusCode == http.StatusForbidden && strings.Contains(strings.ToLower(resp.Header.Get("content-type")), "text/html") && strings.Contains(strings.ToLower(resp.Header.Get("server")), "cloudflare") {
			m.Err = "HTTP 403 Cloudflare WAF blocked the source address"
			return finishUsage(m), nil
		}
		var apiErr apiErrorBody
		structured := ""
		if json.Unmarshal(errBody, &apiErr) == nil && apiErr.Error != nil {
			structured = apiErr.Error.detail(1200, c.Key)
		}
		if structured != "" {
			m.Err = fmt.Sprintf("HTTP %d %s", resp.StatusCode, structured)
		} else if c.PreserveErrorReason {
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
			m.Err = fmt.Sprintf("HTTP %d：%s", resp.StatusCode, trunc(Redact(redactKey(message, c.Key)), 1200))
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
		raw, err = readResponseBody(resp.Body)
		if err == nil {
			err = parseCompatibleReply(raw, protocol, &m, c.Key, "")
		}
	}
	if err != nil {
		m.Err = Redact(err.Error())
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
	m.applyUsage(u, next, split, true, false)
}

type compatibleContent struct {
	Content          string
	Role             string
	ReasoningContent string          `json:"reasoning_content"`
	ToolCalls        json.RawMessage `json:"tool_calls"`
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

func parseCompatibleReply(raw []byte, protocol string, m *Metrics, key, rawPath string) error {
	m.Protocol = protocol
	var d *struct {
		ID          string
		Type        string
		Error       json.RawMessage
		Status      string
		Fingerprint string `json:"system_fingerprint"`
		Results     json.RawMessage
		Usage       map[string]json.RawMessage
		Output      []struct {
			Type    string
			Content []struct{ Type, Text string }
		}
		Choices []compatibleChoice
	}
	decodeErr := json.Unmarshal(raw, &d)
	if d == nil {
		return fmt.Errorf("invalid upstream JSON")
	}
	usage := d.Usage
	if len(usage) == 0 && len(d.Choices) > 0 {
		usage = d.Choices[0].Usage
	}
	compatibleUsage(usage, m)
	if d.Type == "error" || len(d.Error) > 0 && string(d.Error) != "null" {
		if detail := compatibleErrorDetail(raw, d.Error, d.Type == "error", key); detail != "" {
			m.Err = detail
			return fmt.Errorf("upstream error: %s", detail)
		}
		return fmt.Errorf("upstream error")
	}
	if decodeErr != nil {
		return fmt.Errorf("invalid upstream JSON")
	}
	extractToolEvidence(raw, protocol, m)
	if protocol == "responses" {
		if d.Output == nil {
			return fmt.Errorf("missing response output")
		}
		for _, o := range d.Output {
			for _, b := range o.Content {
				if b.Type == "output_text" {
					m.Answer += b.Text
				}
			}
		}
		m.StopReason = "end_turn"
		if d.Status == "incomplete" {
			m.StopReason = "max_tokens"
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
func parseCompatibleEvents(body io.Reader, protocol string, m *Metrics, bounded bool, onFrame func(string), key string) error {
	m.Protocol = protocol
	scanner := bufio.NewScanner(boundedResponseReader(body))
	scanner.Buffer(make([]byte, 65536), 4<<20)
	var lines []string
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
		if len(lines) == 0 {
			return nil
		}
		raw := strings.Join(lines, "\n")
		lines = nil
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
			Type        string
			Delta       string
			Response    json.RawMessage
			Usage       map[string]json.RawMessage
			Error       json.RawMessage
			Fingerprint string `json:"system_fingerprint"`
			Choices     []compatibleChoice
		}
		if err := json.Unmarshal([]byte(raw), &d); err != nil {
			return fmt.Errorf("invalid SSE JSON")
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
		failedEvent := d.Type == "error" || d.Type == "response.failed" || len(d.Error) > 0 && string(d.Error) != "null"
		// Responses normally reports usage in the response envelope. A
		// standalone usage sample or explicit error may report it directly.
		if protocol != "responses" || d.Type == "" || failedEvent {
			compatibleUsage(usage, m)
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
			if detail != "" {
				return fmt.Errorf("upstream stream error: %s", detail)
			}
			return fmt.Errorf("upstream stream error")
		}
		if protocol == "responses" {
			switch d.Type {
			case "response.output_text.delta":
				sampleSeen = sampleSeen || d.Delta != ""
				appendText(d.Delta)
			case "response.completed", "response.incomplete":
				m.Answer = ""
				if err := parseCompatibleReply(d.Response, protocol, m, key, ""); err != nil {
					return err
				}
				m.StreamComplete = true
			}
		} else {
			for _, c := range d.Choices {
				sampleSeen = sampleSeen || c.hasSample()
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
		} else if strings.HasPrefix(line, "data:") {
			lines = append(lines, strings.TrimSpace(strings.TrimPrefix(line, "data:")))
		}
	}
	if err := scanner.Err(); err != nil {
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
