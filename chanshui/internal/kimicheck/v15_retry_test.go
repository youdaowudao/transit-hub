package kimicheck

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"github.com/kiss-kedaya/chanshui/internal/gateway"
)

func kimiRawFixture(reply func(map[string]any) RawResponse) admittedKimiFixture {
	return func(ctx context.Context, body map[string]any) (RawResponse, error) {
		return gateway.RetryRawRequest(ctx, false, func(ctx context.Context) (RawResponse, int, error) {
			gateway.RecordLogicalAttempt(ctx)
			r := reply(body)
			return r, r.Status, nil
		}, func(r RawResponse) string { return r.Err })
	}
}

func TestHubV15KimiFormatNegativeProbe(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for _, kind := range []string{"failed", "rejected", "accepted", "old", "positive failure"} {
			var positive, negative atomic.Int32
			c := kimiRawFixture(func(body map[string]any) RawResponse {
				if body["response_format"].(map[string]any)["type"] == "bogus" {
					negative.Add(1)
					switch kind {
					case "failed":
						return RawResponse{Status: 400, Err: "upstream_error"}
					case "accepted":
						return RawResponse{Status: 200}
					default:
						return RawResponse{Status: 400, Err: "invalid type"}
					}
				}
				positive.Add(1)
				if kind == "old" {
					return RawResponse{Status: 422, Err: "json_schema not supported"}
				}
				if kind == "positive failure" {
					return RawResponse{Status: 400, Err: "Upstream request failed: json_schema not supported"}
				}
				return RawResponse{Status: 200, Body: []byte(`{"choices":[{"message":{"content":"{\"city\":\"Beijing\",\"temperature\":5}"}}]}`)}
			})
			ctx := gateway.WithHubV15RetryPolicy(t.Context(), 3, nil)
			got := runResponseFormat(ctx, c, make(chan struct{}, 1), "moonshot-v1", "moonshot-v1", 1)
			if got.Pass != (kind == "rejected") || got.Skipped != (kind == "failed" || kind == "positive failure") ||
				positive.Load() != 1 && kind != "positive failure" || negative.Load() != 1 && kind != "failed" {
				t.Fatal(kind, got, positive.Load(), negative.Load())
			}
			if kind == "old" && (!got.Soft || !strings.Contains(got.Detail, "参考项")) {
				t.Fatal(got)
			}
			if got.Skipped && (got.Status != 400 || !strings.Contains(got.Detail, "第4次") || strings.Contains(got.Detail, "严格拒收")) {
				t.Fatal(got)
			}
		}
	})
}

func TestHubV15KimiNestedCompatibility(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var attempts, waits atomic.Int32
		client := kimiRawFixture(func(body map[string]any) RawResponse {
			if body["reasoning_effort"] == "max" {
				return RawResponse{Status: 200, Body: []byte(fmt.Sprintf(`{"usage":{"prompt_tokens":%d}}`, k3BasicChatExpected))}
			}
			n := attempts.Add(1)
			if (body["max_tokens"] != nil) != (n == 1) || (body["reasoning_effort"] != nil) != (n < 3) {
				t.Errorf("wrong fallback at %d", n)
			}
			switch n {
			case 1:
				return RawResponse{Status: 400, Err: "max_tokens unsupported"}
			case 2:
				return RawResponse{Status: 422, Err: "unsupported reasoning_effort"}
			case 3:
				return RawResponse{Status: 524, Err: "timeout"}
			default:
				return RawResponse{Status: 200, Body: []byte(fmt.Sprintf(`{"usage":{"prompt_tokens":%d}}`, k3ThinkOffExpected))}
			}
		})
		ctx := gateway.WithHubV15RetryPolicy(t.Context(), 3, func(_ int64, _ bool) { waits.Add(1) })
		got, _, _, _ := runPromptTokens(ctx, client, make(chan struct{}, 1), "kimi-k3", "k3", 1)
		if attempts.Load() != 4 || waits.Load() != 3 || !got.Pass || strings.Contains(got.Detail, "timeout") {
			t.Fatal(got, attempts.Load(), waits.Load())
		}
	})
}

type kimiFormatTransport func(*http.Request) (*http.Response, error)

func (fn kimiFormatTransport) RoundTrip(r *http.Request) (*http.Response, error) { return fn(r) }

func TestHubV15KimiFormatDelivery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for _, kind := range []string{"empty", "length", "wrong", "exhausted", "fallback"} {
			var pos, neg atomic.Int32
			g := gateway.Client{BaseURL: "https://fixture.invalid", UseV15ProbeRules: true, HTTP: &http.Client{Transport: kimiFormatTransport(func(r *http.Request) (*http.Response, error) {
				gateway.RecordLogicalAttempt(r.Context())
				raw, _ := io.ReadAll(r.Body)
				code, content, stop := 200, `{"city":"X","temperature":5}`, "stop"
				if strings.Contains(string(raw), `"bogus"`) {
					neg.Add(1)
					code = 400
				} else {
					n := pos.Add(1)
					if kind == "wrong" {
						content = "{}"
					}
					if kind == "exhausted" || kind == "empty" && n == 1 || kind == "fallback" && n == 2 {
						content = ""
					}
					if kind == "length" && n == 1 {
						stop = "length"
					}
					if kind == "fallback" && n == 1 {
						code = 400
					}
				}
				body, _ := json.Marshal(content)
				payload := fmt.Sprintf(`{"choices":[{"message":{"content":%s},"finish_reason":%q}]}`, body, stop)
				if code == 400 {
					payload = `{"error":{"message":"unsupported max_tokens"}}`
					if strings.Contains(string(raw), `"bogus"`) {
						payload = `{"error":{"message":"invalid type"}}`
					}
				}
				return &http.Response{StatusCode: code, Header: http.Header{"Content-Type": {"application/json"}}, Request: r, Body: io.NopCloser(strings.NewReader(payload))}, nil
			})}}
			client := admittedKimiFixture(func(ctx context.Context, body map[string]any) (RawResponse, error) {
				res, err := g.PostChatRaw(ctx, "/chat/completions", body, 1)
				return RawResponse{Status: res.Status, Body: res.Body, Err: res.Err}, err
			})
			got := runResponseFormat(gateway.WithHubV15RetryPolicy(t.Context(), 2, nil), client, make(chan struct{}, 2), "kimi-k2", "k2", 1)
			want := map[string]int32{"wrong": 1, "empty": 2, "length": 2, "exhausted": 3, "fallback": 3}[kind]
			if pos.Load() != want || neg.Load() != 1 || got.Pass != (kind != "exhausted" && kind != "wrong") || got.Skipped != (kind == "exhausted") || kind == "exhausted" && !strings.Contains(got.Detail, "第3次") {
				t.Errorf("%s positive=%d negative=%d result=%+v", kind, pos.Load(), neg.Load(), got)
			}
		}
	})
}
