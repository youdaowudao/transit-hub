package capability

import (
	"encoding/json"
	"io"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/kiss-kedaya/chanshui/internal/gateway"
)

type toolReplyTransport func(*http.Request) (*http.Response, error)

func (f toolReplyTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestV13ToolRoundTripFailureRetainsFirstCallAndLastReason(t *testing.T) {
	for _, tc := range []struct {
		name, response, unknownReason string
		v13                           bool
		retries                       int
	}{
		{"V13 failed return request without retry", "", "没有可用的上游实例", true, 0},
		{"V13 failed return request and exhausts retry", "", "没有可用的上游实例", true, 3},
		{"V13 wrong confirmation", `{"content":[{"type":"text","text":"tool-confirm-wrong"}],"stop_reason":"end_turn"}`, "", true, 3},
		{"V13 empty completion", `{"content":[],"stop_reason":"end_turn"}`, "没有返回确认符正文", true, 3},
		{"V13 refusal with text", `{"content":[{"type":"text","text":"I cannot answer"}],"stop_reason":"refusal"}`, "拒绝", true, 3},
		{"V13 max tokens", `{"content":[{"type":"text","text":"tool-confirm-"}],"stop_reason":"max_tokens"}`, "达到输出上限", true, 3},
		{"V13 length finish", `{"content":[{"type":"text","text":"tool-confirm-"}],"stop_reason":"length"}`, "达到输出上限", true, 3},
		{"old empty completion", `{"content":[],"stop_reason":"end_turn"}`, "", false, 0},
		{"old failed return request", "", "", false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			if tc.v13 {
				ctx = gateway.WithLogicalRetryPolicy(ctx, tc.retries)
			}
			calls := 0
			noncePattern := regexp.MustCompile(`nonce ([a-f0-9]{16})`)
			c := gateway.Client{
				BaseURL: "https://fixture.invalid", Mode: "anthropic", RetryLimit: &tc.retries, RetryDelay: time.Millisecond,
				HTTP: &http.Client{Transport: toolReplyTransport(func(req *http.Request) (*http.Response, error) {
					gateway.RecordLogicalAttempt(req.Context())
					calls++
					status, body := 200, ""
					if calls == 1 {
						payload, err := io.ReadAll(req.Body)
						if err != nil {
							return nil, err
						}
						match := noncePattern.FindStringSubmatch(string(payload))
						if len(match) != 2 {
							t.Fatalf("first request omitted nonce: %s", payload)
						}
						body = `{"content":[{"type":"tool_use","id":"toolu_fixture","name":"audit_echo","input":{"nonce":"` + match[1] + `","sum":42}}],"stop_reason":"tool_use"}`
					} else if tc.response != "" {
						body = tc.response
					} else if tc.retries > 0 && calls == 2 {
						status = 503
						body = `{"error":{"message":"第一次回传正在限流"}}`
					} else {
						status = 503
						body = `{"error":{"message":"本次工具回传没有可用的上游实例"}}`
					}
					return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
				})},
			}
			result, err := Tools(ctx, c, "claude-opus-5-5", 1)
			raw, _ := json.Marshal(result.Evidence)
			wantCalls := 2
			if tc.retries > 0 && tc.response == "" {
				wantCalls++
			}
			if calls != wantCalls || result.Attempts != wantCalls || !strings.Contains(string(raw), "toolu_fixture") {
				t.Fatalf("lost call or attempt evidence: %+v err=%v calls=%d", result, err, calls)
			}
			switch {
			case tc.unknownReason != "":
				if result.Status != "unknown" || result.Pass != nil || err == nil ||
					!strings.Contains(err.Error(), tc.unknownReason) || !strings.Contains(result.Reason, tc.unknownReason) ||
					strings.Contains(result.Reason, "第一次回传正在限流") {
					t.Fatalf("failed tool return must be unknown with actual reason: %+v err=%v", result, err)
				}
			case tc.response != "":
				if err != nil || result.Status != "fail" || result.Pass == nil || *result.Pass {
					t.Fatalf("wrong confirmation must fail: %+v err=%v", result, err)
				}
			default:
				if result.Status != "fail" || result.Pass == nil || !*result.Pass || err == nil {
					t.Fatalf("changed old probe result: %+v err=%v", result, err)
				}
			}
		})
	}
}
