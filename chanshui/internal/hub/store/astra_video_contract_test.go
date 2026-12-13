package store

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestAstraVideoOnlyAndMixedPartialBatch(t *testing.T) {
	const video = "astra_video"
	s := memoryStore(t)
	req := createRequest(strings.Repeat("e", 32))
	req.Model, req.Target.Protocol = "gpt-6.3-astra", "openai"
	req.SelectedSectionIDs, req.SelectedQuestionIDs = []string{video}, nil
	if _, err := s.CreateReport(t.Context(), testOwner, req); err != nil {
		t.Fatalf("single: %v", err)
	}
	_, snap, err := s.LoadRun(t.Context(), testOwner, req.ReportID)
	if err != nil || len(snap.Questions) != 1 {
		t.Fatalf("only the opted-in project should be added, %d questions, %v", len(snap.Questions), err)
	}
	q := snap.Questions[0]
	if q.Definition.ID != video || q.Definition.Kind != video || q.Definition.MaxScore != 0 || q.Definition.Revision != 1 || q.Definition.Judge.Type != video || len(q.Definition.Parameters) != 2 || q.Expected == "" || q.Prompt == "" || strings.Contains(q.Prompt, q.Expected) {
		t.Fatal("must freeze one unscored video item and keep its answer private")
	}
	if _, err := s.Question(t.Context(), testOwner, video); err == nil {
		t.Fatal("virtual video question was added to editable catalogue")
	}

	batchStore := memoryStore(t)
	r, targets := batchFixture(t, batchStore, 4)
	r.SelectedSectionIDs = []string{"iq", video}
	r.SelectedQuestionIDs = []string{"Q2", video}
	for i, m := range []string{"gpt-6.3-luna", "openai/GPT-6.3-ASTRA-high", "gpt-6.2-astra", "gpt-6.3-astra"} {
		r.Tasks[i].Model = m
		r.Tasks[i].ExpectedContext.Protocol, targets[i].Target.Protocol = "openai", "openai"
	}
	if _, err := batchStore.CreateBatch(t.Context(), testOwner, r, targets); err != nil {
		t.Fatalf("mixed batch: %v", err)
	}
	for i, task := range r.Tasks {
		_, snapshot, err := batchStore.LoadRun(t.Context(), testOwner, task.ReportID)
		if err != nil {
			t.Fatal(err)
		}
		selected := map[string]int{}
		for _, item := range snapshot.Questions {
			selected[item.Definition.ID]++
		}
		if selected["Q2"] != 1 || selected[video] != i%2 || len(selected) != 1+i%2 {
			t.Fatalf("row %d has wrong scope: %v", i+1, selected)
		}
	}
	result := map[string]any{"complete": true, "totalScore": 76, "total": map[string]any{"score": 76, "complete": true}, "verdict": map[string]any{"scoring_version": "2026-12-13-v15-hub"}, "astraVideo": map[string]any{"read": "pass", "joint": "fail"}}
	if err := batchStore.Finish(t.Context(), testOwner, r.Tasks[1].ReportID, "done", result, nil); err != nil {
		t.Fatal(err)
	}
	page, err := batchStore.ReadBatch(t.Context(), testOwner, BatchFilters{BatchID: r.BatchID, View: "results", Offset: 1, Limit: 1})
	if err != nil {
		t.Fatal(err)
	}
	counts := map[string]int{}
	for _, section := range page.Sections {
		counts[section.ID] = section.Count
	}
	if counts[video] != 2 || counts["iq"] != 1 || len(page.Items) != 1 || page.Items[0].ReportID != r.Tasks[1].ReportID {
		t.Fatalf("batch video count must be independent of page and first row: %v", counts)
	}
	var saved struct {
		AstraVideo struct{ Read, Joint string }
		TotalScore int
	}
	if json.Unmarshal(page.Items[0].Summary, &saved) != nil || saved.TotalScore != 76 || saved.AstraVideo.Read != "pass" || saved.AstraVideo.Joint != "fail" {
		t.Fatalf("result projection omitted original or independent score: %s", page.Items[0].Summary)
	}
}
