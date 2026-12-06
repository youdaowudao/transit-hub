package gateway

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestPostMessagesRawStreamUsage(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("content-type", "text/event-stream")
		fmt.Fprint(w, "event: message_start\n")
		fmt.Fprint(w, "data: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":2,\"cache_creation\":{\"ephemeral_5m_input_tokens\":5900},\"cache_read_input_tokens\":0}}}\n\n")
		fmt.Fprint(w, "data: {\"type\":\"content_block_delta\",\"delta\":{\"type\":\"text_delta\",\"text\":\"OK\"}}\n\n")
		fmt.Fprint(w, "data: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":3}}\n\n")
		fmt.Fprint(w, "data: {\"type\":\"message_stop\"}\n\n")
	}))
	defer up.Close()
	client := Client{BaseURL: up.URL, Key: "k"}
	res, err := client.PostMessagesRaw(context.Background(), map[string]any{
		"model": "claude-opus-5", "stream": true, "max_tokens": 16,
		"messages": []any{map[string]any{"role": "user", "content": "hi"}},
	}, "", 10)
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != 200 || res.InputTokens != 2 || res.CacheCreation5m != 5900 || res.StopReason != "end_turn" || res.Answer != "OK" {
		t.Fatalf("stream result = %+v", res)
	}
}

func TestReviewRawChatDetectsIncompleteStreamAndKeepsPartialUsage(t *testing.T) {
	input := "data: {\"usage\":{\"prompt_tokens\":7}}\n\n"
	output := "data: {\"usage\":{\"completion_tokens\":3}}\n\n"
	complete := input + output + "data: [DONE]\n\n"
	for _, tc := range []struct {
		name, body, contentType string
		interrupted             bool
		known, total            int
	}{
		{"separate complete events", complete, "text/event-stream", false, 1, 10},
		{"normal EOF without sentinel", input + output, "text/event-stream", true, 0, 10},
		{"partial final frame", input + "data: {\"usage\":{", "text/event-stream", true, 0, 7},
		{"stream body with JSON header", input, "application/json", true, 0, 7},
		{"stream ends inside first event prefix without a content type", "dat", "", true, 0, 0},
		{"complete JSON for streaming request", `{"choices":[{"message":{"content":"OK"}}],"usage":{"prompt_tokens":7,"completion_tokens":3}}`, "application/json", false, 1, 10},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := Client{BaseURL: "https://fixture.invalid", Usage: &UsageTracker{}, HTTP: &http.Client{Transport: aliasTransport(func(r *http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {tc.contentType}}, Body: io.NopCloser(strings.NewReader(tc.body)), Request: r}, nil
			})}}
			result, err := c.PostChatRaw(t.Context(), "", map[string]any{"stream": true}, 1)
			if (err != nil) != tc.interrupted || result.Status != 200 {
				t.Fatalf("status=%d error=%v", result.Status, err)
			}
			if tc.interrupted && (len(result.SSEData) != 0 || len(result.Body) != 0) {
				t.Fatalf("interrupted response exposed evidence: frames=%d, body=%d", len(result.SSEData), len(result.Body))
			}
			usage := c.Usage.Snapshot()
			if usage.Requests != 1 || usage.KnownRequests != tc.known || usage.TotalTokens != tc.total {
				t.Fatalf("raw usage = %+v", usage)
			}
			if !tc.interrupted && tc.contentType == "application/json" && (len(result.SSEData) != 0 || string(result.Body) != tc.body) {
				t.Fatalf("complete JSON changed: %+v", result)
			}
		})
	}
}

func TestReviewRawMessagesDoesNotPublishIncompleteCompaction(t *testing.T) {
	body := "data: {\"type\":\"message_start\",\"message\":{\"content\":[],\"usage\":{\"input_tokens\":7}}}\n\n" +
		"data: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"compaction\",\"content\":\"proof\"}}\n\n"
	client := Client{BaseURL: "https://fixture.invalid", Usage: &UsageTracker{}, HTTP: &http.Client{Transport: aliasTransport(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
	})}}
	result, err := client.PostMessagesRaw(t.Context(), map[string]any{"stream": true}, "", 1)
	if err == nil || result.HasCompaction || result.CacheUsageValid {
		t.Fatalf("incomplete stream exposed compaction or completed usage: result=%+v err=%v", result, err)
	}
	if usage := client.Usage.Snapshot(); usage.InputTokens != 7 || usage.KnownRequests != 0 || usage.Requests != 1 {
		t.Fatalf("incomplete stream lost observed usage: %+v", usage)
	}
}

func TestReviewRawMessagesPreservesCompleteMultilineCompaction(t *testing.T) {
	body := "data: {\"type\":\"message_start\",\"message\":{\"content\":[],\"usage\":{\"input_tokens\":7}}}\n\n" +
		"event: content_block_start\ndata: {\"type\":\"content_block_start\",\ndata: \"index\":0,\"content_block\":{\"type\":\"compaction\",\"content\":\"proof\"}}\n\n" +
		"data: {\"type\":\"message_stop\"}\n\n"
	client := Client{BaseURL: "https://fixture.invalid", HTTP: &http.Client{Transport: aliasTransport(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
	})}}
	result, err := client.PostMessagesRaw(t.Context(), map[string]any{"stream": true}, "", 1)
	if err != nil || !result.HasCompaction {
		t.Fatalf("complete multiline event lost its compaction evidence: result=%+v err=%v", result, err)
	}
}

func TestReviewRawMessagesRejectsMalformedSuccessAndKeepsStreamError(t *testing.T) {
	const key = "synthetic-private-fixture-value"
	for _, tc := range []struct {
		name, body, contentType, reason string
		input                           int
	}{
		{"malformed JSON", `{"content":[{"type":"compaction","content":"incomplete"}`, "application/json", "", 0},
		{"stream error", "data: {\"type\":\"message_start\",\"message\":{\"content\":[],\"usage\":{\"input_tokens\":7}}}\n\n" +
			"data: {\"type\":\"error\",\"error\":{\"type\":\"overloaded_error\",\"message\":\"temporary model overload, fixture " + key + "\"}}\n\n", "text/event-stream", "temporary model overload", 7},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := Client{BaseURL: "https://fixture.invalid", Key: key, Usage: &UsageTracker{}, HTTP: &http.Client{Transport: aliasTransport(func(r *http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {tc.contentType}}, Body: io.NopCloser(strings.NewReader(tc.body)), Request: r}, nil
			})}}
			result, err := client.PostMessagesRaw(t.Context(), map[string]any{}, "", 1)
			if err == nil || result.HasCompaction || result.Answer != "" || result.CacheUsageValid || !strings.Contains(err.Error(), tc.reason) || strings.Contains(err.Error(), key) || strings.Contains(result.Err, key) {
				t.Fatalf("invalid response still usable or safe upstream reason lost: result=%+v err=%v", result, err)
			}
			usage := client.Usage.Snapshot()
			if usage.Requests != 1 || usage.KnownRequests != 0 || usage.InputTokens != tc.input {
				t.Fatalf("invalid response usage = %+v", usage)
			}
		})
	}
}

func TestReviewRawStreamsRequireAProtocolSampleBeforeDone(t *testing.T) {
	client := Client{BaseURL: "https://fixture.invalid", HTTP: &http.Client{Transport: aliasTransport(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader("data: [DONE]\n\n")), Request: r}, nil
	})}}
	if res, err := client.PostMessagesRaw(t.Context(), map[string]any{"stream": true}, "", 1); err == nil || res.Answer != "" {
		t.Errorf("Messages treated a terminal marker as an upstream sample: %+v %v", res, err)
	}
	if res, err := client.PostChatRaw(t.Context(), "/chat/completions", map[string]any{"stream": true}, 1); err == nil || len(res.SSEData) != 0 || len(res.Body) != 0 {
		t.Errorf("Chat published a terminal marker as an upstream sample: %+v %v", res, err)
	}
}

func TestReviewResponsesStreamRetainsSafeFailureDetails(t *testing.T) {
	const key = "synthetic-private-fixture-value"
	for _, event := range []string{
		`{"type":"response.failed","response":{"error":{"code":"server_error","message":"model temporarily unavailable ` + key + `"}}}`,
		`{"type":"error","code":"server_error","message":"model temporarily unavailable ` + key + `"}`,
	} {
		var metrics Metrics
		err := parseCompatibleEvents(strings.NewReader("data: "+event+"\n\n"), "responses", &metrics, false, nil, key)
		if err == nil || !strings.Contains(err.Error(), "model temporarily unavailable") || strings.Contains(err.Error(), key) {
			t.Errorf("structured failure lost safe details: %v", err)
		}
	}
}

func TestReviewForcedRawMessagesRequiresBothCacheFields(t *testing.T) {
	for _, tc := range []struct {
		name, body                            string
		known                                 int
		input, output, read, write5m, write1h int
	}{
		{"omitted write", "data: {\"type\":\"message_start\",\"message\":{\"content\":[],\"usage\":{\"input_tokens\":7,\"cache_read_input_tokens\":0}}}\n\ndata: {\"type\":\"message_delta\",\"usage\":{\"output_tokens\":3}}\n\n", 0, 7, 3, 0, 0, 0},
		{"explicit all zero", "data: {\"type\":\"message_start\",\"message\":{\"content\":[],\"usage\":{\"input_tokens\":0,\"cache_read_input_tokens\":0,\"cache_creation_input_tokens\":0}}}\n\ndata: {\"type\":\"message_delta\",\"usage\":{\"output_tokens\":0}}\n\n", 1, 0, 0, 0, 0, 0},
		{"split cache tiers and I/O", "data: {\"type\":\"message_start\",\"message\":{\"content\":[],\"usage\":{\"input_tokens\":7,\"cache_read_input_tokens\":2,\"cache_creation\":{\"ephemeral_5m_input_tokens\":11}}}}\n\ndata: {\"type\":\"message_delta\",\"usage\":{\"cache_creation\":{\"ephemeral_1h_input_tokens\":5},\"output_tokens\":3}}\n\n", 1, 7, 3, 2, 11, 5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := Client{BaseURL: "https://fixture.invalid", Usage: &UsageTracker{}, HTTP: &http.Client{Transport: aliasTransport(func(r *http.Request) (*http.Response, error) {
				body := tc.body + "data: {\"type\":\"message_stop\"}\n\n"
				return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
			})}}
			raw, err := c.PostMessagesRaw(t.Context(), map[string]any{"stream": true}, "", 1, true)
			if err != nil || raw.CacheUsageValid != (tc.known == 1) ||
				raw.InputTokens != tc.input || raw.OutputTokens != tc.output || raw.CacheRead != tc.read ||
				raw.CacheCreation5m != tc.write5m || raw.CacheCreation1h != tc.write1h {
				t.Fatalf("raw=%+v, err=%v", raw, err)
			}
			usage := c.Usage.Snapshot()
			if usage.KnownRequests != tc.known || usage.InputTokens != tc.input || usage.OutputTokens != tc.output ||
				usage.CacheReadTokens != tc.read || usage.CacheWriteTokens != tc.write5m+tc.write1h {
				t.Fatalf("accounting and evidence disagree: %+v", usage)
			}
		})
	}
}
