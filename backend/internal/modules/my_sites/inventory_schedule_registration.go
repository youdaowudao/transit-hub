package my_sites

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"transithub/backend/internal/modules/settings"
	"transithub/backend/internal/modules/upstream"
	"transithub/backend/internal/shared/businesstime"
	"transithub/backend/internal/shared/workspacescope"
)

func registrationStatus(summary *upstream.NewAPIGroupRegistrationSummary) string {
	switch {
	case summary == nil:
		return "failed"
	case summary.Updated == 0 && summary.Unchanged == 0:
		if summary.Unconfirmed == 0 {
			return "skipped"
		}
		return "failed"
	case summary.Unconfirmed > 0:
		return "partial"
	default:
		return "success"
	}
}

func (s *InventorySchedule) runRegistration(ctx context.Context, job scheduledAccountCheck, started time.Time) settings.NewAPIGroupRegistrationRecord {
	runCtx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	summary, reason, next := s.register(runCtx, job.scope)
	finished := s.now()
	record := settings.NewAPIGroupRegistrationRecord{
		ScheduledAt: job.scheduled, StartedAt: started, FinishedAt: &finished,
		Status: registrationStatus(summary), Reason: reason, Next: next,
		NewAPIGroupRegistration: summary.ScheduledSummary(),
	}
	if summary == nil && record.Reason == "" {
		record.Reason = "本轮未能取得完整登记结果，无法确认实际更新数量。"
		record.Next = "请检查 Hub 后端登记记录。"
	}
	if summary != nil && summary.Unconfirmed == 0 {
		record.NewAPIGroupRegistration.Issues = nil
	}
	return record
}

func (s *InventorySchedule) RecentNewAPIGroupRegistration(ctx context.Context, scope workspacescope.Scope) (*settings.NewAPIGroupRegistrationRecord, error) {
	now := s.now().In(businesstime.Location())
	keys := []string{registrationKey(scope, businesstime.DateAt(now)), registrationKey(scope, businesstime.DateAt(now.AddDate(0, 0, -1)))}
	values, err := s.markers.read(ctx, keys)
	if err != nil {
		return nil, err
	}
	if len(values) != len(keys) {
		return nil, errors.New("incomplete registration records")
	}
	var latest *settings.NewAPIGroupRegistrationRecord
	for day, value := range values {
		if value == nil {
			continue
		}
		raw, ok := value.(string)
		var record settings.NewAPIGroupRegistrationRecord
		if !ok || json.Unmarshal([]byte(raw), &record) != nil || record.ScheduledAt.IsZero() || record.StartedAt.Before(record.ScheduledAt) ||
			businesstime.DateAt(record.ScheduledAt) != businesstime.DateAt(now.AddDate(0, 0, -day)) {
			return nil, errors.New("invalid registration record")
		}
		summary := record.NewAPIGroupRegistration
		if record.Status == "running" {
			if record.FinishedAt != nil || summary != nil {
				return nil, errors.New("invalid running registration")
			}
			if now.Sub(record.StartedAt) > 150*time.Second {
				record.Status = "unknown"
				record.Reason = "上次登记结果尚未确认，本轮不会重复发送。"
				record.Next = "请检查 Hub 后端登记记录。"
			}
		} else {
			if record.FinishedAt == nil || record.FinishedAt.Before(record.StartedAt) || record.Status != registrationStatus(summary) ||
				summary == nil && record.Reason == "" || summary != nil && (summary.Updated < 0 || summary.Unchanged < 0 || summary.Unconfirmed < 0) {
				return nil, errors.New("incomplete registration result")
			}
		}
		if latest == nil || record.StartedAt.After(latest.StartedAt) {
			latest = &record
		}
	}
	return latest, nil
}
