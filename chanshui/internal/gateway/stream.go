package gateway

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"unicode/utf8"
)

func parseStream(body io.Reader, m *Metrics) error { return parseStreamWithOptions(body, m, true) }

func parseStreamWithOptions(body io.Reader, m *Metrics, retain bool) error {
	return parseMessagesStream(body, m, retain, nil, "")
}

func parseMessagesStream(body io.Reader, m *Metrics, retain bool, raw *rawMessagesEvidence, key string) error {
	sc := bufio.NewScanner(boundedResponseReader(body))
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	var parts []string
	sampleSeen := false
	var answerBuilder, thinkingBuilder, signatureBuilder strings.Builder
	buildersReady := false
	appendText := func(answer, thinking, signature string) {
		if retain {
			m.Answer += answer
			m.ThinkingText += thinking
			m.Signature += signature
			return
		}
		if !buildersReady {
			answerBuilder.WriteString(m.Answer)
			thinkingBuilder.WriteString(m.ThinkingText)
			signatureBuilder.WriteString(m.Signature)
			buildersReady = true
		}
		answerBuilder.WriteString(answer)
		thinkingBuilder.WriteString(thinking)
		signatureBuilder.WriteString(signature)
		m.Answer = answerBuilder.String()
		m.ThinkingText = thinkingBuilder.String()
		m.Signature = signatureBuilder.String()
	}
	type toolBuffer struct {
		id       string
		name     string
		args     strings.Builder
		fallback json.RawMessage
	}
	tools := map[int]*toolBuffer{}
	var openThinking map[int]int
	flush := func() error {
		if len(parts) == 0 {
			return nil
		}
		payload := strings.Join(parts, "\n")
		parts = nil
		if m.StreamComplete {
			return nil
		}
		if payload == "[DONE]" {
			if !sampleSeen {
				return fmt.Errorf("Messages stream ended without a usable event or usage")
			}
			m.StreamComplete = true
			return nil
		}
		var e struct {
			Index        *int
			Type         string
			Message      json.RawMessage
			ContentBlock contentBlock `json:"content_block"`
			Delta        struct {
				Type, Text, Thinking, Signature string
				PartialJSON                     string `json:"partial_json"`
				StopReason                      string `json:"stop_reason"`
			}
			Usage             json.RawMessage
			ContextManagement json.RawMessage `json:"context_management"`
			Code              json.RawMessage
			Error             json.RawMessage
		}
		if err := json.Unmarshal([]byte(payload), &e); err != nil {
			if m.logicalErrors {
				if upstream := UpstreamResponseError(http.StatusOK, []byte(payload), key, ""); upstream != nil {
					m.observeResponseError([]byte(payload), "")
					recordMessagesErrorUsage([]byte(payload), m)
					return upstream
				}
			}
			return fmt.Errorf("invalid SSE JSON")
		}
		explicitError := m.hubV15Retry && errorCode(e.Type, e.Code)
		if m.logicalErrors && (explicitError || e.Type == "message_start" || hasAPIError(e.Type, e.Code, e.Error)) {
			if projected, failed := projectRawAPIError([]byte(payload), "messages"); failed || explicitError {
				m.observeError(projected)
				recordMessagesErrorUsage([]byte(payload), m)
				if detail := projected.logicalDetail(200, key); detail != "" {
					return fmt.Errorf("upstream SSE error: %s", detail)
				}
				return fmt.Errorf("upstream SSE error")
			}
		}
		index := 0
		if e.Index != nil {
			index = *e.Index
		}
		explicitIndex := e.Index != nil && index >= 0
		switch e.Type {
		case "message_start":
			observed, err := parseMessagesJSON(e.Message, m, nil, key)
			if err != nil {
				return err
			}
			if m.Err != "" {
				return fmt.Errorf("%s", m.Err)
			}
			sampleSeen = sampleSeen || observed
		case "content_block_start":
			sampleSeen = sampleSeen || e.ContentBlock.Type != ""
			if e.ContentBlock.Type == "thinking" || e.ContentBlock.Type == "redacted_thinking" {
				m.HasReasoningBlock = true
			}
			m.Blocks = append(m.Blocks, e.ContentBlock.Type)
			if raw == nil {
				appendText(e.ContentBlock.Text, e.ContentBlock.Thinking, e.ContentBlock.Signature)
			} else if e.ContentBlock.Type == "compaction" {
				raw.HasCompaction = true
			}
			if raw != nil && explicitIndex {
				delete(openThinking, index)
				if e.ContentBlock.Type == "thinking" {
					if openThinking == nil {
						openThinking = make(map[int]int)
					}
					openThinking[index] = utf8.RuneCountInString(e.ContentBlock.Thinking)
				}
			}
			if e.ContentBlock.Type == "tool_use" {
				tools[index] = &toolBuffer{id: e.ContentBlock.ID, name: e.ContentBlock.Name, fallback: e.ContentBlock.Input}
			}
		case "content_block_delta":
			sampleSeen = sampleSeen || e.Delta.Text != "" || e.Delta.Thinking != "" || e.Delta.Signature != ""
			if e.Delta.Type == "thinking_delta" || e.Delta.Type == "signature_delta" {
				m.HasReasoningBlock = true
			}
			if raw == nil {
				appendText(e.Delta.Text, e.Delta.Thinking, e.Delta.Signature)
			} else {
				switch e.Delta.Type {
				case "text_delta":
					answerBuilder.WriteString(e.Delta.Text)
				case "thinking_delta":
					answerBuilder.WriteString(e.Delta.Thinking)
					if length, open := openThinking[index]; explicitIndex && open {
						openThinking[index] = length + utf8.RuneCountInString(e.Delta.Thinking)
					}
				case "signature_delta":
					if e.Delta.Signature != "" {
						raw.Signature = e.Delta.Signature
					}
				}
				raw.Answer = answerBuilder.String()
			}
			if e.Delta.Type == "input_json_delta" {
				if tool := tools[index]; tool != nil {
					tool.args.WriteString(e.Delta.PartialJSON)
				}
			}
		case "content_block_stop":
			if raw != nil && explicitIndex {
				raw.ThinkingLen += openThinking[index]
				delete(openThinking, index)
			}
			if tool := tools[index]; tool != nil {
				args := json.RawMessage(tool.args.String())
				if len(args) == 0 {
					args = tool.fallback
				}
				if tool.id != "" && tool.name != "" && json.Valid(args) {
					m.ToolCalls = append(m.ToolCalls, ToolCall{ID: tool.id, Name: tool.name, Arguments: args})
				}
				delete(tools, index)
			}
		case "message_delta":
			m.StopReason = e.Delta.StopReason
			sampleSeen = sampleSeen || m.StopReason != ""
			if raw != nil {
				if e.Delta.StopReason != "" {
					raw.StopReason = e.Delta.StopReason
				}
				raw.readContextManagement(e.ContextManagement)
				sampleSeen = sampleSeen || raw.AppliedEdits > 0
			}
		}
		var usageErr error
		if len(e.Usage) > 0 {
			var fields map[string]json.RawMessage
			if usageErr = json.Unmarshal(e.Usage, &fields); usageErr == nil {
				messagesUsage(fields, m, e.Type == "message_delta")
				sampleSeen = sampleSeen || m.hasReportedUsage(fields)
				var typed usageBlock
				usageErr = json.Unmarshal(e.Usage, &typed)
			}
		}
		if e.Type == "error" || len(e.Error) > 0 && string(e.Error) != "null" {
			if detail := apiErrorDetail(e.Error, 1200, key); detail != "" {
				return fmt.Errorf("upstream SSE error: %s", detail)
			}
			return fmt.Errorf("upstream SSE error")
		}
		if usageErr != nil {
			return usageErr
		}
		if e.Type == "message_stop" {
			if !sampleSeen {
				return fmt.Errorf("Messages stream ended without a usable event or usage")
			}
			m.StreamComplete = true
		}
		if retain {
			m.SSEFrames = append(m.SSEFrames, payload)
		}
		m.ThinkLen = utf8.RuneCountInString(m.ThinkingText)
		m.SigLen = len(m.Signature)
		return nil
	}
	for sc.Scan() {
		line := sc.Text()
		if line == "" {
			if err := flush(); err != nil {
				return err
			}
			if m.StreamComplete {
				return nil
			}
			continue
		}
		if strings.HasPrefix(line, "data:") {
			parts = append(parts, strings.TrimPrefix(strings.TrimPrefix(line, "data:"), " "))
		}
	}
	if err := sc.Err(); err != nil {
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
		return fmt.Errorf("SSE stream ended without message_stop or [DONE]")
	}
	return nil
}

func recordMessagesErrorUsage(raw []byte, m *Metrics) {
	var frame struct {
		Type    json.RawMessage
		Usage   json.RawMessage
		Message json.RawMessage
	}
	if json.Unmarshal(raw, &frame) != nil {
		return
	}
	var message struct{ Usage map[string]json.RawMessage }
	if json.Unmarshal(frame.Message, &message) == nil {
		applyMessagesUsage(message.Usage, m, false, true)
	}
	var usage map[string]json.RawMessage
	if json.Unmarshal(frame.Usage, &usage) == nil {
		var eventType string
		_ = json.Unmarshal(frame.Type, &eventType)
		applyMessagesUsage(usage, m, eventType == "message_delta", true)
	}
}
