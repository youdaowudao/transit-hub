package gateway

import (
	"context"
	"errors"
	"fmt"
	"math/rand"
	"net/http"
	"regexp"
	"strings"
	"time"
)

const RetryCount = 3

// IsClaude gates Anthropic-only configuration and visible reasoning evidence.
func modelWithoutProvider(model string) string {
	m := strings.ToLower(strings.TrimSpace(model))
	// 供应商前缀（deepseek-ai/、openai/、anthropic/）不参与协议判断。
	if i := strings.IndexByte(m, '/'); i > 0 {
		m = m[i+1:]
	}
	return m
}

func IsClaude(model string) bool {
	return strings.HasPrefix(modelWithoutProvider(model), "claude-")
}

// ClaudeMinCacheTokens returns the official Anthropic minimum prompt-caching
// token threshold for a Claude model:
//   - 4096: Opus 4.6, Opus 4.5, Haiku 4.5
//   - 2048: Opus 4.7, Mythos Preview, legacy 3.5/3 Haiku
//   - 1024: Opus 4.8, Sonnet 5 (exact, not 5.5), Sonnet 4.6/4.5/4, Opus 4.1/4, legacy 3.*
//   - 512:  Fable 5*, Mythos 5*, Opus 5/5.5, Sonnet 5.5, Haiku 5.5 (default for 5+)
func ClaudeMinCacheTokens(model string) int {
	m := strings.ToLower(strings.TrimSpace(model))
	if i := strings.LastIndexByte(m, '/'); i >= 0 {
		m = m[i+1:]
	}
	m = strings.ReplaceAll(m, ".", "-")
	switch {
	case strings.Contains(m, "opus-4-6"), strings.Contains(m, "4-6-opus"),
		strings.Contains(m, "opus-4-5"), strings.Contains(m, "4-5-opus"),
		strings.Contains(m, "haiku-4-5"), strings.Contains(m, "4-5-haiku"):
		return 4096
	case strings.Contains(m, "opus-4-7"), strings.Contains(m, "4-7-opus"),
		strings.Contains(m, "mythos-preview"),
		strings.Contains(m, "3-5-haiku"), strings.Contains(m, "3-haiku"),
		strings.Contains(m, "haiku-3-5"), strings.Contains(m, "haiku-3"):
		return 2048
	case strings.Contains(m, "opus-4-8"), strings.Contains(m, "4-8-opus"),
		isExactSonnet5(m),
		strings.Contains(m, "sonnet-4"), strings.Contains(m, "4-6-sonnet"), strings.Contains(m, "4-5-sonnet"),
		strings.Contains(m, "opus-4"),
		strings.Contains(m, "claude-3-"), strings.HasPrefix(m, "3-"):
		return 1024
	default:
		return 512
	}
}

func isExactSonnet5(m string) bool {
	idx := strings.Index(m, "sonnet-5")
	if idx < 0 {
		return false
	}
	rest := m[idx+len("sonnet-5"):]
	if rest == "" || rest[0] == '@' || rest[0] == ':' {
		return true
	}
	if rest[0] != '-' {
		return false
	}
	tail := rest[1:]
	if tail == "" {
		return true
	}
	// Minor version suffix such as "-5" ("sonnet-5-5") or "-1" ("sonnet-5-1")
	// is a 5.x model (512 threshold), whereas a date/variant suffix such as
	// "-20260701" or "-thinking" is still exact sonnet-5 (1024 threshold).
	if tail[0] >= '0' && tail[0] <= '9' && (len(tail) == 1 || tail[1] == '-' || tail[1] == '@' || tail[1] == ':') {
		return false
	}
	return true
}

// IsDeepSeek gates DeepSeek's default-on thinking. reasoning_effort=none is
// the one value that produced an answer without burning max_tokens.
func IsDeepSeek(model string) bool {
	return strings.HasPrefix(modelWithoutProvider(model), "deepseek")
}

// IsKimi matches Kimi / Moonshot model names (including multi-segment provider
// prefixes such as Pro/moonshotai/Kimi-K2.5 or accounts/fireworks/models/kimi-k3).
func IsKimi(model string) bool {
	m := strings.ToLower(strings.TrimSpace(model))
	if i := strings.LastIndexByte(m, '/'); i >= 0 {
		m = m[i+1:]
	}
	return strings.HasPrefix(m, "kimi") || strings.HasPrefix(m, "moonshot-") || strings.HasPrefix(m, "moonshot.")
}

// IsGPTCacheModel reports whether model belongs to the OpenAI/Codex families
// that support the 1,024-token prompt-caching threshold.
func IsGPTCacheModel(model string) bool {
	m := strings.ToLower(strings.TrimSpace(model))
	m = m[strings.LastIndexByte(m, '/')+1:]
	if m == "codex" {
		return true
	}
	for _, prefix := range []string{"gpt-4o", "gpt-4.1", "gpt-4.5", "gpt-5", "gpt-6", "o1", "o3", "o4", "codex-"} {
		if strings.HasPrefix(m, prefix) {
			return true
		}
	}
	return false
}

func Protocol(model string) string {
	m := modelWithoutProvider(model)
	if IsClaude(m) {
		return "messages"
	}
	if strings.HasPrefix(m, "gpt-") || strings.HasPrefix(m, "o1") || strings.HasPrefix(m, "o3") || strings.HasPrefix(m, "o4") {
		return "responses"
	}
	if strings.HasPrefix(m, "gemini-") || strings.HasPrefix(m, "deepseek-") || strings.HasPrefix(m, "grok-") || strings.HasPrefix(m, "glm-") || IsKimi(model) {
		return "chat"
	}
	return "messages"
}
func (c *Client) CallMessages(ctx context.Context, q CallRequest) (Metrics, error) {
	ctx = WithLogicalRequest(ctx)
	if !LogicalRequestAllowed(ctx) {
		if UsesHubV14RetryPolicy(ctx) {
			stop := "本次请求已用完尝试次数，未再次发送"
			if ctx.Err() != nil {
				stop = logicalStopReason(ctx.Err())
			}
			detail := LogicalFailureDetail(ctx, stop, stop)
			return Metrics{Attempts: LogicalRequestAttempts(ctx), Err: detail}, fmt.Errorf("%s: %w", detail, ErrLogicalAttempts)
		}
		return Metrics{}, ErrLogicalAttempts
	}
	if c.BeforeCall != nil {
		var err error
		ctx, err = c.BeforeCall(ctx, q)
		if err != nil {
			return Metrics{}, err
		}
	}
	m, err := c.callMessages(ctx, q)
	if c.AfterCall != nil {
		if observed := c.AfterCall(ctx, q, m, err); observed != nil {
			return m, observed
		}
	}
	return m, err
}
func (c *Client) callMessages(ctx context.Context, q CallRequest) (Metrics, error) {
	start := time.Now()
	var m Metrics
	var err error
	// 检测默认用 high 思考程度；上游不认这个参数时，下一次请求退回到
	// 不指定，而不是把整条探针判成失败。
	effortUsed := ""
	effortFallback := false
	autoEffort := q.Effort == "" && !q.SuppressDefaultEffort && c.DefaultEffort != ""
	if autoEffort {
		q.Effort = c.DefaultEffort
	}
	done := func(v Metrics) Metrics {
		v.Effort = effortUsed
		v.EffortFallback = effortFallback
		return v
	}
	limited := UsesLogicalRetryPolicy(ctx)
	v14 := UsesHubV14RetryPolicy(ctx)
	v15 := UsesHubV15RetryPolicy(ctx)
	retries := c.retries()
	if v15 {
		retries = requestState(ctx).limit - 1
	}
	stop := ""
	for attempt := 0; attempt <= retries; attempt++ {
		if !LogicalRequestAllowed(ctx) {
			break
		}
		if ctx.Err() != nil {
			if v14 {
				stop = logicalStopReason(ctx.Err())
				break
			}
			return done(m), ctx.Err()
		}
		protocol := c.ProtocolFor(q.Model)
		if q.protocolOverride != "" {
			protocol = q.protocolOverride
		}
		previous, previousErr := m, err
		admittedBefore := LogicalRequestAttempts(ctx)
		if protocol == "messages" {
			m, err = c.callMessagesOnce(ctx, q)
		} else {
			q.Thinking = nil
			m, err = c.callCompatibleOnce(ctx, q)
		}
		m.Attempts = attempt + 1
		if limited {
			m.Attempts = LogicalRequestAttempts(ctx)
			if v14 && attempt == 0 && (admittedBefore > 0 || v15) && m.Attempts == admittedBefore {
				stop = m.Err
				if err != nil {
					stop = err.Error()
				}
				break
			}
			if attempt > 0 && m.Attempts == admittedBefore {
				if v14 {
					stop = m.Err
					if err != nil {
						stop = err.Error()
					}
				}
				m, err = previous, previousErr
				break
			}
		}
		effortUsed = q.Effort
		if c.UseV15ProbeRules {
			if gate := c.clientGateError(m.Status, m.Answer, m.Err); gate != nil {
				m.Err, err = gate.Error(), gate
				m.Answer = Redact(redactKey(m.Answer, c.Key))
				if v15 {
					RecordLogicalFailure(ctx, failureReason(m.Status, m.Err))
				} else {
					RecordLogicalFailure(ctx, m.Err)
				}
				break
			}
		}
		if err == nil && m.Err == "" && q.Validate != nil {
			if validationErr := q.Validate(m); validationErr != nil {
				m.Err = validationErr.Error()
				if v14 {
					err = validationErr
				}
				if limited && errors.Is(validationErr, ErrPlainAnswerRequired) {
					if v14 {
						emptyErr := answerDeliveryDetail(m, q.MaxTokens, "上游返回空正文")
						detail := logicalErrorDetail(emptyErr.Error(), c.Key, 650)
						if v15 {
							detail = failureReason(m.Status, detail)
						}
						RecordLogicalFailure(ctx, detail)
						if !LogicalRequestAllowed(ctx) {
							err = emptyErr
							m.Err = err.Error()
							break
						}
					}
					if v15 {
						if waitErr := WaitHubV15Retry(ctx, m.Status); waitErr != nil {
							stop = logicalStopReason(waitErr)
							break
						}
					}
					m.Ms = time.Since(start).Milliseconds()
					return done(m), validationErr
				}
			}
		}
		if err == nil && m.Err == "" {
			m.Ms = time.Since(start).Milliseconds()
			return done(m), nil
		}
		if v14 {
			message := m.Err
			if err != nil {
				message = err.Error()
			}
			if v15 {
				if err == nil && rejectionMatches(ctx, expectedRejectionKey{}, m.Status, message) {
					m.Ms = time.Since(start).Milliseconds()
					return done(m), nil
				}
				message = failureReason(m.Status, message)
			}
			RecordLogicalFailure(ctx, logicalErrorDetail(message, c.Key, 650))
		}
		if ctx.Err() != nil {
			if v14 {
				stop = logicalStopReason(ctx.Err())
				break
			}
			return done(m), ctx.Err()
		}
		if v15 {
			if hardStop(err) || !LogicalRequestAllowed(ctx) {
				break
			}
			if !requestState(ctx).fault.Load() && !upstreamFault(m.Err) {
				_, effortFallback = c.adaptLogicalRequest(protocol, &q, m, autoEffort, effortFallback)
			}
			if waitErr := waitLogicalRetry(ctx, m.Status, 0); waitErr != nil {
				stop = logicalStopReason(waitErr)
				break
			}
			continue
		}
		if limited && (isFinalRequestError(err) || !LogicalRequestAllowed(ctx)) {
			break
		}
		if q.StopOnInvalidSignature && m.Status == 400 && strings.Contains(strings.ToLower(m.Err), "signature") {
			break
		}
		adapted := false
		if limited || c.UseV15ProbeRules {
			adapted, effortFallback = c.adaptLogicalRequest(protocol, &q, m, autoEffort, effortFallback)
		} else if (m.Status == 400 || m.Status == 422) && !q.Stream && requiresStream(m.Err) {
			q.Stream = true
			adapted = true
		} else if (c.Mode == "" || c.Mode == "auto") && q.protocolOverride == "" {
			baseProtocol := c.ProtocolFor(q.Model)
			unsupportedPath := m.Status == 404 || m.Status == 405
			toolCompatibility := m.Status == 400 && (len(q.Tools) > 0 || q.WebSearch)
			if (baseProtocol == "responses" && unsupportedPath) || ((baseProtocol == "responses" || baseProtocol == "messages") && toolCompatibility) {
				q.protocolOverride = "chat"
				adapted = true
			}
		}
		// 上游不认识 effort 字段时会回 400/422。丢掉本站默认值再试一次，
		// 只回退一次，后续仍按普通参数错误处理。
		// "none" is only sent to switch thinking off; an upstream that does not
		// know it should get the same no-effort retry as the host default.
		if !limited && !c.UseV15ProbeRules && !adapted && (autoEffort || q.Effort == "none" || q.Effort == "high") && q.Effort != "" && (m.Status == 400 || m.Status == 422) {
			q.Effort = ""
			effortFallback = true
			adapted = true
		}
		// 老 Claude（如 opus-4-5）不接受 adaptive thinking；丢掉该字段再试一次。
		if !limited && !c.UseV15ProbeRules && !adapted && q.Thinking != nil && (m.Status == 400 || m.Status == 422) && strings.Contains(strings.ToLower(m.Err), "thinking") {
			q.Thinking = nil
			adapted = true
		}
		// Some gateways reject forced tool selection even though they accept the
		// declared tool. One retry may proceed without the selector; this avoids
		// spending all four attempts on identical deterministic parameter errors.
		forceWasSet := q.ForceTool != ""
		if !limited && !c.UseV15ProbeRules && (m.Status == 400 || m.Status == 422) && forceWasSet && !adapted {
			q.ForceTool = ""
			adapted = true
		}
		// Retrying authentication, billing or unchanged parameter/path errors
		// only adds latency. Transient statuses retain their independent budget.
		if !adapted && PermanentRequestError(m.Status) {
			break
		}
		if limited && !adapted {
			cause := err
			if cause == nil && m.Err != "" && m.RefusalCategory == "" && (m.StopReason != "refusal" && m.StopReason != "max_tokens" && m.StopReason != "length") {
				cause = errors.New(m.Err)
			}
			if !ShouldRetryLogicalRequest(ctx, m.Status, cause) {
				break
			}
		}
		if !adapted && attempt < c.retries() {
			if waitErr := waitLogicalRetry(ctx, m.Status, c.backoff(attempt, m.Status)); waitErr != nil {
				if v14 {
					stop = logicalStopReason(waitErr)
					break
				}
				return m, waitErr
			}
		}
	}
	m.Ms = time.Since(start).Milliseconds()
	m.Effort = effortUsed
	m.EffortFallback = effortFallback
	message := m.Err
	if err != nil {
		message = err.Error()
	}
	if v14 {
		m.Attempts = LogicalRequestAttempts(ctx)
		if message == "" {
			message = stop
			if ctx.Err() != nil {
				message = logicalStopReason(ctx.Err())
			}
			if message == "" {
				message = "本次未获准继续发送请求"
			}
		}
		message = logicalErrorDetail(message, c.Key, 650)
		if v15 {
			m.lastFailure = message
		}
		message = LogicalFailureDetail(ctx, message, logicalErrorDetail(stop, c.Key, 650))
		if v15 {
			m.Err = fmt.Sprintf("上游请求未完成（已尝试%d次）：%s；可查看响应记录后选择补测", m.Attempts, message)
			if ctx.Value(expectedRejectionKey{}) != nil {
				return m, safeRequestError(err, m.Err)
			}
		} else {
			m.Err = fmt.Sprintf("上游请求未完成（HTTP %d，已尝试%d次）：%s；可查看响应记录后选择补测", m.Status, m.Attempts, message)
		}
	} else if c.PreserveErrorReason {
		m.Err = fmt.Sprintf("上游请求未完成（HTTP %d，已尝试%d次）：%s；请核对上游具体提示，未自动新建检测", m.Status, m.Attempts, message)
	} else {
		m.Err = FriendlyError(m.Status, message, m.Attempts)
	}
	return m, nil
}

func (c *Client) adaptLogicalRequest(protocol string, q *CallRequest, m Metrics, autoEffort, effortFallback bool) (bool, bool) {
	reason := strings.ToLower(m.Err)
	if RejectsCredentialsOrModel(reason) {
		return false, effortFallback
	}
	autoChat := (c.Mode == "" || c.Mode == "auto") && q.protocolOverride == "" && (protocol == "responses" || protocol == "messages")
	if autoChat && protocol == "responses" && (m.Status == 404 || m.Status == 405) {
		if RejectsRequestOption(reason, "endpoint", "route", "path", "/v1/responses") ||
			strings.Contains(reason, "missing endpoint") || strings.Contains(reason, "404 page not found") ||
			strings.Contains(reason, "method not allowed") {
			q.protocolOverride = "chat"
			return true, effortFallback
		}
	}
	if m.Status != 400 && m.Status != 422 {
		return false, effortFallback
	}
	if !q.Stream && requiresStream(reason) {
		q.Stream = true
		return true, effortFallback
	}
	// Only change a specifically rejected option. Keep the selected protocol
	// and forced tool intact when the rejection concerns another parameter.
	if c.UseV15ProbeRules {
		switch {
		case q.Thinking != nil && q.Thinking.Type == "adaptive" && RejectsAdaptiveThinking(m.Status, reason):
			q.Thinking = &ThinkingConfig{Type: "enabled", BudgetTokens: 1024}
			q.MaxTokens = max(q.MaxTokens, 2048)
			return true, effortFallback
		case q.Thinking != nil && !strings.Contains(reason, "signature") && !strings.Contains(reason, "签名") && RejectsRequestOption(reason, "thinking"):
			q.Thinking = nil
			return true, effortFallback
		case protocol == "responses" && q.PromptCacheKey != "" && RejectsRequestOption(reason, "prompt_cache_key"):
			q.PromptCacheKey = ""
			return true, effortFallback
		case q.Effort != "" && RejectsRequestOption(reason, "effort", "reasoning", "output_config"):
			q.Effort = ""
			return true, true
		}
	}
	switch {
	case q.ForceTool != "" && RejectsRequestOption(reason, "tool_choice", "tool choice", "forced tool"):
		q.ForceTool = ""
		if q.Thinking != nil && q.Thinking.Type == "adaptive" {
			q.Thinking = nil
		}
	case q.Thinking != nil && (RejectsAdaptiveThinking(m.Status, reason) ||
		!strings.Contains(reason, "signature") && !strings.Contains(reason, "签名") && RejectsRequestOption(reason, "thinking")):
		q.Thinking = nil
	case q.Effort != "" && RejectsRequestOption(reason, "effort"):
		q.Effort = ""
		return true, true
	case autoChat && (len(q.Tools) > 0 || q.WebSearch) &&
		RejectsRequestOption(reason, "tools", "web_search", "web search"):
		q.protocolOverride = "chat"
		return true, effortFallback
	default:
		return false, effortFallback
	}
	if autoEffort {
		q.Effort = ""
		effortFallback = true
	}
	return true, effortFallback
}

// RejectsCredentialsOrModel checks the explicit reason supplied by an upstream response.
func RejectsCredentialsOrModel(reason string) bool {
	return requestDenialMarker(reason) != ""
}

func requestDenialMarker(reason string) string {
	if marker := confirmedDenialMarker(reason); marker != "" {
		return marker
	}
	lower := strings.ToLower(reason)
	for _, marker := range []string{"unauthorized", "permission_denied", "permission denied"} {
		if strings.Contains(lower, marker) {
			return marker
		}
	}
	return ""
}

func confirmedDenialMarker(reason string) string {
	lower := strings.ToLower(reason)
	words := strings.ReplaceAll(lower, "_", " ")
	for _, marker := range credentialFailureMarkers {
		if strings.Contains(lower, marker) || strings.Contains(words, marker) {
			return marker
		}
	}
	for _, denial := range []string{"model not found", "model access denied", "authentication failed"} {
		if strings.Contains(words, denial) {
			return denial
		}
	}
	return ""
}

// ConfirmedUpstreamRejection recognizes a specific credential or model refusal
// even when the gateway reports a normally temporary HTTP status.
func ConfirmedUpstreamRejection(status int, reason string) bool {
	if status != http.StatusOK && status < 400 {
		return false
	}
	return confirmedDenialMarker(reason) != ""
}

// RejectsRequestOption requires both an option and its rejection in the same clause.
func RejectsRequestOption(reason string, options ...string) bool {
	return MatchesRejectedRequestOption(reason, func(clause string) bool {
		for _, option := range options {
			if strings.Contains(clause, option) {
				return true
			}
		}
		return false
	})
}

var requestErrorClauseBoundary = regexp.MustCompile(`[;,；，。\r\n]|[.!?](?:\s+|$)|\s+(?:but|however|whereas)\s+|\b(?:supported|valid|available|allowed) (?:fields|parameters|options)\s*:`)

// MatchesRejectedRequestOption lets callers require a precise field path in the rejected clause.
func MatchesRejectedRequestOption(reason string, matches func(string) bool) bool {
	reason = strings.ToLower(reason)
	if RejectsCredentialsOrModel(reason) {
		return false
	}
	for _, clause := range requestErrorClauseBoundary.Split(reason, -1) {
		if !matches(clause) {
			continue
		}
		for _, rejection := range []string{"unsupported", "not supported", "does not support", "doesn't support", "unknown", "unrecognized", "not allowed", "not permitted", "not found", "not available", "extra fields", "extra inputs", "was rejected", "不支持"} {
			if strings.Contains(clause, rejection) {
				return true
			}
		}
	}
	return false
}

// RejectsAdaptiveThinking identifies a request that can be retried with enabled thinking.
func RejectsAdaptiveThinking(status int, reason string) bool {
	lower := strings.ToLower(reason)
	if (status != 400 && status != 422) || RejectsCredentialsOrModel(lower) ||
		strings.Contains(lower, "signature") || strings.Contains(lower, "签名") {
		return false
	}
	if RejectsRequestOption(lower, "adaptive") {
		return true
	}
	for _, clause := range requestErrorClauseBoundary.Split(lower, -1) {
		if strings.Contains(clause, "thinking.type") && strings.Contains(clause, "enabled") &&
			(strings.Contains(clause, "only") || strings.Contains(clause, "must be") ||
				strings.Contains(clause, "should be") || strings.Contains(clause, "expected")) {
			return true
		}
	}
	return false
}

// PermanentRequestError identifies HTTP errors that need a changed request
// or credentials. Callers must apply supported compatibility changes first.
func PermanentRequestError(status int) bool {
	return status >= 400 && status < 500 && status != 408 && status != 409 && status != 425 && status != 429
}

func requiresStream(reason string) bool {
	lower := strings.ToLower(reason)
	return strings.Contains(lower, "stream") && (strings.Contains(lower, "streaming is required") ||
		strings.Contains(lower, "stream must be true") || strings.Contains(lower, "stream=true") ||
		strings.Contains(lower, `only accepts "stream": true`) || strings.Contains(lower, "only supports streaming"))
}

// Upstream5xxBackoff is the first wait after a 5xx or a 429. Some gateways
// answer an over-concurrency burst with 500 new_api_error, and rate limits need
// room to reset; retrying 250ms later lands in the same burst, so both wait
// longer: 2s, 4s, 8s.
var Upstream5xxBackoff = 2 * time.Second

// backoff returns the wait before the next attempt. RetryDelay, when set,
// replaces both bases (tests use it to stay fast).
func (c *Client) backoff(attempt, status int) time.Duration {
	base := 250 * time.Millisecond
	if status >= 500 || status == 429 {
		base = Upstream5xxBackoff
	}
	if c.RetryDelay > 0 {
		base = c.RetryDelay
	}
	d := base * time.Duration(1<<attempt)
	// Up to 25% jitter so parallel probes that failed together do not retry
	// in lockstep and re-create the same burst.
	if j := int64(d / 4); j > 0 {
		d += time.Duration(rand.Int63n(j))
	}
	return d
}

func (c *Client) retries() int {
	if c.RetryLimit != nil {
		if *c.RetryLimit < 0 {
			return 0
		}
		if *c.RetryLimit > RetryCount {
			return RetryCount
		}
		return *c.RetryLimit
	}
	if c.NoRetry {
		return 0
	}
	return RetryCount
}

var credentialFailureMarkers = [...]string{"authentication_error", "invalid_api_key", "invalid_api_token", "invalid api key", "incorrect api key", "invalid bearer token", "invalid access token", "missing api key", "api key is invalid", "密钥无效", "密钥错误"}

// A forbidden status alone cannot distinguish authentication from rejection
// of the request shape or an upstream policy.
func ConfirmedAuthenticationFailure(status int, reason string) bool {
	if status == 401 {
		return true
	}
	if status != 403 {
		return false
	}
	lower := strings.ToLower(reason)
	for _, marker := range credentialFailureMarkers {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

// FriendlyError never includes upstream raw payloads, addresses or credentials.
func FriendlyError(status int, reason string, attempts int) string {
	message := "上游请求未完成，请稍后重试"
	lower := strings.ToLower(reason)
	switch {
	case strings.Contains(lower, "context canceled"):
		message = "检测已取消"
	case strings.Contains(lower, "cloudflare") || strings.Contains(lower, "waf"):
		message = "上游安全策略拦截了当前出口地址（Cloudflare/WAF），不是 API Key 鉴权失败"
	case strings.Contains(lower, "sse stream ended") || strings.Contains(lower, "without message_stop"):
		// 上游把 HTTP 头先回了 200，随后把流掐断。这不是上游 5xx 故障，
		// 而是响应体没读完，重试通常能拿到完整结果，所以单独分类。
		message = "上游响应流被提前中断（连接在传输中途结束），可重试"
	case strings.Contains(lower, "不允许访问"):
		message = "目标地址不可用于公网检测"
	case ConfirmedAuthenticationFailure(status, reason):
		message = "上游拒绝鉴权，请检查密钥与模型权限"
	case status == 403:
		message = "上游拒绝此请求，具体原因以返回内容为准；请核对接口参数和上游请求日志后重试"
	case status == 429:
		message = "上游请求频率或额度受限"
	case status == 402:
		message = "上游余额不足或账户计费不可用"
	case status == 404 || status == 405:
		message = "上游不支持此模型的 API 路径"
	case status == 400 || status == 422:
		switch {
		case strings.Contains(lower, "tool_choice"), strings.Contains(lower, "tool choice"), strings.Contains(lower, "tools"):
			message = "上游不接受当前工具调用参数，已停止重复发送相同参数"
		case strings.Contains(lower, "model"), strings.Contains(lower, "not found"):
			message = "上游不接受当前模型或接口路径"
		default:
			message = "上游拒绝请求参数，请核对模型及接口兼容性"
		}
	case status >= 500:
		// 5xx 是上游自己的故障，不是本站或请求参数的问题。明确写出来，
		// 免得用户把它当成检测站坏了。重试次数由下面的统一后缀补充。
		message = "上游服务异常，属上游侧故障，非本站问题"
	case strings.Contains(lower, "deadline") || strings.Contains(lower, "timeout"):
		message = "上游响应超时"
	case strings.Contains(lower, "empty response"):
		message = "上游返回空响应"
	case strings.Contains(lower, "max_tokens"):
		message = "上游输出被长度限制截断"
	case strings.Contains(lower, "json") || strings.Contains(lower, "stream"):
		message = "上游响应格式异常或流式响应中断"
	}
	suffix := ""
	if status > 0 {
		suffix = fmt.Sprintf("（HTTP %d）", status)
	}
	summary := message + suffix
	if status != 400 && status != 422 {
		summary = fmt.Sprintf("%s%s；已尝试 %d 次", message, suffix, attempts)
	}
	detail := safeDetail(reason)
	if detail == "" || detail == summary {
		return summary
	}
	return summary + "\n" + detail
}

var secretDetail = regexp.MustCompile(`(?i)sk-[A-Za-z0-9_-]{8,}|bearer\s+\S+|api[_-]?key["'\s:=]+\S+`)

func safeDetail(reason string) string {
	text := strings.Join(strings.Fields(strings.TrimSpace(reason)), " ")
	if text == "" {
		return ""
	}
	text = Redact(secretDetail.ReplaceAllString(text, "[已隐藏]"))
	runes := []rune(text)
	if len(runes) > 280 {
		text = string(runes[:280]) + "…"
	}
	return text
}
