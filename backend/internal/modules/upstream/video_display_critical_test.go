package upstream

import (
	"encoding/json"
	"net/http"
	"testing"
	"testing/synctest"
	"time"
)

// Exercise the public site sync and wire format without depending on the new
// Go fields. Both the saved configuration and responses follow the JSON API.
func TestVideoDisplayCritical(t *testing.T) {
	for _, video := range []bool{false, true} {
		name := "RetryUntilSuccess"
		if video {
			name = "VideoOutsideSuanliai"
		}
		t.Run(name, func(t *testing.T) {
			now := time.Date(2031, 2, 3, 15, 50, 0, 0, time.UTC)
			checks, pages := 0, 0
			p := singaporeCostPlatform(t, now, func(r *http.Request) (int, any) {
				var data any
				switch r.URL.Path {
				case "/api/user/self":
					data = map[string]any{"id": 42, "quota": 2796937, "used_quota": 627721}
				case "/api/log/self/stat":
					data = map[string]any{"quota": 519851}
				case "/api/status":
					checks++
					if r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" || r.Header.Get("New-Api-User") != "" {
						t.Error("public check carried identity")
					}
					if deadline, ok := r.Context().Deadline(); !ok || time.Until(deadline) > 3*time.Second {
						t.Error("missing bounded deadline")
					}
					if checks == 1 {
						return 504, map[string]any{"success": false, "message": "fixture unavailable"}
					}
					if checks == 2 {
						data = map[string]any{"quota_per_unit": 500000, "quota_display_type": "CNY"}
						break
					}
					data = map[string]any{"quota_per_unit": 500000, "quota_display_type": "CNY", "usd_exchange_rate": 7.3}
				case "/api/log/self":
					pages++
					kind := 2
					if r.URL.Query().Get("type") == "6" {
						kind = 6
					}
					row := map[string]any{"created_at": now.Unix() - 10, "type": kind, "quota": 519851, "task_id": "video-task"}
					data = map[string]any{"items": []any{row}, "total": 1}
				default:
					return 404, map[string]any{"success": false}
				}
				return 200, map[string]any{"success": true, "data": data}
			})
			p.now = func() time.Time { return now }
			site := newTestSite("site", "user", "workspace", 1, &Session{Platform: PlatformNewAPI, BaseURL: "https://fit.fixture.invalid", UserID: "42", AccessToken: "synthetic", QuotaPerUnit: 500000})
			site.Platform = PlatformNewAPI
			if video {
				if err := json.Unmarshal([]byte(`{"videoSite":true,"balanceThreshold":7}`), &site.Settings); err != nil {
					t.Fatal(err)
				}
			}
			repo := &suanliaiGroupRepository{&singaporeFailureRepository{durable: *site}}
			svc := NewService(p, repo, nil, newSyncTestCache(site))
			svc.now = func() time.Time { return now }
			svc.SetAdminAccountResolver(&fakeAccountResolver{current: map[string]string{"user": "workspace"}})
			svc.SetBackgroundTasksDisabled(true)
			for i, want := range []int{1, 2, 3, 3, 4} {
				if i == 4 {
					now = now.Add(time.Hour)
				}
				response, err := svc.Sync(t.Context(), "user", "site")
				if err != nil || response.Status != StatusConnected {
					t.Fatalf("sync %d failed: %v", i, err)
				}
				m := response.Metrics
				if m.Balance.Value == nil || *m.Balance.Value != 5.593874 || m.TodayConsume.Value == nil || *m.TodayConsume.Value != 1.039702 || response.RechargeRate != 1 {
					t.Fatal("raw amount or recharge rate changed")
				}
				if video {
					if pages != 2 || m.TodayNetConsume == nil || m.TodayNetConsume.Value == nil || *m.TodayNetConsume.Value != 0 {
						t.Fatalf("full refund missing, pages=%d", pages)
					}
					if repo.durable.Metrics.TodayNetConsume != nil {
						t.Fatal("net leaked into durable cost")
					}
					return
				}
				if pages != 0 || checks != want {
					t.Fatalf("round %d: currency reads=%d want=%d, bill pages=%d", i+1, checks, want, pages)
				}
				var view struct {
					DisplayCurrency struct {
						Mode       string
						Rate       float64
						VerifiedAt int64
						Error      string
					}
				}
				raw, _ := json.Marshal(m)
				if err := json.Unmarshal(raw, &view); err != nil {
					t.Fatal(err)
				}
				fx := view.DisplayCurrency
				if i < 2 && (fx.VerifiedAt != 0 || fx.Error == "") {
					t.Fatalf("failed check should not count as success: %+v", fx)
				}
				if i >= 2 && (fx.Mode != "CNY" || fx.Rate != 7.3 || fx.VerifiedAt == 0 || fx.Error != "") {
					t.Fatalf("invalid currency recovery: %+v", fx)
				}
				now = now.Add(time.Second)
			}
		})
	}
}

// Verify both independent saving paths against an isolated schema. The cache
// is recreated from PostgreSQL after each change, just as on a restart.
func TestVideoDisplayPGSettingsSurviveThresholdAndRestart(t *testing.T) {
	ctx := t.Context()
	repo := NewRepository(singaporeCostPGPool(t))
	site := groupGuardSite(t)
	if err := repo.SaveSite(ctx, *site); err != nil {
		t.Fatal("failed to store test site")
	}
	read := func() *Site {
		rows, err := repo.ListSites(ctx)
		if err != nil || len(rows) != 1 {
			t.Fatal("failed to read isolated test site")
		}
		return &rows[0]
	}
	service := func() *Service {
		svc := NewService(nil, repo, nil, newSyncTestCache(read()))
		svc.SetAdminAccountResolver(&fakeAccountResolver{current: map[string]string{"user": "workspace"}})
		svc.SetBackgroundTasksDisabled(true)
		return svc
	}
	for _, enabled := range []bool{true, false} {
		dto := UpdateRequest{Name: site.Name, Platform: site.Platform, SiteURL: site.BaseURL, Account: site.Account, AuthMode: AuthModeUserKey, RechargeRate: site.RechargeRate}
		bytes, _ := json.Marshal(map[string]bool{"videoSite": enabled})
		if err := json.Unmarshal(bytes, &dto); err != nil {
			t.Fatal(err)
		}
		if _, err := service().Update(ctx, "user", site.ID, dto); err != nil {
			t.Fatalf("save switch: %v", err)
		}
		for _, threshold := range []*float64{float64Pointer(7), nil} {
			if _, err := service().UpdateSettings(ctx, "user", site.ID, SiteSettings{BalanceThreshold: threshold}); err != nil {
				t.Fatalf("save threshold: %v", err)
			}
			saved := read().Settings
			raw, _ := json.Marshal(saved)
			var result struct{ VideoSite *bool }
			if err := json.Unmarshal(raw, &result); err != nil {
				t.Fatal(err)
			}
			if result.VideoSite == nil || *result.VideoSite != enabled {
				t.Fatalf("video setting did not persist: expected %t", enabled)
			}
			if (saved.BalanceThreshold == nil) != (threshold == nil) || (threshold != nil && *saved.BalanceThreshold != *threshold) {
				t.Fatal("threshold changed")
			}
		}
	}
}

// The automated and manual refresh share a single timeout, and a subsequent
// refresh can recover immediately without waiting until the next day.
func TestVideoDisplaySharedTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		reads := 0
		p := singaporeCostPlatform(t, start, func(r *http.Request) (int, any) {
			var data any
			switch r.URL.Path {
			case "/api/user/self":
				data = map[string]any{"id": 42, "quota": 2796937, "used_quota": 627721}
			case "/api/log/self/stat":
				data = map[string]any{"quota": 519851}
			case "/api/status":
				reads++
				if reads == 1 {
					<-r.Context().Done()
					return 504, map[string]any{"success": false}
				}
				data = map[string]any{"quota_per_unit": 500000, "quota_display_type": "USD"}
			default:
				return 404, map[string]any{"success": false}
			}
			return 200, map[string]any{"success": true, "data": data}
		})
		p.now = time.Now
		site := newTestSite("site", "user", "workspace", 1, &Session{Platform: PlatformNewAPI, BaseURL: "https://fit.fixture.invalid", UserID: "42", AccessToken: "synthetic"})
		site.Platform = PlatformNewAPI
		repo := &suanliaiGroupRepository{&singaporeFailureRepository{durable: *site}}
		s := NewService(p, repo, nil, newSyncTestCache(site))
		defer s.Close()
		s.SetBackgroundTasksDisabled(true)
		s.SetAdminAccountResolver(&fakeAccountResolver{current: map[string]string{"user": "workspace"}})
		done := make(chan error, 1)
		go func() {
			_, err := s.syncForRefresh(t.Context(), site.ID, siteRefreshWorkspace(site))
			done <- err
		}()
		synctest.Wait()
		response, err := s.Sync(t.Context(), site.UserID, site.ID)
		if autoErr := <-done; err != nil || autoErr != nil || reads != 1 || time.Since(start) != 3*time.Second ||
			response.Status != StatusConnected || response.Metrics.Balance.Value == nil || *response.Metrics.Balance.Value != 5.593874 {
			t.Fatalf("refresh timeout did not stay isolated: elapsed=%v reads=%d manual=%v auto=%v", time.Since(start), reads, err, autoErr)
		}
		for range 2 {
			r, err := s.Sync(t.Context(), site.UserID, site.ID)
			if err != nil || reads != 2 || !r.Metrics.DisplayCurrency.usable() {
				t.Fatalf("did not retry once and reuse the result: reads=%d err=%v", reads, err)
			}
		}
	})
}
