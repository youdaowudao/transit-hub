package my_sites

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"transithub/backend/internal/modules/upstream"
	"transithub/backend/internal/shared/workspacescope"
)

type newAPIGroupCriticalRepo struct {
	testConnRepo
	rows  []RealConnection
	reads atomic.Int32
}

func (r *newAPIGroupCriticalRepo) ListRealConnections(_ context.Context, u, w string) ([]RealConnection, error) {
	r.reads.Add(1)
	out := []RealConnection{}
	for _, c := range r.rows {
		if c.UserID == u && c.WorkspaceAdminAccountID == w {
			out = append(out, c)
		}
	}
	return out, nil
}

type newAPIGroupCriticalSites struct {
	site  *upstream.Site
	reads atomic.Int32
}

func (s *newAPIGroupCriticalSites) GetSite(_ context.Context, id string) (*upstream.Site, error) {
	s.reads.Add(1)
	if s.site == nil || s.site.ID != id {
		return nil, nil
	}
	return cloneUpstreamSite(s.site), nil
}

type newAPIGroupCriticalObservation struct {
	mu          sync.Mutex
	observation NewAPIGroupObservation
	available   bool
	attempted   map[string]bool
}

func (s *newAPIGroupCriticalObservation) PeekNewAPIGroupObservation(u, w, site, key, account string) (NewAPIGroupObservation, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	o := s.observation
	o.SendBlocked = s.attempted[account]
	return o, s.available && u == o.UserID && w == o.WorkspaceID && site == o.SiteID && key == o.KeyID
}
func (s *newAPIGroupCriticalObservation) RecheckObservation(o NewAPIGroupObservation, keys []string, account string, cap int) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.available && o == s.observation && strings.Join(keys, "\x00") == o.BindingSignature && !s.attempted[account] && len(s.attempted) < cap
}
func (s *newAPIGroupCriticalObservation) MarkObservationAttempted(o NewAPIGroupObservation, account string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if o == s.observation {
		s.attempted[account] = true
	}
}
func (s *newAPIGroupCriticalObservation) reset(group string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.observation.Group = group
	s.observation.Generation++
	s.observation.FetchedAt = time.Now()
	s.attempted = map[string]bool{}
}

type newAPIGroupCriticalTransport struct {
	t                *testing.T
	actualGroup      string
	actualPresent    bool
	actualKey        string
	actualBase       string
	requests         atomic.Int32
	applied          atomic.Int32
	entered, release chan struct{}
	badReceipt       bool
	errorMessage     string
}

func (f *newAPIGroupCriticalTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	f.requests.Add(1)
	if r.Method != http.MethodPut || r.URL.Path != "/api/v1/admin/accounts/101/upstream-billing-probe" || r.Header.Get("X-Admin-Account-Contract") != "standard" {
		f.t.Error("unexpected contract request; no extra GET, POST, or upstream access allowed")
		return c5SafeResponse(r, 500, map[string]any{"code": 500}), nil
	}
	var body map[string]any
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		f.t.Error("update body malformed")
		return c5SafeResponse(r, 400, map[string]any{"code": 400}), nil
	}
	fields, ok := body["newapi_group_update"].(map[string]any)
	if !ok || len(body) != 1 || len(fields) != 4 {
		f.t.Error("group request must carry exactly the four guarded fields, no settings")
		return c5SafeResponse(r, 400, map[string]any{"code": 400}), nil
	}
	for _, name := range []string{"group", "expected_group", "expected_base_url", "expected_api_key_sha256"} {
		if _, ok := fields[name].(string); !ok {
			f.t.Error("all identity fields must be string and present")
			return c5SafeResponse(r, 400, map[string]any{"code": 400}), nil
		}
	}
	if f.errorMessage != "" {
		return c5SafeResponse(r, 409, map[string]any{"code": 409, "message": f.errorMessage}), nil
	}
	// The synthetic peer independently checks the persisted identity before its
	// idempotency/compare-and-write. No production requests are performed.
	keyHash := sha256.Sum256([]byte(strings.TrimSpace(f.actualKey)))
	group := fields["group"].(string)
	if f.entered != nil {
		close(f.entered)
		<-f.release
	}
	if fields["expected_base_url"] != f.actualBase || fields["expected_api_key_sha256"] != hex.EncodeToString(keyHash[:]) {
		return c5SafeResponse(r, 409, map[string]any{"code": 409, "message": "账号凭据或地址已变化，本次未保存"}), nil
	}
	changed := !f.actualPresent || f.actualGroup != group
	if changed && fields["expected_group"] != f.actualGroup {
		return c5SafeResponse(r, 409, map[string]any{"code": 409, "message": "分组已变化，本次未保存"}), nil
	}
	if changed {
		f.actualPresent, f.actualGroup = true, group
		f.applied.Add(1)
	}
	accountID := 101
	if f.badReceipt {
		accountID = 102
	}
	return c5SafeResponse(r, 200, map[string]any{"code": 0, "data": map[string]any{"account_id": accountID, "upstream_newapi_group": group, "changed": changed}}), nil
}

func newAPIGroupCriticalFixture(t *testing.T, group, old string, present bool) (*Service, *newAPIGroupCriticalRepo, *newAPIGroupCriticalSites, *newAPIGroupCriticalObservation, *newAPIGroupCriticalTransport, upstream.Session, []RealConnection, map[string]upstream.Sub2APIAccountGroupObservation) {
	t.Helper()
	conn := RealConnection{ID: "conn", UserID: "u", WorkspaceAdminAccountID: "w", UpstreamSiteID: "site", UpstreamKeyID: "11", UpstreamKey: "  synthetic-bound-key  ", UpstreamGroupID: "creation-group", UpstreamGroupName: "old label", AdminAccountID: "101", AdminAccountName: "display-name", AdminPlatform: "sub2api", UpstreamPlatform: "newapi", Status: "active"}
	source := platformTestSession(upstream.PlatformNewAPI, "https://source.invalid")
	site := &upstream.Site{ID: "site", UserID: "u", AdminAccountID: "w", Name: "Renamed Site", BaseURL: source.BaseURL, APIURL: "https://source-api.invalid", Platform: upstream.PlatformNewAPI, Session: &source, Status: upstream.StatusConnected}
	// Directory intentionally empty: a proven raw group is still valid.
	sites := &newAPIGroupCriticalSites{site: site}
	repo := &newAPIGroupCriticalRepo{rows: []RealConnection{conn}}
	reader := &newAPIGroupCriticalObservation{available: true, attempted: map[string]bool{}, observation: NewAPIGroupObservation{UserID: "u", WorkspaceID: "w", SiteID: "site", KeyID: "11", Group: group, BindingSignature: "11", Source: newAPIGroupSource(site), Generation: 1, FetchedAt: time.Now()}}
	main := platformTestSession(upstream.PlatformSub2API, "https://main.invalid")
	stock := map[string]upstream.Sub2APIAccountGroupObservation{"101": {AccountID: "101", Platform: "openai", BaseURL: " https://source-api.invalid ", GroupPresent: present, Group: old}}
	transport := &newAPIGroupCriticalTransport{t: t, actualGroup: old, actualPresent: present, actualKey: conn.UpstreamKey, actualBase: stock["101"].BaseURL}
	svc := NewService(&testStateRepo{}, upstream.NewPlatformService(upstream.NewHTTPClient(&http.Client{Transport: transport})), sites)
	svc.connRepository = repo
	svc.SetGroupObservationReader(reader)
	return svc, repo, sites, reader, transport, main, []RealConnection{conn}, stock
}

// Primary-agent expectations for the actual shared sender: no difference/no
// proof must take zero extra DB/Redis/network; old identity mismatches never
// write a stale group; missing-vs-empty is distinguishable.
func TestNewAPIGroupRegistrationFrozenBehavior(t *testing.T) {
	for _, tc := range []struct {
		name, raw, old                               string
		present                                      bool
		edit                                         func(*newAPIGroupCriticalRepo, *newAPIGroupCriticalSites, *newAPIGroupCriticalObservation, *newAPIGroupCriticalTransport, []RealConnection, map[string]upstream.Sub2APIAccountGroupObservation)
		wantRequests, wantApplied, wantDB, wantRedis int32
		wantUpdates, wantUnchanged                   int
	}{
		{name: "different-raw-without-directory", raw: "Renamed-Premium", old: "creation-group", present: true, wantRequests: 1, wantApplied: 1, wantDB: 1, wantRedis: 1, wantUpdates: 1},
		{name: "unregistered-fixed", raw: "VIP", old: "", wantRequests: 1, wantApplied: 1, wantDB: 1, wantRedis: 1, wantUpdates: 1},
		{name: "unregistered-confirmed-empty", raw: "", old: "", wantRequests: 1, wantApplied: 1, wantDB: 1, wantRedis: 1, wantUpdates: 1},
		{name: "existing-blank", raw: "auto", old: "", present: true, wantUnchanged: 1},
		{name: "confirmed-auto-clears-old", raw: "auto", old: "VIP", present: true, wantRequests: 1, wantApplied: 1, wantDB: 1, wantRedis: 1, wantUpdates: 1},
		{name: "unchanged-no-db-redis", raw: "VIP", old: "VIP", present: true, wantUnchanged: 1},
		{name: "failed-observation-cannot-clear", raw: "", old: "VIP", present: true, edit: func(_ *newAPIGroupCriticalRepo, _ *newAPIGroupCriticalSites, o *newAPIGroupCriticalObservation, _ *newAPIGroupCriticalTransport, _ []RealConnection, _ map[string]upstream.Sub2APIAccountGroupObservation) {
			o.available = false
		}},
		{name: "main-key-replaced", raw: "VIP2", old: "VIP", present: true, edit: func(_ *newAPIGroupCriticalRepo, _ *newAPIGroupCriticalSites, _ *newAPIGroupCriticalObservation, f *newAPIGroupCriticalTransport, _ []RealConnection, _ map[string]upstream.Sub2APIAccountGroupObservation) {
			f.actualKey = "synthetic-replaced-key"
		}, wantRequests: 1, wantDB: 1, wantRedis: 1},
		{name: "main-url-replaced-after-inventory", raw: "VIP2", old: "VIP", present: true, edit: func(_ *newAPIGroupCriticalRepo, _ *newAPIGroupCriticalSites, _ *newAPIGroupCriticalObservation, f *newAPIGroupCriticalTransport, _ []RealConnection, _ map[string]upstream.Sub2APIAccountGroupObservation) {
			f.actualBase = "https://switched.invalid"
		}, wantRequests: 1, wantDB: 1, wantRedis: 1},
		{name: "main-group-replaced-after-inventory", raw: "VIP2", old: "VIP", present: true, edit: func(_ *newAPIGroupCriticalRepo, _ *newAPIGroupCriticalSites, _ *newAPIGroupCriticalObservation, f *newAPIGroupCriticalTransport, _ []RealConnection, _ map[string]upstream.Sub2APIAccountGroupObservation) {
			f.actualGroup = "third"
		}, wantRequests: 1, wantDB: 1, wantRedis: 1},
		{name: "source-change-after-read", raw: "VIP2", old: "VIP", present: true, edit: func(_ *newAPIGroupCriticalRepo, s *newAPIGroupCriticalSites, _ *newAPIGroupCriticalObservation, _ *newAPIGroupCriticalTransport, _ []RealConnection, _ map[string]upstream.Sub2APIAccountGroupObservation) {
			s.site.APIURL = "https://source-changed.invalid"
		}, wantDB: 1, wantRedis: 1},
		{name: "auth-failure-during-recovery-sync", raw: "VIP2", old: "VIP", present: true, edit: func(_ *newAPIGroupCriticalRepo, s *newAPIGroupCriticalSites, _ *newAPIGroupCriticalObservation, _ *newAPIGroupCriticalTransport, _ []RealConnection, _ map[string]upstream.Sub2APIAccountGroupObservation) {
			s.site.Status = upstream.StatusSyncing
			reason := upstream.ErrorAuth
			s.site.ErrorKey = &reason
		}, wantDB: 1, wantRedis: 1},
		{name: "binding-no-longer-exists", raw: "VIP2", old: "VIP", present: true, edit: func(r *newAPIGroupCriticalRepo, _ *newAPIGroupCriticalSites, _ *newAPIGroupCriticalObservation, _ *newAPIGroupCriticalTransport, _ []RealConnection, _ map[string]upstream.Sub2APIAccountGroupObservation) {
			r.rows = nil
		}, wantDB: 1},
		{name: "binding-conflict", raw: "VIP2", old: "VIP", present: true, edit: func(r *newAPIGroupCriticalRepo, _ *newAPIGroupCriticalSites, _ *newAPIGroupCriticalObservation, _ *newAPIGroupCriticalTransport, _ []RealConnection, _ map[string]upstream.Sub2APIAccountGroupObservation) {
			other := r.rows[0]
			other.ID, other.UpstreamKeyID = "other", "22"
			r.rows = append(r.rows, other)
		}, wantDB: 1},
		{name: "bad-success-receipt", raw: "VIP2", old: "VIP", present: true, edit: func(_ *newAPIGroupCriticalRepo, _ *newAPIGroupCriticalSites, _ *newAPIGroupCriticalObservation, f *newAPIGroupCriticalTransport, _ []RealConnection, _ map[string]upstream.Sub2APIAccountGroupObservation) {
			f.badReceipt = true
		}, wantDB: 1, wantRedis: 1, wantRequests: 1, wantApplied: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, r, sites, o, f, main, c, stock := newAPIGroupCriticalFixture(t, tc.raw, tc.old, tc.present)
			if tc.edit != nil {
				tc.edit(r, sites, o, f, c, stock)
			}
			before := append([]RealConnection(nil), r.rows...)
			got := s.NotifyNewAPIGroupRegistration(t.Context(), "u", "w", main, c, stock, nil)
			if f.requests.Load() != tc.wantRequests || f.applied.Load() != tc.wantApplied || r.reads.Load() != tc.wantDB || sites.reads.Load() != tc.wantRedis {
				t.Fatalf("unexpected counts requests=%d applied=%d DB=%d Redis=%d", f.requests.Load(), f.applied.Load(), r.reads.Load(), sites.reads.Load())
			}
			if got == nil || got.Updated != tc.wantUpdates || got.Unchanged != tc.wantUnchanged {
				t.Errorf("incorrect result counts: %+v", got)
			}
			if tc.wantUpdates == 0 && tc.wantUnchanged == 0 && (got == nil || got.Unconfirmed != 1) {
				t.Error("unconfirmed account not independently reported")
			}
			if !reflect.DeepEqual(before, r.rows) || r.saveCalls != 0 || r.deleteCalls != 0 {
				t.Error("local historical group/association changed")
			}
			if tc.wantApplied > 0 {
				wantGroup := tc.raw
				if wantGroup == "auto" {
					wantGroup = ""
				}
				if f.actualGroup != wantGroup || !f.actualPresent {
					t.Error("actual remote group differs from confirmed group")
				}
			}
			if tc.wantRequests > 0 {
				// Same key observation and stale stock repeated after a request must
				// not cause another request or another DB/Redis recheck.
				repeated := s.NotifyNewAPIGroupRegistration(t.Context(), "u", "w", main, c, stock, nil)
				if f.requests.Load() != tc.wantRequests || r.reads.Load() != tc.wantDB || sites.reads.Load() != tc.wantRedis {
					t.Error("same observation was retried or rechecked unnecessarily")
				}
				if tc.wantApplied == 1 {
					if tc.wantUpdates > 0 && (repeated == nil || len(repeated.Issues) == 0 || strings.Contains(repeated.Issues[0].Detail, "上次分组登记未确认") || !strings.Contains(repeated.Issues[0].Detail, "已尝试")) {
						t.Error("a successful prior attempt must not be mislabeled as unconfirmed")
					}
					nextStock := stock["101"]
					nextStock.Group, nextStock.GroupPresent = f.actualGroup, true
					stock["101"] = nextStock
					confirmed := s.NotifyNewAPIGroupRegistration(t.Context(), "u", "w", main, c, stock, nil)
					if confirmed == nil || confirmed.Unchanged != 1 || confirmed.Updated != 0 || r.reads.Load() != tc.wantDB || sites.reads.Load() != tc.wantRedis || f.requests.Load() != tc.wantRequests {
						t.Error("new existing inventory already matches the observation; it must be reported as same, with no recheck")
					}
				}
			}
		})
	}
}

func TestNewAPIGroupRegistrationRedactsBoundKeyBeforeTruncation(t *testing.T) {
	s, _, _, _, f, main, c, stock := newAPIGroupCriticalFixture(t, "new", "old", true)
	// A short unlabelled synthetic Key straddles the 120-rune truncation
	// boundary. Scrubbing only its complete string after truncation is unsafe.
	f.errorMessage = strings.Repeat("错", 113) + strings.TrimSpace(c[0].UpstreamKey)
	result := s.NotifyNewAPIGroupRegistration(t.Context(), "u", "w", main, c, stock, nil)
	if result == nil || result.Unconfirmed != 1 || len(result.Issues) != 1 || f.requests.Load() != 1 {
		t.Fatal("synthetic rejection not independently reported")
	}
	if strings.Contains(result.Issues[0].Detail, "synthet") || strings.Contains(result.Issues[0].Next, "synthet") {
		t.Fatal("partial synthetic Key leaked after truncation")
	}
}

func TestNewAPIGroupRegistrationConcurrentWorkspaceNoExtraReads(t *testing.T) {
	s, r, sites, _, f, main, c, stock := newAPIGroupCriticalFixture(t, "new", "old", true)
	f.entered, f.release = make(chan struct{}), make(chan struct{})
	done := make(chan *upstream.NewAPIGroupRegistrationSummary, 1)
	go func() { done <- s.NotifyNewAPIGroupRegistration(t.Context(), "u", "w", main, c, stock, nil) }()
	select {
	case <-f.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("first fixture update did not start")
	}
	second := s.NotifyNewAPIGroupRegistration(t.Context(), "u", "w", main, c, stock, nil)
	if second == nil || second.Unconfirmed != 1 || r.reads.Load() != 1 || sites.reads.Load() != 1 || f.requests.Load() != 1 {
		t.Error("overlapping workspace notification caused extra reads or writes")
	}
	close(f.release)
	select {
	case got := <-done:
		if got == nil || got.Updated != 1 {
			t.Error("first result was not recorded")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("workspace notification failed to release")
	}
}

// Full inventory uses a sidecar from the same query; the old existence check
// remains independent and only the confirmed inventory scope can write metadata.
type newAPIGroupInventoryRepo struct {
	inventoryTestRepo
	rows     []RealConnection
	reads    int
	sidecars int
	changed  bool
}

func (r *newAPIGroupInventoryRepo) ListRealConnections(_ context.Context, u, w string) ([]RealConnection, error) {
	r.reads++
	return append([]RealConnection{}, r.rows...), nil
}
func (r *newAPIGroupInventoryRepo) ReadInventoryConnectionSnapshots(_ context.Context, _, _ string, scope ScopedConnectionScope) ([]ScopedConnectionSnapshot, map[string]InventoryGroupBindingMetadata, error) {
	r.scope = scope
	r.sidecars++
	return append([]ScopedConnectionSnapshot{}, r.snapshots...), map[string]InventoryGroupBindingMetadata{"conn": {UpstreamKeyID: "11", UpstreamPlatform: "newapi"}}, nil
}
func (r *newAPIGroupInventoryRepo) ApplyInventoryConnectionStatuses(ctx context.Context, scope workspacescope.Scope, current bool, snapshots []ScopedConnectionSnapshot, statuses map[string]string) (ScopedStatusApplyResult, error) {
	if r.changed {
		return ScopedStatusApplyResult{ChangedConnectionIDs: []string{"conn"}}, nil
	}
	return r.inventoryTestRepo.ApplyInventoryConnectionStatuses(ctx, scope, current, snapshots, statuses)
}
func TestNewAPIGroupRegistrationCompleteInventoryOnly(t *testing.T) {
	for _, tc := range []struct {
		name, mode string
		changed    bool
		wantPut    int32
	}{
		{"inventory", "inventory", false, 1}, {"changed-before-save", "inventory", true, 0}, {"old-manual-existing", "manual", false, 0}, {"old-automatic-existing", "automatic", false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, _, sites, obs, peer, main, connections, stock := newAPIGroupCriticalFixture(t, "new-real", "old", true)
			snapshot := scopedTestRow("conn", "101")
			snapshot.AdminPlatform = connections[0].AdminPlatform
			repo := &newAPIGroupInventoryRepo{inventoryTestRepo: inventoryTestRepo{scopedAdditionalRepo: scopedAdditionalRepo{snapshots: []ScopedConnectionSnapshot{snapshot}}, valid: true}, rows: connections, changed: tc.changed}
			accounts, details, verify := 0, 0, 0
			row := map[string]any{"id": 101, "name": "renamed", "type": "apikey", "platform": "openai", "credentials": map[string]any{"base_url": stock["101"].BaseURL}, "extra": map[string]any{"upstream_newapi_group": "old"}}
			svc, _ := scopedTestService(&repo.scopedAdditionalRepo, main, func(r *http.Request) (*http.Response, error) {
				switch {
				case r.Method == http.MethodGet && r.URL.Path == "/api/v1/auth/me":
					verify++
					return c5SafeResponse(r, 200, map[string]any{"code": 0, "data": map[string]any{"role": "admin"}}), nil
				case r.Method == http.MethodGet && r.URL.Path == "/api/v1/admin/accounts":
					accounts++
					return c5SafeResponse(r, 200, map[string]any{"code": 0, "data": map[string]any{"items": []map[string]any{row}, "total": 1, "page": 1, "page_size": 100}}), nil
				case r.Method == http.MethodGet && r.URL.Path == "/api/v1/admin/accounts/101":
					details++
					return c5SafeResponse(r, 200, map[string]any{"code": 0, "data": row}), nil
				default:
					return peer.RoundTrip(r)
				}
			})
			svc.connRepository = repo
			svc.upstreamLookup = sites
			svc.SetGroupObservationReader(obs)
			req := ScopedCheckRequest{WorkspaceAdminAccountID: "w", Mode: tc.mode, SiteID: "site"}
			if tc.mode == "inventory" {
				req.WorkspaceCreatedAt = "2026-11-27T01:00:00Z"
			}
			out, err := svc.CheckScopedRealConnections(t.Context(), "u", req)
			if err != nil {
				t.Fatal(err)
			}
			if tc.changed {
				if len(out.ChangedConnectionIDs) != 1 || len(out.ConfirmedConnectionIDs) != 0 {
					t.Error("old row revision protection failed")
				}
			} else if out.ConfirmedStatuses["conn"] != "active" {
				t.Error("valid old status was not independently confirmed")
			}
			if verify != 1 || peer.requests.Load() != tc.wantPut {
				t.Error("unexpected main request count")
			}
			if tc.mode == "inventory" {
				if accounts != 1 || details != 0 || repo.sidecars != 1 {
					t.Error("full inventory must reuse one list and one sidecar query")
				}
			} else if details != 1 || accounts != 0 || repo.sidecars != 0 {
				t.Error("old existence path altered")
			}
			if tc.wantPut == 1 {
				if repo.reads != 1 || sites.reads.Load() != 1 || peer.applied.Load() != 1 {
					t.Error("valid candidate not sent with bounded recheck")
				}
			} else if repo.reads != 0 || sites.reads.Load() != 0 || peer.applied.Load() != 0 {
				t.Error("no-write path incurred additional reads")
			}
		})
	}
}

// Real PostgreSQL CI fixture: the new sidecar must not be compared as part of
// the original status snapshot. An actual Key-ID change still changes xmin.
func TestNewAPIGroupInventorySidecarPostgres(t *testing.T) {
	repo, status := scopedAdditionalPGSetup(t)
	ctx := t.Context()
	if _, err := repo.db.Exec(ctx, `CREATE TABLE users(id text primary key,current_admin_account_id text);
		INSERT INTO users VALUES('u','w');
		CREATE TABLE admin_accounts(user_id text,id text primary key,created_at timestamptz,platform text);
		INSERT INTO admin_accounts VALUES('u','w','2026-11-27T01:00:00Z','sub2api');
		UPDATE real_connections SET upstream_key_id='11',upstream_platform='newapi' WHERE id='a';
		UPDATE real_connections SET upstream_key_id='12',upstream_platform='newapi' WHERE id='b'`); err != nil {
		t.Fatal(err)
	}
	var created time.Time
	if err := repo.db.QueryRow(ctx, `SELECT created_at FROM admin_accounts WHERE id='w'`).Scan(&created); err != nil {
		t.Fatal(err)
	}
	snapshots, sidecar, err := repo.ReadInventoryConnectionSnapshots(ctx, "u", "w", ScopedConnectionScope{WorkspaceWide: true})
	if err != nil || len(snapshots) != 2 || sidecar["a"].UpstreamKeyID != "11" || sidecar["b"].UpstreamKeyID != "12" || sidecar["a"].UpstreamPlatform != "newapi" {
		t.Fatalf("same-query sidecar did not produce original snapshots and metadata: %v", err)
	}
	old, err := repo.ReadScopedConnectionSnapshots(ctx, "u", "w", ScopedConnectionScope{WorkspaceWide: true})
	if err != nil || !reflect.DeepEqual(old, snapshots) {
		t.Fatal("inventory sidecar changed the old status snapshot shape")
	}
	if _, err := repo.db.Exec(ctx, `UPDATE real_connections SET upstream_key_id='13' WHERE id='b'`); err != nil {
		t.Fatal(err)
	}
	scope := workspacescope.Scope{UserID: "u", AdminAccountID: "w", CreatedAt: created.Format(time.RFC3339Nano)}
	got, err := repo.ApplyInventoryConnectionStatuses(ctx, scope, true, snapshots, map[string]string{"a": "active", "b": "missing"})
	if err != nil || !reflect.DeepEqual(got.ConfirmedConnectionIDs, []string{"a"}) || !reflect.DeepEqual(got.ChangedConnectionIDs, []string{"b"}) {
		t.Fatalf("valid original row or changed-row protection failed: %+v %v", got, err)
	}
	if value, err := status("b"); err != nil || value != "active" {
		t.Fatal("changed row's old status was overwritten")
	}
}
