package my_sites

import (
	"context"

	"errors"
	"slices"
	"time"
	"transithub/backend/internal/shared/secretbox"

	"github.com/jackc/pgx/v5"
	"transithub/backend/internal/modules/notifications"
	"transithub/backend/internal/modules/upstream"
)

// followRow contains only binding metadata. The encrypted column is never
// selected, even for a compare-and-swap or a change record.
type followRow struct {
	RealConnection
	version                      string
	verifiedAtCompletion         bool
	selectedSite                 bool
	siteStamp                    *int64
	duplicates                   []followRow
	proof                        *followProof
	mainStatus, state, confirmed string
	schedulable                  *bool
	synced, verified, checked    *time.Time
	changed                      *time.Time
	reason                       string
}
type followValue struct {
	SiteID     string   `json:"siteId,omitempty"`
	GroupID    string   `json:"groupId,omitempty"`
	GroupName  string   `json:"groupName,omitempty"`
	KeyID      string   `json:"keyId,omitempty"`
	Name       string   `json:"name,omitempty"`
	GroupIDs   []string `json:"groupIds,omitempty"`
	GroupNames []string `json:"groupNames,omitempty"`
	State      string   `json:"state,omitempty"`
	Multiplier *float64 `json:"multiplier,omitempty"`
}
type followChange struct {
	kind          string
	before, after followValue
	notice        string
}

func (r *Repository) ensureFollowSchema(ctx context.Context) error {
	_, err := r.db.Exec(ctx, `ALTER TABLE real_connections
 ADD COLUMN IF NOT EXISTS main_status text NOT NULL DEFAULT '',
 ADD COLUMN IF NOT EXISTS main_schedulable boolean,
 ADD COLUMN IF NOT EXISTS main_synced_at timestamptz,
 ADD COLUMN IF NOT EXISTS key_verified_at timestamptz,
 ADD COLUMN IF NOT EXISTS upstream_state text NOT NULL DEFAULT 'unchecked',
 ADD COLUMN IF NOT EXISTS last_confirmed_state text NOT NULL DEFAULT '',
 ADD COLUMN IF NOT EXISTS upstream_verified_at timestamptz,
 ADD COLUMN IF NOT EXISTS upstream_changed_at timestamptz,
 ADD COLUMN IF NOT EXISTS upstream_reason text NOT NULL DEFAULT '';
 CREATE INDEX IF NOT EXISTS real_connections_main_scope_idx ON real_connections(user_id,workspace_admin_account_id,admin_account_id);
 CREATE TABLE IF NOT EXISTS connection_follow_failures(
 user_id text NOT NULL,workspace_admin_account_id text NOT NULL,site_id text NOT NULL,event_id text NOT NULL,failures integer NOT NULL,
 PRIMARY KEY(user_id,workspace_admin_account_id,site_id));
 CREATE TABLE IF NOT EXISTS real_connection_changes(
 id text PRIMARY KEY,user_id text NOT NULL,workspace_admin_account_id text NOT NULL,
 connection_id text NOT NULL,admin_account_id text NOT NULL,upstream_site_id text NOT NULL,
 kind text NOT NULL,old_value jsonb NOT NULL,new_value jsonb NOT NULL,
 old_multiplier double precision,new_multiplier double precision,
 detected_at timestamptz NOT NULL,exact_time boolean NOT NULL DEFAULT false,source text NOT NULL,
 origin_id text);
 ALTER TABLE real_connection_changes ADD COLUMN IF NOT EXISTS seq bigint GENERATED ALWAYS AS IDENTITY;
 CREATE UNIQUE INDEX IF NOT EXISTS follow_notice_origin ON real_connection_changes(connection_id,origin_id) WHERE origin_id IS NOT NULL;
 CREATE INDEX IF NOT EXISTS follow_change_account ON real_connection_changes(user_id,workspace_admin_account_id,admin_account_id,detected_at DESC,seq DESC);
 CREATE INDEX IF NOT EXISTS follow_change_scope ON real_connection_changes(user_id,workspace_admin_account_id,detected_at DESC,seq DESC);`)
	return err
}

// Explicit local unlink must survive the next usage and scheduler restart.
// Store only the numeric billing resource ID. The main account still exists
// and can use it after unlink, even after all other bindings have disappeared.
// A later operator-initiated registration is still allowed.
const manualUnlinkReason = "已手动解除本地对接，需要恢复时请到分组倍率按请求号登记"

func recordManualUnlink(ctx context.Context, tx pgx.Tx, c RealConnection) error {
	_, err := tx.Exec(ctx, `INSERT INTO real_connection_changes(id,user_id,workspace_admin_account_id,connection_id,admin_account_id,upstream_site_id,kind,old_value,new_value,detected_at,source)
       VALUES($1,$2,$3,$4,$5,$6,'manual_unlinked',jsonb_build_object('keyId',$7::text),'{}',clock_timestamp(),'manual')`, "unlink-"+c.ID, c.UserID, c.WorkspaceAdminAccountID, c.ID, c.AdminAccountID, c.UpstreamSiteID, c.UpstreamKeyID)
	return err
}

func (r *Repository) unlinkedAccounts(ctx context.Context, user, ws string) (map[string]bool, error) {
	rows, err := r.db.Query(ctx, `SELECT DISTINCT admin_account_id FROM real_connection_changes
        WHERE user_id=$1 AND workspace_admin_account_id=$2 AND kind='manual_unlinked'`, user, ws)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	excluded := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		excluded[id] = true
	}
	return excluded, rows.Err()
}

func (r *Repository) followRows(ctx context.Context, user, ws, site string) ([]followRow, error) {
	rows, err := r.db.Query(ctx, `SELECT id,admin_account_id,admin_account_name,own_group_ids,own_group_names,
 upstream_site_id,upstream_group_id,upstream_group_name,upstream_key_id,upstream_platform,admin_platform,provisioning_mode,
 pricing_mapping_enabled,status,main_status,main_schedulable,main_synced_at,key_verified_at,upstream_state,last_confirmed_state,upstream_verified_at,upstream_changed_at,upstream_reason,xmin::text,
 EXISTS(SELECT 1 FROM real_connection_changes c WHERE c.user_id=$1 AND c.workspace_admin_account_id=$2
 AND c.admin_account_id=r.admin_account_id AND c.connection_id=r.id AND c.upstream_site_id=r.upstream_site_id AND c.source='manual_request' AND c.kind='request_registered')
 FROM real_connections r WHERE user_id=$1 AND workspace_admin_account_id=$2
 AND admin_platform IN ('','sub2api') AND ($3='' OR upstream_site_id=$3) ORDER BY admin_account_id,created_at,id`, user, ws, site)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []followRow
	for rows.Next() {
		var v followRow
		v.UserID = user
		v.WorkspaceAdminAccountID = ws
		if err = rows.Scan(&v.ID, &v.AdminAccountID, &v.AdminAccountName, &v.OwnGroupIDs, &v.OwnGroupNames, &v.UpstreamSiteID, &v.UpstreamGroupID, &v.UpstreamGroupName, &v.UpstreamKeyID, &v.UpstreamPlatform, &v.AdminPlatform, &v.ProvisioningMode, &v.PricingMappingEnabled, &v.Status, &v.mainStatus, &v.schedulable, &v.synced, &v.verified, &v.state, &v.confirmed, &v.checked, &v.changed, &v.reason, &v.version, &v.selectedSite); err != nil {
			return nil, err
		}
		result = append(result, v)
	}
	return result, rows.Err()
}

// A failed verification obscures the current state, but does not end
// a confirmed deletion or make a repeated outage a new incident.
func (v followRow) confirmedState() string {
	if v.state == "unchecked" && v.confirmed != "" {
		return v.confirmed
	}
	return v.state
}

func (v followRow) target() UpstreamGroupRef {
	return UpstreamGroupRef{SiteID: v.UpstreamSiteID, GroupName: v.UpstreamGroupName}
}
func (v followRow) upstreamValue() followValue {
	return followValue{SiteID: v.UpstreamSiteID, KeyID: v.UpstreamKeyID, GroupID: v.UpstreamGroupID, GroupName: v.UpstreamGroupName, State: v.state}
}

// The writer locks the workspace state before any connection, in the same
// order as manual group reassignment and disconnect. Mappings alone are read.
func updateFollowMappings(ctx context.Context, tx pgx.Tx, old, next followRow) error {
	if !old.PricingMappingEnabled && !next.PricingMappingEnabled {
		return nil
	}
	if old.PricingMappingEnabled && next.PricingMappingEnabled && old.target() == next.target() && slices.Equal(old.OwnGroupNames, next.OwnGroupNames) {
		return nil
	}
	var st State
	err := tx.QueryRow(ctx, `SELECT mappings FROM my_site_states WHERE user_id=$1 AND admin_account_id=$2 FOR UPDATE`, old.UserID, old.WorkspaceAdminAccountID).Scan(&st.Mappings)
	if err != nil {
		return err
	}
	for _, own := range old.OwnGroupNames {
		if old.target() == next.target() && slices.Contains(next.OwnGroupNames, own) {
			continue
		}
		var used bool
		err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM real_connections WHERE user_id=$1 AND workspace_admin_account_id=$2 AND upstream_site_id=$3 AND upstream_group_name=$4 AND own_group_names ? $5 AND pricing_mapping_enabled AND status IN ('active',''))`, old.UserID, old.WorkspaceAdminAccountID, old.UpstreamSiteID, old.UpstreamGroupName, own).Scan(&used)
		if err != nil {
			return err
		}
		if !used {
			for i := range st.Mappings {
				m := &st.Mappings[i]
				if m.OwnGroup != own || m.PrimaryUpstreamSiteID != old.UpstreamSiteID || m.PrimaryUpstreamGroupName != old.UpstreamGroupName {
					continue
				}
				if next.ID != "" && next.PricingMappingEnabled && next.UpstreamGroupName != "" && slices.Contains(next.OwnGroupNames, own) {
					m.PrimaryUpstreamSiteID = next.UpstreamSiteID
					m.PrimaryUpstreamGroupName = next.UpstreamGroupName
				}
			}
			removeDisconnectedMappingTargetForOwnGroups(&st, []string{own}, old.target(), false)
		}
	}
	if next.UpstreamGroupName != "" && next.ID != "" && next.PricingMappingEnabled {
		addMappingTargetForOwnGroups(&st, next.OwnGroupNames, next.target())
	}
	_, err = tx.Exec(ctx, `UPDATE my_site_states SET mappings=$3,updated_at=now() WHERE user_id=$1 AND admin_account_id=$2 AND mappings IS DISTINCT FROM $3::jsonb`, old.UserID, old.WorkspaceAdminAccountID, st.Mappings)
	return err
}
func (s *Service) logConnectionChange(ctx context.Context, tx pgx.Tx, row followRow, change followChange, source string, at time.Time) error {
	id, err := notifications.NewID()
	if err != nil {
		return err
	}
	prior, next := change.before, change.after
	for _, v := range []*followValue{&prior, &next} {
		for _, id := range []*string{&v.GroupID, &v.KeyID, &v.SiteID} {
			if !upstream.SafeAIBusinessID(*id) && !upstream.SafeAIBusinessLabel(*id) {
				*id = ""
			}
		}
		v.GroupIDs = slices.DeleteFunc(slices.Clone(v.GroupIDs), func(id string) bool { return !upstream.SafeAIBusinessID(id) })
		if !upstream.SafeAIBusinessLabel(v.State) {
			v.State = ""
		}
		if !upstream.SafeAIBusinessLabel(v.Name) {
			v.Name = ""
		}
		if !upstream.SafeAIBusinessLabel(v.GroupName) {
			v.GroupName = ""
		}
		v.GroupNames = slices.DeleteFunc(slices.Clone(v.GroupNames), func(n string) bool { return !upstream.SafeAIBusinessLabel(n) })
	}
	_, err = tx.Exec(ctx, `INSERT INTO real_connection_changes(id,user_id,workspace_admin_account_id,connection_id,admin_account_id,upstream_site_id,kind,old_value,new_value,old_multiplier,new_multiplier,detected_at,source)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13)`, id, row.UserID, row.WorkspaceAdminAccountID, row.ID, row.AdminAccountID, row.UpstreamSiteID, change.kind, prior, next, prior.Multiplier, next.Multiplier, at, source)
	if err != nil || change.notice == "" {
		return err
	}
	if s.cleanupNoticeWriter == nil {
		return errors.New("对接变化提醒服务没有启动")
	}
	_, _, err = s.cleanupNoticeWriter.AppendTx(ctx, tx, notifications.NoticeInput{UserID: row.UserID, AdminAccountID: row.WorkspaceAdminAccountID, Kind: "connection." + change.kind, EventKey: id, SubjectType: "upstream_site", SubjectID: row.UpstreamSiteID, Level: notifications.LevelNormal, DiscoveredAt: at, Content: notifications.Content{Title: "上游对接发生变化", Summary: change.notice, Action: &notifications.Action{Kind: "group_rates", SiteID: row.UpstreamSiteID, FocusGroupID: row.UpstreamGroupID}}})
	return err
}

var errFollowStale = errors.New("读取期间对接已变化，下一轮重新核对")

func (s *Service) writeFollow(ctx context.Context, r *Repository, old, next followRow, source string, at time.Time, changes []followChange) error {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	if next.proof != nil || len(next.duplicates) > 0 {
		if err = followAccountLock(ctx, tx, next.RealConnection); err != nil {
			return err
		}
	}
	if next.proof != nil {
		var exists bool
		if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM upstream_sites WHERE id=$1 AND user_id=$2 AND admin_account_id=$3 AND platform=$4 AND status='connected' AND coalesce(enabled,true) AND ($5='' OR base_url=$5) AND last_synced_at IS NOT DISTINCT FROM $6::bigint AND coalesce(api_url,'')=$7 FOR SHARE)`, next.UpstreamSiteID, next.UserID, next.WorkspaceAdminAccountID, next.UpstreamPlatform, next.proof.baseURL, next.proof.lastSync, next.proof.apiURL).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			return errFollowStale
		}
	}
	if old.ID == "" {
		var exists bool
		if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM admin_accounts WHERE user_id=$1 AND id=$2 AND platform='sub2api' FOR SHARE)`, old.UserID, old.WorkspaceAdminAccountID).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			return errFollowStale
		}
	}
	if old.PricingMappingEnabled || next.PricingMappingEnabled || len(next.duplicates) > 0 {
		if _, err = tx.Exec(ctx, `SELECT 1 FROM my_site_states WHERE user_id=$1 AND admin_account_id=$2 FOR UPDATE`, old.UserID, old.WorkspaceAdminAccountID); err != nil {
			return err
		}
	}
	if next.verifiedAtCompletion {
		finished := s.now()
		next.checked = &finished
		next.verified = &finished
		if old.ID == "" {
			next.synced = &finished
		}
		at = finished
	}
	if old.ID == "" {
		if next.PricingMappingEnabled {
			if err = updateFollowMappings(ctx, tx, old, next); err != nil {
				return err
			}
		}
		if err = insertFollow(ctx, tx, r, next); err != nil {
			return err
		}
	} else {
		tag, err := tx.Exec(ctx, `UPDATE real_connections SET admin_account_name=$5,own_group_ids=$6,own_group_names=$7,
 main_status=$8,main_schedulable=$9,main_synced_at=$10,upstream_group_id=$11,upstream_group_name=$12,
 last_confirmed_state=CASE WHEN $13='unchecked' THEN last_confirmed_state ELSE '' END,upstream_state=$13,upstream_verified_at=$14,key_verified_at=$15,upstream_reason=$18,upstream_changed_at=CASE WHEN $19 OR (upstream_group_id,upstream_group_name,upstream_state) IS DISTINCT FROM ($11::text,$12::text,$13::text) THEN clock_timestamp() ELSE upstream_changed_at END
 WHERE id=$1 AND user_id=$2 AND workspace_admin_account_id=$3 AND xmin::text=$4 AND ($16::bigint IS NULL OR EXISTS(SELECT 1 FROM upstream_sites WHERE id=$17 AND user_id=$2 AND admin_account_id=$3 AND COALESCE(enabled,true) AND last_synced_at=$16 AND status='connected' FOR SHARE))`,
			old.ID, old.UserID, old.WorkspaceAdminAccountID, old.version, next.AdminAccountName, next.OwnGroupIDs, next.OwnGroupNames, next.mainStatus, next.schedulable, next.synced, next.UpstreamGroupID, next.UpstreamGroupName, next.state, next.checked, next.verified, next.siteStamp, old.UpstreamSiteID, next.reason, next.proof != nil)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return errFollowStale
		}
		if next.proof != nil {
			if next.proof.item != nil {
				if r.box == nil {
					return errors.New("无法加密保存上游资料，请检查调度站加密配置")
				}
				stored, err := r.box.Seal([]byte(next.proof.item.Key), secretbox.AAD("real_connections.upstream_key", old.UserID, old.WorkspaceAdminAccountID, old.ID))
				if err != nil {
					return errors.New("上游登记资料加密失败")
				}
				if _, err = tx.Exec(ctx, `UPDATE real_connections SET upstream_site_id=$2,upstream_platform=$3,upstream_key_id=$4,upstream_key=$5,provisioning_mode='existing' WHERE id=$1`, old.ID, next.UpstreamSiteID, next.UpstreamPlatform, next.UpstreamKeyID, stored); err != nil {
					return err
				}
			}
		}
		for _, dup := range next.duplicates {
			tag, err := tx.Exec(ctx, `DELETE FROM real_connections WHERE user_id=$1 AND workspace_admin_account_id=$2 AND id=$3 AND xmin::text=$4 AND upstream_site_id=$5 AND upstream_key_id=$6 AND admin_account_id=$7`, dup.UserID, dup.WorkspaceAdminAccountID, dup.ID, dup.version, old.UpstreamSiteID, old.UpstreamKeyID, old.AdminAccountID)
			if err != nil {
				return err
			}
			if tag.RowsAffected() != 1 {
				return errFollowStale
			}
			if err = updateFollowMappings(ctx, tx, dup, next); err != nil {
				return err
			}
		}
		if err = updateFollowMappings(ctx, tx, old, next); err != nil {
			return err
		}
	}
	for _, change := range changes {
		if err = s.logConnectionChange(ctx, tx, next, change, source, at); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}
