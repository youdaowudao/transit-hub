package store

import (
	"encoding/json"
	"github.com/kiss-kedaya/chanshui/internal/api"
	"strings"
	"testing"
	"time"
)

func TestAbsorbDisabledRevisionOneCacheCannotExecuteOrEnterBatch(t *testing.T) {
	s := memoryStore(t)
	ctx := t.Context()
	q, err := s.Question(ctx, testOwner, "cache")
	if err != nil {
		t.Fatal(err)
	}
	q.Enabled = false
	q.Revision = 0
	raw, _ := json.Marshal(q)
	if _, err = s.db.Exec(`UPDATE hub_questions SET definition_json=?,revision=1 WHERE question_id='cache'`, string(raw)); err != nil {
		t.Fatal(err)
	}
	id := strings.Repeat("c", 32)
	if _, err = s.CreateReport(ctx, testOwner, CreateRequest{ReportID: id, TargetID: "fixture", Model: "fixture", SelectedQuestionIDs: []string{"cache"}}); err == nil {
		t.Fatal("disabled revision-one cache executed")
	}
	settings, _ := s.Settings(ctx, testOwner)
	r := BatchRequest{BatchID: strings.Repeat("d", 32), SettingsRevision: settings.Revision, SelectedQuestionIDs: []string{"cache"}, Tasks: []BatchTask{{ReportID: strings.Repeat("e", 32), TargetID: "fixture", GroupID: "g", Model: "fixture"}}}
	_, err = s.CreateBatch(ctx, testOwner, r, []BatchTarget{{TargetID: "fixture", GroupID: "g", Target: Target{BaseURL: "https://fixture.invalid", Protocol: "chat"}}})
	if err == nil {
		t.Fatal("batch accepted disabled revision-one cache")
	}
}
func TestAbsorbInterruptedUsageAndScopedAuditStats(t *testing.T) {
	s := memoryStore(t)
	ctx := t.Context()
	r := createRequest(strings.Repeat("e", 32))
	if _, err := s.CreateReport(ctx, testOwner, r); err != nil {
		t.Fatal(err)
	}
	if err := s.BeginRun(ctx, testOwner, r.ReportID); err != nil {
		t.Fatal(err)
	}
	if err := s.BeginItem(ctx, testOwner, r.ReportID, "Q2"); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordAttempt(ctx, testOwner, r.ReportID, "Q2"); err != nil {
		t.Fatal(err)
	}
	if err := s.FinishInterrupted(ctx, testOwner, r.ReportID, nil); err != nil {
		t.Fatal(err)
	}
	var saved struct {
		Verdict struct {
			Version string                        `json:"scoring_version"`
			Usage   struct{ Requests, Known int } `json:"usage"`
		} `json:"verdict"`
	}
	var raw string
	if err := s.db.QueryRow(`SELECT summary_json FROM hub_reports WHERE report_id=?`, r.ReportID).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	_ = json.Unmarshal([]byte(raw), &saved)
	if saved.Verdict.Version != api.HubScoringVersionV14 || saved.Verdict.Usage.Requests != 1 {
		t.Fatalf("lost attempted request was not corrected in storage: %s", raw)
	}
	stats, err := s.AuditStats(ctx, testOwner, time.Now())
	if err != nil || stats.Today != 1 || stats.Total != 1 {
		t.Fatal(stats, err)
	}
	other, err := s.AuditStats(ctx, Owner{UserID: "other", WorkspaceID: testOwner.WorkspaceID}, time.Now())
	if err != nil || other.Total != 0 {
		t.Fatal("statistics crossed owner scope", other, err)
	}
}

func TestAbsorbCanonicalPayloadBindsActualConversationEvenWithOpaqueRequest(t *testing.T) {
	s := memoryStore(t)
	ctx := t.Context()
	r := createRequest(strings.Repeat("f", 32))
	off := false
	r.Conversation = &off
	r.Request = json.RawMessage(`{"model":"fixture"}`)
	if _, err := s.CreateReport(ctx, testOwner, r); err != nil {
		t.Fatal(err)
	}
	_, snapshot, err := s.LoadRun(ctx, testOwner, r.ReportID)
	if err != nil || snapshot.Conversation {
		t.Fatal("explicit false not frozen", err)
	}
	on := true
	r.Conversation = &on
	if _, err = s.CreateReport(ctx, testOwner, r); err == nil {
		t.Fatal("same request bytes bypassed conversation replay binding")
	}
}

func TestAbsorbCanonicalDefaultMatchesReadReplay(t *testing.T) {
	s := memoryStore(t)
	r := createRequest(strings.Repeat("9", 32))
	r.Request = json.RawMessage(`{"model":"fixture"}`)
	if _, err := s.CreateReport(t.Context(), testOwner, r); err != nil {
		t.Fatal(err)
	}
	if err := s.CheckRequest(t.Context(), testOwner, r.ReportID, r.Request); err != nil {
		t.Fatal("default mode broke read-before-create replay", err)
	}
}

func TestAbsorbReviewLegacyRequestStillReplaysWithoutWrite(t *testing.T) {
	s := memoryStore(t)
	ctx := t.Context()
	r := createRequest(strings.Repeat("8", 32))
	r.Request = json.RawMessage(`{"model":"fixture"}`)
	if _, err := s.CreateReport(ctx, testOwner, r); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE hub_reports SET request_json=?, snapshot_json=json_remove(snapshot_json,'$.conversation'), summary_json=json_set(summary_json,'$.verdict.scoring_version','2026-11-22-v7-hub') WHERE report_id=?`, string(r.Request), r.ReportID); err != nil {
		t.Fatal(err)
	}
	storedFields := func() [3]string {
		t.Helper()
		var raw [3]string
		if err := s.db.QueryRow(`SELECT request_json,snapshot_json,summary_json FROM hub_reports WHERE report_id=?`, r.ReportID).Scan(&raw[0], &raw[1], &raw[2]); err != nil {
			t.Fatal(err)
		}
		return raw
	}
	before := storedFields()
	if err := s.CheckRequest(ctx, testOwner, r.ReportID, r.Request); err != nil {
		t.Fatalf("identical pre-upgrade request no longer replays: %v", err)
	}
	if err := s.CheckRequest(ctx, testOwner, r.ReportID, json.RawMessage(`{"model":"different"}`)); err == nil {
		t.Fatal("legacy replay accepted a changed model")
	}
	if after := storedFields(); after != before {
		t.Fatal("checking an old request changed its persisted snapshot or summary")
	}
}
