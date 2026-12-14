package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/kiss-kedaya/chanshui/internal/gateway"
	"github.com/kiss-kedaya/chanshui/internal/hub/questions"
	"github.com/kiss-kedaya/chanshui/internal/hub/store"
)

// Advance the fake clock to today's date so the real knowledge question
// selection uses the same calendar as the other engine tests.
func withRetryClock(test func(*testing.T)) func(*testing.T) {
	return func(t *testing.T) {
		now := time.Now()
		synctest.Test(t, func(t *testing.T) {
			time.Sleep(now.Sub(time.Now()))
			test(t)
		})
	}
}

func TestV15WaitReleasesOnlyHTTPSlotAndChecksGlobalBudgetAgain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		sends := 0
		tr, _ := NewTransport(1, 2, false, fixtureTransport(func(r *http.Request) (*http.Response, error) {
			sends++
			if sends == 1 {
				return upstreamFixtureResponse(r, 429, "application/json", `{"error":{"message":"too many requests"}}`), nil
			}
			return fixtureResponse(r, "ok"), nil
		}))
		g := client(Credential{BaseURL: "https://fixture.invalid", Protocol: "chat"}, tr, 3)
		wait := func(_ int64, limited bool) {
			// An independent call consumes the last admission while the first
			// is waiting. It must fit in the only slot before the timer fires.
			other, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			ctx := gateway.WithLogicalRequest(gateway.WithHubV15RetryPolicy(other, 3, nil))
			res, err := g.PostChatRaw(ctx, "/chat/completions", map[string]any{}, 5)
			if !limited || err != nil || res.Status != 200 || gateway.LogicalRequestAttempts(ctx) != 1 {
				t.Fatalf("independent call could not run during rate limit wait: %d, %v", res.Status, err)
			}
		}
		ctx := gateway.WithLogicalRequest(gateway.WithHubV15RetryPolicy(t.Context(), 3, wait))
		_, err := g.PostChatRaw(ctx, "/chat/completions", map[string]any{}, 5)
		if sends != 2 || tr.Attempts.Load() != 2 || gateway.LogicalRequestAttempts(ctx) != 1 || err == nil || !strings.Contains(err.Error(), "HTTP 429") || !strings.Contains(err.Error(), "2次上游尝试上限") || strings.Contains(err.Error(), "第2次") {
			t.Fatal(sends, tr.Attempts.Load(), gateway.LogicalRequestAttempts(ctx), err)
		}
	})
}

func TestV15WaitNotificationsFitProcessBudget(t *testing.T) {
	var lines, total int
	output := runOutput{write: func(event string, data map[string]any) {
		if len(data) != 1 || data["untilMs"] != int64(math.MaxInt64) || (event != "retry-wait" && event != "retry-limit-wait") {
			t.Errorf("unexpected wait fields: %s %v", event, data)
		}
		data["event"], data["v"] = event, 1
		line, err := json.Marshal(data)
		if err != nil || len(line)+1 > 80 {
			t.Errorf("invalid wait line size: %d %v", len(line)+1, err)
		}
		total += len(line) + 1
		lines++
	}}
	var wg sync.WaitGroup
	for i := range 300 {
		wg.Go(func() { output.wait(math.MaxInt64, i%2 == 0) })
	}
	wg.Wait()
	// Even 200 bytes of fully JSON-escaped identifiers per saved item
	// leave space for both lifecycle events and all wait notifications.
	item, _ := json.Marshal(map[string]any{"event": "item-saved", "v": 1, "reportId": strings.Repeat("a", 32), "itemId": strings.Repeat("<", 200)})
	if lines != 256 || total+(len(item)+1)*(128+len(questions.ModelAdditionIDs())+2) > 512<<10 {
		t.Fatal("wait notifications exhausted stdout budget", lines, total)
	}
}

func TestV15RoundWaitAndCounts(t *testing.T) {
	withRetryClock(func(t *testing.T) {
		s, o, id, c := astraReport(t, "openai", false, videoItemID)
		setFixtureRetries(t, s, o, 1)
		calls := 0
		var waits []string
		cfg := Config{DisableBankSync: true, Transport: fixtureTransport(func(req *http.Request) (*http.Response, error) {
			calls++
			if calls%2 == 1 {
				return upstreamFixtureResponse(req, 429, "application/json", `{"error":{"message":"too many requests"}}`), nil
			}
			return upstreamFixtureResponse(req, 400, "application/json", `{"error":{"message":"Upstream request failed"}}`), nil
		}), Notify: func(event string, data map[string]any) {
			if !strings.HasPrefix(event, "retry-") {
				return
			}
			wait := data["untilMs"].(int64) - time.Now().UnixMilli()
			base := int64(5000)
			if event == "retry-limit-wait" {
				base = 30000
			}
			if wait < base || wait > base+1000 {
				t.Errorf("delay %d event %s", wait, event)
			}
			waits = append(waits, event)
		}}
		total := 0
		previous := ""
		for run, want := range []int{2, 2, 2, 3, 4} {
			if run > 0 {
				next := strings.Repeat(fmt.Sprint(run), 32)
				if _, err := s.RetryReport(t.Context(), o, store.RetryRequest{ReportID: id, RetryID: next, ExpectedRetryID: previous, ItemIDs: []string{videoItemID}}); err != nil {
					t.Fatal(err)
				}
				previous = next
				setFixtureRetries(t, s, o, run%4)
			}
			waits = nil
			if err := RunOne(t.Context(), s, o, id, c, cfg); err != nil {
				t.Fatal(err)
			}
			total += want
			page, err := s.ListItems(t.Context(), o, id, store.Filters{})
			if err != nil || len(page.Items) != 1 {
				t.Fatal(err)
			}
			item := page.Items[0]
			var got itemResult
			if json.Unmarshal(item.Result, &got) != nil || got.RunRequests == nil || got.AutoRetries == nil || *got.RunRequests != want || *got.AutoRetries != want-1 || item.Attempts != total || calls != total || len(waits) != want-1 {
				t.Fatalf("round %d total=%d calls=%d item=%d waits=%v", run, total, calls, item.Attempts, waits)
			}
			for i, w := range waits {
				if (w == "retry-limit-wait") != ((total-want+i)%2 == 0) {
					t.Errorf("wrong wait reason %s at %d/%d", w, run, i)
				}
			}
		}
	})(t)
}

func TestV15NineteenConcurrentFailuresUseOwnBudgets(t *testing.T) {
	withRetryClock(func(t *testing.T) {
		s, o, id, c := concurrentFixture(t, 19, 19, func(settings *store.Settings) { settings.Retries = 3 })
		var mu sync.Mutex
		hits := map[string]int{}
		tr := fixtureTransport(func(r *http.Request) (*http.Response, error) {
			item := r.Context().Value(itemAttemptContextKey{}).(*itemAttempts)
			mu.Lock()
			hits[item.ID]++
			mu.Unlock()
			return upstreamFixtureResponse(r, 400, "application/json", `{"error":{"type":"upstream_error","message":"Upstream request failed"}}`), nil
		})
		if err := RunOne(t.Context(), s, o, id, c, Config{DisableBankSync: true, Transport: tr}); err != nil {
			t.Fatal(err)
		}
		_, summary := readScoringReport(t, s, o, id)
		if len(hits) != 19 || summary["attempts"] != float64(76) {
			t.Fatal(hits, summary["attempts"])
		}
		cursor := ""
		for {
			page, err := s.ListItems(t.Context(), o, id, store.Filters{Cursor: cursor})
			if err != nil {
				t.Fatal(err)
			}
			for _, it := range page.Items {
				res := asMapValue(it.Result)
				if hits[it.ItemID] != 4 || it.Status != "error" || it.Attempts != 4 || res["runRequests"] != float64(4) || res["autoRetries"] != float64(3) {
					t.Fatalf("%s: calls=%d attempts=%d status=%s", it.ItemID, hits[it.ItemID], it.Attempts, it.Status)
				}
			}
			cursor = page.NextCursor
			if cursor == "" {
				break
			}
		}
	})(t)
}

func TestV15BatchUsesAcceptedRetrySettings(t *testing.T) {
	for retries, want := range []int{2, 2, 3, 4} {
		t.Run(fmt.Sprint(retries), withRetryClock(func(t *testing.T) {
			s, o, _, c := setup(t, []string{"Q2"}, "chat")
			ctx := t.Context()
			setFixtureRetries(t, s, o, retries)
			settings, err := s.Settings(ctx, o)
			if err != nil {
				t.Fatal(err)
			}
			id := strings.Repeat("b", 32)
			task := store.BatchTask{ReportID: id, TargetID: "1", GroupID: "1", Model: "fixture"}
			target := store.BatchTarget{TargetID: "1", GroupID: "1", Target: store.Target{AccountID: "1", BaseURL: c.BaseURL, Protocol: c.Protocol}}
			req := store.BatchRequest{BatchID: strings.Repeat("c", 32), Conversation: boolOption(false), SettingsRevision: settings.Revision, SelectedQuestionIDs: []string{"Q2"}, Tasks: []store.BatchTask{task}}
			if _, err = s.CreateBatch(ctx, o, req, []store.BatchTarget{target}); err != nil {
				t.Fatal(err)
			}
			setFixtureRetries(t, s, o, (retries+2)%4)
			calls := 0
			tr := fixtureTransport(func(r *http.Request) (*http.Response, error) {
				calls++
				return upstreamFixtureResponse(r, 403, "application/json", `{"error":{"message":"permission denied"}}`), nil
			})
			if err = RunOne(ctx, s, o, id, c, Config{DisableBankSync: true, Transport: tr}); err != nil {
				t.Fatal(err)
			}
			report, summary := readScoringReport(t, s, o, id)
			if calls != want || summary["attempts"] != float64(want) || report.Settings.Retries != retries || report.Status != "partial" {
				t.Fatal(calls, summary["attempts"], report.Settings.Retries, report.Status)
			}
		}))
	}
}

func TestV15StopAfterAutomaticRetry(t *testing.T) {
	withRetryClock(func(t *testing.T) {
		s, o, id, c := setup(t, []string{"Q2"}, "chat")
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		calls := 0
		tr := fixtureTransport(func(r *http.Request) (*http.Response, error) {
			calls++
			if calls == 2 {
				cancel()
			}
			return upstreamFixtureResponse(r, 524, "application/json", `{"error":{"message":"timeout"}}`), nil
		})
		if err := RunOne(ctx, s, o, id, c, Config{DisableBankSync: true, Transport: tr}); err != nil {
			t.Fatal(err)
		}
		report, summary := readScoringReport(t, s, o, id)
		if calls != 2 || report.Status != "cancelled" || summary["attempts"] != float64(2) || !strings.Contains(string(report.Error), "检测已停止") || strings.Contains(string(report.Error), "未自动重试") {
			t.Fatal(calls, report.Status, string(report.Error))
		}
	})(t)
}
