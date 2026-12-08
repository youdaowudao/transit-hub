package upstream

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

type suanliaiTestCache struct {
	*syncTestCache
	failNet  bool
	pageRead func(int, *Site) (*Site, error)
	reads    int
}

type suanliaiPageTestKey struct{}

func (c *suanliaiTestCache) Get(ctx context.Context, id string) (*Site, error) {
	site, err := c.syncTestCache.Get(ctx, id)
	if err == nil && ctx.Value(suanliaiPageTestKey{}) != nil && c.pageRead != nil {
		c.reads++
		return c.pageRead(c.reads, site)
	}
	return site, err
}

func (c *suanliaiTestCache) Set(ctx context.Context, site *Site) error {
	if c.failNet && site.Metrics.TodayNetConsume != nil {
		return errors.New("fixture cache temporarily unavailable")
	}
	return c.syncTestCache.Set(ctx, site)
}

type suanliaiGroupRepository struct{ *singaporeFailureRepository }

func (r *suanliaiGroupRepository) SaveExistingSiteWithGroupGuard(ctx context.Context, expected, candidate, baseline Site, _ ...*RateNoticeInput) (Site, string, bool, bool, error) {
	accepted := unchangedGroupBaseline(r.durable, baseline)
	if !accepted {
		keepCurrentGroupResult(&candidate, r.durable)
	}
	saved, err := r.SaveExistingSiteIfUnchanged(ctx, expected, candidate)
	return cloneSite(&r.durable), "fixture", saved, accepted, err
}

func TestSuanliaiTodayCostSync(t *testing.T) {
	const (
		start = "1796659200"
		end   = "1796660901"
	)
	charge := map[string]any{"created_at": 1796659532, "type": 2, "quota": 1980000, "request_id": "charge-a", "other": `{"task_id":"task-1"}`}
	refund := map[string]any{"created_at": 1796660838, "type": 6, "quota": 1980000, "other": `{"task_id":"task-1"}`}
	unrelated := map[string]any{"created_at": 1796659600, "type": 2, "quota": 1000000}
	numericCharge := map[string]any{"created_at": 1796659532, "type": 2, "quota": 1980000, "other": `{"task_id":42}`}
	numericRefund := map[string]any{"created_at": 1796660838, "type": 6, "quota": 1980000, "other": map[string]any{"task_id": "42"}}
	unmatched := map[string]any{"created_at": 1796660900, "type": 6, "quota": 1500000, "other": map[string]any{"task_id": "prior-day"}}
	largeCharge := map[string]any{"created_at": 1796659532, "type": 2, "quota": 1980000, "task_id": json.Number("9007199254740993")}
	largeRefund := map[string]any{"created_at": 1796660838, "type": 6, "quota": 1980000, "other": `{"task_id":9007199254740993}`}
	for _, tc := range []struct {
		name       string
		baseURL    string
		charges    []map[string]any
		refunds    []map[string]any
		incomplete bool
		gross      int
		short      bool
		foreignSum bool
		commonSync bool
		sumFailure bool
		cacheFail  bool
		superseded bool
		latestView bool
		equalError int
		failedRead int
		commonFail bool
		want       float64
	}{
		{name: "full refund", baseURL: "https://suanliai.top", charges: []map[string]any{charge}, refunds: []map[string]any{refund}},
		{name: "other costs and earlier tasks", baseURL: "https://suanliai.top", charges: []map[string]any{charge, unrelated}, refunds: []map[string]any{refund, unmatched}, gross: 2980000, want: 2},
		{name: "incomplete refund", baseURL: "https://suanliai.top", charges: []map[string]any{charge}, refunds: []map[string]any{refund}, incomplete: true},
		{name: "duplicate refund", baseURL: "https://suanliai.top", charges: []map[string]any{charge}, refunds: []map[string]any{refund, refund}, incomplete: true},
		{name: "no request id and numeric task", baseURL: "https://suanliai.top", charges: []map[string]any{numericCharge}, refunds: []map[string]any{numericRefund}},
		{name: "large numeric task", baseURL: "https://suanliai.top", charges: []map[string]any{largeCharge}, refunds: []map[string]any{largeRefund}},
		{name: "list subtotal below independent gross", baseURL: "https://suanliai.top", charges: []map[string]any{charge}, refunds: []map[string]any{refund}, gross: 2980000, short: true},
		{name: "redirected summary cannot certify net", baseURL: "https://suanliai.top", charges: []map[string]any{charge}, refunds: []map[string]any{refund}, foreignSum: true},
		{name: "common sync does not wait for display logs", baseURL: "https://suanliai.top", charges: []map[string]any{charge}, refunds: []map[string]any{refund}, commonSync: true},
		{name: "keeps the original summary failure reason", baseURL: "https://suanliai.top", sumFailure: true},
		{name: "discloses failed net cache save", baseURL: "https://suanliai.top", charges: []map[string]any{charge}, refunds: []map[string]any{refund}, cacheFail: true},
		{name: "discloses net result superseded by common sync", baseURL: "https://suanliai.top", charges: []map[string]any{charge}, refunds: []map[string]any{refund}, superseded: true},
		{name: "old page sync returns newer result already in cache", baseURL: "https://suanliai.top", latestView: true},
		{name: "same attempt error before log reads can recover", baseURL: "https://suanliai.top", charges: []map[string]any{charge}, refunds: []map[string]any{refund}, equalError: 2},
		{name: "same attempt error cannot displace verified net", baseURL: "https://suanliai.top", charges: []map[string]any{charge}, refunds: []map[string]any{refund}, equalError: 3},
		{name: "initial cache lookup failed", baseURL: "https://suanliai.top", failedRead: 2},
		{name: "final cache lookup failed", baseURL: "https://suanliai.top", charges: []map[string]any{charge}, refunds: []map[string]any{refund}, failedRead: 3},
		{name: "common sync failure preserves confirmed net", baseURL: "https://suanliai.top", charges: []map[string]any{charge}, refunds: []map[string]any{refund}, commonFail: true},
		{name: "exclude refund posted between reads", baseURL: "https://suanliai.top", charges: []map[string]any{charge}, refunds: []map[string]any{
			{"created_at": 1796660905, "type": 6, "quota": 1980000, "other": `{"task_id":"task-1"}`},
		}, want: 3.96},
		{name: "another site", baseURL: "https://suanliai.top.fixture.invalid"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Unix(1796660902, 0)
			attemptAt := now.UnixMilli()
			logRequests := 0
			gross := tc.gross
			if gross == 0 {
				gross = 1980000
			}
			var cache *suanliaiTestCache
			failUser := false
			p := singaporeCostPlatform(t, now, func(r *http.Request) (int, any) {
				switch r.URL.Path {
				case "/api/user/self":
					if failUser {
						return 500, map[string]any{"success": false, "message": "fixture user lookup failed"}
					}
					return 200, map[string]any{"success": true, "data": map[string]any{"id": 42, "quota": 5000000}}
				case "/api/log/self/stat", "/redirected-summary":
					if tc.sumFailure {
						return 429, map[string]any{"success": false, "message": "fixture summary rate limited"}
					}
					return 200, map[string]any{"success": true, "data": map[string]any{"quota": gross}}
				case "/api/log/self":
					logRequests++
					query := r.URL.Query()
					if query.Get("start_timestamp") != start || query.Get("end_timestamp") != end || query.Get("p") != "1" {
						t.Errorf("wrong business-day request: %v", query)
					}
					rows := tc.charges
					if query.Get("type") == "6" {
						rows = tc.refunds
						if tc.superseded {
							newer, _ := cache.Get(t.Context(), "site")
							updated := now.Add(time.Second)
							lastSynced := updated.UnixMilli()
							newer.LastSyncedAt = &lastSynced
							newer.Metrics.TodayConsumeAt = &updated
							_ = cache.Set(t.Context(), newer)
						}
					} else if query.Get("type") != "2" {
						t.Errorf("unexpected type: %v", query)
					}
					// Emulate the upstream's timestamp filter. A charge posted
					// after the first read and the later refund must both be
					// outside the same cutoff.
					if tc.name == "exclude refund posted between reads" && query.Get("type") == "6" && query.Get("end_timestamp") == end {
						rows = []map[string]any{}
					}
					total := len(rows)
					if tc.incomplete && len(rows) == 1 && query.Get("type") == "6" {
						total++
					}
					return 200, map[string]any{"success": true, "data": map[string]any{"items": rows, "total": total}}
				default:
					return 404, map[string]any{"success": false, "message": "fixture endpoint unavailable"}
				}
			})
			if tc.foreignSum {
				originalTransport := p.httpClient.client.Transport
				p.httpClient.client.Transport = keyUsageRoundTripFunc(func(request *http.Request) (*http.Response, error) {
					if request.URL.Path == "/api/log/self/stat" {
						return &http.Response{StatusCode: 302, Body: io.NopCloser(strings.NewReader("")), Request: request,
							Header: http.Header{"Location": {"/redirected-summary"}}}, nil
					}
					return originalTransport.RoundTrip(request)
				})
			}
			session := &Session{Platform: PlatformNewAPI, BaseURL: tc.baseURL, UserID: "42", QuotaPerUnit: 500000, AccessToken: "synthetic"}
			site := newTestSite("site", "user", "workspace", 1, session)
			site.BaseURL, site.Platform = tc.baseURL, PlatformNewAPI
			if tc.sumFailure {
				amount := 3.96
				previous := now.Add(-time.Minute)
				site.Metrics = Metrics{TodayConsume: metric(&amount), TodayConsumeDate: "2026-12-08",
					TodayConsumeTimezone: "Asia/Singapore", TodayConsumeAt: &previous, TodayConsumeStatus: "ok"}
			}
			if tc.superseded {
				site.Metrics.TodayNetConsume = &TodayNetConsume{Date: "2026-12-08", CheckedAt: now.Add(-time.Minute).UnixMilli(), Value: float64Pointer(0)}
			}
			cache = &suanliaiTestCache{syncTestCache: newSyncTestCache(site), failNet: tc.cacheFail}
			newerAt := now.Add(time.Second).UnixMilli()
			cache.pageRead = func(read int, site *Site) (*Site, error) {
				if read == tc.failedRead {
					now = now.Add(time.Minute)
					return nil, errors.New("fixture cache temporarily unavailable")
				}
				if read == tc.equalError {
					site.Metrics.TodayNetConsume = &TodayNetConsume{Date: "2026-12-08", CheckedAt: attemptAt, Error: "fixture earlier refund read failed"}
					if err := cache.Set(t.Context(), site); err != nil {
						t.Fatal(err)
					}
				}
				if tc.latestView && read == 2 {
					site.LastSyncedAt = &newerAt
					site.Metrics.TodayNetConsume = &TodayNetConsume{Date: "2026-12-08", CheckedAt: newerAt, Value: float64Pointer(0)}
					if err := cache.Set(t.Context(), site); err != nil {
						t.Fatal(err)
					}
					now = now.Add(time.Minute)
				}
				return site, nil
			}
			repository := &suanliaiGroupRepository{&singaporeFailureRepository{durable: *site}}
			service := NewService(p, repository, nil, cache)
			service.now = func() time.Time { return now }
			service.SetAdminAccountResolver(&fakeAccountResolver{current: map[string]string{"user": "workspace"}})
			service.SetBackgroundTasksDisabled(true)

			if tc.commonSync {
				result := service.SyncSites(t.Context(), "user", "workspace", []string{"site"}, true)
				if logRequests != 0 || len(result) != 1 || result[0].Status != "success" {
					t.Fatalf("shared sync must finish without the display read: requests=%d result=%+v", logRequests, result)
				}
				return
			}

			ctx := context.WithValue(t.Context(), suanliaiPageTestKey{}, true)
			response, err := service.Sync(ctx, "user", "site")
			if err != nil || response.Status != StatusConnected {
				t.Fatalf("sync failed: status=%s err=%v", response.Status, err)
			}
			if value := response.Metrics.TodayConsume.Value; value == nil || *value != float64(gross)/500000 {
				t.Fatalf("the original gross input must remain unchanged: %v", value)
			}
			wire, err := json.Marshal(response.Metrics)
			if err != nil {
				t.Fatal(err)
			}
			var view struct {
				Net *struct {
					Date      string
					Value     *float64
					Error     string
					CheckedAt int64
				} `json:"todayNetConsume"`
			}
			if err := json.Unmarshal(wire, &view); err != nil {
				t.Fatal(err)
			}
			if tc.baseURL != "https://suanliai.top" {
				if logRequests != 0 || view.Net != nil {
					t.Fatalf("other sites must keep the original query and result: requests=%d", logRequests)
				}
				return
			}
			if tc.foreignSum {
				if logRequests != 0 || view.Net == nil || view.Net.Value != nil || view.Net.Error == "" {
					t.Fatalf("redirected total may be shown as gross only: requests=%d wire=%s", logRequests, wire)
				}
				return
			}
			if tc.latestView {
				if logRequests != 0 || view.Net == nil || view.Net.Value == nil || *view.Net.Value != 0 || view.Net.CheckedAt != newerAt {
					t.Fatalf("older sync must reuse the newer confirmed cache result: requests=%d wire=%s", logRequests, wire)
				}
				return
			}
			if tc.failedRead != 0 {
				if view.Net == nil || view.Net.Value != nil || view.Net.CheckedAt != attemptAt || !strings.Contains(view.Net.Error, "fixture cache temporarily unavailable") ||
					strings.Contains(view.Net.Error, "指标已变化") || !strings.Contains(view.Net.Error, "缓存连接") {
					t.Fatalf("cache read failure must retain its safe cause and recovery instructions: %s", wire)
				}
				return
			}
			if tc.sumFailure || tc.cacheFail || tc.superseded {
				wantCause := "fixture summary rate limited"
				if tc.cacheFail {
					wantCause = "保存本站净成本失败"
				} else if tc.superseded {
					wantCause = "同步期间本站指标已变化"
				}
				if view.Net == nil || view.Net.Value != nil || view.Net.CheckedAt == 0 || !strings.Contains(view.Net.Error, wantCause) {
					t.Errorf("expected a dated failure with %q: %s", wantCause, wire)
				}
				if repository.checks != 1 {
					t.Errorf("only the original sync may write PostgreSQL: %d writes", repository.checks)
				}
				return
			}
			if repository.checks != 1 {
				t.Errorf("only the original sync may write PostgreSQL: %d writes", repository.checks)
			}
			if logRequests == 0 || (logRequests != 2 && !tc.short) || view.Net == nil || view.Net.Date != "2026-12-08" {
				t.Fatalf("same-day net result missing: requests=%d wire=%s", logRequests, wire)
			}
			if tc.incomplete || tc.short {
				if view.Net.Value != nil || view.Net.Error == "" {
					t.Fatalf("incomplete or duplicate refund must be unavailable: %s", wire)
				}
			} else if view.Net.Value == nil || *view.Net.Value != tc.want || view.Net.Error != "" {
				t.Fatalf("unexpected net result, want %v: %s", tc.want, wire)
			}
			if tc.equalError != 0 {
				stored, err := cache.Get(t.Context(), "site")
				if err != nil || stored == nil || stored.Metrics.TodayNetConsume == nil {
					t.Fatalf("expected the verified amount in cache: %v", err)
				}
				if net := stored.Metrics.TodayNetConsume; net.Value == nil || *net.Value != 0 || net.CheckedAt != attemptAt || net.Error != "" {
					t.Fatalf("same attempt failure must give way to the verified result: %+v", net)
				}
			}
			if tc.commonFail {
				failUser = true
				common, err := service.syncForRefresh(t.Context(), "site", siteRefreshWorkspace(site))
				items := service.List(t.Context(), "user")
				if err != nil || common.Status != StatusError || logRequests != 2 || len(items) != 1 || repository.checks != 2 {
					t.Fatalf("common sync must report the original failure with no extra reads or writes: status=%s err=%v log requests=%d writes=%d", common.Status, err, logRequests, repository.checks)
				}
				if net := items[0].Metrics.TodayNetConsume; net == nil || net.Value == nil || *net.Value != 0 {
					t.Fatalf("the persisted common failure erased the display result: %+v", net)
				}
				if repository.durable.Metrics.TodayNetConsume != nil {
					t.Fatal("the display result should stay in the cache")
				}
			}
		})
	}
}

func TestSuanliaiTodayCostCredentialUpdateKeepsSameAccountAmount(t *testing.T) {
	for _, timing := range []string{"before logs", "during logs", "after old key refusal"} {
		t.Run(timing, func(t *testing.T) {
			now := time.Unix(1796660902, 0)
			confirmedAt := now.Add(-time.Minute).UnixMilli()
			site := newTestSite("site", "user", "workspace", 1, &Session{
				Platform: PlatformNewAPI, BaseURL: "https://suanliai.top", AuthMode: AuthModeUserKey,
				UserID: "42", UserIDConfirmed: true, QuotaPerUnit: 500000, AccessToken: "fixture-old",
			})
			site.BaseURL, site.Platform, site.Account = site.Session.BaseURL, PlatformNewAPI, "42"
			durable := cloneSite(site)
			site.Metrics.TodayNetConsume = &TodayNetConsume{Date: "2026-12-08", CheckedAt: confirmedAt, Value: float64Pointer(0)}
			cache := &suanliaiTestCache{syncTestCache: newSyncTestCache(site)}
			repository := &suanliaiGroupRepository{&singaporeFailureRepository{durable: durable}}
			var rotate func()
			logReads := 0
			failOld := timing == "after old key refusal"
			platform := singaporeCostPlatform(t, now, func(r *http.Request) (int, any) {
				switch r.URL.Path {
				case "/api/status":
					return 200, map[string]any{"success": true, "data": map[string]any{"quota_per_unit": 500000}}
				case "/api/user/self":
					return 200, map[string]any{"success": true, "data": map[string]any{"id": 42, "quota": 5000000}}
				case "/api/log/self/stat":
					return 200, map[string]any{"success": true, "data": map[string]any{"quota": 1980000}}
				case "/api/log/self":
					logReads++
					isRefund := r.URL.Query().Get("type") == "6"
					if failOld && isRefund {
						return 401, map[string]any{"success": false, "message": "fixture old key refused"}
					}
					if timing == "during logs" && isRefund {
						rotate()
					}
					// A refund observed by the old sync would otherwise yield 2.96.
					row := map[string]any{"type": 2, "created_at": 1796659532, "quota": 1980000, "task_id": "fixture-task"}
					if isRefund {
						row = map[string]any{"type": 6, "created_at": 1796660838, "quota": 500000, "task_id": "fixture-task"}
					}
					return 200, map[string]any{"success": true, "data": map[string]any{"items": []any{row}, "total": 1}}
				}
				return 404, map[string]any{"success": false, "message": "fixture endpoint unavailable"}
			})
			service := NewService(platform, repository, nil, cache)
			service.now = func() time.Time { return now }
			service.SetAdminAccountResolver(&fakeAccountResolver{current: map[string]string{"user": "workspace"}})
			service.SetBackgroundTasksDisabled(true)
			var saved Response
			var updateErr error
			rotate = func() {
				now = now.Add(time.Second)
				saved, updateErr = service.Update(t.Context(), "user", "site", UpdateRequest{
					Name: site.Name, SiteURL: site.BaseURL, Platform: PlatformNewAPI, AuthMode: AuthModeUserKey,
					UserID: "42", AccessToken: "fixture-new", RechargeRate: 1, Remark: "已更新",
				})
			}
			cache.pageRead = func(read int, current *Site) (*Site, error) {
				if timing != "during logs" && read == 2 {
					rotate()
					return cache.syncTestCache.Get(t.Context(), site.ID)
				}
				return current, nil
			}
			if failOld {
				failed, err := service.Sync(t.Context(), "user", "site")
				if net := failed.Metrics.TodayNetConsume; err != nil || net == nil || net.Value != nil || !strings.Contains(net.Error, "fixture old key refused") {
					t.Fatalf("expected the old key to be rejected by the refund endpoint: %v, %+v", err, net)
				}
				failOld = false
				logReads = 0
			}
			response, err := service.Sync(context.WithValue(t.Context(), suanliaiPageTestKey{}, true), "user", "site")
			if err != nil || updateErr != nil {
				t.Fatalf("original sync or same-account credential update failed: %v, %v", err, updateErr)
			}
			current, _ := cache.Get(t.Context(), "site")
			if current == nil || current.Session.AccessToken != "fixture-new" || current.Remark != "已更新" {
				t.Fatal("the newly verified login and edited site should be saved")
			}
			if timing == "after old key refusal" {
				items := service.List(t.Context(), "user")
				if len(items) != 1 || current.Metrics.TodayNetConsume != nil || logReads != 0 {
					t.Fatalf("old refusal must expire on credential save: items=%d net=%+v reads=%d", len(items), current.Metrics.TodayNetConsume, logReads)
				}
				for _, net := range []*TodayNetConsume{saved.Metrics.TodayNetConsume, items[0].Metrics.TodayNetConsume, response.Metrics.TodayNetConsume} {
					if net == nil || net.Value != nil || strings.Contains(net.Error, "fixture old key refused") {
						t.Fatalf("the replacement Key has not been refused: %+v", net)
					}
				}
				return
			}
			for label, net := range map[string]*TodayNetConsume{
				"save response": saved.Metrics.TodayNetConsume, "old sync response": response.Metrics.TodayNetConsume,
				"current cache": current.Metrics.TodayNetConsume,
			} {
				if net == nil || net.Value == nil || *net.Value != 0 || net.CheckedAt != confirmedAt {
					t.Errorf("%s discarded the confirmed amount or used the old in-flight query: %+v", label, net)
				}
			}
			if (timing == "before logs" && logReads != 0) || (timing == "during logs" && logReads != 2) {
				t.Fatalf("unexpected log reads for %s: %d", timing, logReads)
			}
		})
	}
}

func TestSuanliaiTodayCostRejectsRedirect(t *testing.T) {
	var redirected bool
	transport := keyUsageRoundTripFunc(func(request *http.Request) (*http.Response, error) {
		if request.URL.Host != "suanliai.top" {
			redirected = true
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"success":true,"data":{"items":[],"total":0}}`)), Request: request}, nil
		}
		return &http.Response{StatusCode: 302, Body: io.NopCloser(strings.NewReader("")), Request: request,
			Header: http.Header{"Location": {"https://redirect.fixture.invalid/api/log/self"}}}, nil
	})
	platform := NewPlatformService(NewHTTPClient(&http.Client{Transport: transport}))
	_, err := platform.fetchSuanliaiNetCost(t.Context(), Session{BaseURL: "https://suanliai.top", Platform: PlatformNewAPI}, "2026-12-08", 1796660901, 0)
	if redirected || err == nil {
		t.Fatalf("redirect target must not be read: followed=%v error=%v", redirected, err)
	}
}
