package gateway

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"
)

const DefaultUA = "claude-cli/2.1.284 (external, claude-desktop-3p, agent-sdk/0.3.284)"

type ThinkingConfig struct {
	Type         string `json:"type"`
	Display      string `json:"display,omitempty"`
	BudgetTokens int    `json:"budget_tokens"`
}

type CacheControl struct {
	TTL string
}

type SystemBlock struct {
	Text         string
	CacheControl *CacheControl
}

// Image is one inline prompt image; Data is raw bytes and each protocol
// encodes it as base64 itself.
type Image struct {
	MIME string
	Data []byte
}

type TextBlock struct {
	Text         string
	CacheControl *CacheControl
}

type CallRequest struct {
	Validate         func(Metrics) error
	ToolReply        *ToolReply
	Tools            []ToolDefinition
	ForceTool        string
	WebSearch        bool
	protocolOverride string
	Effort           string
	// SuppressDefaultEffort keeps the client-wide default out of this request.
	// Fingerprint sampling must not add a reasoning level of its own.
	SuppressDefaultEffort  bool
	Model                  string
	MaxTokens              int
	Prompt                 string
	Images                 []Image
	PromptCacheControl     *CacheControl
	UserPrefix             []TextBlock
	History                []ConversationMessage
	System                 []SystemBlock
	Thinking               *ThinkingConfig
	Temperature            *float64
	PriorUser              string
	PriorThinking          string
	PriorAnswer            string
	PriorSignature         string
	StopOnInvalidSignature bool
	Stream                 bool
	// Betas are extra anthropic-beta flags the caller asked for. They are
	// merged with the flags this client adds itself, never replaced.
	Betas []string
	// TimeoutSeconds overrides the per-request timeout when > 0. When 0 the
	// request runs under the context deadline only.
	TimeoutSeconds int
	// CaptureCacheUsage records field provenance for verified cache reports.
	CaptureCacheUsage bool
}

// thinkingDisplayUpdatesBeta gates thinking.display="updates". Without it the
// API accepts only the generally available display values and returns 400.
const thinkingDisplayUpdatesBeta = "thinking-display-updates-2026-08-18"

// betaHeader builds one comma-separated anthropic-beta value. Caller flags are
// kept as given; flags required by the request body are appended when missing.
// Duplicates are dropped, order is preserved.
func betaHeader(req CallRequest) string {
	var flags []string
	seen := map[string]bool{}
	add := func(raw string) {
		for _, f := range strings.Split(raw, ",") {
			f = strings.TrimSpace(f)
			if f == "" || seen[f] {
				continue
			}
			seen[f] = true
			flags = append(flags, f)
		}
	}
	for _, b := range req.Betas {
		add(b)
	}
	if req.PriorSignature != "" {
		add("interleaved-thinking-2025-05-14")
	}
	if req.Thinking != nil && req.Thinking.Display == "updates" {
		add(thinkingDisplayUpdatesBeta)
	}
	return strings.Join(flags, ",")
}

type ConversationMessage struct {
	Role         string
	Content      string
	CacheControl *CacheControl
}

type Metrics struct {
	cacheWriteFive, cacheWriteHour CacheCount
	reportedThinkingOrTotal        bool
	UsageInvalid                   bool `json:"-"`
	ReceivedAtMs                   int64
	UsageKnown                     bool
	StreamExpected                 bool `json:"-"`
	CacheRequired                  bool `json:"-"`
	ToolCalls                      []ToolCall
	WebSearchInvoked               bool
	WebSearchCompleted             bool
	SearchURLs                     []string
	Attempts                       int
	Protocol                       string
	// Effort is the reasoning effort actually sent on the final attempt; an
	// empty value means the request went out without one. EffortFallback marks
	// a retry that dropped the site default because the upstream rejected it.
	Effort             string
	EffortFallback     bool
	CacheReadReported  bool
	CacheWriteReported bool
	CacheUsage         *CacheUsage `json:"-"`
	Status             int
	Ms                 int64
	Err                string
	Answer             string
	Blocks             []string
	StopReason         string
	RefusalCategory    string
	InputTokens        int
	OutputTokens       int
	OutputReported     bool
	// ThinkingTokens is the reported thinking or reasoning token count.
	ThinkingTokens  int
	CacheCreation5m int
	CacheCreation1h int
	CacheRead       int
	ThinkLen        int
	SigLen          int
	ThinkingText    string
	Signature       string
	// CacheHeader is the first non-empty of x-cache / cf-cache-status.
	CacheHeader string
	// Via is "direct" for plain HTTP transport, "proxy" once a proxy
	// transport is installed on Client.HTTP.
	Via string
	// SSEFrames holds raw `data: ` payload lines when Stream is true.
	UsagePresent   bool
	StreamComplete bool
	FirstByteMs    int64
	SSEFrames      []string
}

type Client struct {
	// Optional observers attach persistence to a complete original call. They
	// never select prompts, change retries, or replace response classification.
	BeforeCall func(context.Context, CallRequest) (context.Context, error)
	AfterCall  func(context.Context, CallRequest, Metrics, error) error

	// Optional Hub limits leave standalone defaults unchanged.
	RetryLimit          *int
	AnthropicAuth       string
	DiscardSSEFrames    bool
	PreserveErrorReason bool
	UseV12ProbeRules    bool

	Mode string
	// DefaultEffort is used when a request does not set one. Detection runs at
	// "medium"; a rejected effort falls back to sending nothing.
	DefaultEffort string
	NoRetry       bool
	RetryDelay    time.Duration
	BaseURL       string
	Key           string
	HTTP          *http.Client
	UA            string
	Usage         *UsageTracker
}

func apiBase(raw string) string {
	base := strings.TrimRight(strings.TrimSpace(raw), "/")
	for _, suffix := range []string{"/chat/completions", "/messages", "/responses", "/models"} {
		if strings.HasSuffix(base, suffix) {
			base = strings.TrimRight(strings.TrimSuffix(base, suffix), "/")
			break
		}
	}
	if !strings.HasSuffix(base, "/v1") {
		base += "/v1"
	}
	return base
}

type wireSystemBlock struct {
	Type         string          `json:"type"`
	Text         string          `json:"text"`
	CacheControl *map[string]any `json:"cache_control,omitempty"`
}

type wireThinking struct {
	Type         string `json:"type"`
	Display      string `json:"display,omitempty"`
	BudgetTokens int    `json:"budget_tokens,omitempty"`
}

type wireRequest struct {
	Temperature  *float64          `json:"temperature,omitempty"`
	Tools        []any             `json:"tools,omitempty"`
	ToolChoice   any               `json:"tool_choice,omitempty"`
	OutputConfig map[string]string `json:"output_config,omitempty"`
	Model        string            `json:"model"`
	MaxTokens    int               `json:"max_tokens"`
	Stream       bool              `json:"stream"`
	System       []wireSystemBlock `json:"system,omitempty"`
	Thinking     *wireThinking     `json:"thinking,omitempty"`
	Messages     []wireMessage     `json:"messages"`
}

type wireMessage struct {
	Role    string `json:"role"`
	Content any    `json:"content"`
}

func (c *Client) ua() string {
	if c.UA != "" {
		return c.UA
	}
	return DefaultUA
}

func (c *Client) http() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return http.DefaultClient
}

// CallMessages POSTs one /v1/messages request and returns full response
// metrics. HTTP-level errors and API error bodies land in Metrics.Err, not in
// the returned Go error; the Go error is reserved for transport failures.
// 429 handling is the caller's job.
func (c *Client) callMessagesOnce(ctx context.Context, req CallRequest) (Metrics, error) {
	base := apiBase(c.BaseURL)
	wire := wireRequest{
		Model:     req.Model,
		MaxTokens: req.MaxTokens,
		Stream:    req.Stream,
		Messages:  make([]wireMessage, 0, len(req.History)+1),
	}
	for _, message := range req.History {
		wire.Messages = append(wire.Messages, wireMessage{Role: message.Role, Content: messageContent(message.Content, message.CacheControl)})
	}
	if req.PriorSignature != "" {
		priorText := strings.TrimSpace(req.PriorAnswer)
		if priorText == "" {
			priorText = "Done."
		}
		wire.Messages = append(wire.Messages,
			wireMessage{Role: "user", Content: req.PriorUser},
			wireMessage{Role: "assistant", Content: []any{
				map[string]any{"type": "thinking", "thinking": req.PriorThinking, "signature": req.PriorSignature},
				map[string]any{"type": "text", "text": priorText},
			}},
		)
	}
	wire.Messages = append(wire.Messages, wireMessage{Role: "user", Content: userContent(req.UserPrefix, req.Prompt, req.PromptCacheControl, req.Images)})
	if req.ToolReply != nil {
		reply := req.ToolReply
		wire.Messages = append(wire.Messages, wireMessage{Role: "assistant", Content: []any{map[string]any{"type": "tool_use", "id": reply.Call.ID, "name": reply.Call.Name, "input": reply.Call.Arguments}}}, wireMessage{Role: "user", Content: []any{map[string]any{"type": "tool_result", "tool_use_id": reply.Call.ID, "content": reply.Output}}})
	}
	if req.Effort != "" {
		wire.OutputConfig = map[string]string{"effort": req.Effort}
	}
	for _, b := range req.System {
		sb := wireSystemBlock{Type: "text", Text: b.Text}
		if b.CacheControl != nil {
			cc := map[string]any{"type": "ephemeral"}
			if b.CacheControl.TTL != "" {
				cc["ttl"] = b.CacheControl.TTL
			}
			sb.CacheControl = &cc
		}
		wire.System = append(wire.System, sb)
	}
	if req.Thinking != nil {
		wire.Thinking = &wireThinking{
			Type:         req.Thinking.Type,
			Display:      req.Thinking.Display,
			BudgetTokens: req.Thinking.BudgetTokens,
		}
	}
	wire.Temperature = req.Temperature
	wire.Tools, wire.ToolChoice = toolWire(req, "messages")
	body, err := json.Marshal(wire)
	if err != nil {
		return Metrics{}, fmt.Errorf("marshal request: %w", err)
	}

	callCtx := ctx
	if req.TimeoutSeconds > 0 {
		var cancel context.CancelFunc
		callCtx, cancel = context.WithTimeout(ctx, time.Duration(req.TimeoutSeconds)*time.Second)
		defer cancel()
	}

	httpReq, err := http.NewRequestWithContext(callCtx, http.MethodPost, base+"/messages", bytes.NewReader(body))
	if err != nil {
		return Metrics{}, fmt.Errorf("build request: %w", err)
	}
	if c.AnthropicAuth == "bearer" {
		httpReq.Header.Set("Authorization", "Bearer "+c.Key)
	} else {
		httpReq.Header.Set("x-api-key", c.Key)
	}
	httpReq.Header.Set("anthropic-version", "2023-06-01")
	httpReq.Header.Set("content-type", "application/json")
	httpReq.Header.Set("user-agent", c.ua())
	if beta := betaHeader(req); beta != "" {
		httpReq.Header.Set("anthropic-beta", beta)
	}

	start := time.Now()
	httpResp, err := c.http().Do(httpReq)
	if err != nil {
		return Metrics{Ms: time.Since(start).Milliseconds()}, fmt.Errorf("do request: %s", Redact(err.Error()))
	}
	defer httpResp.Body.Close()

	m := Metrics{
		Status: httpResp.StatusCode, Protocol: "messages",
		Ms:  time.Since(start).Milliseconds(),
		Via: "direct",
	}
	m.CacheUsage = &CacheUsage{}
	m.StreamExpected = req.Stream && strings.Contains(httpResp.Header.Get("Content-Type"), "text/event-stream")
	m.CacheRequired = req.CaptureCacheUsage
	defer func() {
		c.recordMetrics(finishUsage(m))
	}()
	m.CacheHeader = firstNonEmpty(httpResp.Header.Get("x-cache"), httpResp.Header.Get("cf-cache-status"))

	readErr := func() error {
		if req.Stream && httpResp.StatusCode == 200 && strings.Contains(httpResp.Header.Get("Content-Type"), "text/event-stream") {
			return c.readStream(httpResp.Body, &m)
		}
		raw, err := readResponseBody(httpResp.Body)
		if err != nil {
			return err
		}
		_, err = parseMessagesJSON(raw, &m, nil, c.Key)
		return err
	}()
	if httpResp.StatusCode == http.StatusForbidden && strings.Contains(strings.ToLower(httpResp.Header.Get("content-type")), "text/html") && strings.Contains(strings.ToLower(httpResp.Header.Get("server")), "cloudflare") {
		m.Err = "HTTP 403 Cloudflare WAF blocked the source address"
	}
	m.FirstByteMs = m.Ms
	m.Ms = time.Since(start).Milliseconds()
	if readErr != nil {
		if m.Err == "" {
			m.Err = "HTTP " + itoa(httpResp.StatusCode) + " read: " + trunc(Redact(redactKey(readErr.Error(), c.Key)), 200)
		}
		return finishUsage(m), nil
	}
	if m.Err == "" && httpResp.StatusCode != 200 {
		m.Err = "HTTP " + itoa(httpResp.StatusCode)
	}
	return finishUsage(m), nil
}

func messageContent(text string, cache *CacheControl) any {
	if cache == nil {
		return text
	}
	return []any{textPart(text, cache)}
}

func userContent(prefix []TextBlock, prompt string, promptCache *CacheControl, images []Image) any {
	if len(prefix) == 0 && len(images) == 0 {
		return messageContent(prompt, promptCache)
	}
	blocks := make([]any, 0, len(prefix)+len(images)+1)
	for _, block := range prefix {
		blocks = append(blocks, textPart(block.Text, block.CacheControl))
	}
	if strings.TrimSpace(prompt) != "" {
		blocks = append(blocks, textPart(prompt, promptCache))
	}
	for _, img := range images {
		blocks = append(blocks, map[string]any{
			"type": "image",
			"source": map[string]any{
				"type":       "base64",
				"media_type": img.MIME,
				"data":       base64.StdEncoding.EncodeToString(img.Data),
			},
		})
	}
	return blocks
}

func textPart(text string, cache *CacheControl) map[string]any {
	part := map[string]any{"type": "text", "text": text}
	if cache == nil {
		return part
	}
	control := map[string]any{"type": "ephemeral"}
	if cache.TTL != "" {
		control["ttl"] = cache.TTL
	}
	part["cache_control"] = control
	return part
}

func userPlain(q CallRequest) string {
	var b strings.Builder
	for _, block := range q.UserPrefix {
		b.WriteString(block.Text)
	}
	b.WriteString(q.Prompt)
	return b.String()
}

// readStream consumes Messages events and optionally retains decoded frames
// up to the terminal event. Error frames are returned as a redacted reason.
func (c *Client) readStream(body io.Reader, m *Metrics) error {
	return parseMessagesStream(body, m, !c.DiscardSSEFrames, nil, c.Key)
}

type apiErrorBody struct {
	Type  string         `json:"type"`
	Error *apiErrorInner `json:"error"`
}

type apiErrorInner struct {
	Type    string `json:"type"`
	Code    any    `json:"code"`
	Message string `json:"message"`
}

func (e apiErrorInner) detail(limit int, key string) string {
	code, _ := e.Code.(string)
	category := strings.TrimSpace(e.Type)
	if code != "" && code != category {
		// Delimit the protocol code so a value like invalid_api_key
		// cannot be mistaken for an authorization label in the message.
		category = strings.TrimSpace(category + " (" + code + ")")
	}
	message := trunc(Redact(redactKey(e.Message, key)), limit)
	for _, suffix := range [...]string{"api_key", "api-key", "apikey"} {
		if strings.HasSuffix(strings.ToLower(category), suffix) {
			category = "(" + category + ")"
			break
		}
	}
	return strings.TrimSpace(Redact(redactKey(category, key)) + " " + message)
}

func apiErrorDetail(raw json.RawMessage, limit int, key string) string {
	var detail apiErrorInner
	if json.Unmarshal(raw, &detail) != nil {
		return ""
	}
	return detail.detail(limit, key)
}

type messagesResponse struct {
	Content     []contentBlock `json:"content"`
	Model       string         `json:"model"`
	StopReason  string         `json:"stop_reason"`
	StopDetails *struct {
		Type     string `json:"type"`
		Category string `json:"category"`
	} `json:"stop_details"`
	Usage usageBlock `json:"usage"`
}

type contentBlock struct {
	Type      string          `json:"type"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Input     json.RawMessage `json:"input"`
	Text      string          `json:"text"`
	Thinking  string          `json:"thinking"`
	Signature string          `json:"signature"`
}

// usageBlock preserves Messages wire-type validation before acting on
// counters. Reported values are projected only by the shared usage accumulator.
type usageBlock struct {
	InputTokens   int `json:"input_tokens"`
	OutputTokens  int `json:"output_tokens"`
	CacheCreation *struct {
		Ephemeral5m int `json:"ephemeral_5m_input_tokens"`
		Ephemeral1h int `json:"ephemeral_1h_input_tokens"`
	} `json:"cache_creation"`
	CacheReadInputTokens     int `json:"cache_read_input_tokens"`
	CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
	OutputTokensDetails      *struct {
		ThinkingTokens int `json:"thinking_tokens"`
	} `json:"output_tokens_details"`
}

// parseMessagesBody fills Metrics from a Messages API JSON body, handling
// both success payloads and {"error":{...}} error bodies.
func parseMessagesBody(raw []byte, m *Metrics) error {
	_, err := parseMessagesJSON(raw, m, nil, "")
	return err
}

func parseMessagesJSON(raw []byte, m *Metrics, evidence *rawMessagesEvidence, key string) (bool, error) {
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		return false, err
	}
	var usageFields map[string]json.RawMessage
	json.Unmarshal(obj["usage"], &usageFields)
	messagesUsage(usageFields, m, false)
	if details := obj["error"]; string(obj["type"]) == `"error"` || len(details) > 0 && string(details) != "null" {
		reason := apiErrorDetail(details, 200, key)
		if reason == "" {
			reason = "上游 Messages 返回错误"
		}
		m.Err = fmt.Sprintf("HTTP %d %s", m.Status, reason)
		return false, nil
	}
	if content := obj["content"]; (len(content) == 0 || string(content) == "null") && !m.StreamExpected && evidence == nil {
		return false, fmt.Errorf("invalid Messages response: content missing")
	}
	var resp messagesResponse
	if err := json.Unmarshal(raw, &resp); err != nil {
		return false, err
	}
	sampleSeen := m.hasReportedUsage(usageFields) || resp.StopReason != ""
	for _, block := range resp.Content {
		sampleSeen = sampleSeen || block.Type != ""
	}
	if evidence != nil {
		evidence.StopReason = resp.StopReason
		evidence.readMessagesFields(obj, resp.Content)
		if sampleSeen || evidence.HasInputTransformations || evidence.AppliedEdits > 0 {
			return true, nil
		}
		return false, fmt.Errorf("Messages response has no usable content or usage")
	}
	extractToolEvidence(raw, "messages", m)
	for _, b := range resp.Content {
		m.Blocks = append(m.Blocks, b.Type)
		switch b.Type {
		case "thinking":
			m.ThinkingText += b.Thinking
			m.Signature += b.Signature
			m.ThinkLen = utf8.RuneCountInString(m.ThinkingText)
			m.SigLen = len(m.Signature)
		case "text":
			m.Answer += b.Text
		}
	}
	m.StopReason = resp.StopReason
	if resp.StopDetails != nil {
		if resp.StopDetails.Category != "" {
			m.RefusalCategory = resp.StopDetails.Category
		} else if resp.StopDetails.Type == "refusal" {
			m.RefusalCategory = "refusal"
		}
	}
	// A real message_start may carry only its normal message metadata.
	return sampleSeen || string(obj["type"]) == `"message"` || resp.Model != "", nil
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

func trunc(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

func itoa(n int) string {
	return fmt.Sprintf("%d", n)
}
