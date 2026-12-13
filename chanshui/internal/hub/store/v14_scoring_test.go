package store

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/kiss-kedaya/chanshui/internal/api"
	"github.com/kiss-kedaya/chanshui/internal/hub/questions"
)

func TestV14RetryNonScoringItemClearsFinalScoreButKeepsOtherPart(t *testing.T) {
	for _, tc := range []struct {
		version string
		stop    string
	}{
		{api.HubScoringVersionV15, "cancelled"},
		{api.HubScoringVersionV15, "interrupted"},
		{api.HubScoringVersionV14, "cancelled"},
		{api.HubScoringVersionV14, "interrupted"},
		{api.HubScoringVersionV13, "cancelled"},
	} {
		t.Run(tc.version+"/"+tc.stop, func(t *testing.T) {
			s := memoryStore(t)
			ctx := t.Context()
			id := strings.Repeat("b", 32)
			req := createRequest(id)
			knowledgeID := questions.CurrentKnowledge()[0].ID
			req.SelectedQuestionIDs = []string{"Q2", knowledgeID}
			if _, err := s.CreateReport(ctx, testOwner, req); err != nil {
				t.Fatal(err)
			}
			if err := s.BeginRun(ctx, testOwner, id); err != nil {
				t.Fatal(err)
			}
			if err := s.SaveItem(ctx, testOwner, id, "Q2", "done", map[string]any{"judgment": map[string]any{"status": "known", "earned": 10}}, 1); err != nil {
				t.Fatal(err)
			}
			if err := s.SaveItem(ctx, testOwner, id, knowledgeID, "error", map[string]any{"judgment": map[string]any{"status": "unknown"}, "error": "fixture failed"}, 2); err != nil {
				t.Fatal(err)
			}
			parts := []map[string]any{{"key": "iq", "known": true, "points": 100, "max_points": 100, "contribution": 100, "applicable": true}}
			total := map[string]any{"score": 100, "max": 100, "complete": true, "parts": parts}
			summary := map[string]any{"complete": false, "totalScore": 100, "total": total, "parts": parts, "verdict": map[string]any{"scoring_version": tc.version, "total": total}}
			if tc.version == api.HubScoringVersionV15 {
				v := summary["verdict"].(map[string]any)
				v["channel"], v["capability"] = map[string]any{"score": 100}, map[string]any{"score": 100}
			}
			if err := s.Finish(ctx, testOwner, id, "partial", summary, nil); err != nil {
				t.Fatal(err)
			}
			if _, err := s.RetryReport(ctx, testOwner, RetryRequest{ReportID: id, RetryID: strings.Repeat("c", 32), ItemIDs: []string{knowledgeID}}); err != nil {
				t.Fatal(err)
			}
			check := func(stage string) {
				r, err := s.Report(ctx, testOwner, id)
				if err != nil {
					t.Fatal(err)
				}
				var m map[string]any
				if err := json.Unmarshal(r.Summary.Summary, &m); err != nil {
					t.Fatal(err)
				}
				want := any(nil)
				if tc.version == api.HubScoringVersionV13 {
					want = float64(100)
				}
				if m["totalScore"] != want || m["complete"] != false {
					t.Fatalf("%s: incorrect summary: %v", stage, m)
				}
				v := m["verdict"].(map[string]any)
				if v["channel"] != nil || v["capability"] != nil {
					t.Fatalf("stale scores at %s", stage)
				}
				for _, parent := range []map[string]any{m, m["verdict"].(map[string]any)} {
					total := parent["total"].(map[string]any)
					part := total["parts"].([]any)[0].(map[string]any)
					if total["score"] != want || part["known"] != true || part["contribution"] != float64(100) || (api.UsesHubV14Scoring(tc.version) && total["complete"] != false) {
						t.Fatalf("%s: previous earned points or final clearing wrong: %v", stage, total)
					}
				}
			}
			check("retry queued")
			if tc.stop == "interrupted" {
				if err := s.FinishInterrupted(ctx, testOwner, id, nil); err != nil {
					t.Fatal(err)
				}
			} else {
				if err := s.CancelQueued(ctx, testOwner, id); err != nil {
					t.Fatal(err)
				}
			}
			check(tc.stop)
		})
	}
}
