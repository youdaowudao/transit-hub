package gateway

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"unicode/utf8"
)

type logicalRetryPolicyKey struct{}
type logicalRequestKey struct{}

type logicalRequest struct {
	limit int
	used  atomic.Int32
}

var ErrLogicalAttempts = errors.New("本次请求已用完尝试次数，未再次发送")
var ErrPlainAnswerRequired = errors.New("上游返回空正文，需改为纯文本补试")

// WithLogicalRetryPolicy enables the Hub policy without altering other clients.
func WithLogicalRetryPolicy(ctx context.Context, retries int) context.Context {
	return context.WithValue(ctx, logicalRetryPolicyKey{}, 1+max(0, min(retries, 1)))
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
	if isFinalRequestError(err) {
		return NoAutomaticRetry(clean)
	}
	return clean
}

// ShouldRetryLogicalRequest covers temporary network/protocol delivery failures.
// A bad answer in a valid response must not be passed as a transport error.
func ShouldRetryLogicalRequest(ctx context.Context, status int, err error) bool {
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

// RetryRawRequest runs an existing single-send function and, when allowed, one retry.
func RetryRawRequest[T any](ctx context.Context, retryMissing bool, call func(context.Context) (T, int, error)) (T, error) {
	ctx = WithLogicalRequest(ctx)
	if !LogicalRequestAllowed(ctx) {
		var zero T
		return zero, ErrLogicalAttempts
	}
	result, status, err := call(ctx)
	retry := ShouldRetryLogicalRequest(ctx, status, err)
	if retryMissing && status == http.StatusNotFound && !isFinalRequestError(err) && LogicalRequestAttempts(ctx) == 1 && LogicalRequestAllowed(ctx) {
		retry = true
	}
	if !retry {
		return result, err
	}
	again, code, second := call(ctx)
	if code == 0 && LogicalRequestAttempts(ctx) == 1 {
		return result, err
	}
	return again, second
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
