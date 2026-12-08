package chanshui

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"transithub/backend/internal/config"
	"transithub/backend/internal/modules/connection_health"
	"transithub/backend/internal/modules/upstream"
)

type actualServiceTargets struct {
	audit connection_health.AuditContext
}

func (f actualServiceTargets) ListAuditTargets(context.Context, string) ([]connection_health.AuditTarget, error) {
	return []connection_health.AuditTarget{{TargetID: f.audit.TargetID, AccountName: f.audit.AccountName}}, nil
}
func (f actualServiceTargets) ResolveAuditContext(context.Context, string, string, string, bool) (connection_health.AuditContext, error) {
	return f.audit, nil
}

type rejectFirstServiceRun struct {
	*Runner
	starts atomic.Int32
}

const isolatedStartRefusal = "隔离夹具明确拒绝首次启动；本次尚未发送检测请求"

func (r *rejectFirstServiceRun) Start(ctx context.Context, env Envelope, cred Credential, memoryMiB, seconds int) (*Job, error) {
	if r.starts.Add(1) == 1 {
		return nil, problem(503, "startup", isolatedStartRefusal)
	}
	return r.Runner.Start(ctx, env, cred, memoryMiB, seconds)
}

func TestChanshuiActualServiceRecoversRejectedRunAndRetriesOriginalReport(t *testing.T) {
	if os.Getenv("TRANSITHUB_CHANSHUI_RESOURCE_TEST") != "1" {
		t.Skip("explicit actual Service/Runner/CLI recovery only")
	}
	root, err := filepath.Abs("../../../..")
	if err != nil {
		t.Fatal(err)
	}
	binary := filepath.Join(root, "chanshui/.artifacts/bin/transithub-chanshui")
	if staged := os.Getenv("TRANSITHUB_CHANSHUI_BATCH_STAGED_BINARY"); staged != "" {
		if !within(filepath.Join(root, ".cache"), staged) {
			t.Fatal("staged CLI must be inside this worktree's .cache")
		}
		binary = staged
	}
	dir := actualResourceDataDir(t, root, "chanshui-service-recovery-")
	conn := actualSlice(t)
	assertActualEmpty(t, conn)
	const key = "isolated-start-recovery-fixture-key"
	type question struct {
		ID       string          `json:"itemId"`
		Prompt   string          `json:"prompt"`
		Expected string          `json:"expected"`
		Status   string          `json:"status"`
		Attempts int             `json:"attempts"`
		Result   json.RawMessage `json:"result"`
	}
	var upstreamMu sync.Mutex
	var upstreamCalls []string
	byPrompt := map[string]question{}
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var body struct {
			Messages []struct{ Role, Content string } `json:"messages"`
			Stream   bool                             `json:"stream"`
		}
		upstreamMu.Lock()
		defer upstreamMu.Unlock()
		if req.Method != http.MethodPost || req.URL.Path != "/v1/chat/completions" || req.Header.Get("Authorization") != "Bearer "+key ||
			json.NewDecoder(req.Body).Decode(&body) != nil || !body.Stream || len(body.Messages) != 2 ||
			body.Messages[0].Role != "system" || body.Messages[0].Content == "" || body.Messages[1].Role != "user" {
			upstreamCalls = append(upstreamCalls, "unexpected request")
			http.Error(w, "isolated fixture: unexpected request shape", http.StatusBadRequest)
			return
		}
		q, ok := byPrompt[body.Messages[1].Content]
		if !ok {
			upstreamCalls = append(upstreamCalls, "unexpected question")
			http.Error(w, "isolated fixture: question outside the frozen report", http.StatusBadRequest)
			return
		}
		upstreamCalls = append(upstreamCalls, q.ID)
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, `data: {"choices":[{"delta":{"content":%q},"finish_reason":null}]}

data: {"choices":[{"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":5}}

data: [DONE]

`, "最终答案: "+q.Expected)
	}))
	t.Cleanup(up.Close)
	owner := Owner{UserID: "service-recovery-fixture", WorkspaceID: "workspace-a"}
	audit := connection_health.AuditContext{
		WorkspaceID: owner.WorkspaceID, TargetID: "fixture-account", AccountID: "fixture-account", AccountName: "隔离恢复验收",
		GroupID: "fixture-group", GroupName: "Fixture", BaseURL: up.URL, Protocol: "chat", CanRun: true,
		Credential: upstream.ProbeCredential{BaseURL: up.URL, Key: key, AnthropicAuth: "x_api_key"},
	}
	runner := &rejectFirstServiceRun{Runner: NewRunner(RunnerConfig{
		DisableBankSync: true, BinaryPath: binary, DataDir: dir, ProjectDir: root, Manager: "user", AllowPrivateTargets: true,
	})}
	s := &Service{cfg: config.Config{ChanshuiEnabled: true}, workspace: fakeWorkspace{}, targets: actualServiceTargets{audit}, runner: runner, initialized: true}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
		defer cancel()
		if err := s.Shutdown(ctx); err != nil {
			t.Error(err)
		}
		assertActualEmpty(t, conn)
	})
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	const id = "ac000000000000000000000000000000"
	args := map[string]any{"reportId": id}
	query := func(op string, args map[string]any, value any) json.RawMessage {
		t.Helper()
		raw, err := s.queryJSON(ctx, op, owner, args, nil, false)
		if err != nil {
			t.Fatalf("%s: %v", op, err)
		}
		if value != nil {
			if err := json.Unmarshal(raw, value); err != nil {
				t.Fatalf("%s result: %v", op, err)
			}
		}
		return raw
	}
	readItems := func() map[string]question {
		t.Helper()
		var page struct{ Items []question }
		query("list-items", args, &page)
		items := make(map[string]question, len(page.Items))
		for _, item := range page.Items {
			items[item.ID] = item
		}
		if len(page.Items) != 2 || items["Q2"].Expected == "" || items["Q3"].Expected == "" ||
			items["Q2"].Prompt == "" || items["Q3"].Prompt == "" || items["Q2"].Prompt == items["Q3"].Prompt {
			t.Fatal("expected two distinct frozen questions and answers")
		}
		return items
	}
	assertCalls := func(want ...string) {
		t.Helper()
		upstreamMu.Lock()
		defer upstreamMu.Unlock()
		if !slices.Equal(upstreamCalls, want) {
			t.Fatalf("actual fixture calls %v, want %v", upstreamCalls, want)
		}
	}
	readFinished := func(status, round string, attempts int64) map[string]any {
		t.Helper()
		ticker := time.NewTicker(20 * time.Millisecond)
		defer ticker.Stop()
		for {
			s.mu.Lock()
			idle := s.active == nil && !s.recoveryRunning && len(s.waiting) == 0 && len(s.blocked) == 0
			s.mu.Unlock()
			if idle {
				break
			}
			select {
			case <-ctx.Done():
				t.Fatalf("report did not settle after %s: %v", status, ctx.Err())
			case <-ticker.C:
			}
		}
		before := s.captureRuntime(owner)
		raw := query("read-report", args, nil)
		report, err := decodeReport(raw, id)
		if err != nil {
			t.Fatal(err)
		}
		s.decorateReadReport(owner, id, report, before)
		summary, _ := report["summary"].(map[string]any)
		if report["status"] != status || report["finishConfirmed"] != true || retryID(report) != round || numberField(summary, "attempts") != attempts {
			t.Fatalf("report %s status=%v confirmed=%v round=%s attempts=%d; want status=%s round=%s attempts=%d", id, report["status"], report["finishConfirmed"], retryID(report), numberField(summary, "attempts"), status, round, attempts)
		}
		return report
	}
	var settings map[string]any
	query("read-settings", map[string]any{}, &settings)
	settings["protocol"], settings["retries"], settings["memoryLimitMiB"] = "chat", 0, 128
	query("save-settings", settings, nil)
	conversation := false
	input := StartInput{ReportID: id, TargetID: audit.TargetID, GroupID: audit.GroupID, Model: "fixture-model", Conversation: &conversation,
		SelectedQuestionIDs: []string{"Q2", "Q3"}, ExpectedContext: expected(audit)}
	if _, err := s.Start(ctx, owner, input); err != nil {
		t.Fatal(err)
	}
	interrupted := readFinished("interrupted", "", 0)
	issue, _ := interrupted["error"].(map[string]any)
	if issue["operationResult"] != "not_started" || issue["message"] != isolatedStartRefusal || runner.starts.Load() != 1 {
		t.Fatalf("explicit start rejection was not preserved: error=%v starts=%d", issue, runner.starts.Load())
	}
	assertCalls()
	initial := query("read-report", args, nil)
	if _, err := s.RecoverRuntime(ctx, owner); err == nil || asProblem(err).Status != 409 || asProblem(err).Step != "recovery" ||
		!strings.Contains(asProblem(err).Message, "没有可重新保存") {
		t.Fatalf("a confirmed interruption must not schedule another save: %v", err)
	}
	if after := query("read-report", args, nil); !bytes.Equal(initial, after) {
		t.Fatal("checking an already saved interruption rewrote the original report")
	}
	assertCalls()
	t.Log("original report confirmed interrupted, 0 attempts and 0 requests; recovery check did not write")
	frozen := readItems()
	upstreamMu.Lock()
	for _, item := range frozen {
		byPrompt[item.Prompt] = item
	}
	upstreamMu.Unlock()
	for _, item := range frozen {
		if item.Status != "queued" || item.Attempts != 0 {
			t.Fatalf("item %s unexpectedly executed before recovery: %s/%d", item.ID, item.Status, item.Attempts)
		}
	}
	first := RetryInput{RetryID: "ab000000000000000000000000000001", ItemIDs: []string{"Q2"}}
	if _, err := s.Retry(ctx, owner, id, first); err != nil {
		t.Fatal(err)
	}
	readFinished("partial", first.RetryID, 1)
	partial := readItems()
	assertCalls("Q2")
	if partial["Q2"].Status != "done" || partial["Q2"].Attempts != 1 || len(partial["Q2"].Result) == 0 || partial["Q3"].Status != "queued" || partial["Q3"].Attempts != 0 {
		t.Fatalf("first retry: Q2 status=%s attempts=%d, Q3 status=%s attempts=%d", partial["Q2"].Status, partial["Q2"].Attempts, partial["Q3"].Status, partial["Q3"].Attempts)
	}
	t.Log("first retry saved only Q2, 1 attempt and 1 request")
	second := RetryInput{RetryID: "ab000000000000000000000000000002", ExpectedRetryID: first.RetryID, ItemIDs: []string{"Q3"}}
	if _, err := s.Retry(ctx, owner, id, second); err != nil {
		t.Fatal(err)
	}
	readFinished("done", second.RetryID, 2)
	assertCalls("Q2", "Q3")
	if _, err := s.Retry(ctx, owner, id, second); err != nil {
		t.Fatalf("same retry must confirm the saved result: %v", err)
	}
	readFinished("done", second.RetryID, 2)
	final := readItems()
	if final["Q2"].Status != "done" || final["Q2"].Attempts != 1 || !bytes.Equal(final["Q2"].Result, partial["Q2"].Result) ||
		final["Q3"].Status != "done" || final["Q3"].Attempts != 1 {
		t.Fatal("retry changed the saved Q2 or did not complete Q3 once")
	}
	var reports struct {
		Items []struct {
			ID string `json:"reportId"`
		} `json:"items"`
		NextCursor string `json:"nextCursor"`
	}
	query("list-reports", map[string]any{}, &reports)
	if len(reports.Items) != 1 || reports.Items[0].ID != id || reports.NextCursor != "" || runner.starts.Load() != 3 {
		t.Fatalf("recovery created another report or launched again: numReports=%d starts=%d", len(reports.Items), runner.starts.Load())
	}
	assertCalls("Q2", "Q3")
	t.Log("confirmed interruption with zero calls, read-only outcome of checking saved interruption, two selective real CLI retries, same report and zero replayed requests")
}

// This boundary is intentionally exercised through Service, not directly Runner:
// its generated recovery payload and production credential enums reach the CLI.
func TestChanshuiActualServiceSequentialRunsAndCredentialEnums(t *testing.T) {
	if os.Getenv("TRANSITHUB_CHANSHUI_RESOURCE_TEST") != "1" {
		t.Skip("explicit actual Service/CLI resource acceptance only")
	}
	root, err := filepath.Abs("../../../..")
	if err != nil {
		t.Fatal(err)
	}
	conn := actualSlice(t)
	for _, scheme := range []string{"chat", "authorization_bearer", "x_api_key"} {
		t.Run(scheme, func(t *testing.T) {
			var paid, modelReads, wrongHeaders atomic.Int32
			key := "isolated-service-cli-fixture-key"
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				bearer := scheme != "x_api_key"
				valid := r.Header.Get("Authorization") == "Bearer "+key && r.Header.Get("x-api-key") == ""
				if scheme == "chat" && r.URL.Path == "/v1/models" {
					// Existing Chat model discovery sends both compatibility headers.
					valid = r.Header.Get("Authorization") == "Bearer "+key && r.Header.Get("x-api-key") == key
				}
				if !bearer {
					valid = r.Header.Get("x-api-key") == key && r.Header.Get("Authorization") == ""
				}
				if !valid {
					wrongHeaders.Add(1)
					w.WriteHeader(401)
					fmt.Fprint(w, `{"error":{"message":"isolated fixture: wrong authentication header"}}`)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				if r.URL.Path == "/v1/models" {
					modelReads.Add(1)
					fmt.Fprint(w, `{"data":[{"id":"fixture-model"}]}`)
					return
				}
				var input struct {
					Stream bool `json:"stream"`
				}
				if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
					w.WriteHeader(400)
					return
				}
				paid.Add(1)
				if input.Stream {
					w.Header().Set("Content-Type", "text/event-stream")
					if scheme == "chat" {
						fmt.Fprint(w, `data: {"choices":[{"delta":{"content":"最终答案: 开车去"},"finish_reason":null}]}

data: {"choices":[{"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":5}}

data: [DONE]

`)
					} else {
						fmt.Fprint(w, `data: {"type":"message_start","message":{"content":[],"usage":{"input_tokens":10}}}

data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}

data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"最终答案: 开车去"}}

data: {"type":"content_block_stop","index":0}

data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":5}}

data: {"type":"message_stop"}

`)
					}
				} else if scheme == "chat" {
					fmt.Fprint(w, `{"choices":[{"message":{"content":"最终答案: 开车去"},"finish_reason":"stop"}]}`)
				} else {
					fmt.Fprint(w, `{"content":[{"type":"text","text":"最终答案: 开车去"}],"stop_reason":"end_turn"}`)
				}
			}))
			defer up.Close()
			protocol := "anthropic"
			if scheme == "chat" {
				protocol = "chat"
			}
			authScheme := scheme
			if scheme == "chat" {
				authScheme = "x_api_key"
			}
			audit := connection_health.AuditContext{WorkspaceID: "workspace-a", TargetID: "fixture-account", AccountID: "fixture-account", AccountName: "跨模块隔离验收", GroupID: "fixture-group", GroupName: "GPT隔离组", BaseURL: up.URL, Protocol: protocol, CanRun: true, Credential: upstream.ProbeCredential{BaseURL: up.URL, Key: key, AnthropicAuth: authScheme}}
			runner := NewRunner(RunnerConfig{DisableBankSync: true, BinaryPath: filepath.Join(root, "chanshui/.artifacts/bin/transithub-chanshui"), DataDir: t.TempDir(), ProjectDir: root, Manager: "user", AllowPrivateTargets: true})
			s := &Service{cfg: config.Config{ChanshuiEnabled: true}, workspace: fakeWorkspace{}, targets: actualServiceTargets{audit}, runner: runner, initialized: true}
			t.Cleanup(func() {
				ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
				defer cancel()
				// Also wait for the Service observer before deleting its SQLite files.
				_ = s.Shutdown(ctx)
				assertActualEmpty(t, conn)
			})
			ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
			defer cancel()
			owner := Owner{"service-cli-fixture", "workspace-a"}
			// This fixture checks the configured protocol's exact credentials.
			// The default auto mode deliberately sends compatibility headers
			// for model discovery, so it is not the explicit Messages case.
			raw, err := s.queryJSON(ctx, "read-settings", owner, map[string]any{}, nil, false)
			if err != nil {
				t.Fatal(err)
			}
			var settings map[string]any
			if err = json.Unmarshal(raw, &settings); err != nil {
				t.Fatal(err)
			}
			settings["protocol"] = protocol
			if _, err = s.queryJSON(ctx, "save-settings", owner, settings, nil, false); err != nil {
				t.Fatal(err)
			}
			cred := credential(audit)
			models, err := s.queryJSON(ctx, "models", owner, map[string]any{}, &cred, false)
			if err != nil || !strings.Contains(string(models), "fixture-model") || wrongHeaders.Load() != 0 || modelReads.Load() != 1 || paid.Load() != 0 {
				t.Fatalf("production credential enum failed models: scheme=%s err=%v wrongHeaders=%d paid=%d", scheme, err, wrongHeaders.Load(), paid.Load())
			}
			const taskCount = 20
			for n := 1; n <= taskCount; n++ {
				id := fmt.Sprintf("%032x", n)
				input := StartInput{ReportID: id, TargetID: audit.TargetID, GroupID: audit.GroupID, Model: "fixture-model", SelectedQuestionIDs: []string{"Q2"}, ExpectedContext: expected(audit)}
				if _, err := s.Start(ctx, owner, input); err != nil {
					t.Fatalf("start %d: %v", n, err)
				}
				until := time.Now().Add(5 * time.Second)
				for time.Now().Before(until) {
					s.mu.Lock()
					idle := s.active == nil
					s.mu.Unlock()
					if idle {
						break
					}
					time.Sleep(25 * time.Millisecond)
				}
				s.mu.Lock()
				active := s.active
				diagnostic := ""
				if active != nil {
					diagnostic = active.Diagnostic
				}
				s.mu.Unlock()
				if active != nil {
					t.Fatalf("run %d completed but Service did not release activity: %s", n, diagnostic)
				}
				report, err := s.queryJSON(ctx, "read-report", owner, map[string]any{"reportId": id}, nil, false)
				if err != nil || !strings.Contains(string(report), `"status":"done"`) {
					t.Fatal(string(report), err)
				}
				assertActualEmpty(t, conn)
			}
			if paid.Load() != taskCount || wrongHeaders.Load() != 0 {
				t.Fatalf("wrong auth/replayed model requests: paid=%d wrong=%d", paid.Load(), wrongHeaders.Load())
			}
			t.Logf("actual Service %s models read once; %d sequential tasks saved, active released, all processes reclaimed", scheme, taskCount)
		})
	}
}
