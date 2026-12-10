package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"time"

	"github.com/kiss-kedaya/chanshui/internal/api"
	"github.com/kiss-kedaya/chanshui/internal/gateway"
	"github.com/kiss-kedaya/chanshui/internal/hub/store"
)

// Primary-agent acceptance: exercise the public full-report path with one
// worker and an in-memory HTTP substitute. No sockets or real models are used.
func TestFullAbsorbPrimaryAllFamiliesPersistNewKindsAndConserveAttempts(t *testing.T) {
	fixtures := struct {
		Reports []store.Report               `json:"reports"`
		Items   map[string][]store.Item      `json:"items"`
		Images  map[string]map[string][]byte `json:"images"`
	}{Items: map[string][]store.Item{}, Images: map[string]map[string][]byte{}}
	cases := []struct {
		name, model, baseURL string
		selected             []string
		blocked              bool
	}{
		{name: "Claude全选", model: "claude-opus-4-6"},
		{name: "DeepSeek全选", model: "deepseek-v4"},
		{name: "Kimi全选", model: "kimi-k3"},
		{name: "未选缓存的连续对话", model: "gpt-6.2-sol", selected: []string{"Q2", "Q3"}},
		{name: "全选含预存知识项的名单", model: "gpt-6.2-sol", baseURL: "https://sub.jaaak.cc", blocked: true},
	}
	for index, tc := range cases {
		model := tc.model
		t.Run(tc.name, func(t *testing.T) {
			s, err := store.Open(":memory:")
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			owner := store.Owner{UserID: "primary-fixture", WorkspaceID: "primary-fixture"}
			settings, err := s.Settings(t.Context(), owner)
			if err != nil {
				t.Fatal(err)
			}
			settings.Concurrency = 1
			settings.Retries = 0
			if _, err = s.SaveSettings(t.Context(), owner, settings); err != nil {
				t.Fatal(err)
			}
			id := fmt.Sprintf("%032x", index+100)
			credential := Credential{BaseURL: "https://fixture.invalid", Key: "synthetic-acceptance", Protocol: "anthropic", AnthropicAuth: "bearer"}
			if tc.baseURL != "" {
				credential.BaseURL = tc.baseURL
			}
			if model != "claude-opus-4-6" {
				credential.Protocol = "chat"
			}
			req := store.CreateRequest{ReportID: id, TargetID: "991001", Model: model, SelectedQuestionIDs: tc.selected, Target: store.Target{AccountID: "991001", AccountName: "隔离验收账号", GroupName: "新版模型检测隔离验收组", BaseURL: credential.BaseURL, Protocol: credential.Protocol}}
			if _, err = s.CreateReport(t.Context(), owner, req); err != nil {
				t.Fatal(err)
			}
			_, snapshot, err := s.LoadRun(t.Context(), owner, id)
			if err != nil {
				t.Fatal(err)
			}
			questionPrompts := map[string]bool{}
			for _, question := range snapshot.Questions {
				if question.Definition.Kind == "iq" {
					questionPrompts[question.Prompt] = true
				}
			}
			var markedQuestions atomic.Int32

			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			var calls atomic.Int32
			transport := fixtureTransport(func(request *http.Request) (*http.Response, error) {
				calls.Add(1)
				if err := request.Context().Err(); err != nil {
					return nil, err
				}
				if model == "claude-opus-4-6" && request.Body != nil {
					raw, readErr := io.ReadAll(request.Body)
					if readErr != nil {
						t.Fatal(readErr)
					}
					request.Body = io.NopCloser(bytes.NewReader(raw))
					var wire map[string]any
					if json.Unmarshal(raw, &wire) == nil {
						messages, _ := wire["messages"].([]any)
						for i := len(messages) - 1; i >= 0; i-- {
							message, _ := messages[i].(map[string]any)
							if message["role"] != "user" {
								continue
							}
							text, marked := "", false
							switch content := message["content"].(type) {
							case string:
								text = content
							case []any:
								for _, blockRaw := range content {
									block, _ := blockRaw.(map[string]any)
									if block["type"] == "text" {
										part, _ := block["text"].(string)
										text += part
										if block["cache_control"] != nil {
											marked = true
										}
									}
								}
							}
							if questionPrompts[text] {
								markedQuestions.Add(1)
								if !marked {
									t.Errorf("Claude连续推理请求缺少本轮cache_control断点：路径%s", request.URL.Path)
								}
							}
							break
						}
					}
				}

				return fixtureResponse(request, "隔离响应：本测试没有调用真实模型。"), nil
			})
			if err = RunOne(ctx, s, owner, id, credential, Config{DisableBankSync: true, Transport: transport}); err != nil {
				t.Fatal(err)
			}
			if ctx.Err() != nil {
				t.Fatal("单worker执行出现依赖死锁或未能及时结束", ctx.Err())
			}
			report, err := s.Report(t.Context(), owner, id)
			if err != nil {
				t.Fatal(err)
			}
			if report.Status != "done" && report.Status != "partial" {
				t.Fatalf("完整执行没有保存终态：%s", report.Status)
			}
			var items []store.Item
			cursor := ""
			for {
				page, err := s.ListItems(t.Context(), owner, id, store.Filters{Cursor: cursor, Limit: 5})
				if err != nil {
					t.Fatal(err)
				}
				items = append(items, page.Items...)
				if page.NextCursor == "" {
					break
				}
				cursor = page.NextCursor
			}
			seen := map[string]bool{}
			attempts := 0
			unknown := false
			physicalTurns := map[string]bool{}
			for _, item := range items {
				seen[item.Definition.Kind] = true
				attempts += item.Attempts
				if item.Status == "queued" || item.Status == "running" {
					t.Errorf("执行结束留下未处理项目 %s/%s", item.ItemID, item.Status)
				}
				var result map[string]any
				if err := json.Unmarshal(item.Result, &result); err != nil {
					t.Fatal(err)
				}
				if judgment, ok := result["judgment"].(map[string]any); ok && judgment["status"] == "unknown" && item.Definition.Kind != "knowledge" && item.Definition.Kind != "token_inflation" && item.Definition.Kind != "fingerprint_behavior" {
					unknown = true
				}
				if item.Definition.Kind == "iq" {
					evidence, _ := result["evidence"].(map[string]any)
					turns, _ := evidence["conversation_turns"].([]any)
					for _, raw := range turns {
						turn, _ := raw.(map[string]any)
						key := fmt.Sprintf("%v:%v", turn["run_id"], turn["index"])
						if physicalTurns[key] {
							t.Errorf("同一对话轮次被多个推理项目重复保存：%s", key)
						}
						physicalTurns[key] = true
					}
				}

				if strings.Contains(string(item.Result), credential.Key) {
					t.Errorf("合成凭据写进了结果 %s", item.ItemID)
				}
			}
			if tc.selected == nil {
				for _, kind := range []string{"claude_deep", "cache_force", "token_inflation", "deepseek_official", "kimi_kvv"} {
					if !seen[kind] {
						t.Errorf("新板块没有沿默认选择创建并保存：%s", kind)
					}
				}
			}
			if tc.blocked && (calls.Load() != 0 || report.Status != "done") {
				t.Errorf("全选名单必须0请求且结束，实际%d/%s", calls.Load(), report.Status)
			}
			if tc.selected != nil && seen["cache"] {
				t.Error("显式未选缓存时创建了缓存项目")
			}
			if attempts != int(calls.Load()) {
				t.Errorf("实际请求%d与逐项持久化尝试%d不一致", calls.Load(), attempts)
			}
			var summary map[string]any
			if err := json.Unmarshal(report.Summary.Summary, &summary); err != nil {
				t.Fatal(err)
			}
			verdict, _ := summary["verdict"].(map[string]any)
			if verdict["scoring_version"] != api.HubScoringVersionV14 {
				t.Errorf("新报告未使用本轮评分版本：%v", verdict["scoring_version"])
			}
			if tc.blocked && summary["totalScore"] != float64(0) {
				t.Errorf("名单政策总分必须为0，实际%v", summary["totalScore"])
			}
			if tc.selected != nil {
				conversation, _ := verdict["conversation"].(map[string]any)
				rounds, _ := conversation["rounds"].(float64)
				if rounds < 3 {
					t.Errorf("未选缓存时丢失连续对话证据：%v", conversation)
				}
			}
			if model == "claude-opus-4-6" && markedQuestions.Load() == 0 {
				t.Error("没有捕获到实际Claude推理对话请求，缓存断点检查没有覆盖到请求")
			}
			if len(physicalTurns) > 0 {
				conversation, _ := verdict["conversation"].(map[string]any)
				if conversation["rounds"] != float64(len(physicalTurns)) {
					t.Errorf("summary对话轮数%v重复计入了缓存副本；逐题实际唯一轮次为%d", conversation["rounds"], len(physicalTurns))
				}
				for _, field := range []string{"hits", "drops"} {
					if _, ok := conversation[field].(float64); !ok {
						t.Errorf("对话摘要缺少实际%s计数", field)
					}
				}
				status, _ := conversation["status"].(string)
				if status != "pass" && status != "mismatch" && status != "unknown" {
					t.Errorf("对话摘要缺少明确状态：%v", conversation["status"])
				}
				if _, ok := conversation["pass"]; !ok {
					t.Error("对话摘要没有保存通过/不通过/未知值")
				}
			}

			usage, _ := verdict["usage"].(map[string]any)
			if usage["requests"] != float64(calls.Load()) {
				t.Errorf("实测用量请求数%v与实际发出%d不一致", usage["requests"], calls.Load())
			}
			known, _ := usage["known_requests"].(float64)
			if known > float64(calls.Load()) {
				t.Error("完整已知请求数超过实际请求数")
			}
			if _, numeric := summary["totalScore"].(float64); unknown && !numeric {
				t.Errorf("正常结束且有适用计分项目应保留本次实际分数：%v", summary["totalScore"])
			}
			fixtures.Reports = append(fixtures.Reports, report)
			fixtures.Items[id] = items
			fixtures.Images[id] = map[string][]byte{}
			for _, item := range items {
				if item.ImageAvailable {
					image, err := s.Image(t.Context(), owner, id, item.ItemID)
					if err != nil {
						t.Fatal(err)
					}
					fixtures.Images[id][item.ItemID] = image
				}
			}
		})
	}
	if target := os.Getenv("TRANSITHUB_CHANSHUI_BROWSER_FIXTURE_OUT"); target != "" {
		data, err := json.MarshalIndent(fixtures, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(target, append(data, '\n'), 0600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestFullAbsorbPrimaryRawNeverAcceptsOversizedOrInterruptedBodies(t *testing.T) {
	for _, protocol := range []string{"messages", "chat"} {
		for _, failure := range []string{"oversized", "read-error"} {
			t.Run(protocol+"/"+failure, func(t *testing.T) {
				prefix := `{"content":[{"type":"text","text":"完整答案"}],"usage":{"input_tokens":3,"output_tokens":4,"cache_read_input_tokens":0,"cache_creation_input_tokens":0},"stop_reason":"end_turn"}`
				if protocol == "chat" {
					prefix = `{"choices":[{"message":{"content":"完整答案"},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":4}}`
				}
				var responseBody io.Reader = strings.NewReader(prefix + strings.Repeat(" ", MaxResponseBytes+1))
				if failure == "read-error" {
					responseBody = io.MultiReader(strings.NewReader(prefix), iotest.ErrReader(io.ErrUnexpectedEOF))
				}
				transport, base := NewTransport(1, 16, false, fixtureTransport(func(request *http.Request) (*http.Response, error) {
					return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(responseBody), Request: request}, nil
				}))
				defer base.CloseIdleConnections()
				tracker := &gateway.UsageTracker{}
				client := gateway.Client{BaseURL: "https://fixture.invalid", Key: "synthetic-acceptance", AnthropicAuth: "bearer", HTTP: &http.Client{Transport: transport}, Usage: tracker}
				var callErr error
				detail := ""
				if protocol == "messages" {
					result, err := client.PostMessagesRaw(t.Context(), map[string]any{"model": "claude-opus-4-6", "max_tokens": 8}, "", 1)
					callErr, detail = err, result.Err
				} else {
					result, err := client.PostChatRaw(t.Context(), "/chat/completions", map[string]any{"model": "deepseek-v4", "max_tokens": 8}, 1)
					callErr, detail = err, result.Err
				}
				if callErr == nil && detail == "" {
					t.Errorf("%s的%s响应被当作完整HTTP200，必须保留读取中断或8MiB超限原因", protocol, failure)
				}
				if tracker.Snapshot().KnownRequests != 0 {
					t.Error("截断或中断的原始响应被计为完整已知用量")
				}
			})
		}
	}
}

func TestFullAbsorbPrimaryRawChatPreservesValidBodyBelowEightMiB(t *testing.T) {
	payload, err := json.Marshal(map[string]any{"choices": []any{map[string]any{"message": map[string]any{"content": strings.Repeat("x", 5<<20)}, "finish_reason": "stop"}}, "usage": map[string]int{"prompt_tokens": 3, "completion_tokens": 4}})
	if err != nil {
		t.Fatal(err)
	}
	transport, base := NewTransport(1, 16, false, fixtureTransport(func(request *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(bytes.NewReader(payload)), Request: request}, nil
	}))
	defer base.CloseIdleConnections()
	client := gateway.Client{BaseURL: "https://fixture.invalid", HTTP: &http.Client{Transport: transport}}
	result, err := client.PostChatRaw(t.Context(), "/chat/completions", map[string]any{"model": "deepseek-v4"}, 1)
	if err != nil || result.Err != "" {
		t.Fatalf("8MiB以内的完整原始响应不应被丢弃：%v/%s", err, result.Err)
	}
	if !bytes.Equal(result.Body, payload) {
		t.Fatalf("完整5MiB响应被截为%d字节，原%d字节", len(result.Body), len(payload))
	}
}

func TestFullAbsorbPrimaryAuthenticationPreflightStopsParallelProbes(t *testing.T) {
	for _, tc := range []struct {
		name, protocol, body, reason string
		status                       int
	}{
		{"native 401", "chat", `{"error":{"code":"invalid_api_key","message":"Authentication failed, fixture preflight response"}}`, "Authentication failed", http.StatusUnauthorized},
		{"wrapped 200 rejection", "chat", `{"error":{"message":"Authentication failed, fixture preflight response"}}`, "Authentication failed", http.StatusOK},
		{"Messages top-level model rejection", "anthropic", `{"type":"error","code":"model_not_found","message":"Selected model is not available"}`, "Selected model is not available", http.StatusOK},
		{"Messages 404 with model code only", "anthropic", `{"code":"model_not_found"}`, "model_not_found", http.StatusNotFound},
		{"Messages 404 with detail only", "anthropic", `{"detail":"model not found"}`, "model not found", http.StatusNotFound},
		{"Chat 404 with detail only", "chat", `{"detail":"model not found"}`, "model not found", http.StatusNotFound},
		{"Messages 404 with authentication detail", "anthropic", `{"detail":"invalid api key"}`, "invalid api key", http.StatusNotFound},
		{"Chat 404 with authentication detail", "chat", `{"detail":"invalid api key"}`, "invalid api key", http.StatusNotFound},
		{"Messages 200 with model code only", "anthropic", `{"code":"model_not_found"}`, "model_not_found", http.StatusOK},
		{"Messages 200 with null data and model code", "anthropic", `{"code":"model_not_found","data":null}`, "model_not_found", http.StatusOK},
		{"Messages 200 with request metadata and model code", "anthropic", `{"code":"model_not_found","data":{"request_id":"r1","model":"fixture"}}`, "model_not_found", http.StatusOK},
		{"Messages 200 with a diagnostic wrapper and model code", "anthropic", `{"code":"model_not_found","data":{"message":"model not found"}}`, "model_not_found", http.StatusOK},
		{"Messages 200 with unrelated token count and model code", "anthropic", `{"code":"model_not_found","input_tokens":5}`, "model_not_found", http.StatusOK},
		{"Chat 200 with a diagnostic wrapper and model code", "chat", `{"code":"model_not_found","data":{"message":"model not found"}}`, "model_not_found", http.StatusOK},
		{"Chat 200 with unrelated Messages content and model code", "chat", `{"code":"model_not_found","content":[{"type":"text","text":"wrong protocol"}]}`, "model_not_found", http.StatusOK},
		{"Chat 200 with model access code only", "chat", `{"code":"model_access_denied"}`, "model_access_denied", http.StatusOK},
		{"Messages 404 with an official model parameter error", "anthropic", `{"type":"error","error":{"type":"not_found_error","message":"model: fixture"}}`, "model: fixture", http.StatusNotFound},
		{"Messages 400 with permanent model rejection", "anthropic", `{"error":{"code":"model_not_found"}}`, "model_not_found", http.StatusBadRequest},
		{"Messages 503 wrapping confirmed credentials rejection", "anthropic", `{"error":{"code":"invalid_api_key","message":"Authentication failed"}}`, "Authentication failed", http.StatusServiceUnavailable},
		{"Messages 503 returns a plain credentials rejection", "anthropic", "invalid api key", "invalid api key", http.StatusServiceUnavailable},
		{"Chat 429 wrapping confirmed model rejection", "chat", `{"error":{"code":"model_not_found","message":"Selected model is not available"}}`, "Selected model is not available", http.StatusTooManyRequests},
		{"Messages 200 with authentication rejection after long details", "anthropic", `{"error":{"type":"invalid_request_error","message":"` + strings.Repeat("长诊断", 450) + ` invalid api key"}}`, "invalid api key", http.StatusOK},
		{"Chat 200 with authentication rejection after long details", "chat", `{"error":{"type":"invalid_request_error","message":"` + strings.Repeat("长诊断", 450) + ` invalid api key"}}`, "invalid api key", http.StatusOK},
		{"Chat 200 with empty choices and model code", "chat", `{"code":"model_not_found","choices":[],"usage":{"prompt_tokens":1}}`, "model_not_found", http.StatusOK},
		{"Messages 404 plain model rejection", "anthropic", "model not found", "model not found", http.StatusNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			testFullAbsorbAuthenticationPreflight(t, tc.protocol, tc.body, tc.reason, tc.status)
		})
	}
}

func testFullAbsorbAuthenticationPreflight(t *testing.T, protocol, body, reason string, status int) {
	t.Helper()
	s, owner, id, credential := setupReport(t, []string{"Q2", "tools"}, protocol, func(s *store.Store, owner store.Owner) {
		settings, err := s.Settings(t.Context(), owner)
		if err != nil {
			t.Fatal(err)
		}
		settings.Concurrency = 4
		settings.Retries = 1
		if _, err := s.SaveSettings(t.Context(), owner, settings); err != nil {
			t.Fatal(err)
		}
	})
	var calls atomic.Int32
	transport := fixtureTransport(func(request *http.Request) (*http.Response, error) {
		calls.Add(1)
		return upstreamFixtureResponse(request, status, "application/json", body), nil
	})
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	runErr := RunOne(ctx, s, owner, id, credential, Config{DisableBankSync: true, Transport: transport})
	if ctx.Err() != nil {
		t.Fatal("认证预检没有及时终止后续探针", ctx.Err())
	}
	if calls.Load() != 1 {
		t.Errorf("认证预检失败后其他并行探针仍发出了请求：%d", calls.Load())
	}
	report, err := s.Report(t.Context(), owner, id)
	if err != nil {
		t.Fatal(err)
	}
	if report.Status != "partial" && report.Status != "interrupted" && report.Status != "cancelled" {
		t.Errorf("认证失败未保存可结束的报告：status=%s runErr=%v", report.Status, runErr)
	}
	items, err := s.ListItems(t.Context(), owner, id, store.Filters{})
	if err != nil {
		t.Fatal(err)
	}
	attempts, causeSaved := 0, false
	for _, item := range items.Items {
		attempts += item.Attempts
		causeSaved = causeSaved || bytes.Contains(item.Result, []byte(reason))
		if item.Status == "queued" || item.Status == "running" {
			t.Errorf("认证拒绝后留下未结束项目：%s/%s", item.ItemID, item.Status)
		}
		if bytes.Contains(item.Result, []byte(credential.Key)) {
			t.Error("预检错误记录保存了合成凭据")
		}
	}
	if attempts != 1 || !causeSaved {
		t.Errorf("预检请求归属或直接原因未保存：attempts=%d cause=%v runErr=%v", attempts, causeSaved, runErr)
	}
}

func TestFullAbsorbPrimaryRateLimitedSpecialsNeverDisappearBehindPerfectIQ(t *testing.T) {
	for _, tc := range []struct {
		kind, model, protocol string
		parts                 []string
	}{
		{"thinking", "claude-opus-4-6", "anthropic", []string{"thinking", "strictness"}},
		{"claude_deep", "claude-opus-4-6", "anthropic", []string{"deep"}},
		{"cache_force", "claude-opus-4-6", "anthropic", []string{"forcecache"}},
		{"deepseek_official", "deepseek-v4", "chat", []string{"deepseek_official"}},
		{"kimi_kvv", "kimi-k3", "chat", []string{"kimi_kvv"}},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			s, err := store.Open(":memory:")
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			owner := store.Owner{UserID: "rate-fixture", WorkspaceID: "rate-fixture"}
			settings, err := s.Settings(t.Context(), owner)
			if err != nil {
				t.Fatal(err)
			}
			settings.Protocol, settings.Concurrency, settings.Retries = tc.protocol, 1, 0
			if _, err := s.SaveSettings(t.Context(), owner, settings); err != nil {
				t.Fatal(err)
			}
			id := strings.Repeat("d", 32)
			credential := Credential{BaseURL: "https://fixture.invalid", Key: "synthetic-rate-fixture", Protocol: tc.protocol, AnthropicAuth: "bearer"}
			if _, err := s.CreateReport(t.Context(), owner, store.CreateRequest{ReportID: id, TargetID: "1", Model: tc.model, SelectedQuestionIDs: []string{"Q2", tc.kind}, Target: store.Target{AccountID: "1", BaseURL: credential.BaseURL, Protocol: credential.Protocol}}); err != nil {
				t.Fatal(err)
			}
			_, snapshot, err := s.LoadRun(t.Context(), owner, id)
			if err != nil {
				t.Fatal(err)
			}
			answer := ""
			for _, q := range snapshot.Questions {
				if q.Definition.ID == "Q2" {
					answer = q.Expected
				}
			}
			if answer == "" {
				t.Fatal("推理正向对照缺少实际参考答案")
			}
			var specialCalls atomic.Int32
			transport := fixtureTransport(func(request *http.Request) (*http.Response, error) {
				item, _ := request.Context().Value(itemAttemptContextKey{}).(*itemAttempts)
				if item == nil {
					return nil, fmt.Errorf("隔离请求没有题目归属")
				}
				if item.ID == "Q2" {
					return fixtureResponse(request, "最终答案: "+answer), nil
				}
				specialCalls.Add(1)
				return &http.Response{StatusCode: http.StatusTooManyRequests, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"error":{"message":"fixture-rate-limited: 本专项暂时限流，请稍后补测"}}`)), Request: request}, nil
			})
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			if err := RunOne(ctx, s, owner, id, credential, Config{DisableBankSync: true, Transport: transport}); err != nil {
				t.Fatal(err)
			}
			if ctx.Err() != nil || specialCalls.Load() == 0 {
				t.Fatalf("专项没有实际执行或没有及时结束：calls=%d err=%v", specialCalls.Load(), ctx.Err())
			}
			report, err := s.Report(t.Context(), owner, id)
			if err != nil {
				t.Fatal(err)
			}
			var summary map[string]any
			if err := json.Unmarshal(report.Summary.Summary, &summary); err != nil {
				t.Fatal(err)
			}
			if summary["iqScore"] != float64(100) {
				t.Fatalf("推理正向对照没有满分，不能证明专项分母保护：%v", summary["iqScore"])
			}
			total, _ := summary["total"].(map[string]any)
			score, numeric := summary["totalScore"].(float64)
			if report.Status != "partial" || !numeric || score >= 100 || total["score"] != score || total["complete"] != false {
				t.Errorf("限流专项消失后留下假满分或假完整结果：%s/%v/%v", report.Status, summary["totalScore"], total["score"])
			}
			parts, _ := total["parts"].([]any)
			for _, key := range tc.parts {
				found := false
				for _, raw := range parts {
					part, _ := raw.(map[string]any)
					if part["key"] == key {
						found = true
						// The valid Q2 response is reused as the thought seed;
						// its absence of thought/signature is measured zero.
						// Only the independent protocol requests failed.
						wantKnown := key == "thinking"
						if part["applicable"] != true || part["known"] != wantKnown || part["points"] != float64(0) {
							t.Errorf("限流专项保留原权重及真实独立证据状态：%s/%v", key, part)
						}
					}
				}
				if !found {
					t.Errorf("已选专项从分母和得分条中消失：%s", key)
				}
			}
		})
	}
}
