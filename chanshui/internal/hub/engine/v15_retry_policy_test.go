package engine

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kiss-kedaya/chanshui/internal/gateway"
	"github.com/kiss-kedaya/chanshui/internal/hub/store"
)

func TestV15RetriesUpstreamErrorWithinSnapshotBudget(t *testing.T) {
	for _, tc := range []struct {
		name, question string
		retries, want  int
	}{
		{"ordinary", "Q2", 3, 4},
		{"video", "astra_video", 0, 2},
	} {
		t.Run(tc.name, withRetryClock(func(t *testing.T) {
			s, o, id, c := astraReport(t, "openai", false, tc.question)
			if _, err := s.RuntimeDB().ExecContext(t.Context(), `UPDATE hub_reports SET snapshot_json=json_set(snapshot_json,'$.settings.retries',?) WHERE report_id=?`, tc.retries, id); err != nil {
				t.Fatal(err)
			}
			calls := 0
			transport := fixtureTransport(func(r *http.Request) (*http.Response, error) {
				calls++
				return upstreamFixtureResponse(r, 400, "application/json", `{"error":{"type":"upstream_error","message":"Upstream request failed"}}`), nil
			})
			if err := RunOne(t.Context(), s, o, id, c, Config{Transport: transport, DisableBankSync: true}); err != nil {
				t.Fatal(err)
			}
			items, err := s.ListItems(t.Context(), o, id, store.Filters{})
			if err != nil || len(items.Items) != 1 {
				t.Fatalf("items: %v", err)
			}
			item := items.Items[0]
			if item.Status != "error" || calls != tc.want || item.Attempts != tc.want {
				t.Fatalf("status=%s, sent=%d persisted=%d, want error and %d attempts", item.Status, calls, item.Attempts, tc.want)
			}
			var result struct {
				RunRequests, AutoRetries int
				Error                    string
			}
			if err := json.Unmarshal(item.Result, &result); err != nil {
				t.Fatal(err)
			}
			if result.RunRequests != tc.want || result.AutoRetries != tc.want-1 || !strings.Contains(result.Error, "400") || !strings.Contains(result.Error, "upstream_error") {
				t.Fatalf("incorrect request breakdown or missing detail: %+v", result)
			}
		}))
	}
}

// Replay the error mix from two reports through the actual admission limit.
// The fake clock advances only once every runnable goroutine is blocked.
func TestV15ParallelFailureGroups(t *testing.T) {
	for _, group := range []string{"ordinary", "mixed"} {
		t.Run(group, withRetryClock(func(t *testing.T) {
			type stepKey struct{}
			var sends [19][]time.Time
			tr, pool := NewTransport(2, 0, false, fixtureTransport(func(r *http.Request) (*http.Response, error) {
				i := r.Context().Value(stepKey{}).(int)
				sends[i] = append(sends[i], time.Now())
				time.Sleep(time.Millisecond)
				if group == "mixed" {
					switch {
					case i < 14:
						return upstreamFixtureResponse(r, 200, "text/event-stream", "data: {\"type\":\"error\",\"error\":{\"type\":\"rate_limit_error\",\"message\":\"busy\"}}\n\n"), nil
					case i < 17:
						return upstreamFixtureResponse(r, 429, "application/json", `{"error":{"message":"busy"}}`), nil
					default:
						return upstreamFixtureResponse(r, 524, "text/plain", "timeout"), nil
					}
				}
				return upstreamFixtureResponse(r, 400, "application/json", `{"error":{"type":"upstream_error","message":"Upstream request failed"}}`), nil
			}))
			defer pool.CloseIdleConnections()
			g := client(Credential{BaseURL: "https://fixture.invalid", Protocol: "openai"}, tr, 3)
			g.UseV15ProbeRules = true
			start := time.Now()
			var wg sync.WaitGroup
			for i := range sends {
				wg.Go(func() {
					limited := group == "mixed" && i < 17
					waits := 0
					ctx := gateway.WithHubV15RetryPolicy(context.WithValue(t.Context(), stepKey{}, i), 3, func(_ int64, rate bool) {
						waits++
						if rate != limited {
							t.Errorf("step %d wait %d limited=%v", i, waits, rate)
						}
					})
					m, err := g.CallMessages(ctx, gateway.CallRequest{Model: astraModel, Stream: true, Prompt: "sample", MaxTokens: 100})
					if !strings.Contains(m.Err, "第4次") || m.Attempts != 4 || waits != 3 || len(sends[i]) != 4 {
						t.Errorf("step %d waits=%d sends=%d error=%v detail=%s", i, waits, len(sends[i]), err, m.Err)
						return
					}
					if sends[i][0].Sub(start) > 10*time.Millisecond {
						t.Errorf("step %d blocked behind a retry", i)
					}
					base := 5 * time.Second
					if limited {
						base = 30 * time.Second
					}
					for j := 1; j < len(sends[i]); j++ {
						elapsed := sends[i][j].Sub(sends[i][j-1])
						if elapsed < base || elapsed > base+time.Second+10*time.Millisecond {
							t.Errorf("step %d delay %s", i, elapsed)
						}
					}
				})
			}
			wg.Wait()
			if tr.Attempts.Load() != 76 {
				t.Fatal(tr.Attempts.Load())
			}
		}))
	}
}
