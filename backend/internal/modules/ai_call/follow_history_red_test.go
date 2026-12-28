package ai_call

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"

	"transithub/backend/internal/modules/dashboard"
	"transithub/backend/internal/modules/group_rates"

	"transithub/backend/internal/modules/my_sites"
	"transithub/backend/internal/modules/notifications"
	"transithub/backend/internal/modules/upstream"
	"transithub/backend/internal/shared/businesstime"
)

func followDB(t *testing.T) *pgxpool.Pool {
	t.Helper()
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL required")
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal("invalid test database configuration")
	}
	ctx := t.Context()
	admin, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal("cannot connect to test database")
	}
	t.Cleanup(admin.Close)
	schema := pgx.Identifier{fmt.Sprintf("follow_test_%d", time.Now().UnixNano())}.Sanitize()
	if _, err = admin.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := admin.Exec(context.Background(), "DROP SCHEMA "+schema+" CASCADE"); err != nil {
			t.Error(err)
		}
	})
	cfg = cfg.Copy()
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal("cannot open test schema")
	}
	t.Cleanup(pool.Close)
	return pool
}

type followResolver struct{}

func (followResolver) RequireCurrentID(context.Context, string) (string, error) {
	return fixtureOwner.WorkspaceID, nil
}

type followFixture struct {
	db           *pgxpool.Pool
	cache        *upstream.RedisSiteCache
	rates        *group_rates.Service
	sites        *upstream.Service
	main         *my_sites.Service
	platform     *upstream.PlatformService
	session      upstream.Session
	mux          *http.ServeMux
	scopeCreated time.Time
	siteID       string
	now          time.Time
}

// SyncAndCollectKeyUsage can see a published usage snapshot before the
// follower commits its connection and change history. Those are the actual
// inputs to the account and pricing assertions in this fixture.
type fixtureFollowCompletion struct {
	upstream.KeyFollower
	done chan error
}

func (f fixtureFollowCompletion) FollowUpstreamKeys(ctx context.Context, site upstream.Site, snapshot upstream.KeyUsageSnapshot) error {
	err := f.KeyFollower.FollowUpstreamKeys(ctx, site, snapshot)
	select {
	case f.done <- err:
	default:
	}
	return err
}

func newFollowFixture(t *testing.T) *followFixture {
	t.Helper()
	ctx := t.Context()
	db := followDB(t)
	if os.Getenv("TEST_REDIS_URL") == "" {
		t.Skip("TEST_REDIS_URL required")
	}
	options, err := redis.ParseURL(os.Getenv("TEST_REDIS_URL"))
	if err != nil {
		t.Fatal("invalid test Redis URL")
	}
	client := redis.NewClient(options)
	t.Cleanup(func() { client.Close() })
	cache := upstream.NewRedisSiteCache(client)
	siteID := fmt.Sprintf("follow-%d", time.Now().UnixNano())
	user, ws := fixtureOwner.UserID, fixtureOwner.WorkspaceID
	repo := upstream.NewRepository(db)
	rates := group_rates.NewService(group_rates.NewRepository(db))
	connections := my_sites.NewRepository(db)
	if _, err = db.Exec(ctx, `CREATE TABLE users(id text primary key,current_admin_account_id text);
 CREATE TABLE admin_accounts(id text primary key,user_id text,created_at timestamptz default now(),platform text default 'sub2api');
 INSERT INTO users VALUES('fixture-user','fixture-workspace');
 INSERT INTO admin_accounts(id,user_id) VALUES('fixture-workspace','fixture-user'),('other-workspace','fixture-user')`); err != nil {
		t.Fatal(err)
	}
	for _, ensure := range []func(context.Context) error{repo.EnsureSchema, rates.EnsureSchema, connections.EnsureSchema, notifications.NewRepository(db).EnsureSchema} {
		if err := ensure(ctx); err != nil {
			t.Fatal(err)
		}
	}
	for _, workspace := range []string{ws, "other-workspace"} {
		if err := connections.SaveRealConnection(ctx, my_sites.RealConnection{ID: "conn-" + workspace, UserID: user, WorkspaceAdminAccountID: workspace, AdminAccountID: "637", AdminAccountName: "X", OwnGroupIDs: []string{"1"}, OwnGroupNames: []string{"旧组"}, AdminPlatform: "sub2api", UpstreamSiteID: siteID, UpstreamGroupID: "1", UpstreamGroupName: "A", UpstreamKeyID: "22", UpstreamPlatform: "sub2api", Status: "active", CreatedAt: time.Now().Add(-6 * time.Hour).Format(time.RFC3339Nano)}); err != nil {
			t.Fatal(err)
		}
	}
	seed := func(id, workspace, group, name string, m float64, at time.Time) {
		t.Helper()
		_, err := db.Exec(ctx, `INSERT INTO group_rate_snapshots(id,user_id,admin_account_id,site_id,site_name,group_id,group_name,platform,multiplier,created_at,last_seen_at)
   VALUES ($1,$2,$3,$4,'Site',$5,$6,'sub2api',$7,$8,$8)`, id, user, workspace, siteID, group, name, m, at)
		if err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now()
	seed("outside", ws, "1", "A", 7, now.Add(-20*24*time.Hour))
	seed("cross", "other-workspace", "1", "A", 9, now.Add(-time.Hour))
	seed("a", ws, "1", "A", 1, now.Add(-2*time.Hour))
	seed("b", ws, "2", "B", 1, now.Add(-2*time.Hour))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		var data any
		switch r.URL.Path {
		case "/api/v1/admin/accounts":
			data = map[string]any{"items": []any{map[string]any{"id": 637, "name": "新名", "group_ids": []int{2}, "type": "apikey", "platform": "openai", "status": "active", "schedulable": true, "last_used_at": nil}}, "total": 1}
		case "/api/v1/admin/groups":
			data = map[string]any{"items": []any{map[string]any{"id": 2, "name": "新组", "platform": "openai", "status": "active"}}, "total": 1}
		case "/api/v1/admin/usage/cache-hit-rate":
			date := r.URL.Query().Get("start_date")
			data = map[string]any{"stats_window": map[string]any{"start_date": date, "end_date": date, "group_id": 0}, "rows": []any{map[string]any{"account_id": 637, "group_id": 2, "group_name": "新组", "requests": 1, "standard_cost": 2.5, "user_cost": 2}}}
		case "/api/v1/auth/me":
			data = map[string]any{"id": 1, "balance": 20, "role": "admin"}
		case "/api/v1/usage/stats", "/api/v1/usage/dashboard/stats":
			data = map[string]any{"today_actual_cost": 1, "total_actual_cost": 1, "total_cost": 1}
		case "/api/v1/groups/available":
			data = []any{map[string]any{"id": 1, "name": "A", "rate_multiplier": 1}, map[string]any{"id": 2, "name": "B", "rate_multiplier": 1}}
		case "/api/v1/groups/rates":
			data = map[string]any{"1": 1, "2": 1}
		case "/api/v1/keys":
			data = map[string]any{"items": []any{map[string]any{"id": 22, "name": "fixture", "group_id": 2, "group": map[string]any{"id": 2, "name": "B"}}}, "total": 1}
		case "/api/v1/usage/dashboard/api-keys-usage":
			w.WriteHeader(404)
			return
		default:
			t.Errorf("unexpected upstream endpoint %s", r.URL.Path)
			w.WriteHeader(404)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": data})
	}))
	t.Cleanup(server.Close)
	site := &upstream.Site{ID: siteID, UserID: user, AdminAccountID: ws, Name: "Site", Platform: upstream.PlatformSub2API, BaseURL: server.URL, RechargeRate: 1, Status: upstream.StatusConnected, Session: &upstream.Session{BaseURL: server.URL, Platform: upstream.PlatformSub2API, AccessToken: "synthetic-login"}}
	site.Metrics.Groups = []upstream.GroupInfo{{ID: "1", Name: "A"}, {ID: "2", Name: "B"}}
	if err := repo.SaveSite(ctx, *site); err != nil {
		t.Fatal(err)
	}
	if err := cache.Set(ctx, site); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := cache.Delete(context.Background(), siteID, user); err != nil {
			t.Error(err)
		}
	})
	platform := upstream.NewPlatformService(upstream.NewHTTPClient(server.Client()))
	svc := upstream.NewService(platform, repo, nil, cache)
	svc.SetBackgroundTasksDisabled(true)
	svc.SetAdminAccountResolver(followResolver{})
	main := my_sites.NewService(connections, platform, svc)
	main.SetAdminAccountResolver(followResolver{})
	main.SetCleanupNoticeWriter(notifications.NewService(notifications.NewRepository(db)))
	initialFollow := make(chan error, 1)
	svc.SetKeyFollower(fixtureFollowCompletion{KeyFollower: main, done: initialFollow})
	t.Cleanup(svc.Close)
	run, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	stats, err := svc.SyncAndCollectKeyUsage(run, user, ws, businesstime.DateAt(now), now)
	if err != nil || len(stats.Sites) != 1 || !stats.Sites[0].Complete || len(stats.Sites[0].Items) != 1 || stats.Sites[0].Items[0].GroupName != "B" {
		if len(stats.Sites) > 0 {
			t.Logf("sync status=%s reason=%s count=%d", stats.Sites[0].Status, stats.Sites[0].Error, len(stats.Sites[0].Items))
		}
		t.Fatalf("sync did not collect B: sites=%d err=%v", len(stats.Sites), err)
	}
	session := *site.Session

	if err := connections.Save(ctx, my_sites.State{UserID: user, AdminAccountID: ws, Session: session, BaseURL: session.BaseURL}); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-initialFollow:
		if err != nil {
			t.Fatalf("initial upstream registration follow failed: %v", err)
		}
	case <-run.Done():
		t.Fatal("waiting for persistence of initial connection history", run.Err())
	}
	var stamp time.Time
	if err := db.QueryRow(ctx, "SELECT created_at FROM admin_accounts WHERE id=$1", ws).Scan(&stamp); err != nil {
		t.Fatal(err)
	}
	f := newPriceFixture(upstream.PlatformSub2API)
	s, _, mux := fixturePriceService(f)
	s.SetUpstreamRead(db, main, platform, svc)
	s.SetGroupRateHistory(rates)
	priceEnable(t, mux)
	return &followFixture{db, cache, rates, svc, main, platform, session, mux, stamp, siteID, now}
}

func TestAIConnectionFollowR1RateHistoryPostgres(t *testing.T) {
	h := newFollowFixture(t)
	now, mux := h.now, h.mux
	if _, err := h.db.Exec(t.Context(), `INSERT INTO group_rate_snapshots(id,user_id,admin_account_id,site_id,site_name,group_id,group_name,platform,multiplier,created_at,last_seen_at)
 VALUES ('after',$1,$2,$3,'Site','2','B','sub2api',1.5,clock_timestamp(),clock_timestamp())`, fixtureOwner.UserID, fixtureOwner.WorkspaceID, h.siteID); err != nil {
		t.Fatal(err)
	}
	for _, group := range []string{"", "1"} {
		target := map[string]any{"accountName": "X", "startDate": businesstime.DateAt(now.Add(-24 * time.Hour)), "endDate": businesstime.DateAt(now)}
		if group != "" {
			target["groupId"] = group
		}
		w := queryUpstream(mux, "rate", "history", map[string]any{"targets": []any{target}}, fixtureIP)
		raw, status := queryValue(w)
		var got []struct {
			Status   string
			History  []group_rates.AIHistoryRow
			Timeline []struct {
				Kind, GroupID string
				Multiplier    float64
				ExactTime     bool
			}
		}
		if w.Code != 200 || json.Unmarshal(raw, &got) != nil || len(got) != 1 {
			t.Fatalf("rate/history HTTP=%d status=%s results=%d", w.Code, status, len(got))
		}
		row := got[0]
		if group == "1" {
			if row.Status != "ok" || len(row.History) != 1 || row.History[0].GroupID != "1" || row.History[0].Multiplier != 1 {
				t.Errorf("historical group A got status=%s points=%d want A 1.0", row.Status, len(row.History))
			}
			continue
		}
		line := row.Timeline
		if row.Status != "ok" || len(line) != 3 || line[0].GroupID != "1" || line[0].Multiplier != 1 || line[1].Kind != "upstream_group_changed" || line[1].GroupID != "2" || line[1].ExactTime || line[2].GroupID != "2" || line[2].Multiplier != 1.5 {
			t.Errorf("account rate/history status=%s history=%d timeline=%v want A 1.0 → moved to B (estimated) → B 1.5", row.Status, len(row.History), line)
		}
	}
}

func (f *followFixture) syncMain(t *testing.T) {
	t.Helper()
	count, err := f.main.SyncMainAccounts(t.Context(), fixtureOwner.UserID, fixtureOwner.WorkspaceID)
	if err != nil || count != 1 {
		t.Fatalf("main sync updated=%d err=%v", count, err)
	}
}

func TestAIConnectionFollowR3MainRenameConsumersPostgres(t *testing.T) {
	h := newFollowFixture(t)
	h.syncMain(t)
	w := queryUpstream(h.mux, "catalog", "keys", map[string]any{"siteIds": []string{h.siteID}}, fixtureIP)
	raw, status := queryValue(w)
	var catalog []struct {
		Items []struct {
			Bindings []struct {
				AccountID, AccountName     string
				OwnGroupIDs, OwnGroupNames []string
			}
		}
	}
	if w.Code != 200 || json.Unmarshal(raw, &catalog) != nil || len(catalog) != 1 || len(catalog[0].Items) != 1 || len(catalog[0].Items[0].Bindings) != 1 {
		t.Fatalf("catalog/keys HTTP=%d status=%s sites=%d", w.Code, status, len(catalog))
	}
	row := catalog[0].Items[0].Bindings[0]
	if row.AccountID != "637" || row.AccountName != "新名" || len(row.OwnGroupIDs) != 1 || row.OwnGroupIDs[0] != "2" || len(row.OwnGroupNames) != 1 || row.OwnGroupNames[0] != "新组" {
		t.Errorf("catalog/keys got %q %v %v want 新名 [2] [新组]", row.AccountName, row.OwnGroupIDs, row.OwnGroupNames)
	}
	metrics := dashboard.NewMetricsService(nil, h.platform, h.sites, nil, nil)
	metrics.SetRealConnectionReader(h.main)
	got, err := metrics.AIGroupProfitToday(t.Context(), fixtureOwner.UserID, fixtureOwner.WorkspaceID, h.session)
	if err != nil || len(got.Groups) != 1 || len(got.Groups[0].Accounts) != 1 {
		t.Fatalf("group profit error=%v groups=%d issues=%d", err, len(got.Groups), len(got.Issues))
	}
	acct := got.Groups[0].Accounts[0]
	if acct.AccountID != "637" || acct.AccountName != "新名" {
		t.Errorf("dashboard profit got %q want 新名", acct.AccountName)
	}
	w = queryUpstream(h.mux, "catalog", "changes", map[string]any{"accountId": "637", "kind": "main_renamed"}, fixtureIP)
	raw, status = queryValue(w)
	var changes struct{ Items []struct{ Kind string } }
	if w.Code != 200 || json.Unmarshal(raw, &changes) != nil || len(changes.Items) != 1 || changes.Items[0].Kind != "main_renamed" {
		t.Errorf("catalog/changes HTTP=%d status=%s rename records=%d want 1", w.Code, status, len(changes.Items))
	}
}
