package chanshui

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Opt in with an absolute path to the built author binary. Uses only a temporary
// SQLite database and loopback; the fixed Hub services are not involved.
func TestChanshuiActualAuthorPlainBearer(t *testing.T) {
	binary := os.Getenv("TRANSITHUB_CHANSHUI_TEST_BINARY")
	if binary == "" {
		t.Skip("requires TRANSITHUB_CHANSHUI_TEST_BINARY")
	}
	if !filepath.IsAbs(binary) {
		t.Fatal("TRANSITHUB_CHANSHUI_TEST_BINARY must be absolute")
	}
	var models, messages, unauthorized atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+testKey || r.Header.Get("x-api-key") != "" {
			unauthorized.Add(1)
			http.Error(w, "fixture requires Anthropic bearer", 401)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/models":
			models.Add(1)
			_, _ = w.Write([]byte(`{"data":[{"id":"z-fixture"},{"id":"a-fixture"}]}`))
		case "/v1/messages":
			messages.Add(1)
			body, _ := io.ReadAll(r.Body)
			if strings.Contains(string(body), "fixture truncated stream") {
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, "data: {\"type\":\"message_start\",\"message\":{\"content\":[],\"usage\":{\"input_tokens\":10}}}\n\n")
				return
			}
			// Deterministically leave failed probes for the real author retry.
			http.Error(w, `{"error":{"message":"fixture probe failed"}}`, 400)
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	for _, allowPlain := range []bool{false, true} {
		func() {
			dir := t.TempDir()
			db := filepath.Join(dir, "history.db")
			if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte("fixture"), 0600); err != nil {
				t.Fatal(err)
			}
			// Skip real GitHub checks without changing the runtime option; the
			// market client uses the isolated proxy below for all non-loopback URLs.
			const seed = `import json, sqlite3, sys
with sqlite3.connect(sys.argv[1]) as conn:
    conn.execute('CREATE TABLE runtime_state(name TEXT PRIMARY KEY, value BLOB NOT NULL)')
    conn.execute('INSERT INTO runtime_state VALUES (?,?)', ('fingerprint_bank_checked_at', json.dumps(sys.argv[2])))`
			if err := exec.CommandContext(ctx, "python3", "-c", seed, db, time.Now().UTC().Format(time.RFC3339)).Run(); err != nil {
				t.Fatalf("seed isolated author runtime state: %v", err)
			}
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			address := listener.Addr().String()
			_ = listener.Close()
			args := []string{"-addr", address, "-db", db, "-web", dir, "-allow-private", "-detect-rate", "60"}
			if allowPlain {
				args = append(args, "-allow-plain")
			}
			child := exec.CommandContext(ctx, binary, args...)
			child.Dir = dir
			child.Env = []string{"GOMAXPROCS=2", "HTTP_PROXY=http://127.0.0.1:1", "HTTPS_PROXY=http://127.0.0.1:1", "NO_PROXY=127.0.0.1"}
			var output bytes.Buffer
			child.Stdout, child.Stderr = &output, &output
			if err := child.Start(); err != nil {
				t.Fatal(err)
			}
			defer func() {
				_ = child.Process.Signal(os.Interrupt)
				// Reap the child and the exec copy goroutine before reading output.
				_ = child.Wait()
				if strings.Contains(output.String(), testKey) {
					t.Error("author process output contained the server credential")
				}
			}()
			s, _, targets := fixture(t)
			s.runtime.target, err = url.Parse("http://" + address)
			if err != nil {
				t.Fatal(err)
			}
			// The author's truncated-stream retries wait 250, 500 and 1000 ms,
			// each with up to 25% jitter. Let the author return its final metrics.
			s.runtime.client = &http.Client{Timeout: 8 * time.Second, Transport: &http.Transport{}}
			defer s.runtime.client.CloseIdleConnections()
			s.runtime.readyFor = 8 * time.Second
			targets.protocol, targets.auth, targets.address = "anthropic", "authorization_bearer", upstream.URL
			input := startInput()
			input.ExpectedContext.Protocol, input.ExpectedContext.BaseURL = targets.protocol, targets.address
			input.Preset = "fast"
			body := map[string]any{"groupId": input.GroupID, "expectedContext": input.ExpectedContext}
			w := request(t, s, "POST", "/targets/account-a/models", body)
			if strings.Contains(w.Body.String(), testKey) {
				t.Fatal("Hub response disclosed the server credential")
			}
			if !allowPlain {
				if w.Code == 200 || models.Load() != 0 {
					t.Fatalf("unsealed JSON accepted without -allow-plain: HTTP %d", w.Code)
				}
				return
			}
			if w.Code != 200 || !strings.Contains(w.Body.String(), `[{"id":"a-fixture"},{"id":"z-fixture"}]`) || models.Load() != 1 {
				t.Fatalf("author model read: HTTP %d, upstream calls %d", w.Code, models.Load())
			}
			w = request(t, s, "POST", "/detect", input)
			var report struct{ ReportID string }
			if w.Code != 202 || strings.Contains(w.Body.String(), testKey) || json.Unmarshal(w.Body.Bytes(), &report) != nil || report.ReportID == "" {
				t.Fatalf("author detect: HTTP %d or incorrect acceptance body", w.Code)
			}
			waitTerminal := func() {
				t.Helper()
				for {
					var task struct{ Status string }
					if e := s.callAuthor(ctx, "GET", "/api/detect/"+report.ReportID, "读取测试进度", nil, testKey, 200, &task, nil); e != nil {
						t.Fatal("cannot read author task status")
					}
					switch task.Status {
					case "done", "partial", "failed":
						return
					}
					select {
					case <-ctx.Done():
						t.Fatal("author fixture task did not finish")
					case <-time.After(50 * time.Millisecond):
					}
				}
			}
			waitTerminal()
			before := messages.Load()
			if before == 0 {
				t.Fatal("detection did not call the upstream")
			}
			w = request(t, s, "POST", "/reports/"+report.ReportID+"/retry", nil)
			if w.Code != 202 || strings.Contains(w.Body.String(), testKey) {
				t.Fatalf("author retry: HTTP %d or exposed server credential", w.Code)
			}
			waitTerminal()
			if messages.Load() <= before || unauthorized.Load() != 0 {
				t.Fatal("retry did not send Anthropic Bearer to the upstream")
			}
			var historyRows []struct {
				ReportID string `json:"report_id"`
			}
			if err := s.callAuthor(ctx, "GET", "/api/history", "读取测试历史", nil, "", 200, &historyRows, nil); err != nil ||
				len(historyRows) != 1 || historyRows[0].ReportID != report.ReportID {
				t.Fatal("failed report is missing from the single public history")
			}
			beforeAsk := messages.Load()
			w = request(t, s, "POST", "/ask", AskInput{DetectInput: input, Prompt: "fixture question"})
			var answer struct{ Err string }
			// The author reports a received upstream rejection in Metrics.Err
			// with HTTP 200. Transport failures are covered independently.
			if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &answer) != nil || !strings.Contains(answer.Err, "fixture probe failed") ||
				strings.Contains(w.Body.String(), testKey) || messages.Load() <= beforeAsk || unauthorized.Load() != 0 {
				t.Fatalf("author ask did not preserve the selected credential and upstream rejection: HTTP %d", w.Code)
			}
			beforeTruncated := messages.Load()
			w = request(t, s, "POST", "/ask", AskInput{DetectInput: input, Prompt: "fixture truncated stream"})
			var truncated struct {
				Status int
				Err    string
			}
			if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &truncated) != nil || truncated.Status != 200 ||
				!strings.Contains(truncated.Err, "中断") || strings.Contains(w.Body.String(), testKey) {
				t.Fatalf("author truncated stream outcome missing: HTTP %d", w.Code)
			}
			if calls := messages.Load() - beforeTruncated; calls != 4 {
				t.Fatalf("truncated stream made %d upstream calls, want 1 initial call and 3 retries", calls)
			}
		}()
	}
}
