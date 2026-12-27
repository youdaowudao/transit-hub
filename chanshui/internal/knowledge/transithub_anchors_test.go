package knowledge

import "testing"

func TestTransitHubTaggedModelCutoff(t *testing.T) {
	if got := expectedMinCutoff("openai/[vip]gpt-6.3-astra"); got != "2025-10-04" {
		t.Fatalf("tagged GPT cutoff = %q, want 2025-10-04", got)
	}
}

func TestTransitHubAnchors(t *testing.T) {
	authors := Anchors
	Anchors = transitHubAnchors
	t.Cleanup(func() { Anchors = authors })
	if len(Anchors) != 27 {
		t.Fatalf("expected all 27 effective TransitHub questions, got %d", len(Anchors))
	}
	seen := map[string]bool{}
	for i, p := range Anchors {
		if p.at().IsZero() || (i > 0 && Anchors[i-1].HappenedAt > p.HappenedAt) || seen[p.ID] {
			t.Fatalf("unsorted date or duplicate question: %s", p.ID)
		}
		seen[p.ID] = true
		kinds := map[string]int{}
		for j, ch := range p.Choices {
			kinds[ch.Kind]++
			if ch.Letter != string(rune('A'+j)) || ch.Text == "" {
				t.Fatalf("invalid choice in %s", p.ID)
			}
			if got := judge(p, "最终答案: "+ch.Text); got.Kind != ch.Kind {
				t.Fatalf("%s free-text %q: got %s, want %s", p.ID, ch.Text, got.Kind, ch.Kind)
			}
		}
		if len(p.Choices) != 4 || kinds[kindKnow] != 1 || kinds[kindWrong] != 2 || kinds[kindUnknown] != 1 || len(p.Accept) == 0 || len(p.Wrong) == 0 {
			t.Fatalf("invalid choices or keywords in %s", p.ID)
		}
	}
	s := newSearch()
	first, ok := s.next()
	if !ok || first.ID != "mamdani" || first.HappenedAt != "2025-11-04" || first.Event != "弗吉尼亚州长选举" {
		t.Fatalf("expected Virginia election as fixed first probe, got %s %s %s", first.ID, first.HappenedAt, first.Event)
	}
	correct := judge(first, "最终答案: Abigail Spanberger")
	wrong := judge(first, "最终答案: Winsome Earle-Sears")
	if !correct.OK || correct.Kind != kindKnow || wrong.OK || wrong.Kind != kindWrong {
		t.Fatalf("unexpected first probe scoring: correct=%s wrong=%s", correct.Kind, wrong.Kind)
	}
	s.apply(first, correct.Kind, correct.Answer)
	if got := s.lo.Format("2006-01-02"); got != "2025-11-04" {
		t.Fatalf("knowledge lower bound = %s", got)
	}
}
