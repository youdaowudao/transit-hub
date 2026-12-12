package my_sites

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/jackc/pgx/v5"
	"reflect"
	"sort"
	"strings"
	"time"
	"transithub/backend/internal/modules/upstream"
	"transithub/backend/internal/shared/workspacescope"
)

const scopedLatestGroupsSQL = `
 WITH enriched AS (
 SELECT snapshots.*, COALESCE(sites.base_url,snapshots.site_id) AS site_key,
 COALESCE(NULLIF(snapshots.group_id,''),snapshots.group_name) AS group_key
 FROM group_rate_snapshots snapshots
 LEFT JOIN upstream_sites sites ON sites.user_id=snapshots.user_id AND sites.id=snapshots.site_id
 WHERE snapshots.user_id=$1 AND snapshots.admin_account_id=$2
 ), ranked AS (
 SELECT *, row_number() OVER (PARTITION BY user_id,site_key,group_key ORDER BY created_at DESC,id DESC) AS row_number FROM enriched
 ), latest AS (SELECT * FROM ranked WHERE row_number=1),
 refs AS (SELECT * FROM jsonb_to_recordset($3::jsonb) AS ref("siteId" text,"groupId" text,"groupName" text))
`

func (r *Repository) validateScopedOwnership(ctx context.Context, userID, workspaceID string, scope ScopedConnectionScope) error {
	if scope.SiteID != "" {
		var owned bool
		err := r.db.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM upstream_sites WHERE user_id=$1 AND admin_account_id=$2 AND id=$3) OR EXISTS(SELECT 1 FROM group_rate_snapshots WHERE user_id=$1 AND admin_account_id=$2 AND site_id=$3)`, userID, workspaceID, scope.SiteID).Scan(&owned)
		if err != nil {
			return err
		}
		if !owned {
			return scopedNotFound()
		}
		return nil
	}
	if len(scope.GroupRefs) == 0 {
		return nil
	}
	raw, err := json.Marshal(scope.GroupRefs)
	if err != nil {
		return err
	}
	var valid bool
	err = r.db.QueryRow(ctx, scopedLatestGroupsSQL+`
 SELECT NOT EXISTS(SELECT 1 FROM refs WHERE
 (SELECT count(*) FROM latest WHERE site_id=refs."siteId" AND
 ((latest.group_id<>'' AND refs."groupId"<>'' AND latest.group_id=refs."groupId") OR
 ((latest.group_id='' OR refs."groupId"='') AND latest.group_name=refs."groupName"))) <> 1)
 `, userID, workspaceID, raw).Scan(&valid)
	if err != nil {
		return err
	}
	if !valid {
		return scopedNotFound()
	}
	return nil
}

// ListScopedRealConnections includes saved missing/legacy records, while the
// runtime ListRealConnectionsForWorkspace keeps its original active filter.
func (r *Repository) ListScopedRealConnections(ctx context.Context, userID, workspaceID string, refs []ScopedGroupRef) ([]RealConnection, error) {
	scope := ScopedConnectionScope{GroupRefs: refs}
	if err := r.validateScopedOwnership(ctx, userID, workspaceID, scope); err != nil {
		return nil, err
	}
	if len(refs) == 0 {
		return []RealConnection{}, nil
	}
	raw, err := json.Marshal(refs)
	if err != nil {
		return nil, err
	}
	query := strings.Replace(listRealConnectionsSQL, "ORDER BY connection_row.created_at DESC", `
 AND EXISTS (SELECT 1 FROM jsonb_to_recordset($3::jsonb) AS ref("siteId" text,"groupId" text,"groupName" text)
 WHERE connection_row.upstream_site_id=ref."siteId" AND
 ((connection_row.upstream_group_id<>'' AND ref."groupId"<>'' AND connection_row.upstream_group_id=ref."groupId") OR
 ((connection_row.upstream_group_id='' OR ref."groupId"='') AND connection_row.upstream_group_name=ref."groupName")))
 ORDER BY connection_row.created_at DESC,connection_row.id`, 1)
	rows, err := r.db.Query(ctx, query, userID, workspaceID, raw)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make([]RealConnection, 0)
	for rows.Next() {
		conn, err := scanListedRealConnection(rows, r.box)
		if err != nil {
			return nil, err
		}
		result = append(result, *conn)
	}
	return result, rows.Err()
}

func (r *Repository) ReadScopedConnectionSnapshots(ctx context.Context, userID, workspaceID string, scope ScopedConnectionScope) ([]ScopedConnectionSnapshot, error) {
	rows, _, err := r.readScopedConnectionSnapshots(ctx, userID, workspaceID, scope, false)
	return rows, err
}

// ReadInventoryConnectionSnapshots uses the same single query with two
// additional non-secret columns. FOR UPDATE and the xmin comparison use the
// original snapshot shape, exactly as before.
func (r *Repository) ReadInventoryConnectionSnapshots(ctx context.Context, userID, workspaceID string, scope ScopedConnectionScope) ([]ScopedConnectionSnapshot, map[string]InventoryGroupBindingMetadata, error) {
	return r.readScopedConnectionSnapshots(ctx, userID, workspaceID, scope, true)
}

func (r *Repository) readScopedConnectionSnapshots(ctx context.Context, userID, workspaceID string, scope ScopedConnectionScope, withGroupMetadata bool) ([]ScopedConnectionSnapshot, map[string]InventoryGroupBindingMetadata, error) {
	if !scope.WorkspaceWide {
		if err := r.validateScopedOwnership(ctx, userID, workspaceID, scope); err != nil {
			return nil, nil, err
		}
	}
	raw, err := json.Marshal(scope.GroupRefs)
	if err != nil {
		return nil, nil, err
	}
	if scope.GroupRefs == nil {
		raw = []byte("[]")
	}
	columns := ""
	var sidecar map[string]InventoryGroupBindingMetadata
	if withGroupMetadata {
		columns = ",upstream_key_id,upstream_platform"
		sidecar = make(map[string]InventoryGroupBindingMetadata)
	}
	rows, err := r.db.Query(ctx, `
 SELECT id,user_id,workspace_admin_account_id,upstream_site_id,upstream_group_id,upstream_group_name,
 admin_account_id,admin_account_name,admin_platform,status,xmin::text`+columns+`
 FROM real_connections AS connection_row
 WHERE user_id=$1 AND workspace_admin_account_id=$2 AND
 ($5 OR ($3<>'' AND upstream_site_id=$3) OR ($3='' AND EXISTS(
 SELECT 1 FROM jsonb_to_recordset($4::jsonb) AS ref("siteId" text,"groupId" text,"groupName" text)
 WHERE upstream_site_id=ref."siteId" AND
 ((upstream_group_id<>'' AND ref."groupId"<>'' AND upstream_group_id=ref."groupId") OR
 ((upstream_group_id='' OR ref."groupId"='') AND upstream_group_name=ref."groupName")))))
 ORDER BY id`, userID, workspaceID, scope.SiteID, raw, scope.WorkspaceWide)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	result := make([]ScopedConnectionSnapshot, 0)
	for rows.Next() {
		var row ScopedConnectionSnapshot
		fields := []any{&row.ID, &row.UserID, &row.WorkspaceAdminAccountID, &row.UpstreamSiteID, &row.UpstreamGroupID, &row.UpstreamGroupName, &row.AdminAccountID, &row.AdminAccountName, &row.AdminPlatform, &row.Status, &row.Xmin}
		var metadata InventoryGroupBindingMetadata
		if withGroupMetadata {
			fields = append(fields, &metadata.UpstreamKeyID, &metadata.UpstreamPlatform)
		}
		if err := rows.Scan(fields...); err != nil {
			return nil, nil, err
		}
		if withGroupMetadata {
			sidecar[row.ID] = metadata
		}
		result = append(result, row)
	}
	return result, sidecar, rows.Err()
}

func (r *Repository) ValidateInventoryWorkspace(ctx context.Context, scope workspacescope.Scope, current bool) error {
	if current {
		if err := workspacescope.Resolve(ctx, r.db, scope); err != nil {
			return err
		}
	}
	var created time.Time
	var platform string
	err := r.db.QueryRow(ctx, `SELECT created_at,platform FROM admin_accounts WHERE user_id=$1 AND id=$2`, scope.UserID, scope.AdminAccountID).Scan(&created, &platform)
	if errors.Is(err, pgx.ErrNoRows) {
		return workspacescope.ErrChanged
	}
	if err != nil {
		return err
	}
	if created.Format(time.RFC3339Nano) != scope.CreatedAt {
		return workspacescope.ErrChanged
	}
	if platform != "sub2api" {
		return scopedInvalid("只支持核对 Sub2API 主站账号；本次未读取或修改账号状态")
	}
	return nil
}

func (r *Repository) ApplyScopedConnectionStatuses(ctx context.Context, snapshots []ScopedConnectionSnapshot, determined map[string]string) (ScopedStatusApplyResult, error) {
	return r.applyScopedConnectionStatuses(ctx, snapshots, determined, nil, false, nil)
}

func (r *Repository) ApplyInventoryConnectionStatuses(ctx context.Context, scope workspacescope.Scope, current bool, snapshots []ScopedConnectionSnapshot, determined map[string]string) (ScopedStatusApplyResult, error) {
	return r.applyScopedConnectionStatuses(ctx, snapshots, determined, &scope, current, nil)
}

// CaptureCleanupWorkspace is only called when an explicit scoped check has
// obtained fresh deletion evidence; the save/cleanup transactions check this
// same birth identity before permitting any delete.
func (r *Repository) CaptureCleanupWorkspace(ctx context.Context, user, workspace string) (workspacescope.Scope, error) {
	var created time.Time
	var platform string
	err := r.db.QueryRow(ctx, `SELECT a.created_at,a.platform FROM users u JOIN admin_accounts a
	  ON a.id=u.current_admin_account_id AND a.user_id=u.id WHERE u.id=$1 AND a.id=$2`, user, workspace).Scan(&created, &platform)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && platform != string(upstream.PlatformSub2API)) {
		return workspacescope.Scope{}, workspacescope.ErrChanged
	}
	if err != nil {
		return workspacescope.Scope{}, err
	}
	return workspacescope.Scope{UserID: user, AdminAccountID: workspace, CreatedAt: created.Format(time.RFC3339Nano)}, nil
}

func (r *Repository) ApplyConfirmedMissingStatuses(ctx context.Context, evidence confirmedMissingEvidence, snapshots []ScopedConnectionSnapshot, determined map[string]string) (ScopedStatusApplyResult, error) {
	return r.applyScopedConnectionStatuses(ctx, snapshots, determined, &evidence.scope, evidence.current, &evidence)
}

func (r *Repository) applyScopedConnectionStatuses(ctx context.Context, snapshots []ScopedConnectionSnapshot, determined map[string]string, scope *workspacescope.Scope, current bool, evidence *confirmedMissingEvidence) (ScopedStatusApplyResult, error) {
	result := ScopedStatusApplyResult{ConfirmedConnectionIDs: make([]string, 0), ChangedConnectionIDs: make([]string, 0)}
	if len(determined) == 0 {
		return result, nil
	}
	ordered := append([]ScopedConnectionSnapshot{}, snapshots...)
	sort.Slice(ordered, func(i, j int) bool { return ordered[i].ID < ordered[j].ID })
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return result, &ScopedStorageError{Cause: err}
	}
	defer func() {
		rollbackCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		defer cancel()
		_ = tx.Rollback(rollbackCtx)
	}()
	if scope != nil {
		if err = workspacescope.Lock(ctx, tx, *scope, current); err != nil {
			return result, &ScopedStorageError{Cause: err}
		}
	}
	if evidence != nil {
		// Deletion evidence is bound to the verified main login. Lock the
		// existing state in the same order as checked unlink and imports.
		state, stateErr := scanState(tx.QueryRow(ctx, `SELECT user_id,admin_account_id,base_url,email,session,mappings,own_groups FROM my_site_states WHERE user_id=$1 AND admin_account_id=$2 FOR UPDATE`, scope.UserID, scope.AdminAccountID), r.box)
		if stateErr != nil {
			return result, &ScopedStorageError{Cause: stateErr}
		}
		if state == nil || !reflect.DeepEqual(state.Session, evidence.mainSession) {
			return result, &ScopedStorageError{Cause: workspacescope.ErrChanged}
		}
	}
	for _, snapshot := range ordered {
		status, known := determined[snapshot.ID]
		if !known {
			continue
		}
		if status != ConnectionStatusActive && status != ConnectionStatusMissing {
			return ScopedStatusApplyResult{}, &ScopedStorageError{Cause: fmt.Errorf("invalid scoped connection status")}
		}
		if evidence != nil && (snapshot.UserID != scope.UserID || snapshot.WorkspaceAdminAccountID != scope.AdminAccountID ||
			(status == ConnectionStatusMissing && !evidence.covers(snapshot))) {
			return ScopedStatusApplyResult{}, &ScopedStorageError{Cause: workspacescope.ErrChanged}
		}
		var current ScopedConnectionSnapshot
		err = tx.QueryRow(ctx, `SELECT id,user_id,workspace_admin_account_id,upstream_site_id,upstream_group_id,upstream_group_name,admin_account_id,admin_account_name,admin_platform,status,xmin::text FROM real_connections WHERE id=$1 AND user_id=$2 AND workspace_admin_account_id=$3 FOR UPDATE`, snapshot.ID, snapshot.UserID, snapshot.WorkspaceAdminAccountID).Scan(&current.ID, &current.UserID, &current.WorkspaceAdminAccountID, &current.UpstreamSiteID, &current.UpstreamGroupID, &current.UpstreamGroupName, &current.AdminAccountID, &current.AdminAccountName, &current.AdminPlatform, &current.Status, &current.Xmin)
		if errors.Is(err, pgx.ErrNoRows) {
			result.ChangedConnectionIDs = append(result.ChangedConnectionIDs, snapshot.ID)
			continue
		}
		if err != nil {
			return ScopedStatusApplyResult{ChangedConnectionIDs: result.ChangedConnectionIDs}, &ScopedStorageError{Cause: err}
		}
		if current != snapshot {
			result.ChangedConnectionIDs = append(result.ChangedConnectionIDs, snapshot.ID)
			continue
		}
		const updateStatusSQL = `UPDATE real_connections SET status=$11 WHERE id=$1 AND user_id=$2 AND workspace_admin_account_id=$3 AND upstream_site_id=$4 AND upstream_group_id=$5 AND upstream_group_name=$6 AND admin_account_id=$7 AND admin_platform=$8 AND status=$9 AND xmin::text=$10`
		args := []any{snapshot.ID, snapshot.UserID, snapshot.WorkspaceAdminAccountID, snapshot.UpstreamSiteID, snapshot.UpstreamGroupID, snapshot.UpstreamGroupName, snapshot.AdminAccountID, snapshot.AdminPlatform, snapshot.Status, snapshot.Xmin, status}
		if evidence != nil && status == ConnectionStatusMissing {
			var version string
			err = tx.QueryRow(ctx, updateStatusSQL+" RETURNING xmin::text", args...).Scan(&version)
			if errors.Is(err, pgx.ErrNoRows) {
				result.ChangedConnectionIDs = append(result.ChangedConnectionIDs, snapshot.ID)
				continue
			}
			if err != nil {
				return ScopedStatusApplyResult{ChangedConnectionIDs: result.ChangedConnectionIDs}, &ScopedStorageError{Cause: err}
			}
			confirmed := snapshot
			confirmed.Status, confirmed.Xmin = status, version
			result.ConfirmedMissingSnapshots = append(result.ConfirmedMissingSnapshots, confirmed)
		} else {
			tag, updateErr := tx.Exec(ctx, updateStatusSQL, args...)
			if updateErr != nil {
				return ScopedStatusApplyResult{ChangedConnectionIDs: result.ChangedConnectionIDs}, &ScopedStorageError{Cause: updateErr}
			}
			if tag.RowsAffected() != 1 {
				result.ChangedConnectionIDs = append(result.ChangedConnectionIDs, snapshot.ID)
				continue
			}
		}
		result.ConfirmedConnectionIDs = append(result.ConfirmedConnectionIDs, snapshot.ID)
	}
	if err := ctx.Err(); err != nil {
		return ScopedStatusApplyResult{ChangedConnectionIDs: result.ChangedConnectionIDs}, &ScopedStorageError{Cause: err}
	}
	if err := tx.Commit(ctx); err != nil {
		return ScopedStatusApplyResult{ChangedConnectionIDs: result.ChangedConnectionIDs}, &ScopedStorageError{Uncertain: !errors.Is(err, pgx.ErrTxCommitRollback), Cause: err}
	}
	return result, nil
}
