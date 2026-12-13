package store

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/kiss-kedaya/chanshui/internal/hub/questions"
)

func TestAstraUpgradeKeepsEditsAndOnlyAddsProtocol(t *testing.T) {
	s := memoryStore(t)
	ctx := t.Context()
	if err := s.EnsureScope(ctx, testOwner); err != nil {
		t.Fatal(err)
	}
	before, err := s.Question(ctx, testOwner, "Q9")
	if err != nil {
		t.Fatal(err)
	}
	before.Title = "我编辑过的过桥题"
	before.Enabled = false
	before.Order = 876
	before, err = s.SaveQuestion(ctx, testOwner, before, before.Revision, false)
	if err != nil {
		t.Fatal(err)
	}
	var old int
	if err = s.db.QueryRow("SELECT count(*) FROM hub_questions WHERE question_id LIKE 'knowledge:%'").Scan(&old); err != nil || old != 40 {
		t.Fatal(err, old)
	}
	if _, err = s.db.Exec("DELETE FROM hub_questions WHERE question_id IN ('gpt_official','vision'); PRAGMA user_version=9"); err != nil {
		t.Fatal(err)
	}
	for n := 0; n < 2; n++ {
		if err = s.migrate(ctx); err != nil {
			t.Fatal(err)
		}
		q, err := s.Question(ctx, testOwner, "gpt_official")
		if err != nil || q.Kind != "gpt_official" || !q.Enabled || q.Revision != 1 {
			t.Fatalf("protocol unavailable or inserted twice: %+v %v", q, err)
		}
		after, err := s.Question(ctx, testOwner, "Q9")
		a, _ := json.Marshal(before)
		b, _ := json.Marshal(after)
		if err != nil || string(a) != string(b) {
			t.Error("user-edited question changed")
		}
		if _, err = s.Question(ctx, testOwner, "vision"); err == nil {
			t.Error("deleted chart was recreated")
		}
		var events int
		if err = s.db.QueryRow("SELECT count(*) FROM hub_questions WHERE question_id LIKE 'knowledge:%'").Scan(&events); err != nil || events != old {
			t.Fatal("event questions changed", err, events)
		}
	}
}

func TestAstraOptInAndExistingKnowledgeRoute(t *testing.T) {
	s := memoryStore(t)
	ctx := t.Context()
	for idx, special := range []bool{false, true} {
		id := strings.Repeat([]string{"c", "d"}[idx], 32)
		req := createRequest(id)
		req.Model = "gpt-6.3-astra"
		req.SelectedQuestionIDs = nil
		req.SelectedSectionIDs = nil
		if special {
			req.SelectedSectionIDs = []string{"gpt_official", "knowledge"}
		}
		if _, e := s.CreateReport(ctx, testOwner, req); e != nil {
			t.Fatal(e)
		}
		r, snap, e := s.LoadRun(ctx, testOwner, id)
		if e != nil {
			t.Fatal(e)
		}
		var have bool
		for _, q := range snap.Questions {
			have = have || q.Definition.Kind == "gpt_official"
		}
		if have != special || !questions.MatchesModelKnowledge(snap.Questions) || !strings.Contains(string(r.Summary.Summary), `"method":"cross_year"`) {
			t.Fatalf("opt-in or knowledge boundary changed: want=%v got=%v definitions=%d", special, have, len(snap.Questions))
		}
	}
}
