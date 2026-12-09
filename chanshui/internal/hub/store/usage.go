package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/kiss-kedaya/chanshui/internal/api"
)

// Reconcile only lost response accounting, in the same stop/recovery transaction.
func repairUsageRequests(ctx context.Context, tx *sql.Tx, where string, args ...any) error {
	placeholders := func(versions []string) string {
		for _, version := range versions {
			args = append(args, version)
		}
		return strings.Repeat("?,", len(versions)-1) + "?"
	}
	ordinary, singleAsk := placeholders(api.HubScoringVersions()), placeholders(api.SingleAskVersions())
	query := `UPDATE hub_reports SET summary_json=json_set(summary_json,
 CASE WHEN json_type(snapshot_json,'$.singleAsk')='object' THEN '$.usage.requests' ELSE '$.verdict.usage.requests' END,
 MAX(COALESCE(json_extract(summary_json,CASE WHEN json_type(snapshot_json,'$.singleAsk')='object' THEN '$.usage.requests' ELSE '$.verdict.usage.requests' END),0),(SELECT coalesce(sum(attempts),0) FROM hub_items WHERE hub_items.report_id=hub_reports.report_id)))
 WHERE (` + where + `) AND (
  (coalesce(json_type(snapshot_json,'$.singleAsk'),'null')!='object' AND json_extract(summary_json,'$.verdict.scoring_version') IN (` + ordinary + `)) OR
  (json_type(snapshot_json,'$.singleAsk')='object' AND json_extract(snapshot_json,'$.upstreamVersion') IN (` + singleAsk + `))
 )`
	_, err := tx.ExecContext(ctx, query, args...)
	return err
}
func usageProjectionRepair(summary map[string]any, snapshot Snapshot, attempts int) {
	v, _ := summary["verdict"].(map[string]any)
	version, _ := v["scoring_version"].(string)
	current := api.SupportsHubScoringVersion(version)
	parent := v
	if snapshot.SingleAsk != nil {
		current = api.SupportsSingleAskVersion(snapshot.UpstreamVersion)
		parent = summary
	}
	if !current {
		return
	}
	if parent == nil {
		return
	}
	u, _ := parent["usage"].(map[string]any)
	if u == nil {
		u = map[string]any{"known_requests": 0}
		parent["usage"] = u
	}
	n, _ := u["requests"].(float64)
	if attempts > int(n) {
		u["requests"] = attempts
	}
}
func (s *Store) AuditStats(ctx context.Context, o Owner, now time.Time) (AuditStats, error) {
	if err := o.Validate(); err != nil {
		return AuditStats{}, err
	}
	loc, err := time.LoadLocation("Asia/Singapore")
	if err != nil {
		return AuditStats{}, fmt.Errorf("统计日期无法计算：%w", err)
	}
	local := now.In(loc)
	start := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, loc)
	out := AuditStats{Date: start.Format("2006-01-02"), Timezone: "Asia/Singapore"}
	err = s.db.QueryRowContext(ctx, `SELECT coalesce(sum(CASE WHEN created_at_ms>=? AND created_at_ms<? THEN 1 ELSE 0 END),0),count(*) FROM hub_reports WHERE user_id=? AND workspace_id=? AND coalesce(json_type(snapshot_json,'$.singleAsk'),'null')!='object'`, start.UnixMilli(), start.AddDate(0, 0, 1).UnixMilli(), o.UserID, o.WorkspaceID).Scan(&out.Today, &out.Total)
	return out, err
}

type AuditStats struct {
	Today    int    `json:"today"`
	Total    int    `json:"total"`
	Date     string `json:"date"`
	Timezone string `json:"timezone"`
}
