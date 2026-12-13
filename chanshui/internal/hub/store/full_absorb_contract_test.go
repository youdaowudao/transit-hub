package store

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kiss-kedaya/chanshui/internal/api"
	"github.com/kiss-kedaya/chanshui/internal/hub/questions"
)

// These acceptance assertions belong to the primary agent. They intentionally
// use the existing Store API so the pre-upgrade implementation compiles.
var fullAbsorbIQ = []struct {
	id, title string
	points    int
}{
	{"Q1", "谎言排查", 10}, {"Q2", "并行调度", 10}, {"Q3", "余数锁定", 10},
	{"Q4", "伴X遗传", 12}, {"Q5", "禁区步数", 10}, {"Q6", "经典糖果", 12},
	{"Q7", "袜子配对", 12}, {"Q8", "糖果变体", 12}, {"Q9", "夜间过桥", 12},
}

func TestFullAbsorbStatsUseSingaporeScopeAndNeverCountRetryReplayOrSingleAsk(t *testing.T) {
	s := memoryStore(t)
	ctx := t.Context()
	id := func(number int) string { return fmt.Sprintf("%032x", number) }
	dates := []time.Time{
		time.Date(2026, 12, 4, 15, 59, 59, 0, time.UTC),
		time.Date(2026, 12, 4, 16, 0, 0, 0, time.UTC),
		time.Date(2026, 12, 5, 15, 59, 59, 0, time.UTC),
		time.Date(2026, 12, 5, 16, 0, 0, 0, time.UTC),
	}
	var first CreateRequest
	for index, at := range dates {
		req := createRequest(id(index + 100))
		if index == 0 {
			first = req
		}
		if _, err := s.CreateReport(ctx, testOwner, req); err != nil {
			t.Fatal(err)
		}
		status := []string{"done", "partial", "cancelled", "interrupted"}[index]
		if _, err := s.db.Exec(`UPDATE hub_reports SET created_at_ms=?,status=? WHERE report_id=?`, at.UnixMilli(), status, req.ReportID); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.db.Exec(`UPDATE hub_reports SET summary_json='{"totalScore":71,"verdict":{"scoring_version":"old-v7"}}' WHERE report_id=?`, first.ReportID); err != nil {
		t.Fatal(err)
	}
	for index, owner := range []Owner{{testOwner.UserID, "other-workspace"}, {"other-user", testOwner.WorkspaceID}} {
		req := createRequest(id(index + 2000))
		if _, err := s.CreateReport(ctx, owner, req); err != nil {
			t.Fatal(err)
		}
		if _, err := s.db.Exec(`UPDATE hub_reports SET created_at_ms=? WHERE report_id=?`, dates[1].UnixMilli(), req.ReportID); err != nil {
			t.Fatal(err)
		}
	}
	single := createRequest(id(2010))
	single.SingleAsk = &api.SingleAskInput{Prompt: "统计隔离单问，不发送任何请求"}
	if _, err := s.CreateReport(ctx, testOwner, single); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE hub_reports SET created_at_ms=?,status='done',summary_json='{}' WHERE report_id=?`, dates[1].UnixMilli(), single.ReportID); err != nil {
		t.Fatal(err)
	}
	target := first.Target
	expected := BatchExpectedContext{WorkspaceID: testOwner.WorkspaceID, TargetID: first.TargetID, GroupID: "1", BaseURL: target.BaseURL, Protocol: target.Protocol}
	batch := BatchRequest{BatchID: id(3000), SettingsRevision: 1, SelectedQuestionIDs: []string{"Q2"}, Tasks: []BatchTask{
		{ReportID: id(3001), TargetID: first.TargetID, GroupID: "1", Model: "fixture-one", ExpectedContext: expected},
		{ReportID: id(3002), TargetID: first.TargetID, GroupID: "1", Model: "fixture-two", ExpectedContext: expected},
	}}
	targets := []BatchTarget{{TargetID: first.TargetID, GroupID: "1", Target: target}}
	if _, err := s.CreateBatch(ctx, testOwner, batch, targets); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE hub_reports SET created_at_ms=? WHERE batch_id=?`, dates[1].UnixMilli(), batch.BatchID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateBatch(ctx, testOwner, batch, targets); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateReport(ctx, testOwner, first); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RetryReport(ctx, testOwner, RetryRequest{ReportID: id(101), RetryID: id(4001), ItemIDs: []string{"Q2"}}); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 5, 15, 59, 59, 999000000, time.UTC)
	stats, err := s.AuditStats(ctx, testOwner, now)
	if err != nil {
		t.Fatal(err)
	}
	if stats.Today != 4 || stats.Total != 6 || stats.Date != "2026-12-05" || stats.Timezone != "Asia/Singapore" {
		t.Fatalf("日期/归属/单问排除/批次与重放补测统计不一致：%+v", stats)
	}
	for _, owner := range []Owner{{testOwner.UserID, "other-workspace"}, {"other-user", testOwner.WorkspaceID}} {
		stats, err := s.AuditStats(ctx, owner, now)
		if err != nil || stats.Today != 1 || stats.Total != 1 {
			t.Fatalf("统计串到了其他用户或工作区：%+v %v", stats, err)
		}
	}
	var before, after int
	if err := s.db.QueryRow(`SELECT count(*) FROM hub_settings`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	empty, err := s.AuditStats(ctx, Owner{"unregistered", "unregistered"}, now)
	if err != nil || empty.Today != 0 || empty.Total != 0 {
		t.Fatalf("无记录作用域应只读返回0：%+v %v", empty, err)
	}
	if err := s.db.QueryRow(`SELECT count(*) FROM hub_settings`).Scan(&after); err != nil || after != before {
		t.Fatal("统计读取创建了工作区记录", err)
	}
}

var fullAbsorbProbes = []string{"cache", "claude_deep", "cache_force", "token_inflation", "deepseek_official", "kimi_kvv"}

func assertFullAbsorbCatalogue(t *testing.T, s *Store) {
	t.Helper()
	for _, want := range fullAbsorbIQ {
		q, err := s.Question(t.Context(), testOwner, want.id)
		if err != nil || q.Title != want.title || q.MaxScore != want.points || !q.Enabled {
			t.Errorf("新版内置题 %s 应为 %s/%d/启用，实际 %+v，错误 %v", want.id, want.title, want.points, q, err)
		}
	}
	for _, id := range fullAbsorbProbes {
		q, err := s.Question(t.Context(), testOwner, id)
		if err != nil || !q.Enabled || q.MaxScore != 0 {
			t.Errorf("检测项 %s 应默认启用且不以题目分值计分，实际 %+v，错误 %v", id, q, err)
		}
	}
}

func TestFullAbsorbFreshCatalogueAndDefaultSelection(t *testing.T) {
	s := memoryStore(t)
	if err := s.EnsureScope(t.Context(), testOwner); err != nil {
		t.Fatal(err)
	}
	assertFullAbsorbCatalogue(t, s)
	req := createRequest(strings.Repeat("a", 32))
	req.Model = "gpt-6.2-sol"
	req.SelectedQuestionIDs = nil
	if _, err := s.CreateReport(t.Context(), testOwner, req); err != nil {
		t.Fatal(err)
	}
	_, snap, err := s.LoadRun(t.Context(), testOwner, req.ReportID)
	if err != nil {
		t.Fatal(err)
	}
	selected := map[string]bool{}
	for _, q := range snap.Questions {
		selected[q.Definition.ID] = true
	}
	for _, id := range append(append([]string(nil), fullAbsorbProbes...), "Q1", "Q9", "Q10") {
		if !selected[id] {
			t.Errorf("默认检测未冻结已启用项目 %s", id)
		}
	}
	var raw map[string]any
	b, _ := json.Marshal(snap)
	_ = json.Unmarshal(b, &raw)
	if raw["conversation"] != true {
		t.Errorf("缺省多轮模式应冻结为true，实际 %v", raw["conversation"])
	}
}

func fullAbsorbFrozenRows(t *testing.T, s *Store) string {
	t.Helper()
	var reports, items string
	if err := s.db.QueryRow(`SELECT coalesce(json_group_array(json_array(report_id,user_id,workspace_id,target_id,account_id,account_name,group_id,group_name,base_url,protocol,model,created_at_ms,updated_at_ms,status,request_json,snapshot_json,error_json,summary_json,batch_id)),'[]') FROM hub_reports`).Scan(&reports); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRow(`SELECT coalesce(json_group_array(json_array(report_id,item_id,section_id,order_index,status,attempts,started_at_ms,completed_at_ms,result_json,question_json,hex(image))),'[]') FROM hub_items`).Scan(&items); err != nil {
		t.Fatal(err)
	}
	return reports + "\n" + items
}

func TestFullAbsorbV8MigrationReplacesDefaultsAndPreservesOwnQuestionsAndHistory(t *testing.T) {
	path := filepath.Join(t.TempDir(), "v8.sqlite")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	ctx := t.Context()
	if err := s.EnsureScope(ctx, testOwner); err != nil {
		t.Fatal(err)
	}
	custom := customQuestion(501)
	custom.Enabled = true
	custom.Template = "保留独立题的原题干"
	custom.Parameters = map[string]any{"generator": "static"}
	if _, err := s.SaveQuestion(ctx, testOwner, custom, 0, false); err != nil {
		t.Fatal(err)
	}
	req := createRequest(strings.Repeat("b", 32))
	if _, err := s.CreateReport(ctx, testOwner, req); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE hub_reports SET status='done',summary_json='{"totalScore":71,"verdict":{"scoring_version":"old-v7"},"marker":"原报告"}'`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE hub_items SET status='done',attempts=2,result_json='{"answer":"原回答","judgment":{"status":"known","earned":7,"max":10}}'`); err != nil {
		t.Fatal(err)
	}
	// Simulate real v8 rows, including an edited/disabled Q1 and deleted Q2.
	if _, err := s.db.Exec(`UPDATE hub_questions SET revision=11,definition_json=json_set(definition_json,'$.title','人工修改的旧题','$.enabled',json('false'),'$.template','旧安眠药题干') WHERE question_id='Q1'`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`DELETE FROM hub_questions WHERE question_id IN ('Q2','claude_deep','cache_force','token_inflation','deepseek_official','kimi_kvv')`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE hub_questions SET definition_json=json_set(definition_json,'$.enabled',json('false')) WHERE question_id='cache'`); err != nil {
		t.Fatal(err)
	}
	preserved := map[string]string{}
	rows, err := s.db.Query(`SELECT question_id,json_array(definition_json,revision) FROM hub_questions WHERE question_id='Q10' OR question_id LIKE 'knowledge:%' OR question_id LIKE 'custom:%'`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var id, raw string
		if err := rows.Scan(&id, &raw); err != nil {
			t.Fatal(err)
		}
		preserved[id] = raw
	}
	if err := rows.Close(); err != nil {
		t.Fatal(err)
	}
	before := fullAbsorbFrozenRows(t, s)
	if _, err := s.db.Exec(`PRAGMA user_version=8`); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	assertFullAbsorbCatalogue(t, s)
	var version int
	if err := s.db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || version != schemaVersion {
		t.Errorf("需要完整迁移至当前版本，实际%d，错误%v", version, err)
	}
	for id, want := range preserved {
		var got string
		if err := s.db.QueryRow(`SELECT json_array(definition_json,revision) FROM hub_questions WHERE question_id=?`, id).Scan(&got); err != nil || got != want {
			t.Errorf("独立题/知识题/自报题被改动 %s: %v", id, err)
		}
	}
	if got := fullAbsorbFrozenRows(t, s); got != before {
		t.Fatal("升级重写了旧报告、快照、结果或原分数")
	}
	q1, err := s.Question(ctx, testOwner, "Q1")
	if err != nil || q1.Revision != 12 {
		t.Errorf("替换人工编辑默认题必须递增revision，实际%d，错误%v", q1.Revision, err)
	}
	q2, err := s.Question(ctx, testOwner, "Q2")
	if err != nil || q2.Revision != 1 {
		t.Errorf("补回缺失默认题应从revision1开始，实际%d，错误%v", q2.Revision, err)
	}
	q3, err := s.Question(ctx, testOwner, "Q3")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteQuestion(ctx, testOwner, "Q3", q3.Revision); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Question(ctx, testOwner, "Q3"); err == nil {
		t.Fatal("升级后再次打开不能复活用户后来删除的题")
	}
	if q, err := s.Question(ctx, testOwner, "Q1"); err != nil || q.Revision != q1.Revision {
		t.Fatal("重复打开再次改写了新版题", err)
	}
}

func TestFullAbsorbV8MigrationCapacityFailureRollsBack(t *testing.T) {
	path := filepath.Join(t.TempDir(), "capacity.sqlite")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.EnsureScope(t.Context(), testOwner); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`DELETE FROM hub_questions WHERE question_id='Q2'`); err != nil {
		t.Fatal(err)
	}
	for n := 1; n <= 23; n++ {
		q := customQuestion(600 + n)
		q.Enabled = true
		raw, _ := json.Marshal(q)
		if _, err := s.db.Exec(`INSERT INTO hub_questions VALUES(?,?,?,?,1)`, testOwner.UserID, testOwner.WorkspaceID, q.ID, string(raw)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.db.Exec(`UPDATE hub_questions SET definition_json=json_set(definition_json,'$.title','迁移前旧题') WHERE question_id='Q1'`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`PRAGMA user_version=8`); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	upgraded, err := Open(path)
	if err == nil {
		upgraded.Close()
		t.Fatal("补回Q2后启用IQ从32变33，迁移应报容量冲突并回滚")
	}
	if !strings.Contains(err.Error(), "32") || !strings.Contains(err.Error(), "33") {
		t.Errorf("迁移错误应说明实际数33和上限32，实际 %v", err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var version, q2 int
	var title string
	if err := db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM hub_questions WHERE question_id='Q2'`).Scan(&q2); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT json_extract(definition_json,'$.title') FROM hub_questions WHERE question_id='Q1'`).Scan(&title); err != nil {
		t.Fatal(err)
	}
	if version != 8 || q2 != 0 || title != "迁移前旧题" {
		t.Fatalf("失败留下半迁移状态：version=%d Q2=%d Q1=%s", version, q2, title)
	}
}

func TestFullAbsorbOldReportWritesRejectedWithoutChangingRows(t *testing.T) {
	for _, operation := range []string{"retry", "judge"} {
		t.Run(operation, func(t *testing.T) {
			s := memoryStore(t)
			id := strings.Repeat("c", 32)
			req := createRequest(id)
			req.Model = "gpt-6.2-sol"
			req.SelectedQuestionIDs = []string{"Q10"}
			if _, err := s.CreateReport(t.Context(), testOwner, req); err != nil {
				t.Fatal(err)
			}
			if _, err := s.db.Exec(`UPDATE hub_reports SET status='partial',summary_json='{"totalScore":63,"verdict":{"scoring_version":"2026-11-22-v7-hub"}}'`); err != nil {
				t.Fatal(err)
			}
			if _, err := s.db.Exec(`UPDATE hub_items SET status='done',result_json='{"answer":"无法确认","judgment":{"status":"unknown","max":5}}'`); err != nil {
				t.Fatal(err)
			}
			before := fullAbsorbFrozenRows(t, s)
			var err error
			if operation == "retry" {
				_, err = s.RetryReport(t.Context(), testOwner, RetryRequest{ReportID: id, RetryID: strings.Repeat("d", 32), ItemIDs: []string{"Q10"}})
			} else {
				_, err = s.JudgeItem(t.Context(), testOwner, JudgeRequest{ReportID: id, ItemID: "Q10", Verdict: "pass"}, func([]questions.Generated, map[string]Item, string, string, string) (map[string]any, error) {
					return map[string]any{"complete": true}, nil
				})
			}
			if err == nil || !strings.Contains(err.Error(), "新建") {
				t.Errorf("旧报告%s必须拒绝并指向新建，实际%v", operation, err)
			}
			if fullAbsorbFrozenRows(t, s) != before {
				t.Fatal(fmt.Sprintf("拒绝旧报告%s时改动了原记录", operation))
			}
		})
	}
}

func TestAstraV9DefaultUpgradeIsAtomicAndPreservesUserPreferences(t *testing.T) {
	s := memoryStore(t)
	ctx := t.Context()
	if err := s.EnsureScope(ctx, testOwner); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec("DELETE FROM hub_questions WHERE question_id='gpt_official'; PRAGMA user_version=9"); err != nil {
		t.Fatal(err)
	}
	ids := []string{"Q9", "vision"}
	for _, id := range ids {
		def, ok := questions.PreviousPreset(id)
		if !ok {
			t.Fatal(id)
		}
		def.Enabled, def.Order = false, def.Order+1000
		raw, err := json.Marshal(def)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = s.db.Exec("UPDATE hub_questions SET definition_json=?, revision=7 WHERE question_id=?", string(raw), id); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.db.Exec("CREATE TRIGGER fail_upgrade BEFORE UPDATE ON hub_questions WHEN OLD.question_id='vision' BEGIN SELECT RAISE(ABORT,'fixture'); END;"); err != nil {
		t.Fatal(err)
	}
	if err := s.migrate(ctx); err == nil {
		t.Fatal("migration skipped the original vision preset")
	}
	var version, changed int
	if err := s.db.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != 9 {
		t.Fatal("version advanced after rollback", version, err)
	}
	if err := s.db.QueryRow("SELECT count(*) FROM hub_questions WHERE question_id='gpt_official' OR (question_id IN ('Q9','vision') AND revision<>7)").Scan(&changed); err != nil || changed != 0 {
		t.Fatal("partial migration", changed, err)
	}
	if _, err := s.db.Exec("DROP TRIGGER fail_upgrade"); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := s.migrate(ctx); err != nil {
			t.Fatal(err)
		}
		for _, id := range ids {
			want, _ := questions.Preset(id)
			want.Enabled, want.Order, want.Revision = false, want.Order+1000, 8
			got, err := s.Question(ctx, testOwner, id)
			a, e1 := json.Marshal(want)
			b, e2 := json.Marshal(got)
			if err != nil || e1 != nil || e2 != nil || string(a) != string(b) {
				t.Fatalf("upgraded %s: want %s, got %s, errors %v %v %v", id, a, b, err, e1, e2)
			}
		}
	}
}
