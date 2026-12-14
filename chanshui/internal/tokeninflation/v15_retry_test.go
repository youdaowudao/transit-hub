package tokeninflation

import (
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/kiss-kedaya/chanshui/internal/gateway"
)

func TestHubV15UsageFollowsFinalFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		calls := 0
		g := gateway.Client{Mode: "openai", BaseURL: "https://fixture.invalid", UseV15ProbeRules: true, HTTP: &http.Client{Transport: conservationTransport(func(r *http.Request) (*http.Response, error) {
			calls++
			status, data := 200, `{"output":[]}`
			switch calls {
			case 1:
				status, data = 403, `{"error":"invalid api key"}`
			case 2:
				status, data = 524, `{"error":"gateway timeout"}`
			}
			return &http.Response{Request: r, StatusCode: status, Body: io.NopCloser(strings.NewReader(data)), Header: make(http.Header)}, nil
		})}}
		got, _ := RunWithRand(gateway.WithHubV15RetryPolicy(t.Context(), 1, nil), g, "gpt-6.3-astra", 1, nil)
		if len(got.Rounds) != 4 || calls != 5 || !strings.Contains(got.Rounds[0].Error, "第2次") {
			t.Fatal(calls, len(got.Rounds))
		}
	})
}
