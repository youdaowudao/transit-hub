package ai_call

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
	"transithub/backend/internal/modules/notifications"
	"transithub/backend/internal/modules/upstream"
	"transithub/backend/internal/shared/businesstime"
)

func TestConnectionFollowReviewObservationsPostgres(t *testing.T) {
	for _, mode := range []string{"aba", "unverified", "deleted", "rate", "gap", "timeout", "ordered", "auto", "autoBefore", "siteError", "ambiguousReturn", "gapReturn", "gapDouble", "deletedRestored"} {
		t.Run(mode, func(t *testing.T) {
			h := newFollowFixture(t)
			ctx := t.Context()
			ws := fixtureOwner.WorkspaceID
			site, err := h.cache.Get(ctx, h.siteID)
			if err != nil || site == nil {
				t.Fatal("site")
			}
			site.Metrics.GroupSnapshotAudit = &upstream.GroupSnapshotAudit{AllowUpdate: true, AllowCleanup: true}
			rate := 2.0
			site.Metrics.Groups = []upstream.GroupInfo{{ID: "1", Name: "A", Multiplier: &rate}, {ID: "2", Name: "B"}}
			at := time.Now().Add(time.Minute)
			snap := upstream.KeyUsageSnapshot{StartedAt: at, CollectedAt: at.Add(4 * time.Minute), Complete: true}
			exec := func(sql string, args ...any) {
				t.Helper()
				if _, err := h.db.Exec(ctx, sql, args...); err != nil {
					t.Fatal(err)
				}
			}
			run := func() {
				t.Helper()
				if err := h.main.FollowUpstreamKeys(ctx, *site, snap); err != nil {
					t.Fatal(err)
				}
			}
			state := func(want string) {
				t.Helper()
				var got string
				if err := h.db.QueryRow(ctx, "SELECT upstream_state FROM real_connections WHERE workspace_admin_account_id=$1", ws).Scan(&got); err != nil || got != want {
					t.Errorf("state=%s want=%s err=%v", got, want, err)
				}
			}
			if mode == "aba" {
				exec("UPDATE real_connections SET upstream_state='verified' WHERE workspace_admin_account_id=$1", ws)
			}
			switch mode {
			case "timeout":
				timed, cancel := context.WithDeadline(ctx, time.Now().Add(-time.Second))
				cancel()
				if h.main.FollowUpstreamKeys(timed, *site, snap) == nil {
					t.Fatal("lost timeout")
				}
				var n int
				if err = h.db.QueryRow(ctx, "SELECT count(*) FROM connection_follow_failures").Scan(&n); err != nil || n != 1 {
					t.Fatalf("timeout failure count=%d err=%v", n, err)
				}
				return
			case "aba":
				for _, id := range []string{"33", "22"} {
					exec("UPDATE real_connections SET upstream_key_id=$1,key_verified_at=$2 WHERE workspace_admin_account_id=$3", id, at.Add(2*time.Minute), ws)
				}
				run()
				state("verified")
				return
			case "siteError":
				exec("UPDATE upstream_sites SET status='error' WHERE id=$1", h.siteID)
				exec("UPDATE real_connections SET upstream_state='verified',upstream_verified_at=now() WHERE workspace_admin_account_id=$1", ws)
			case "unverified", "ambiguousReturn":
				if mode == "ambiguousReturn" {
					run()
					state("key_deleted")
					snap.StartedAt = snap.CollectedAt.Add(time.Minute)
					snap.CollectedAt = snap.StartedAt.Add(time.Minute)
				}
				if mode == "unverified" {
					exec("UPDATE real_connections SET upstream_state='verified',upstream_verified_at=now() WHERE workspace_admin_account_id=$1", ws)
				}
				snap.Items = []upstream.KeyUsageTodayStat{{KeyID: "22", Merged: true, KeyIDs: []string{"22", "23"}, GroupName: "Ungrouped"}}
				run()
				state("unchecked")
			case "rate":
				exec("UPDATE real_connections SET upstream_group_id='77',upstream_group_name='unknown' WHERE workspace_admin_account_id=$1", ws)
				snap.Items = []upstream.KeyUsageTodayStat{{KeyID: "22", GroupID: "1", GroupName: "A"}}
				run()
				var n int
				if err = h.db.QueryRow(ctx, `SELECT count(*) FROM site_notifications WHERE content::text LIKE '%旧倍率未知%'`).Scan(&n); err != nil || n != 1 {
					t.Fatalf("unknown rate notices=%d err=%v", n, err)
				}
				return
			case "ordered":
				var col bool
				if err = h.db.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM information_schema.columns WHERE table_schema=current_schema() AND table_name='real_connection_changes' AND (column_default LIKE 'nextval%' OR is_identity='YES'))").Scan(&col); err != nil || !col {
					t.Fatal("missing durable insert order")
				}
				return
			case "auto", "autoBefore", "deletedRestored":
				exec("UPDATE real_connection_changes SET detected_at=$1 WHERE workspace_admin_account_id=$2 AND kind='upstream_group_changed'", h.now.Add(-3*time.Hour), ws)
				if mode == "autoBefore" {
					exec("UPDATE real_connection_changes SET detected_at=$1 WHERE workspace_admin_account_id=$2 AND kind='upstream_group_changed'", h.now.Add(-35*time.Minute), ws)
				}
				prior := "auto"
				if mode == "deletedRestored" {
					prior = "deleted"
				}
				exec("UPDATE group_rate_snapshots SET end_reason=$2,ended_at=$1,deleted=true WHERE id='b'", h.now.Add(-45*time.Minute), prior)
				exec(`INSERT INTO group_rate_snapshots(id,user_id,admin_account_id,site_id,site_name,group_id,group_name,platform,multiplier,created_at,last_seen_at) VALUES ('resumed',$1,$2,$3,'Site','2','B','sub2api',1.7,$4,$4)`, fixtureOwner.UserID, ws, h.siteID, h.now.Add(-30*time.Minute))
			default:
				run()
				state("key_deleted")
			}
			if mode == "siteError" || mode == "deleted" || mode == "unverified" {
				if mode == "deleted" {
					v, e := h.cache.GetKeyUsageSnapshot(ctx, h.siteID)
					if e != nil || v == nil {
						t.Fatal(e)
					}
					v.Items = nil
					v.AttemptStartedAt = snap.StartedAt
					v.StartedAt = snap.StartedAt
					v.CollectedAt = snap.CollectedAt
					if accepted, e := h.cache.SaveKeyUsageSnapshot(ctx, h.siteID, *v); e != nil || !accepted {
						t.Fatal(e)
					}
				}
				w := queryUpstream(h.mux, "catalog", "keys", map[string]any{"siteIds": []string{h.siteID}, "accountId": "637"}, fixtureIP)
				raw, _ := queryValue(w)
				var catalog []upstream.AIKeyCatalogSite
				if json.Unmarshal(raw, &catalog) != nil || len(catalog) != 1 || len(catalog[0].Items) != 1 || len(catalog[0].Items[0].Bindings) != 1 {
					t.Fatal("catalog lost binding")
					return
				}
				binding := catalog[0].Items[0].Bindings[0]
				if binding.VerifiedAt == nil || mode == "deleted" && binding.State != "key_deleted" || mode != "deleted" && binding.State != "unchecked" || mode == "siteError" && catalog[0].Status == "ok" {
					t.Fatal("catalog lost state or previous verification")
				}
				return
			}
			if mode == "gap" || mode == "gapReturn" || mode == "gapDouble" {
				exec("UPDATE real_connection_changes SET detected_at=$1 WHERE workspace_admin_account_id=$2 AND kind='upstream_key_deleted'", h.now.Add(-10*time.Minute), ws)
				exec("UPDATE real_connection_changes SET detected_at=$1 WHERE workspace_admin_account_id=$2 AND kind='upstream_group_changed'", h.now.Add(-time.Hour), ws)
				exec(`INSERT INTO group_rate_snapshots(id,user_id,admin_account_id,site_id,site_name,group_id,group_name,platform,multiplier,created_at,last_seen_at) VALUES ('phantom',$1,$2,$3,'Site','2','B','sub2api',9.5,$4,$4)`, fixtureOwner.UserID, ws, h.siteID, h.now.Add(-time.Minute))
				if mode == "gapDouble" {
					site.Metrics.Groups = site.Metrics.Groups[:1]
					snap.StartedAt = snap.CollectedAt.Add(time.Minute)
					snap.CollectedAt = snap.StartedAt.Add(time.Minute)
					snap.Items = []upstream.KeyUsageTodayStat{{KeyID: "22", GroupID: "2", GroupName: "B"}}
					run()
					state("group_unavailable")
				}
				if mode == "gapReturn" || mode == "gapDouble" {
					rate = 9.5
					exec("UPDATE real_connections SET upstream_verified_at=$1 WHERE workspace_admin_account_id=$2", h.now.Add(-10*time.Minute), ws)
					snap.StartedAt = snap.CollectedAt.Add(time.Minute)
					snap.CollectedAt = snap.StartedAt.Add(time.Minute)
					snap.Items = []upstream.KeyUsageTodayStat{{KeyID: "22", GroupID: "1", GroupName: "A"}}
					run()
					var before *float64
					if err = h.db.QueryRow(ctx, `SELECT old_multiplier FROM real_connection_changes WHERE workspace_admin_account_id=$1 AND kind='upstream_group_changed' ORDER BY detected_at DESC LIMIT 1`, ws).Scan(&before); err != nil || before == nil || *before != 1 {
						t.Fatal("recovery used price from deleted interval")
					}
					return
				}
			}
			target := map[string]any{"accountName": "X", "startDate": businesstime.DateAt(h.now.Add(-24 * time.Hour)), "endDate": businesstime.DateAt(h.now)}
			raw, _ := queryValue(queryUpstream(h.mux, "rate", "history", map[string]any{"targets": []any{target}}, fixtureIP))
			if len(raw) == 0 {
				t.Fatal("missing history")
			}
			if !strings.Contains(string(raw), "rate_changed") {
				t.Fatalf("missing account history, size=%d", len(raw))
			}

			var result []struct {
				Timeline []struct {
					Kind          string
					OldMultiplier *float64
					Multiplier    *float64
				}
			}
			if err = json.Unmarshal(raw, &result); err != nil || len(result) != 1 {
				t.Fatal("invalid history")
			}
			var restored bool
			for _, p := range result[0].Timeline {
				if mode == "gap" && p.Multiplier != nil && *p.Multiplier == 9.5 {
					t.Fatal("price inside deleted period")
				}
				if p.Kind == "fixed_restored" {
					restored = p.OldMultiplier == nil
				}
			}
			if (mode == "auto" || mode == "autoBefore" || mode == "deletedRestored") && !restored {
				t.Fatal("restoration contains previous rate")
			}
		})
	}
}
func TestConnectionFollowSnapshotRoundsPostgres(t *testing.T) {
	h := newFollowFixture(t)
	ctx := t.Context()
	site, err := h.cache.Get(ctx, h.siteID)
	if err != nil || site == nil {
		t.Fatal("site unavailable")
	}
	site.Metrics.GroupSnapshotAudit = &upstream.GroupSnapshotAudit{AllowUpdate: true, AllowCleanup: true}
	site.Metrics.Groups = []upstream.GroupInfo{{ID: "2", Name: "B"}}
	at := time.Now().Add(time.Minute)
	stamp := at
	snap := upstream.KeyUsageSnapshot{StartedAt: at.Add(-time.Second), CollectedAt: at, Complete: true, FailureAt: &stamp}
	count := func(kind string, want int) {
		t.Helper()
		var changes, normal, other int
		err := h.db.QueryRow(ctx, `SELECT (SELECT count(*) FROM real_connection_changes WHERE user_id=$1 AND workspace_admin_account_id=$2 AND kind=$3),
 (SELECT count(*) FROM site_notifications WHERE user_id=$1 AND admin_account_id=$2 AND kind='connection.'||$3 AND level=$4),
 (SELECT count(*) FROM real_connection_changes WHERE workspace_admin_account_id<>$2)`, fixtureOwner.UserID, fixtureOwner.WorkspaceID, kind, notifications.LevelNormal).Scan(&changes, &normal, &other)
		if err != nil || changes != want || normal != want || other != 0 {
			t.Fatalf("%s: changes=%d normal=%d other=%d want=%d err=%v", kind, changes, normal, other, want, err)
		}
	}
	run := func() {
		t.Helper()
		snap.StartedAt = snap.CollectedAt.Add(-time.Second)
		if err := h.main.FollowUpstreamKeys(ctx, *site, snap); err != nil {
			t.Fatal(err)
		}
	}
	version := func() string {
		var token string
		if err := h.db.QueryRow(ctx, "SELECT xmin::text FROM real_connections WHERE workspace_admin_account_id=$1", fixtureOwner.WorkspaceID).Scan(&token); err != nil {
			t.Fatal(err)
		}
		return token
	}
	before := version()
	run()
	snap.FailureAt = nil
	snap.Complete = false
	run()
	snap.Complete = true
	site.Metrics.GroupSnapshotAudit.AllowCleanup = false
	run()
	site.Metrics.GroupSnapshotAudit.AllowCleanup = true
	on, off := true, false
	site.Enabled = &off
	run()
	site.Enabled = &on
	snap.Items = []upstream.KeyUsageTodayStat{{KeyID: "22"}, {KeyID: "22"}}
	run()
	if before != version() {
		t.Fatal("incomplete input touched a binding")
	}
	snap.Items = nil
	run()
	count("upstream_key_deleted", 1)
	for range 3 {
		snap.CollectedAt = snap.CollectedAt.Add(time.Minute)
		run()
	}
	count("upstream_key_deleted", 1)
	snap.Items = []upstream.KeyUsageTodayStat{{KeyID: "22", GroupID: "2", GroupName: "B"}}
	snap.CollectedAt = snap.CollectedAt.Add(time.Minute)
	run()
	before = version()
	snap.CollectedAt = at
	snap.Items = nil
	run()
	if before != version() {
		t.Fatal("older collection rolled current binding back")
	}
	snap.CollectedAt = at.Add(7 * time.Minute)
	snap.StartedAt = snap.CollectedAt.Add(-time.Second)
	var wg sync.WaitGroup
	failures := make(chan error, 5)
	for range 4 {
		wg.Go(func() { failures <- h.main.FollowUpstreamKeys(ctx, *site, snap) })
	}
	wg.Go(func() {
		_, e := h.main.SyncMainAccounts(ctx, fixtureOwner.UserID, fixtureOwner.WorkspaceID)
		failures <- e
	})
	wg.Wait()
	close(failures)
	for err := range failures {
		if err != nil {
			t.Fatal(err)
		}
	}
	run()
	h.syncIfNeeded(t)
	count("upstream_key_deleted", 2)
	if _, err = h.db.Exec(ctx, `CREATE FUNCTION reject_follow() RETURNS TRIGGER LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'write-failure'; END $$;
 CREATE TRIGGER reject_follow BEFORE UPDATE ON real_connections FOR EACH ROW EXECUTE FUNCTION reject_follow()`); err != nil {
		t.Fatal(err)
	}
	snap.Items = []upstream.KeyUsageTodayStat{{KeyID: "22", GroupID: "2", GroupName: "B"}}
	snap.CollectedAt = snap.CollectedAt.Add(time.Minute)
	snap.StartedAt = snap.CollectedAt.Add(-time.Second)
	before = version()
	for range 4 {
		if err = h.main.FollowUpstreamKeys(ctx, *site, snap); err == nil {
			t.Fatal("injected failure hidden")
		}
	}
	if version() != before {
		t.Fatal("database changed on rejected update")
	}
	var incidents int
	if err = h.db.QueryRow(ctx, `SELECT count(*) FROM site_notifications WHERE kind='connection.upstream_follow_failed'`).Scan(&incidents); err != nil || incidents != 1 {
		t.Fatalf("incidents=%d, want one: %v", incidents, err)
	}
	if _, err = h.db.Exec(ctx, `DROP TRIGGER reject_follow ON real_connections`); err != nil {
		t.Fatal(err)
	}
	run()
	if err = h.db.QueryRow(ctx, `SELECT count(*) FROM connection_follow_failures`).Scan(&incidents); err != nil || incidents != 0 {
		t.Fatal("success did not reset upstream incident")
	}
	snap.Items = nil
	snap.CollectedAt = snap.CollectedAt.Add(time.Minute)
	run()
	count("upstream_key_deleted", 3)
	var actual time.Time
	var state, name string
	if err = h.db.QueryRow(ctx, `SELECT upstream_state,upstream_verified_at,admin_account_name FROM real_connections WHERE workspace_admin_account_id=$1`, fixtureOwner.WorkspaceID).Scan(&state, &actual, &name); err != nil || name != "新名" || state != "key_deleted" || actual.UnixMicro() != snap.CollectedAt.UnixMicro() {
		t.Fatalf("concurrent final state=%s time=%v name=%v err=%v", state, actual, name == "新名", err)
	}
}
func (h *followFixture) syncIfNeeded(t *testing.T) {
	t.Helper()
	if _, err := h.main.SyncMainAccounts(t.Context(), fixtureOwner.UserID, fixtureOwner.WorkspaceID); err != nil {
		t.Fatal(err)
	}
}

func TestConnectionFollowUpgradeNoticeIdempotentPostgres(t *testing.T) {
	h := newFollowFixture(t)
	ctx := t.Context()
	user, ws := fixtureOwner.UserID, fixtureOwner.WorkspaceID
	const fixtureCanary = "sk-synthetic0123456789-CAnaRYabcdefgh"
	_, err := h.db.Exec(ctx, `UPDATE real_connections SET upstream_group_name='old',upstream_group_id='99',upstream_verified_at=NULL WHERE workspace_admin_account_id=$1`, ws)
	if err != nil {
		t.Fatal(err)
	}
	for i, rate := range []string{"0.1×变为0.2×", "0.2×变为0.3×", fixtureCanary} {
		body, _ := json.Marshal(notifications.Content{Title: "历史变化", Summary: fixtureCanary, Details: []notifications.Detail{{Label: "分组", Value: "old"}, {Label: "上游倍率", Value: rate}}})
		_, err = h.db.Exec(ctx, `INSERT INTO site_notifications(id,user_id,admin_account_id,kind,event_key,subject_type,subject_id,level,discovered_at,content)
 VALUES($1,$2,$3,'upstream.group_rate_changed',$1,'upstream_site',$4,1,$5,$6)`, fmt.Sprint(i), user, ws, h.siteID, h.now.Add(-time.Hour), body)
		if err != nil {
			t.Fatal(err)
		}
	}
	for range 3 {
		if err = h.main.BackfillRateNotices(ctx); err != nil {
			t.Fatal(err)
		}
	}
	var n int
	var raw []byte
	if err = h.db.QueryRow(ctx, `SELECT count(*),jsonb_agg(to_jsonb(c)) FROM real_connection_changes c WHERE kind='notice_backfill' AND workspace_admin_account_id=$1`, ws).Scan(&n, &raw); err != nil || n != 2 {
		t.Fatalf("backfilled=%d want=2 err=%v", n, err)
	}
	for i := 0; i+8 <= len(fixtureCanary); i++ {
		if strings.Contains(string(raw), fixtureCanary[i:i+8]) {
			t.Fatal("private notice field leaked into change history")
		}
	}
	if _, err = h.db.Exec(ctx, `UPDATE real_connections SET admin_account_name=$1 WHERE workspace_admin_account_id=$2`, fixtureCanary, ws); err != nil {
		t.Fatal("synthetic setup")
	}
	h.syncIfNeeded(t)
	w := queryUpstream(h.mux, "catalog", "changes", map[string]any{"accountId": "637"}, fixtureIP)
	if w.Code != 200 {
		t.Fatalf("changes HTTP %d", w.Code)
	}
	for i := 0; i+8 <= len(fixtureCanary); i++ {
		if strings.Contains(w.Body.String(), fixtureCanary[i:i+8]) {
			t.Fatal("canary reached AI output")
		}
	}
}
