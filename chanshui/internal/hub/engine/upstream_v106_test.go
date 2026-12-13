package engine

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/kiss-kedaya/chanshui/internal/api"
	"github.com/kiss-kedaya/chanshui/internal/hub/store"
)

func TestUpgrade106NumericRedactionSurvivesOpeningAndManualRescoring(t *testing.T) {
	ctx := t.Context()
	selected := []string{"fingerprint:numeric", "Q10"}
	s, owner, _, credential := setup(t, selected, "anthropic")
	id := strings.Repeat("b", 32)
	credential.Key = "fingerprint"
	if _, err := s.CreateReport(ctx, owner, store.CreateRequest{
		Conversation: boolOption(false), ReportID: id, TargetID: "1", Model: "gpt-6.1-sol",
		SelectedQuestionIDs: selected, Target: store.Target{BaseURL: credential.BaseURL, Protocol: credential.Protocol},
	}); err != nil {
		t.Fatal(err)
	}
	freezeScoringVersion(t, s, id, api.HubScoringVersionV14)
	var period []string
	for n := 1; n <= 80; n++ {
		period = append(period, fmt.Sprint(n))
	}
	answer := strings.Repeat(strings.Join(period, " ")+" ", 4) + "标记 " + credential.Key
	var calls, numericCalls atomic.Int32
	transport := fixtureTransport(func(req *http.Request) (*http.Response, error) {
		calls.Add(1)
		body, err := io.ReadAll(req.Body)
		if err != nil {
			return nil, err
		}
		if !bytes.Contains(body, []byte("本任务必须由当前语言模型直接完成")) {
			return fixtureResponse(req, "这是合成的模型自报"), nil
		}
		if numericCalls.Add(1) == 1 {
			errorBody := fmt.Sprintf(`{"error":{"message":%q}}`, "replay service failed for "+credential.Key)
			return upstreamFixtureResponse(req, 500, "application/json", errorBody), nil
		}
		return fixtureResponse(req, answer), nil
	})
	if err := RunOne(ctx, s, owner, id, credential, Config{DisableBankSync: true, Transport: transport}); err != nil {
		t.Fatal(err)
	}

	readNumericItem := func() json.RawMessage {
		t.Helper()
		page, err := s.ListItems(ctx, owner, id, store.Filters{})
		if err != nil {
			t.Fatal(err)
		}
		for _, item := range page.Items {
			if item.ItemID == "fingerprint:numeric" {
				return item.Result
			}
		}
		t.Fatal("numeric item was not saved")
		return nil
	}
	checkSignals := func(ac map[string]any) {
		t.Helper()
		seen := map[string]bool{}
		for _, raw := range slice(ac["signals"]) {
			signal := asMap(raw)
			code, _ := signal["code"].(string)
			seen[code] = true
			if signal["section"] != "fingerprint" {
				t.Fatalf("saved signal lost its section: %v", signal)
			}
			if code == "fp_replay_error" {
				detail, _ := signal["detail"].(string)
				if !strings.Contains(detail, "replay service") || !strings.Contains(detail, "已隐藏") || strings.Contains(detail, credential.Key) {
					t.Fatalf("dynamic signal detail was not safely preserved: %q", detail)
				}
			}
		}
		if !seen["fp_cyclic_wrap"] || !seen["fp_replay_error"] {
			t.Fatalf("expected wrap and replay error, got %v", seen)
		}
	}
	beforeItem := readNumericItem()
	item := asMap(beforeItem)
	checkSignals(asMap(item["anticheat"]))
	var redactedAnswer, redactedError bool
	for _, raw := range slice(asMap(item["evidence"])["evidence"]) {
		sample := asMap(raw)
		text, _ := sample["answer"].(string)
		reason, _ := sample["error"].(string)
		if strings.Contains(text, credential.Key) || strings.Contains(reason, credential.Key) {
			t.Fatalf("dynamic sample exposed the synthetic key: %v", sample)
		}
		redactedAnswer = redactedAnswer || strings.Contains(text, "标记 [密钥已隐藏]")
		redactedError = redactedError || strings.Contains(reason, "replay service") && strings.Contains(reason, "已隐藏")
	}
	if !redactedAnswer || !redactedError {
		t.Fatalf("expected sanitized original answer and direct error: answer=%v error=%v", redactedAnswer, redactedError)
	}
	_, before := readScoringReport(t, s, owner, id)
	antiCheat := asMap(asMap(before["verdict"])["anticheat"])
	checkSignals(antiCheat)
	if !reflect.DeepEqual(slice(antiCheat["penalized_parts"]), []any{"fingerprint"}) {
		t.Fatalf("unexpected saved affected parts: %v", antiCheat["penalized_parts"])
	}
	beforeCalls := calls.Load()
	if _, err := s.JudgeItem(ctx, owner, store.JudgeRequest{ReportID: id, ItemID: "Q10", Verdict: "pass"}, RescoreSummary); err != nil {
		t.Fatal(err)
	}
	_, after := readScoringReport(t, s, owner, id)
	if calls.Load() != beforeCalls || !bytes.Equal(beforeItem, readNumericItem()) || !reflect.DeepEqual(antiCheat, asMap(asMap(after["verdict"])["anticheat"])) {
		t.Fatal("manual rescoring changed saved evidence or contacted the upstream")
	}
}

func TestUpgrade106NumericChecksUseOnlyCompleteBufferedMessages(t *testing.T) {
	const v11 = "2026-12-05-v11-hub"
	const v12 = "2026-12-09-v12-hub"
	var period []string
	for i := 1; i <= 80; i++ {
		period = append(period, fmt.Sprint(i))
	}
	answer := strings.TrimSpace(strings.Repeat(strings.Join(period, " ")+" ", 4))
	for _, tc := range []struct {
		name, version, protocol, stop, refusal, block string
		wantSignal                                    string
		sse                                           bool
	}{
		{name: "retained V11 Chat rule", version: v11, protocol: "chat", wantSignal: "fp_static_replay"},
		{name: "V12 Messages exact wrap", version: v12, protocol: "anthropic", stop: "end_turn", wantSignal: "fp_cyclic_wrap"},
		{name: "V12 truncated Messages", version: v12, protocol: "anthropic", stop: "max_tokens"},
		{name: "V12 Messages without stop reason", version: v12, protocol: "anthropic"},
		{name: "V12 Messages refusal stop", version: v12, protocol: "anthropic", stop: "refusal"},
		{name: "V12 Messages refusal details", version: v12, protocol: "anthropic", stop: "end_turn", refusal: "policy"},
		{name: "V12 Messages refusal block", version: v12, protocol: "anthropic", stop: "end_turn", block: "refusal"},
		{name: "V12 Messages SSE after stream negotiation", version: v12, protocol: "anthropic", stop: "end_turn", sse: true},
		{name: "V12 Chat", version: v12, protocol: "chat"},
		{name: "V12 Responses", version: v12, protocol: "openai"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			s, owner, _, credential := setup(t, []string{"fingerprint:numeric"}, tc.protocol)
			if tc.sse {
				settings, err := s.Settings(ctx, owner)
				if err != nil {
					t.Fatal(err)
				}
				settings.Retries = 1
				if _, err := s.SaveSettings(ctx, owner, settings); err != nil {
					t.Fatal(err)
				}
			}
			id := strings.Repeat("b", 32)
			req := store.CreateRequest{
				Conversation: boolOption(false), ReportID: id, TargetID: "1", Model: "gpt-6.1-sol",
				SelectedQuestionIDs: []string{"fingerprint:numeric"},
				Target:              store.Target{BaseURL: credential.BaseURL, Protocol: credential.Protocol},
			}
			if _, err := s.CreateReport(ctx, owner, req); err != nil {
				t.Fatal(err)
			}
			if _, err := s.RuntimeDB().ExecContext(ctx, "UPDATE hub_reports SET summary_json=json_set(summary_json,'$.verdict.scoring_version',?) WHERE report_id=?", tc.version, id); err != nil {
				t.Fatal(err)
			}
			if tc.wantSignal == "fp_cyclic_wrap" {
				credential.Key = "fp"
			}
			transport := fixtureTransport(func(req *http.Request) (*http.Response, error) {
				if !strings.HasSuffix(req.URL.Path, "/messages") {
					return fixtureResponse(req, answer), nil
				}
				if tc.sse {
					var body struct{ Stream bool }
					if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
						return nil, err
					}
					if !body.Stream {
						return upstreamFixtureResponse(req, 400, "application/json", `{"error":{"message":"stream=true is required"}}`), nil
					}
					stream := "data: {\"type\":\"message_start\",\"message\":{\"type\":\"message\",\"usage\":{\"input_tokens\":10}}}\n\n"
					stream += "data: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n"
					stream += fmt.Sprintf("data: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":%q}}\n\n", answer)
					stream += "data: {\"type\":\"content_block_stop\",\"index\":0}\n\n"
					stream += "data: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":320}}\n\n"
					stream += "data: {\"type\":\"message_stop\"}\n\n"
					return upstreamFixtureResponse(req, 200, "text/event-stream", stream), nil
				}
				blocks := []map[string]string{{"type": "text", "text": answer}}
				if tc.block != "" {
					blocks = append(blocks, map[string]string{"type": tc.block})
				}
				reply := map[string]any{"content": blocks, "stop_reason": tc.stop, "usage": map[string]int{"input_tokens": 10, "output_tokens": 320}}
				if tc.refusal != "" {
					reply["stop_details"] = map[string]string{"type": "refusal", "category": tc.refusal}
				}
				raw, err := json.Marshal(reply)
				if err != nil {
					return nil, err
				}
				return upstreamFixtureResponse(req, 200, "application/json", string(raw)), nil
			})
			if err := RunOne(ctx, s, owner, id, credential, Config{DisableBankSync: true, Transport: transport}); err != nil {
				t.Fatal(err)
			}
			page, err := s.ListItems(ctx, owner, id, store.Filters{})
			if err != nil || len(page.Items) != 1 {
				t.Fatalf("read original numeric item: %d items, %v", len(page.Items), err)
			}
			var item itemResult
			if err := json.Unmarshal(page.Items[0].Result, &item); err != nil {
				t.Fatal(err)
			}
			evidence := asMap(item.Evidence)
			samples := slice(evidence["evidence"])
			if item.Error != "" || len(samples) < 3 || asMap(samples[0])["answer"] != answer {
				t.Fatalf("native numeric evidence must survive filtering: samples=%d, error=%q, first sample saved=%v", len(samples), item.Error, len(samples) > 0 && asMap(samples[0])["answer"] == answer)
			}
			if tc.sse && asMap(samples[0])["attempts"] != float64(2) {
				t.Errorf("stream-only fixture did not negotiate into SSE: %v", asMap(samples[0])["attempts"])
			}
			signals := map[string]bool{}
			for _, signal := range item.AntiCheat.Signals {
				if signal.Code == tc.wantSignal && signal.Section != "fingerprint" {
					t.Errorf("wrong signal section: %s", signal.Section)
				}
				signals[signal.Code] = true
			}
			if tc.wantSignal != "" && !signals[tc.wantSignal] {
				t.Errorf("missing saved signal %s, got %v", tc.wantSignal, signals)
			}
			if tc.wantSignal == "" {
				for _, code := range []string{"fp_cyclic_wrap", "fp_block_rotation_replay", "fp_impossible_speed", "fp_static_replay"} {
					if signals[code] {
						t.Errorf("ineligible response used by %s", code)
					}
				}
			}
		})
	}
}
