package my_sites

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"transithub/backend/internal/modules/settings"
	"transithub/backend/internal/modules/upstream"
	"transithub/backend/internal/shared/businesstime"
	"transithub/backend/internal/shared/workspacescope"
)

// Freeze B's first peek after it captures fresh evidence, then let A complete
// its write. B will acquire the released workspace permit with stale inputs.
type newAPIGroupPausedPeek struct {
	*newAPIGroupCriticalObservation
	count             atomic.Int32
	captured, proceed chan struct{}
}

func (r *newAPIGroupPausedPeek) PeekNewAPIGroupObservation(u, w, site, key, account string) (NewAPIGroupObservation, bool) {
	o, ok := r.newAPIGroupCriticalObservation.PeekNewAPIGroupObservation(u, w, site, key, account)
	if r.count.Add(1) == 1 {
		close(r.captured)
		<-r.proceed
	}
	return o, ok
}
func TestNewAPIGroupRegistrationSecondPeekAfterPreviousRoundFinishes(t *testing.T) {
	s, repo, sites, reader, remote, main, rows, stock := newAPIGroupCriticalFixture(t, "new", "old", true)
	barrier := &newAPIGroupPausedPeek{newAPIGroupCriticalObservation: reader, captured: make(chan struct{}), proceed: make(chan struct{})}
	s.SetGroupObservationReader(barrier)
	var released sync.Once
	defer released.Do(func() { close(barrier.proceed) })
	done := make(chan *upstream.NewAPIGroupRegistrationSummary, 1)
	go func() { done <- s.NotifyNewAPIGroupRegistration(t.Context(), "u", "w", main, rows, stock, nil) }()
	select {
	case <-barrier.captured:
	case <-time.After(2 * time.Second):
		t.Fatal("first peek did not capture evidence")
	}
	a := s.NotifyNewAPIGroupRegistration(t.Context(), "u", "w", main, rows, stock, nil)
	released.Do(func() { close(barrier.proceed) })
	if a == nil || a.Updated != 1 {
		t.Fatal("A did not finish its actual write")
	}
	select {
	case b := <-done:
		if b == nil || b.Unconfirmed != 1 || repo.reads.Load() != 1 || sites.reads.Load() != 1 || remote.requests.Load() != 1 {
			t.Fatal("B rechecked or resent already-attempted evidence after A released its permit")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("B did not complete")
	}
}

type newAPIGroupWorkspaceReaders map[string]*newAPIGroupCriticalObservation

func (m newAPIGroupWorkspaceReaders) PeekNewAPIGroupObservation(u, w, site, key, account string) (NewAPIGroupObservation, bool) {
	if r := m[w]; r != nil {
		return r.PeekNewAPIGroupObservation(u, w, site, key, account)
	}
	return NewAPIGroupObservation{}, false
}
func (m newAPIGroupWorkspaceReaders) RecheckObservation(o NewAPIGroupObservation, keys []string, account string, cap int) bool {
	return m[o.WorkspaceID].RecheckObservation(o, keys, account, cap)
}
func (m newAPIGroupWorkspaceReaders) MarkObservationAttempted(o NewAPIGroupObservation, account string) {
	m[o.WorkspaceID].MarkObservationAttempted(o, account)
}

type newAPIGroupWorkspaceSites map[string]*newAPIGroupCriticalSites

func (m newAPIGroupWorkspaceSites) GetSite(ctx context.Context, id string) (*upstream.Site, error) {
	if s := m[id]; s != nil {
		return s.GetSite(ctx, id)
	}
	return nil, nil
}

func TestNewAPIGroupRegistrationDifferentWorkspacesIndependently(t *testing.T) {
	s, repo, sites, reader, peer, main, rows, stock := newAPIGroupCriticalFixture(t, "new", "old", true)
	_, _, sites2, reader2, peer2, main2, rows2, stock2 := newAPIGroupCriticalFixture(t, "other", "old", true)
	rows2[0].ID, rows2[0].WorkspaceAdminAccountID, rows2[0].UpstreamSiteID = "conn2", "w2", "site2"
	sites2.site.ID, sites2.site.AdminAccountID = "site2", "w2"
	reader2.observation.WorkspaceID, reader2.observation.SiteID, reader2.observation.Source = "w2", "site2", newAPIGroupSource(sites2.site)
	main2.BaseURL = "https://main2.invalid"
	s.upstreamLookup = newAPIGroupWorkspaceSites{"site": sites, "site2": sites2}
	s.SetGroupObservationReader(newAPIGroupWorkspaceReaders{"w": reader, "w2": reader2})
	repo.rows = append(repo.rows, rows2...)
	s.platformService = upstream.NewPlatformService(upstream.NewHTTPClient(&http.Client{Transport: scopedRoundTripper(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host == "main2.invalid" {
			return peer2.RoundTrip(r)
		}
		return peer.RoundTrip(r)
	})}))
	peer.entered, peer.release = make(chan struct{}), make(chan struct{})
	var released sync.Once
	defer released.Do(func() { close(peer.release) })
	done := make(chan *upstream.NewAPIGroupRegistrationSummary, 1)
	go func() { done <- s.NotifyNewAPIGroupRegistration(t.Context(), "u", "w", main, rows, stock, nil) }()
	select {
	case <-peer.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("workspace A did not reach its peer")
	}
	done2 := make(chan *upstream.NewAPIGroupRegistrationSummary, 1)
	go func() { done2 <- s.NotifyNewAPIGroupRegistration(t.Context(), "u", "w2", main2, rows2, stock2, nil) }()
	select {
	case b := <-done2:
		if b == nil || b.Updated != 1 || peer2.requests.Load() != 1 || sites2.reads.Load() != 1 {
			t.Fatal("workspace B blocked by unrelated workspace A")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("workspace B could not proceed independently")
	}
	released.Do(func() { close(peer.release) })
	select {
	case a := <-done:
		if a == nil || a.Updated != 1 || repo.reads.Load() != 2 || sites.reads.Load() != 1 || peer.requests.Load() != 1 {
			t.Fatal("one round did not keep its own resource budget")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("workspace A did not complete")
	}
}

// Same site, two bound accounts sharing the observed Key. A cached observation
// can have a previously established attempt ceiling of one despite two current
// accounts (the Key ID set did not change).
type newAPIGroupLimitedReader struct {
	*newAPIGroupCriticalObservation
	remainingCap int
}

func (r *newAPIGroupLimitedReader) RecheckObservation(o NewAPIGroupObservation, keys []string, account string, cap int) bool {
	if cap != 2 {
		return false
	}
	if cap > r.remainingCap {
		cap = r.remainingCap
	}
	return r.newAPIGroupCriticalObservation.RecheckObservation(o, keys, account, cap)
}

type newAPIGroupBudgetRepo struct {
	*newAPIGroupCriticalRepo
	deadline    time.Time
	hasDeadline bool
}

func (r *newAPIGroupBudgetRepo) ListRealConnections(ctx context.Context, u, w string) ([]RealConnection, error) {
	r.deadline, r.hasDeadline = ctx.Deadline()
	return r.newAPIGroupCriticalRepo.ListRealConnections(ctx, u, w)
}
func newAPIGroupTwoAccounts(rows []RealConnection, stock map[string]upstream.Sub2APIAccountGroupObservation) ([]RealConnection, map[string]upstream.Sub2APIAccountGroupObservation) {
	second := rows[0]
	second.ID, second.AdminAccountID = "conn2", "102"
	rows = append(append([]RealConnection{}, rows...), second)
	info := stock["101"]
	info.AccountID = "102"
	stock["102"] = info
	return rows, stock
}
func newAPIGroupMultiReceipt(t *testing.T, r *http.Request) (*http.Response, error) {
	t.Helper()
	parts := strings.Split(r.URL.Path, "/")
	if len(parts) != 7 {
		t.Error("unexpected path in multi-account fixture")
		return c5SafeResponse(r, 400, map[string]any{"code": 400}), nil
	}
	id, err := strconv.Atoi(parts[5])
	if err != nil || r.Method != http.MethodPut || !strings.HasSuffix(r.URL.Path, "/upstream-billing-probe") || r.Header.Get("X-Admin-Account-Contract") != "standard" {
		t.Error("unexpected request in multi-account synthetic peer")
		return c5SafeResponse(r, 400, map[string]any{"code": 400}), nil
	}
	var body struct {
		Update struct {
			Group string `json:"group"`
		} `json:"newapi_group_update"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		t.Error("malformed request")
		return c5SafeResponse(r, 400, map[string]any{"code": 400}), nil
	}
	return c5SafeResponse(r, 200, map[string]any{"code": 0, "data": map[string]any{"account_id": id, "upstream_newapi_group": body.Update.Group, "changed": true}}), nil
}
func TestNewAPIGroupRegistrationSerialAndCapacity(t *testing.T) {
	for _, cap := range []int{1, 2} {
		t.Run(strconv.Itoa(cap), func(t *testing.T) {
			s, repo, sites, reader, _, main, rows, stock := newAPIGroupCriticalFixture(t, "new", "old", true)
			rows, stock = newAPIGroupTwoAccounts(rows, stock)
			repo.rows = rows
			s.SetGroupObservationReader(&newAPIGroupLimitedReader{newAPIGroupCriticalObservation: reader, remainingCap: cap})
			calls := make(chan string, 2)
			release := make(chan struct{})
			var once sync.Once
			defer once.Do(func() { close(release) })
			s.platformService = upstream.NewPlatformService(upstream.NewHTTPClient(&http.Client{Transport: scopedRoundTripper(func(r *http.Request) (*http.Response, error) {
				calls <- r.URL.Path
				if strings.Contains(r.URL.Path, "/101/") {
					<-release
				}
				return newAPIGroupMultiReceipt(t, r)
			})}))
			done := make(chan *upstream.NewAPIGroupRegistrationSummary, 1)
			go func() { done <- s.NotifyNewAPIGroupRegistration(t.Context(), "u", "w", main, rows, stock, nil) }()
			select {
			case first := <-calls:
				if !strings.Contains(first, "/101/") {
					t.Fatal("first account order changed")
				}
			case <-time.After(2 * time.Second):
				t.Fatal("first account not sent")
			}
			select {
			case <-calls:
				t.Fatal("second account sent while first PUT in flight")
			case <-time.After(80 * time.Millisecond):
			}
			once.Do(func() { close(release) })
			var res *upstream.NewAPIGroupRegistrationSummary
			select {
			case res = <-done:
			case <-time.After(2 * time.Second):
				t.Fatal("round did not finish")
			}
			if res == nil || res.Updated != cap || res.Unconfirmed != 2-cap || repo.reads.Load() != 1 || sites.reads.Load() != 1 || !reader.attempted["101"] || reader.attempted["102"] != (cap == 2) || len(calls) != cap-1 {
				t.Fatal("each account was not serialized within one DB/site read and remaining observation capacity")
			}
		})
	}
}

func TestNewAPIGroupRegistrationRoundBudgetAndUnsentRelease(t *testing.T) {
	t.Run("whole-round-and-parent-deadline", func(t *testing.T) {
		s, repo, sites, reader, _, main, rows, stock := newAPIGroupCriticalFixture(t, "new", "old", true)
		rows, stock = newAPIGroupTwoAccounts(rows, stock)
		repo.rows = rows
		budgetRepo := &newAPIGroupBudgetRepo{newAPIGroupCriticalRepo: repo}
		s.connRepository = budgetRepo
		var requests int
		s.platformService = upstream.NewPlatformService(upstream.NewHTTPClient(&http.Client{Transport: scopedRoundTripper(func(r *http.Request) (*http.Response, error) {
			requests++
			deadline, ok := r.Context().Deadline()
			if !ok || time.Until(deadline) > 5*time.Second || time.Until(deadline) < 4*time.Second {
				t.Error("individual PUT did not receive 5-second budget")
			}
			return newAPIGroupMultiReceipt(t, r)
		})}))
		start := time.Now()
		got := s.NotifyNewAPIGroupRegistration(t.Context(), "u", "w", main, rows, stock, nil)
		if !budgetRepo.hasDeadline || budgetRepo.deadline.Before(start.Add(9*time.Second)) || budgetRepo.deadline.After(start.Add(10*time.Second+100*time.Millisecond)) || got == nil || got.Updated != 2 || requests != 2 {
			t.Fatal("shared sender did not enforce 10-second round deadline and separate per-PUT budget")
		}
		reader.reset("new")
		requests = 0
		ctx, cancel := context.WithTimeout(t.Context(), 400*time.Millisecond)
		defer cancel()
		parentDeadline, _ := ctx.Deadline()
		s.platformService = upstream.NewPlatformService(upstream.NewHTTPClient(&http.Client{Transport: scopedRoundTripper(func(r *http.Request) (*http.Response, error) {
			requests++
			d, ok := r.Context().Deadline()
			if !ok || !d.Equal(parentDeadline) {
				t.Error("PUT extended the caller's remaining round deadline")
			}
			<-r.Context().Done()
			return nil, r.Context().Err()
		})}))
		got = s.NotifyNewAPIGroupRegistration(ctx, "u", "w", main, rows, stock, nil)
		if !budgetRepo.deadline.Equal(parentDeadline) || got == nil || got.Unconfirmed != 2 || requests != 1 || !reader.attempted["101"] || reader.attempted["102"] || repo.reads.Load() != 2 || sites.reads.Load() != 2 {
			t.Fatal("expired round did not leave remaining account unsent/unmarked")
		}
	})
	t.Run("cancel-before-send-releases-permit", func(t *testing.T) {
		s, repo, sites, reader, peer, main, rows, stock := newAPIGroupCriticalFixture(t, "new", "old", true)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		got := s.NotifyNewAPIGroupRegistration(ctx, "u", "w", main, rows, stock, func(summary upstream.NewAPIGroupRegistrationSummary) {
			if len(summary.Issues) > 0 && strings.Contains(summary.Issues[0].Detail, "正在发送") {
				cancel()
			}
		})
		if got == nil || got.Unconfirmed != 1 || ctx.Err() == nil || reader.attempted["101"] || peer.requests.Load() != 0 {
			t.Fatal("known-unsent cancellation was incorrectly marked as attempted")
		}
		got = s.NotifyNewAPIGroupRegistration(t.Context(), "u", "w", main, rows, stock, nil)
		if got == nil || got.Updated != 1 || peer.requests.Load() != 1 || repo.reads.Load() != 2 || sites.reads.Load() != 2 {
			t.Fatal("cancelled round retained permit or blocked an unsent account")
		}
	})
}

type newAPIGroupScheduleMarkers struct {
	*scheduleMarkersFake
	claims, completes int
}

func (m *newAPIGroupScheduleMarkers) claim(ctx context.Context, k string, v []byte) (bool, error) {
	m.claims++
	return m.scheduleMarkersFake.claim(ctx, k, v)
}
func (m *newAPIGroupScheduleMarkers) complete(ctx context.Context, k string, old, v []byte) error {
	m.completes++
	return m.scheduleMarkersFake.complete(ctx, k, old, v)
}

func TestNewAPIGroupRegistrationScheduledSummaryUsesIndependentMarker(t *testing.T) {
	now := time.Date(2026, 12, 2, 9, 0, 0, 0, businesstime.Location())
	scope := workspacescope.Scope{UserID: "u", AdminAccountID: "w", CreatedAt: "2026-10-01T00:00:00Z"}
	cfg := &scheduleConfigFake{items: []settings.MainAccountCheckWorkspace{{Scope: scope, Registration: settings.NewAPIGroupRegistrationConfig{Enabled: true, Time: "09:00"}, HasRegistrationCandidates: true, Config: settings.MainAccountCheckConfig{Enabled: true, Times: []string{"09:00", "13:00", "18:00", "22:00"}}}}}
	markers := &newAPIGroupScheduleMarkers{scheduleMarkersFake: &scheduleMarkersFake{values: map[string]string{}}}
	s := &InventorySchedule{configs: cfg, markers: markers, now: func() time.Time { return now }, wake: make(chan struct{}, 1), check: func(context.Context, workspacescope.Scope, bool, string) (ScopedCheckResult, error) {
		return ScopedCheckResult{ConfirmedStatuses: map[string]string{"local": "active"}}, nil
	}, register: func(context.Context, workspacescope.Scope) (*upstream.NewAPIGroupRegistrationSummary, string, string) {
		return &upstream.NewAPIGroupRegistrationSummary{Updated: 2, Unchanged: 1, Unconfirmed: 2, Issues: []upstream.NewAPIGroupRegistrationIssue{{AccountID: "synthetic-unique-id", AccountName: "synthetic-unique-name", Detail: "第一条安全原因", Next: "第一条处理建议"}, {AccountID: "second-id", Detail: "第二条原因", Next: "第二条建议"}}}, "", ""
	}}
	s.collect(t.Context(), now)
	job, ok := s.pop()
	if !ok || job.registration {
		t.Fatal("due job missing")
	}
	s.run(t.Context(), job)
	rec, err := s.RecentMainAccountCheck(t.Context(), scope)
	if err != nil || rec == nil || rec.Status != "success" || rec.ConfirmedActive != 1 || rec.Unconfirmed != 0 || markers.claims != 1 || len(markers.values) != 1 {
		t.Fatal("metadata outcome altered old existence record")
	}
	job, ok = s.pop()
	if !ok || !job.registration {
		t.Fatal("registration must follow the account check")
	}
	s.run(t.Context(), job)
	registration, err := s.RecentNewAPIGroupRegistration(t.Context(), scope)
	if err != nil || registration == nil || registration.Status != "partial" || registration.NewAPIGroupRegistration == nil {
		t.Fatal("missing separate registration result")
	}
	summary := registration.NewAPIGroupRegistration
	if summary.Updated != 2 || summary.Unchanged != 1 || summary.Unconfirmed != 2 || len(summary.Issues) != 1 || summary.Issues[0].Detail != "第一条安全原因" || summary.Issues[0].Next != "第一条处理建议" || summary.Issues[0].AccountName != "" || summary.Issues[0].AccountID != "" || markers.claims != 2 || markers.completes != 2 || len(markers.values) != 2 {
		t.Fatal("metadata result did not use a separate marker with independent counts and first safe cause only")
	}
	for key, raw := range markers.values {
		if strings.Contains(raw, "newAPIGroupRegistration") != strings.HasPrefix(key, "my-sites:newapi-group-registration:") {
			t.Fatal("account check and registration records mixed")
		}
		if strings.Contains(raw, "synthetic-unique") || strings.Contains(raw, "第二条") {
			t.Fatal("scheduled record retained private per-account details")
		}
	}
}
