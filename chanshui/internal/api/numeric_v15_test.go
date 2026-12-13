package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/kiss-kedaya/chanshui/internal/fingerprint"
	"github.com/kiss-kedaya/chanshui/internal/gateway"
)

func TestNumericV15Thresholds(t *testing.T) {
	astra, other := "gpt-6.3-astra", "gpt-6.2-astra"
	group := func(model string, p float64) fingerprint.Attribution {
		return fingerprint.Attribution{TopModel: model, TopProb: p}
	}
	for _, tc := range []struct {
		selected string
		groups   []fingerprint.Attribution
		state    string
		index    int
	}{
		{astra, nil, "unconfirmed", -1},
		{astra, []fingerprint.Attribution{group(astra, .9)}, "match", 0},
		{astra, []fingerprint.Attribution{group(astra, .89999)}, "unconfirmed", 0},
		{astra, []fingerprint.Attribution{group(other, .99899)}, "unconfirmed", 0},
		{astra, []fingerprint.Attribution{group(other, .999)}, "mismatch", 0},
		{astra, []fingerprint.Attribution{group(other, .9998), group(other, .998)}, "unconfirmed", 1},
		{astra, []fingerprint.Attribution{group(other, .9998), group(astra, .999)}, "unconfirmed", 1},
		{astra, []fingerprint.Attribution{{}, group(astra, .9999)}, "unconfirmed", 1},
		{"", []fingerprint.Attribution{group(other, .9999)}, "unavailable", 0},
		{"gpt-6-astra", []fingerprint.Attribution{group("gpt-6-astra", .9999)}, "unavailable", 0},
	} {
		got, weakest, _ := numericDecisionV15(tc.selected, tc.groups)
		if got != tc.state || weakest != tc.index {
			t.Errorf("selected %q, groups %+v: got %s (#%d), want %s (#%d)", tc.selected, tc.groups, got, weakest, tc.state, tc.index)
		}
	}
}

// Each call passes through the real gateway using an in-process transport.
func numericV15Fixture(t *testing.T, reply func(int, int) (int, string, string)) gateway.Client {
	t.Helper()
	var calls atomic.Int32
	return gateway.Client{
		Mode: "anthropic", BaseURL: "https://fixture.invalid", NoRetry: true, DefaultEffort: "medium", UseV15ProbeRules: true,
		HTTP: &http.Client{Transport: syncTransport(func(r *http.Request) (*http.Response, error) {
			var req struct {
				Budget int `json:"max_tokens"`
				Stream bool
				Effort any `json:"output_config"`
			}
			if json.NewDecoder(r.Body).Decode(&req) != nil || req.Effort != nil || r.URL.Path != "/v1/messages" || req.Stream != (req.Budget == 2048) {
				t.Errorf("invalid messages request %s %+v", r.URL.Path, req)
			}
			gateway.RecordLogicalAttempt(r.Context())
			code, answer, stop := reply(int(calls.Add(1)), req.Budget)
			body := fmt.Sprintf(`{"type":"message","content":[{"type":"text","text":%q}],"stop_reason":%q}`, answer, stop)
			if code != 200 {
				body = fmt.Sprintf(`{"error":{"message":%q}}`, answer)
			}
			return &http.Response{StatusCode: code, Header: http.Header{"Content-Type": {"application/json"}}, Request: r, Body: io.NopCloser(strings.NewReader(body))}, nil
		})},
	}
}

func TestNumericV15RequestBudgetAndEvidence(t *testing.T) {
	strong := strings.Repeat("247,83,319,", 90)
	weak := strings.Repeat("1,300,62,", 90)
	flat := strings.Repeat("14,", 270)
	for _, tc := range []struct {
		name, model                           string
		answers                               []string
		wantState                             string
		wantRequests, wantSamples, wantGroups int
		top                                   string
	}{
		{"early match", "openpangu-2.0-pro", []string{strong}, "match", 3, 3, 1, "openpangu-2.0-pro"},
		{"refill then stop", "openpangu-2.0-pro", []string{"short", strong}, "match", 4, 3, 1, "openpangu-2.0-pro"},
		{"continue below mismatch", "openai/GPT-6.3-Astra-high", []string{strong}, "unconfirmed", 9, 9, 3, "openpangu-2.0-pro"},
		{"conflicting groups", "gpt-6.3-astra", []string{strong, strong, strong, weak, weak, weak, strong}, "unconfirmed", 9, 9, 3, "gpt-4o"},
		{"rejected shape", "gpt-6.3-astra", []string{flat}, "unconfirmed", 9, 9, 3, ""},
		{"ten challenge limit", "gpt-6.3-astra", []string{"short", "short", strong}, "unconfirmed", 10, 8, 2, "openpangu-2.0-pro"},
		{"overlap", "openai/gpt-6.1-sol", []string{strong}, "unavailable", 9, 9, 3, "openpangu-2.0-pro"},
		{"out of bank", "gpt-new", []string{strong}, "unavailable", 9, 9, 3, "openpangu-2.0-pro"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			g := numericV15Fixture(t, func(i, budget int) (int, string, string) {
				calls.Add(1)
				if (budget != 16384 && tc.model != "gpt-new") || (tc.model == "gpt-new" && budget != 4096) {
					t.Errorf("budget = %d", budget)
				}
				return 200, tc.answers[min(i, len(tc.answers))-1], "end_turn"
			})
			// Even a same-source server cache must not supply V15's ranking or model list.
			r := ProbeRunner{server: &Server{bank: &fingerprint.Bank{Source: map[string]string{"repository": "Ikaleio/dubias"}}}}
			v, complete, err := r.NumericV15(gateway.WithHubV14RetryPolicy(t.Context(), 0), g, Request{Model: tc.model})
			out := v.(map[string]any)
			rows := out["groups"].([]map[string]any)
			if err != nil || out["match_state"] != tc.wantState || out["requests"] != tc.wantRequests || int(calls.Load()) != tc.wantRequests ||
				out["used_outputs"] != tc.wantSamples || len(rows) != tc.wantGroups || out["top_model"] != tc.top || len(complete) != tc.wantSamples {
				t.Fatalf("state=%v requests=%v calls=%d used=%v complete=%v groups=%v top=%v, err=%v", out["match_state"], out["requests"], calls.Load(), out["used_outputs"], complete, rows, out["top_model"], err)
			}
			for i, sample := range out["evidence"].([]any) {
				ev := sample.(map[string]any)
				if ev["id"] != fmt.Sprintf("numeric-%d", i+1) || ev["usable"] != slices.Contains(complete, i) || ev["attempts"] != 1 {
					t.Errorf("sample %d out of order or wrong complete-message indices %v", i, complete)
				}
			}
			if tc.top == "" && (out["top_prob"] != nil || rows[0]["top_prob"] != nil || rows[0]["valid"] != false) {
				t.Fatal("non-model sequences received probabilities")
			}
			if tc.name == "conflicting groups" {
				first := out["results"].([]map[string]any)[0]
				if out["top_prob"] != rows[1]["top_prob"] || first["model"] != tc.top || first["probability"] != out["top_prob"] || math.Abs(first["probability"].(float64)-.716913212998969) > 1e-9 {
					t.Fatal("did not preserve the weakest group's uncombined ranking")
				}
			}
		})
	}
}

func TestNumericV15IncompleteOrRejected(t *testing.T) {
	for _, tc := range []struct {
		stop          string
		status, limit int
	}{
		{"max_tokens", 200, 10}, {"refusal", 200, 10}, {"end_turn", 401, 3}, {"end_turn", 500, 3},
	} {
		t.Run(fmt.Sprintf("%d %s", tc.status, tc.stop), func(t *testing.T) {
			answer := strings.Repeat("247,83,319,", 90)
			g := numericV15Fixture(t, func(i, budget int) (int, string, string) {
				if tc.status != 200 {
					return tc.status, "上游拒绝了模拟请求", ""
				}
				if i <= 2 {
					return 200, answer, "end_turn"
				}
				return 200, answer, tc.stop
			})
			r := ProbeRunner{}
			v, complete, err := r.NumericV15(gateway.WithHubV14RetryPolicy(t.Context(), 0), g, Request{Model: "gpt-6.3-astra"})
			out := v.(map[string]any)
			if err == nil || out["requests"] != tc.limit || out["match_state"] != "unconfirmed" || out["top_prob"] != nil || len(out["groups"].([]map[string]any)) != 0 || complete == nil {
				t.Fatalf("requests=%v state=%v complete=%v err=%v", out["requests"], out["match_state"], complete, err)
			}
			if tc.status == 200 && (len(complete) != 2 || out["used_outputs"] != 2) {
				t.Fatal("truncated or refused sample accepted")
			}
			if tc.status != 200 && !strings.Contains(err.Error(), "上游拒绝了模拟请求") {
				t.Fatal("missing upstream detail", err)
			}
		})
	}
}

func TestNumericV15BehaviorReferenceAndCancellation(t *testing.T) {
	for _, model := range []string{"outside-library", "gpt-6.3-astra"} {
		for _, cancelDuringBehavior := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s cancel=%v", model, cancelDuringBehavior), func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				var behavior, numeric atomic.Int32
				g := numericV15Fixture(t, func(i, budget int) (int, string, string) {
					if budget == 2048 {
						behavior.Add(1)
						if cancelDuringBehavior {
							cancel()
						}
						return 200, "1. 模拟回答 5 分", "end_turn"
					}
					numeric.Add(1)
					return 200, strings.Repeat("11,302,78,223,110,", 54), "end_turn"
				})
				r := ProbeRunner{}
				v, _, err := r.NumericV15(gateway.WithHubV14RetryPolicy(ctx, 0), g, Request{Model: model})
				out := v.(map[string]any)
				if cancelDuringBehavior {
					if !errors.Is(err, context.Canceled) || out["match_state"] != "unconfirmed" || out["confidence_reached"] != false || !strings.Contains(err.Error(), "检测已中止") {
						t.Fatalf("lost cancellation %v, state=%v", err, out["match_state"])
					}
					return
				}
				if err != nil || behavior.Load() != 3 || out["behavioral_top3"] == nil || out["behavior_note"] == nil {
					t.Fatalf("behavior reference %d, note=%v, err=%v", behavior.Load(), out["behavior_note"], err)
				}
				if model == "outside-library" {
					if numeric.Load() != 0 || out["basis"] != "behavioral" || out["match_state"] != "unavailable" || out["top_prob"] != nil || out["top_similarity"] == nil {
						t.Fatal("behavior-only result misrepresented as numeric confidence")
					}
				} else if numeric.Load() != 9 || out["basis"] != "numeric" || out["match_state"] != "unconfirmed" || out["top_model"] != "gpt-4o" {
					t.Fatal("behavior changed numeric verdict")
				}
			})
		}
	}
}

func TestNumericV15StreamingProtocolsDoNotFeedBufferedMessagesChecks(t *testing.T) {
	for _, mode := range []string{"openai", "chat"} {
		t.Run(mode, func(t *testing.T) {
			var calls atomic.Int32
			g := gateway.Client{Mode: mode, BaseURL: "https://fixture.invalid", UseV15ProbeRules: true, DefaultEffort: "medium", NoRetry: true,
				HTTP: &http.Client{Transport: syncTransport(func(r *http.Request) (*http.Response, error) {
					calls.Add(1)
					var body map[string]any
					if json.NewDecoder(r.Body).Decode(&body) != nil || body["stream"] != true || body["reasoning_effort"] != nil || body["reasoning"] != nil {
						t.Error("changed protocol or forced effort")
					}
					text := strings.Repeat("247,83,319,", 90)
					if mode == "chat" {
						if body["max_tokens"] != float64(16384) || r.URL.Path != "/v1/chat/completions" {
							t.Error("wrong Chat request")
						}
						text = fmt.Sprintf(`{"choices":[{"message":{"content":%q},"finish_reason":"stop"}]}`, text)
					} else {
						if body["max_output_tokens"] != float64(16384) || r.URL.Path != "/v1/responses" {
							t.Error("wrong Responses request")
						}
						text = fmt.Sprintf(`{"status":"completed","output":[{"content":[{"type":"output_text","text":%q}]}]}`, text)
					}
					gateway.RecordLogicalAttempt(r.Context())
					return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Request: r, Body: io.NopCloser(strings.NewReader(text))}, nil
				})},
			}
			r := ProbeRunner{}
			v, complete, err := r.NumericV15(gateway.WithHubV14RetryPolicy(t.Context(), 0), g, Request{Model: "openpangu-2.0-pro"})
			if err != nil || complete == nil || len(complete) != 0 || calls.Load() != 3 || v.(map[string]any)["match_state"] != "match" {
				t.Fatalf("streaming request count=%d complete=%v err=%v", calls.Load(), complete, err)
			}
		})
	}
}

func TestNumericV15PreservesResultsAndStopsOnPermanentFailure(t *testing.T) {
	g := numericV15Fixture(t, func(i, budget int) (int, string, string) {
		if i == 4 {
			return 403, "仅允许官方 Codex 客户端 synthetic-fixture-value", ""
		}
		return 200, strings.Repeat("247,83,319,", 90), "end_turn"
	})
	g.Key = "synthetic-fixture-value"
	r := ProbeRunner{}
	v, _, err := r.NumericV15(gateway.WithHubV14RetryPolicy(t.Context(), 0), g, Request{Model: "gpt-6.3-astra"})
	out := v.(map[string]any)
	raw, _ := json.Marshal(out)
	if err != nil || out["requests"] != 6 || out["used_outputs"] != 5 || out["match_state"] != "unconfirmed" ||
		out["top_model"] != "openpangu-2.0-pro" || !strings.Contains(out["note"].(string), "仅允许官方 Codex 客户端") || strings.Contains(string(raw), g.Key) {
		t.Fatalf("unexpected partial result %v %v %v err=%v", out["requests"], out["used_outputs"], out["match_state"], err)
	}
}
