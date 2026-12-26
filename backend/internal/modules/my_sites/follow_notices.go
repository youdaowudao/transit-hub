package my_sites

import (
	"context"
	"errors"
	"time"

	"transithub/backend/internal/modules/notifications"
	"transithub/backend/internal/modules/upstream"
)

// This upgrade only reads the structured, previously published rate fields.
// Keep the notice identity even after the association itself is removed.
func (s *Service) BackfillRateNotices(ctx context.Context) error {
	r, ok := s.connRepository.(*Repository)
	if !ok {
		return errors.New("无法打开历史对接资料库")
	}
	_, err := r.db.Exec(ctx, `
 WITH missing AS (
  SELECT b.id,b.user_id,b.workspace_admin_account_id,b.admin_account_id,b.upstream_site_id,b.upstream_group_id,b.upstream_group_name
  FROM real_connections b WHERE b.upstream_verified_at IS NULL AND b.upstream_group_name<>'' AND upstream_group_name !~* '(sk-|bearer |password|[[:cntrl:]]|[A-Za-z0-9_-]{32,})'
  AND EXISTS (SELECT 1 FROM upstream_sites s WHERE s.user_id=b.user_id AND s.admin_account_id=b.workspace_admin_account_id AND s.id=b.upstream_site_id
   AND jsonb_typeof(s.metrics->'groups')='array'
   AND NOT EXISTS (SELECT 1 FROM jsonb_array_elements(s.metrics->'groups') g
   WHERE CASE WHEN b.upstream_group_id<>'' AND s.platform='sub2api' THEN g->>'id'=b.upstream_group_id ELSE btrim(g->>'name')=btrim(b.upstream_group_name) END))
  AND NOT EXISTS (SELECT 1 FROM group_rate_snapshots h WHERE h.user_id=b.user_id AND h.admin_account_id=b.workspace_admin_account_id AND h.site_id=b.upstream_site_id
    AND CASE WHEN b.upstream_group_id<>'' THEN h.group_id=b.upstream_group_id ELSE h.group_name=b.upstream_group_name END)
 ), facts AS (
  SELECT n.id,n.user_id,n.admin_account_id,n.subject_id,n.discovered_at,
   max(d->>'value') FILTER (WHERE d->>'label'='分组') AS name,
   max(d->>'value') FILTER (WHERE d->>'label'='上游倍率') AS rate
  FROM site_notifications n CROSS JOIN LATERAL jsonb_array_elements(CASE WHEN jsonb_typeof(n.content->'details')='array' THEN n.content->'details' ELSE '[]'::jsonb END) d
  WHERE n.kind='upstream.group_rate_changed' AND n.subject_type='upstream_site'
  GROUP BY n.id
 )
 INSERT INTO real_connection_changes(id,user_id,workspace_admin_account_id,connection_id,admin_account_id,upstream_site_id,kind,old_value,new_value,old_multiplier,new_multiplier,detected_at,source,origin_id)
 SELECT md5(m.id||':'||f.id),m.user_id,m.workspace_admin_account_id,m.id,m.admin_account_id,m.upstream_site_id,'notice_backfill',
  jsonb_build_object('groupId',m.upstream_group_id,'groupName',f.name),jsonb_build_object('groupId',m.upstream_group_id,'groupName',f.name),
  split_part(f.rate,'×',1)::float8,split_part(split_part(f.rate,'变为',2),'×',1)::float8,f.discovered_at,'notice_backfill',f.id
 FROM missing m JOIN facts f ON f.user_id=m.user_id AND f.admin_account_id=m.workspace_admin_account_id AND f.subject_id=m.upstream_site_id AND btrim(f.name)=btrim(m.upstream_group_name)
 WHERE f.rate ~ '^[0-9]{1,12}([.][0-9]{1,12})?×变为[0-9]{1,12}([.][0-9]{1,12})?×$'
 ON CONFLICT (connection_id,origin_id) WHERE origin_id IS NOT NULL DO NOTHING`)
	return err
}

// Persist the incident identity and its notice together. A successful round
// removes the incident, so an independent later failure can be reported.
func (s *Service) observeFollowWrite(ctx context.Context, site upstream.Site, failure error) error {
	r, ok := s.connRepository.(*Repository)
	if !ok {
		return nil
	}
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	if failure == nil {
		_, err = tx.Exec(ctx, `DELETE FROM connection_follow_failures WHERE user_id=$1 AND workspace_admin_account_id=$2 AND site_id=$3`, site.UserID, site.AdminAccountID, site.ID)
		if err != nil {
			return err
		}
		return tx.Commit(ctx)
	}
	event, err := notifications.NewID()
	if err != nil {
		return err
	}
	var n int
	err = tx.QueryRow(ctx, `INSERT INTO connection_follow_failures(user_id,workspace_admin_account_id,site_id,event_id,failures) VALUES($1,$2,$3,$4,1)
 ON CONFLICT(user_id,workspace_admin_account_id,site_id) DO UPDATE SET failures=LEAST(4,connection_follow_failures.failures+1) RETURNING failures,event_id`, site.UserID, site.AdminAccountID, site.ID, event).Scan(&n, &event)
	if err != nil {
		return err
	}
	if n == 3 && s.followConfig != nil {
		scope, err := r.CaptureCleanupWorkspace(ctx, site.UserID, site.AdminAccountID)
		if err != nil {
			return err
		}
		cfg, err := s.followConfig.AccountSyncWorkspace(ctx, scope, false)
		if err != nil {
			return err
		}
		if !cfg.Enabled || cfg.Problem != "" {
			_, err = tx.Exec(ctx, `DELETE FROM connection_follow_failures WHERE user_id=$1 AND workspace_admin_account_id=$2 AND site_id=$3`, site.UserID, site.AdminAccountID, site.ID)
			if err != nil {
				return err
			}
			return tx.Commit(ctx)
		}
	}
	if n == 3 && s.cleanupNoticeWriter != nil {
		_, _, err = s.cleanupNoticeWriter.AppendTx(ctx, tx, notifications.NoticeInput{UserID: site.UserID, AdminAccountID: site.AdminAccountID, Kind: "connection.upstream_follow_failed", EventKey: event, SubjectType: "upstream_site", SubjectID: site.ID, Level: notifications.LevelNormal, DiscoveredAt: time.Now(), Content: notifications.Content{Title: "上游对接连续三次保存失败", Summary: "请核对站点和调度站数据库，下一轮会再次尝试。", Action: &notifications.Action{Kind: "group_rates", SiteID: site.ID}}})
		if err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}
