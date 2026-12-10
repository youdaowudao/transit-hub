package engine

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/kiss-kedaya/chanshui/internal/hub/store"
)

func queuedBeforeApplicabilityCheck(t *testing.T, model, compatibleModel string, choices []string) (*store.Store, store.Owner, string, Credential) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "hub.sqlite")
	s, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	owner := store.Owner{UserID: "legacy-selection", WorkspaceID: "legacy-selection"}
	id := strings.Repeat("c", 32)
	credential := Credential{BaseURL: "https://fixture.invalid", Key: "isolated-test", Protocol: "chat"}
	_, err = s.CreateReport(t.Context(), owner, store.CreateRequest{
		Conversation: boolOption(false), ReportID: id, TargetID: "1", Model: compatibleModel, SelectedQuestionIDs: choices,
		Target: store.Target{BaseURL: credential.BaseURL, Protocol: credential.Protocol},
	})
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	// Older builds could save a frozen question list before checking the model.
	if _, err := db.ExecContext(t.Context(), `UPDATE hub_reports SET model=? WHERE report_id=?`, model, id); err != nil {
		t.Fatal(err)
	}
	return s, owner, id, credential
}

func TestPreflightCountsOnlyApplicableQuestionKinds(t *testing.T) {
	for _, tc := range []struct {
		name       string
		choices    []string
		preflights int32
	}{
		{name: "only IQ applies", choices: []string{"Q2", "thinking", "claude_deep", "cache_force"}},
		{name: "IQ and tools apply", choices: []string{"Q2", "tools", "thinking"}, preflights: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, owner, id, credential := setup(t, tc.choices, "chat")
			answer := frozenIQAnswer(t, s, owner, id, "Q2")
			var preflights atomic.Int32
			transport := fixtureTransport(func(r *http.Request) (*http.Response, error) {
				prompt, _ := requestPrompt(t, r)
				if prompt == "hi" {
					preflights.Add(1)
				}
				return fixtureResponse(r, "最终答案: "+answer), nil
			})
			if err := RunOne(t.Context(), s, owner, id, credential, Config{DisableBankSync: true, Transport: transport}); err != nil {
				t.Fatal(err)
			}
			if got := preflights.Load(); got != tc.preflights {
				t.Errorf("预检请求为 %d，期望 %d", got, tc.preflights)
			}
			page, err := s.ListItems(t.Context(), owner, id, store.Filters{Limit: 5})
			if err != nil {
				t.Fatal(err)
			}
			var skipped int
			for _, item := range page.Items {
				if item.ItemID == "Q2" || item.ItemID == "tools" {
					continue
				}
				skipped++
				var result itemResult
				if err := json.Unmarshal(item.Result, &result); err != nil {
					t.Fatal(err)
				}
				if result.Judgment.Status != "not_applicable" || item.Attempts != 0 || result.Attempts != 0 {
					t.Errorf("不适用题目 %q 被记录为执行：状态 %s，请求次数 %d/%d", item.ItemID, result.Judgment.Status, item.Attempts, result.Attempts)
				}
			}
			if skipped == 0 {
				t.Fatal("fixture did not retain its skipped items")
			}
		})
	}
}
