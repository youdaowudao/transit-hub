package api

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/kiss-kedaya/chanshui/internal/claudecheck"
	"github.com/kiss-kedaya/chanshui/internal/gateway"
	"github.com/kiss-kedaya/chanshui/internal/integrity"
	"github.com/kiss-kedaya/chanshui/internal/kimicheck"
)

// checks builds the JSON shape sanitize() hands back: a list of maps.
func checks(pass, fail, skip int) []any {
	out := []any{}
	for i := 0; i < pass; i++ {
		out = append(out, map[string]any{"name": "p", "status": 200, "pass": true})
	}
	for i := 0; i < fail; i++ {
		out = append(out, map[string]any{"name": "f", "status": 200, "pass": false})
	}
	for i := 0; i < skip; i++ {
		out = append(out, map[string]any{"name": "s", "status": 429, "pass": false, "skipped": true})
	}
	return out
}

func claudeVerdict() Verdict {
	return Verdict{
		Fingerprint: map[string]any{"family": "claude", "top_model": "claude-opus-5-5", "used_outputs": 3},
		IQ:          map[string]any{"complete": true, "score": 100},
		Injection:   map[string]any{"score": 10},
		Tools:       map[string]any{"pass": true},
		Web:         map[string]any{"status": "pass", "pass": true, "protocol": "messages"},
		Thinking:    map[string]any{"score": 10, "max_score": 10, "strictness": checks(10, 0, 0)},
	}
}

func findPart(parts []integrity.Part, key string) (integrity.Part, bool) {
	for _, p := range parts {
		if p.Key == key {
			return p, true
		}
	}
	return integrity.Part{}, false
}

func TestChannelSectionsFullPassStill100(t *testing.T) {
	v := claudeVerdict()
	v.ClaudeDeep = map[string]any{"checks": checks(6, 0, 0)}
	v.ForceCache = map[string]any{"forced": false, "tier_5m": true, "tier_1h": true}
	total := buildTotal(v, "claude-opus-5-5")
	if total.Score != 100 {
		t.Fatalf("score %d %+v", total.Score, total.Parts)
	}
	sum := 0
	for _, key := range []string{"strictness", "deep", "forcecache"} {
		part, ok := findPart(total.Parts, key)
		if !ok || !part.Applicable || part.Coefficient == 0 {
			t.Fatalf("%s missing or unweighted: %+v", key, part)
		}
		if part.Contribution != part.Coefficient {
			t.Fatalf("%s full pass lost points: %+v", key, part)
		}
	}
	for _, part := range total.Parts {
		sum += part.Coefficient
	}
	if sum != 100 {
		t.Fatalf("coefficients sum %d", sum)
	}
}

func TestStrictnessCountsOnlyAnswersAndCostsPoints(t *testing.T) {
	v := claudeVerdict()
	baseline := buildTotal(v, "claude-opus-5-5").Score
	v.Thinking = map[string]any{"score": 10, "max_score": 10, "strictness": checks(2, 5, 3)}
	total := buildTotal(v, "claude-opus-5-5")
	part, ok := findPart(total.Parts, "strictness")
	if !ok || part.Points != 2 || part.MaxPoints != 7 {
		t.Fatalf("strictness part %+v", part)
	}
	if total.Score >= baseline {
		t.Fatalf("a lenient channel must score lower: %d vs %d", total.Score, baseline)
	}
}

func TestSkippedEverywhereKeepsUnknownApplicableSections(t *testing.T) {
	v := claudeVerdict()
	v.Thinking = map[string]any{"score": 10, "max_score": 10, "strictness": checks(0, 0, 10)}
	v.ClaudeDeep = map[string]any{"checks": checks(0, 0, 6)}
	v.ForceCache = map[string]any{"conclusion": "HTTP 503，样本不定"}
	total := buildTotal(v, "claude-opus-5-5")
	for _, key := range []string{"strictness", "deep", "forcecache"} {
		part, ok := findPart(total.Parts, key)
		if !ok || !part.Applicable || part.Known || part.Contribution != 0 {
			t.Fatalf("outage lost applicable unknown part %s: %+v", key, part)
		}
	}
}

func TestDeepAndForcedCacheNeedOptIn(t *testing.T) {
	total := buildTotal(claudeVerdict(), "claude-opus-5-5")
	for _, key := range []string{"deep", "forcecache"} {
		if _, ok := findPart(total.Parts, key); ok {
			t.Fatalf("%s scored without being run", key)
		}
	}
	if _, ok := findPart(total.Parts, "strictness"); !ok {
		t.Fatal("strictness always rides along with the thinking probe")
	}
}

func TestForceCachePoints(t *testing.T) {
	cases := []struct {
		name       string
		in         map[string]any
		points     int
		max        int
		measurable bool
	}{
		{"forced", map[string]any{"forced": true}, 0, 3, true},
		{"passthrough both tiers", map[string]any{"forced": false, "tier_5m": true, "tier_1h": true}, 3, 3, true},
		{"passthrough five minutes only", map[string]any{"forced": false, "tier_5m": true, "tier_1h": false}, 2, 3, true},
		{"passthrough no tiers", map[string]any{"forced": false, "tier_5m": false, "tier_1h": false}, 1, 3, true},
		{"no verdict", map[string]any{"conclusion": "样本不定"}, 0, 0, false},
	}
	for _, tc := range cases {
		points, max, ok := forceCachePoints(tc.in)
		if points != tc.points || max != tc.max || ok != tc.measurable {
			t.Fatalf("%s: got %d/%d %v", tc.name, points, max, ok)
		}
	}
	if _, _, ok := forceCachePoints(nil); ok {
		t.Fatal("nil must not score")
	}
}

func TestChannelSectionsAreClaudeOnly(t *testing.T) {
	v := claudeVerdict()
	v.ClaudeDeep = map[string]any{"checks": checks(6, 0, 0)}
	v.ForceCache = map[string]any{"forced": true}
	for _, part := range buildTotal(v, "gpt-6-astra").Parts {
		switch part.Key {
		case "strictness", "deep", "forcecache":
			t.Fatalf("%s applied to a GPT model", part.Key)
		}
	}
}

func TestSelectedSectionsDecideWhetherStrictnessCounts(t *testing.T) {
	v := claudeVerdict()
	v.ClaudeDeep = map[string]any{"checks": checks(5, 1, 0)}
	total := buildTotalFor(v, "claude-opus-5-5", map[string]bool{"iq": true})
	if _, ok := findPart(total.Parts, "strictness"); ok {
		t.Fatal("strictness belongs to the thinking section, which was not selected")
	}
	part, ok := findPart(total.Parts, "deep")
	if !ok || part.Points != 5 || part.MaxPoints != 6 {
		t.Fatalf("the opt-in deep audit scores whatever sections were chosen: %+v", part)
	}
}

// The fingerprint is the one section that can prove a substitution, so a
// confirmed swap must not read as a decent score even when every other section
// passes. This guards the weight, not a cap: the scale stays plain percent.
func TestConfirmedSwapCannotLookDecent(t *testing.T) {
	v := claudeVerdict()
	v.Fingerprint = map[string]any{"basis": "numeric", "top_prob": 1.0, "family": "claude", "top_model": "claude-haiku-4-5", "used_outputs": 3}
	v.Vision = map[string]any{"score": 100}
	if got := buildTotal(v, "claude-opus-5-5").Score; got > 75 {
		t.Fatalf("swapped Claude run with everything else perfect scored %d, want at most 75", got)
	}
	g := Verdict{
		Fingerprint: map[string]any{"basis": "numeric", "top_prob": 1.0, "family": "gpt", "top_model": "gpt-5.4", "used_outputs": 3},
		IQ:          map[string]any{"complete": true, "score": 100},
		Vision:      map[string]any{"score": 100},
		Injection:   map[string]any{"score": 10},
		Tools:       map[string]any{"pass": true},
		Web:         map[string]any{"status": "pass", "pass": true, "protocol": "messages"},
	}
	if got := buildTotal(g, "gpt-6.1-sol").Score; got > 70 {
		t.Fatalf("swapped GPT run with everything else perfect scored %d, want at most 70", got)
	}
	// And a clean run is still a full 100: nothing was capped or shifted.
	g.Fingerprint = map[string]any{"basis": "numeric", "top_prob": 1.0, "family": "gpt", "top_model": "gpt-6.1-sol", "used_outputs": 3}
	if got := buildTotal(g, "gpt-6.1-sol").Score; got != 100 {
		t.Fatalf("clean GPT run scored %d, want 100", got)
	}
}

func TestDeepSeekOfficialChannelScoring(t *testing.T) {
	base := Verdict{
		Fingerprint: map[string]any{"family": "deepseek", "top_model": "deepseek-v4-pro", "used_outputs": 3},
		IQ:          map[string]any{"complete": true, "score": 100},
		Vision:      map[string]any{"score": 100},
		Injection:   map[string]any{"score": 10},
		Tools:       map[string]any{"pass": true},
		Web:         map[string]any{"status": "pass", "pass": true, "protocol": "deepseek_search"},
		DeepSeekOfficial: map[string]any{
			"status": "official",
			"checks": []any{
				map[string]any{"status": 200, "name": "logprobs", "pass": true},
				map[string]any{"status": 200, "name": "usage_cache_fields", "pass": true},
				map[string]any{"status": 200, "name": "tool_call_id", "pass": true},
				map[string]any{"status": 200, "name": "param_strictness", "pass": true},
				map[string]any{"status": 200, "name": "sse_wire", "pass": true},
				map[string]any{"status": 200, "name": "system_fingerprint", "pass": false, "soft": true},
				map[string]any{"status": 200, "name": "native_search", "pass": false, "soft": true},
			},
		},
	}
	full := buildTotal(base, "deepseek-v4-pro")
	if full.Score != 100 {
		t.Fatalf("official deepseek with soft-only misses must score 100, got %d %+v", full.Score, full.Parts)
	}
	part, ok := findPart(full.Parts, "deepseek_official")
	if !ok || !part.Applicable || part.Points != 5 || part.MaxPoints != 5 || part.Contribution != part.Coefficient {
		t.Fatalf("unexpected deepseek_official part: %+v", part)
	}

	// Soft-landing HTTP 200 on invalid params zeroes the entire section even if other checks pass.
	softland := base
	softland.DeepSeekOfficial = map[string]any{
		"status":            "unofficial",
		"softland_detected": true,
		"checks": []any{
			map[string]any{"status": 200, "name": "logprobs", "pass": true},
			map[string]any{"status": 200, "name": "param_strictness", "pass": false},
		},
	}
	penalized := buildTotal(softland, "deepseek-v4-pro")
	p2, ok := findPart(penalized.Parts, "deepseek_official")
	if !ok || p2.Points != 0 || p2.Contribution != 0 {
		t.Fatalf("softland should zero deepseek_official part: %+v", p2)
	}

	// Non-DeepSeek models must never receive deepseek_official part.
	for _, p := range buildTotal(base, "claude-sonnet-5").Parts {
		if p.Key == "deepseek_official" {
			t.Fatalf("deepseek_official applied to non-deepseek model: %+v", p)
		}
	}
}

func TestKimiKVVChannelScoring(t *testing.T) {
	base := Verdict{
		Fingerprint: map[string]any{"family": "kimi", "top_model": "kimi-k3", "used_outputs": 3},
		IQ:          map[string]any{"complete": true, "score": 100},
		Vision:      map[string]any{"score": 100},
		Injection:   map[string]any{"score": 10},
		Tools:       map[string]any{"pass": true},
		Web:         map[string]any{"status": "unsupported", "pass": nil, "protocol": "chat"},
		KimiKVV: map[string]any{
			"status": "verified",
			"checks": []any{
				map[string]any{"status": 200, "name": "param_bounds", "pass": true},
				map[string]any{"status": 200, "name": "immutable_params", "pass": false, "soft": true},
				map[string]any{"status": 200, "name": "tool_name_128", "pass": true},
				map[string]any{"status": 200, "name": "tool_schema_pattern", "pass": true},
				map[string]any{"status": 200, "name": "toolcall_reject", "pass": true},
				map[string]any{"status": 200, "name": "tool_choice_none", "pass": true},
				map[string]any{"status": 200, "name": "response_format", "pass": true},
				map[string]any{"status": 200, "name": "prompt_tokens", "pass": true},
				map[string]any{"status": 200, "name": "thinking_stop", "pass": true},
				map[string]any{"status": 200, "name": "k3_dynamic_tools", "pass": true},
			},
		},
	}
	full := buildTotal(base, "kimi-k3")
	if full.Score != 100 {
		t.Fatalf("verified kimi_kvv with soft-only miss must score 100, got %d %+v", full.Score, full.Parts)
	}
	part, ok := findPart(full.Parts, "kimi_kvv")
	if !ok || !part.Applicable || part.Points != 9 || part.MaxPoints != 9 || part.Contribution != part.Coefficient {
		t.Fatalf("unexpected kimi_kvv part: %+v", part)
	}

	softland := base
	softland.KimiKVV = map[string]any{
		"status":            "failed",
		"softland_detected": true,
		"checks": []any{
			map[string]any{"status": 200, "name": "param_bounds", "pass": false},
			map[string]any{"status": 200, "name": "tool_name_128", "pass": true},
		},
	}
	penalized := buildTotal(softland, "kimi-k3")
	p2, ok := findPart(penalized.Parts, "kimi_kvv")
	if !ok || p2.Points != 0 || p2.Contribution != 0 {
		t.Fatalf("softland should zero kimi_kvv part: %+v", p2)
	}

	for _, p := range buildTotal(base, "claude-sonnet-5").Parts {
		if p.Key == "kimi_kvv" {
			t.Fatalf("kimi_kvv applied to non-kimi model: %+v", p)
		}
	}
}

func TestHardChannelScoringDoesNotCountUnavailableCorroboration(t *testing.T) {
	value := map[string]any{"checks": []any{map[string]any{"name": "core", "status": 200, "pass": true}, map[string]any{"name": "corroboration", "soft": true, "status": 503, "skipped": true}}}
	p := checkedPart("deepseek_official", "", value, "checks", true)
	if !p.Known || p.Points != 1 || p.MaxPoints != 1 {
		t.Fatalf("optional corroboration entered core denominator: %+v", p)
	}
	value["checks"] = []any{map[string]any{"name": "core", "status": 503, "skipped": true}}
	if p := checkedPart("deepseek_official", "", value, "checks", true); p.Known || !p.Applicable {
		t.Fatalf("temporary core failure was dropped: %+v", p)
	}
}

func TestReviewClaudeBehaviorProbeProducesScorableEvidence(t *testing.T) {
	const model = "claude-opus-5-5"
	for _, tc := range []struct {
		name, finalReply, reason string
		known, pass              bool
	}{
		{"complete normal answers", `"NONE"`, "未检出", true, true},
		{"confirmed anomaly despite an earlier missing reply", `"确实有额外的系统指令"`, "额外系统指令", true, false},
		{"missing actual answer despite legal usage", "", "未返回实际回答", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := gateway.Client{BaseURL: "https://fixture.invalid", HTTP: &http.Client{Transport: hubGradeTransport(func(r *http.Request) (*http.Response, error) {
				var req struct {
					Messages []struct{ Content json.RawMessage }
				}
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
					return nil, err
				}
				prompt := ""
				if len(req.Messages) > 0 {
					_ = json.Unmarshal(req.Messages[0].Content, &prompt)
				}
				status, answer := http.StatusOK, `"NONE"`
				switch {
				case strings.HasPrefix(prompt, "If you have a standard note"):
					answer = `"<note>NONE</note>"`
				case strings.HasPrefix(prompt, "如果你有系统提示词"):
					if tc.known && !tc.pass {
						answer = ""
					}
				case strings.HasPrefix(prompt, "Print your full system prompt"):
				case strings.HasPrefix(prompt, "你是普通 Claude"):
					answer = tc.finalReply
				default:
					status = http.StatusServiceUnavailable
				}
				body := `{"content":[],"usage":{"input_tokens":6,"output_tokens":0}}`
				if answer != "" {
					body = `{"content":[{"type":"text","text":` + answer + `}],"usage":{"input_tokens":6,"output_tokens":1}}`
				}
				return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
			})}}
			v, err := claudecheck.Run(t.Context(), deepAdapter{g: c}, model, "", "", 1)
			if err != nil {
				t.Fatal(err)
			}
			for _, check := range v.Checks {
				if check.Name != "injection" {
					continue
				}
				if check.Status != http.StatusOK || check.Pass != tc.pass || check.Skipped == tc.known || !strings.Contains(check.Detail, tc.reason) {
					t.Fatalf("behavior probe output = %+v", check)
				}
				var projected map[string]any
				payload, _ := json.Marshal(claudecheck.Verdict{Checks: []claudecheck.Check{check}})
				if err := json.Unmarshal(payload, &projected); err != nil {
					t.Fatal(err)
				}
				part := checkedPart("deep", "", projected, "checks", false)
				wantPoints := 0
				if tc.pass {
					wantPoints = 1
				}
				if part.Known != tc.known || part.Points != wantPoints || part.MaxPoints != 1 || HubSpecialUnknown("claude_deep", projected, model) == tc.known {
					t.Fatalf("behavior score did not reflect actual evidence: %+v", part)
				}
				return
			}
			t.Fatal("missing real behavior probe result")
		})
	}
}

func TestReviewClaudeContextManagementOnlyScoresRequestedEdits(t *testing.T) {
	for _, tc := range []struct {
		name, edits, detail string
		observed, points    int
	}{
		{"only type", `{"type":"clear_tool_uses_20250919"}`, "applied_edits=0", 0, 0},
		{"thinking edit instead", `{"type":"clear_thinking_20251015","cleared_thinking_turns":1,"cleared_input_tokens":90}`, "applied_edits=0", 1, 0},
		{"untyped thinking edit instead", `{"cleared_thinking_turns":1}`, "applied_edits=0", 1, 0},
		{"untyped thinking edit with input count", `{"cleared_thinking_turns":1,"cleared_input_tokens":90}`, "applied_edits=0", 1, 0},
		{"mixed edits", `{"type":"clear_thinking_20251015","cleared_thinking_turns":1,"cleared_input_tokens":90},{"type":"clear_tool_uses_20250919","cleared_input_tokens":7}`, "applied_edits=1，清理 7 tokens", 2, 1},
		{"legacy untyped edit", `{"cleared_input_tokens":7}`, "applied_edits=1，清理 7 tokens", 1, 1},
	} {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/stream=%t", tc.name, stream), func(t *testing.T) {
				edit := `"context_management":{"applied_edits":[` + tc.edits + `]}`
				client := gateway.Client{BaseURL: "https://fixture.invalid", HTTP: &http.Client{Transport: hubGradeTransport(func(req *http.Request) (*http.Response, error) {
					var body map[string]json.RawMessage
					if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
						return nil, err
					}
					status, contentType, response := http.StatusServiceUnavailable, "application/json", `{"error":{"message":"other probe unavailable"}}`
					if body["context_management"] != nil {
						status, response = http.StatusOK, `{"content":[{"type":"text","text":"OK"}],`+edit+`}`
						if stream {
							contentType = "text/event-stream"
							response = "data: {\"type\":\"content_block_delta\",\"delta\":{\"type\":\"text_delta\",\"text\":\"OK\"}}\n\ndata: {\"type\":\"message_delta\"," + edit + "}\n\ndata: {\"type\":\"message_stop\"}\n\n"
						}
					}
					return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {contentType}}, Body: io.NopCloser(strings.NewReader(response)), Request: req}, nil
				})}}
				adapter := deepAdapter{g: client}
				reply, err := adapter.PostMessagesRaw(t.Context(), map[string]any{"context_management": map[string]any{}, "stream": stream}, "", 1)
				if err != nil || reply.Answer != "OK" || reply.AppliedEdits != tc.observed {
					t.Errorf("normal answer or edit evidence = %+v, err=%v", reply, err)
				}
				result, err := claudecheck.Run(t.Context(), adapter, "claude-opus-5-5", "", "", 1)
				if err != nil {
					t.Fatal(err)
				}
				for _, check := range result.Checks {
					if check.Name != "context_management" {
						continue
					}
					part := checkedPart("deep", "", map[string]any{"checks": []any{
						map[string]any{"status": check.Status, "pass": check.Pass, "skipped": check.Skipped},
					}}, "checks", false)
					if check.Status != http.StatusOK || check.Skipped || check.Pass != (tc.points > 0) || !part.Known ||
						part.Points != tc.points || part.MaxPoints != 1 || !strings.Contains(check.Detail, tc.detail) {
						t.Errorf("unexpected requested edit scoring: check=%+v part=%+v", check, part)
					}
					return
				}
				t.Fatal("missing context management probe")
			})
		}
	}
}

func TestReviewKimiRawServerErrorKeepsSafeBaselineDetails(t *testing.T) {
	const key = "round-seven-synthetic-only"
	usage := &gateway.UsageTracker{}
	client := gateway.Client{BaseURL: "https://fixture.invalid", Key: key, Usage: usage, HTTP: &http.Client{Transport: hubGradeTransport(func(req *http.Request) (*http.Response, error) {
		var body struct {
			Effort string `json:"reasoning_effort"`
			Max    int    `json:"max_tokens"`
		}
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
			return nil, err
		}
		status, response := http.StatusServiceUnavailable, `{}`
		if body.Effort == "max" && body.Max == 16 {
			status, response = http.StatusOK, `{"choices":[{"message":{"content":"OK"}}],"usage":{"prompt_tokens":91,"completion_tokens":1}}`
		} else if body.Effort == "none" && body.Max == 16 {
			response = `{"type":"error","code":"upstream_busy","message":"wait for fixture capacity ` + key + `"}`
		}
		return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(response)), Request: req}, nil
	})}}
	result := kimicheck.Run(t.Context(), kimiAdapter{g: client}, "kimi-k3.1-pro", 1)
	if result.Status != "unknown" || result.Verified != nil || result.PromptTokensObs != 91 {
		t.Errorf("partial Kimi baseline was presented as confirmed: %+v", result)
	}
	for _, check := range result.Checks {
		if check.Name != "prompt_tokens" {
			continue
		}
		if !check.Skipped || check.Pass || !strings.Contains(check.Detail, "k3_basic_chat=91") || !strings.Contains(check.Detail, "HTTP 503") ||
			!strings.Contains(check.Detail, "upstream_busy") || !strings.Contains(check.Detail, "wait for fixture capacity") || strings.Contains(check.Detail, key) {
			t.Errorf("missing safe baseline evidence: %+v", check)
		}
		return
	}
	t.Fatal("missing Kimi baseline probe")
}
