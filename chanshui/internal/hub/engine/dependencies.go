package engine

import (
	"encoding/json"
	"strings"
	"sync"

	"github.com/kiss-kedaya/chanshui/internal/api"
	"github.com/kiss-kedaya/chanshui/internal/claudecheck"
	"github.com/kiss-kedaya/chanshui/internal/deepseekcheck"
	"github.com/kiss-kedaya/chanshui/internal/hub/questions"
	"github.com/kiss-kedaya/chanshui/internal/iq"
	"github.com/kiss-kedaya/chanshui/internal/thinking"
)

type dependencyState struct {
	mu        sync.Mutex
	paper     []iq.Question
	answers   map[string]api.QuestionResult
	deep      claudecheck.Options
	ds        deepseekcheck.Options
	seedFixed bool
	fixedSeed *thinking.Seed
}

func (d *dependencyState) observe(q questions.Generated, r itemResult) {
	if r.Error != "" || r.Judgment.Status == "unknown" && q.Definition.Kind != "thinking" || r.Judgment.Status == "not_applicable" {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	switch q.Definition.Kind {
	case "iq":
		raw, _ := json.Marshal(r.Evidence)
		var v api.QuestionResult
		_ = json.Unmarshal(raw, &v)
		if v.ID == "" {
			return
		}
		if v.Error != "" || v.Skipped {
			return
		}
		d.paper = append(d.paper, q.IQ())
		d.answers[v.ID] = v
		// Retain only the best usable seed, rather than duplicate every answer.
		if seed, ok := api.HubThinkingSeed(d.paper, d.answers); ok {
			chosen := d.answers[seed.ID]
			d.answers = map[string]api.QuestionResult{seed.ID: chosen}
			d.paper = []iq.Question{{ID: seed.ID, Prompt: seed.Prompt}}
		}
	case "thinking":
		raw, _ := json.Marshal(r.Evidence)
		var v thinking.Verdict
		if json.Unmarshal(raw, &v) == nil && v.Err == "" {
			d.deep = api.HubDeepOptions(v)
		}
	case "tools":
		d.ds.ToolCallID = api.HubToolID(r.Evidence)
	case "web":
		ev := asMap(r.Evidence)
		if pass, ok := ev["pass"].(bool); ok {
			d.ds.SearchPassed = &pass
			d.ds.SearchDetail, _ = ev["reason"].(string)
		}
	}
}
func (d *dependencyState) seed() *thinking.Seed {
	if d == nil {
		return nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.seedFixed {
		return d.fixedSeed
	}
	s, ok := api.HubThinkingSeed(d.paper, d.answers)
	if !ok {
		return nil
	}
	return &s
}

func (d *dependencyState) fixSeed(preferredPending, otherPending, shareWithDeep bool) (ready, deepReady bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if preferredPending {
		return false, false
	}
	seed, present := api.HubThinkingSeed(d.paper, d.answers)
	preferred := present && (seed.ID == "Q6" || seed.ID == "Q7") &&
		strings.TrimSpace(seed.Metrics.ThinkingText) != "" && strings.TrimSpace(seed.Metrics.Signature) != ""
	if otherPending && !preferred {
		return false, false
	}
	d.seedFixed = true
	if present {
		d.fixedSeed = &seed
	}
	if present && shareWithDeep {
		// These are the same fields CheckWithSeed copies into its verdict
		// before any of the replay or protocol checks run.
		d.deep = api.HubDeepOptions(thinking.Verdict{
			Signature: seed.Metrics.Signature, ThinkingText: seed.Metrics.ThinkingText,
			PriorUser: seed.Prompt, ReceivedAtMs: seed.Metrics.ReceivedAtMs,
		})
		return true, true
	}
	return true, false
}
func (d *dependencyState) options() (claudecheck.Options, deepseekcheck.Options) {
	if d == nil {
		return claudecheck.Options{}, deepseekcheck.Options{}
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.deep, d.ds
}
