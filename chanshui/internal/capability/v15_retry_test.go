package capability

import (
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/kiss-kedaya/chanshui/internal/gateway"
)

func TestHubV15SearchAndToolStepBudgets(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for _, kind := range []string{"search", "no tool", "tool reply"} {
			calls, waits := 0, 0
			ctx := gateway.WithHubV15RetryPolicy(t.Context(), 3, func(_ int64, limited bool) {
				waits++
				if limited != (kind == "search" && waits == 2) {
					t.Fatal(kind, waits, limited)
				}
			})
			c := gateway.Client{BaseURL: "https://fixture.invalid", Mode: "anthropic", HTTP: &http.Client{Transport: toolReplyTransport(func(r *http.Request) (*http.Response, error) {
				gateway.RecordLogicalAttempt(r.Context())
				calls++
				input, _ := io.ReadAll(r.Body)
				status, data := 200, `{"content":[{"type":"text","text":"no tool calls"}],"stop_reason":"end_turn"}`
				switch kind {
				case "search":
					switch calls {
					case 1:
						status, data = 404, "not found"
					case 2:
						data = `{"error":{"code":"rate_limit_exceeded","message":"busy"}}`
					case 3:
						status, data = 400, `{"error":"upstream_error"}`
					case 4:
						data = `{"results":[]}`
					}
				case "tool reply":
					if calls == 1 {
						m := regexp.MustCompile(`nonce ([a-f0-9]{16})`).FindStringSubmatch(string(input))
						data = fmt.Sprintf(`{"content":[{"type":"tool_use","id":"fixture-id","name":"audit_echo","input":{"nonce":%q,"sum":42}}],"stop_reason":"tool_use"}`, m[1])
					} else {
						if !strings.Contains(string(input), "fixture-id") || !strings.Contains(string(input), "tool_result") {
							t.Fatal("repeated initial request")
						}
						status, data = 400, `{"error":{"message":"upstream_error"}}`
					}
				}
				return &http.Response{Request: r, StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(data))}, nil
			})}}
			switch kind {
			case "search":
				got, err := DeepSeekSearch(ctx, c, 1)
				if err != nil || got.Attempts != 4 || waits != 3 || got.Pass == nil || *got.Pass || strings.Contains(got.Reason, "upstream_error") {
					t.Fatal(got, err, calls, waits)
				}
			case "no tool":
				got, err := Tools(ctx, c, "claude", 1)
				if err != nil || got.Attempts != 1 || waits != 0 || got.Pass == nil || *got.Pass {
					t.Fatal(got, err, calls, waits)
				}
			case "tool reply":
				got, err := Tools(ctx, c, "claude", 1)
				if err == nil || got.Attempts != 5 || waits != 3 || got.Pass != nil || !strings.Contains(got.Reason, "第4次") {
					t.Fatal(got, err, calls, waits)
				}
			}
		}
	})
}
