package api

import (
	"context"
	"encoding/json"
	"io"
	"math/rand"
	"net/http"
	"strings"
	"testing"

	"github.com/kiss-kedaya/chanshui/internal/gateway"
	"github.com/kiss-kedaya/chanshui/internal/iq"
)

type hubGradeTransport func(*http.Request) (*http.Response, error)

func (f hubGradeTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// A wrong answer must be graded locally, even when a follow-up could earn points.
func TestHubOriginalLowScoreNeverCallsSelfGrade(t *testing.T) {
	calls, leaked := 0, false
	g := gateway.Client{Mode: "anthropic", BaseURL: "https://fixture.invalid", NoRetry: true,
		HTTP: &http.Client{Transport: hubGradeTransport(func(r *http.Request) (*http.Response, error) {
			calls++
			body, err := io.ReadAll(r.Body)
			if err != nil {
				return nil, err
			}
			answer := "最终答案: 走路去"
			if strings.Contains(string(body), "标准答案") || strings.Contains(string(body), "给自己的上一轮回答打分") {
				leaked = true
				answer = "5"
			}
			start, _ := json.Marshal(map[string]any{"type": "message_start", "message": map[string]any{
				"content": []any{map[string]any{"type": "text", "text": answer}},
				"usage":   map[string]int{"input_tokens": 10, "output_tokens": 10}, "stop_reason": "end_turn",
			}})
			sse := "data: " + string(start) + "\n\ndata: {\"type\":\"message_stop\"}\n\n"
			return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(sse)), Request: r}, nil
		})}}
	result, err := (&Server{}).askQuestion(context.Background(), g, Request{Model: "fixture", Timeout: 10}, iq.GenSchedule(rand.New(rand.NewSource(1))))
	if err != nil {
		t.Fatal(err)
	}
	if calls != 1 || leaked || result.Earned != 0 || strings.Contains(strings.Join(result.Tags, ","), "自评") {
		t.Fatalf("low-score answer disclosed or upgraded: calls=%d leaked=%v earned=%d", calls, leaked, result.Earned)
	}
}

func TestReviewPreflightRecognizesErrorCodeWithoutGuessingForbiddenCause(t *testing.T) {
	for _, protocol := range []string{"chat", "anthropic"} {
		t.Run(protocol, func(t *testing.T) {
			for _, test := range []struct {
				name, body, reason string
				confirmed          bool
			}{
				{"OpenAI error code", `{"error":{"type":"upstream_error","code":"invalid_api_key","message":"Account key could not be validated; synthetic-exact-key"}}`, "Account key could not be validated", true},
				{"documented type only", `{"error":{"type":"authentication_error","message":"Credential was rejected; synthetic-exact-key"}}`, "Credential was rejected", true},
				{"ordinary forbidden", `{"error":{"type":"gateway_rule","code":"request_shape","message":"R-17 refused the low-token preflight shape; synthetic-exact-key"}}`, "R-17 refused the low-token preflight shape", false},
			} {
				t.Run(test.name, func(t *testing.T) {
					transport := hubGradeTransport(func(r *http.Request) (*http.Response, error) {
						return &http.Response{StatusCode: http.StatusForbidden, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(test.body)), Request: r}, nil
					})
					client := gateway.Client{BaseURL: "https://fixture.invalid", Mode: protocol, Key: "synthetic-exact-key", HTTP: &http.Client{Transport: transport}, NoRetry: true, PreserveErrorReason: true}
					blocked, note := (&Server{}).preflight(t.Context(), client, Request{Model: "fixture", Timeout: 1})
					if (blocked != "") != test.confirmed || (note != "") == test.confirmed {
						t.Fatalf("unexpected preflight classification: blocked=%q note=%q", blocked, note)
					}
					detail := blocked + note
					if !strings.Contains(detail, test.reason) || strings.Contains(detail, client.Key) || strings.Contains(detail, "余额") ||
						!test.confirmed && strings.Contains(detail, "拒绝鉴权") {
						t.Fatalf("classification lost specific reason or guessed: %q", detail)
					}
				})
			}
		})
	}
}
