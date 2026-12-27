package upstream

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptrace"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"transithub/backend/internal/shared/businesstime"
)

const aimonikerFixtureURL = "https://aimoniker.top"

func aimonikerFixtureSite(savedURL, sessionURL, websiteURL string) *Site {
	session := &Session{Platform: PlatformNewAPI, BaseURL: sessionURL, UserID: "1", Cookie: "fixture", QuotaPerUnit: 100}
	site := newTestSite("pilot", "user", "workspace", 1, session)
	site.Platform = PlatformNewAPI
	site.BaseURL = savedURL
	site.WebsiteURL = websiteURL
	return site
}

func aimonikerFixtureDirectory(firstID, count, total int, merge bool) map[string]any {
	items := make([]map[string]any, 0, count)
	for id := firstID; id < firstID+count; id++ {
		name := "key-" + strconv.Itoa(id)
		if merge {
			name = "merged"
		}
		items = append(items, map[string]any{"id": id, "name": name, "group": "stable"})
	}
	return map[string]any{"data": map[string]any{"total": total, "items": items}}
}

func TestAimonikerFifteenKeysPublishOneCutoff(t *testing.T) {
	now := time.Date(2031, 2, 3, 4, 5, 6, 0, time.UTC)
	var mu sync.Mutex
	var names []string
	var totals int
	platform := singaporeCostPlatform(t, now, func(req *http.Request) (int, any) {
		mu.Lock()
		defer mu.Unlock()
		if req.URL.Path == "/api/token/" {
			return http.StatusOK, aimonikerFixtureDirectory(1, 15, 15, false)
		}
		q := req.URL.Query()
		if req.URL.Path != "/api/log/self/stat" || q.Get("end_timestamp") != strconv.FormatInt(now.Unix()-60, 10) {
			return http.StatusOK, map[string]any{"success": false, "message": "unexpected window"}
		}
		if name := q.Get("token_name"); name != "" {
			names = append(names, name)
			return http.StatusOK, map[string]any{"data": map[string]any{"quota": 100}}
		}
		totals++
		return http.StatusOK, map[string]any{"data": map[string]any{"quota": 1500}}
	})
	site := aimonikerFixtureSite(aimonikerFixtureURL, aimonikerFixtureURL, "")
	cache := newKeySnapshotTestCache(site)
	svc := NewService(platform, nil, nil, cache)
	svc.now = func() time.Time { return now }
	svc.collectKeyUsageSnapshot(*site)
	got, err := svc.CachedKeyUsageForDate(t.Context(), site.UserID, site.AdminAccountID, "")
	if err != nil || len(got.Sites) != 1 {
		t.Fatalf("读取今日明细失败 %v", err)
	}
	snapshot := got.Sites[0]
	if !snapshot.Complete || snapshot.Status != "ok" || len(snapshot.Items) != 15 || snapshot.CoverageEnd == nil ||
		snapshot.CoverageEnd.Unix() != now.Unix()-60 || snapshot.CollectedRawCost == nil || *snapshot.CollectedRawCost != 15 {
		t.Fatalf("15 项没有形成完整明细，状态 %s，项数 %d，原因 %s", snapshot.Status, len(snapshot.Items), snapshot.Error)
	}
	if totals != 2 || len(names) != 15 {
		t.Fatalf("全部批次只能读两次总额和 15 项明细，实际 %d / %d", totals, len(names))
	}
	for i, name := range names {
		if name != "key-"+strconv.Itoa(i+1) {
			t.Fatalf("第 %d 项未按目录顺序读取", i+1)
		}
	}
}

func TestAimonikerSecondBatchFailureRetainsOnlyPreviousAmounts(t *testing.T) {
	now := time.Date(2031, 2, 3, 4, 5, 6, 0, time.UTC)
	var calls int
	platform := singaporeCostPlatform(t, now, func(req *http.Request) (int, any) {
		if req.URL.Path == "/api/token/" {
			return http.StatusOK, aimonikerFixtureDirectory(1, 15, 15, false)
		}
		calls++
		if calls == 13 {
			return http.StatusTooManyRequests, map[string]any{"message": "rate limited"}
		}
		return http.StatusOK, map[string]any{"data": map[string]any{"quota": 100}}
	})
	site := aimonikerFixtureSite(aimonikerFixtureURL, aimonikerFixtureURL, "")
	cache := newKeySnapshotTestCache(site)
	prior := fixtureKeySnapshot(now.Add(-time.Hour), 7)
	prior.AttemptKeyGroups = map[string]string{"1": "old"}
	if _, err := cache.SaveKeyUsageSnapshot(t.Context(), site.ID, prior); err != nil {
		t.Fatal(err)
	}
	svc := NewService(platform, nil, nil, cache)
	svc.now = func() time.Time { return now }
	svc.collectKeyUsageSnapshot(*site)
	got, err := svc.CachedKeyUsageForDate(t.Context(), site.UserID, site.AdminAccountID, "")
	if err != nil || len(got.Sites) != 1 {
		t.Fatalf("读取今日明细失败 %v", err)
	}
	retained := got.Sites[0]
	if calls != 13 || retained.Status != "retained" || len(retained.Items) != 1 || retained.Items[0].TodayAmount != 7 ||
		len(retained.AttemptKeyGroups) != 15 || retained.AttemptKeyGroups["1"] != "stable" {
		t.Fatalf("第二批失败时不能发布部分金额，实际请求 %d，状态 %s，项数 %d", calls, retained.Status, len(retained.Items))
	}
}

func TestAimonikerPilotScopeAndLegacyDirectoryReuse(t *testing.T) {
	now := time.Date(2031, 2, 3, 4, 5, 6, 0, time.UTC)
	date := businesstime.DateAt(now)
	dayStart, dayEnd, err := businessDayUnixBounds(date)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name         string
		savedURL     string
		sessionURL   string
		websiteURL   string
		historical   bool
		count        int
		total        int
		merge        bool
		failTotal    bool
		pilot        bool
		wantPrefix   []string
		wantStats    int
		wantSnapshot bool
	}{
		{name: "blank website", savedURL: aimonikerFixtureURL, sessionURL: aimonikerFixtureURL, count: 1, total: 1, pilot: true, wantPrefix: []string{"page1", "total", "key-1", "total"}, wantStats: 1, wantSnapshot: true},
		{name: "website differs and default port explicit", savedURL: aimonikerFixtureURL + ":443", sessionURL: aimonikerFixtureURL, websiteURL: "https://other.invalid", count: 12, total: 12, merge: true, pilot: true, wantPrefix: []string{"page1", "total", "merged", "total"}, wantStats: 1, wantSnapshot: true},
		{name: "website cannot opt a host in", savedURL: "https://other.invalid", sessionURL: aimonikerFixtureURL, websiteURL: aimonikerFixtureURL, count: 1, total: 1, wantPrefix: []string{"total", "page1", "key-1", "total"}, wantStats: 1, wantSnapshot: true},
		{name: "different session", savedURL: aimonikerFixtureURL, sessionURL: "https://other.invalid", websiteURL: aimonikerFixtureURL, count: 1, total: 1, wantPrefix: []string{"total", "page1", "key-1", "total"}, wantStats: 1, wantSnapshot: true},
		{name: "unapproved port", savedURL: aimonikerFixtureURL, sessionURL: aimonikerFixtureURL + ":8443", count: 1, total: 1, wantPrefix: []string{"total", "page1", "key-1", "total"}, wantStats: 1, wantSnapshot: true},
		{name: "non HTTPS", savedURL: "http://aimoniker.top", sessionURL: aimonikerFixtureURL, count: 1, total: 1, wantPrefix: []string{"total", "page1", "key-1", "total"}, wantStats: 1, wantSnapshot: true},
		{name: "host suffix", savedURL: aimonikerFixtureURL + ".invalid", sessionURL: aimonikerFixtureURL, count: 1, total: 1, wantPrefix: []string{"total", "page1", "key-1", "total"}, wantStats: 1, wantSnapshot: true},
		{name: "11 distinct statistics enter pilot", savedURL: aimonikerFixtureURL, sessionURL: aimonikerFixtureURL, count: 11, total: 11, failTotal: true, pilot: true, wantPrefix: []string{"page1", "total"}},
		{name: "12 distinct statistics enter the fixed window", savedURL: aimonikerFixtureURL, sessionURL: aimonikerFixtureURL, count: 12, total: 12, pilot: true, failTotal: true, wantPrefix: []string{"page1", "total"}},
		{name: "23 distinct statistics exceed two batches", savedURL: aimonikerFixtureURL, sessionURL: aimonikerFixtureURL, count: 23, total: 23, wantPrefix: []string{"page1", "total"}, wantStats: 23, wantSnapshot: true},
		{name: "second page after legacy total", savedURL: aimonikerFixtureURL, sessionURL: aimonikerFixtureURL, count: 100, total: 101, merge: true, wantPrefix: []string{"page1", "total", "page2", "merged", "total"}, wantStats: 1, wantSnapshot: true},
		{name: "no second page if legacy total fails", savedURL: aimonikerFixtureURL, sessionURL: aimonikerFixtureURL, count: 100, total: 101, failTotal: true, wantPrefix: []string{"page1", "total"}},
		{name: "incomplete first page", savedURL: aimonikerFixtureURL, sessionURL: aimonikerFixtureURL, count: 1, total: 2, wantPrefix: []string{"page1"}},
		{name: "explicit daily closing", savedURL: aimonikerFixtureURL, sessionURL: aimonikerFixtureURL, historical: true, count: 1, total: 1, wantPrefix: []string{"total", "page1", "key-1", "total"}, wantStats: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			queryDate, wantStart, wantEnd := date, dayStart, dayEnd
			if tc.pilot {
				wantEnd = now.Unix() - 60
			}
			if tc.historical {
				queryDate = businesstime.DateAt(now.Add(-24 * time.Hour))
				wantStart, wantEnd = dayStart-86400, dayEnd-86400
			}
			var mu sync.Mutex
			var calls []string
			statsCalls := 0
			platform := singaporeCostPlatform(t, now, func(req *http.Request) (int, any) {
				mu.Lock()
				defer mu.Unlock()
				q := req.URL.Query()
				switch req.URL.Path {
				case "/api/token/":
					page := q.Get("p")
					calls = append(calls, "page"+page)
					switch page {
					case "1":
						return http.StatusOK, aimonikerFixtureDirectory(1, tc.count, tc.total, tc.merge)
					case "2":
						return http.StatusOK, aimonikerFixtureDirectory(101, 1, tc.total, tc.merge)
					}
				case "/api/log/self/stat":
					if q.Get("start_timestamp") != strconv.FormatInt(wantStart, 10) || q.Get("end_timestamp") != strconv.FormatInt(wantEnd, 10) {
						t.Errorf("query interval=%v, want [%d, %d]", q, wantStart, wantEnd)
					}
					if name := q.Get("token_name"); name != "" {
						calls = append(calls, name)
						statsCalls++
						return http.StatusOK, map[string]any{"data": map[string]any{"quota": 100}}
					}
					calls = append(calls, "total")
					if tc.failTotal {
						return http.StatusForbidden, map[string]any{"message": "fixture total unavailable"}
					}
					return http.StatusOK, map[string]any{"data": map[string]any{"quota": tc.wantStats * 100}}
				}
				t.Errorf("unexpected request: %s", req.URL.Path)
				return http.StatusNotFound, nil
			})
			site := aimonikerFixtureSite(tc.savedURL, tc.sessionURL, tc.websiteURL)
			cache := newKeySnapshotTestCache(site)
			svc := NewService(platform, nil, nil, cache)
			svc.now = func() time.Time { return now }
			if tc.historical {
				result, err := svc.KeyUsageForDate(t.Context(), site.UserID, site.AdminAccountID, queryDate)
				if err != nil || len(result.Sites) != 1 || !result.Sites[0].Complete || result.Sites[0].CoverageEnd != nil {
					t.Fatalf("daily closing: %+v, %v", result, err)
				}
			} else {
				svc.collectKeyUsageSnapshot(*site)
				got, err := cache.GetKeyUsageSnapshot(t.Context(), site.ID)
				if err != nil || got == nil || got.Complete != tc.wantSnapshot || (got.CoverageEnd != nil) != (tc.pilot && tc.wantSnapshot) {
					t.Fatalf("snapshot=%+v err=%v", got, err)
				}
				if got.CoverageEnd != nil && got.CoverageEnd.Unix() != wantEnd {
					t.Errorf("coverage=%s, want seconds %d", got.CoverageEnd, wantEnd)
				}
				if tc.merge && tc.wantSnapshot && (len(got.Items) != 1 || !got.Items[0].Merged || len(got.Items[0].KeyIDs) != tc.total) {
					t.Errorf("merged directory not preserved: %+v", got.Items)
				}
				if tc.failTotal && (!strings.Contains(got.FailureReason, "total unavailable") || strings.Contains(got.FailureReason, "fixture")) {
					t.Errorf("total cause should retain the reason and redact the fixture credential: %q", got.FailureReason)
				}
			}
			if len(calls) < len(tc.wantPrefix) || !reflect.DeepEqual(calls[:len(tc.wantPrefix)], tc.wantPrefix) || statsCalls != tc.wantStats {
				t.Fatalf("calls=%v, want prefix %v, statistics=%d want %d", calls, tc.wantPrefix, statsCalls, tc.wantStats)
			}
			if tc.wantStats == 23 && (len(calls) != 26 || calls[len(calls)-1] != "total") {
				t.Fatalf("oversized directory must be read once between totals: %v", calls)
			}
			if tc.wantStats != 23 && len(calls) != len(tc.wantPrefix) {
				t.Fatalf("unexpected calls: %v", calls)
			}
		})
	}
}

func TestAimonikerPilotFirstMinuteKeepsPreviousDayOutOfToday(t *testing.T) {
	midnight := time.Date(2031, 2, 2, 16, 0, 0, 0, time.UTC)
	now := midnight.Add(59*time.Second + 999*time.Millisecond)
	calls := 0
	platform := singaporeCostPlatform(t, now, func(req *http.Request) (int, any) {
		calls++
		if req.URL.Path == "/api/token/" {
			return http.StatusOK, aimonikerFixtureDirectory(1, 1, 1, false)
		}
		if now.Before(midnight.Add(time.Minute)) || req.URL.Query().Get("end_timestamp") != strconv.FormatInt(midnight.Unix(), 10) {
			t.Errorf("statistics outside the first complete window: %s", req.URL.RawQuery)
		}
		return http.StatusOK, map[string]any{"data": map[string]any{"quota": 0}}
	})
	site := aimonikerFixtureSite(aimonikerFixtureURL, aimonikerFixtureURL, "")
	cache := newKeySnapshotTestCache(site)
	prior := fixtureKeySnapshot(midnight.Add(-time.Hour), 4)
	oldCutoff := midnight.Add(-2 * time.Hour)
	prior.CoverageEnd = &oldCutoff
	if _, err := cache.SaveKeyUsageSnapshot(t.Context(), site.ID, prior); err != nil {
		t.Fatal(err)
	}
	svc := NewService(platform, nil, nil, cache)
	svc.now = func() time.Time { return now }
	svc.collectKeyUsageSnapshot(*site)

	today, err := svc.CachedKeyUsageForDate(t.Context(), site.UserID, site.AdminAccountID, "")
	if err != nil || len(today.Sites) != 1 || today.Sites[0].Complete || today.Sites[0].CoverageEnd != nil || len(today.Sites[0].Items) != 0 || !strings.Contains(today.Sites[0].Error, "今天开始尚不足一分钟") || calls != 1 {
		t.Fatalf("first minute must show no amounts; result=%+v calls=%d err=%v", today, calls, err)
	}

	now = midnight.Add(time.Minute)
	svc.collectKeyUsageSnapshot(*site)
	today, err = svc.CachedKeyUsageForDate(t.Context(), site.UserID, site.AdminAccountID, "")
	if err != nil || len(today.Sites) != 1 || !today.Sites[0].Complete || today.Sites[0].CoverageEnd == nil || !today.Sites[0].CoverageEnd.Equal(midnight) || len(today.Sites[0].Items) != 1 || today.Sites[0].Items[0].RawAmount != 0 || calls != 5 {
		t.Fatalf("first eligible attempt must publish midnight and explicit zero: result=%+v calls=%d err=%v", today, calls, err)
	}
}

func aimonikerJSONResponse(req *http.Request, status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body)), Request: req}
}

const aimonikerOneKeyJSON = `{"data":{"total":1,"items":[{"id":1,"name":"one","group":"stable"}]}}`
const aimonikerTwoKeysJSON = `{"data":{"total":2,"items":[{"id":1,"name":"one","group":"stable"},{"id":2,"name":"two","group":"stable"}]}}`
const aimonikerAmountJSON = `{"data":{"quota":100}}`

func TestAimonikerPilotStopsOnRedirectRateLimitAndSimilarTotals(t *testing.T) {
	now := time.Date(2031, 2, 3, 4, 5, 6, 0, time.UTC)
	for _, tc := range []struct {
		name   string
		failAt int
		status int
		cause  string
	}{
		{"directory redirect", 1, http.StatusFound, "上游接口返回跳转"},
		{"first total redirect", 2, http.StatusFound, "上游接口返回跳转"},
		{"key redirect", 3, http.StatusFound, "上游接口返回跳转"},
		{"second total redirect", 4, http.StatusFound, "上游接口返回跳转"},
		{"rate limited on key", 3, http.StatusTooManyRequests, "rate limit"},
		{"key total missing while totals unchanged", 4, http.StatusOK, "与Key合计"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			followed := 0
			client := NewHTTPClient(&http.Client{Transport: keyUsageRoundTripFunc(func(req *http.Request) (*http.Response, error) {
				if req.URL.Host != "aimoniker.top" {
					followed++
					return aimonikerJSONResponse(req, http.StatusOK, aimonikerAmountJSON), nil
				}
				calls++
				if calls == tc.failAt && tc.status == http.StatusFound {
					resp := aimonikerJSONResponse(req, tc.status, "")
					resp.Header.Set("Location", "https://redirected.invalid/foreign")
					return resp, nil
				}
				if calls == tc.failAt && tc.status == http.StatusTooManyRequests {
					resp := aimonikerJSONResponse(req, tc.status, `{"message":"fixture rate limit"}`)
					resp.Header.Set("Retry-After", "1")
					return resp, nil
				}
				if calls == 1 {
					directory := aimonikerOneKeyJSON
					if tc.status == http.StatusTooManyRequests {
						directory = aimonikerTwoKeysJSON
					}
					return aimonikerJSONResponse(req, http.StatusOK, directory), nil
				}
				if tc.status == http.StatusOK && calls == 3 {
					return aimonikerJSONResponse(req, http.StatusOK, `{"data":{"quota":90}}`), nil
				}
				return aimonikerJSONResponse(req, http.StatusOK, aimonikerAmountJSON), nil
			})})
			platform := NewPlatformService(client)
			site := aimonikerFixtureSite(aimonikerFixtureURL, aimonikerFixtureURL, "")
			cache := newKeySnapshotTestCache(site)
			prior := fixtureKeySnapshot(now.Add(-time.Hour), 7)
			priorCutoff := prior.StartedAt.Add(-time.Minute)
			prior.CoverageEnd = &priorCutoff
			if _, err := cache.SaveKeyUsageSnapshot(t.Context(), site.ID, prior); err != nil {
				t.Fatal(err)
			}
			svc := NewService(platform, nil, nil, cache)
			svc.now = func() time.Time { return now }
			svc.collectKeyUsageSnapshot(*site)
			got, err := svc.CachedKeyUsageForDate(t.Context(), site.UserID, site.AdminAccountID, "")
			if err != nil || len(got.Sites) != 1 {
				t.Fatalf("sites=%+v err=%v", got, err)
			}
			retained := got.Sites[0]
			if calls != tc.failAt || followed != 0 || retained.Status != "retained" || retained.CollectedRawCost == nil || *retained.CollectedRawCost != 7 ||
				retained.CollectedAt == nil || !retained.CollectedAt.Equal(prior.CollectedAt) ||
				retained.CoverageEnd == nil || !retained.CoverageEnd.Equal(priorCutoff) || !strings.Contains(retained.Error, tc.cause) || strings.Contains(retained.Error, "fixture") {
				t.Fatalf("calls=%d redirected=%d site=%+v, want unchanged amount with cause %q", calls, followed, retained, tc.cause)
			}
			if tc.failAt == 1 && retained.AttemptKeyGroups != nil || tc.failAt > 1 && retained.AttemptKeyGroups["1"] != "stable" {
				t.Fatal("失败后仅能使用本轮已经完整读取的目录")
			}
		})
	}
}

func TestAimonikerPilotPacesActualWritesAfterDelayedConnection(t *testing.T) {
	now := time.Date(2031, 2, 3, 4, 5, 6, 0, time.UTC)
	site := aimonikerFixtureSite(aimonikerFixtureURL, aimonikerFixtureURL, "")
	var entered, written []time.Time
	var paths []string
	var firstCompleted time.Time
	client := NewHTTPClient(&http.Client{Transport: keyUsageRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.Path == "/api/token/" {
			paths = append(paths, "directory")
			return aimonikerJSONResponse(req, http.StatusOK, aimonikerTwoKeysJSON), nil
		}
		key := req.URL.Query().Get("token_name")
		if key == "" {
			paths = append(paths, "total")
			return aimonikerJSONResponse(req, http.StatusOK, aimonikerAmountJSON), nil
		}
		paths = append(paths, key)
		entered = append(entered, time.Now())
		if key == "one" {
			time.Sleep(450 * time.Millisecond)
		}
		trace := httptrace.ContextClientTrace(req.Context())
		if trace == nil || trace.WroteRequest == nil {
			return nil, errors.New("write trace missing")
		}
		written = append(written, time.Now())
		trace.WroteRequest(httptrace.WroteRequestInfo{})
		if key == "one" {
			time.Sleep(1500 * time.Millisecond)
			firstCompleted = time.Now()
			return aimonikerJSONResponse(req, http.StatusOK, aimonikerAmountJSON), nil
		}
		return aimonikerJSONResponse(req, http.StatusOK, `{"data":{"quota":0}}`), nil
	})})
	platform := NewPlatformService(client)
	ctx, cancel := context.WithTimeout(t.Context(), keyUsageCollectionTimeout)
	defer cancel()
	items, total, coverage, err := platform.fetchAimonikerKeyCollection(ctx, *site.Session, nil, businesstime.DateAt(now), now, &map[string]string{})
	if err != nil || len(items) != 2 || total != 1 || coverage == nil {
		t.Fatalf("collection=%+v total=%v cutoff=%v err=%v", items, total, coverage, err)
	}
	if !reflect.DeepEqual(paths, []string{"directory", "total", "one", "two", "total"}) ||
		len(written) != 2 || len(entered) != 2 || written[0].Sub(entered[0]) < 400*time.Millisecond ||
		entered[1].Before(firstCompleted) || entered[1].Sub(written[0]) < 3500*time.Millisecond || entered[1].Sub(firstCompleted) >= 3*time.Second {
		t.Fatalf("next request must wait for completion and pace from the first write, paths=%v entered=%v written=%v first completed=%v", paths, entered, written, firstCompleted)
	}
	t.Logf("write spacing %v, first connection delay %v, next request after first completed %v",
		written[1].Sub(written[0]), written[0].Sub(entered[0]), entered[1].Sub(firstCompleted))
}

type aimonikerBlockingBody struct {
	ctx context.Context
}

func (b aimonikerBlockingBody) Read([]byte) (int, error) {
	<-b.ctx.Done()
	return 0, b.ctx.Err()
}

func (aimonikerBlockingBody) Close() error { return nil }

func TestAimonikerPilotBoundedReadAndCancellation(t *testing.T) {
	now := time.Date(2031, 2, 3, 4, 5, 6, 0, time.UTC)
	for _, mode := range []string{"insufficient time before statistics", "twenty second request limit", "slow response body", "explicit cancellation", "success after parent budget"} {
		t.Run(mode, func(t *testing.T) {
			budget := keyUsageCollectionTimeout
			if mode == "insufficient time before statistics" {
				budget = time.Second
			} else if mode == "slow response body" || mode == "success after parent budget" {
				budget = 100 * time.Millisecond
			}
			ctx, cancel := context.WithTimeout(t.Context(), budget)
			defer cancel()
			calls := 0
			client := NewHTTPClient(&http.Client{Transport: keyUsageRoundTripFunc(func(req *http.Request) (*http.Response, error) {
				calls++
				deadline, bounded := req.Context().Deadline()
				remaining := time.Until(deadline)
				if !bounded || remaining > 20*time.Second || mode == "twenty second request limit" && remaining < 19*time.Second {
					t.Errorf("every attempt must cap its deadline at 20s, got %v", deadline)
				}
				switch calls {
				case 1:
					if mode == "insufficient time before statistics" {
						return aimonikerJSONResponse(req, http.StatusOK, aimonikerTwoKeysJSON), nil
					}
					return aimonikerJSONResponse(req, http.StatusOK, aimonikerOneKeyJSON), nil
				case 3:
					switch mode {
					case "slow response body":
						resp := aimonikerJSONResponse(req, http.StatusOK, "")
						resp.Body = aimonikerBlockingBody{ctx: req.Context()}
						return resp, nil
					case "explicit cancellation":
						cancel()
						return nil, req.Context().Err()
					}
				case 4:
					if mode == "success after parent budget" {
						<-ctx.Done()
					}
				}
				return aimonikerJSONResponse(req, http.StatusOK, aimonikerAmountJSON), nil
			})})
			platform := NewPlatformService(client)
			site := aimonikerFixtureSite(aimonikerFixtureURL, aimonikerFixtureURL, "")
			items, total, coverage, err := platform.fetchAimonikerKeyCollection(ctx, *site.Session, nil, businesstime.DateAt(now), now, &map[string]string{})
			if mode == "twenty second request limit" {
				if err != nil || len(items) != 1 || total != 1 || coverage == nil || calls != 4 {
					t.Fatalf("valid bounded collection: items=%+v cutoff=%v err=%v calls=%d", items, coverage, err, calls)
				}
				return
			}
			if err == nil || len(items) != 0 || total != 0 || coverage != nil {
				t.Fatalf("failed attempt produced an amount: items=%+v total=%v cutoff=%v err=%v", items, total, coverage, err)
			}
			switch mode {
			case "insufficient time before statistics":
				if calls != 1 || !strings.Contains(costFailureCause(err), "剩余时间不足") {
					t.Errorf("budget must stop after the directory, calls=%d err=%v", calls, err)
				}
			case "explicit cancellation":
				if calls != 3 || !errors.Is(err, context.Canceled) {
					t.Errorf("cancellation must stop remaining requests, calls=%d err=%v", calls, err)
				}
			case "slow response body":
				if calls != 3 || !errors.Is(err, context.DeadlineExceeded) {
					t.Errorf("slow body must be a timeout, calls=%d err=%v", calls, err)
				}
			case "success after parent budget":
				if calls != 4 || !errors.Is(err, context.DeadlineExceeded) {
					t.Errorf("late results must be discarded, calls=%d err=%v", calls, err)
				}
			}
		})
	}
}

func TestAimonikerPilotRejectsResultsForChangedSiteAndNewerAttempts(t *testing.T) {
	for _, mode := range []string{"saved URL changed", "session changed", "newer attempt finished", "clock crossed midnight"} {
		t.Run(mode, func(t *testing.T) {
			now := time.Date(2031, 2, 3, 15, 59, 59, 0, time.UTC)
			site := aimonikerFixtureSite(aimonikerFixtureURL, aimonikerFixtureURL, "")
			cache := newKeySnapshotTestCache(site)
			totalCalls := 0
			platform := singaporeCostPlatform(t, now, func(req *http.Request) (int, any) {
				if req.URL.Path == "/api/token/" {
					return http.StatusOK, aimonikerFixtureDirectory(1, 1, 1, false)
				}
				if req.URL.Query().Get("token_name") == "" {
					totalCalls++
					if totalCalls == 2 {
						switch mode {
						case "saved URL changed", "session changed":
							changed := cloneSite(site)
							if mode == "saved URL changed" {
								changed.BaseURL = "https://different.invalid"
							} else {
								changed.Session.Cookie = "fixture-replaced"
							}
							if err := cache.Set(t.Context(), &changed); err != nil {
								t.Fatal(err)
							}
						case "newer attempt finished":
							newer := fixtureKeySnapshot(now.Add(time.Second), 8)
							if _, err := cache.SaveKeyUsageSnapshot(t.Context(), site.ID, newer); err != nil {
								t.Fatal(err)
							}
						case "clock crossed midnight":
							now = now.Add(time.Second)
						}
					}
				}
				return http.StatusOK, map[string]any{"data": map[string]any{"quota": 100}}
			})
			svc := NewService(platform, nil, nil, cache)
			svc.now = func() time.Time { return now }
			svc.collectKeyUsageSnapshot(*site)

			got, err := cache.GetKeyUsageSnapshot(t.Context(), site.ID)
			if err != nil || totalCalls != 2 {
				t.Fatalf("test did not reach the delayed verification: calls=%d err=%v", totalCalls, err)
			}
			if mode == "newer attempt finished" {
				if got == nil || !got.Complete || got.CollectedRawCost == nil || *got.CollectedRawCost != 8 || got.CoverageEnd != nil {
					t.Fatalf("newer snapshot overwritten by delayed attempt: %+v", got)
				}
			} else if got != nil {
				t.Fatalf("%s published a stale snapshot: %+v", mode, got)
			}
		})
	}
}
