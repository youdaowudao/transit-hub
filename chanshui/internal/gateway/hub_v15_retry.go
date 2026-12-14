package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

type hubV15RetryPolicyKey struct{}
type hubV15RetryPolicy struct {
	notify func(int64, bool)
}

// WithHubV15RetryPolicy is installed only by V15 report execution. V14's
// delivery checks still apply, but each step has its own 2–4 admissions.
func WithHubV15RetryPolicy(ctx context.Context, retries int, notify func(untilMs int64, limited bool)) context.Context {
	ctx = WithHubV14RetryPolicy(ctx, retries)
	ctx = context.WithValue(ctx, logicalRetryPolicyKey{}, 1+max(1, min(retries, RetryCount)))
	return context.WithValue(ctx, hubV15RetryPolicyKey{}, hubV15RetryPolicy{notify})
}

func UsesHubV15RetryPolicy(ctx context.Context) bool {
	_, ok := ctx.Value(hubV15RetryPolicyKey{}).(hubV15RetryPolicy)
	return ok
}

// WaitHubV15Retry is also used for validation outside the HTTP client. The
// caller checks that the last call was admitted and the step has budget left.
func WaitHubV15Retry(ctx context.Context, status int) error {
	policy, ok := ctx.Value(hubV15RetryPolicyKey{}).(hubV15RetryPolicy)
	if !ok || ctx.Err() != nil {
		return ctx.Err()
	}
	limited := status == http.StatusTooManyRequests
	if state := requestState(ctx); state != nil {
		limited = limited || state.limited.Load()
	}
	delay := 5 * time.Second
	if limited {
		delay = hubV14RateLimitDelay
	}
	delay += time.Duration(rand.IntN(1001)) * time.Millisecond
	until := time.Now().Add(delay)
	if deadline, ok := ctx.Deadline(); ok && !deadline.After(until) {
		return fmt.Errorf("剩余任务时长不足以等待%.3f秒，未继续发送请求", delay.Seconds())
	}
	if policy.notify != nil {
		policy.notify(until.UnixMilli(), limited)
	}
	timer := time.NewTimer(time.Until(until))
	defer timer.Stop()
	select {
	case <-ctx.Done():
	case <-timer.C:
	}
	return ctx.Err()
}

// Keep legacy final-error semantics for upstream refusals without treating
// them as local execution/safety limits in the V15 report path.
type upstreamRejection struct{ error }

func (e upstreamRejection) Unwrap() error { return e.error }

func rejectUpstream(err error) error {
	return upstreamRejection{NoAutomaticRetry(err)}
}

func isUpstreamRejection(err error) bool {
	var refusal upstreamRejection
	return errors.As(err, &refusal)
}

func hardStop(err error) bool {
	return isFinalRequestError(err) && !isUpstreamRejection(err)
}

// LastFailure returns the final attempt's reason for a probe decision. Err
// contains the full step history for display and may include a prior denial.
func (m Metrics) LastFailure() string {
	if m.lastFailure != "" {
		return m.lastFailure
	}
	return m.Err
}

func failureReason(status int, reason string) string {
	if status == 0 {
		return "未取得状态码：" + reason
	}
	code := fmt.Sprintf("HTTP %d", status)
	if strings.HasPrefix(reason, code) {
		return reason
	}
	if reason == "" {
		return code + "，上游未提供具体原因"
	}
	return code + "：" + reason
}

func shortReason(reason string, limit int) string {
	if utf8.RuneCountInString(reason) > limit {
		return clipText(reason, limit-1) + "…"
	}
	return reason
}

func (s *logicalRequest) v15FailureDetail(ctx context.Context, reason, stop string) string {
	used := min(LogicalRequestAttempts(ctx), len(s.failures))
	if used == 0 {
		return "本次请求未发送：" + shortReason(reason, 620)
	}
	if stop == "" && ctx.Err() != nil {
		stop = logicalStopReason(ctx.Err())
	}
	if stop != "" {
		stop = "；未继续发送：" + shortReason(stop, 160)
	} else if used == s.limit {
		stop = "；已用完本步骤的尝试次数"
	}
	budget := (640-utf8.RuneCountInString(stop))/used - 6
	s.mu.Lock()
	defer s.mu.Unlock()
	var messages []string
	for idx, detail := range s.failures[:used] {
		if detail == "" {
			detail = "未记录本次失败原因"
			if idx == used-1 {
				detail = reason
			}
		}
		messages = append(messages, fmt.Sprintf("第%d次：%s", idx+1, shortReason(detail, budget)))
	}
	return strings.Join(messages, "；") + stop
}

type rejectionRule func(status int, reason string) bool
type expectedRejectionKey struct{}
type compatibilityKey struct{}

// WithExpectedRejection scopes a negative probe to its own send. Only a
// successfully read parameter refusal can be evidence for that probe.
func WithExpectedRejection(ctx context.Context, match func(int, string) bool) context.Context {
	if !UsesHubV15RetryPolicy(ctx) {
		return ctx
	}
	return context.WithValue(ctx, expectedRejectionKey{}, rejectionRule(match))
}

func ParameterRejection(status int, _ string) bool { return status == 400 || status == 422 }

// WithRetryFallback allows a caller to adjust this request before a retry.
// The raw layer retains the same admission budget and handles the wait.
func WithRetryFallback(ctx context.Context, match func(int, string) bool) context.Context {
	if !UsesHubV15RetryPolicy(ctx) {
		return ctx
	}
	outer, _ := ctx.Value(compatibilityKey{}).(rejectionRule)
	return context.WithValue(ctx, compatibilityKey{}, rejectionRule(func(status int, reason string) bool {
		return match(status, reason) || outer != nil && outer(status, reason)
	}))
}

var rateLimitMarker = regexp.MustCompile(`(?i)\b(rate_limit(_error|_exceeded)?|too_many_requests|too many requests)\b`)

func errorCode(kind string, code json.RawMessage) bool {
	if rateLimitMarker.MatchString(kind) || kind == "upstream_error" {
		return true
	}
	var marker string
	return len(code) > 0 && json.Unmarshal(code, &marker) == nil &&
		(rateLimitMarker.MatchString(marker) || marker == "upstream_error")
}

func upstreamFault(reason string) bool {
	lower := strings.ToLower(reason)
	return strings.Contains(lower, "upstream_error") || strings.Contains(lower, "upstream request failed") ||
		rateLimitMarker.MatchString(reason) || RejectsCredentialsOrModel(reason)
}

func (m *Metrics) observeError(detail apiErrorInner) {
	if m.hubV15Retry {
		reason := detail.rejectionText()
		m.rateLimited = m.rateLimited || rateLimitMarker.MatchString(reason)
		m.upstreamFault = m.upstreamFault || upstreamFault(reason)
	}
}

func (m *Metrics) reportError(ctx context.Context) {
	if state := requestState(ctx); state != nil && m.hubV15Retry {
		state.limited.Store(m.rateLimited)
		state.fault.Store(m.upstreamFault)
	}
}

// ObserveResponseError handles endpoints that bypass the usual chat parser.
// Inspect only error fields, never an answer, prompt or concatenated history.
func ObserveResponseError(ctx context.Context, status int, raw []byte, protocol, key string) error {
	if !UsesHubV15RetryPolicy(ctx) {
		return nil
	}
	m := Metrics{Status: status, hubV15Retry: true}
	detail := m.observeResponseError(raw, protocol)
	m.reportError(ctx)
	if status == http.StatusOK && m.upstreamFault {
		return fmt.Errorf("HTTP 200，上游返回错误：%s", detail.logicalDetail(220, key))
	}
	return nil
}

func (m *Metrics) observeResponseError(raw []byte, protocol string) apiErrorInner {
	status := m.Status
	detail, present := projectRawAPIError(raw, protocol)
	if !present && status == http.StatusOK {
		code, _ := detail.Code.(string)
		present = errorCode(detail.Type, nil) || errorCode(code, nil)
	}
	if !present && status == http.StatusOK {
		var envelope struct{ Response json.RawMessage }
		if json.Unmarshal(raw, &envelope) == nil && len(envelope.Response) > 0 {
			detail, present = projectRawAPIError(envelope.Response, "responses")
		}
	}
	if status != http.StatusOK && !present && !json.Valid(raw) {
		detail.Message = string(raw)
	}
	if present || status != http.StatusOK {
		m.observeError(detail)
	}
	return detail
}

func rejectionMatches(ctx context.Context, key any, status int, reason string) bool {
	match, _ := ctx.Value(key).(rejectionRule)
	return match != nil && ParameterRejection(status, reason) && !requestState(ctx).fault.Load() &&
		!upstreamFault(reason) && match(status, reason)
}

func retryRawV15[T any](ctx context.Context, call func(context.Context) (T, int, error), details []func(T) string) (T, error) {
	var result T
	for {
		before := LogicalRequestAttempts(ctx)
		next, status, err := call(ctx)
		reason := ""
		if err != nil {
			reason = err.Error()
		} else if status == http.StatusOK {
			return next, nil
		} else if len(details) != 0 {
			reason = details[0](next)
		}
		if LogicalRequestAttempts(ctx) == before {
			if reason == "" {
				reason = "本次请求未获准发送"
			}
			if before == 0 {
				result = next
			}
			return result, safeRequestError(err, LogicalFailureDetail(ctx, reason, reason))
		}
		result = next
		fallback := err == nil && rejectionMatches(ctx, compatibilityKey{}, status, reason)
		if !fallback && err == nil && rejectionMatches(ctx, expectedRejectionKey{}, status, reason) {
			return result, nil
		}
		message := failureReason(status, reason)
		RecordLogicalFailure(ctx, message)
		stop := ""
		if ShouldRetryLogicalRequest(ctx, status, err) {
			if waitErr := WaitHubV15Retry(ctx, status); waitErr != nil {
				stop = logicalStopReason(waitErr)
			} else if fallback {
				return result, nil
			} else {
				continue
			}
		}
		return result, safeRequestError(err, LogicalFailureDetail(ctx, message, stop))
	}
}
