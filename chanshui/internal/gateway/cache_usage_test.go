package gateway

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestVerifiedCompatibleCacheUsage(t *testing.T) {
	valid := func(n int) CacheCount { return CacheCount{Value: n, State: CacheCountValid} }
	missing, invalid := CacheCount{}, CacheCount{State: CacheCountInvalid}
	for _, tc := range []struct {
		name, usage string
		want        CacheUsage
	}{
		{"nested zero wins", `{"prompt_tokens":200,"input_tokens":400,"input_tokens_details":{"cached_tokens":0,"cache_write_tokens":0},"prompt_tokens_details":{"cached_tokens":80},"cache_write_tokens":30}`, CacheUsage{valid(0), valid(0), valid(200), CacheCount{}, CacheCount{}}},
		{"invalid nested fields block fallbacks", `{"input_tokens":200,"input_tokens_details":{"cached_tokens":null,"cache_write_tokens":"0"},"cached_tokens":80,"cache_write_tokens":30}`, CacheUsage{invalid, invalid, valid(200), CacheCount{}, CacheCount{}}},
		{"nested write alias ordering", `{"input_tokens_details":{"cache_creation_tokens":50},"prompt_tokens_details":{"cache_write_tokens":40},"cache_creation_input_tokens":60}`, CacheUsage{missing, valid(40), missing, CacheCount{}, CacheCount{}}},
		{"first present top-level read wins", `{"cache_read_input_tokens":null,"cache_read_tokens":30,"cached_tokens":60}`, CacheUsage{invalid, missing, missing, CacheCount{}, CacheCount{}}},
		{"first positive aggregate wins", `{"cache_write_tokens":0,"cache_creation_input_tokens":50,"cache_write_input_tokens":80,"cache_creation":{"ephemeral_5m_input_tokens":10}}`, CacheUsage{missing, valid(50), missing, CacheCount{}, CacheCount{}}},
		{"top-level zero is reported", `{"cache_write_tokens":0,"cache_creation_input_tokens":false,"prompt_cache_miss_tokens":30}`, CacheUsage{missing, valid(0), missing, CacheCount{}, CacheCount{}}},
		{"first top-level invalid blocks fallback", `{"cache_write_tokens":null,"cache_creation_input_tokens":0,"prompt_cache_miss_tokens":30}`, CacheUsage{missing, invalid, missing, CacheCount{}, CacheCount{}}},
		{"split sum wins", `{"cache_write_tokens":10,"cache_creation":{"ephemeral_5m_input_tokens":5,"ephemeral_1h_input_tokens":15}}`, CacheUsage{missing, valid(20), missing, CacheCount{}, CacheCount{}}},
		{"malformed split blocks aggregate", `{"cache_write_tokens":10,"cache_creation":{"ephemeral_5m_input_tokens":null,"ephemeral_1h_input_tokens":15}}`, CacheUsage{missing, invalid, missing, CacheCount{}, CacheCount{}}},
		{"null split blocks fallback", `{"cache_creation":null,"prompt_cache_miss_tokens":25}`, CacheUsage{missing, invalid, missing, CacheCount{}, CacheCount{}}},
		{"empty split allows fallback", `{"cache_creation":{},"input_tokens_details":false,"prompt_cache_hit_tokens":20,"prompt_cache_miss_tokens":25}`, CacheUsage{valid(20), valid(25), missing, CacheCount{}, CacheCount{}}},
		{"fractional and negative counts are invalid", `{"prompt_tokens":20,"cache_read_tokens":0.5,"cache_write_tokens":-2}`, CacheUsage{invalid, invalid, valid(20), CacheCount{}, CacheCount{}}},
		{"explicit null total is invalid", `{"prompt_tokens":null,"input_tokens":30}`, CacheUsage{missing, missing, invalid, CacheCount{}, CacheCount{}}},
		{"safe integer ceiling", fmt.Sprintf(`{"cached_tokens":%d,"prompt_tokens":%d}`, CacheCountLimit, CacheCountLimit), CacheUsage{valid(CacheCountLimit), missing, valid(CacheCountLimit), CacheCount{}, CacheCount{}}},
		{"unsafe counts", `{"cached_tokens":9007199254740992,"prompt_tokens":9007199254740993}`, CacheUsage{invalid, missing, invalid, CacheCount{}, CacheCount{}}},
		{"split sum overflow", fmt.Sprintf(`{"cache_creation":{"ephemeral_5m_input_tokens":%d,"ephemeral_1h_input_tokens":1}}`, CacheCountLimit), CacheUsage{missing, invalid, missing, CacheCount{}, CacheCount{}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := Metrics{CacheUsage: &CacheUsage{}}
			raw := []byte(`{"choices":[{"message":{"content":"ok"},"finish_reason":"stop"}],"usage":` + tc.usage + `}`)
			if err := parseCompatibleJSON(raw, "chat", &m); err != nil {
				t.Fatal(err)
			}
			if *m.CacheUsage != tc.want {
				t.Fatalf("cache evidence = %+v, want %+v", *m.CacheUsage, tc.want)
			}
		})
	}
}

func TestVerifiedCompatibleStreamCacheUsage(t *testing.T) {
	chat := `data: {"usage":{"prompt_tokens":400,"cached_tokens":298,"cache_write_tokens":100}}` + "\n\n" +
		`data: {"usage":{"cached_tokens":0,"cache_write_tokens":null}}` + "\n\n" +
		`data: {"usage":{"completion_tokens":5}}` + "\n\n" + "data: [DONE]\n\n"
	responses := `data: {"type":"response.output_text.delta","delta":"ok","usage":{"input_tokens":900,"cached_tokens":800,"cache_write_tokens":99}}` + "\n\n" +
		`data: {"type":"response.completed","response":{"usage":{"input_tokens":450,"cached_tokens":0},"output":[]}}` + "\n\n"
	for _, tc := range []struct {
		protocol, body string
		want           CacheUsage
	}{
		{"chat", chat, CacheUsage{CacheCount{0, CacheCountValid}, CacheCount{State: CacheCountInvalid}, CacheCount{400, CacheCountValid}, CacheCount{5, CacheCountValid}, CacheCount{}}},
		{"responses", responses, CacheUsage{CacheCount{0, CacheCountValid}, CacheCount{}, CacheCount{450, CacheCountValid}, CacheCount{}, CacheCount{}}},
	} {
		t.Run(tc.protocol, func(t *testing.T) {
			m := Metrics{CacheUsage: &CacheUsage{}}
			if err := parseCompatibleStream(strings.NewReader(tc.body), tc.protocol, &m); err != nil {
				t.Fatal(err)
			}
			if *m.CacheUsage != tc.want {
				t.Fatalf("cache evidence = %+v, want %+v", *m.CacheUsage, tc.want)
			}
		})
	}
}

func TestVerifiedMessagesCacheUsageAndPlaceholder(t *testing.T) {
	start := `data: {"type":"message_start","message":{"content":[],"usage":{"input_tokens":37,"cache_read_input_tokens":900,"cache_creation_input_tokens":50,"cache_creation":{"ephemeral_5m_input_tokens":12,"ephemeral_1h_input_tokens":15}}}}` + "\n\n"
	middle := `data: {"type":"message_delta","usage":{"cache_creation_input_tokens":51,"cache_creation":{"ephemeral_5m_input_tokens":32,"ephemeral_1h_input_tokens":44}}}` + "\n\n"
	valid := func(n int) CacheCount { return CacheCount{Value: n, State: CacheCountValid} }
	invalid := CacheCount{State: CacheCountInvalid}
	for _, tc := range []struct {
		name, delta string
		want        CacheUsage
	}{
		{"valid placeholder keeps read and write", `{"cache_read_input_tokens":0,"cache_creation_input_tokens":3,"output_tokens":6}`, CacheUsage{valid(900), valid(76), valid(37), valid(6), CacheCount{}}},
		{"invalid write survives placeholder guard", `{"cache_read_input_tokens":0,"cache_creation":{"ephemeral_1h_input_tokens":null}}`, CacheUsage{valid(900), invalid, valid(37), CacheCount{}, CacheCount{}}},
		{"invalid read replaces previous positive", `{"cache_read_input_tokens":null,"input_tokens":41}`, CacheUsage{invalid, valid(76), valid(41), CacheCount{}, CacheCount{}}},
		{"write merges within the event only", `{"cache_creation_input_tokens":40}`, CacheUsage{valid(900), valid(40), valid(37), CacheCount{}, CacheCount{}}},
		{"aggregate and split from the same event", `{"cache_creation_input_tokens":53,"cache_creation":{"ephemeral_5m_input_tokens":20}}`, CacheUsage{valid(900), valid(53), valid(37), CacheCount{}, CacheCount{}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := start + middle + `data: {"type":"message_delta","usage":` + tc.delta + "}\n\ndata: {\"type\":\"message_stop\"}\n\n"
			m := Metrics{CacheUsage: &CacheUsage{}}
			if err := parseStream(strings.NewReader(body), &m); err != nil {
				t.Fatal(err)
			}
			if *m.CacheUsage != tc.want {
				t.Fatalf("cache evidence = %+v, want %+v", *m.CacheUsage, tc.want)
			}
		})
	}
}

func TestReviewRawMessagesKeepsEvidenceOnlyWithinCompletedStream(t *testing.T) {
	for _, ending := range []string{"data: {\"type\":\"message_stop\"}\n\n", "data: [DONE]\n\n"} {
		start := "data: {\"type\":\"message_start\",\"message\":{\"content\":[{\"type\":\"text\",\"text\":\"OK\"}],\"usage\":{\"input_tokens\":7,\"output_tokens\":1,\"cache_read_input_tokens\":0,\"cache_creation_input_tokens\":0}}}\n\n"
		text := "data: {\"type\":\"content_block_delta\",\"delta\":{\"type\":\"text_delta\",\"text\":\"OK\"}}\n\n"
		tail := "data: {\"type\":\"content_block_start\",\"content_block\":{\"type\":\"compaction\"}}\n\n"
		client := Client{BaseURL: "https://fixture.invalid", Usage: &UsageTracker{}, HTTP: &http.Client{Transport: aliasTransport(func(r *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(start + text + ending + tail)), Request: r}, nil
		})}}
		result, err := client.PostMessagesRaw(t.Context(), map[string]any{"stream": true}, "", 1, true)
		if err != nil || result.Answer != "OK" || result.HasCompaction || !result.CacheUsageValid {
			t.Fatalf("completed stream result=%+v error=%v", result, err)
		}
		if usage := client.Usage.Snapshot(); usage.KnownRequests != 1 || usage.TotalTokens != 8 {
			t.Fatalf("completed usage=%+v", usage)
		}
	}
}

func TestReviewInclusiveUsageValidatesMergedCacheBreakdown(t *testing.T) {
	for _, tt := range []struct {
		name, frames         string
		input, read, write   int
		known, invalid, zero bool
	}{
		{"read and write together exceed input", `{"cached_tokens":8} {"prompt_tokens":10} {"cache_write_tokens":8} {"completion_tokens":7}`, 10, 0, 0, false, true, false},
		{"reported zero cannot contain a cache hit", `{"cached_tokens":8} {"prompt_tokens":0} {"completion_tokens":7}`, 0, 0, 0, false, true, false},
		{"missing input preserves partial usage", `{"cached_tokens":8} {"cache_write_tokens":2} {"completion_tokens":7}`, 0, 8, 2, false, false, false},
		{"later count completes a consistent breakdown", `{"cached_tokens":8} {"prompt_tokens":0} {"cache_write_tokens":2} {"prompt_tokens":12} {"completion_tokens":7}`, 2, 8, 2, true, false, false},
		{"explicit zero across frames", `{"cached_tokens":0} {"prompt_tokens":0} {"cache_write_tokens":0} {"completion_tokens":0}`, 0, 0, 0, true, false, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			stream := ""
			for _, frame := range strings.Fields(tt.frames) {
				stream += "data: {\"usage\":" + frame + "}\n\n"
			}
			m := Metrics{Status: 200, StreamExpected: true}
			if err := parseCompatibleStream(strings.NewReader(stream+"data: [DONE]"), "chat", &m); err != nil {
				t.Fatal(err)
			}
			m = finishUsage(m)
			out := m.OutputTokens
			if m.InputTokens != tt.input || m.CacheRead != tt.read || m.CacheCreation5m+m.CacheCreation1h != tt.write ||
				m.UsageKnown != tt.known || m.UsageInvalid != tt.invalid || ZeroTokenConfirmed(m) != tt.zero ||
				(!tt.zero && out != 7) || tt.invalid && (m.CacheReadReported || m.CacheWriteReported) {
				t.Fatalf("merged usage = %+v / %+v", m, m.CacheUsage)
			}
		})
	}
	m := Metrics{Status: 200}
	if err := parseMessagesBody([]byte(`{"content":[],"usage":{"input_tokens":0,"output_tokens":0,"cache_read_input_tokens":8,"cache_creation_input_tokens":2,"total_tokens":10}}`), &m); err != nil {
		t.Fatal(err)
	}
	m = finishUsage(m)
	if !m.UsageKnown || m.UsageInvalid || ZeroTokenConfirmed(m) || m.CacheRead != 8 || m.CacheCreation5m != 2 {
		t.Fatalf("exclusive Messages input is not an inclusive total: %+v", m)
	}
}

func TestReviewZeroUsageRejectsReportedThinkingAndTotalAcrossFrames(t *testing.T) {
	for _, extra := range []string{
		`{"completion_tokens_details":{"reasoning_tokens":6},"output_tokens_details":{"thinking_tokens":0}}`,
		`{"thinking_tokens":6}`,
		`{"total_tokens":6}`,
	} {
		m := Metrics{Status: 200, StreamExpected: true}
		body := "data: {\"usage\":" + extra + "}\n\ndata: {\"usage\":{\"prompt_tokens\":0,\"completion_tokens\":0}}\n\ndata: [DONE]"
		if err := parseCompatibleStream(strings.NewReader(body), "chat", &m); err != nil {
			t.Fatal(err)
		}
		m = finishUsage(m)
		if m.UsageKnown || !m.UsageInvalid || ZeroTokenConfirmed(m) {
			t.Fatalf("positive auxiliary usage %s was ignored: %+v", extra, m)
		}
	}
}

func TestReviewRawMessagesUsesMultilineDeltaWithoutFinalNewline(t *testing.T) {
	body := "data: {\"type\":\"content_block_delta\",\ndata: \"delta\":{\"type\":\"text_delta\",\"text\":\"part one\"}}\n\n" +
		"data: {\"type\":\"content_block_delta\",\"delta\":{\"type\":\"thinking_delta\",\"thinking\":\" part two\"}}\n\n" +
		"data: {\"type\":\"message_delta\",\ndata: \"delta\":{\"stop_reason\":\"end_turn\"},\"context_management\":{\"applied_edits\":[{\"cleared_input_tokens\":7}]}}\n\n" +
		"data: {\"type\":\"message_stop\"}"
	client := Client{BaseURL: "https://fixture.invalid", HTTP: &http.Client{Transport: aliasTransport(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
	})}}
	result, err := client.PostMessagesRaw(t.Context(), map[string]any{"stream": true}, "", 1)
	if err != nil || result.Answer != "part one part two" || result.StopReason != "end_turn" || result.AppliedEdits != 1 || result.ClearedInputTokens != 7 {
		t.Fatalf("completed multi-line events lost evidence: %+v; err=%v", result, err)
	}
}

func TestReviewContextManagementRequiresAppliedEditEvidence(t *testing.T) {
	for _, edits := range []struct {
		name, records string
		count, tokens int
	}{
		{name: "empty", records: `[{}]`},
		{name: "invalid counts", records: `[{"cleared_tool_uses":-1},{"cleared_input_tokens":"7"}]`},
		{name: "unknown identifier", records: `[{"type":"fixture_placeholder","cleared_input_tokens":7}]`},
		{name: "identifier without counts", records: `[{"type":"clear_tool_uses_20250919"},{"type":"clear_thinking_20251015"}]`},
		{name: "zero counts", records: `[{"type":"clear_tool_uses_20250919","cleared_tool_uses":0,"cleared_input_tokens":0}]`},
		{name: "mismatched counts", records: `[{"type":"clear_tool_uses_20250919","cleared_thinking_turns":3},{"type":"clear_thinking_20251015","cleared_tool_uses":2}]`},
		{name: "actual edit beside placeholder", records: `[{},{"type":"clear_tool_uses_20250919","cleared_tool_uses":1,"cleared_input_tokens":7}]`, count: 1, tokens: 7},
		{name: "recognized identifiers with actual edits", records: `[{"type":"clear_tool_uses_20250919"},{"type":"clear_tool_uses_20250919","cleared_tool_uses":1},{"type":"clear_thinking_20251015","cleared_thinking_turns":2}]`, count: 2},
		{name: "compatible positive count", records: `[{"cleared_input_tokens":7}]`, count: 1, tokens: 7},
		{name: "unrepresentable total", records: fmt.Sprintf(`[{"cleared_input_tokens":%d},{"cleared_input_tokens":1},{"cleared_input_tokens":4}]`, CacheCountLimit), count: 3},
	} {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/stream=%t", edits.name, stream), func(t *testing.T) {
				evidence := `"context_management":{"applied_edits":` + edits.records + `}`
				contentType, body := "application/json", "{"+evidence+"}"
				if stream {
					contentType = "text/event-stream"
					body = `data: {"type":"message_delta",` + evidence + "}\n\ndata: {\"type\":\"message_stop\"}\n\n"
				}
				client := Client{BaseURL: "https://fixture.invalid", HTTP: &http.Client{Transport: aliasTransport(func(req *http.Request) (*http.Response, error) {
					return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {contentType}}, Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
				})}}
				result, err := client.PostMessagesRaw(t.Context(), map[string]any{"stream": stream}, "", 1)
				if result.Status != 200 || (err != nil) != (edits.count == 0) ||
					result.AppliedEdits != edits.count || result.ClearedInputTokens != edits.tokens {
					t.Fatalf("edit evidence = %+v, err = %v", result, err)
				}
			})
		}
	}
}

func TestReviewRawChatRejectsInvalidReplyAndKeepsSupportedResponses(t *testing.T) {
	const key = "round-four-synthetic-key"
	for _, tc := range []struct {
		name, path, contentType, body, reason string
		status, total, known                  int
		failed                                bool
	}{
		{name: "malformed JSON", body: `{"choices":[{"message":{"content":"incomplete"}}`, status: 200, failed: true},
		{name: "missing choices", body: `{"system_fingerprint":"fixture","usage":{"prompt_tokens":7}}`, status: 200, total: 7, failed: true},
		{name: "error envelope", body: `{"usage":{"prompt_tokens":7},"error":{"type":"invalid_request_error","code":"model_rejected","message":"model rejected fixture ` + key + `"}}`, status: 200, total: 7, reason: "model rejected fixture", failed: true},
		{name: "stream error", contentType: "text/event-stream", body: "data: {\"usage\":{\"prompt_tokens\":7}}\n\ndata: {\"type\":\"error\",\"error\":{\"type\":\"server_error\",\"code\":\"overloaded\",\"message\":\"try the fixture again " + key + "\"}}\n\n", status: 200, total: 7, reason: "server_error (overloaded) try the fixture again", failed: true},
		{name: "ordinary completion", body: `{"choices":[{"message":{"content":"OK"}}],"usage":{"prompt_tokens":7,"completion_tokens":2}}`, status: 200, total: 9, known: 1},
		{name: "explicit empty choices probe", body: `{"id":"badreq-fixture","choices":[]}`, status: 200},
		{name: "native search JSON", path: "/tools/search", body: `{"results":[{"title":"fixture"}]}`, status: 200},
		{name: "truncated native search JSON", path: "/tools/search", body: `{"results":[{"title":"fixture"}`, status: 200, failed: true},
		{name: "authentication refusal", body: `{"error":{"code":"invalid_api_key","message":"fixture access denied ` + key + `"},"request_id":"fixture-id"}`, status: 401, reason: "fixture access denied"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			contentType := tc.contentType
			if contentType == "" {
				contentType = "application/json"
			}
			client := Client{BaseURL: "https://fixture.invalid", Key: key, Usage: &UsageTracker{}, HTTP: &http.Client{Transport: aliasTransport(func(req *http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: tc.status, Header: http.Header{"Content-Type": {contentType}}, Body: io.NopCloser(strings.NewReader(tc.body)), Request: req}, nil
			})}}
			result, err := client.PostChatRaw(t.Context(), tc.path, map[string]any{}, 1)
			if result.Status != tc.status || (err != nil) != tc.failed || !strings.Contains(result.Err, tc.reason) || strings.Contains(result.Err+string(result.Body), key) || (err != nil && strings.Contains(err.Error(), key)) {
				t.Fatalf("raw status=%d error=%v reason=%q", result.Status, err, result.Err)
			}
			if tc.failed && (len(result.Body) > 0 || len(result.SSEData) > 0) || !tc.failed && len(result.Body) == 0 {
				t.Fatalf("invalid raw evidence policy: %d bytes, %d frames", len(result.Body), len(result.SSEData))
			}
			if usage := client.Usage.Snapshot(); usage.Requests != 1 || usage.KnownRequests != tc.known || usage.TotalTokens != tc.total {
				t.Fatalf("wrong partial accounting: %+v", usage)
			}
		})
	}
}

func TestReviewRawMessagesRejectsProtocolErrorAtHTTP200(t *testing.T) {
	const key = "round-four-synthetic-key"
	for _, status := range []int{http.StatusOK, http.StatusUnauthorized} {
		body := `{"type":"error","error":{"type":"authentication_error","code":"invalid_api_key","message":"fixture access denied ` + key + `"},"content":[{"type":"compaction"},{"type":"text","text":"do not expose this"}],"usage":{"input_tokens":7}}`
		client := Client{BaseURL: "https://fixture.invalid", Key: key, Usage: &UsageTracker{}, HTTP: &http.Client{Transport: aliasTransport(func(req *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
		})}}
		result, err := client.PostMessagesRaw(t.Context(), map[string]any{}, "", 1)
		if result.Status != status || (err != nil) != (status == http.StatusOK) ||
			!strings.Contains(result.Err, "fixture access denied") || strings.Contains(result.Err, key) || (err != nil && strings.Contains(err.Error(), key)) ||
			result.HasCompaction || result.Answer != "" || len(result.Fields) > 0 {
			t.Fatalf("raw status=%d err=%v result=%+v", status, err, result)
		}
		if usage := client.Usage.Snapshot(); usage.InputTokens != 7 || usage.KnownRequests != 0 || usage.Requests != 1 {
			t.Fatalf("wrong partial accounting: %+v", usage)
		}
	}
}

func TestReviewRawEvidenceNeedsRecognizedEventOrValidUsage(t *testing.T) {
	for _, tc := range []struct {
		name, protocol, path, body string
		stream, usable             bool
	}{
		{name: "Messages stop only", protocol: "messages", stream: true, body: `data: {"type":"message_stop"}`},
		{name: "Messages empty and unknown events", protocol: "messages", stream: true, body: "data: {}\n\ndata: {\"type\":\"unknown\"}\n\ndata: [DONE]"},
		{name: "Messages empty start and stop", protocol: "messages", stream: true, body: "data: {\"type\":\"message_start\",\"message\":{}}\n\ndata: {\"type\":\"message_stop\"}"},
		{name: "Messages empty JSON content", protocol: "messages", body: `{"content":[]}`},
		{name: "Messages invalid usage is not a sample", protocol: "messages", stream: true, body: "data: {\"usage\":{\"input_tokens\":null}}\n\ndata: [DONE]"},
		{name: "Messages legal zero usage only", protocol: "messages", stream: true, usable: true, body: "data: {\"usage\":{\"input_tokens\":0}}\n\ndata: {\"type\":\"message_stop\"}"},
		{name: "Messages JSON usage only", protocol: "messages", usable: true, body: `{"usage":{"input_tokens":0}}`},
		{name: "Messages stop reason evidence", protocol: "messages", stream: true, usable: true, body: "data: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"compaction\"}}\n\ndata: [DONE]"},
		{name: "Messages transformation evidence", protocol: "messages", usable: true, body: `{"content":[],"input_transformations":[]}`},
		{name: "Chat empty and unknown events", protocol: "chat", stream: true, body: "data: {}\n\ndata: {\"type\":\"unknown\"}\n\ndata: [DONE]"},
		{name: "Chat empty choice event", protocol: "chat", stream: true, body: "data: {\"choices\":[{\"delta\":{}}]}\n\ndata: [DONE]"},
		{name: "Chat empty choice JSON", protocol: "chat", body: `{"choices":[]}`},
		{name: "Chat legal zero usage only", protocol: "chat", stream: true, usable: true, body: "data: {\"usage\":{\"prompt_tokens\":0}}\n\ndata: [DONE]"},
		{name: "Chat JSON usage only", protocol: "chat", usable: true, body: `{"usage":{"prompt_tokens":0}}`},
		{name: "Chat stop evidence", protocol: "chat", stream: true, usable: true, body: "data: {\"choices\":[{\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]"},
		{name: "Chat tool evidence", protocol: "chat", stream: true, usable: true, body: "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"test-tool:0\",\"function\":{\"name\":\"weather\"}}]}}]}\n\ndata: [DONE]"},
		{name: "Chat fingerprint evidence", protocol: "chat", stream: true, usable: true, body: "data: {\"system_fingerprint\":\"abcdef0123456789\"}\n\ndata: [DONE]"},
		{name: "Search empty object", protocol: "chat", path: "/tools/search", body: `{}`},
		{name: "Search results evidence", protocol: "chat", path: "/tools/search", usable: true, body: `{"results":[]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			contentType := "application/json"
			if tc.stream {
				contentType = "text/event-stream"
			}
			client := Client{BaseURL: "https://fixture.invalid", Usage: &UsageTracker{}, HTTP: &http.Client{Transport: aliasTransport(func(req *http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {contentType}}, Body: io.NopCloser(strings.NewReader(tc.body)), Request: req}, nil
			})}}
			if tc.protocol == "messages" {
				result, err := client.PostMessagesRaw(t.Context(), map[string]any{"stream": tc.stream}, "", 1)
				if (err == nil) != tc.usable || !tc.usable && (len(result.Fields) != 0 || result.Answer != "") {
					t.Fatalf("Messages result=%+v err=%v", result, err)
				}
			} else {
				result, err := client.PostChatRaw(t.Context(), tc.path, map[string]any{"stream": tc.stream}, 1)
				if (err == nil) != tc.usable || !tc.usable && (len(result.SSEData) != 0 || len(result.Body) != 0) {
					t.Fatalf("Chat result=%+v err=%v", result, err)
				}
				if tc.usable && (string(result.Body) != tc.body || tc.stream && len(result.SSEData) < 2) {
					t.Fatalf("positive Chat protocol evidence was discarded: %+v", result)
				}
			}
			if usage := client.Usage.Snapshot(); usage.Requests != 1 || usage.KnownRequests != 0 {
				t.Fatalf("one request with partial or no usage expected: %+v", usage)
			}
		})
	}
}

func TestReviewResponsesNestedErrorKeepsPartialUsageAndSafeCode(t *testing.T) {
	const key = "round-five-synthetic-only"
	for _, event := range []string{
		`{"type":"response.failed","response":{"usage":{"input_tokens":8},"error":{"code":"model_overloaded","message":"retry fixture ` + key + `"}}}`,
		`{"type":"error","usage":{"input_tokens":8},"code":"model_overloaded","message":"retry fixture ` + key + `"}`,
		`{"type":"error","usage":{"input_tokens":8},"error":{"type":"server_error","code":"model_overloaded","message":"retry fixture ` + key + `"}}`,
	} {
		var m Metrics
		err := parseCompatibleEvents(strings.NewReader("data: "+event+"\n\n"), "responses", &m, false, nil, key)
		if err == nil || !strings.Contains(err.Error(), "model_overloaded") || !strings.Contains(err.Error(), "retry fixture") || strings.Contains(err.Error(), key) || m.InputTokens != 8 || m.StreamComplete {
			t.Fatalf("structured error lost reason or partial use: reason=%v metrics=%+v", err, m)
		}
	}
}

func TestReviewResponsesJSONErrorKeepsReasonAndPartialUsage(t *testing.T) {
	const key = "round-six-synthetic-only"
	body := `{"type":"error","code":"model_overloaded","message":"retry fixture ` + key + `","usage":{"input_tokens":8}}`
	client := Client{BaseURL: "https://fixture.invalid", Key: key, Usage: &UsageTracker{}, HTTP: &http.Client{Transport: aliasTransport(func(req *http.Request) (*http.Response, error) {
		if req.URL.Path != "/v1/responses" {
			t.Errorf("expected Responses request, got %s", req.URL.Path)
		}
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
	})}}
	result, err := client.callCompatibleOnce(t.Context(), CallRequest{Model: "fixture", protocolOverride: "responses"})
	if err != nil || result.Status != 200 || !strings.Contains(result.Err, "model_overloaded") ||
		!strings.Contains(result.Err, "retry fixture") || strings.Contains(result.Err, key) || result.InputTokens != 8 || result.UsageKnown {
		t.Errorf("JSON error lost failure details or partial usage: %+v, err=%v", result, err)
	}
	usage := client.Usage.Snapshot()
	if usage.Requests != 1 || usage.KnownRequests != 0 || usage.InputTokens != 8 {
		t.Errorf("expected one request with partial input usage: %+v", usage)
	}
}
