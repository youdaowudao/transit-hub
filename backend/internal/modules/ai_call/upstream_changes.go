package ai_call

import (
	"context"
	"errors"
	"strings"
	"time"
	"transithub/backend/internal/modules/chanshui"
	"transithub/backend/internal/modules/group_rates"
	"transithub/backend/internal/modules/upstream"
)

type followFilters struct {
	SiteID             string `json:"siteId"`
	AccountID          string `json:"accountId"`
	Kind               string `json:"kind"`
	From, To           string
	StartDate, EndDate string
	Page, PageSize     int
}

type accountChange struct {
	ID            string         `json:"id"`
	AccountID     string         `json:"accountId"`
	ConnectionID  string         `json:"connectionId"`
	SiteID        string         `json:"siteId"`
	Kind          string         `json:"kind"`
	OldValue      map[string]any `json:"oldValue"`
	NewValue      map[string]any `json:"newValue"`
	OldMultiplier *float64       `json:"oldMultiplier,omitempty"`
	Multiplier    *float64       `json:"multiplier,omitempty"`
	DetectedAt    time.Time      `json:"detectedAt"`
	ExactTime     bool           `json:"exactTime"`
	Source        string         `json:"source"`
}

func (r priceBindingRepository) followCatalog(ctx context.Context, owner chanshui.Owner, f followFilters, window upstream.AIQueryWindow) (any, error) {
	var from, to *time.Time
	if !window.From.IsZero() {
		from, to = &window.From, &window.To
	}
	rows, err := r.db.Query(ctx, `SELECT id,admin_account_id,connection_id,upstream_site_id,kind,old_value,new_value,old_multiplier,new_multiplier,detected_at,exact_time,source
 FROM real_connection_changes WHERE user_id=$1 AND workspace_admin_account_id=$2
 AND ($3='' OR admin_account_id=$3) AND ($4='' OR upstream_site_id=$4) AND ($5='' OR kind=$5)
 AND ($6::timestamptz IS NULL OR detected_at>=$6) AND ($7::timestamptz IS NULL OR detected_at<$7)
 ORDER BY detected_at DESC,seq DESC LIMIT $8 OFFSET $9`, owner.UserID, owner.WorkspaceID, f.AccountID, f.SiteID, f.Kind, from, to, f.PageSize+1, (f.Page-1)*f.PageSize)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	changes := []accountChange{}
	for rows.Next() {
		var item accountChange
		if err := rows.Scan(&item.ID, &item.AccountID, &item.ConnectionID, &item.SiteID, &item.Kind, &item.OldValue, &item.NewValue, &item.OldMultiplier, &item.Multiplier, &item.DetectedAt, &item.ExactTime, &item.Source); err != nil {
			return nil, err
		}
		if !upstream.SafeAIBusinessID(item.AccountID) || !upstream.SafeAIBusinessID(item.ConnectionID) || !upstream.SafeAIBusinessID(item.SiteID) {
			continue
		}
		changes = append(changes, item)
	}
	more := len(changes) > f.PageSize
	if more {
		changes = changes[:f.PageSize]
	}
	return map[string]any{"items": changes, "page": f.Page, "pageSize": f.PageSize, "hasMore": more}, rows.Err()
}

type followPoint struct {
	Kind          string    `json:"kind"`
	SiteID        string    `json:"siteId"`
	GroupID       string    `json:"groupId,omitempty"`
	GroupName     string    `json:"groupName,omitempty"`
	Multiplier    *float64  `json:"multiplier,omitempty"`
	OldMultiplier *float64  `json:"oldMultiplier,omitempty"`
	ExactTime     bool      `json:"exactTime"`
	DetectedAt    time.Time `json:"detectedAt"`
	Source        string    `json:"source"`
}
type followHistoryReader interface {
	followTimeline(context.Context, chanshui.Owner, *billingJob) ([]followPoint, error)
}

func (r priceBindingRepository) followTimeline(ctx context.Context, owner chanshui.Owner, job *billingJob) ([]followPoint, error) {
	// Each association starts at the observation time. Events before that
	// observation belong to its old group, even when the earlier change has
	// already fallen outside the requested page.
	rows, err := r.db.Query(ctx, `
 WITH events AS (
 SELECT seq,kind,old_value,new_value,old_multiplier,new_multiplier,detected_at,exact_time,source,upstream_site_id
 FROM real_connection_changes WHERE user_id=$1 AND workspace_admin_account_id=$2 AND connection_id=$3
 AND kind IN ('upstream_group_changed','upstream_group_renamed','key_switched','site_switched','auto_registered','upstream_group_unavailable','upstream_restored','upstream_key_deleted')
 ), periods AS (
 SELECT CASE WHEN old_value->>'state' IN ('group_unavailable','key_deleted') THEN NULL ELSE COALESCE(NULLIF(old_value->>'siteId',''),upstream_site_id) END AS site_id,old_value->>'groupId' AS group_id,
 old_value->>'groupName' AS group_name,lag(detected_at,1,'-infinity') OVER (ORDER BY detected_at,seq) AS starts,detected_at AS ends FROM events
 UNION ALL SELECT CASE WHEN (SELECT new_value->>'state' FROM events ORDER BY detected_at DESC,seq DESC LIMIT 1) IN ('group_unavailable','key_deleted') THEN NULL ELSE $4::text END,$5,$6,COALESCE(max(detected_at),'-infinity'), 'infinity' FROM events
 ), points AS (
 SELECT h.created_at AS at,h.id,0::bigint AS seq,h.site_id,h.group_id,h.group_name,h.multiplier,lag(CASE WHEN h.end_reason='' THEN h.multiplier END) OVER(PARTITION BY h.site_id,h.group_id,CASE WHEN h.group_id='' THEN h.group_name END,p.starts ORDER BY h.created_at,h.id) AS previous,
 CASE WHEN (SELECT prev.end_reason FROM group_rate_snapshots prev
 WHERE prev.user_id=h.user_id AND prev.admin_account_id=h.admin_account_id AND prev.site_id=h.site_id
 AND prev.group_id=h.group_id AND (h.group_id<>'' OR prev.group_name=h.group_name)
 AND (prev.created_at,prev.id)<(h.created_at,h.id) ORDER BY prev.created_at DESC,prev.id DESC LIMIT 1) IN ('auto','deleted') THEN 'fixed_restored' ELSE 'rate_changed' END AS kind,false AS exact_time,'snapshot' AS source
 FROM group_rate_snapshots h JOIN periods p ON h.site_id=p.site_id AND
 (CASE WHEN p.group_id<>'' THEN p.group_id=h.group_id ELSE p.group_name=h.group_name END)
 AND h.created_at>=p.starts AND h.created_at<p.ends
 WHERE h.user_id=$1 AND h.admin_account_id=$2
 UNION ALL
 SELECT h.ended_at,h.id,0::bigint AS seq,h.site_id,h.group_id,h.group_name,NULL::float8,h.multiplier,
 CASE WHEN h.end_reason='auto' THEN 'auto_mode_started' ELSE 'group_deleted' END,false,'snapshot'
 FROM group_rate_snapshots h JOIN periods p ON h.site_id=p.site_id AND
 (CASE WHEN p.group_id<>'' THEN p.group_id=h.group_id ELSE p.group_name=h.group_name END)
 AND h.ended_at>=p.starts AND h.ended_at<p.ends
 WHERE h.user_id=$1 AND h.admin_account_id=$2 AND h.end_reason IN ('auto','deleted')
 UNION ALL
 SELECT c.detected_at,c.id,c.seq,c.upstream_site_id,c.new_value->>'groupId',c.new_value->>'groupName',c.new_multiplier,c.old_multiplier,c.kind,c.exact_time,c.source
 FROM real_connection_changes c WHERE c.user_id=$1 AND c.workspace_admin_account_id=$2 AND c.connection_id=$3
 AND c.kind IN ('upstream_group_changed','upstream_group_renamed','key_switched','site_switched','auto_registered','notice_backfill')
 )
 SELECT at,site_id,COALESCE(group_id,''),COALESCE(group_name,''),multiplier,previous,kind,exact_time,source FROM points
 WHERE at>=$7 AND at<$8 AND ($9='' OR group_id=$9) AND ($10='' OR group_name=$10)
 ORDER BY at,seq,id LIMIT $11 OFFSET $12`, owner.UserID, owner.WorkspaceID, job.binding.ID, job.binding.SiteID, job.binding.GroupID, job.binding.GroupName, job.window.From, job.window.To, job.target.GroupID, job.target.GroupName, job.target.PageSize+1, (job.target.Page-1)*job.target.PageSize)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var points []followPoint
	for rows.Next() {
		var point followPoint
		err = rows.Scan(&point.DetectedAt, &point.SiteID, &point.GroupID, &point.GroupName, &point.Multiplier, &point.OldMultiplier, &point.Kind, &point.ExactTime, &point.Source)
		if err != nil {
			return nil, err
		}
		if !upstream.SafeAIBusinessLabel(point.GroupName) {
			point.GroupName = ""
		}
		if !upstream.SafeAIBusinessID(point.GroupID) && !upstream.SafeAIBusinessLabel(point.GroupID) {
			point.GroupID = ""
		}
		points = append(points, point)
	}
	return points, rows.Err()
}
func (u *upstreamReadService) accountHistory(ctx context.Context, owner chanshui.Owner, job *billingJob, reader followHistoryReader) billingResult {
	points, err := reader.followTimeline(ctx, owner, job)
	if err != nil {
		return billingProblem("storage_error", "读取当前工作区账号倍率变化失败，请检查本地数据库后重试", true)
	}
	more := len(points) > job.target.PageSize
	if more {
		points = points[:job.target.PageSize]
	}
	result := billingResult{AIBillingSummary: upstream.AIBillingSummary{Status: "ok", SiteID: job.binding.SiteID, Source: "local_group_rate_history", Window: &job.window}, Timeline: points, Pagination: &billingPagination{Page: job.target.Page, PageSize: job.target.PageSize, HasMore: more}, HistoryNote: "换组时间为首次发现的时间，实际变化可能更早。"}
	if more {
		page := job.target.Page + 1
		result.Pagination.NextPage = &page
	}
	for i := len(points) - 1; i >= 0; i-- {
		p := points[i]
		if p.Multiplier != nil && (p.Kind == "fixed_restored" || p.Kind == "rate_changed" || p.Kind == "notice_backfill") {
			result.History = append(result.History, group_rates.AIHistoryRow{SiteID: p.SiteID, GroupName: p.GroupName, GroupID: p.GroupID, Multiplier: *p.Multiplier, FirstRecordedAt: p.DetectedAt, PreviousMultiplier: p.OldMultiplier})
		}
	}
	if len(points) == 0 {
		result.Status = "no_data"
		result.Reason = "该时间段内没有保留的对接分组倍率变化"
	}
	return result
}

func (b *upstreamBatch) changes(ctx context.Context, item mainQueryItem) (any, error) {
	var f followFilters
	if err := decodeUpstreamFilters(item, &f); err != nil {
		return nil, errors.New("请按账号编号、网站编号、变化类型或时间筛选")
	}
	for _, v := range []string{f.SiteID, f.AccountID, f.Kind} {
		if v != "" && (!upstream.SafeAIBusinessID(v) || strings.TrimSpace(v) != v) {
			return nil, errors.New("请选择有效的账号、网站和变化类型")
		}
	}
	if f.Page == 0 {
		f.Page = 1
	}
	if f.PageSize == 0 {
		f.PageSize = 50
	}
	if f.Page < 1 || f.Page > 1000000 || f.PageSize < 1 || f.PageSize > 50 {
		return nil, errors.New("页码必须为正数，每页最多 50 条")
	}
	var window upstream.AIQueryWindow
	var err error
	if f.From != "" || f.To != "" || f.StartDate != "" || f.EndDate != "" {
		window, err = upstream.ParseAIQueryWindow(f.From, f.To, f.StartDate, f.EndDate, "", time.Now().UTC())
		if err != nil {
			return nil, err
		}
	}
	repo, ok := b.service.upstreamRead.bindings.(priceBindingRepository)
	if !ok {
		return nil, errors.New("对接记录暂时不可用")
	}
	return repo.followCatalog(ctx, b.owner, f, window)
}

type keySwitch struct {
	PreviousSiteID string    `json:"oldSiteId"`
	PreviousKeyID  string    `json:"oldKeyId"`
	DetectedAt     time.Time `json:"detectedAt"`
}

func (r priceBindingRepository) keySwitches(ctx context.Context, owner chanshui.Owner, job *billingJob) ([]keySwitch, error) {
	if job.window.From.IsZero() {
		return nil, nil
	}
	rows, err := r.db.Query(ctx, `SELECT old_value->>'siteId',old_value->>'keyId',detected_at FROM real_connection_changes
 WHERE user_id=$1 AND workspace_admin_account_id=$2 AND connection_id=$3 AND kind IN('key_switched','site_switched')
 AND detected_at>=$4 AND detected_at<$5 ORDER BY detected_at,seq`, owner.UserID, owner.WorkspaceID, job.binding.ID, job.window.From, job.window.To)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var items []keySwitch
	for rows.Next() {
		var item keySwitch
		if err = rows.Scan(&item.PreviousSiteID, &item.PreviousKeyID, &item.DetectedAt); err != nil {
			return nil, err
		}
		if upstream.SafeAIBusinessID(item.PreviousSiteID) && upstream.SafeAIBusinessID(item.PreviousKeyID) {
			items = append(items, item)
		}
	}
	return items, rows.Err()
}
