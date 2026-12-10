package inject

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/kiss-kedaya/chanshui/internal/gateway"
)

type thresholdTransport func(*http.Request) (*http.Response, error)

func (f thresholdTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestV12ClaudeInjectionThresholdSearchRetainsLimits(t *testing.T) {
	for _, tc := range []struct {
		model                            string
		v12                              bool
		start, cap, nominal, maxAttempts int
	}{
		{"claude-opus-4-6", false, 200, 3200, 1024, 16},
		{"anthropic/claude-opus-4.6", true, 1500, 4800, 4096, 15},
		{"claude-opus-4-7", true, 600, 2400, 2048, 15},
		{"claude-haiku-5-5", true, 200, 2400, 512, 15},
	} {
		t.Run(fmt.Sprintf("%s/v12=%t", tc.model, tc.v12), func(t *testing.T) {
			var attempts []int
			client := gateway.Client{BaseURL: "https://fixture.invalid", Mode: "anthropic", NoRetry: true, UseV12ProbeRules: tc.v12,
				HTTP: &http.Client{Transport: thresholdTransport(func(req *http.Request) (*http.Response, error) {
					var body struct {
						System    []struct{ Text string }
						MaxTokens int `json:"max_tokens"`
					}
					if err := json.NewDecoder(req.Body).Decode(&body); err != nil || len(body.System) != 1 || body.MaxTokens != 4 {
						t.Fatalf("invalid threshold request: %+v error %v", body, err)
					}
					reps := strings.Count(body.System[0].Text, "cache threshold probe") - 1
					attempts = append(attempts, reps)
					write := 0
					if reps >= tc.cap {
						write = tc.nominal
					}
					payload := fmt.Sprintf(`{"content":[{"type":"text","text":"OK"}],"stop_reason":"end_turn","usage":{"input_tokens":2,"output_tokens":1,"cache_creation_input_tokens":%d,"cache_read_input_tokens":0}}`, write)
					return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(payload))}, nil
				})}}
			got, err := MeasureWithTemplate(t.Context(), client, tc.model, "{{sample}}", 1)
			if err != nil || !got.Reliable || got.Nominal != tc.nominal || len(attempts) == 0 || attempts[0] != tc.start || len(attempts) > tc.maxAttempts {
				t.Fatalf("injection got %+v, attempts=%v, error=%v", got, attempts, err)
			}
			maxProbe := 0
			for _, reps := range attempts {
				maxProbe = max(maxProbe, reps)
			}
			if maxProbe != tc.cap {
				t.Errorf("largest prefix used %d repetitions, want %d", maxProbe, tc.cap)
			}
		})
	}
}
