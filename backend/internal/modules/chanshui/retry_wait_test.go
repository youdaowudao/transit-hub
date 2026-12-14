package chanshui

import (
	"encoding/json"
	"testing"
	"time"
)

func TestReadRetryWaitRequiresCurrentActiveRound(t *testing.T) {
	owner := Owner{"user", "home"}
	job := &Job{info: func() ExitInfo { return ExitInfo{} }}
	s := &Service{active: &activeTask{Owner: owner, ReportID: "a", Job: job, Input: StartInput{RetryID: "round"}}}
	read := func(o Owner, id, round, status string, before runtimeSnapshot, want int64, limited bool) {
		t.Helper()
		report := map[string]any{"reportId": id, "status": status, "retry": map[string]any{"id": round}}
		s.decorateReadReport(o, id, report, before)
		if want == 0 {
			if report["retryWaitUntilMs"] != nil || report["retryRateLimited"] != nil {
				t.Fatal("wait from another run, workspace or phase", report)
			}
		} else if report["retryWaitUntilMs"] != want || report["retryRateLimited"] != limited {
			t.Fatal("missing wait or incorrect cause", report)
		}
	}
	before := s.captureRuntime(owner)
	read(owner, "a", "round", "running", before, 0, false)
	until := time.Now().Add(20 * time.Second).UnixMilli()
	for _, limited := range []bool{true, false} {
		name := "retry-wait"
		if limited {
			name = "retry-limit-wait"
		}
		raw, err := json.Marshal(map[string]any{"event": name, "untilMs": until, "v": 1})
		var event runEvent
		if err != nil || json.Unmarshal(raw, &event) != nil {
			t.Fatal("invalid test event")
		}
		job.observeRetryWait(event)
		job.observeRetryWait(runEvent{V: 1, Event: "item-saved"})
		read(owner, "a", "round", "running", before, until, limited)
	}
	other := Owner{"user", "another"}
	read(other, "a", "round", "running", s.captureRuntime(other), 0, false)
	read(owner, "b", "round", "running", before, 0, false)
	read(owner, "a", "previous", "running", before, 0, false)
	read(owner, "a", "round", "done", before, 0, false)
	s.active.CancelRequested = true
	read(owner, "a", "round", "running", s.captureRuntime(owner), 0, false)
	s.active.CancelRequested = false
	job.observeRetryWait(runEvent{V: 1, Event: "retry-wait", UntilMs: time.Now().UnixMilli()})
	read(owner, "a", "round", "running", before, 0, false)
	s.active.Job = &Job{info: job.info}
	job.observeRetryWait(runEvent{V: 1, Event: "retry-limit-wait", UntilMs: until})
	read(owner, "a", "round", "running", s.captureRuntime(owner), 0, false)
	s.active.Job.observeRetryWait(runEvent{V: 1, Event: "retry-wait", UntilMs: until})
	read(owner, "a", "round", "running", before, 0, false)
}
