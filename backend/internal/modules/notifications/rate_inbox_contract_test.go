package notifications

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"transithub/backend/internal/shared/authctx"
)

type inboxContract struct {
	Workspace    string `json:"workspaceAdminAccountId"`
	RateSchedule struct {
		Enabled       bool
		Start, End    string
		IntervalHours int
		ShownThrough  *time.Time
	}
	ShownThrough    *time.Time
	IntervalSeconds int
	Slots           []struct{ From, Until time.Time }
	Items           []struct {
		ID, Direction, Unit, GroupName string
		Before, After, Percent         *float64
	}
}

func TestRateInboxContractPostgres(t *testing.T) {
	pool := signupRiskPool(t)
	ctx := t.Context()
	_, err := pool.Exec(ctx, `ALTER TABLE upstream_sites ADD COLUMN user_id text, ADD COLUMN admin_account_id text, ADD COLUMN enabled boolean;
 INSERT INTO site_notification_preferences(user_id,admin_account_id,poll_interval_seconds) VALUES ('user','workspace',420)`)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	svc := NewService(NewRepository(pool))
	RegisterRoutes(mux, svc)
	request := func(t *testing.T, path, body string, status int) inboxContract {
		t.Helper()
		method := "GET"
		if body != "" {
			method = "PUT"
		}
		r := httptest.NewRequest(method, "/api/notifications/"+path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r.WithContext(authctx.WithUserID(ctx, "user")))
		if w.Code != status {
			t.Fatalf("%s: expected %d got %d", path, status, w.Code)
		}
		var result inboxContract
		if status == 200 {
			if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil || result.Workspace != "workspace" {
				t.Fatalf("invalid %s result: %v", path, err)
			}
		}
		return result
	}
	const prefs = "preferences?workspaceAdminAccountId=workspace"
	const day = "rate-reports?workspaceAdminAccountId=workspace&date=2025-07-03"
	const settings = `{"workspaceAdminAccountId":"workspace","enabled":true,"start":"09:00","end":"24:00","intervalHours":%d}`
	t.Run("existing preferences", func(t *testing.T) {
		p := request(t, prefs, "", 200)
		s := p.RateSchedule
		if p.IntervalSeconds != 420 || !s.Enabled || s.Start != "09:00" || s.End != "24:00" || s.IntervalHours != 4 || s.ShownThrough != nil {
			t.Fatal("missing default schedule or old notification settings lost")
		}
	})
	t.Run("all events including overnight received late and inactive", func(t *testing.T) {
		for i := 0; i < 54; i++ {
			item := notificationProducerInput(fmt.Sprintf("rate-%d", i), LevelNormal)
			item.Kind = "upstream.group_rate_changed"
			item.SubjectType = "upstream_site"
			item.DiscoveredAt = time.Date(2025, 7, 2, 12, 59, 50, 0, time.UTC)
			if i == 1 {
				item.Level = LevelUrgent
			}
			item.Content.Details = []Detail{{"网站", "站点"}, {"分组", "GPT"}, {"上游倍率", "0.8×变为0.88×"}, {"接入判断", "按登记分组判断"}, {"变动前成本", "0.08"}, {"变动后成本", "0.088"}}
			if i == 2 {
				item.Content.Details = item.Content.Details[:4]
			}
			id, ok, err := svc.Publish(ctx, item)
			if err != nil || !ok {
				t.Fatal("publish fixture", err)
			}
			// i=0 is outside the first slot, i=1 exactly at 21:00 (UTC+8).
			if _, err = pool.Exec(ctx, `UPDATE site_notifications SET created_at='2025-07-02 12:59:59Z'::timestamptz + $2::int * interval '1 second' WHERE id=$1`, id, i); err != nil {
				t.Fatal(err)
			}
		}
		d := request(t, day, "", 200)
		if len(d.Slots) != 4 || len(d.Items) != 53 {
			t.Fatalf("expected 4 slots and 53 events, got %d/%d", len(d.Slots), len(d.Items))
		}
		for i, s := range d.Slots {
			if !s.Until.Equal(time.Date(2025, 7, 3, 1+4*i, 0, 0, 0, time.UTC)) || s.Until.Sub(s.From) != []time.Duration{12 * time.Hour, 4 * time.Hour, 4 * time.Hour, 4 * time.Hour}[i] {
				t.Fatal("gap or incorrect daily boundaries")
			}
		}
		raw := 0
		for _, row := range d.Items {
			if row.GroupName != "GPT" || row.Direction != "up" || row.Percent == nil || math.Abs(*row.Percent-10) > 1e-7 || row.Before == nil || row.After == nil {
				t.Fatal("rate not interpreted")
			}
			if row.Unit == "raw" && *row.Before == 0.8 && *row.After == 0.88 {
				raw++
				continue
			}
			if row.Unit != "cost" || *row.Before != 0.08 || *row.After != 0.088 {
				t.Fatal("wrong historical cost")
			}
		}
		if raw != 1 {
			t.Fatal("legacy cost was silently rewritten")
		}
		for _, i := range []int{2, 1, 2} {
			s := request(t, "rate-report-shown", fmt.Sprintf(`{"workspaceAdminAccountId":"workspace","until":"%s"}`, d.Slots[i].Until.Format(time.RFC3339)), 200)
			if s.ShownThrough == nil || !s.ShownThrough.Equal(d.Slots[2].Until) {
				t.Fatal("display marker regressed")
			}
		}
		var n int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM site_notifications WHERE read_at IS NOT NULL OR reminder_completed_at IS NOT NULL`).Scan(&n); err != nil || n != 0 {
			t.Fatal("view marker altered notification progress")
		}
	})
	t.Run("settings isolation", func(t *testing.T) {
		request(t, "rate-reports?workspaceAdminAccountId=foreign-workspace", "", 409)
		request(t, "rate-report-settings", fmt.Sprintf(settings, 0), 400)
		request(t, "rate-report-settings", fmt.Sprintf(settings, 6), 200)
		if s := request(t, prefs, "", 200); s.IntervalSeconds != 420 || s.RateSchedule.IntervalHours != 6 {
			t.Error("ordinary interval changed")
		}
		if s := request(t, day, "", 200); len(s.Slots) != 3 {
			t.Fatal("six-hour schedule must yield three slots")
		}
		request(t, "rate-report-shown", `{"workspaceAdminAccountId":"workspace","until":"2025-07-03T13:00:00+08:00"}`, 400)
		request(t, "rate-report-shown", `{"workspaceAdminAccountId":"workspace","until":"2025-07-03T21:00:01+08:00"}`, 400)
		request(t, "rate-report-shown", `{"workspaceAdminAccountId":"foreign-workspace","until":"2025-07-03T21:00:00+08:00"}`, 409)
	})
}

func TestRateInboxConcurrentFirstSavePostgres(t *testing.T) {
	pool := signupRiskPool(t)
	ctx := t.Context()
	s := NewService(NewRepository(pool))
	const user, workspace = "user", "workspace"
	early := time.Date(2025, 7, 3, 9, 0, 0, 0, rateZone)
	late := early.Add(12 * time.Hour)
	if _, err := s.saveRateShown(ctx, user, workspace, early.Add(time.Minute)); err == nil {
		t.Fatal("off-schedule cutoff should roll back")
	}
	var count int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM site_notification_preferences").Scan(&count); err != nil || count != 0 {
		t.Fatal("failed first write created a preference")
	}
	if p, err := s.Preferences(ctx, user, workspace); err != nil || p.RateSchedule == nil || !p.RateSchedule.Enabled || p.RateSchedule.IntervalHours != 4 || p.RateSchedule.ShownThrough != nil {
		t.Fatal("no-row defaults missing")
	}
	results := make(chan error, 4)
	for _, at := range []time.Time{early, late} {
		go func() {
			_, err := s.saveRateShown(ctx, user, workspace, at)
			results <- err
		}()
	}
	go func() {
		_, err := s.SavePreferences(ctx, user, workspace, 8)
		results <- err
	}()
	go func() {
		_, err := s.saveRateSettings(ctx, user, workspace, false, 540, 1440, 6)
		results <- err
	}()
	for range 4 {
		if err := <-results; err != nil {
			t.Error("concurrent first write failed", err)
		}
	}
	p, err := s.Preferences(ctx, user, workspace)
	if err != nil || p.IntervalSeconds != 480 || p.RateSchedule == nil || p.RateSchedule.Enabled || p.RateSchedule.IntervalHours != 6 || p.RateSchedule.ShownThrough == nil || !p.RateSchedule.ShownThrough.Equal(late) {
		t.Fatal("concurrent upsert overwrote an independent preference or regressed progress")
	}
}
