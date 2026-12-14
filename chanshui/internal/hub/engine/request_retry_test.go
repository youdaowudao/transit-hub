package engine

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"testing/iotest"

	"github.com/kiss-kedaya/chanshui/internal/api"
	"github.com/kiss-kedaya/chanshui/internal/deepseekcheck"
	"github.com/kiss-kedaya/chanshui/internal/gateway"
	"github.com/kiss-kedaya/chanshui/internal/hub/store"
)

func setFixtureRetries(t *testing.T, s *store.Store, owner store.Owner, retries int) {
	t.Helper()
	settings, err := s.Settings(t.Context(), owner)
	if err != nil {
		t.Fatal(err)
	}
	settings.Retries = retries
	if _, err := s.SaveSettings(t.Context(), owner, settings); err != nil {
		t.Fatal(err)
	}
}

func TestV13LogicalRequestRetriesOnce(t *testing.T) {
	cases := []struct {
		name     string
		settings int
		status   int
		want     int32
	}{
		{name: "stored three retries", settings: 3, status: http.StatusServiceUnavailable, want: 2},
		{name: "retries disabled", settings: 0, status: http.StatusServiceUnavailable, want: 1},
		{name: "authentication rejected", settings: 3, status: http.StatusUnauthorized, want: 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, owner, id, credential := setupReport(t, []string{"Q2"}, "chat", func(s *store.Store, owner store.Owner) {
				settings, err := s.Settings(t.Context(), owner)
				if err != nil {
					t.Fatal(err)
				}
				settings.Retries = tc.settings
				if _, err := s.SaveSettings(t.Context(), owner, settings); err != nil {
					t.Fatal(err)
				}
			})
			freezeScoringVersion(t, s, id, api.HubScoringVersionV13)
			var calls atomic.Int32
			transport := fixtureTransport(func(r *http.Request) (*http.Response, error) {
				calls.Add(1)
				response := fixtureResponse(r, "isolated upstream response")
				response.StatusCode = tc.status
				return response, nil
			})
			if err := RunOne(t.Context(), s, owner, id, credential, Config{DisableBankSync: true, Transport: transport}); err != nil {
				t.Fatal(err)
			}
			page, err := s.ListItems(t.Context(), owner, id, store.Filters{Limit: 5})
			if err != nil || len(page.Items) != 1 {
				t.Fatalf("unexpected items: %+v, %v", page, err)
			}
			if n := calls.Load(); n != tc.want || page.Items[0].Attempts != int(tc.want) {
				t.Fatalf("requests and saved attempts = %d and %d, want %d", n, page.Items[0].Attempts, tc.want)
			}
		})
	}
}

func TestV13EmptyAnswerPlainFallbackSharesAttempts(t *testing.T) {
	for _, firstFails := range []bool{false, true} {
		t.Run(map[bool]string{false: "empty then plain answer", true: "transient then empty"}[firstFails], func(t *testing.T) {
			s, owner, id, credential := setupReport(t, []string{"Q2"}, "chat", func(s *store.Store, owner store.Owner) {
				settings, err := s.Settings(t.Context(), owner)
				if err != nil {
					t.Fatal(err)
				}
				settings.Retries = 3
				if _, err := s.SaveSettings(t.Context(), owner, settings); err != nil {
					t.Fatal(err)
				}
			})
			freezeScoringVersion(t, s, id, api.HubScoringVersionV13)
			answer := frozenIQAnswer(t, s, owner, id, "Q2")
			var calls atomic.Int32
			transport := fixtureTransport(func(r *http.Request) (*http.Response, error) {
				if calls.Add(1) == 1 {
					response := fixtureResponse(r, "")
					if firstFails {
						response.StatusCode = http.StatusServiceUnavailable
					}
					return response, nil
				}
				if firstFails {
					return fixtureResponse(r, ""), nil
				}
				return fixtureResponse(r, "最终答案: "+answer), nil
			})
			if err := RunOne(t.Context(), s, owner, id, credential, Config{DisableBankSync: true, Transport: transport}); err != nil {
				t.Fatal(err)
			}
			page, err := s.ListItems(t.Context(), owner, id, store.Filters{Limit: 5})
			if err != nil || len(page.Items) != 1 {
				t.Fatalf("unexpected items: %+v, %v", page, err)
			}
			item := page.Items[0]
			if calls.Load() != 2 || item.Attempts != 2 || (item.Status == "error") != firstFails {
				t.Fatalf("requests=%d, attempts=%d, status=%s, firstFails=%t", calls.Load(), item.Attempts, item.Status, firstFails)
			}
			if firstFails && (!strings.Contains(string(item.Result), "空正文") ||
				!strings.Contains(string(item.Result), "已用完本次请求的尝试次数") ||
				strings.Contains(string(item.Result), "需改为纯文本补试")) {
				t.Fatalf("the saved result lost the last actual response reason: %s", item.Result)
			}
		})
	}
}

func TestV13OriginalQuestionDoesNotFallBackAfterResponseLimit(t *testing.T) {
	s, owner, id, credential := setupReport(t, []string{"Q2"}, "chat", func(s *store.Store, owner store.Owner) {
		setFixtureRetries(t, s, owner, 1)
	})
	answer := frozenIQAnswer(t, s, owner, id, "Q2")
	calls := 0
	transport := fixtureTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		if calls == 1 {
			response := fixtureResponse(r, "")
			response.Body = io.NopCloser(strings.NewReader(strings.Repeat(" ", (8<<20)+1)))
			return response, nil
		}
		return fixtureResponse(r, "最终答案: "+answer), nil
	})
	if err := RunOne(t.Context(), s, owner, id, credential, Config{DisableBankSync: true, Transport: transport}); err != nil {
		t.Fatal(err)
	}
	page, err := s.ListItems(t.Context(), owner, id, store.Filters{Limit: 5})
	if err != nil || len(page.Items) != 1 {
		t.Fatalf("unexpected items: %+v, %v", page, err)
	}
	item := page.Items[0]
	if calls != 1 || item.Attempts != 1 || item.Status != "error" || !strings.Contains(string(item.Result), "8MiB上限") {
		t.Fatalf("requests=%d, attempts=%d, status=%s, result=%s", calls, item.Attempts, item.Status, item.Result)
	}
}

func TestV13OriginalQuestionRecoversFromCompleteTruncatedThought(t *testing.T) {
	s, owner, id, credential := setupReport(t, []string{"Q2"}, "anthropic", func(s *store.Store, owner store.Owner) {
		setFixtureRetries(t, s, owner, 1)
	})
	answer := frozenIQAnswer(t, s, owner, id, "Q2")
	calls := 0
	transport := fixtureTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		response := fixtureResponse(r, "最终答案: "+answer)
		if calls == 1 {
			response.Body = io.NopCloser(strings.NewReader(`{"content":[{"type":"thinking","thinking":"fixture thought"}],"stop_reason":"max_tokens","usage":{"input_tokens":10,"output_tokens":8192}}`))
		}
		return response, nil
	})
	if err := RunOne(t.Context(), s, owner, id, credential, Config{DisableBankSync: true, Transport: transport}); err != nil {
		t.Fatal(err)
	}
	page, err := s.ListItems(t.Context(), owner, id, store.Filters{Limit: 5})
	if err != nil || len(page.Items) != 1 {
		t.Fatalf("unexpected items: %+v, %v", page, err)
	}
	item := page.Items[0]
	if calls != 2 || item.Attempts != 2 || item.Status != "done" || !strings.Contains(string(item.Result), `"earned":10`) {
		t.Fatalf("requests=%d, attempts=%d, status=%s, result=%s", calls, item.Attempts, item.Status, item.Result)
	}
}

func TestLogicalAttemptAdmissionOnlyCountsRegisteredRequests(t *testing.T) {
	ctx := gateway.WithLogicalRequest(gateway.WithLogicalRetryPolicy(t.Context(), 1))
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://fixture.invalid", nil)
	if err != nil {
		t.Fatal(err)
	}
	var sent int
	transport, _ := NewTransport(1, 1, false, fixtureTransport(func(r *http.Request) (*http.Response, error) {
		sent++
		return fixtureResponse(r, "ok"), nil
	}))
	transport.BeforeAttempt = func(context.Context) error { return errors.New("isolated admission write failure") }
	if _, err := transport.RoundTrip(req); err == nil || gateway.LogicalRequestAttempts(ctx) != 0 || transport.Attempts.Load() != 0 || sent != 0 {
		t.Fatalf("failed admission counted: %d, %d, %d, %v", gateway.LogicalRequestAttempts(ctx), transport.Attempts.Load(), sent, err)
	}
	transport.BeforeAttempt = nil
	response, err := transport.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if _, err := transport.RoundTrip(req); err == nil || gateway.LogicalRequestAttempts(ctx) != 1 || transport.Attempts.Load() != 1 || sent != 1 {
		t.Fatalf("global limit counted a blocked request: %d, %d, %d, %v", gateway.LogicalRequestAttempts(ctx), transport.Attempts.Load(), sent, err)
	}
}

func TestV13CompatibleStreamsPersistOnlyObservedUsage(t *testing.T) {
	checkStreamUsage(t, api.HubScoringVersionV13)
}

func TestV15CompatibleStreamsPersistOnlyObservedUsage(t *testing.T) {
	checkStreamUsage(t, api.HubScoringVersionV15)
}

func checkStreamUsage(t *testing.T, version string) {
	intValue := func(n int) *int { return &n }
	type observation struct{ input, output, read *int }
	full := observation{intValue(100), intValue(1), intValue(30)}
	cases := []struct {
		name            string
		earlier         []observation
		final           observation
		outcome, marker string
		want            gateway.UsageSnapshot
	}{
		{"confirmed refusal with a complete usage sample", nil, full, "refused", "Authentication failed",
			gateway.UsageSnapshot{Requests: 1, InputTokens: 70, OutputTokens: 1, CacheReadTokens: 30, TotalTokens: 101}},
		{"confirmed refusal with no usage sample", nil, observation{}, "refused", "Authentication failed",
			gateway.UsageSnapshot{Requests: 1}},
		{"invalid cache must not revive", []observation{{intValue(7), nil, intValue(30)}, {intValue(100), nil, nil}},
			observation{nil, intValue(1), nil}, "refused", "Authentication failed",
			gateway.UsageSnapshot{Requests: 1}},
		{"a complete earlier observation survives a later partial error", []observation{{intValue(100), intValue(0), intValue(30)}, {intValue(7), nil, nil}},
			observation{nil, intValue(1), nil}, "refused", "Authentication failed",
			gateway.UsageSnapshot{Requests: 1, InputTokens: 70, CacheReadTokens: 30, TotalTokens: 100}},
		{"a complete final observation replaces the whole earlier sample", []observation{{intValue(100), intValue(0), intValue(30)}, {intValue(7), nil, nil}},
			observation{intValue(100), intValue(1), nil}, "refused", "Authentication failed",
			gateway.UsageSnapshot{Requests: 1, InputTokens: 100, OutputTokens: 1, TotalTokens: 101}},
		{"an interrupted stream also uses one complete sample", []observation{{intValue(100), intValue(1), intValue(30)}, {intValue(7), nil, nil}},
			observation{}, "interrupted", "upstream stream interrupted",
			gateway.UsageSnapshot{Requests: 1, InputTokens: 70, OutputTokens: 1, CacheReadTokens: 30, TotalTokens: 101}},
		{"normal successful completion", nil, full, "success", "",
			gateway.UsageSnapshot{Requests: 1, KnownRequests: 1, InputTokens: 70, OutputTokens: 1, CacheReadTokens: 30, TotalTokens: 101}},
		{"temporary failure plus normal retry", nil, full, "temporary", "",
			gateway.UsageSnapshot{Requests: 2, KnownRequests: 1, InputTokens: 140, OutputTokens: 2, CacheReadTokens: 60, TotalTokens: 202}},
	}
	for _, tc := range cases {
		for _, mode := range []string{"chat", "openai"} {
			t.Run(mode+"/"+tc.name, withRetryClock(func(t *testing.T) {
				s, owner, id, cred := setupReport(t, []string{"Q2"}, mode, func(s *store.Store, owner store.Owner) {
					limit := 1
					if tc.outcome == "interrupted" {
						limit = 0
					}
					setFixtureRetries(t, s, owner, limit)
				})
				freezeScoringVersion(t, s, id, version)
				answer := "最终答案: " + frozenIQAnswer(t, s, owner, id, "Q2")
				path := "/chat/completions"
				input, output, details := "prompt_tokens", "completion_tokens", "prompt_tokens_details"
				if mode == "openai" {
					path = "/responses"
					input, output, details = "input_tokens", "output_tokens", "input_tokens_details"
				}
				wireUsage := func(sample observation) map[string]any {
					values := map[string]any{}
					if sample.input != nil {
						values[input] = *sample.input
					}
					if sample.output != nil {
						values[output] = *sample.output
					}
					if sample.read != nil {
						values[details] = map[string]int{"cached_tokens": *sample.read}
					}
					return values
				}
				calls := 0
				transport := fixtureTransport(func(r *http.Request) (*http.Response, error) {
					calls++
					var request map[string]any
					if err := json.NewDecoder(r.Body).Decode(&request); err != nil || request["stream"] != true ||
						r.Method != http.MethodPost || !strings.HasSuffix(r.URL.Path, path) {
						t.Errorf("wrong streaming entrypoint: method=%s path=%s stream=%v error=%v", r.Method, r.URL.Path, request["stream"], err)
					}
					var wire strings.Builder
					frame := func(v map[string]any) {
						raw, err := json.Marshal(v)
						if err != nil {
							t.Error(err)
						}
						wire.WriteString("data: " + string(raw) + "\n\n")
					}
					for _, sample := range tc.earlier {
						frame(map[string]any{"usage": wireUsage(sample)})
					}
					if tc.outcome == "interrupted" {
						return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(wire.String())),
							Header: http.Header{"Content-Type": []string{"text/event-stream"}}, Request: r}, nil
					}
					if tc.outcome == "refused" || tc.outcome == "temporary" && calls == 1 {
						errFrame := map[string]string{"code": "invalid_api_key", "message": "Authentication failed"}
						if tc.outcome == "temporary" {
							errFrame = map[string]string{"type": "overloaded_error", "message": "Fixture temporarily overloaded"}
						}
						if mode == "openai" {
							frame(map[string]any{"type": "response.failed", "response": map[string]any{"error": errFrame, "usage": wireUsage(tc.final)}})
						} else {
							frame(map[string]any{"error": errFrame, "usage": wireUsage(tc.final)})
						}
					} else if mode == "openai" {
						frame(map[string]any{"type": "response.completed", "response": map[string]any{
							"status": "completed", "usage": wireUsage(tc.final), "output": []any{map[string]any{
								"type": "message", "content": []any{map[string]string{"type": "output_text", "text": answer}},
							}},
						}})
					} else {
						frame(map[string]any{"choices": []any{map[string]any{"delta": map[string]string{"content": answer}, "finish_reason": "stop"}}, "usage": wireUsage(tc.final)})
						wire.WriteString("data: [DONE]\n\n")
					}
					return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(wire.String())),
						Header: http.Header{"Content-Type": []string{"text/event-stream"}}, Request: r}, nil
				})
				if err := RunOne(t.Context(), s, owner, id, cred, Config{DisableBankSync: true, Transport: transport}); err != nil {
					t.Fatal(err)
				}
				report, err := s.Report(t.Context(), owner, id)
				if err != nil {
					t.Fatal(err)
				}
				page, err := s.ListItems(t.Context(), owner, id, store.Filters{Limit: 5})
				if err != nil || len(page.Items) != 1 {
					t.Fatalf("invalid items: %v", err)
				}
				item := page.Items[0]
				var saved struct {
					Verdict struct{ Usage gateway.UsageSnapshot }
				}
				if err := json.Unmarshal(report.Summary.Summary, &saved); err != nil {
					t.Fatal(err)
				}
				got := saved.Verdict.Usage
				want := tc.want
				if version == api.HubScoringVersionV15 && (tc.outcome == "refused" || tc.outcome == "interrupted") {
					// Each of the two failed sends produced the same observation.
					want.Requests = 2
					want.InputTokens *= 2
					want.OutputTokens *= 2
					want.CacheReadTokens *= 2
					want.TotalTokens *= 2
				}
				if calls != want.Requests || item.Attempts != calls {
					t.Errorf("requests=%d saved attempts=%d want %d", calls, item.Attempts, want.Requests)
				}
				if tc.outcome == "refused" || tc.outcome == "interrupted" {
					if item.Status != "error" || !strings.Contains(string(item.Result), tc.marker) || report.Status != "partial" {
						t.Errorf("refusal outcome lost: report=%s item=%s reason present=%t", report.Status, item.Status, strings.Contains(string(item.Result), tc.marker))
					}
				} else if report.Status != "done" || item.Status != "done" {
					t.Errorf("success outcome lost: report=%s item=%s", report.Status, item.Status)
				}
				if got != want {
					t.Errorf("actual persisted usage=%+v, expected %+v", got, want)
				}
			}))
		}
	}
}

func TestV13DeepSeekReportPreservesExplicitRejectionBeforeReadFailure(t *testing.T) {
	checkDeepSeekStreamRejection(t, api.HubScoringVersionV13, 1)
}

func TestV15DeepSeekReportPreservesExplicitRejectionBeforeReadFailure(t *testing.T) {
	withRetryClock(func(t *testing.T) {
		checkDeepSeekStreamRejection(t, api.HubScoringVersionV15, 2)
	})(t)
}

func checkDeepSeekStreamRejection(t *testing.T, version string, wantStreamCalls int32) {
	s, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := t.Context()
	owner := store.Owner{UserID: "raw-stream-fixture", WorkspaceID: "raw-stream-fixture"}
	setFixtureRetries(t, s, owner, 1)
	credential := Credential{BaseURL: "https://fixture.invalid", Key: "synthetic-raw-stream-test-key", Protocol: "chat"}
	id := strings.Repeat("d", 32)
	if _, err := s.CreateReport(ctx, owner, store.CreateRequest{ReportID: id, TargetID: "1", Model: "deepseek-v4",
		SelectedQuestionIDs: []string{"deepseek_official"}, Target: store.Target{BaseURL: credential.BaseURL, Protocol: credential.Protocol}}); err != nil {
		t.Fatal(err)
	}
	freezeScoringVersion(t, s, id, version)
	var calls, streamCalls atomic.Int32
	transport := fixtureTransport(func(req *http.Request) (*http.Response, error) {
		calls.Add(1)
		var input struct{ Stream bool }
		if err := json.NewDecoder(req.Body).Decode(&input); err != nil {
			return nil, err
		}
		if input.Stream {
			streamCalls.Add(1)
			frame := "data: " + `{"error":{"type":"authentication_error","message":"Authentication failed"}}` + "\n\n"
			return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}},
				Body: io.NopCloser(io.MultiReader(strings.NewReader(frame), iotest.ErrReader(io.ErrUnexpectedEOF))), Request: req}, nil
		}
		return &http.Response{StatusCode: 400, Header: http.Header{"Content-Type": {"application/json"}},
			Body: io.NopCloser(strings.NewReader(`{"error":{"type":"invalid_request_error","message":"fixture invalid parameter"}}`)), Request: req}, nil
	})
	if err := RunOne(ctx, s, owner, id, credential, Config{DisableBankSync: true, Transport: transport}); err != nil {
		t.Fatal(err)
	}
	report, err := s.Report(ctx, owner, id)
	if err != nil {
		t.Fatal(err)
	}
	page, err := s.ListItems(ctx, owner, id, store.Filters{Limit: 2})
	if err != nil || len(page.Items) != 1 {
		t.Fatalf("read saved specialist result: %v", err)
	}
	item := page.Items[0]
	var result struct{ Evidence deepseekcheck.Verdict }
	if err := json.Unmarshal(item.Result, &result); err != nil {
		t.Fatal(err)
	}
	var summary map[string]any
	if err := json.Unmarshal(report.Summary.Summary, &summary); err != nil {
		t.Fatal(err)
	}
	usage := savedUsage(summary)
	if streamCalls.Load() != wantStreamCalls || item.Attempts != int(calls.Load()) || usage != (gateway.UsageSnapshot{Requests: item.Attempts}) ||
		report.Status != "partial" || strings.Contains(string(item.Result), credential.Key) {
		t.Fatalf("unexpected persisted outcome: stream=%d, all=%d, item attempts=%d, usage=%+v, status=%s",
			streamCalls.Load(), calls.Load(), item.Attempts, usage, report.Status)
	}
	for _, check := range result.Evidence.Checks {
		if check.Name == "sse_wire" && check.Status == 200 && check.Skipped &&
			strings.Contains(check.Detail, "Authentication failed") && strings.Contains(check.Detail, "unexpected EOF") {
			return
		}
	}
	t.Fatal("saved DeepSeek SSE check lost the refusal or interruption")
}
