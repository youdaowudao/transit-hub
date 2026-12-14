package gateway

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"
)

type logicalRetryPolicyKey struct{}
type logicalRequestKey struct{}
type hubV14RetryPolicyKey struct{}

type logicalRequest struct {
	limit        int
	used         atomic.Int32
	mu           sync.Mutex
	firstFailure string
	limited      atomic.Bool
	fault        atomic.Bool
	failures     [1 + RetryCount]string
}

var ErrLogicalAttempts = errors.New("本次请求已用完尝试次数，未再次发送")
var ErrPlainAnswerRequired = errors.New("上游返回空正文，需改为纯文本补试")

// WithLogicalRetryPolicy enables the Hub policy without altering other clients.
func WithLogicalRetryPolicy(ctx context.Context, retries int) context.Context {
	return context.WithValue(ctx, logicalRetryPolicyKey{}, 1+max(0, min(retries, 1)))
}

// WithHubV14RetryPolicy reuses the V13 admission budget, with the newer
// response validation and rate-limit wait semantics for V14 and later.
func WithHubV14RetryPolicy(ctx context.Context, retries int) context.Context {
	return context.WithValue(WithLogicalRetryPolicy(ctx, retries), hubV14RetryPolicyKey{}, true)
}

func UsesHubV14RetryPolicy(ctx context.Context) bool {
	enabled, _ := ctx.Value(hubV14RetryPolicyKey{}).(bool)
	return enabled
}

func UsesLogicalRetryPolicy(ctx context.Context) bool {
	_, enabled := ctx.Value(logicalRetryPolicyKey{}).(int)
	return enabled
}

// WithLogicalRequest starts an independent request unless a caller has already
// opened a scope to share between this call and a compatibility fallback.
func WithLogicalRequest(ctx context.Context) context.Context {
	limit, enabled := ctx.Value(logicalRetryPolicyKey{}).(int)
	if !enabled || requestState(ctx) != nil {
		return ctx
	}
	return context.WithValue(ctx, logicalRequestKey{}, &logicalRequest{limit: limit})
}

func requestState(ctx context.Context) *logicalRequest {
	state, _ := ctx.Value(logicalRequestKey{}).(*logicalRequest)
	return state
}

func LogicalRequestAllowed(ctx context.Context) bool {
	state := requestState(ctx)
	return state == nil || (ctx.Err() == nil && int(state.used.Load()) < state.limit)
}

func LogicalRequestAttempts(ctx context.Context) int {
	if state := requestState(ctx); state != nil {
		return int(state.used.Load())
	}
	return 0
}

// RecordLogicalAttempt is called after successful Hub transport admission.
func RecordLogicalAttempt(ctx context.Context) {
	if state := requestState(ctx); state != nil {
		state.limited.Store(false)
		state.fault.Store(false)
		state.used.Add(1)
	}
}

type finalRequestError struct{ error }

func (e finalRequestError) Unwrap() error { return e.error }

// NoAutomaticRetry marks an execution limit, storage or target-safety error.
func NoAutomaticRetry(err error) error {
	return finalRequestError{err}
}

func isFinalRequestError(err error) bool {
	var final finalRequestError
	return errors.Is(err, ErrLogicalAttempts) || errors.As(err, &final)
}

// safeRequestError preserves the retry decision while returning only safe text.
func safeRequestError(err error, message string) error {
	clean := errors.New(message)
	if isUpstreamRejection(err) {
		return rejectUpstream(clean)
	}
	if isFinalRequestError(err) {
		return NoAutomaticRetry(clean)
	}
	return clean
}

// RedactRequestError removes sensitive request details while preserving a
// transport's explicit instruction to stop (e.g. target or admission limits).
func RedactRequestError(err error, key string) error {
	if err == nil {
		return nil
	}
	return safeRequestError(err, UpstreamErrorDetail(err.Error(), key))
}

// ShouldRetryLogicalRequest covers temporary network/protocol delivery failures.
// A bad answer in a valid response must not be passed as a transport error.
func ShouldRetryLogicalRequest(ctx context.Context, status int, err error) bool {
	if UsesHubV15RetryPolicy(ctx) {
		return LogicalRequestAttempts(ctx) > 0 && LogicalRequestAllowed(ctx) && !hardStop(err) &&
			(err != nil || status != 0 && status != http.StatusOK)
	}
	if LogicalRequestAttempts(ctx) != 1 || !LogicalRequestAllowed(ctx) || isFinalRequestError(err) {
		return false
	}
	if err != nil && ConfirmedUpstreamRejection(status, err.Error()) {
		return false
	}
	if status == http.StatusOK {
		return err != nil && !RejectsCredentialsOrModel(err.Error())
	}
	if status == 0 {
		return err != nil
	}
	return retryableHTTPStatus(status)
}

func retryableHTTPStatus(status int) bool {
	return status == 408 || status == 409 || status == 425 || status == 429 || status >= 500
}

// RecordLogicalFailure retains bounded diagnostics for admitted attempts only.
func RecordLogicalFailure(ctx context.Context, reason string) {
	if UsesHubV15RetryPolicy(ctx) {
		state := requestState(ctx)
		if n := LogicalRequestAttempts(ctx); n > 0 && n <= len(state.failures) {
			state.mu.Lock()
			defer state.mu.Unlock()
			if state.failures[n-1] == "" {
				state.failures[n-1] = shortReason(Redact(reason), 630)
			}
		}
		return
	}
	if !UsesHubV14RetryPolicy(ctx) || LogicalRequestAttempts(ctx) != 1 {
		return
	}
	if state := requestState(ctx); state != nil {
		state.mu.Lock()
		defer state.mu.Unlock()
		if state.firstFailure == "" {
			state.firstFailure = reason
		}
	}
}

// LogicalFailureDetail formats only actually admitted attempts. Stop describes
// why a subsequent request could not be sent.
func LogicalFailureDetail(ctx context.Context, reason, stop string) string {
	if !UsesHubV14RetryPolicy(ctx) {
		return reason
	}
	state := requestState(ctx)
	if state == nil {
		return reason
	}
	if UsesHubV15RetryPolicy(ctx) {
		return state.v15FailureDetail(ctx, reason, stop)
	}
	state.mu.Lock()
	first := state.firstFailure
	state.mu.Unlock()
	switch LogicalRequestAttempts(ctx) {
	case 0:
		return "本次请求未发送：" + reason
	case 1:
		if first == "" {
			first = reason
		}
		if stop == "" {
			switch {
			case ctx.Err() != nil:
				stop = logicalStopReason(ctx.Err())
			case state.limit == 1:
				stop = "未开启自动补试"
			default:
				stop = "本次失败不符合自动补试条件"
			}
		}
		return "第1次：" + first + "；第2次未执行：" + stop
	default:
		if first == "" {
			first = "上次失败原因未记录"
		}
		return "第1次：" + first + "；第2次：" + reason
	}
}

func logicalStopReason(err error) string {
	switch {
	case errors.Is(err, context.Canceled):
		return "检测已取消"
	case errors.Is(err, context.DeadlineExceeded):
		return "检测已达到时限"
	default:
		return err.Error()
	}
}

const hubV14RateLimitDelay = 30 * time.Second

func waitLogicalRetry(ctx context.Context, status int, delay time.Duration) error {
	if UsesHubV15RetryPolicy(ctx) {
		return WaitHubV15Retry(ctx, status)
	}
	if UsesHubV14RetryPolicy(ctx) && status == http.StatusTooManyRequests {
		delay = hubV14RateLimitDelay
		if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) <= delay {
			return fmt.Errorf("剩余任务时长不足30秒，未继续发送请求")
		}
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if delay <= 0 {
		return nil
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		if UsesHubV14RetryPolicy(ctx) && status == http.StatusTooManyRequests && ctx.Err() == nil {
			if state := requestState(ctx); state != nil {
				state.mu.Lock()
				state.firstFailure += "；已等待30秒"
				state.mu.Unlock()
			}
		}
		return ctx.Err()
	}
}

// RetryRawRequest runs an existing single-send function within the current
// admission budget. Optional details come from the caller’s safe response text.
func RetryRawRequest[T any](ctx context.Context, retryMissing bool, call func(context.Context) (T, int, error), details ...func(T) string) (T, error) {
	ctx = WithLogicalRequest(ctx)
	if !LogicalRequestAllowed(ctx) {
		var zero T
		if UsesHubV14RetryPolicy(ctx) {
			stop := "本次请求已用完尝试次数，未再次发送"
			if ctx.Err() != nil {
				stop = logicalStopReason(ctx.Err())
			}
			return zero, fmt.Errorf("%s: %w", LogicalFailureDetail(ctx, stop, stop), ErrLogicalAttempts)
		}
		return zero, ErrLogicalAttempts
	}
	if UsesHubV15RetryPolicy(ctx) {
		return retryRawV15(ctx, call, details)
	}
	admittedBefore := LogicalRequestAttempts(ctx)
	result, status, err := call(ctx)
	retry := ShouldRetryLogicalRequest(ctx, status, err)
	if retryMissing && status == http.StatusNotFound && !isFinalRequestError(err) && LogicalRequestAttempts(ctx) == 1 && LogicalRequestAllowed(ctx) {
		retry = !UsesHubV14RetryPolicy(ctx) || err == nil || !ConfirmedUpstreamRejection(status, err.Error())
	}
	reason := func(v T, code int, err error) string {
		if err != nil {
			return logicalErrorDetail(err.Error(), "", 650)
		}
		if len(details) > 0 {
			if detail := details[0](v); detail != "" {
				return fmt.Sprintf("HTTP %d：%s", code, logicalErrorDetail(detail, "", 650))
			}
		}
		return fmt.Sprintf("HTTP %d", code)
	}
	failed := func(v T, code int, err error, stop string) (T, error) {
		// Auth/permission refusal is already V14 failed execution, never
		// a valid capability rejection. Preserve both reasons at the shared
		// boundary without modifying other HTTP response classifiers.
		if UsesHubV14RetryPolicy(ctx) && err == nil && (code == http.StatusUnauthorized || code == http.StatusForbidden) {
			err = NoAutomaticRetry(errors.New(reason(v, code, nil)))
		}
		if !UsesHubV14RetryPolicy(ctx) || (err == nil && !retryableHTTPStatus(code) && !(retryMissing && code == http.StatusNotFound)) {
			return v, err
		}
		message := reason(v, code, err)
		RecordLogicalFailure(ctx, message)
		return v, safeRequestError(err, LogicalFailureDetail(ctx, message, stop))
	}
	// A separately invoked compatibility fallback can be refused at admission
	// before a second actual request. Preserve that concrete reason.
	if UsesHubV14RetryPolicy(ctx) && admittedBefore > 0 && LogicalRequestAttempts(ctx) == admittedBefore && err != nil {
		return failed(result, status, err, logicalStopReason(err))
	}
	if !retry {
		if UsesHubV14RetryPolicy(ctx) && (err != nil || status >= 400) {
			RecordLogicalFailure(ctx, reason(result, status, err))
		}
		return failed(result, status, err, "")
	}
	if UsesHubV14RetryPolicy(ctx) {
		RecordLogicalFailure(ctx, reason(result, status, err))
		if waitErr := waitLogicalRetry(ctx, status, 0); waitErr != nil {
			return failed(result, status, err, logicalStopReason(waitErr))
		}
	}
	again, code, second := call(ctx)
	if code == 0 && LogicalRequestAttempts(ctx) == 1 {
		stop := ""
		if second != nil {
			stop = logicalErrorDetail(second.Error(), "", 650)
		}
		return failed(result, status, err, stop)
	}
	return failed(again, code, second, "")
}

// UpstreamResponseDetail returns only bounded, redacted response detail.
func UpstreamResponseDetail(body []byte, key string) string {
	return (strictProbe{body: string(body), logicalErrors: true}).errorDetail(key, 220)
}

// UpstreamResponseError returns a safe failure for HTTP 200 error envelopes and explicit request rejections.
func UpstreamResponseError(status int, body []byte, key, protocol string) error {
	return (strictProbe{status: status, body: string(body), logicalErrors: true}).responseError(key, 220, protocol)
}

func UpstreamErrorDetail(reason, key string) string {
	return logicalErrorDetail(reason, key, 220)
}

// Preserve the specific refusal even when it occurs after a long diagnostic.
// Match on redacted text and keep the displayed excerpt within the same limit.
func logicalErrorDetail(reason, key string, limit int) string {
	safe := strings.TrimSpace(Redact(RedactSecret(reason, key)))
	short := clipText(safe, limit)
	if len(short) == len(safe) {
		return short
	}
	marker := requestDenialMarker(safe)
	if marker != "" && marker != requestDenialMarker(short) {
		prefix := marker + "；"
		budget := limit - utf8.RuneCountInString(prefix)
		if budget >= 0 {
			return prefix + clipText(safe, budget)
		}
	}
	return short
}
