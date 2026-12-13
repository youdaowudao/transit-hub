package capability

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/kiss-kedaya/chanshui/internal/gateway"
)

func TestV15ToolRoundTripChecksDynamicArgumentsAndConfirmation(t *testing.T) {
	for _, tc := range []struct {
		name, template string
		wrong          bool
	}{
		{"default", "", false},
		{"wrong sum", "", true},
		{"custom", "Call {{tool_name}} exactly once with nonce {{nonce}} and sum equal to {{lhs}}+{{rhs}}.", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			re := regexp.MustCompile(`nonce ([a-f0-9]{16}) and sum equal to ([0-9]+)\+([0-9]+)`)
			c := gateway.Client{BaseURL: "https://fixture.invalid", Mode: "openai", UseV15ProbeRules: true, HTTP: &http.Client{Transport: toolReplyTransport(func(req *http.Request) (*http.Response, error) {
				gateway.RecordLogicalAttempt(req.Context())
				calls++
				var body struct {
					Input []struct {
						Type, Content, Output string
						CallID                string `json:"call_id"`
					}
					Tools []struct{ Name string }
				}
				if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
					return nil, err
				}
				if len(body.Input) == 0 || len(body.Tools) != 1 {
					t.Fatal("missing tool or input")
				}
				name := body.Tools[0].Name
				if name == "" || name == "audit_echo" || !strings.Contains(body.Input[0].Content, name) {
					t.Fatal("tool name not randomized consistently")
				}
				raw := ""
				if calls == 1 {
					m := re.FindStringSubmatch(body.Input[0].Content)
					if len(m) != 4 {
						t.Fatal(body.Input[0].Content)
					}
					a, _ := strconv.Atoi(m[2])
					b, _ := strconv.Atoi(m[3])
					if tc.template == "" && (a < 11 || b < 11 || a > 49 || b > 49) || tc.template != "" && (a != 71 || b != 81) {
						t.Fatal(a, b)
					}
					if tc.wrong {
						a++
					}
					args := fmt.Sprintf(`{"nonce":%q,"sum":%d}`, m[1], a+b)
					raw = fmt.Sprintf(`{"output":[{"type":"function_call","name":%q,"call_id":"call_fixture","arguments":%q}]}`, name, args)
				} else {
					last := body.Input[len(body.Input)-1]
					if last.Type != "function_call_output" || last.CallID != "call_fixture" || last.Output == "" || strings.HasPrefix(last.Output, "tool-confirm-") {
						t.Fatal("incorrect confirmation")
					}
					raw = fmt.Sprintf(`{"output":[{"type":"message","content":[{"type":"output_text","text":%q}]}]}`, last.Output)
				}
				return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(raw)), Request: req}, nil
			})}}
			ctx := gateway.WithHubV14RetryPolicy(t.Context(), 0)
			var got Result
			var err error
			if tc.template == "" {
				got, err = Tools(ctx, c, "gpt-6", 1)
			} else {
				got, err = ToolsWithTemplate(ctx, c, "gpt-6", 1, tc.template, 71, 81)
			}
			if err != nil || got.Pass == nil || *got.Pass == tc.wrong || calls != got.Attempts || (calls == 1) != tc.wrong {
				t.Fatal(got, calls, err)
			}
		})
	}
}
