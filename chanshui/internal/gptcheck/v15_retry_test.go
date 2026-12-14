package gptcheck

import (
	"strings"
	"testing"
	"testing/synctest"

	"github.com/kiss-kedaya/chanshui/internal/gateway"
)

func TestHubV15GPTParameterEvidence(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for _, name := range []string{"reasoning_effort", "param_strictness", "encrypted_reasoning"} {
			for _, fault := range []bool{false, true} {
				calls := 0
				c := fixtureClient(t, func(_ map[string]any) (int, string) {
					calls++
					if fault {
						return 400, `{"error":{"type":"upstream_error","message":"invalid temperature"}}`
					}
					return 422, `{"error":{"message":"invalid parameter"}}`
				})
				check := Check{Name: name}
				check.probe(gateway.WithHubV15RetryPolicy(t.Context(), 2, nil), c, "gpt-6", 1)
				if fault || name == "encrypted_reasoning" {
					if calls != 3 || check.Pass || !check.Skipped || !strings.Contains(check.Detail, "第3次") {
						t.Fatal(calls, check)
					}
				} else if calls != 1 || !check.Pass || check.Skipped {
					t.Fatal(calls, check)
				}
			}
		}
	})
}
