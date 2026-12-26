package group_rates

import (
	"fmt"
	"testing"
	"time"
)

func TestConnectionFollowR2HistoryPostgres(t *testing.T) {
	for _, mode := range []string{"incomplete", "deleted", "auto"} {
		t.Run(mode, func(t *testing.T) {
			pool, s := cleanupFixture(t)
			ctx := t.Context()
			for i := 1; i <= 3; i++ {
				cleanupSeed(t, pool, fmt.Sprint(i), "site-a", "1", "G", "custom", float64(i), i-4, false)
			}
			var created, seen time.Time
			if err := pool.QueryRow(ctx, "SELECT created_at,last_seen_at FROM group_rate_snapshots WHERE id='3'").Scan(&created, &seen); err != nil {
				t.Fatal(err)
			}
			apply := func(groups []SnapshotGroup, complete bool) {
				t.Helper()
				stamp, version := cleanupSource(t, pool, groups)
				if err := cleanupApply(ctx, s, groups, stamp, version, complete); err != nil {
					t.Fatal(err)
				}
			}
			var groups []SnapshotGroup
			if mode == "auto" {
				groups = []SnapshotGroup{{ID: "1", Name: "G", MultiplierMode: "auto"}}
			}
			for round := 1; round <= 2; round++ {
				apply(groups, mode != "incomplete")
				var count, ended int
				var marker string
				var unchanged bool
				err := pool.QueryRow(ctx, `SELECT count(*),count(*) FILTER(WHERE deleted),
      COALESCE(max(to_jsonb(g)->>'end_reason') FILTER(WHERE id='3'),''),
      COALESCE(bool_and(created_at=$1 AND last_seen_at=$2) FILTER(WHERE id='3'),false)
      FROM group_rate_snapshots g WHERE site_id='site-a' AND group_id='1'`, created, seen).Scan(&count, &ended, &marker, &unchanged)
				if err != nil {
					t.Fatal(err)
				}
				if count != 3 || !unchanged || (mode == "incomplete" && (ended != 0 || marker != "")) || (mode != "incomplete" && marker != mode) {
					t.Fatalf("round=%d rows=%d deleted=%d latest reason=%q times preserved=%v, want 3 retained and only latest ended for %s", round, count, ended, marker, unchanged, mode)
				}
			}
			if mode == "incomplete" {
				return
			}
			page, err := s.List(ctx, "user-a", "workspace-a", ListQuery{Status: "deleted"})
			if err != nil {
				t.Fatal(err)
			}
			if mode == "deleted" {
				if len(page.Items) != 1 || page.Items[0].GroupID != "1" || !page.Items[0].Deleted {
					t.Fatalf("deleted tab must list only G, got %d rows", len(page.Items))
				}
				history, err := s.History(ctx, "user-a", "workspace-a", "site-a", "1", "")
				if err != nil || len(history) != 3 || history[0].ID != "3" || !history[0].Deleted || history[1].Deleted || history[2].Deleted {
					t.Fatalf("deleted G history rows=%d want 3 with only latest deleted, error=%v", len(history), err)
				}
			} else if page.Total != 0 {
				t.Fatal("automatic group shown as deleted")
			}
			apply([]SnapshotGroup{cleanupGroup("1", "G", 3)}, true)
			history, err := s.History(ctx, "user-a", "workspace-a", "site-a", "1", "")
			if err != nil || len(history) != 4 || history[0].Deleted || history[0].ID == "3" || history[0].Multiplier != 3 || history[0].Delta != nil || history[1].ID != "3" {
				t.Fatalf("same-rate recovery must append a fourth row with no delta: rows=%d err=%v", len(history), err)
			}
			var intact bool
			if err = pool.QueryRow(ctx, `SELECT count(*) FILTER(WHERE id='3' AND end_reason=$1 AND ended_at IS NOT NULL)=1 AND count(*) FILTER(WHERE end_reason='' AND ended_at IS NULL)=3 FROM group_rate_snapshots WHERE site_id='site-a' AND group_id='1'`, mode).Scan(&intact); err != nil || !intact {
				t.Fatalf("ended row lost: %v", err)
			}
			page, err = s.List(ctx, "user-a", "workspace-a", ListQuery{Status: "deleted"})
			if err != nil || page.Total != 0 {
				t.Fatal("restored group still in deleted list")
			}
			apply([]SnapshotGroup{cleanupGroup("1", "G", 4)}, true)
			history, err = s.History(ctx, "user-a", "workspace-a", "site-a", "1", "")
			if err != nil || len(history) != 5 || history[0].Delta == nil || *history[0].Delta != 1 {
				t.Fatalf("expected single 3→4 change after recovery, rows=%d err=%v", len(history), err)
			}
		})
	}
}
