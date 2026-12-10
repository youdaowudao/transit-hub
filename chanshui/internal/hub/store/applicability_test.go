package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestNewReportRejectsOnlyInapplicableChoices(t *testing.T) {
	for _, tc := range []struct {
		model   string
		choices []string
	}{
		{model: "gpt-5", choices: []string{"thinking", "claude_deep"}},
		{model: "anthropic/claude-opus-5-5", choices: []string{"deepseek_official", "kimi_kvv"}},
		{model: "claude-opus-5-5", choices: []string{"Q10"}},
	} {
		t.Run(tc.model, func(t *testing.T) {
			s := memoryStore(t)
			req := createRequest(strings.Repeat("a", 32))
			req.Model, req.SelectedQuestionIDs = tc.model, tc.choices
			_, err := s.CreateReport(t.Context(), testOwner, req)
			var issue *Error
			if !errors.As(err, &issue) || issue.Status != 422 || issue.Step != "selection" || !strings.Contains(issue.Message, tc.model) {
				t.Fatalf("expected a definite no-applicable-questions rejection for %q, got %v", tc.model, err)
			}
			assertNoApplicabilityRows(t, s)
		})
	}
}

func TestBatchZeroApplicableRejectionIsAtomicAndBounded(t *testing.T) {
	s := memoryStore(t)
	settings, err := s.Settings(t.Context(), testOwner)
	if err != nil {
		t.Fatal(err)
	}
	req := BatchRequest{BatchID: strings.Repeat("b", 32), SettingsRevision: settings.Revision, SelectedSectionIDs: []string{"thinking"}}
	targets := []BatchTarget{{TargetID: "account:1", GroupID: "g1", Target: Target{AccountID: "1", AccountName: "fixture", BaseURL: "https://fixture.invalid", Protocol: "chat"}}}
	for i := 1; i <= 32; i++ {
		model := fmt.Sprintf("fixture-%02d-%s", i, strings.Repeat("x", 245))
		if i == 1 {
			model = "anthropic/claude-opus-5-5"
		}
		req.Tasks = append(req.Tasks, BatchTask{ReportID: fmt.Sprintf("%032x", i), TargetID: "account:1", GroupID: "g1", Model: model})
	}
	_, err = s.CreateBatch(t.Context(), testOwner, req, targets)
	var issue *Error
	if !errors.As(err, &issue) || issue.Status != 422 || issue.Step != "selection" {
		t.Fatalf("expected whole-batch rejection, got %v", err)
	}
	assertNoApplicabilityRows(t, s)
	raw, err := json.Marshal(issue)
	if err != nil || len(raw) > 3500 {
		t.Fatalf("rejection exceeded its wire allowance: %d, %v", len(raw), err)
	}
	var body struct {
		Detail string `json:"detail"`
	}
	if err = json.Unmarshal(raw, &body); err != nil {
		t.Fatal(err)
	}
	want := make([]string, 0, 31)
	for i := 2; i <= 32; i++ {
		want = append(want, fmt.Sprint(i))
	}
	if body.Detail != strings.Join(want, ",") {
		t.Fatalf("expected every rejected member in frozen order, got %q", body.Detail)
	}
	req.Tasks = req.Tasks[:1]
	if _, err = s.CreateBatch(t.Context(), testOwner, req, targets); err != nil {
		t.Fatalf("rejected batch occupied the original identifiers: %v", err)
	}
}

func assertNoApplicabilityRows(t *testing.T, s *Store) {
	t.Helper()
	for _, table := range []string{"hub_batches", "hub_reports", "hub_items"} {
		var count int
		if err := s.db.QueryRowContext(t.Context(), "SELECT count(*) FROM "+table).Scan(&count); err != nil || count != 0 {
			t.Fatalf("rejection left %s rows: %d, %v", table, count, err)
		}
	}
}
