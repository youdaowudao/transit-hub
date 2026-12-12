package my_sites

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"transithub/backend/internal/modules/settings"
	"transithub/backend/internal/modules/upstream"
	"transithub/backend/internal/shared/businesstime"
	"transithub/backend/internal/shared/workspacescope"
)

func registrationScheduleFixture(now *time.Time, markers accountCheckMarkers) (*InventorySchedule, *settings.MainAccountCheckWorkspace) {
	scope := workspacescope.Scope{UserID: "user", AdminAccountID: "workspace", CreatedAt: "2026-09-01T00:00:00Z"}
	cfg := &scheduleConfigFake{items: []settings.MainAccountCheckWorkspace{{
		Scope: scope, HasRegistrationCandidates: true, Registration: settings.NewAPIGroupRegistrationConfig{Enabled: true, Time: "05:30"},
	}}}
	return &InventorySchedule{configs: cfg, markers: markers, now: func() time.Time { return *now }, wake: make(chan struct{}, 1)}, &cfg.items[0]
}

func TestInventoryScheduleRegistrationDailyGuard(t *testing.T) {
	ctx := t.Context()
	now := time.Date(2026, 12, 2, 5, 30, 0, 0, businesstime.Location())
	markers := &scheduleMarkersFake{values: map[string]string{}}
	calls := 0
	run := func(ctx context.Context, scope workspacescope.Scope) (*upstream.NewAPIGroupRegistrationSummary, string, string) {
		calls++
		if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > 90*time.Second || scope.AdminAccountID != "workspace" {
			t.Fatal("missing bounded workspace context")
		}
		return &upstream.NewAPIGroupRegistrationSummary{Updated: 1}, "", ""
	}
	s, _ := registrationScheduleFixture(&now, markers)
	s.register = run
	s.collect(ctx, now.Add(-time.Minute))
	if len(s.queue) != 0 {
		t.Fatal("replayed missed minute")
	}
	s.collect(ctx, now)
	job, ok := s.pop()
	if !ok || !job.registration {
		t.Fatal("disabled account check suppressed registration")
	}
	s.run(ctx, job)
	s.run(ctx, job)
	if calls != 1 || len(markers.values) != 1 {
		t.Fatal("same-day duplicate")
	}
	s, cfg := registrationScheduleFixture(&now, markers)
	s.register = run
	cfg.Registration.Time = "06:30"
	now = now.Add(time.Hour)
	s.collect(ctx, now)
	job, ok = s.pop()
	if !ok {
		t.Fatal("changed slot missing")
	}
	s.run(ctx, job)
	if calls != 1 {
		t.Fatal("restart or time change repeated registration")
	}
	now = now.AddDate(0, 0, 1)
	s.collect(ctx, now)
	job, ok = s.pop()
	if !ok {
		t.Fatal("next day missing")
	}
	s.run(ctx, job)
	if calls != 2 || len(markers.values) != 2 {
		t.Fatal("next day blocked")
	}
	got, err := s.RecentNewAPIGroupRegistration(ctx, cfg.Scope)
	if err != nil || got == nil || !got.ScheduledAt.Equal(now) || got.Status != "success" {
		t.Fatalf("latest registration: %+v %v", got, err)
	}
}

func TestInventoryScheduleRegistrationRechecksBeforeClaim(t *testing.T) {
	for _, name := range []string{"no candidates", "invalid", "disabled", "closed in queue", "moved in queue", "rebuilt", "cross midnight", "redis", "shutdown"} {
		t.Run(name, func(t *testing.T) {
			now := time.Date(2026, 12, 2, 5, 30, 0, 0, businesstime.Location())
			markers := &scheduleMarkersFake{values: map[string]string{}}
			s, cfg := registrationScheduleFixture(&now, markers)
			s.register = func(context.Context, workspacescope.Scope) (*upstream.NewAPIGroupRegistrationSummary, string, string) {
				t.Fatal("registration ran despite precondition")
				return nil, "", ""
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			switch name {
			case "no candidates":
				cfg.HasRegistrationCandidates = false
			case "invalid":
				cfg.RegistrationError = "bad config"
			case "disabled":
				cfg.Registration.Enabled = false
			}
			s.collect(ctx, now)
			job, ok := s.pop()
			if name == "no candidates" || name == "invalid" || name == "disabled" {
				if ok {
					t.Fatal("invalid queue admission")
				}
				return
			}
			if !ok {
				t.Fatal("missing due registration")
			}
			switch name {
			case "closed in queue":
				cfg.Registration.Enabled = false
			case "moved in queue":
				cfg.Registration.Time = "05:31"
			case "rebuilt":
				cfg.Scope.CreatedAt = "2026-12-02T00:00:00Z"
			case "cross midnight":
				now = now.AddDate(0, 0, 1)
			case "redis":
				markers.fail = true
			case "shutdown":
				cancel()
			}
			s.run(ctx, job)
			if len(markers.values) != 0 {
				t.Fatal("unstarted registration consumed a slot")
			}
		})
	}
}

type registrationSaveFailure struct{ *scheduleMarkersFake }

func (registrationSaveFailure) complete(context.Context, string, []byte, []byte) error {
	return errors.New("fixture")
}

func TestInventoryScheduleRegistrationRecentOutcomes(t *testing.T) {
	for _, tc := range []struct {
		name, status string
		summary      *upstream.NewAPIGroupRegistrationSummary
	}{
		{"none", "skipped", &upstream.NewAPIGroupRegistrationSummary{}},
		{"all failed", "failed", &upstream.NewAPIGroupRegistrationSummary{Unconfirmed: 2}},
		{"partial", "partial", &upstream.NewAPIGroupRegistrationSummary{Unchanged: 1, Unconfirmed: 1}},
		{"success note", "success", &upstream.NewAPIGroupRegistrationSummary{Updated: 1, Issues: []upstream.NewAPIGroupRegistrationIssue{{Detail: "success"}}}},
		{"interrupted", "failed", nil},
		{"lost completion", "running", &upstream.NewAPIGroupRegistrationSummary{Updated: 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			now := time.Date(2026, 12, 2, 5, 30, 0, 0, businesstime.Location())
			markers := &scheduleMarkersFake{values: map[string]string{}}
			s, cfg := registrationScheduleFixture(&now, markers)
			if tc.name == "lost completion" {
				s.markers = registrationSaveFailure{markers}
			}
			if got, err := s.RecentNewAPIGroupRegistration(ctx, cfg.Scope); err != nil || got != nil {
				t.Fatal("invented recent result")
			}
			s.register = func(context.Context, workspacescope.Scope) (*upstream.NewAPIGroupRegistrationSummary, string, string) {
				if tc.summary == nil {
					return nil, "无法读取主站名单", "请检查主站连接"
				}
				return tc.summary, "", ""
			}
			s.collect(ctx, now)
			job, ok := s.pop()
			if !ok {
				t.Fatal("missing registration")
			}
			s.run(ctx, job)
			got, err := s.RecentNewAPIGroupRegistration(ctx, cfg.Scope)
			if err != nil || got == nil || got.Status != tc.status || (got.NewAPIGroupRegistration == nil) != (tc.status == "running" || tc.summary == nil) {
				t.Fatalf("result %+v err=%v", got, err)
			}
			if tc.summary == nil && got.Reason != "无法读取主站名单" {
				t.Fatal("lost batch error")
			}
			if tc.status == "success" && len(got.NewAPIGroupRegistration.Issues) > 0 {
				t.Fatal("success note stored as failure")
			}
			if tc.status == "running" {
				now = now.Add(151 * time.Second)
				got, err = s.RecentNewAPIGroupRegistration(ctx, cfg.Scope)
				if err != nil || got == nil || got.Status != "unknown" || got.NewAPIGroupRegistration != nil {
					t.Fatal("lost completion shown as success")
				}
			}
		})
	}
}

func TestInventoryScheduleRegistrationOldAccountRecord(t *testing.T) {
	now := time.Date(2026, 12, 2, 5, 30, 0, 0, businesstime.Location())
	markers := &scheduleMarkersFake{values: map[string]string{}}
	s, cfg := registrationScheduleFixture(&now, markers)
	raw, _ := json.Marshal(map[string]any{"scheduledAt": now, "startedAt": now, "finishedAt": now, "status": "success", "confirmedActive": 1, "newAPIGroupRegistration": map[string]int{"updated": 1}})
	markers.values[accountCheckKey(cfg.Scope, businesstime.DateAt(now), 0)] = string(raw)
	record, err := s.RecentMainAccountCheck(t.Context(), cfg.Scope)
	if err != nil || record == nil || record.ConfirmedActive != 1 {
		t.Fatal("old check was lost")
	}
	out, _ := json.Marshal(record)
	var fields map[string]any
	if json.Unmarshal(out, &fields) != nil || fields["newAPIGroupRegistration"] != nil {
		t.Fatal("old registration data surfaced")
	}
	if recent, err := s.RecentNewAPIGroupRegistration(t.Context(), cfg.Scope); err != nil || recent != nil {
		t.Fatal("old account record reused for registration")
	}
}
