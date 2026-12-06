package gateway

import (
	"strings"
	"testing"
)

func TestHubUsageRequiresBothValidCountsAndCompletedResponse(t *testing.T) {
	for _, tc := range []struct {
		name, raw   string
		known, zero bool
	}{
		{"true zero", `{"usage":{"prompt_tokens":0,"completion_tokens":0}}`, true, true},
		{"only input", `{"usage":{"prompt_tokens":0}}`, false, false},
		{"only output", `{"usage":{"completion_tokens":0}}`, false, false},
		{"negative", `{"usage":{"prompt_tokens":-1,"completion_tokens":0}}`, false, false},
		{"string", `{"usage":{"prompt_tokens":"0","completion_tokens":0}}`, false, false},
		{"cache consumed", `{"usage":{"prompt_tokens":100,"completion_tokens":0,"prompt_tokens_details":{"cached_tokens":100}}}`, true, false},
		{"nonzero thinking", `{"usage":{"prompt_tokens":0,"completion_tokens":0,"thinking_tokens":8}}`, false, false},
		{"nonzero total", `{"usage":{"prompt_tokens":0,"completion_tokens":0,"total_tokens":8}}`, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := Metrics{Status: 200, CacheUsage: &CacheUsage{}}
			_ = parseCompatibleJSON([]byte(tc.raw), "chat", &m)
			m = finishUsage(m)
			if m.UsageKnown != tc.known || ZeroTokenConfirmed(m) != tc.zero {
				t.Fatalf("known=%v zero=%v metrics=%+v", m.UsageKnown, ZeroTokenConfirmed(m), m)
			}
		})
	}
	m := Metrics{Status: 200, CacheUsage: &CacheUsage{}, StreamExpected: true}
	_ = parseCompatibleStream(strings.NewReader("data: {\"usage\":{\"prompt_tokens\":0,\"completion_tokens\":0}}\n\n"), "chat", &m)
	m = finishUsage(m)
	if m.UsageKnown || ZeroTokenConfirmed(m) {
		t.Fatal("unfinished SSE was treated as complete zero usage")
	}
}
func TestHubRawUsageUsesValidatedSharedParser(t *testing.T) {
	g := Client{Usage: &UsageTracker{}}
	g.recordRawUsage([]byte(`{"content":[],"usage":{"input_tokens":0,"output_tokens":0}}`), "messages", false, 200)
	g.recordRawUsage([]byte(`{"content":[],"usage":{"input_tokens":0}}`), "messages", false, 200)
	u := g.Usage.Snapshot()
	if u.Requests != 2 || u.KnownRequests != 1 || u.TotalTokens != 0 {
		t.Fatalf("%+v", u)
	}
}

func TestHubReviewSplitUsageFramesKeepBothReportedCounts(t *testing.T) {
	stream := "data: {\"usage\":{\"prompt_tokens\":7}}\n\n" +
		"data: {\"usage\":{\"completion_tokens\":3}}\n\n" +
		"data: [DONE]\n\n"
	metrics := Metrics{Status: 200, CacheUsage: &CacheUsage{}, StreamExpected: true}
	if err := parseCompatibleStream(strings.NewReader(stream), "chat", &metrics); err != nil {
		t.Fatal(err)
	}
	client := Client{Usage: &UsageTracker{}}
	client.recordMetrics(finishUsage(metrics))
	usage := client.Usage.Snapshot()
	if usage.Requests != 1 || usage.KnownRequests != 1 || usage.InputTokens != 7 || usage.OutputTokens != 3 || usage.TotalTokens != 10 {
		t.Fatalf("complete stream lost a reported count: %+v", usage)
	}
}

func TestHubReviewRejectsInconsistentInclusiveCacheUse(t *testing.T) {
	for _, raw := range []string{
		`{"choices":[{"message":{"content":"OK"}}],"usage":{"prompt_tokens":10,"cached_tokens":100,"cache_write_tokens":0,"completion_tokens":7}}`,
		`{"choices":[{"message":{"content":"OK"}}],"usage":{"prompt_tokens":10,"cached_tokens":8,"cache_write_tokens":8,"completion_tokens":7}}`,
	} {
		m := Metrics{Status: 200, CacheUsage: &CacheUsage{}}
		if err := parseCompatibleJSON([]byte(raw), "chat", &m); err != nil {
			t.Fatal(err)
		}
		client := Client{Usage: &UsageTracker{}}
		client.recordMetrics(finishUsage(m))
		u := client.Usage.Snapshot()
		if u.KnownRequests != 0 || u.Requests != 1 || u.InputTokens != 10 || u.OutputTokens != 7 || u.TotalTokens != 17 || u.CacheReadTokens != 0 || u.CacheWriteTokens != 0 {
			t.Fatalf("contradictory cache breakdown replaced or inflated actual usage: %+v", u)
		}
	}
}
