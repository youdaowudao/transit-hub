package store

import (
	"cmp"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/kiss-kedaya/chanshui/internal/api"
	"github.com/kiss-kedaya/chanshui/internal/hub/astravideo"
	"github.com/kiss-kedaya/chanshui/internal/hub/questions"
	"github.com/kiss-kedaya/chanshui/internal/knowledge"
)

var reportPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)

func conversationEnabled(choice *bool, singleAsk bool) bool {
	return !singleAsk && (choice == nil || *choice)
}

func canonicalRequest(r CreateRequest) ([]byte, bool) {
	allowLegacy := r.Conversation == nil
	conversation := conversationEnabled(r.Conversation, r.SingleAsk != nil)
	r.Conversation = &conversation
	if len(r.Request) > 0 {
		var value any
		if json.Unmarshal(r.Request, &value) == nil {
			if request, ok := value.(map[string]any); ok {
				_, supplied := request["conversation"]
				allowLegacy = allowLegacy && !supplied
				request["conversation"] = conversation
			}
			b, _ := json.Marshal(value)
			return b, allowLegacy
		}
	}
	r.Target = Target{}
	r.AccountID = ""
	r.AccountName = ""
	r.GroupName = ""
	r.BaseURL = ""
	r.Protocol = ""
	b, _ := json.Marshal(r)
	return b, allowLegacy
}
func (s *Store) CreateReport(ctx context.Context, o Owner, r CreateRequest) (Report, error) {
	if e := o.Validate(); e != nil {
		return Report{}, e
	}
	if !reportPattern.MatchString(r.ReportID) {
		return Report{}, Fail(422, "报告编号必须为32位小写随机十六进制字符", "create")
	}
	if strings.TrimSpace(r.Model) == "" || len(r.Model) > 256 || r.TargetID == "" {
		return Report{}, Fail(422, "请先选择账号并填写模型名（最多256字节）", "create")
	}
	if r.SingleAsk != nil {
		copyInput := *r.SingleAsk
		if copyInput.Thinking != nil {
			copyThinking := *copyInput.Thinking
			copyInput.Thinking = &copyThinking
		}
		r.SingleAsk = &copyInput
		if len(copyInput.Prompt) > 16<<10 {
			return Report{}, Fail(422, "单问单答的问题最多16KiB，请缩短后重新发送；本次没有创建记录或发送请求", "ask")
		}
		if err := api.ValidateSingleAsk(r.Model, r.SingleAsk); err != nil {
			return Report{}, Fail(422, err.Error()+"；本次没有创建记录或发送请求", "ask")
		}
	}
	req, allowLegacy := canonicalRequest(r)
	exists, e := s.exists(ctx, o, r.ReportID, req, allowLegacy)
	if e != nil {
		return Report{}, e
	}
	if exists {
		return s.Report(ctx, o, r.ReportID)
	}
	if e = s.EnsureScope(ctx, o); e != nil {
		return Report{}, e
	}
	if e = s.writable(); e != nil {
		return Report{}, e
	}
	e = retryWrite(ctx, func() error {
		tx, e := s.db.BeginTx(ctx, nil)
		if e != nil {
			return e
		}
		defer tx.Rollback()
		settings, defs, e := prepareReport(ctx, tx, o, r, 0)
		if e != nil {
			return e
		}
		if len(definitionsForTarget(defs, r.Model, cmp.Or(settings.Protocol, r.Target.Protocol, r.Protocol))) != len(defs) {
			return Fail(422, "视频专项只适用于使用 Responses 的 GPT-6.3 Astra。请核对模型和检测设置后再选。本次未创建报告，也未发送检测请求。", "selection")
		}
		if r.SingleAsk == nil && !hasApplicableQuestion(defs, r.Model) {
			return Fail(422, fmt.Sprintf("模型 %s 没有适用的检测项目，请调整检测项目或更换模型。本次未创建报告，也未发送检测请求。", r.Model), "selection")
		}
		if e = createReportTx(ctx, tx, o, r, req, settings, defs, "", 0); e != nil {
			return e
		}
		return tx.Commit()
	})
	if e != nil {
		return Report{}, errorSQL(e)
	}
	return s.Report(ctx, o, r.ReportID)
}

func hasApplicableQuestion(defs []questions.Definition, model string) bool {
	return slices.ContainsFunc(defs, func(def questions.Definition) bool {
		return questions.AppliesToModel(def, model)
	})
}

// prepareReport appends the opt-in item last. Limit the slice without
// moving or overwriting any of the definitions shared by a batch.
func definitionsForTarget(defs []questions.Definition, model, protocol string) []questions.Definition {
	last := len(defs) - 1
	if last >= 0 && defs[last].Kind == questions.AstraVideo &&
		(!questions.AppliesToModel(defs[last], model) || (protocol != "auto" && protocol != "openai")) {
		return defs[:last:last]
	}
	return defs
}

// prepareReport is shared by single and batch creation. Batches freeze the
// saved settings revision and read the selected question definitions once.
func prepareReport(ctx context.Context, tx *sql.Tx, o Owner, r CreateRequest, settingsRevision int) (Settings, []questions.Definition, error) {
	var raw string
	var settings Settings
	var rev int
	var e error
	if e = tx.QueryRowContext(ctx, "SELECT settings_json,revision FROM hub_settings WHERE user_id=? AND workspace_id=?", o.UserID, o.WorkspaceID).Scan(&raw, &rev); e != nil {
		if e == sql.ErrNoRows && settingsRevision > 0 {
			return Settings{}, nil, Conflict("尚未保存当前工作区的检测设置，请重新打开检测设置和确认批次清单；本次未创建报告或发送请求", "settings", 0)
		}
		return Settings{}, nil, e
	}
	if e = json.Unmarshal([]byte(raw), &settings); e != nil {
		return Settings{}, nil, e
	}
	settings.Revision = rev
	if settingsRevision > 0 && rev != settingsRevision {
		return Settings{}, nil, Conflict("检测设置已更新，请重新读取设置和确认整批任务；本次未创建报告或发送请求", "settings", rev)
	}
	sections, ids := map[string]bool{}, map[string]bool{}
	for _, s := range r.SelectedSectionIDs {
		sections[s] = true
	}
	for _, id := range r.SelectedQuestionIDs {
		ids[id] = true
	}
	video := sections[questions.AstraVideo] || ids[questions.AstraVideo]
	if video && r.SingleAsk != nil {
		return Settings{}, nil, Fail(422, "单问单答不能同时检测视频。请改用常规检测或取消视频专项。本次未创建报告，也未发送检测请求。", "selection")
	}
	if video && ((len(sections) > 0 && !sections[questions.AstraVideo]) || (len(ids) > 0 && !ids[questions.AstraVideo])) {
		return Settings{}, nil, Fail(422, "分类与题目清单里的视频专项选择不一致。请重新确认清单。本次未创建报告，也未发送检测请求。", "selection")
	}
	rows, e := tx.QueryContext(ctx, `SELECT definition_json,revision FROM hub_questions WHERE user_id=? AND workspace_id=? AND json_extract(definition_json,'$.enabled')=1 ORDER BY json_extract(definition_json,'$.order'),question_id`, o.UserID, o.WorkspaceID)
	if e != nil {
		return Settings{}, nil, e
	}
	defs := []questions.Definition{}
	available := map[string]bool{}
	for rows.Next() {
		var b string
		var revision int
		if e = rows.Scan(&b, &revision); e != nil {
			rows.Close()
			return Settings{}, nil, e
		}
		var q questions.Definition
		if e = json.Unmarshal([]byte(b), &q); e != nil {
			rows.Close()
			return Settings{}, nil, e
		}
		q.Revision = revision
		if !q.Enabled {
			continue
		}
		if settingsRevision > 0 {
			available[q.ID] = true
		}
		section := q.Kind
		if strings.HasPrefix(section, "fingerprint_") {
			section = "fingerprint"
		}
		if q.Kind == "gpt_official" && !sections[q.Kind] && !ids[q.ID] {
			continue
		}
		if len(sections) > 0 && !sections[q.Kind] && !sections[section] {
			continue
		}
		if len(ids) > 0 && !ids[q.ID] {
			continue
		}
		defs = append(defs, q)
		if len(defs) > 128+len(questions.ModelAdditionIDs()) {
			rows.Close()
			return Settings{}, nil, Fail(422, "本次选择超过128项，请减少检测项", "create")
		}
	}
	if e = rows.Err(); e != nil {
		rows.Close()
		return Settings{}, nil, e
	}
	rows.Close()
	if settingsRevision > 0 {
		available[questions.AstraVideo] = video
		for id := range ids {
			if !available[id] {
				return Settings{}, nil, Fail(422, "所选题目不存在或未启用："+id+"；请重新读取题库后确认整批任务，本次未创建报告或发送请求", "create")
			}
		}
	}
	// 板块选择遇到用户修改过的题库时，保留旧的逐题范围；新增默认题只有明确选择才加入。
	fullModelBank := len(ids) == 0 && questions.MatchesModelDefinitions(defs)
	if len(ids) == 0 && !fullModelBank {
		filtered := defs[:0]
		for _, q := range defs {
			if questions.IsUntouchedModelAddition(q) {
				continue
			}
			filtered = append(filtered, q)
		}
		defs = filtered
	}
	if r.SingleAsk != nil {
		defs = []questions.Definition{{ID: "custom:" + r.ReportID, Title: "单问单答", Kind: "iq", Enabled: true, Order: 100, Template: r.SingleAsk.Prompt, Parameters: map[string]any{"generator": "static"}, Judge: questions.Judge{Type: "manual"}}}
	}
	if video {
		defs = append(defs, questions.Definition{
			ID: questions.AstraVideo, Kind: questions.AstraVideo, Title: "视频专项", Enabled: true,
			Revision: questions.AstraVideoRevision, Judge: questions.Judge{Type: questions.AstraVideo},
		})
	}
	countedDefs := len(defs)
	if fullModelBank && r.SingleAsk == nil {
		countedDefs -= len(questions.ModelAdditionIDs())
	}
	if countedDefs > 128 {
		return Settings{}, nil, Fail(422, "本次选择超过128项，请减少检测项", "create")
	}
	if len(defs) == 0 {
		return Settings{}, nil, Fail(422, "没有可执行的题目，请在设置中新增或启用题目并重新选择", "create")
	}
	return settings, defs, nil
}

// createReportTx creates just one paper; in a batch the next paper is not
// generated until this paper's snapshot and items have been saved.
func createReportTx(ctx context.Context, tx *sql.Tx, o Owner, r CreateRequest, req []byte, settings Settings, defs []questions.Definition, batchID string, createdAt int64) error {
	var e error
	snap := Snapshot{SingleAsk: r.SingleAsk, Settings: settings, Questions: []questions.Generated{}, UpstreamVersion: api.UpstreamVersion, Conversation: conversationEnabled(r.Conversation, r.SingleAsk != nil)}
	counts := map[string]int{}
	var paperSeedBytes [8]byte
	if _, e = rand.Read(paperSeedBytes[:]); e != nil {
		return e
	}
	paperSeed := int64(binary.LittleEndian.Uint64(paperSeedBytes[:]) & 0x1fffffffffffff)
	for _, q := range defs {
		if q.Kind != "knowledge" || !questions.IsModelAddition(q.ID) {
			counts[q.Kind]++
		}
		if limit := enabledQuestionLimit(q.Kind); limit > 0 && counts[q.Kind] > limit {
			return Fail(422, "推理题最多启用32道，知识题最多启用40道。请在检测设置禁用多余题目后重试，未创建报告或发送请求。", "create")
		}
		var seedBytes [8]byte
		if _, e = rand.Read(seedBytes[:]); e != nil {
			return e
		}
		seed := int64(binary.LittleEndian.Uint64(seedBytes[:]) & 0x1fffffffffffff)
		if questions.IsOriginalQuestion(q) {
			seed = paperSeed
		}
		var g questions.Generated
		if r.SingleAsk != nil {
			g = questions.Generated{Definition: q, Seed: seed, Prompt: r.SingleAsk.Prompt}
		} else if q.Kind == questions.AstraVideo {
			ch := astravideo.Generate(seed)
			if ch.Clip == "" {
				return Fail(422, "视频专项的内置短片信息不完整。请恢复原版本后新建报告。本次未创建报告，也未发送检测请求。", "generate")
			}
			q.Parameters = map[string]any{"clip": ch.Clip, "sha256": ch.SHA256}
			g = questions.Generated{Definition: q, Seed: seed, Prompt: ch.Prompt, Expected: ch.Expected}
		} else {
			g, e = questions.Generate(q, seed)
		}
		if e != nil {
			return Fail(422, fmt.Sprintf("题目%s无法生成：%s", q.Title, e), "generate")
		}
		snap.Questions = append(snap.Questions, g)
	}
	snapshotJSON, e := json.Marshal(snap)
	if e != nil {
		return e
	}
	if len(snapshotJSON) > 512<<10 {
		return Fail(422, "本次题目快照超过512KiB，请减少题目或缩短正文", "create")
	}
	target := r.Target
	if target.AccountID == "" {
		target.AccountID = r.AccountID
	}
	if target.AccountName == "" {
		target.AccountName = r.AccountName
	}
	if target.GroupName == "" {
		target.GroupName = r.GroupName
	}
	if target.BaseURL == "" {
		target.BaseURL = r.BaseURL
	}
	if target.Protocol == "" {
		target.Protocol = r.Protocol
	}
	groupID := ""
	if r.GroupID != nil {
		groupID = fmt.Sprint(r.GroupID)
	}
	now := createdAt
	if now == 0 {
		now = Now().UnixMilli()
	}
	_, e = tx.ExecContext(ctx, `INSERT INTO hub_reports(report_id,user_id,workspace_id,target_id,account_id,account_name,group_id,group_name,base_url,protocol,model,created_at_ms,updated_at_ms,status,request_json,snapshot_json,batch_id) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,'queued',?,?,?)`, r.ReportID, o.UserID, o.WorkspaceID, r.TargetID, target.AccountID, target.AccountName, groupID, target.GroupName, target.BaseURL, target.Protocol, r.Model, now, now, string(req), string(snapshotJSON), sql.NullString{String: batchID, Valid: batchID != ""})
	if e != nil {
		return e
	}
	unasked := map[string]bool{}
	if r.SingleAsk != nil {
		if _, err := tx.ExecContext(ctx, `UPDATE hub_reports SET summary_json=json_object('singleAsk',json('true'),'upstreamVersion',?) WHERE report_id=?`, api.UpstreamVersion, r.ReportID); err != nil {
			return err
		}
	} else {
		verdict := api.Verdict{ScoringVersion: api.HubScoringVersionV15}
		initial := map[string]any{}
		if group, ok := knowledge.GroupForModel(r.Model); ok && questions.MatchesModelKnowledge(snap.Questions) {
			initialKnowledge := knowledge.ModelGroupVerdict(group, nil, "", 0)
			initialKnowledge.Reason = "型号题组尚未完成，可查看检测状态和已保存的回答。"
			if len(group.Know) == 0 {
				initialKnowledge.Reason += "该型号的证明题尚未补齐，暂无法确认。"
			}
			initialKnowledge.BoundaryReview.Reason = "pending"
			verdict.Knowledge = initialKnowledge
			initial["knowledge"] = verdict.Knowledge
			selected := map[string]bool{}
			for _, eventID := range append(append([]string{}, group.Know...), group.Newer...) {
				selected["knowledge:"+eventID] = true
			}
			for _, q := range snap.Questions {
				if q.Definition.Kind == "knowledge" && !selected[q.Definition.ID] {
					unasked[q.Definition.ID] = true
				}
			}
		} else if questions.MatchesCurrentKnowledge(snap.Questions) || questions.MatchesModelKnowledge(snap.Questions) {
			verdict.Knowledge = knowledge.InitialCrossYear()
			initial["knowledge"] = verdict.Knowledge
			if questions.MatchesModelKnowledge(snap.Questions) {
				for _, itemID := range questions.ModelAdditionIDs() {
					unasked[itemID] = true
				}
			}
		}
		initial["verdict"] = verdict
		ClearV14FinalScore(initial)
		summary, err := json.Marshal(initial)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE hub_reports SET summary_json=? WHERE report_id=?`, string(summary), r.ReportID); err != nil {
			return err
		}
	}
	for i, g := range snap.Questions {
		raw, _ := json.Marshal(g)
		var image any
		if len(g.Image) > 0 {
			image = g.Image
		}
		status, result := "queued", "{}"
		if unasked[g.Definition.ID] {
			status = "done"
			result = `{"judgment":{"status":"not_asked","reason":"本轮不会提问这道题，不算答错。"}}`
		}
		if _, e = tx.ExecContext(ctx, `INSERT INTO hub_items(report_id,item_id,section_id,order_index,status,result_json,question_json,image) VALUES(?,?,?,?,?,?,?,?)`, r.ReportID, g.Definition.ID, g.Definition.Kind, i, status, result, string(raw), image); e != nil {
			return e
		}
	}
	return nil
}

func (s *Store) LoadRun(ctx context.Context, o Owner, id string) (Report, Snapshot, error) {
	r, e := s.Report(ctx, o, id)
	if e != nil {
		return r, Snapshot{}, e
	}
	var raw string
	e = s.db.QueryRowContext(ctx, `SELECT snapshot_json FROM hub_reports WHERE user_id=? AND workspace_id=? AND report_id=?`, o.UserID, o.WorkspaceID, id).Scan(&raw)
	if e != nil {
		return r, Snapshot{}, e
	}
	var snap Snapshot
	e = json.Unmarshal([]byte(raw), &snap)
	return r, snap, e
}
func (s *Store) BeginRun(ctx context.Context, o Owner, id string) error {
	return retryWrite(ctx, func() error {
		res, e := s.db.ExecContext(ctx, `UPDATE hub_reports SET status='running',updated_at_ms=? WHERE user_id=? AND workspace_id=? AND report_id=? AND status='queued'`, Now().UnixMilli(), o.UserID, o.WorkspaceID, id)
		if e != nil {
			return e
		}
		n, _ := res.RowsAffected()
		if n != 1 {
			return Fail(409, "报告已开始或已结束，相同报告编号不会重复调用模型", "run")
		}
		return nil
	})
}
func (s *Store) BeginItem(ctx context.Context, o Owner, id, itemID string) error {
	return retryWrite(ctx, func() error {
		res, e := s.db.ExecContext(ctx, `UPDATE hub_items SET status='running',started_at_ms=? WHERE report_id=? AND item_id=? AND status='queued' AND EXISTS(SELECT 1 FROM hub_reports r WHERE r.report_id=hub_items.report_id AND r.user_id=? AND r.workspace_id=? AND r.status='running')`, Now().UnixMilli(), id, itemID, o.UserID, o.WorkspaceID)
		if e != nil {
			return e
		}
		n, _ := res.RowsAffected()
		if n != 1 {
			return Fail(409, "该检测项已执行或报告已结束，未重复调用上游", "item")
		}
		return nil
	})
}
func (s *Store) SaveItem(ctx context.Context, o Owner, id, itemID, status string, result any, attempts int) error {
	raw, e := json.Marshal(result)
	if e != nil {
		return e
	}
	if len(raw) > MaxItemBytes {
		return Fail(422, "本题完整结果超过12MiB保存上限，未覆盖已有结果；请降低输出预算后补测此项", "item")
	}
	return retryWrite(ctx, func() error {
		res, e := s.db.ExecContext(ctx, `UPDATE hub_items SET status=?,result_json=?,attempts=MAX(attempts,?),completed_at_ms=? WHERE report_id=? AND item_id=? AND status IN('queued','running') AND EXISTS(SELECT 1 FROM hub_reports r WHERE r.report_id=hub_items.report_id AND r.user_id=? AND r.workspace_id=? AND r.status='running')`, status, string(raw), attempts, Now().UnixMilli(), id, itemID, o.UserID, o.WorkspaceID)
		if e != nil {
			return e
		}
		n, _ := res.RowsAffected()
		if n != 1 {
			return Fail(409, "报告已结束，未覆盖已保存结果", "item")
		}
		return nil
	})
}
func (s *Store) Finish(ctx context.Context, o Owner, id, status string, summary, detail any) error {
	if status != "done" && status != "partial" && status != "cancelled" && status != "interrupted" {
		return Fail(422, "报告结束状态无效", "finish")
	}
	b, _ := json.Marshal(summary)
	d, _ := json.Marshal(detail)
	return retryWrite(ctx, func() error {
		_, e := s.db.ExecContext(ctx, `UPDATE hub_reports SET status=?,summary_json=?,error_json=?,updated_at_ms=? WHERE user_id=? AND workspace_id=? AND report_id=? AND status IN('queued','running')`, status, string(b), string(d), Now().UnixMilli(), o.UserID, o.WorkspaceID, id)
		return e
	})
}
func (s *Store) FinishInterrupted(ctx context.Context, o Owner, id string, detail any, mayFinalizeBatch ...bool) error {
	r, e := s.Report(ctx, o, id)
	if e != nil {
		return e
	}
	summary := map[string]any{}
	_ = json.Unmarshal(r.Summary.Summary, &summary)
	if summary == nil {
		summary = map[string]any{}
	}
	summary["complete"] = false
	ClearV14FinalScore(summary)
	raw, _ := json.Marshal(summary)
	d, _ := json.Marshal(detail)
	return retryWrite(ctx, func() error {
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		_, err = tx.ExecContext(ctx, `UPDATE hub_reports SET status='interrupted',summary_json=?,error_json=?,updated_at_ms=? WHERE user_id=? AND workspace_id=? AND report_id=? AND status IN('queued','running')`, string(raw), string(d), Now().UnixMilli(), o.UserID, o.WorkspaceID, id)
		if err != nil {
			return err
		}
		// A normally finished report is also finalized only here, after its
		// executor confirmed exit. Never overwrite its actual result.
		if r.BatchID != "" && len(mayFinalizeBatch) > 0 && mayFinalizeBatch[0] {
			if err = FinalizeBatchFirstRun(ctx, tx, o, r.BatchID); err != nil {
				return err
			}
		}
		if err = repairUsageRequests(ctx, tx, "report_id=?", id); err != nil {
			return err
		}
		return tx.Commit()
	})
}

// CancelQueued never changes a running or completed report. The caller removes
// its FIFO entry only after this state transition has been committed.
func (s *Store) CancelQueued(ctx context.Context, o Owner, id string, mayFinalizeBatch ...bool) error {
	r, err := s.Report(ctx, o, id)
	if err != nil {
		return err
	}
	finalize := r.BatchID != "" && len(mayFinalizeBatch) > 0 && mayFinalizeBatch[0]
	if terminalStatus(r.Status) && !finalize {
		return nil
	}
	if r.Status != "queued" && !terminalStatus(r.Status) {
		return Fail(409, "本报告已开始执行，请停止正在运行的检测；未取消其他任务", "cancel")
	}
	summary := map[string]any{}
	_ = json.Unmarshal(r.Summary.Summary, &summary)
	if summary == nil {
		summary = map[string]any{}
	}
	summary["complete"] = false
	ClearV14FinalScore(summary)
	summaryJSON, _ := json.Marshal(summary)
	cancel := func(q interface {
		reportReader
		ExecContext(context.Context, string, ...any) (sql.Result, error)
	}) error {
		if terminalStatus(r.Status) {
			return nil
		}
		res, err := q.ExecContext(ctx, `UPDATE hub_reports SET status='cancelled',updated_at_ms=?,summary_json=?,error_json='{"message":"已取消等待，本轮没有发送检测请求；此前已保存的结果保留","step":"cancel","operationResult":"not_started"}' WHERE user_id=? AND workspace_id=? AND report_id=? AND status='queued'`, Now().UnixMilli(), string(summaryJSON), o.UserID, o.WorkspaceID, id)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n != 1 {
			current, readErr := readReport(ctx, q, o, id)
			if readErr != nil {
				return readErr
			}
			if terminalStatus(current.Status) {
				return nil
			}
			return Fail(409, "报告状态已变化，请重新读取后停止正在运行的检测；未覆盖已保存结果", "cancel")
		}
		return nil
	}
	return retryWrite(ctx, func() error {
		if !finalize {
			return cancel(s.db)
		}
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		if err = cancel(tx); err != nil {
			return err
		}
		if err = FinalizeBatchFirstRun(ctx, tx, o, r.BatchID); err != nil {
			return err
		}
		return tx.Commit()
	})
}

func terminalStatus(status string) bool {
	return status == "done" || status == "partial" || status == "cancelled" || status == "interrupted"
}

func (s *Store) Recover(ctx context.Context) error {
	return retryWrite(ctx, func() error {
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		_, err = tx.ExecContext(ctx, `UPDATE hub_reports SET status='interrupted',updated_at_ms=?,error_json='{"message":"检测服务已重启，已停止旧任务；已保存结果仍可查看，不会自动重新调用模型","step":"recover","operationResult":"unknown"}' WHERE status IN('queued','running')`, Now().UnixMilli())
		if err != nil {
			return err
		}
		if err = repairUsageRequests(ctx, tx, "status='interrupted'"); err != nil {
			return err
		}
		// Startup calls Recover only after the executor confirmed all old units
		// exited. No previous report is automatically put back in the FIFO.
		if _, err = tx.ExecContext(ctx, `UPDATE hub_batches SET first_finished_at_ms=? WHERE `+batchCanFinish, Now().UnixMilli()); err != nil {
			return err
		}
		return tx.Commit()
	})
}
func (s *Store) Active(ctx context.Context) (string, error) {
	var id string
	e := s.db.QueryRowContext(ctx, `SELECT report_id FROM hub_reports WHERE status IN('queued','running') LIMIT 1`).Scan(&id)
	if e == sql.ErrNoRows {
		return "", nil
	}
	return id, e
}

func (s *Store) RecordAttempt(ctx context.Context, o Owner, id, itemID string) error {
	return retryWrite(ctx, func() error {
		res, e := s.db.ExecContext(ctx, `UPDATE hub_items SET attempts=attempts+1 WHERE report_id=? AND item_id=? AND status='running' AND EXISTS(SELECT 1 FROM hub_reports r WHERE r.report_id=hub_items.report_id AND r.user_id=? AND r.workspace_id=? AND r.status='running')`, id, itemID, o.UserID, o.WorkspaceID)
		if e != nil {
			return e
		}
		n, _ := res.RowsAffected()
		if n != 1 {
			return Fail(409, "报告已结束，停止新的模型请求", "attempt")
		}
		return nil
	})
}

// SaveProgress mirrors the original per-probe persist without changing the
// running report status or any completed item. Large DTOs stay in hub_items.
func (s *Store) SaveProgress(ctx context.Context, o Owner, id string, summary any) error {
	if err := o.Validate(); err != nil {
		return err
	}
	raw, err := json.Marshal(summary)
	if err != nil {
		return err
	}
	if len(raw) > 60<<10 {
		return Fail(422, "报告摘要超过60KiB，已保存回答保留；请检查本项诊断长度后重试读取", "summary")
	}
	return retryWrite(ctx, func() error {
		result, err := s.db.ExecContext(ctx, `UPDATE hub_reports SET summary_json=?,updated_at_ms=? WHERE user_id=? AND workspace_id=? AND report_id=? AND status='running'`, string(raw), Now().UnixMilli(), o.UserID, o.WorkspaceID, id)
		if err != nil {
			return err
		}
		n, _ := result.RowsAffected()
		if n != 1 {
			return Fail(409, "报告已结束，未覆盖已保存结果", "summary")
		}
		return nil
	})
}
