package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kiss-kedaya/chanshui/internal/hub/questions"
	"github.com/kiss-kedaya/chanshui/internal/hub/store"
)

func TestSelectedKnowledgeParallelAndRetry(t *testing.T) {
	for _, custom := range []bool{true, false} {
		t.Run(map[bool]string{true: "custom", false: "selected-presets"}[custom], withRetryClock(func(t *testing.T) {
			defs := questions.ModelKnowledge()[:3]
			if custom {
				defs = eventDefinitions([]string{"2020-01-01", "2021-01-01", "2022-01-01", "2100-01-01"})
			}
			s, o, id, c := configuredReport(t, defs, "fixture")
			if _, err := s.RuntimeDB().ExecContext(t.Context(), `UPDATE hub_reports SET snapshot_json=json_set(snapshot_json,'$.settings.concurrency',2) WHERE report_id=?`, id); err != nil {
				t.Fatal(err)
			}
			_, snap, err := s.LoadRun(t.Context(), o, id)
			if err != nil {
				t.Fatal(err)
			}
			byPrompt := map[string]int{}
			var ids []string
			for i, q := range snap.Questions {
				byPrompt[q.Prompt] = i
				if i < 3 {
					ids = append(ids, q.Definition.ID)
				}
			}
			for _, retry := range []bool{false, true} {
				if retry {
					if _, err = s.RetryReport(t.Context(), o, store.RetryRequest{ReportID: id, RetryID: strings.Repeat("b", 32), ItemIDs: ids[:2]}); err != nil {
						t.Fatal(err)
					}
				}
				first := make(chan struct{})
				secondSaved := make(chan struct{})
				var mu sync.Mutex
				var asked []int
				ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
				transport := fixtureTransport(func(r *http.Request) (*http.Response, error) {
					prompt, _ := requestPrompt(t, r)
					i, ok := byPrompt[prompt]
					if !ok || i >= 3 || (retry && i == 2) {
						t.Errorf("未选择、已完成或未来题目仍然发出 %q", prompt)
						return nil, fmt.Errorf("unexpected prompt")
					}
					mu.Lock()
					repeat := slices.Contains(asked, i)
					if repeat && (retry || i >= 2) {
						mu.Unlock()
						return nil, fmt.Errorf("duplicate request %d", i)
					}
					asked = append(asked, i)
					mu.Unlock()
					switch i {
					case 0:
						if repeat {
							break
						}
						close(first)
						select {
						case <-secondSaved:
						case <-time.After(7 * time.Second):
							t.Errorf("第 1 题等待回答时，第 2 题未独立完成，补测 %t", retry)
						}
					case 1:
						select {
						case <-first:
						case <-r.Context().Done():
							return nil, r.Context().Err()
						}
					}
					if i < 2 && !retry {
						return &http.Response{StatusCode: 503, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"error":{"message":"temporary fixture failure"}}`)), Request: r}, nil
					}
					if custom {
						return fixtureResponse(r, "最终答案: A"), nil
					}
					return fixtureResponse(r, fmt.Sprintf(`{"choice":%q}`, snap.Questions[i].Expected)), nil
				})
				err = RunOne(ctx, s, o, id, c, Config{DisableBankSync: true, Transport: transport, Notify: func(event string, data map[string]any) {
					if event == "item-saved" && data["itemId"] == ids[1] {
						close(secondSaved)
					}
				}})
				cancel()
				if err != nil {
					t.Fatal(err)
				}
				slices.Sort(asked)
				want := []int{0, 0, 1, 1, 2}
				if retry {
					want = []int{0, 1}
				}
				if !slices.Equal(asked, want) {
					t.Fatalf("实际发送 %v，期望 %v", asked, want)
				}
				report, err := s.Report(t.Context(), o, id)
				if err != nil {
					t.Fatal(err)
				}
				var projection struct {
					Knowledge struct{ Rows, Observations []struct{ ID string } }
				}
				if err = json.Unmarshal(report.Summary.Summary, &projection); err != nil {
					t.Fatal(err)
				}
				entries := projection.Knowledge.Rows
				if custom {
					entries = projection.Knowledge.Observations
				}
				var got []string
				for _, entry := range entries {
					key := entry.ID
					if !custom {
						key = "knowledge:" + key
					}
					got = append(got, key)
				}
				if !slices.Equal(got, ids) {
					t.Fatalf("报告记录的题目顺序或范围错误 %v，期望 %v", got, ids)
				}
				page, err := s.ListItems(t.Context(), o, id, store.Filters{Limit: 5})
				if err != nil || len(page.Items) != len(defs) {
					t.Fatal(err, len(page.Items))
				}
				for _, it := range page.Items {
					attempts, status := 1, "done"
					switch slices.Index(ids, it.ItemID) {
					case -1:
						attempts = 0
					case 0, 1:
						attempts = 2
						if retry {
							attempts = 3
						} else {
							status = "error"
						}
					}
					if it.Attempts != attempts || it.Status != status {
						t.Errorf("%s 实际 %d/%s，期望 %d/%s", it.ItemID, it.Attempts, it.Status, attempts, status)
					}
				}
			}
		}))
	}
}

func TestSelectedKnowledgeCancellationStopsQueuedRequests(t *testing.T) {
	s, o, id, c := configuredReport(t, eventDefinitions([]string{"2020-01-01", "2021-01-01", "2022-01-01"}), "fixture")
	if _, err := s.RuntimeDB().ExecContext(t.Context(), `UPDATE hub_reports SET snapshot_json=json_set(snapshot_json,'$.settings.concurrency',2) WHERE report_id=?`, id); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	var started atomic.Int32
	transport := fixtureTransport(func(r *http.Request) (*http.Response, error) {
		if started.Add(1) == 2 {
			cancel()
		}
		<-r.Context().Done()
		return nil, r.Context().Err()
	})
	if err := RunOne(ctx, s, o, id, c, Config{DisableBankSync: true, Transport: transport}); err != nil {
		t.Fatal(err)
	}
	report, err := s.Report(t.Context(), o, id)
	if err != nil || started.Load() != 2 || report.Status != "cancelled" || report.ItemCounts["queued"] != 1 || report.ItemCounts["error"] != 2 {
		t.Fatalf("取消后的已发、待发和已保存范围不符 %d %s %v %v", started.Load(), report.Status, report.ItemCounts, err)
	}
}
