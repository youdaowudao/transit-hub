package upstream

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"transithub/backend/internal/shared/businesstime"
)

func TestVideoDisplayModes(t *testing.T) {
	start := switchClock()
	for _, tc := range []struct {
		mode   string
		symbol string
		rate   float64
	}{
		{"USD", "$", 1}, {"CNY", "¥", 7.3}, {"CUSTOM", "元", 2.5}, {"TOKENS", "", 1000},
	} {
		data := map[string]any{"quota_per_unit": 1000.0, "quota_display_type": tc.mode, "usd_exchange_rate": 7.3, "custom_currency_exchange_rate": 2.5, "custom_currency_symbol": " 元 "}
		reply := jsonResponse{Direct: true, Payload: map[string]any{"success": true, "data": data}}
		d := parseDisplayCurrency(reply, nil, 1000, start, start.Add(time.Second))
		if !d.usable() || d.Mode != tc.mode || d.Symbol != tc.symbol || d.Rate != tc.rate || d.Error != "" || d.AttemptedAt != start.UnixMilli() || d.VerifiedAt != start.Add(time.Second).UnixMilli() {
			t.Fatalf("mode %s: %+v", tc.mode, d)
		}
	}
	for _, raw := range []string{
		`{"success":true,"data":{"quota_per_unit":500000,"quota_display_type":"CNY","usd_exchange_rate":"Inf"}}`,
		`{"success":true,"data":{"quota_per_unit":500000,"quota_display_type":"CNY","usd_exchange_rate":0}}`,
		`{"success":true,"data":{"quota_per_unit":500000,"quota_display_type":"CUSTOM","custom_currency_exchange_rate":1,"custom_currency_symbol":" "}}`,
		`{"success":true,"data":{"quota_per_unit":500000,"quota_display_type":"OTHER","price":2,"display_in_currency":true}}`,
		`{"success":true,"data":{"quota_display_type":"USD"}}`,
		`{"data":{"quota_per_unit":500000,"quota_display_type":"USD"}}`,
	} {
		r := jsonResponse{Direct: true}
		if err := json.Unmarshal([]byte(raw), &r.Payload); err != nil {
			t.Fatal(err)
		}
		if d := parseDisplayCurrency(r, nil, 500000, start, start); d.Error == "" || d.Mode != "" || d.VerifiedAt != 0 || d.Rate != 0 {
			t.Fatalf("invalid settings accepted: %s", raw)
		}
	}
}

func TestVideoDisplayLoginRestoreAndMigration(t *testing.T) {
	for _, mode := range []AuthMode{AuthModePassword, AuthModeUserKey} {
		t.Run(string(mode), func(t *testing.T) {
			ctx := t.Context()
			fixture := newSwitchFixture()
			p := fixture.platform(t)
			original := p.httpClient.client.Transport
			checks := 0
			p.httpClient.client.Transport = keyUsageRoundTripFunc(func(r *http.Request) (*http.Response, error) {
				if r.URL.Path != "/api/status" {
					return original.RoundTrip(r)
				}
				checks++
				w := httptest.NewRecorder()
				if r.URL.Host == "suanliai.top" {
					_, _ = io.WriteString(w, `{"success":true,"data":{"quota_per_unit":500000,"quota_display_type":"USD"}}`)
				} else {
					if r.Header.Get("Cookie") != "" || r.Header.Get("Authorization") != "" {
						t.Error("migration leaked login to public status")
					}
					w.WriteHeader(503)
					_, _ = io.WriteString(w, `{"message":"fixture unavailable"}`)
				}
				result := w.Result()
				result.Request = r
				return result, nil
			})
			repo := &suanliaiGroupRepository{&singaporeFailureRepository{}}
			newService := func() *Service {
				s := NewService(p, repo, nil, newSyncTestCache())
				s.SetBackgroundTasksDisabled(true)
				s.SetAdminAccountResolver(&fakeAccountResolver{current: map[string]string{"user": "workspace"}})
				s.now = switchClock
				t.Cleanup(s.Close)
				return s
			}
			s := newService()
			dto := CreateRequest{Name: "fixture", SiteURL: "https://suanliai.top", Platform: PlatformNewAPI, AuthMode: mode, Account: "fixture", RechargeRate: 1}
			if mode == AuthModePassword {
				dto.Password = "fixture"
			} else {
				dto.AccessToken = "fixture-new"
			}
			created, err := s.Create(ctx, "user", dto)
			if err != nil || checks != 1 || created.Settings.VideoSite == nil || !*created.Settings.VideoSite || repo.durable.Settings.VideoSite != nil || !created.Metrics.DisplayCurrency.usable() {
				t.Fatalf("login status reuse / legacy selection failed, checks=%d err=%v", checks, err)
			}
			s = newService()
			if err := s.RestoreSavedSites(ctx); err != nil {
				t.Fatal(err)
			}
			response, err := s.syncForRefresh(ctx, created.ID, siteRefreshWorkspace(&repo.durable))
			if err != nil || checks != 1 || !response.Metrics.DisplayCurrency.usable() || fixture.paths["/api/log/self"] != 0 {
				t.Fatalf("unexpected refresh after restore: %d %v", checks, err)
			}
			update := migrationConfirmedDTO(t, &repo.durable, mode, false)
			migrated, err := s.Update(ctx, "user", created.ID, update)
			if err != nil || checks != 2 || migrated.Metrics.DisplayCurrency == nil || migrated.Metrics.DisplayCurrency.VerifiedAt != 0 || !strings.Contains(migrated.Metrics.DisplayCurrency.Error, "fixture unavailable") || repo.durable.Settings.VideoSite == nil || !*repo.durable.Settings.VideoSite {
				t.Fatalf("migration reused old currency or lost video choice, checks=%d err=%v", checks, err)
			}
		})
	}
}

func TestVideoDisplaySettings(t *testing.T) {
	f := newSwitchFixture()
	s, cache, repo, site := switchSetup(t, f, PlatformNewAPI, AuthModeUserKey, true)
	ctx := t.Context()
	update := switchDTO(site, AuthModeUserKey)
	update.AccessToken = ""
	update.VideoSite = boolPointer(true)
	saved, err := s.Update(ctx, site.UserID, site.ID, update)
	if err != nil || saved.Settings.VideoSite == nil || !*saved.Settings.VideoSite || repo.durable.Settings.VideoSite == nil || !*repo.durable.Settings.VideoSite {
		t.Fatalf("save: %v", err)
	}
	for _, threshold := range []*float64{float64Pointer(7), nil} {
		result, err := s.UpdateSettings(ctx, site.UserID, site.ID, SiteSettings{BalanceThreshold: threshold, VideoSite: boolPointer(false)})
		if err != nil || result.Settings.VideoSite == nil || !*result.Settings.VideoSite || (threshold == nil) != (result.Settings.BalanceThreshold == nil) || threshold != nil && *result.Settings.BalanceThreshold != 7 {
			t.Fatalf("threshold replaced video: %v", err)
		}
	}
	disabled, err := s.UpdateEnabled(ctx, site.UserID, site.ID, false)
	if err != nil || disabled.Metrics.TodayNetConsume != nil || !*disabled.Settings.VideoSite {
		t.Fatalf("disabled: %v", err)
	}
	update.VideoSite = boolPointer(false)
	status, _ := switchHandler(s, site, update)
	if status != 200 || repo.durable.Settings.VideoSite == nil || *repo.durable.Settings.VideoSite || len(f.paths) != 0 {
		t.Fatalf("disabled update: HTTP %d, requests=%d", status, len(f.paths))
	}
	update.AccessToken = "fixture-new"
	f.beforeOld = func(*http.Request) error {
		next, _ := cache.Get(ctx, site.ID)
		next.Settings.VideoSite = boolPointer(true)
		cache.add(next)
		return nil
	}
	status, _ = switchHandler(s, site, update)
	if status != 409 {
		t.Fatalf("concurrent edit: HTTP %d", status)
	}
}

func TestVideoDisplayRejectUnsupported(t *testing.T) {
	f := newSwitchFixture()
	s, _, repo, site := switchSetup(t, f, PlatformSub2API, AuthModeToken, true)
	update := switchDTO(site, AuthModeToken)
	update.VideoSite = boolPointer(true)
	if status, _ := switchHandler(s, site, update); status != 400 {
		t.Fatalf("unexpected HTTP %d", status)
	}
	for _, forced := range []bool{true, false} {
		_, err := s.Create(t.Context(), site.UserID, CreateRequest{Name: "fixture", Platform: PlatformAuto, SiteURL: site.BaseURL, AuthMode: AuthModeToken, AccessToken: "fixture", RechargeRate: 1, VideoSite: boolPointer(true), ForceSave: forced})
		var detail *FieldValidationError
		if !errors.As(err, &detail) || !strings.Contains(detail.Detail, "视频站") || len(f.paths) != 0 || repo.checks != 0 || repo.unsafeWrites != 0 {
			t.Fatalf("invalid platform made requests or saved: %v", err)
		}
	}
}

func TestVideoDisplayFailureAndRecovery(t *testing.T) {
	now := switchClock()
	old := now.Add(-24 * time.Hour).UnixMilli()
	site := newTestSite("site", "user", "workspace", 1, &Session{Platform: PlatformNewAPI, BaseURL: "https://fixture.invalid", UserID: "7", AccessToken: "fixture"})
	site.Platform = PlatformNewAPI
	site.Metrics.DisplayCurrency = &DisplayCurrency{Mode: "USD", Symbol: "$", Rate: 1, AttemptedAt: old, VerifiedAt: old}
	checks := 0
	f := newSwitchFixture()
	p := f.platform(t)
	orig := p.httpClient.client.Transport
	p.now = func() time.Time { return now }
	p.httpClient.client.Transport = keyUsageRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path != "/api/status" {
			return orig.RoundTrip(r)
		}
		checks++
		w := httptest.NewRecorder()
		switch checks {
		case 1:
			return nil, context.DeadlineExceeded
		case 2:
			_, _ = io.WriteString(w, `{"success":true,"data":{"quota_per_unit":1000,"quota_display_type":"USD"}}`)
		case 3:
			w.Header().Set("Location", "/wrong")
			w.WriteHeader(302)
		default:
			_, _ = io.WriteString(w, `{"success":true,"data":{"quota_per_unit":500000,"quota_display_type":"TOKENS"}}`)
		}
		result := w.Result()
		result.Request = r
		return result, nil
	})
	repo := &suanliaiGroupRepository{&singaporeFailureRepository{durable: cloneSite(site)}}
	s := NewService(p, repo, nil, newSyncTestCache(site))
	s.now = p.now
	s.SetBackgroundTasksDisabled(true)
	s.SetAdminAccountResolver(&fakeAccountResolver{current: map[string]string{"user": "workspace"}})
	t.Cleanup(s.Close)
	ctx := t.Context()
	if _, err := s.sync(ctx, site.ID); err != nil || checks != 0 || !repo.durable.Metrics.DisplayCurrency.usable() {
		t.Fatalf("internal sync: %v", err)
	}
	for i := 1; i <= 5; i++ {
		now = now.Add(time.Second)
		var err error
		if i%2 == 0 {
			err = s.SyncAllStream(ctx, "user", func(SyncEvent) {})
		} else {
			_, err = s.SyncAll(ctx, "user")
		}
		d := repo.durable.Metrics.DisplayCurrency
		if err != nil || checks != min(i, 4) || d == nil || repo.durable.Status != StatusConnected || repo.durable.Session.QuotaPerUnit != 0 || f.paths["/wrong"] != 0 {
			t.Fatalf("round %d checks=%d err=%v", i, checks, err)
		}
		switch i {
		case 1:
			if d.VerifiedAt != old || !d.usable() || !strings.Contains(d.Error, "超时") {
				t.Fatalf("missing prior value: %+v", d)
			}
		case 2, 3:
			if d.VerifiedAt != 0 || d.usable() || d.Error == "" || i == 2 && d.Error != displayUnitChanged {
				t.Fatalf("unit conflict reused: %+v", d)
			}
		default:
			if !d.usable() || d.Mode != "TOKENS" || d.Error != "" || d.Rate != 500000 {
				t.Fatalf("failed to recover: %+v", d)
			}
		}
	}
	stale := &DisplayCurrency{Mode: "USD", Rate: 1, AttemptedAt: old, VerifiedAt: old}
	if got := mergeDisplayCurrency(&repo.durable, *site.Session, stale); got.Mode != "TOKENS" {
		t.Error("stale login replaced newer sync")
	}
}

func TestVideoDisplayGrossAndRefundPages(t *testing.T) {
	now := switchClock()
	date := businesstime.DateAt(now)
	for _, tc := range []struct {
		name             string
		charges, refunds int
		want             float64
		fail             bool
	}{
		{"zero", 0, 0, 0, false}, {"partial", 1, 2, .5, false}, {"multi-page", 101, 2, 100.5, false}, {"over-refund", 1, 5, 0, true}, {"missing task", 1, 1, 0, true}, {"changed total", 101, 1, 0, true}, {"upper limit", 10000, 0, 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := singaporeCostPlatform(t, now, func(r *http.Request) (int, any) {
				q := r.URL.Query()
				page, _ := strconv.Atoi(q.Get("p"))
				kind, _ := strconv.Atoi(q.Get("type"))
				total, quota := tc.charges, 500000
				if kind == 6 {
					total, quota = tc.refunds, 125000
				}
				rows := []any{}
				for i := (page - 1) * 100; i < min(total, page*100); i++ {
					task := strconv.Itoa(i + 1)
					if kind == 6 {
						task = "1"
						if tc.name == "missing task" {
							task = ""
						}
					}
					rows = append(rows, map[string]any{"created_at": now.Unix() - int64(i) - 10, "type": kind, "task_id": task, "quota": quota})
				}
				if tc.name == "changed total" && page == 2 {
					total++
				}
				return 200, map[string]any{"success": true, "data": map[string]any{"items": rows, "total": total}}
			})
			gross := Metrics{TodayConsume: metric(float64Pointer(float64(tc.charges))), TodayConsumeDate: date, TodayConsumeStatus: "ok", TodayConsumeAt: &now, TodayConsumeTimezone: businesstime.Timezone}
			result := p.readSuanliaiTodayCost(t.Context(), Session{Platform: PlatformNewAPI, BaseURL: "https://fixture.invalid"}, date, now, gross, true)
			if tc.fail {
				if result.Gross != nil || result.Value != nil || result.Error == "" {
					t.Fatalf("invalid net: %+v", result)
				}
			} else if result.Gross == nil || *result.Gross != float64(tc.charges) || result.Value == nil || *result.Value != tc.want || result.Error != "" {
				t.Fatalf("gross and net mismatch: %+v", result)
			}
		})
	}
}

func TestVideoDisplayCloseDuringBillRead(t *testing.T) {
	for _, mode := range []string{"close", "disable-enable", "close-reopen"} {
		t.Run(mode, func(t *testing.T) { testCloseDuringBillRead(t, mode) })
	}
}

func testCloseDuringBillRead(t *testing.T, mode string) {
	ctx := t.Context()
	f := newSwitchFixture()
	s, _, repo, site := switchSetup(t, f, PlatformNewAPI, AuthModeUserKey, true)
	cache := newSyncTestCache(site)
	s.cache = cache
	update := switchDTO(site, AuthModeUserKey)
	update.AccessToken = ""
	update.VideoSite = boolPointer(true)
	if _, err := s.Update(ctx, site.UserID, site.ID, update); err != nil {
		t.Fatal(err)
	}
	original := s.platformService.httpClient.client.Transport
	reads := 0
	s.platformService.httpClient.client.Transport = keyUsageRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path != "/api/log/self" {
			reply, err := original.RoundTrip(r)
			if err == nil {
				reply.Request = r
			}
			return reply, err
		}
		reads++
		if r.URL.Query().Get("type") == "6" && reads == 2 {
			for _, enabled := range []bool{false, true} {
				if enabled && mode == "close" {
					break
				}
				var err error
				if mode == "disable-enable" {
					_, err = s.UpdateEnabled(ctx, site.UserID, site.ID, enabled)
				} else {
					update.VideoSite = boolPointer(enabled)
					_, err = s.Update(ctx, site.UserID, site.ID, update)
				}
				if err != nil {
					return nil, err
				}
			}
		}
		w := httptest.NewRecorder()
		_, _ = io.WriteString(w, `{"success":true,"data":{"items":[],"total":0}}`)
		result := w.Result()
		result.Request = r
		return result, nil
	})
	response, err := s.Sync(ctx, site.UserID, site.ID)
	current, _ := cache.Get(ctx, site.ID)
	if mode != "close" {
		snapshot, readErr := s.ReadSiteSnapshot(ctx, site.UserID, site.ID)
		if err != nil || readErr != nil || reads != 2 || !canReadVideoCost(current) || current.Metrics.TodayNetConsume != nil || snapshot.Metrics.TodayNetConsume == nil || snapshot.Metrics.TodayNetConsume.Value != nil || response.Metrics.TodayNetConsume == nil || response.Metrics.TodayNetConsume.Value != nil {
			t.Fatalf("revoked net cost reached response/cache/snapshot, reads=%d cached=%t err=%v readErr=%v", reads, current.Metrics.TodayNetConsume != nil, err, readErr)
		}
		fresh, err := s.Sync(ctx, site.UserID, site.ID)
		if err != nil || reads != 4 || fresh.Metrics.TodayNetConsume == nil || fresh.Metrics.TodayNetConsume.Value == nil || *fresh.Metrics.TodayNetConsume.Value != 0 {
			t.Fatalf("new refresh failed, reads=%d err=%v", reads, err)
		}
		return
	}
	if err != nil || reads != 2 || response.Settings.VideoSite == nil || *response.Settings.VideoSite || response.Metrics.TodayNetConsume != nil || current.Metrics.TodayNetConsume != nil || effectiveVideoSite(current) || effectiveVideoSite(&repo.durable) {
		t.Fatalf("late bill response restored disabled video, reads=%d err=%v", reads, err)
	}
}
