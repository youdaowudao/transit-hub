package engine

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/kiss-kedaya/chanshui/internal/api"
	"github.com/kiss-kedaya/chanshui/internal/hub/store"
)

const (
	upstream99  = "2023b9ea39b9b10f965d32f236d8a8d461164956"
	upstream100 = "360b505a4f4e35473288371e04592206db391d22"
)

func upstreamFixtureResponse(r *http.Request, status int, contentType, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {contentType}}, Body: io.NopCloser(strings.NewReader(body)), Request: r}
}

func TestUpstream100HubProbes(t *testing.T) {
	for _, tc := range []struct {
		name, mode              string
		budget, requestBudget   int
		wantEffort, wantSkipped bool
	}{
		{"bounded JSON thinking tokens", "tokens", 1024, 1024, true, false},
		{"SSE thinking length", "stream", 8192, 4096, true, false},
		{"double cutoff", "cutoff", 1024, 1024, false, true},
		{"low cutoff", "low-cutoff", 1024, 1024, false, true},
		{"high cutoff with minimal increase", "high-cutoff", 1024, 1024, false, true},
		{"total output increase", "total", 1024, 1024, true, false},
		{"unknown output usage", "missing", 1024, 1024, false, true},
		{"flat output", "flat", 1024, 1024, false, false},
	} {
		t.Run(tc.name, withRetryClock(func(t *testing.T) {
			ctx := t.Context()
			s, owner, _, credential := setup(t, []string{"Q2"}, "anthropic")
			settings, _ := s.Settings(ctx, owner)
			settings.MaxOutputTokens = tc.budget
			if _, err := s.SaveSettings(ctx, owner, settings); err != nil {
				t.Fatal(err)
			}
			id := strings.Repeat("b", 32)
			req := store.CreateRequest{ReportID: id, TargetID: "1", Model: "claude-haiku-5-5", SelectedQuestionIDs: []string{"injection", "thinking", "claude_deep"}, Target: store.Target{AccountID: "1", BaseURL: credential.BaseURL, Protocol: credential.Protocol}}
			if _, err := s.CreateReport(ctx, owner, req); err != nil {
				t.Fatal(err)
			}
			mode := tc.mode
			if mode == "cutoff" {
				if _, err := s.RuntimeDB().ExecContext(ctx, "UPDATE hub_reports SET snapshot_json=json_set(snapshot_json,'$.upstreamVersion',?) WHERE report_id=?", upstream99, id); err != nil {
					t.Fatal(err)
				}
			}

			var mu sync.Mutex
			var levels []string
			var prompts []string
			var budgets []float64
			fake := fixtureTransport(func(r *http.Request) (*http.Response, error) {
				prompt, body := requestPrompt(t, r)
				reply := func(status int, raw string) (*http.Response, error) {
					return upstreamFixtureResponse(r, status, "application/json", raw), nil
				}
				switch r.Header.Get("anthropic-beta") {
				case "invalid-beta-flag-9999":
					return reply(400, `{"error":{"message":"See <https://platform.claude.com/docs/en/api> for accepted values"}}`)
				case "effort-2025-11-24":
					config, _ := body["output_config"].(map[string]any)
					level, _ := config["effort"].(string)
					budget, _ := body["max_tokens"].(float64)
					mu.Lock()
					levels = append(levels, level)
					prompts = append(prompts, prompt)
					budgets = append(budgets, budget)
					mu.Unlock()
					output, thinking := 100, 30
					stop := "end_turn"
					if mode == "stream" {
						text := "心"
						if level == "high" {
							text = strings.Repeat("心", 100)
						}
						stream := "data: {\"type\":\"message_start\",\"message\":{\"type\":\"message\",\"usage\":{\"input_tokens\":2}}}\n\n"
						stream += "data: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"thinking\",\"thinking\":\"\"}}\n\n"
						stream += fmt.Sprintf("data: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"thinking_delta\",\"thinking\":%q}}\n\n", text)
						stream += "data: {\"type\":\"content_block_stop\",\"index\":0}\n\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":100}}\n\ndata: {\"type\":\"message_stop\"}\n\n"
						return upstreamFixtureResponse(r, 200, "text/event-stream", stream), nil
					}
					if mode == "tokens" && level == "high" {
						thinking = 60
					}
					if mode == "cutoff" || mode == "low-cutoff" && level == "low" {
						stop = "max_tokens"
						if level == "high" {
							output, thinking = 180, 90
						}
					}
					if mode == "high-cutoff" && level == "high" {
						stop, output = "max_tokens", 101
					}
					if mode == "total" && level == "high" {
						output = 120
					}
					if mode == "missing" && level == "high" {
						return reply(200, `{"content":[{"type":"thinking","thinking":"supplemental evidence only"}],"stop_reason":"end_turn","usage":{"input_tokens":2}}`)
					}
					return reply(200, fmt.Sprintf(`{"content":[{"type":"text","text":"11"}],"stop_reason":%q,"usage":{"input_tokens":2,"output_tokens":%d,"output_tokens_details":{"thinking_tokens":%d}}}`, stop, output, thinking))
				}
				if body["max_tokens"] == float64(0) {
					return reply(200, `{"content":[],"stop_reason":"max_tokens","usage":{"input_tokens":2,"output_tokens":0}}`)
				}
				if system, ok := body["system"].([]any); ok && len(system) > 0 {
					block, _ := system[0].(map[string]any)
					corpus, _ := block["text"].(string)
					if strings.HasPrefix(corpus, "cache threshold probe ") {
						tokens := 4 * strings.Count(corpus, "cache threshold probe")
						usage := map[string]int{"input_tokens": tokens + 11, "output_tokens": 1}
						if tokens >= 512 {
							usage["input_tokens"] = 11
							usage["cache_creation_input_tokens"] = tokens
						}
						raw, _ := json.Marshal(map[string]any{"content": []any{map[string]string{"type": "text", "text": "OK"}}, "stop_reason": "end_turn", "usage": usage})
						return reply(200, string(raw))
					}
				}
				return fixtureResponse(r, "OK"), nil
			})

			cfg := Config{DisableBankSync: true, Transport: fake}
			if err := RunOne(ctx, s, owner, id, credential, cfg); err != nil {
				t.Fatal(err)
			}
			page, err := s.ListItems(ctx, owner, id, store.Filters{})
			if err != nil || len(page.Items) != 3 {
				t.Fatalf("three real probe results must be saved: %v, %v", page, err)
			}
			for _, item := range page.Items {
				var result itemResult
				if err := json.Unmarshal(item.Result, &result); err != nil {
					t.Fatal(err)
				}
				evidence := asMap(result.Evidence)
				switch item.Definition.Kind {
				case "injection":
					if evidence["nominal"] != float64(512) || evidence["threshold"] != float64(512) || evidence["inj"] != float64(0) || result.Judgment.Earned == nil || *result.Judgment.Earned != 10 {
						t.Errorf("Haiku probe saved wrong threshold or score: %+v %+v", evidence, result.Judgment)
					}
				case "thinking":
					for _, name := range []string{"zero_max_tokens", "beta_docs_link"} {
						if got := upstreamSavedCheck(evidence["strictness"], name); got["pass"] != true || got["skipped"] == true {
							t.Errorf("%s result not saved as passed: %+v", name, got)
						}
					}
				case "claude_deep":
					got := upstreamSavedCheck(evidence["checks"], "effort_scaling")
					if got == nil || (got["pass"] == true) != tc.wantEffort || (got["skipped"] == true) != tc.wantSkipped {
						t.Errorf("effort decision not saved correctly: %+v", got)
					}
					if tc.wantSkipped && result.Judgment.Status != "unknown" {
						t.Errorf("insufficient effort evidence must be retryable, got %+v", result.Judgment)
					}
				}
			}
			if len(levels) != 2 || levels[0] != "low" || levels[1] != "high" || budgets[0] != float64(tc.requestBudget) || budgets[1] != float64(tc.requestBudget) || prompts[0] != prompts[1] || !strings.Contains(prompts[0], "ONLY the final integer") {
				t.Errorf("effort did not make two bounded short-answer requests: %v %v %v", levels, budgets, prompts)
			}
			if mode != "cutoff" {
				return
			}
			// A newly received retry uses the current budget, then freezes it in
			// its snapshot. The original protocol and other saved items survive.
			settings, err = s.Settings(ctx, owner)
			if err != nil {
				t.Fatal(err)
			}
			settings.MaxOutputTokens, settings.Protocol = 256, "chat"
			if _, err = s.SaveSettings(ctx, owner, settings); err != nil {
				t.Fatal(err)
			}
			retry := store.RetryRequest{ReportID: id, RetryID: strings.Repeat("c", 32), ItemIDs: []string{"claude_deep"}}
			if _, err = s.RetryReport(ctx, owner, retry); err != nil {
				t.Fatal(err)
			}
			settings, err = s.Settings(ctx, owner)
			if err != nil {
				t.Fatal(err)
			}
			settings.MaxOutputTokens = 512
			if _, err = s.SaveSettings(ctx, owner, settings); err != nil {
				t.Fatal(err)
			}
			if _, err = s.RetryReport(ctx, owner, retry); err != nil {
				t.Fatal(err)
			}
			_, snapshot, err := s.LoadRun(ctx, owner, id)
			if err != nil || snapshot.Settings.Protocol != "anthropic" || snapshot.Settings.MaxOutputTokens != 256 || snapshot.UpstreamVersion != upstream99 {
				t.Fatalf("retry did not retain origin and accepted settings: %+v, %v", snapshot.Settings, err)
			}
			mode = "tokens"
			if err := RunOne(ctx, s, owner, id, credential, cfg); err != nil {
				t.Fatal(err)
			}
			if len(budgets) != 4 || budgets[2] != 256 || budgets[3] != 256 {
				t.Fatalf("retry did not use the saved budget in both requests: %v", budgets)
			}
			after, err := s.ListItems(ctx, owner, id, store.Filters{})
			if err != nil || len(after.Items) != len(page.Items) {
				t.Fatalf("retry changed the report's item list: %v", err)
			}
			for i, item := range after.Items {
				previous := page.Items[i]
				if item.Definition.Kind != "claude_deep" && (item.Attempts != previous.Attempts || string(item.Result) != string(previous.Result)) {
					t.Errorf("unselected item was overwritten: %s", item.ItemID)
				}
			}
		}))
	}
}

func upstreamSavedCheck(list any, name string) map[string]any {
	for _, entry := range slice(list) {
		check := asMap(entry)
		if check["name"] == name {
			return check
		}
	}
	return nil
}

func TestUpstream100SingleAskVersion(t *testing.T) {
	const upstream106 = "5322846049ec9c41f93c42f069223a2b73a85281"
	const upstream110 = "e24ff8b01c1aa16863575766c8fceb5e36c8406e"
	for _, version := range []string{upstream99, upstream100, upstream106, upstream110, "older", ""} {
		t.Run("snapshot "+version, func(t *testing.T) {
			ctx := t.Context()
			s, owner, _, credential := setup(t, []string{"Q2"}, "chat")
			id := strings.Repeat("b", 32)
			credential.Key = "2023"
			if version == upstream100 {
				credential.Key = "360b"
			}
			if version == upstream106 {
				credential.Key = "5322"
			}
			if version == upstream110 {
				credential.Key = "e24f"
			}
			if _, err := s.CreateReport(ctx, owner, store.CreateRequest{ReportID: id, TargetID: "1", Model: "fixture", SingleAsk: &api.SingleAskInput{Prompt: "fixture question"}, Target: store.Target{BaseURL: credential.BaseURL, Protocol: credential.Protocol}}); err != nil {
				t.Fatal(err)
			}
			report, snap, err := s.LoadRun(ctx, owner, id)
			if err != nil {
				t.Fatal(err)
			}
			if snap.UpstreamVersion != upstream110 || asMapValue(report.Summary.Summary)["upstreamVersion"] != upstream110 {
				t.Errorf("new single ask does not carry frozen .110: %s", snap.UpstreamVersion)
			}
			if _, err = s.RuntimeDB().ExecContext(ctx, "UPDATE hub_reports SET snapshot_json=json_set(snapshot_json,'$.upstreamVersion',?),summary_json=json_set(summary_json,'$.upstreamVersion',?) WHERE report_id=?", version, version, id); err != nil {
				t.Fatal(err)
			}
			calls := 0
			cfg := Config{DisableBankSync: true, Transport: fixtureTransport(func(r *http.Request) (*http.Response, error) {
				calls++
				if calls == 1 {
					return upstreamFixtureResponse(r, 503, "application/json", `{"error":{"message":"fixture failure"}}`), nil
				}
				return fixtureResponse(r, "saved"), nil
			})}
			if err = RunOne(ctx, s, owner, id, credential, cfg); err != nil {
				t.Fatal(err)
			}
			report, err = s.Report(ctx, owner, id)
			if err != nil {
				t.Fatal(err)
			}
			retry := store.RetryRequest{ReportID: id, RetryID: strings.Repeat("c", 32), ItemIDs: []string{"custom:" + id}}
			if version != upstream99 && version != upstream100 && version != upstream106 && version != upstream110 {
				if _, err = s.RetryReport(ctx, owner, retry); err == nil || calls != 0 || report.Status != "interrupted" {
					t.Fatalf("unsupported report started or became writable: %s, calls=%d, err=%v", report.Status, calls, err)
				}
				return
			}
			if calls != 1 || report.Status != "partial" || asMapValue(report.Summary.Summary)["upstreamVersion"] != version {
				t.Fatalf("accepted report did not execute or changed origin: %s, calls=%d, %s", report.Status, calls, report.Summary.Summary)
			}
			if _, err = s.RetryReport(ctx, owner, retry); err != nil {
				t.Fatal(err)
			}
			if err = RunOne(ctx, s, owner, id, credential, cfg); err != nil {
				t.Fatal(err)
			}
			report, _, err = s.LoadRun(ctx, owner, id)
			summary := asMapValue(report.Summary.Summary)
			if err != nil || calls != 2 || report.Status != "done" || summary["upstreamVersion"] != version || summary["totalScore"] != nil || asMap(summary["usage"])["requests"] != float64(2) {
				t.Fatalf("same-record retry lost origin/usage or regraded one answer: %+v calls=%d err=%v", summary, calls, err)
			}
		})
	}
}

func TestUpstream100HubStrictEvidencePreservesPublicIdentityAndSafeErrors(t *testing.T) {
	for _, tc := range []struct {
		name, key, response string
		status              int
		pass                bool
	}{
		{"empty success", "max", `{"content":[],"stop_reason":"max_tokens"}`, 200, true},
		{"nonempty", "max", `{"content":[{"type":"text","text":"max_from_upstream"}],"stop_reason":"max_tokens"}`, 200, false},
		{"legacy rejection", "max", `{"error":{"message":"legacy rejection"}}`, 400, true},
		{"readable rejection", "max", "Upstream policy rejected max output.", 401, false},
		{"escaped error type", "max", `{"type":"\u0065rror","content":[],"stop_reason":"max_tokens"}`, 200, false},
		{"escaped error", `fixture-"route\token`, "", 401, false},
		{"escaped V13 error envelope", `fixture-"protocol/<&>\token🐈`, "", 200, false},
	} {
		t.Run(tc.name, withRetryClock(func(t *testing.T) {
			ctx := t.Context()
			s, owner, _, credential := setup(t, []string{"Q2"}, "anthropic")
			credential.Key = tc.key
			id := strings.Repeat("b", 32)
			req := store.CreateRequest{ReportID: id, TargetID: "1", Model: "claude-haiku-5-5", SelectedQuestionIDs: []string{"thinking"}, Target: store.Target{AccountID: "1", BaseURL: credential.BaseURL, Protocol: credential.Protocol}}
			if _, err := s.CreateReport(ctx, owner, req); err != nil {
				t.Fatal(err)
			}
			encoded, _ := json.Marshal(tc.key)
			escapedKey := string(encoded[1 : len(encoded)-1])
			quotedKey := fmt.Sprintf("%q", tc.key)
			escapedWithoutHTML := quotedKey[1 : len(quotedKey)-1]
			alternateEscaped := strings.NewReplacer("fixture", `\u0066ixture`, "/", `\/`, "🐈", `\ud83d\udc08`).Replace(escapedKey)
			fake := fixtureTransport(func(r *http.Request) (*http.Response, error) {
				_, body := requestPrompt(t, r)
				status, raw := 400, `{"error":{"message":"isolated rejection"}}`
				switch {
				case r.Header.Get("anthropic-beta") == "invalid-beta-flag-9999":
					raw = `{"error":{"message":"Consult https://docs.claude.com"}}`
					if tc.name == "escaped error" {
						raw = `{"debug":` + string(encoded) + `}`
					}
				case body["max_tokens"] == float64(0):
					status, raw = tc.status, tc.response
					if tc.name == "escaped error" {
						message, _ := json.Marshal(map[string]string{"message": "fixture rejection " + tc.key, "debug": tc.key})
						raw = string(message)
					}
					if tc.name == "escaped V13 error envelope" {
						message, _ := json.Marshal(map[string]any{
							"type": "error", "error": map[string]string{"type": "authentication_error", "message": "fixture authentication failed " + tc.key + " " + escapedKey + " " + escapedWithoutHTML + " " + alternateEscaped},
						})
						raw = string(message)
					}
				case body["max_tokens"] == nil && tc.name == "escaped error":
					status, raw = 401, `{"debug":`+string(encoded)+`}`
				case body["max_tokens"] != nil && r.Header.Get("anthropic-beta") == "":
					return fixtureResponse(r, "OK"), nil
				}
				return upstreamFixtureResponse(r, status, "application/json", raw), nil
			})
			if err := RunOne(ctx, s, owner, id, credential, Config{DisableBankSync: true, Transport: fake}); err != nil {
				t.Fatal(err)
			}
			page, err := s.ListItems(ctx, owner, id, store.Filters{})
			if err != nil || len(page.Items) != 1 {
				t.Fatalf("thinking result not saved: %v", err)
			}
			var storedSummary string
			if err := s.RuntimeDB().QueryRowContext(ctx, "SELECT summary_json FROM hub_reports WHERE report_id=?", id).Scan(&storedSummary); err != nil {
				t.Fatal(err)
			}
			summary := asMapValue(json.RawMessage(storedSummary))
			if asMap(summary["verdict"])["thinking"] != nil {
				t.Error("summary duplicated the original probe response")
			}
			protocolScored := false
			for _, part := range slice(summary["parts"]) {
				data := asMap(part)
				if data["key"] == "strictness" && data["applicable"] == true {
					protocolScored = true
				}
			}
			if !protocolScored {
				t.Error("summary omitted protocol scoring")
			}
			if tc.name == "escaped error" || tc.name == "escaped V13 error envelope" {
				doubleEncoded, _ := json.Marshal(escapedKey)
				doubleEscapedKey := string(doubleEncoded[1 : len(doubleEncoded)-1])
				for _, raw := range []string{string(page.Items[0].Result), storedSummary} {
					if strings.Contains(raw, escapedKey) || strings.Contains(raw, doubleEscapedKey) || strings.Contains(raw, tc.key) || strings.Contains(raw, `"debug"`) {
						t.Error("persisted report exposed raw or reversibly escaped data")
					}
				}
				names := []string{"zero_max_tokens"}
				if tc.name == "escaped error" {
					names = append(names, "beta_docs_link", "missing_max_tokens")
				}
				for _, name := range names {
					check := upstreamSavedCheck(asMap(asMapValue(page.Items[0].Result)["evidence"])["strictness"], name)
					detail, _ := check["detail"].(string)
					if detail == "" || strings.Contains(detail, tc.key) || strings.Contains(detail, escapedKey) ||
						strings.Contains(detail, escapedWithoutHTML) || strings.Contains(detail, alternateEscaped) || strings.Contains(detail, `"debug"`) {
						t.Errorf("saved diagnostic for %s is missing or unsafe", name)
					}
				}
			}
			item := asMapValue(page.Items[0].Result)
			check := upstreamSavedCheck(asMap(item["evidence"])["strictness"], "zero_max_tokens")
			if check["title"] != "max_tokens=0" || check["status"] != float64(tc.status) || check["pass"] != tc.pass {
				t.Error("fixed check identity or saved result was changed by redaction")
			}
			if tc.name == "readable rejection" && !strings.Contains(fmt.Sprint(check["detail"]), "Upstream policy rejected [密钥已隐藏] output.") {
				t.Error("persisted rejection lost the upstream's readable cause")
			}
			if tc.name == "escaped error type" && check["skipped"] != true {
				t.Error("persisted zero-output check missed the escaped error envelope")
			}
			if tc.name == "escaped V13 error envelope" &&
				(check["skipped"] != true || !strings.Contains(fmt.Sprint(check["detail"]), "fixture authentication failed")) {
				t.Error("persisted error envelope lost its unresolved state or readable cause")
			}
		}))
	}
}
