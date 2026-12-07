package engine

import (
	"context"
	"slices"
	"sync"

	"github.com/kiss-kedaya/chanshui/internal/gateway"
	"github.com/kiss-kedaya/chanshui/internal/hub/questions"
)

type probeJob struct {
	definition   questions.Definition
	conversation bool
	run          func() error
}

// Limited attempts are allocated in the same order as before. A later batch
// cannot spend any of the earlier batch's remaining attempts.
func runProbeBatches(ctx context.Context, concurrency int, fail func(error), batches ...[]probeJob) {
	for _, batch := range batches {
		jobs := make(chan probeJob)
		var workers sync.WaitGroup
		for i := 0; i < min(len(batch), concurrency); i++ {
			workers.Add(1)
			go func() {
				defer workers.Done()
				for job := range jobs {
					if ctx.Err() != nil {
						return
					}
					if err := job.run(); err != nil {
						if ctx.Err() == nil {
							fail(err)
						}
						return
					}
				}
			}()
		}
	dispatch:
		for _, job := range batch {
			select {
			case jobs <- job:
			case <-ctx.Done():
				break dispatch
			}
		}
		close(jobs)
		workers.Wait()
	}
}

type probeDependencies struct {
	pending      map[string]questions.Definition
	conversation bool
	thinkCount   int
	compatible   int
	seedReady    bool
	deepReady    bool
}

func (d *probeDependencies) include(def questions.Definition) {
	switch def.Kind {
	case "iq":
		if !questions.IsOriginalQuestion(def) {
			return
		}
	case "tools", "web":
	case "thinking":
		d.thinkCount++
		if questions.Compatible(def) {
			d.compatible++
		}
	default:
		return
	}
	d.pending[def.ID] = def
}

func (d *probeDependencies) ready(ctx context.Context, cfg Config, claude, deepSeek bool, waiting []probeJob) int {
	var preferredPending, otherPending, toolsOrWebPending, thinkingPending bool
	for id, def := range d.pending {
		switch def.Kind {
		case "iq":
			if id == "Q6" || id == "Q7" {
				preferredPending = true
			} else {
				otherPending = true
			}
		case "tools", "web":
			toolsOrWebPending = true
		case "thinking":
			thinkingPending = true
		}
	}
	if claude && d.compatible > 0 && !d.seedReady && ctx.Err() == nil {
		d.seedReady, d.deepReady = cfg.dependencies.fixSeed(preferredPending, otherPending, d.thinkCount == 1)
	}
	return slices.IndexFunc(waiting, func(job probeJob) bool {
		switch job.definition.Kind {
		case "thinking":
			return !claude || d.seedReady || !questions.Compatible(job.definition)
		case "claude_deep":
			return !claude || d.deepReady || !thinkingPending
		case "deepseek_official":
			return !deepSeek || !toolsOrWebPending
		case "cache":
			return cfg.isRetry || !d.conversation
		default:
			return true
		}
	})
}

func runReadyProbes(ctx context.Context, concurrency int, model string, cfg Config, conversation []questions.Generated, saved <-chan string, fail func(error), batches ...[]probeJob) {
	deps := probeDependencies{pending: make(map[string]questions.Definition), conversation: len(conversation) > 0}
	for _, q := range conversation {
		deps.include(q.Definition)
	}
	var waiting []probeJob
	for _, batch := range batches {
		for _, job := range batch {
			deps.include(job.definition)
			waiting = append(waiting, job)
		}
	}
	jobs := make(chan probeJob)
	maxWorkers := min(len(waiting), concurrency)
	completed := make(chan bool, maxWorkers)
	var workers sync.WaitGroup
	for i := 0; i < maxWorkers; i++ {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for job := range jobs {
				if ctx.Err() != nil {
					return
				}
				if err := job.run(); err != nil {
					if ctx.Err() == nil {
						fail(err)
					}
					return
				}
				select {
				case completed <- job.conversation:
				case <-ctx.Done():
					return
				}
			}
		}()
	}
	defer func() {
		close(jobs)
		workers.Wait()
	}()
	claude, deepSeek := gateway.IsClaude(model), gateway.IsDeepSeek(model)
	active := 0
	for (len(waiting) > 0 || active > 0) && ctx.Err() == nil {
		var dispatch chan<- probeJob
		var next probeJob
		index := -1
		if active < maxWorkers {
			index = deps.ready(ctx, cfg, claude, deepSeek, waiting)
			if index >= 0 {
				dispatch, next = jobs, waiting[index]
			}
		}
		select {
		case dispatch <- next:
			waiting = slices.Delete(waiting, index, index+1)
			active++
		case id := <-saved:
			delete(deps.pending, id)
		case wasConversation := <-completed:
			if wasConversation {
				deps.conversation = false
			}
			active--
		case <-ctx.Done():
			return
		}
	}
}
