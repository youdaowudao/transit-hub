package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/kiss-kedaya/chanshui/internal/api"
	"github.com/kiss-kedaya/chanshui/internal/hub/questions"
)

func TestAstraVideoSelectionIsExplicit(t *testing.T) {
	const video = "astra_video"
	const model = "gpt-6.3-astra"
	for _, tc := range []struct {
		name, model, setting, account string
		sections, ids                 []string
		ask, reject                   bool
	}{
		{"only by ID", model, "auto", "chat", nil, []string{video}, false, false},
		{"account fallback", model, "", "openai", []string{video}, []string{video}, false, false},
		{"override Chat", model, "openai", "chat", []string{video}, nil, false, false},
		{"explicit Chat", model, "chat", "openai", []string{video}, nil, false, true},
		{"explicit Messages", model, "anthropic", "openai", nil, []string{video}, false, true},
		{"account fallback Chat", model, "", "chat", nil, []string{video}, false, true},
		{"mismatched IDs", model, "auto", "openai", []string{"iq", video}, []string{"Q2"}, false, true},
		{"mismatched sections", model, "auto", "openai", []string{"iq"}, []string{"Q2", video}, false, true},
		{"other model with ordinary item", "gpt-6.3-luna", "openai", "openai", nil, []string{"Q2", video}, false, true},
		{"single ask", model, "openai", "openai", nil, []string{video}, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := memoryStore(t)
			cfg, err := s.Settings(t.Context(), testOwner)
			if err != nil {
				t.Fatal(err)
			}
			cfg.Protocol = tc.setting
			if _, err = s.SaveSettings(t.Context(), testOwner, cfg); err != nil {
				t.Fatal(err)
			}
			req := createRequest(strings.Repeat("c", 32))
			req.Model, req.Target.Protocol = tc.model, tc.account
			req.SelectedSectionIDs, req.SelectedQuestionIDs = tc.sections, tc.ids
			if tc.ask {
				req.SingleAsk = &api.SingleAskInput{Prompt: "一次单问"}
			}
			_, err = s.CreateReport(t.Context(), testOwner, req)
			if tc.reject {
				var issue *Error
				if !errors.As(err, &issue) || issue.Status != 422 || !strings.Contains(issue.Message, "视频") {
					t.Fatalf("need a clear rejection for video selection, got %v", err)
				}
				assertNoApplicabilityRows(t, s)
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			_, snap, err := s.LoadRun(t.Context(), testOwner, req.ReportID)
			if err != nil || len(snap.Questions) != 1 || snap.Questions[0].Definition.ID != video {
				t.Fatalf("unexpected snapshot: %d items, %v", len(snap.Questions), err)
			}
			def := snap.Questions[0].Definition
			for _, id := range []string{video, fmt.Sprintf("custom:%032x", 1)} {
				def.ID = id
				if _, err = s.SaveQuestion(t.Context(), testOwner, def, 0, false); err == nil {
					t.Fatal("video must stay outside editable questions")
				}
			}
		})
	}
}

func TestAstraVideoExactModel(t *testing.T) {
	q := questions.Definition{Kind: "astra_video"}
	for _, suffix := range []string{"", "-none", "-minimal", "-low", "-medium", "-high", "-xhigh"} {
		if !questions.AppliesToModel(q, "  org/provider/GPT-6.3-ASTRA"+suffix+" ") {
			t.Errorf("rejected suffix %q", suffix)
		}
	}
	for _, model := range []string{"", "astra", "gpt-6.3-terra", "gpt-6.2-astra", "agpt-6.3-astra", "gpt-6.3-astra-high-low", "gpt-6.3-astra-max", "gpt-6.3-astra/other"} {
		if questions.AppliesToModel(q, model) {
			t.Errorf("accepted %q", model)
		}
	}
}

func TestAstraVideoBatchEligibilityAndReplay(t *testing.T) {
	s := memoryStore(t)
	cfg, err := s.Settings(t.Context(), testOwner)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Protocol = ""
	if _, err = s.SaveSettings(t.Context(), testOwner, cfg); err != nil {
		t.Fatal(err)
	}
	req, targets := batchFixture(t, s, 32)
	const video = "astra_video"
	req.SelectedSectionIDs, req.SelectedQuestionIDs = []string{video}, []string{video}
	for i := range req.Tasks {
		req.Tasks[i].Model = "gpt-6.3-astra"
		if i != 14 {
			req.Tasks[i].ExpectedContext.Protocol, targets[i].Target.Protocol = "openai", "openai"
		}
	}
	req.Tasks[31].Model = "gpt-6.3-luna"
	reject := func(want string) {
		t.Helper()
		_, err := s.CreateBatch(t.Context(), testOwner, req, targets)
		var issue *Error
		if !errors.As(err, &issue) || issue.Status != 422 || !strings.Contains(issue.Message+issue.Detail, want) {
			t.Fatalf("missing batch rejection %q: %v", want, err)
		}
		assertNoApplicabilityRows(t, s)
	}
	reject("15,32")
	req.SelectedSectionIDs = []string{"iq", video}
	req.SelectedQuestionIDs = []string{"deleted", video}
	reject("deleted")
	req.SelectedQuestionIDs = []string{"Q2", video}
	for i := range req.Tasks {
		req.Tasks[i].Model = "gpt-6.3-luna"
	}
	reject("视频专项")
	for i := range req.Tasks[:31] {
		req.Tasks[i].Model = "gpt-6.3-astra"
	}
	if _, err = s.CreateBatch(t.Context(), testOwner, req, targets); err != nil {
		t.Fatal(err)
	}
	before, err := s.ReadBatch(t.Context(), testOwner, BatchFilters{BatchID: req.BatchID, View: "results", TargetID: req.Tasks[14].TargetID})
	if err != nil || len(before.Sections) != 2 || before.Sections[1].ID != video || before.Sections[1].Count != 30 || len(before.Items) != 1 || strings.Contains(string(before.Items[0].Summary), "astraVideo") {
		t.Fatalf("per-report selection changed with filtering: %v, %v", before.Sections, err)
	}
	_, first, err := s.LoadRun(t.Context(), testOwner, req.Tasks[0].ReportID)
	if err != nil || len(first.Questions) != 2 {
		t.Fatal("video missing on first row", err)
	}
	if _, err = s.CreateBatch(t.Context(), testOwner, req, nil); err != nil {
		t.Fatal("replaying accepted batch rechecked target availability", err)
	}
	_, saved, err := s.LoadRun(t.Context(), testOwner, req.Tasks[0].ReportID)
	if err != nil || len(saved.Questions) != 2 || first.Questions[1].Seed != saved.Questions[1].Seed {
		t.Fatal("accepted video was regenerated", err)
	}
	_, ordinary, err := s.LoadRun(t.Context(), testOwner, req.Tasks[14].ReportID)
	if err != nil || len(ordinary.Questions) != 1 || ordinary.Questions[0].Definition.ID != "Q2" {
		t.Fatal("account fallback to Chat was ignored", err)
	}
}

func TestAstraVideoPreservesKnowledgeAndReportLimits(t *testing.T) {
	s := memoryStore(t)
	ctx := t.Context()
	req := createRequest(strings.Repeat("a", 32))
	req.Model, req.Target.Protocol = "gpt-6.3-astra", "openai"
	req.SelectedQuestionIDs = nil
	if _, err := s.CreateReport(ctx, testOwner, req); err != nil {
		t.Fatal(err)
	}
	_, ordinary, err := s.LoadRun(ctx, testOwner, req.ReportID)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range ordinary.Questions {
		if q.Definition.Kind == "astra_video" {
			t.Fatal("default request opted into video")
		}
	}
	// The full bank still counts its original 27 questions against the
	// 128-item limit. Add 100 tool items (including the preset) and one video.
	tool, _ := questions.Preset("tools")
	for i := 1; i <= 99; i++ {
		tool.ID = fmt.Sprintf("custom:%032x", i)
		raw, _ := json.Marshal(tool)
		if _, err := s.db.ExecContext(ctx, `INSERT INTO hub_questions VALUES(?,?,?,?,1)`, testOwner.UserID, testOwner.WorkspaceID, tool.ID, string(raw)); err != nil {
			t.Fatal(err)
		}
	}
	req.ReportID = strings.Repeat("b", 32)
	req.SelectedSectionIDs = []string{"knowledge", "tools", "astra_video"}
	r, err := s.CreateReport(ctx, testOwner, req)
	if err != nil {
		t.Fatal(err)
	}
	_, snap, err := s.LoadRun(ctx, testOwner, r.ReportID)
	if err != nil || len(snap.Questions) != 128+len(questions.ModelAdditionIDs()) || !questions.MatchesModelKnowledge(snap.Questions) || !strings.Contains(string(r.Summary.Summary), `"method":"cross_year"`) {
		t.Fatalf("full bank or counted range changed: %d, %v", len(snap.Questions), err)
	}
	req.ReportID = strings.Repeat("d", 32)
	req.SelectedSectionIDs = append(req.SelectedSectionIDs, "gpt_official")
	if _, err = s.CreateReport(ctx, testOwner, req); err == nil || !strings.Contains(err.Error(), "128") {
		t.Fatalf("video omitted from count: %v", err)
	}
	req.SelectedSectionIDs = req.SelectedSectionIDs[:3]
	if _, err = s.db.ExecContext(ctx, `UPDATE hub_questions SET definition_json=json_set(definition_json,'$.template',? || json_extract(definition_json,'$.template')) WHERE question_id LIKE 'custom:%'`, strings.Repeat("x", 3000)); err != nil {
		t.Fatal(err)
	}
	if _, err = s.CreateReport(ctx, testOwner, req); err == nil || !strings.Contains(err.Error(), "512KiB") {
		t.Fatalf("snapshot limit lost: %v", err)
	}
}
