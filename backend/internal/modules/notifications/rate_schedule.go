package notifications

import (
	"context"
	"fmt"
	"time"
)

var rateZone = time.FixedZone("Asia/Singapore", 8*3600)

type RateSchedule struct {
	Enabled       bool       `json:"enabled"`
	Start         string     `json:"start"`
	End           string     `json:"end"`
	IntervalHours int        `json:"intervalHours"`
	ShownThrough  *time.Time `json:"shownThrough"`
}

type rateSettingsResponse struct {
	WorkspaceAdminAccountID string        `json:"workspaceAdminAccountId"`
	ServerTime              time.Time     `json:"serverTime"`
	RateSchedule            *RateSchedule `json:"rateSchedule"`
}

func readRateSchedule(enabled bool, start, end, hours int, shown *time.Time) *RateSchedule {
	if start < 0 || start >= end || end > 1440 || hours < 1 || hours > 24 {
		return nil
	}
	format := func(m int) string { return fmt.Sprintf("%02d:%02d", m/60, m%60) }
	return &RateSchedule{Enabled: enabled, Start: format(start), End: format(end), IntervalHours: hours, ShownThrough: shown}
}

func (s RateSchedule) minutes() (int, int, bool) {
	start, a := signupRiskClock(s.Start)
	end, b := signupRiskClock(s.End)
	if s.End == "24:00" {
		end, b = 1440, true
	}
	return start, end, a && b && start < end && s.IntervalHours >= 1 && s.IntervalHours <= 24
}

type rateSlot struct {
	From  time.Time `json:"from"`
	Until time.Time `json:"until"`
}

func rateMidnight(t time.Time) time.Time {
	y, m, d := t.In(rateZone).Date()
	return time.Date(y, m, d, 0, 0, 0, 0, rateZone)
}

// Return the previous day's final cutoff even if no slot is due yet.
func rateReportSlots(day time.Time, s RateSchedule, now time.Time) ([]rateSlot, time.Time) {
	start, end, ok := s.minutes()
	if !ok {
		return nil, time.Time{}
	}
	step := 60 * s.IntervalHours
	last := start + (end-start-1)/step*step
	first := day.AddDate(0, 0, -1).Add(time.Duration(last) * time.Minute)
	from := first
	slots := []rateSlot{}
	for i := start; i < end; i += step {
		until := day.Add(time.Duration(i) * time.Minute)
		if until.After(now) {
			break
		}
		slots = append(slots, rateSlot{From: from, Until: until})
		from = until
	}
	return slots, first
}

func (s *Service) saveRateSettings(ctx context.Context, user, ws string, enabled bool, start, end, hours int) (rateSettingsResponse, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	tx, err := s.repository.beginWrite(ctx, user, ws)
	if err != nil {
		return rateSettingsResponse{}, err
	}
	defer tx.Rollback(ctx)
	var shown *time.Time
	result := rateSettingsResponse{WorkspaceAdminAccountID: ws}
	err = tx.QueryRow(ctx, `INSERT INTO site_notification_preferences(user_id,admin_account_id,rate_enabled,rate_start_minute,rate_end_minute,rate_interval_hours)
 VALUES($1,$2,$3,$4,$5,$6) ON CONFLICT(user_id,admin_account_id) DO UPDATE SET
 rate_enabled=EXCLUDED.rate_enabled,rate_start_minute=EXCLUDED.rate_start_minute,rate_end_minute=EXCLUDED.rate_end_minute,rate_interval_hours=EXCLUDED.rate_interval_hours
 RETURNING rate_shown_through,clock_timestamp()`, user, ws, enabled, start, end, hours).Scan(&shown, &result.ServerTime)
	if err != nil {
		return rateSettingsResponse{}, storageFailure(ws, "保存当前工作区的涨跌报表时间", err)
	}
	result.RateSchedule = readRateSchedule(enabled, start, end, hours, shown)
	if err = tx.Commit(ctx); err != nil {
		return rateSettingsResponse{}, commitFailure(ws, "当前工作区涨跌报表时间", err)
	}
	return result, nil
}

func (s *Service) saveRateShown(ctx context.Context, user, ws string, until time.Time) (time.Time, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	tx, err := s.repository.beginWrite(ctx, user, ws)
	if err != nil {
		return time.Time{}, err
	}
	defer tx.Rollback(ctx)
	var start, end, hours int
	var shown, now time.Time
	// Validate the row actually locked by the upsert, including concurrent first inserts.
	// A stale cutoff rolls back the entire statement, even when there was no previous row.
	err = tx.QueryRow(ctx, `INSERT INTO site_notification_preferences(user_id,admin_account_id,rate_shown_through)
 VALUES($1,$2,$3) ON CONFLICT(user_id,admin_account_id) DO UPDATE SET
 rate_shown_through=GREATEST(site_notification_preferences.rate_shown_through,EXCLUDED.rate_shown_through)
 RETURNING rate_start_minute,rate_end_minute,rate_interval_hours,rate_shown_through,clock_timestamp()`, user, ws, until).Scan(&start, &end, &hours, &shown, &now)
	if err != nil {
		return time.Time{}, storageFailure(ws, "保存涨跌报表展示进度", err)
	}
	minute := int(until.Sub(rateMidnight(until)) / time.Minute)
	if until.After(now) || minute < start || minute >= end || hours < 1 || (minute-start)%(60*hours) != 0 {
		return time.Time{}, invalidRequest(ws, "这期涨跌报表尚未到时或不在当前时间表内，未记录展示进度，请重新读取报表核对截止时刻")
	}
	if err = tx.Commit(ctx); err != nil {
		return time.Time{}, commitFailure(ws, "涨跌报表展示进度", err)
	}
	return shown, nil
}
