package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kiss-kedaya/chanshui/internal/hub/questions"
	"github.com/kiss-kedaya/chanshui/internal/hub/store"
	"github.com/kiss-kedaya/chanshui/internal/knowledge"
)

func TestModelKnowledgeAndRetry(t *testing.T) {
	withRetryClock(testModelKnowledgeAndRetry)(t)
}

func testModelKnowledgeAndRetry(t *testing.T) {
	s, owner, id, credential := configuredReport(t, questions.ModelKnowledge(), "gpt-6.1-sol")
	if _, err := s.RuntimeDB().ExecContext(t.Context(), `UPDATE hub_reports SET snapshot_json=json_set(snapshot_json,'$.settings.retries',3) WHERE report_id=?`, id); err != nil {
		t.Fatal(err)
	}
	_, snapshot, err := s.LoadRun(t.Context(), owner, id)
	if err != nil {
		t.Fatal(err)
	}
	byPrompt := map[string]questions.Generated{}
	for _, q := range snapshot.Questions {
		byPrompt[q.Prompt] = q
	}
	group, _ := knowledge.GroupForModel("gpt-6.1-sol")
	newer := map[string]bool{}
	for _, id := range group.Newer {
		newer["knowledge:"+id] = true
	}
	failedID := "knowledge:" + group.Know[0]
	retry := false
	var calls []string
	var callsMu sync.Mutex
	fake := fixtureTransport(func(r *http.Request) (*http.Response, error) {
		prompt, _ := requestPrompt(t, r)
		q, exists := byPrompt[prompt]
		if !exists {
			t.Fatal("请求不属于报告快照")
		}
		callsMu.Lock()
		calls = append(calls, q.Definition.ID)
		callsMu.Unlock()
		if q.Definition.ID == failedID && !retry {
			response := fixtureResponse(r, "上游服务暂不可用")
			response.StatusCode = http.StatusServiceUnavailable
			return response, nil
		}
		answer := q.Expected
		if newer[q.Definition.ID] {
			answer = "D"
		}
		return fixtureResponse(r, fmt.Sprintf(`{"choice":%q}`, answer)), nil
	})
	cfg := Config{DisableBankSync: true, Transport: fake}
	if err = RunOne(t.Context(), s, owner, id, credential, cfg); err != nil {
		t.Fatal(err)
	}
	report, err := s.Report(t.Context(), owner, id)
	if err != nil {
		t.Fatal(err)
	}
	first := loadKnowledgeProjection(t, report)
	counts := map[string]int{}
	for _, id := range calls {
		counts[id]++
	}
	want := map[string]int{}
	for _, id := range append(append([]string{}, group.Know...), group.Newer...) {
		want["knowledge:"+id] = 1
	}
	want[failedID] = 4
	if !reflect.DeepEqual(counts, want) || len(first.Rows) != 6 || first.BoundaryReview.Method != knowledge.ModelGroupMethod || first.Status != "unknown" || report.Status != "partial" {
		t.Fatalf("首次核对错误：请求 %v，状态 %s，结果 %+v", calls, report.Status, first)
	}
	if !reflect.DeepEqual(first.BoundaryReview.Know, group.Know) || !reflect.DeepEqual(first.BoundaryReview.Newer, group.Newer) || first.BoundaryReview.Group != group.Name {
		t.Fatalf("报告未保存创建时的题组：%+v", first.BoundaryReview)
	}
	if _, err = s.RetryReport(t.Context(), owner, store.RetryRequest{ReportID: id, RetryID: strings.Repeat("e", 32), ItemIDs: []string{failedID}}); err != nil {
		t.Fatal(err)
	}
	retry, calls = true, nil
	if err = RunOne(t.Context(), s, owner, id, credential, cfg); err != nil {
		t.Fatal(err)
	}
	report, err = s.Report(t.Context(), owner, id)
	if err != nil {
		t.Fatal(err)
	}
	got := loadKnowledgeProjection(t, report)
	if len(calls) != 1 || calls[0] != failedID || len(got.Rows) != 6 || got.Status != "matched" || report.Status != "done" {
		t.Fatalf("单题补测错误：请求 %v，状态 %s，结果 %+v", calls, report.Status, got)
	}
}

func TestFixedModelKnowledgeUsesConfiguredConcurrency(t *testing.T) {
	for _, limit := range []int{1, 2, 32} {
		t.Run(fmt.Sprint(limit), func(t *testing.T) {
			s, owner, id, credential := configuredReport(t, questions.ModelKnowledge(), "gpt-6.1-sol")
			if _, err := s.RuntimeDB().ExecContext(t.Context(), `UPDATE hub_reports SET snapshot_json=json_set(snapshot_json,'$.settings.concurrency',?) WHERE report_id=?`, limit, id); err != nil {
				t.Fatal(err)
			}
			_, snap, err := s.LoadRun(t.Context(), owner, id)
			if err != nil {
				t.Fatal(err)
			}
			byPrompt := map[string]questions.Generated{}
			for _, q := range snap.Questions {
				byPrompt[q.Prompt] = q
			}
			group, _ := knowledge.GroupForModel("gpt-6.1-sol")
			selected := map[string]bool{}
			newer := map[string]bool{}
			for _, id := range append(append([]string{}, group.Know...), group.Newer...) {
				selected["knowledge:"+id] = true
			}
			for _, id := range group.Newer {
				newer["knowledge:"+id] = true
			}
			arrivals := make(chan string, len(selected))
			release := make(chan struct{})
			var active, peak atomic.Int32
			fake := fixtureTransport(func(r *http.Request) (*http.Response, error) {
				prompt, _ := requestPrompt(t, r)
				q, ok := byPrompt[prompt]
				if !ok || !selected[q.Definition.ID] {
					return nil, fmt.Errorf("请求不属于固定题组：%q", q.Definition.ID)
				}
				n := active.Add(1)
				for old := peak.Load(); old < n && !peak.CompareAndSwap(old, n); old = peak.Load() {
				}
				defer active.Add(-1)
				arrivals <- q.Definition.ID
				select {
				case <-release:
				case <-r.Context().Done():
					return nil, r.Context().Err()
				}
				answer := q.Expected
				if newer[q.Definition.ID] {
					answer = "D"
				}
				return fixtureResponse(r, fmt.Sprintf(`{"choice":%q}`, answer)), nil
			})
			done := make(chan error, 1)
			go func() {
				done <- RunOne(t.Context(), s, owner, id, credential, Config{DisableBankSync: true, Transport: fake})
			}()
			want := min(limit, len(selected))
			timer := time.NewTimer(3 * time.Second)
			seen := map[string]bool{}
		wait:
			for len(seen) < want {
				select {
				case item := <-arrivals:
					seen[item] = true
				case <-timer.C:
					break wait
				}
			}
			timer.Stop()
			// All observed requests are still physically blocked, not just scheduled.
			overlap := len(seen)
			close(release)
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			if overlap != want || peak.Load() > int32(limit) {
				t.Fatalf("固定题实际并发：同时到达 %d，峰值 %d，配置 %d，预期 %d", overlap, peak.Load(), limit, want)
			}
			for len(arrivals) > 0 {
				item := <-arrivals
				if seen[item] {
					t.Fatalf("重复请求固定题 %s", item)
				}
				seen[item] = true
			}
			if !reflect.DeepEqual(seen, selected) {
				t.Fatalf("实际请求题组 %v，预期 %v", seen, selected)
			}
			report, err := s.Report(t.Context(), owner, id)
			if err != nil {
				t.Fatal(err)
			}
			got := loadKnowledgeProjection(t, report)
			if report.Status != "done" || got.Status != "matched" || len(got.Rows) != len(selected) {
				t.Fatalf("固定题并行改变判定：%s %+v", report.Status, got)
			}
			var order []string
			for _, q := range snap.Questions {
				if selected[q.Definition.ID] {
					order = append(order, strings.TrimPrefix(q.Definition.ID, "knowledge:"))
				}
			}
			for i, row := range got.Rows {
				if row.ID != order[i] {
					t.Fatalf("汇总顺序改变：第%d题 %s，预期 %s", i, row.ID, order[i])
				}
			}
		})
	}
}

// Exercise the nested fixed-group pool, not just the shared top-level worker.
func TestFixedModelKnowledgeRefillsAndStops(t *testing.T) {
	for _, mode := range []string{"cancel", "save-failure"} {
		t.Run(mode, func(t *testing.T) {
			s, owner, id, credential := configuredReport(t, questions.ModelKnowledge(), "gpt-6.1-sol")
			if _, err := s.RuntimeDB().ExecContext(t.Context(), `UPDATE hub_reports SET snapshot_json=json_set(snapshot_json,'$.settings.concurrency',2) WHERE report_id=?`, id); err != nil {
				t.Fatal(err)
			}
			_, snap, err := s.LoadRun(t.Context(), owner, id)
			if err != nil {
				t.Fatal(err)
			}
			group, _ := knowledge.GroupForModel("gpt-6.1-sol")
			selected := map[string]bool{}
			for _, event := range append(append([]string{}, group.Know...), group.Newer...) {
				selected["knowledge:"+event] = true
			}
			var ids []string
			byPrompt := map[string]questions.Generated{}
			for _, q := range snap.Questions {
				byPrompt[q.Prompt] = q
				if selected[q.Definition.ID] {
					ids = append(ids, q.Definition.ID)
				}
			}
			if mode == "save-failure" {
				trigger := fmt.Sprintf(`CREATE TRIGGER refuse_fixed_answer BEFORE UPDATE OF result_json ON hub_items WHEN NEW.item_id='%s' BEGIN SELECT RAISE(ABORT,'fixed-group fixture SaveItem unavailable'); END`, ids[2])
				if _, err := s.RuntimeDB().ExecContext(t.Context(), trigger); err != nil {
					t.Fatal(err)
				}
			}
			ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
			defer cancel()
			firstStarted, secondSaved, thirdStarted := make(chan struct{}), make(chan struct{}), make(chan struct{})
			releaseThird := make(chan struct{})
			var calls atomic.Int32
			fake := fixtureTransport(func(r *http.Request) (*http.Response, error) {
				calls.Add(1)
				prompt, _ := requestPrompt(t, r)
				q := byPrompt[prompt]
				switch q.Definition.ID {
				case ids[0]:
					close(firstStarted)
					<-r.Context().Done()
					return nil, r.Context().Err()
				case ids[1]:
					return fixtureResponse(r, fmt.Sprintf(`{"choice":%q}`, q.Expected)), nil
				case ids[2]:
					close(thirdStarted)
					select {
					case <-releaseThird:
						return fixtureResponse(r, fmt.Sprintf(`{"choice":%q}`, q.Expected)), nil
					case <-r.Context().Done():
						return nil, r.Context().Err()
					}
				default:
					return nil, fmt.Errorf("排队中的固定题不应执行")
				}
			})
			done, finished := make(chan error, 1), make(chan struct{})
			go func() {
				defer close(finished)
				done <- RunOne(ctx, s, owner, id, credential, Config{DisableBankSync: true, Transport: fake, Notify: func(event string, data map[string]any) {
					if event == "item-saved" && data["itemId"] == ids[1] {
						close(secondSaved)
					}
				}})
			}()
			defer func() {
				cancel()
				<-finished
			}()
			for _, ch := range []chan struct{}{firstStarted, secondSaved, thirdStarted} {
				select {
				case <-ch:
				case <-ctx.Done():
					t.Fatal("慢题未完成时，第二题保存与第三题补位没有发生")
				}
			}
			readSaved := func() string {
				var status, raw string
				if err := s.RuntimeDB().QueryRowContext(t.Context(), `SELECT status,result_json FROM hub_items WHERE report_id=? AND item_id=?`, id, ids[1]).Scan(&status, &raw); err != nil || status != "done" {
					t.Fatalf("已保存固定题丢失: %s %v", status, err)
				}
				return raw
			}
			before := readSaved()
			if mode == "cancel" {
				cancel()
			} else {
				close(releaseThird)
			}
			err = <-done
			if mode == "save-failure" {
				if err == nil || !strings.Contains(err.Error(), "fixed-group fixture SaveItem unavailable") {
					t.Fatalf("未保留真实保存错误：%v", err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			if calls.Load() != 3 || before != readSaved() {
				t.Fatalf("停止后发送了等待题或改变已保存结果：%d", calls.Load())
			}
			for _, waiting := range ids[3:] {
				var attempts int
				if err := s.RuntimeDB().QueryRowContext(t.Context(), `SELECT attempts FROM hub_items WHERE report_id=? AND item_id=?`, id, waiting).Scan(&attempts); err != nil || attempts != 0 {
					t.Fatalf("未派发题竟有请求：%s %d %v", waiting, attempts, err)
				}
			}
		})
	}
}

func TestFixedModelKnowledgeSharesMixedReportAttemptLimit(t *testing.T) {
	defs := append([]questions.Definition{}, questions.ModelKnowledge()...)
	for i := 0; i < 12; i++ {
		defs = append(defs, questions.Definition{ID: fmt.Sprintf("custom:%032x", i+1), Title: "独立问答夹具", Kind: "iq", Enabled: true, Order: 100 + i, Template: fmt.Sprintf("独立问答%d", i+1), Parameters: map[string]any{"generator": "static"}, Judge: questions.Judge{Type: "manual"}})
	}
	s, owner, id, credential := configuredReport(t, defs, "gpt-6.1-sol")
	if _, err := s.RuntimeDB().ExecContext(t.Context(), `UPDATE hub_reports SET snapshot_json=json_set(snapshot_json,'$.settings.concurrency',4,'$.settings.maxAttempts',16) WHERE report_id=?`, id); err != nil {
		t.Fatal(err)
	}
	_, snap, err := s.LoadRun(t.Context(), owner, id)
	if err != nil {
		t.Fatal(err)
	}
	byPrompt := map[string]questions.Generated{}
	for _, q := range snap.Questions {
		byPrompt[q.Prompt] = q
	}
	group, _ := knowledge.GroupForModel("gpt-6.1-sol")
	selected := map[string]bool{}
	for _, event := range append(append([]string{}, group.Know...), group.Newer...) {
		selected["knowledge:"+event] = true
	}
	var calls, preflights, active, peak, outside atomic.Int32
	fake := fixtureTransport(func(r *http.Request) (*http.Response, error) {
		calls.Add(1)
		n := active.Add(1)
		for old := peak.Load(); old < n && !peak.CompareAndSwap(old, n); old = peak.Load() {
		}
		defer active.Add(-1)
		prompt, _ := requestPrompt(t, r)
		if prompt == "hi" {
			preflights.Add(1)
			return fixtureResponse(r, "ok"), nil
		}
		q, exists := byPrompt[prompt]
		if !exists || q.Definition.Kind == "knowledge" && !selected[q.Definition.ID] {
			outside.Add(1)
			return nil, fmt.Errorf("请求不属于选题")
		}
		if q.Definition.Kind == "knowledge" {
			return fixtureResponse(r, fmt.Sprintf(`{"choice":%q}`, q.Expected)), nil
		}
		return fixtureResponse(r, "普通独立答案"), nil
	})
	if err = RunOne(t.Context(), s, owner, id, credential, Config{DisableBankSync: true, Transport: fake}); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 16 || preflights.Load() != 1 || peak.Load() > 4 || outside.Load() != 0 {
		t.Fatalf("混合任务真实请求数%d，预检%d，并发%d，组外%d", calls.Load(), preflights.Load(), peak.Load(), outside.Load())
	}
	var attempts int
	if err = s.RuntimeDB().QueryRowContext(t.Context(), `SELECT sum(attempts) FROM hub_items WHERE report_id=?`, id).Scan(&attempts); err != nil || attempts != 16 {
		t.Fatalf("已保存真实次数不等于全局额度：%d %v", attempts, err)
	}
	// The remaining independent requests still belong to their original items,
	// and no unasked model-knowledge question may acquire an attempt.
	rows, err := s.RuntimeDB().QueryContext(t.Context(), `SELECT item_id,status,attempts FROM hub_items WHERE report_id=?`, id)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var failures int
	for rows.Next() {
		var item, status string
		var n int
		if err = rows.Scan(&item, &status, &n); err != nil {
			t.Fatal(err)
		}
		if strings.HasPrefix(item, "knowledge:") && !selected[item] && n != 0 {
			t.Fatalf("组外题%q实际发送", item)
		}
		if status == "error" {
			failures++
		}
	}
	if err = rows.Err(); err != nil || failures == 0 {
		t.Fatalf("超额未保存失败项：%d %v", failures, err)
	}
}

func TestModelUnaskedItemRetryAfterCancellationIsClosed(t *testing.T) {
	s, owner, id, credential := configuredReport(t, questions.ModelKnowledge(), "gpt-6.1-sol")
	const outsideID = "knowledge:virginia_2025_governor"
	if _, err := s.RuntimeDB().ExecContext(t.Context(), `UPDATE hub_items SET status='queued',result_json='{}' WHERE report_id=? AND item_id=?`, id, outsideID); err != nil {
		t.Fatal(err)
	}
	if err := s.CancelQueued(t.Context(), owner, id); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RetryReport(t.Context(), owner, store.RetryRequest{ReportID: id, RetryID: strings.Repeat("a", 32), ItemIDs: []string{outsideID}}); err != nil {
		t.Fatal(err)
	}
	var calls int
	fake := fixtureTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		return fixtureResponse(r, `{"choice":"D"}`), nil
	})
	if err := RunOne(t.Context(), s, owner, id, credential, Config{DisableBankSync: true, Transport: fake}); err != nil {
		t.Fatal(err)
	}
	cursor := ""
	for {
		page, err := s.ListItems(t.Context(), owner, id, store.Filters{Limit: 5, Cursor: cursor})
		if err != nil {
			t.Fatal(err)
		}
		for _, item := range page.Items {
			if item.ItemID != outsideID {
				continue
			}
			var result itemResult
			if err := json.Unmarshal(item.Result, &result); err != nil {
				t.Fatal(err)
			}
			if calls != 0 || item.Status != "done" || result.Judgment.Status != "not_asked" {
				t.Fatalf("题组外项目未正确结束：请求 %d，项目 %+v", calls, item)
			}
			return
		}
		if page.NextCursor == "" {
			break
		}
		cursor = page.NextCursor
	}
	t.Fatal("未找到题组外项目")
}

func TestModelRetryAllAfterCancellationFinishes(t *testing.T) {
	s, owner, id, credential := configuredReport(t, questions.ModelKnowledge(), "gpt-6.1-sol")
	if _, err := s.RuntimeDB().ExecContext(t.Context(), `UPDATE hub_items SET status='queued',result_json='{}' WHERE report_id=?`, id); err != nil {
		t.Fatal(err)
	}
	_, snap, err := s.LoadRun(t.Context(), owner, id)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	byPrompt := map[string]questions.Generated{}
	for _, q := range snap.Questions {
		ids = append(ids, q.Definition.ID)
		byPrompt[q.Prompt] = q
	}
	if err = s.CancelQueued(t.Context(), owner, id); err != nil {
		t.Fatal(err)
	}
	if _, err = s.RetryReport(t.Context(), owner, store.RetryRequest{ReportID: id, RetryID: strings.Repeat("c", 32), ItemIDs: ids}); err != nil {
		t.Fatal(err)
	}
	group, _ := knowledge.GroupForModel("gpt-6.1-sol")
	newer := map[string]bool{}
	for _, event := range group.Newer {
		newer["knowledge:"+event] = true
	}
	var calls atomic.Int32
	fake := fixtureTransport(func(r *http.Request) (*http.Response, error) {
		calls.Add(1)
		prompt, _ := requestPrompt(t, r)
		q := byPrompt[prompt]
		answer := q.Expected
		if newer[q.Definition.ID] {
			answer = "D"
		}
		return fixtureResponse(r, fmt.Sprintf(`{"choice":%q}`, answer)), nil
	})
	if err = RunOne(t.Context(), s, owner, id, credential, Config{DisableBankSync: true, Transport: fake}); err != nil {
		t.Fatal(err)
	}
	report, err := s.Report(t.Context(), owner, id)
	if err != nil {
		t.Fatal(err)
	}
	got := loadKnowledgeProjection(t, report)
	if calls.Load() != 6 || report.Status != "done" || got.Status != "matched" {
		t.Fatalf("取消后全部补测未完成：请求 %d，状态 %s，结论 %+v", calls.Load(), report.Status, got)
	}
}

func TestModelDetectsResponsesWebSearchEvidence(t *testing.T) {
	s, owner, id, credential := configuredReport(t, questions.ModelKnowledge(), "gpt-6.1-sol")
	credential.Protocol = "openai"
	if _, err := s.RuntimeDB().ExecContext(t.Context(), `UPDATE hub_reports SET protocol='openai',snapshot_json=json_set(snapshot_json,'$.settings.protocol','openai') WHERE report_id=?`, id); err != nil {
		t.Fatal(err)
	}
	_, snap, err := s.LoadRun(t.Context(), owner, id)
	if err != nil {
		t.Fatal(err)
	}
	byPrompt := map[string]questions.Generated{}
	for _, q := range snap.Questions {
		byPrompt[q.Prompt] = q
	}
	group, _ := knowledge.GroupForModel("gpt-6.1-sol")
	webID := "knowledge:" + group.Know[0]
	fake := fixtureTransport(func(r *http.Request) (*http.Response, error) {
		_, body := requestPrompt(t, r)
		input, _ := body["input"].([]any)
		if len(input) == 0 {
			t.Fatal("Responses 请求缺少题面")
		}
		message, _ := input[len(input)-1].(map[string]any)
		prompt, _ := message["content"].(string)
		q := byPrompt[prompt]
		if q.Definition.ID != webID {
			return fixtureResponse(r, `{"choice":"D"}`), nil
		}
		answer, _ := json.Marshal(fmt.Sprintf(`{"choice":%q}`, q.Expected))
		response := fmt.Sprintf(`{"status":"completed","output":[{"type":"web_search_call","status":"completed"},{"type":"message","content":[{"type":"output_text","text":%s}]}],"usage":{"input_tokens":10,"output_tokens":5}}`, answer)
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(response)), Request: r}, nil
	})
	if err = RunOne(t.Context(), s, owner, id, credential, Config{DisableBankSync: true, Transport: fake}); err != nil {
		t.Fatal(err)
	}
	report, err := s.Report(t.Context(), owner, id)
	if err != nil {
		t.Fatal(err)
	}
	got := loadKnowledgeProjection(t, report)
	if got.Status != "unknown" || report.Status != "partial" {
		t.Fatalf("联网响应被当成有效回答：%+v", got)
	}
	if _, err = s.RetryReport(t.Context(), owner, store.RetryRequest{ReportID: id, RetryID: strings.Repeat("b", 32), ItemIDs: []string{webID}}); err != nil {
		t.Fatalf("联网题没有补测入口：%v", err)
	}
}

func TestModelSummaryRetainsPublicMarkersAfterRedaction(t *testing.T) {
	for _, key := range []string{"group", "2026", "know", "matched"} {
		t.Run(key, func(t *testing.T) {
			group, _ := knowledge.GroupForModel("gpt-6-luna")
			rows := []knowledge.Row{{ID: group.Know[0], Kind: "know", Answer: "回答包含 " + key}}
			v := asMap(knowledge.ModelGroupVerdict(group, rows, "chat", 1))
			v["status"] = "matched"
			source := map[string]any{"knowledge": v, "verdict": map[string]any{"knowledge": v}}
			cleaned := clean(source, key).(map[string]any)
			restoreModelSummary(source, cleaned)
			for _, k := range []map[string]any{asMap(cleaned["knowledge"]), asMap(asMap(cleaned["verdict"])["knowledge"])} {
				row := asMap(k["rows"].([]any)[0])
				if asMap(k["boundary_review"])["method"] != knowledge.ModelGroupMethod || k["status"] != "matched" || row["id"] != group.Know[0] || row["kind"] != "know" || !strings.Contains(row["answer"].(string), "[密钥已隐藏]") {
					t.Fatalf("脱敏破坏判定字段或泄露回答：%+v", k)
				}
			}
		})
	}
}

func TestModelKnowledgePartialSelectionKeepsExistingPath(t *testing.T) {
	defs := questions.ModelKnowledge()[:2]
	s, owner, id, credential := configuredReport(t, defs, "gpt-6.1-sol")
	var calls atomic.Int32
	fake := fixtureTransport(func(r *http.Request) (*http.Response, error) {
		calls.Add(1)
		return fixtureResponse(r, `{"choice":"D"}`), nil
	})
	if err := RunOne(t.Context(), s, owner, id, credential, Config{DisableBankSync: true, Transport: fake}); err != nil {
		t.Fatal(err)
	}
	report, err := s.Report(t.Context(), owner, id)
	if err != nil {
		t.Fatal(err)
	}
	got := loadKnowledgeProjection(t, report)
	if calls := int(calls.Load()); calls != len(defs) || got.BoundaryReview != nil && got.BoundaryReview.Method == knowledge.ModelGroupMethod {
		t.Fatalf("部分选择被改为型号题组：请求 %d，结果 %+v", calls, got)
	}
}

func TestModelBankNonGroupUsesCrossYear(t *testing.T) {
	s, owner, id, credential := configuredReport(t, questions.ModelKnowledge(), "fixture")
	var calls int
	fake := fixtureTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		return fixtureResponse(r, `{"choice":"D"}`), nil
	})
	if err := RunOne(t.Context(), s, owner, id, credential, Config{DisableBankSync: true, Transport: fake}); err != nil {
		t.Fatal(err)
	}
	report, err := s.Report(t.Context(), owner, id)
	if err != nil {
		t.Fatal(err)
	}
	got := loadKnowledgeProjection(t, report)
	if got.BoundaryReview == nil || got.BoundaryReview.Method != knowledge.CrossYearMethod || calls == 0 || calls > 16 {
		t.Fatalf("非题组型号未使用旧跨年流程：请求 %d，结果 %+v", calls, got)
	}
}

func TestModelInvalidAnswerCanRetryWithShortCredential(t *testing.T) {
	s, owner, id, credential := configuredReport(t, questions.ModelKnowledge(), "gpt-6.1-sol")
	credential.Key = "2026"
	_, snap, err := s.LoadRun(t.Context(), owner, id)
	if err != nil {
		t.Fatal(err)
	}
	byPrompt := map[string]questions.Generated{}
	for _, q := range snap.Questions {
		byPrompt[q.Prompt] = q
	}
	group, _ := knowledge.GroupForModel("gpt-6.1-sol")
	failedID := "knowledge:" + group.Know[0]
	newer := map[string]bool{}
	for _, eventID := range group.Newer {
		newer["knowledge:"+eventID] = true
	}
	retry := false
	fake := fixtureTransport(func(r *http.Request) (*http.Response, error) {
		prompt, _ := requestPrompt(t, r)
		q := byPrompt[prompt]
		if q.Definition.ID == failedID && !retry {
			return fixtureResponse(r, `{"choice":"E"}`), nil
		}
		answer := q.Expected
		if newer[q.Definition.ID] {
			answer = "D"
		}
		return fixtureResponse(r, fmt.Sprintf(`{"choice":%q}`, answer)), nil
	})
	cfg := Config{DisableBankSync: true, Transport: fake}
	if err = RunOne(t.Context(), s, owner, id, credential, cfg); err != nil {
		t.Fatal(err)
	}
	report, err := s.Report(t.Context(), owner, id)
	if err != nil {
		t.Fatal(err)
	}
	first := loadKnowledgeProjection(t, report)
	if first.Status != "unknown" || first.BoundaryReview.Method != knowledge.ModelGroupMethod {
		t.Fatalf("非法选项或短密钥导致错误结论：%+v", first)
	}
	if _, err = s.RetryReport(t.Context(), owner, store.RetryRequest{ReportID: id, RetryID: strings.Repeat("f", 32), ItemIDs: []string{failedID}}); err != nil {
		t.Fatal(err)
	}
	retry = true
	if err = RunOne(t.Context(), s, owner, id, credential, cfg); err != nil {
		t.Fatal(err)
	}
	report, err = s.Report(t.Context(), owner, id)
	if err != nil {
		t.Fatal(err)
	}
	got := loadKnowledgeProjection(t, report)
	if got.Status != "matched" || got.BoundaryReview.Method != knowledge.ModelGroupMethod || len(got.Rows) != 6 {
		t.Fatalf("短密钥脱敏后无法按原题组补测：%+v", got)
	}
}

func TestCustomizedSectionDoesNotAskInsertedDefaults(t *testing.T) {
	s, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	owner := store.Owner{UserID: "custom", WorkspaceID: "scope"}
	q, err := s.Question(t.Context(), owner, "knowledge:superbowl_2026_score")
	if err != nil {
		t.Fatal(err)
	}
	q.Enabled = false
	if _, err = s.SaveQuestion(t.Context(), owner, q, q.Revision, false); err != nil {
		t.Fatal(err)
	}
	id := strings.Repeat("9", 32)
	credential := Credential{BaseURL: "https://fixture.invalid", Key: "fixture-secret", Protocol: "chat"}
	_, err = s.CreateReport(t.Context(), owner, store.CreateRequest{Conversation: boolOption(false), ReportID: id, TargetID: "fixture", Model: "fixture", SelectedSectionIDs: []string{"knowledge"}, Target: store.Target{BaseURL: credential.BaseURL, Protocol: "chat"}})
	if err != nil {
		t.Fatal(err)
	}
	_, snap, err := s.LoadRun(t.Context(), owner, id)
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Questions) != len(questions.CurrentKnowledge())-1 {
		t.Fatalf("自定义题库范围改变：共 %d 道", len(snap.Questions))
	}
	for _, q := range snap.Questions {
		if questions.IsModelAddition(q.Definition.ID) {
			t.Fatal("新默认题不应自动进入旧自定义题库", q.Definition.ID)
		}
	}
	var calls int
	fake := fixtureTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		return fixtureResponse(r, `{"choice":"D"}`), nil
	})
	if err = RunOne(t.Context(), s, owner, id, credential, Config{DisableBankSync: true, Transport: fake}); err != nil {
		t.Fatal(err)
	}
	if calls != len(snap.Questions) {
		t.Fatalf("自定义题库发送 %d 次，期望 %d 次", calls, len(snap.Questions))
	}
}
