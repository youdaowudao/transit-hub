package my_sites

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	"transithub/backend/internal/modules/group_rates"
	"transithub/backend/internal/modules/notifications"
	"transithub/backend/internal/modules/upstream"
	"transithub/backend/internal/shared/secretbox"
)

func TestConnectionFollowMainRoundPostgresRedis(t *testing.T) {
	runFollowRound(t, "basic")
	for _, scenario := range []string{"latest-empty", "stale-detail"} {
		t.Run(scenario, func(t *testing.T) { runFollowRound(t, scenario) })
	}
	t.Run("manual-alias", func(t *testing.T) { runFollowRound(t, "alias") })
}
func TestConnectionFollowReviewRoundsPostgresRedis(t *testing.T) {
	for _, scenario := range []string{"strict", "newapi", "api", "conflict", "cursor", "step", "clock", "notice", "unavailable", "accountFailure", "idOnly", "idAbsent", "missingRecord", "deadline", "verificationExpiry", "writeExpiry", "401", "403", "503", "partial"} {
		t.Run(scenario, func(t *testing.T) { runFollowRound(t, scenario) })
	}
}
func runFollowRound(t *testing.T, scenario string) {
	ctx := t.Context()
	scheduler, cfg, now := syncFixture(t)
	*now = time.Now().UTC().Add(-8 * time.Hour)
	cfg.cfg.CreatedAt = now.Format(time.RFC3339Nano)
	db, r := openMySitesCleanupPostgres(t)
	r.box, _ = secretbox.New([]byte("abcdefghijklmnopqrstuvwxyz012345"))
	user, ws := cfg.cfg.UserID, cfg.cfg.AdminAccountID
	_, err := db.Exec(ctx, `CREATE TABLE users(id text primary key,current_admin_account_id text); CREATE TABLE admin_accounts(user_id text,id text PRIMARY KEY,platform text,created_at timestamptz);`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(ctx, `INSERT INTO users VALUES($1,$2)`, user, ws); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(ctx, `INSERT INTO admin_accounts VALUES($1,$2,'sub2api',$3)`, user, ws, *now); err != nil {
		t.Fatal(err)
	}
	prefix := syncPrefix(cfg.cfg.Scope)
	const synthetic = "sk-testonly-Fo11owFAkE-1029384756-VALUE"
	const ref = "fixture-correlation"
	at := now.Add(-time.Minute)
	used := at
	target := ""
	if scenario == "cursor" {
		used = used.Add(30 * time.Second)
	}
	missingLatest, removedInFlight := false, false
	if scenario == "latest-empty" || scenario == "stale-detail" {
		missingLatest = scenario == "latest-empty"
		removedInFlight = scenario == "stale-detail"
		scenario = "alias"
	}
	if scenario == "alias" || scenario == "api" || scenario == "conflict" {
		target = "https://models.invalid/gateway"
	}
	id := 88
	maskedDetail := false
	readsBeforeRemoval := 0
	failMain := false
	keyCalls, billCalls, mainCalls := 0, 0, 0
	origin := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if req.Method == "POST" && scenario == "newapi" && req.URL.Path == fmt.Sprintf("/api/token/%d/key", id) {
			keyCalls++
			fmt.Fprintf(w, `{"success":true,"data":{"id":%d,"key":"%s"}}`, id, synthetic)
			return
		}
		if req.Method != "GET" {
			t.Error("write at upstream")
			w.WriteHeader(403)
			return
		}
		switch req.URL.Path {
		case "/api/status":
			fmt.Fprint(w, `{"success":true,"data":{"quota_per_unit":500000,"quota_display_type":"USD"}}`)
		case "/api/log/self":
			billCalls++
			fmt.Fprintf(w, `{"success":true,"data":{"page":1,"page_size":100,"total":1,"items":[{"id":2,"type":2,"token_id":%d,"request_id":"%s","group":"vip","model_name":"fixture-model","created_at":%d,"quota":10000}]}}`, id, ref, at.Unix())
		case "/api/token/":
			fmt.Fprintf(w, `{"success":true,"data":{"page":1,"page_size":100,"total":1,"items":[{"id":%d,"status":1,"name":"fixture","group":"vip"}]}}`, id)
		case "/api/v1/keys/88", "/api/v1/keys/99":
			if removedInFlight {
				readsBeforeRemoval++
				if readsBeforeRemoval > 1 {
					w.WriteHeader(http.StatusNotFound)
					return
				}
			}
			keyCalls++
			key := synthetic
			if maskedDetail {
				key = "sk-fixture•••••••••••"
			}
			group := `,"group_id":2,"group":{"id":2,"name":"B"}`
			if scenario == "idOnly" || scenario == "idAbsent" {
				group = `,"group_id":2`
			}
			if scenario == "unavailable" {
				group = ""
			}
			fmt.Fprintf(w, `{"code":0,"data":{"id":%d,"key":"%s","status":"active"%s}}`, id, key, group)
		case "/api/v1/usage":
			billCalls++
			fmt.Fprintf(w, `{"code":0,"data":{"page":1,"page_size":100,"total":1,"items":[{"id":11,"request_id":"%s","api_key_id":%d,"created_at":"%s","model":"fixture-model","actual_cost":0.5}]}}`, ref, id, at.Format(time.RFC3339Nano))
		case "/api/v1/keys":
			if scenario == "strict" {
				t.Error("requested entire credential directory")
			}
			keyCalls++
			total := 1
			if maskedDetail {
				total = 2
			}
			fmt.Fprintf(w, `{"code":0,"data":{"items":[{"id":%d,"key":"%s","group":{"id":2,"name":"B"},"group_id":2,"status":"active"}],"total":%d}}`, id, synthetic, total)
		default:
			t.Errorf("unexpected upstream path %s", req.URL.Path)
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(origin.Close)
	main := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if req.Method != "GET" {
			t.Error("write at main")
			w.WriteHeader(403)
			return
		}
		switch req.URL.Path {
		case "/api/v1/auth/me":
			fmt.Fprint(w, `{"code":0,"data":{"id":1,"role":"admin","email":"test@example.invalid"}}`)
		case "/api/v1/admin/accounts":
			mainCalls++
			switch scenario {
			case "401", "403", "503":
				status := map[string]int{"401": 401, "403": 403, "503": 503}[scenario]
				w.WriteHeader(status)
				fmt.Fprint(w, synthetic)
				return
			case "partial":
				fmt.Fprint(w, `{"code":0,"data":{"items":[],"total":1}}`)
				return
			}
			if failMain {
				w.WriteHeader(503)
				return
			}
			if scenario == "alias" {
				fmt.Fprintf(w, `{"code":0,"data":{"items":[{"id":901,"name":"fixture","group_ids":[11],"type":"apikey","platform":"openai","status":"active","schedulable":true,"last_used_at":"%s","credentials":{"base_url":"%s/"}}],"total":1}}`, used.Format(time.RFC3339Nano), target)
				return
			}
			fmt.Fprintf(w, `{"code":0,"data":{"items":[{"id":901,"name":"fixture","group_ids":[],"type":"apikey","platform":"openai","status":"active","schedulable":true,"last_used_at":"%s","credentials":{"base_url":"%s/","api_key":"%s"}}],"total":1}}`, used.Format(time.RFC3339Nano), target, synthetic)
		case "/api/v1/admin/groups":
			fmt.Fprint(w, `{"code":0,"data":{"items":[{"id":11,"name":"group","platform":"openai","status":"active"}],"total":1}}`)
		case "/api/v1/admin/usage":
			if missingLatest {
				fmt.Fprintf(w, `{"code":0,"data":{"items":[{"account_id":901,"upstream_request_id":"","created_at":"%s"},{"account_id":901,"upstream_request_id":"%s","created_at":"%s"}],"total":2}}`, at.Add(time.Second).Format(time.RFC3339Nano), ref, at.Format(time.RFC3339Nano))
				return
			}
			if req.URL.Query().Get("account_id") != "901" {
				t.Error("missing account filter")
			}
			fmt.Fprintf(w, `{"code":0,"data":{"items":[{"account_id":901,"upstream_request_id":"%s","created_at":"%s","content":"%s"}],"total":1}}`, ref, at.Format(time.RFC3339Nano), synthetic)
		default:
			t.Errorf("unexpected main path %s", req.URL.Path)
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(main.Close)
	if target == "" {
		target = origin.URL
	}
	platform := upstream.NewPlatformService(upstream.NewHTTPClient(origin.Client()))
	cache := upstream.NewRedisSiteCache(scheduler.redis, r.box)
	repo := upstream.NewRepository(db, r.box)
	if err = repo.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	if err = group_rates.NewRepository(db).EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	sub := upstream.NewService(platform, repo, nil, cache)
	sub.SetBackgroundTasksDisabled(true)
	sub.SetAdminAccountResolver(testAdminResolver{currentID: ws})
	srv := NewService(r, platform, sub)
	nr := notifications.NewRepository(db)
	if err = nr.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	srv.SetCleanupNoticeWriter(notifications.NewService(nr))
	srv.SetAdminAccountResolver(testAdminResolver{currentID: ws})
	srv.now = scheduler.now
	if scenario == "clock" {
		calls := 0
		srv.now = func() time.Time {
			calls++
			if calls > 1 {
				return now.Add(3 * time.Minute)
			}
			return *now
		}
	}
	scheduler.run = srv.syncMainAccounts
	scheduler.service = srv
	login := platformTestSession(upstream.PlatformSub2API, main.URL)
	if err = r.Save(ctx, State{UserID: user, AdminAccountID: ws, Session: login, BaseURL: main.URL}); err != nil {
		t.Fatal(err)
	}
	us := platformTestSession(upstream.PlatformSub2API, origin.URL)
	if scenario == "newapi" {
		us = platformTestSession(upstream.PlatformNewAPI, origin.URL)
	}
	site := &upstream.Site{ID: user + "-site", UserID: user, AdminAccountID: ws, Platform: us.Platform, BaseURL: us.BaseURL, Name: "fixture", Status: upstream.StatusConnected, Session: &us, RechargeRate: 1}
	if scenario == "api" || scenario == "conflict" {
		site.APIURL = target
	}
	if scenario == "conflict" {
		other := *site
		other.ID += "-other"
		other.BaseURL = target
		other.APIURL = ""
		other.Name = "other"
		if err = repo.SaveSite(ctx, other); err != nil {
			t.Fatal(err)
		}
		if err = cache.Set(ctx, &other); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = cache.Delete(context.Background(), other.ID, user) })
	}
	if scenario == "idAbsent" || scenario == "idOnly" {
		site.Metrics.GroupSnapshotAudit = &upstream.GroupSnapshotAudit{AllowUpdate: true, AllowCleanup: true}
		site.Metrics.RateNoticeObservation = &upstream.RateNoticeObservation{Confirmed: true, ObservedAt: *now}
		site.Metrics.Groups = []upstream.GroupInfo{{ID: "1", Name: "A"}}
		if scenario == "idOnly" {
			site.Metrics.Groups = append(site.Metrics.Groups, upstream.GroupInfo{ID: "2", Name: "B"})
		}
	}
	if scenario == "alias" || scenario == "notice" {
		m := 1.5
		site.Metrics.Groups = []upstream.GroupInfo{{ID: "2", Name: "B", Multiplier: &m}}
		if scenario == "alias" {
			site.Metrics.Groups = append(site.Metrics.Groups, upstream.GroupInfo{ID: "1", Name: "A"})
		}
	}
	if err = repo.SaveSite(ctx, *site); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if err := cache.Delete(cleanup, site.ID, user); err != nil {
			t.Error("cleanup synthetic upstream site")
		}
	})
	if err = cache.Set(ctx, site); err != nil {
		t.Fatal(err)
	}
	rows := func(id string) {
		t.Helper()
		result, err := r.followRows(ctx, user, ws, "")
		if err != nil || len(result) != 1 || result[0].UpstreamKeyID != id || result[0].ProvisioningMode != ProvisioningModeExisting {
			t.Fatalf("expected one existing registration for id=%s got=%d err=%v", id, len(result), err)
		}
	}
	round := func(success bool) {
		t.Helper()
		err := scheduler.tick(ctx)
		if (err == nil) != success {
			t.Fatalf("sync success=%t error=%v calls=%d bills=%d keys=%d", success, err, mainCalls, billCalls, keyCalls)
		}
	}
	switch scenario {
	case "401", "403", "503", "partial":
		round(false)
		rec, err := scheduler.RecentSync(ctx, cfg.cfg.Scope)
		reason := "HTTP " + scenario
		if scenario == "partial" {
			reason = "分页不完整"
		}
		if err != nil || rec == nil || !strings.Contains(rec.Error, "账号列表") || !strings.Contains(rec.Error, reason) || strings.Contains(rec.Error, synthetic) {
			t.Fatalf("unsafe or missing failure detail want %s", reason)
		}
		return
	case "missingRecord":
		if err := r.SaveRealConnection(ctx, RealConnection{ID: "historical", UserID: user, WorkspaceAdminAccountID: ws, UpstreamSiteID: site.ID, AdminPlatform: "sub2api", AdminAccountID: "901", UpstreamKeyID: "21", Status: ConnectionStatusMissing, CreatedAt: now.Format(time.RFC3339Nano)}); err != nil {
			t.Fatal(err)
		}
		round(true)
		var reasons map[string]string
		if err := json.Unmarshal([]byte(scheduler.redis.Get(ctx, prefix+"unbound").Val()), &reasons); err != nil || reasons["901"] == "" {
			t.Fatal("missing binding needs an explanation")
		}
		list, err := r.followRows(ctx, user, ws, "")
		if err != nil || len(list) != 1 || list[0].ID != "historical" || list[0].Status != ConnectionStatusMissing || billCalls != 0 || keyCalls != 0 {
			t.Fatal("historical account reregistered")
		}
		return
	case "alias":
		round(true)
		if billCalls != 0 {
			t.Fatal("must not probe an unrelated address automatically")
		}
		req := RealConnectRequest{UpstreamSiteID: site.ID, UpstreamGroupID: "2", AdminGroupID: "11", AdminResourceID: "901", OperationID: "manual-evidence", GroupType: "openai", VerifyByRequest: true}
		if missingLatest || removedInFlight {
			mapping := true
			req.AddToPricingMapping = &mapping
			if _, err := srv.RealConnect(ctx, user, req); err == nil {
				t.Fatal("registered from an older request or stale resource after cleanup")
			}
			var untouched bool
			if err = db.QueryRow(ctx, `SELECT NOT EXISTS(SELECT 1 FROM real_connections) AND NOT EXISTS(SELECT 1 FROM my_site_states WHERE COALESCE(mappings,'[]'::jsonb) NOT IN ('null'::jsonb,'[]'::jsonb))`).Scan(&untouched); err != nil || !untouched || missingLatest && billCalls != 0 || removedInFlight && readsBeforeRemoval != 2 {
				t.Fatal("unsafe registration had side effects or did not verify current proof", err)
			}
			return
		}
		invalid := req
		invalid.ReplaceAdminCredential = true
		if _, err := srv.RealConnect(ctx, user, invalid); err == nil || billCalls != 0 {
			t.Fatal("request verification accepted remote replacement")
		}
		invalid = req
		invalid.UpstreamGroupID = "1"
		if _, err := srv.RealConnect(ctx, user, invalid); err == nil {
			t.Fatal("other group accepted")
		}
		if billCalls != 1 {
			t.Fatal("wrong group must fail on observed bill, not on form selection")
		}
		mapping := true
		req.AddToPricingMapping = &mapping
		saved, err := srv.RealConnect(ctx, user, req)
		if err != nil {
			var fail *ImportFailure
			if errors.As(err, &fail) && len(fail.Diagnostics) > 0 {
				t.Logf("registration step: %s", fail.Diagnostics[0].Detail)
			}
			t.Fatalf("proof failed %v", err)
		}
		if saved.Connection.AdminAccountID != "901" || saved.Connection.UpstreamKeyID != "88" || saved.Connection.UpstreamKey != "" || !saved.Connection.PricingMappingEnabled {
			t.Fatal("saved incorrect registration")
		}
		if billCalls != 2 {
			t.Fatal("registration did not use latest request")
		}
		replay, err := srv.RealConnect(ctx, user, req)
		if err != nil || replay.Connection.ID != saved.Connection.ID {
			t.Fatal("replay duplicated existing registration", err)
		}
		rows("88")
		req.OperationID = "other-registration"
		if _, err := srv.RealConnect(ctx, user, req); err == nil {
			t.Fatal("same account duplicated")
		}
		*now = now.Add(7 * time.Hour)
		used = now.Add(-time.Minute)
		at = used
		id = 99
		round(true)
		rows("99")
		// Another account can use the exact same site, group and Key.
		other := RealConnection{ID: "first-split-account", PricingMappingEnabled: true, OwnGroupNames: []string{"group"}, UserID: user, WorkspaceAdminAccountID: ws, AdminAccountID: "902", AdminPlatform: "sub2api", UpstreamSiteID: site.ID, UpstreamKeyID: "99", UpstreamGroupName: "B", UpstreamGroupID: "2", Status: ConnectionStatusActive, CreatedAt: now.Format(time.RFC3339Nano)}
		other.ProvisioningMode = ProvisioningModeManaged
		if err = r.SaveRealConnection(ctx, other); err != nil {
			t.Fatal(err)
		}
		actual, err := r.GetRealConnection(ctx, saved.Connection.ID, user, ws)
		if err != nil || actual == nil {
			t.Fatal("missing registered connection")
		}
		if shared, err := r.ReadSharedCleanupKey(ctx, *actual, site); err != nil || !shared {
			t.Fatal("shared Key was not protected", err)
		}
		// A later call on the unlinked account must not undo the operator's choice.
		stored, err := r.GetRealConnection(ctx, saved.Connection.ID, user, ws)
		if err != nil || stored == nil {
			t.Fatal("load registered row")
		}
		if _, err = db.Exec(ctx, "UPDATE real_connections SET admin_platform='' WHERE id=$1", stored.ID); err != nil {
			t.Fatal(err)
		}
		stored.AdminPlatform = ""
		if err = r.DeleteRealConnectionWithPricingMappingChecked(ctx, *stored, true, func(context.Context, RealConnection) error { return nil }); err != nil {
			t.Fatal(err)
		}
		*now = now.Add(7 * time.Hour)
		used = now.Add(-time.Minute)
		at = used
		if shared, guardErr := r.ReadSharedCleanupKey(ctx, other, site); guardErr != nil || !shared {
			t.Fatal("after unlink the other managed account can still destroy a shared Key", guardErr)
		}
		if _, err = db.Exec(ctx, `INSERT INTO group_rate_snapshots(id,user_id,admin_account_id,site_id,site_name,group_id,group_name,platform,multiplier,created_at,last_seen_at) VALUES('split-unit',$1,$2,$3,'fixture','2','B','sub2api',1.5,now(),now())`, user, ws, site.ID); err != nil {
			t.Fatal(err)
		}
		page, readErr := srv.ListScopedRealConnections(ctx, user, ScopedListRequest{WorkspaceAdminAccountID: ws, GroupRefs: []ScopedGroupRef{{SiteID: site.ID, GroupID: "2", GroupName: "B"}}})
		if readErr != nil || len(page.Items) != 1 || page.Items[0].CanDeleteRemote {
			t.Fatal("full deletion offered after local unlink", readErr)
		}
		unlinkErr := srv.RealDisconnect(ctx, user, RealDisconnectRequest{ConnectionID: other.ID, Mode: "full"})
		var conflict *scopedRequestError
		if !errors.As(unlinkErr, &conflict) || conflict.Status != http.StatusConflict || !strings.Contains(conflict.Detail, "其他对接") {
			t.Fatal("managed remote removal must be blocked by retained billing reference", unlinkErr)
		}
		target = origin.URL
		round(true)
		remaining, err := r.followRows(ctx, user, ws, "")
		if err != nil || len(remaining) != 1 || remaining[0].ID != other.ID || remaining[0].UpstreamKeyID != "99" {
			t.Fatal("scheduler undid explicit unlink")
		}
		var retained []GroupMapping
		if err = db.QueryRow(ctx, "SELECT mappings FROM my_site_states WHERE user_id=$1 AND admin_account_id=$2", user, ws).Scan(&retained); err != nil || len(retained) != 1 || retained[0].OwnGroup != "group" || !hasUpstreamTarget(retained[0].UpstreamTargets, UpstreamGroupRef{SiteID: site.ID, GroupName: "B"}) {
			t.Fatal("shared pricing target lost after unregistering second account", err)
		}
		req.OperationID = "operator-restores-unlinked-account"
		readded, restoreErr := srv.RealConnect(ctx, user, req)
		if restoreErr != nil || readded.Connection.ID == stored.ID || readded.Connection.AdminAccountID != "901" || readded.Connection.UpstreamKeyID != "99" || readded.Connection.CanDeleteRemote {
			t.Fatal("explicit verified registration did not restore the unlinked account safely", restoreErr)
		}
		return
	case "writeExpiry":
		scheduler.run = func(ctx context.Context, u, w string, p followProgress) (int, error) {
			n, err := srv.syncMainAccounts(ctx, u, w, p)
			if err != nil {
				return n, err
			}
			return n, errors.Join(errSaveFollow, context.DeadlineExceeded)
		}
		round(false)
		rec, err := scheduler.RecentSync(ctx, cfg.cfg.Scope)
		if err != nil || rec == nil || rec.Failures != 1 || rec.LastSuccessAt != nil || !strings.Contains(rec.Error, "保存") {
			t.Fatal("write timeout counted as successful verification")
		}
		return
	case "verificationExpiry":
		scheduler.run = func(ctx context.Context, u, w string, p followProgress) (int, error) {
			n, err := srv.syncMainAccounts(ctx, u, w, p)
			if err != nil {
				return n, err
			}
			expired, cancel := context.WithDeadline(ctx, time.Now().Add(-time.Minute))
			defer cancel()
			n2, e := srv.traceDue(expired, u, w, nil, []upstream.AdminGroupAccountInfo{{ID: "902", Type: "apikey", LastUsedAt: &used}}, nil, login, *now, p)
			if p.cursors["902"] != 0 || p.reasons["902"] == "" {
				t.Fatal("timed out proof was dropped")
			}
			return n + n2, e
		}
		round(true)
		rec, err := scheduler.RecentSync(ctx, cfg.cfg.Scope)
		if err != nil || rec == nil || rec.Failures != 0 || rec.LastSuccessAt == nil || rec.VerificationFailures != 1 {
			t.Fatal("timeout counted as inventory failure")
		}
		return
	case "deadline":
		scheduler.run = func(ctx context.Context, u, w string, p followProgress) (int, error) {
			n, err := srv.syncMainAccounts(ctx, u, w, p)
			if err != nil {
				return n, err
			}
			p.record("902", "核对超时", false, *now)
			return n, context.DeadlineExceeded
		}
		_ = scheduler.tick(ctx)
		rec, err := scheduler.RecentSync(ctx, cfg.cfg.Scope)
		if err != nil || rec == nil || rec.Failures != 0 || rec.LastSuccessAt == nil || rec.VerificationFailures != 1 {
			t.Fatal("verification deadline lost successful account inventory")
		}
		return
	}
	if scenario == "step" {
		if _, err = db.Exec(ctx, "DROP TABLE real_connection_changes"); err != nil {
			t.Fatal(err)
		}
		round(false)
		rec, err := scheduler.RecentSync(ctx, cfg.cfg.Scope)
		if err != nil || rec == nil || !strings.Contains(rec.Error, "保存") {
			t.Fatal("write failure has no step")
		}
		return
	}
	if scenario == "accountFailure" {
		maskedDetail = true
		round(true)
		rec, err := scheduler.RecentSync(ctx, cfg.cfg.Scope)
		var details struct {
			Failures int `json:"verificationFailures"`
		}
		payload, _ := json.Marshal(rec)
		_ = json.Unmarshal(payload, &details)
		if err != nil || rec == nil || rec.Failures != 0 || rec.LastSuccessAt == nil || details.Failures != 1 {
			t.Fatal("one account counted as workspace failure")
		}
		return
	}
	round(true)
	if scenario == "conflict" {
		if billCalls != 0 || keyCalls != 0 {
			t.Fatal("cross-match billed or registered a key")
		}
		return
	}
	rows("88")
	switch scenario {
	case "idOnly", "idAbsent", "missingRecord":
		list, _ := r.followRows(ctx, user, ws, "")
		if scenario == "idOnly" && (list[0].UpstreamGroupName != "B" || list[0].state != followOK) {
			t.Fatal("unique group ID did not restore group name")
		}
		if scenario == "idAbsent" {
			var count int
			if err = db.QueryRow(ctx, "SELECT count(*) FROM site_notifications WHERE kind='connection.upstream_group_unavailable'").Scan(&count); err != nil || count != 1 || list[0].state != followUnavailable {
				t.Fatalf("missing group state=%s notices=%d", list[0].state, count)
			}
		}
		return
	case "newapi":
		list, _ := r.followRows(ctx, user, ws, "")
		if list[0].UpstreamGroupName != "vip" || list[0].UpstreamGroupID != "vip" || keyCalls != 2 {
			t.Fatal("token group missing")
		}
		*now = now.Add(7 * time.Hour)
		at = now.Add(-time.Minute)
		used = at
		id = 99
		round(true)
		rows("99")
		return
	case "strict", "api":
		return
	case "clock":
		var verified time.Time
		if err = db.QueryRow(ctx, "SELECT key_verified_at FROM real_connections").Scan(&verified); err != nil || verified.Unix() != now.Add(3*time.Minute).Unix() {
			t.Fatal("stored round start instead of proof completion", err)
		}
		return
	case "cursor":
		read := func() int64 {
			return func() int64 { v, _ := scheduler.redis.HGet(ctx, prefix+"cursor", "901").Int64(); return v }()
		}
		if read() != at.UnixNano() {
			t.Error("cursor skipped evidence time")
		}
		*now = now.Add(7 * time.Hour)
		used = now.Add(-time.Minute)
		id = 99
		round(true)
		rows("88")
		if billCalls != 1 || read() != at.UnixNano() {
			t.Fatal("stale proof crossed cursor")
		}
		return
	case "unavailable", "notice":
		var n int
		if scenario == "notice" {
			if _, err = db.Exec(ctx, `INSERT INTO group_rate_snapshots(id,user_id,admin_account_id,site_id,site_name,group_id,group_name,platform,multiplier,created_at,last_seen_at) VALUES('r',$1,$2,$3,'fixture','2','B','sub2api',1.5,now(),now())`, user, ws, site.ID); err != nil {
				t.Fatal(err)
			}
			if _, err = db.Exec(ctx, `UPDATE real_connections SET upstream_group_id='17',upstream_group_name='unknown'`); err != nil {
				t.Fatal(err)
			}
			*now = now.Add(7 * time.Hour)
			at = now.Add(-time.Minute)
			used = at
			id = 99
			round(true)
			rows("99")
		}
		if err = db.QueryRow(ctx, "SELECT count(*) FROM site_notifications WHERE kind LIKE 'connection.%' AND ($1='unavailable' OR content::text LIKE '%旧倍率未知%')", scenario).Scan(&n); err != nil || n != 1 {
			t.Fatalf("initial state or unknown old multiplier notice=%d err=%v", n, err)
		}
		return
	}
	*now = now.Add(31 * time.Minute)
	round(true)
	rows("88")
	if mainCalls != 2 || billCalls != 1 || keyCalls != 2 {
		t.Fatalf("main=%d bills=%d registrations=%d want=2/1/2", mainCalls, billCalls, keyCalls)
	}
	*now = now.Add(7 * time.Hour)
	at = now.Add(-time.Minute)
	used = at
	id = 99
	maskedDetail = true
	round(true)
	rec, err := scheduler.RecentSync(ctx, cfg.cfg.Scope)
	if err != nil || rec == nil || rec.Failures != 0 || rec.VerificationFailures != 1 || rec.LastSuccessAt == nil || !rec.LastSuccessAt.Equal(*now) {
		t.Fatal("verification failure changed successful inventory result")
	}
	rows("88")
	*now = now.Add(31 * time.Minute)
	maskedDetail = false
	round(true)
	rows("99")
	*now = now.Add(61 * time.Minute)
	if err = scheduler.CheckSyncSilence(ctx, cfg.cfg.Scope); err != nil {
		t.Fatal(err)
	}
	count := func(want int) {
		t.Helper()
		var num int
		if err = db.QueryRow(ctx, `SELECT count(*) FROM site_notifications WHERE kind='connection.main_sync_delayed' AND level=$1`, notifications.LevelNormal).Scan(&num); err != nil || num != want {
			t.Fatalf("incident count=%d want=%d err=%v", num, want, err)
		}
	}
	count(1)
	for range 2 {
		if err = scheduler.CheckSyncSilence(ctx, cfg.cfg.Scope); err != nil {
			t.Fatal(err)
		}
	}
	count(1)
	if billCalls != 3 || keyCalls != 5 {
		t.Fatal("transient failure advanced the cursor")
	}
	round(true)
	*now = now.Add(61 * time.Minute)
	if err = scheduler.CheckSyncSilence(ctx, cfg.cfg.Scope); err != nil {
		t.Fatal(err)
	}
	count(2)
	round(true)
	failMain = true
	for i := 1; i <= 3; i++ {
		*now = now.Add(30 * time.Minute)
		round(false)
		rec, err = scheduler.RecentSync(ctx, cfg.cfg.Scope)
		if err != nil || rec == nil || rec.Failures != i || !strings.Contains(rec.Error, "账号列表") {
			t.Fatalf("missing inventory failure step number %d", i)
		}
		count(2 + i/3)
	}
	for range 2 {
		if err = srv.observeFollowWrite(ctx, *site, errors.New("site write failed")); err != nil {
			t.Fatal(err)
		}
	}
	if err = srv.observeFollowWrite(ctx, *site, nil); err != nil {
		t.Fatal(err)
	}
	var raw []byte
	if err = db.QueryRow(ctx, `SELECT jsonb_agg(to_jsonb(c)) FROM real_connection_changes c`).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var changes []map[string]any
	if err = json.Unmarshal(raw, &changes); err != nil || len(changes) != 2 {
		t.Fatalf("changes %d err=%v", len(changes), err)
	}
	outputs := []string{string(raw), scheduler.redis.Get(ctx, prefix+"last").Val(), scheduler.redis.Get(ctx, prefix+"unbound").Val(), scheduler.redis.HGet(ctx, prefix+"cursor", "901").Val()}
	for _, payload := range outputs {
		for i := 0; i+8 <= len(synthetic); i++ {
			if strings.Contains(payload, synthetic[i:i+8]) {
				t.Fatal("synthetic credential in event or cursor")
			}
		}
	}
}
