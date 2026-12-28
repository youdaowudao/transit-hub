package my_sites

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"transithub/backend/internal/shared/secretbox"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"transithub/backend/internal/modules/upstream"
)

// StateMutation mutates the locked latest my_site_states row before it is saved in the same transaction.
type StateMutation func(*State) error

type Repository struct {
	db  *pgxpool.Pool
	box *secretbox.Box
}

func NewRepository(db *pgxpool.Pool, boxes ...*secretbox.Box) *Repository {
	return &Repository{db: db, box: secretbox.Optional(boxes)}
}

func (*Repository) realConnectionSiteNamesProvided() {}

func (r *Repository) EnsureSchema(ctx context.Context) error {
	_, err := r.db.Exec(ctx, `
		CREATE TABLE IF NOT EXISTS my_site_states (
			user_id text NOT NULL,
			admin_account_id text NOT NULL DEFAULT '',
			base_url text NOT NULL,
			email text NOT NULL,
			session jsonb NOT NULL,
			mappings jsonb NOT NULL DEFAULT '[]'::jsonb,
			own_groups jsonb NOT NULL DEFAULT '[]'::jsonb,
			updated_at timestamptz NOT NULL DEFAULT now()
		)
	`)
	if err != nil {
		return err
	}
	_, err = r.db.Exec(ctx, `ALTER TABLE my_site_states ADD COLUMN IF NOT EXISTS own_groups jsonb NOT NULL DEFAULT '[]'::jsonb`)
	if err != nil {
		return err
	}
	statements := []string{
		`ALTER TABLE my_site_states ADD COLUMN IF NOT EXISTS admin_account_id text NOT NULL DEFAULT ''`,
		`ALTER TABLE my_site_states DROP CONSTRAINT IF EXISTS my_site_states_pkey`,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_my_site_states_workspace ON my_site_states (user_id, admin_account_id)`,
	}
	for _, statement := range statements {
		if _, err := r.db.Exec(ctx, statement); err != nil {
			return err
		}
	}

	// real_connections 表存储真实对接的绑定记录：上游 key + admin 账号 + 自有分组关联。
	// 注意两个不同的 admin account 字段：
	//   - workspace_admin_account_id: TransitHub 工作区归属（对应 admin_accounts 表），
	//     用于 workspace 数据隔离，语义同其他业务表的 admin_account_id 列。
	//   - admin_account_id: 上游平台的 admin 转发账号 ID，是真实对接的业务字段。
	_, err = r.db.Exec(ctx, `
		CREATE TABLE IF NOT EXISTS real_connections (
			id text PRIMARY KEY,
			user_id text NOT NULL,
			workspace_admin_account_id text NOT NULL DEFAULT '',
			upstream_site_id text NOT NULL,
			upstream_group_id text NOT NULL,
			upstream_group_name text NOT NULL,
			upstream_key_id text NOT NULL,
			upstream_key text NOT NULL,
			admin_account_id text NOT NULL,
			admin_account_name text NOT NULL,
			own_group_ids jsonb NOT NULL DEFAULT '[]'::jsonb,
			group_type text NOT NULL,
			created_at timestamptz NOT NULL DEFAULT now()
		)
	`)
	if err != nil {
		return err
	}
	statements = []string{
		`ALTER TABLE real_connections ADD COLUMN IF NOT EXISTS workspace_admin_account_id text NOT NULL DEFAULT ''`,
		`ALTER TABLE real_connections ADD COLUMN IF NOT EXISTS own_group_names jsonb NOT NULL DEFAULT '[]'::jsonb`,
		`ALTER TABLE real_connections ADD COLUMN IF NOT EXISTS provisioning_mode text NOT NULL DEFAULT 'legacy'`,
		`ALTER TABLE real_connections ADD COLUMN IF NOT EXISTS status text NOT NULL DEFAULT 'active'`,
		`ALTER TABLE real_connections ADD COLUMN IF NOT EXISTS upstream_platform text NOT NULL DEFAULT ''`,
		`ALTER TABLE real_connections ADD COLUMN IF NOT EXISTS admin_platform text NOT NULL DEFAULT ''`,
		`ALTER TABLE real_connections ADD COLUMN IF NOT EXISTS pricing_mapping_enabled boolean NOT NULL DEFAULT true`,
		`ALTER TABLE real_connections ADD COLUMN IF NOT EXISTS operation_id text NOT NULL DEFAULT ''`,
		`CREATE INDEX IF NOT EXISTS idx_real_connections_workspace_group_id ON real_connections (user_id, workspace_admin_account_id, upstream_site_id, upstream_group_id)`,
		`CREATE INDEX IF NOT EXISTS idx_real_connections_workspace_group_name ON real_connections (user_id, workspace_admin_account_id, upstream_site_id, upstream_group_name)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_real_connections_operation ON real_connections (user_id, workspace_admin_account_id, operation_id) WHERE operation_id <> ''`,
	}
	for _, statement := range statements {
		if _, err := r.db.Exec(ctx, statement); err != nil {
			return err
		}
	}
	return r.ensureFollowSchema(ctx)
}

func (r *Repository) Get(ctx context.Context, userID string, adminAccountID string) (*State, error) {
	return scanState(r.db.QueryRow(ctx, `SELECT user_id, admin_account_id, base_url, email, session, mappings, own_groups FROM my_site_states WHERE user_id = $1 AND admin_account_id = $2`, userID, adminAccountID), r.box)
}

type stateScanner interface {
	Scan(dest ...any) error
}

func scanState(row stateScanner, boxes ...*secretbox.Box) (*State, error) {
	var state State
	var sessionJSON []byte
	var mappingsJSON []byte
	var ownGroupsJSON []byte
	if err := row.Scan(&state.UserID, &state.AdminAccountID, &state.BaseURL, &state.Email, &sessionJSON, &mappingsJSON, &ownGroupsJSON); err != nil {
		if err == pgx.ErrNoRows {
			return nil, nil
		}
		return nil, err
	}
	sessionJSON, err := secretbox.Optional(boxes).OpenJSON(sessionJSON, secretbox.AAD("my_site_states.session", state.UserID, state.AdminAccountID))
	if err != nil {
		return nil, secretbox.At("my_site_states.session", state.UserID, state.AdminAccountID, "", err)
	}
	if err := json.Unmarshal(sessionJSON, &state.Session); err != nil {
		return nil, err
	}
	if err := json.Unmarshal(mappingsJSON, &state.Mappings); err != nil {
		return nil, err
	}
	if err := json.Unmarshal(ownGroupsJSON, &state.OwnGroups); err != nil {
		return nil, err
	}
	return &state, nil
}

func marshalStateJSON(state State, boxes ...*secretbox.Box) (sessionJSON, mappingsJSON, ownGroupsJSON []byte, err error) {
	sessionJSON, err = json.Marshal(state.Session)
	if err != nil {
		return nil, nil, nil, err
	}
	sessionJSON, err = secretbox.Optional(boxes).SealJSON(sessionJSON, secretbox.AAD("my_site_states.session", state.UserID, state.AdminAccountID))
	if err != nil {
		return nil, nil, nil, secretbox.At("my_site_states.session", state.UserID, state.AdminAccountID, "", err)
	}
	mappingsJSON, err = json.Marshal(state.Mappings)
	if err != nil {
		return nil, nil, nil, err
	}
	ownGroupsJSON, err = json.Marshal(state.OwnGroups)
	if err != nil {
		return nil, nil, nil, err
	}
	return sessionJSON, mappingsJSON, ownGroupsJSON, nil
}

func (r *Repository) Save(ctx context.Context, state State) error {
	sessionJSON, mappingsJSON, ownGroupsJSON, err := marshalStateJSON(state, r.box)
	if err != nil {
		return err
	}
	_, err = r.db.Exec(ctx, `
		INSERT INTO my_site_states (user_id, admin_account_id, base_url, email, session, mappings, own_groups, updated_at)
		VALUES ($1, $2, $3, $4, $5::jsonb, $6::jsonb, $7::jsonb, now())
		ON CONFLICT (user_id, admin_account_id) DO UPDATE SET
			base_url = EXCLUDED.base_url,
			email = EXCLUDED.email,
			session = EXCLUDED.session,
			mappings = EXCLUDED.mappings,
			own_groups = EXCLUDED.own_groups,
			updated_at = EXCLUDED.updated_at
	`, state.UserID, state.AdminAccountID, state.BaseURL, state.Email, string(sessionJSON), string(mappingsJSON), string(ownGroupsJSON))
	return err
}

func (r *Repository) SaveSession(ctx context.Context, state State) error {
	sessionJSON, _, _, err := marshalStateJSON(state, r.box)
	if err != nil {
		return err
	}
	_, err = r.db.Exec(ctx, `
		INSERT INTO my_site_states (user_id,admin_account_id,base_url,email,session,mappings,own_groups,updated_at)
		VALUES ($1,$2,$3,$4,$5::jsonb,'[]'::jsonb,'[]'::jsonb,now())
		ON CONFLICT (user_id,admin_account_id) DO UPDATE SET base_url=EXCLUDED.base_url,email=EXCLUDED.email,session=EXCLUDED.session,updated_at=EXCLUDED.updated_at
	`, state.UserID, state.AdminAccountID, state.BaseURL, state.Email, string(sessionJSON))
	return err
}

func mappingSiteIDs(mappings []GroupMapping) map[string]bool {
	ids := make(map[string]bool)
	for _, mapping := range mappings {
		if mapping.PrimaryUpstreamSiteID != "" {
			ids[mapping.PrimaryUpstreamSiteID] = true
		}
		for _, target := range mapping.UpstreamTargets {
			if target.SiteID != "" {
				ids[target.SiteID] = true
			}
		}
	}
	return ids
}

func validateNewMappingSites(ctx context.Context, tx pgx.Tx, user, workspace string, original map[string]bool, mappings []GroupMapping) error {
	var added []string
	for id := range mappingSiteIDs(mappings) {
		if !original[id] {
			added = append(added, id)
		}
	}
	if len(added) == 0 {
		return nil
	}
	var count int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM upstream_sites WHERE user_id=$1 AND admin_account_id=$2 AND id=ANY($3::text[])`, user, workspace, added).Scan(&count); err != nil {
		return err
	}
	if count != len(added) {
		return mappingConflict("部分上游站点已删除或不属于当前工作区，本次没有保存调价配置，请重新加载")
	}
	return nil
}

// MutateState locks one workspace row and saves the caller's mutation in the same transaction.
// Network calls must happen before this method so the lock is held only for the local JSON merge/write.
func (r *Repository) MutateState(ctx context.Context, userID string, adminAccountID string, mutate StateMutation) (*State, error) {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback(ctx)
		}
	}()

	state, err := scanState(tx.QueryRow(ctx, `SELECT user_id, admin_account_id, base_url, email, session, mappings, own_groups FROM my_site_states WHERE user_id = $1 AND admin_account_id = $2 FOR UPDATE`, userID, adminAccountID), r.box)
	if err != nil {
		return nil, err
	}
	if state == nil {
		return nil, nil
	}
	originalSites := mappingSiteIDs(state.Mappings)
	if err := mutate(state); err != nil {
		return nil, err
	}
	if err := validateNewMappingSites(ctx, tx, userID, adminAccountID, originalSites, state.Mappings); err != nil {
		return nil, err
	}
	sessionJSON, mappingsJSON, ownGroupsJSON, err := marshalStateJSON(*state, r.box)
	if err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `
		UPDATE my_site_states
		SET base_url = $3,
			email = $4,
			session = $5::jsonb,
			mappings = $6::jsonb,
			own_groups = $7::jsonb,
			updated_at = now()
		WHERE user_id = $1 AND admin_account_id = $2
	`, state.UserID, state.AdminAccountID, state.BaseURL, state.Email, string(sessionJSON), string(mappingsJSON), string(ownGroupsJSON)); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	committed = true
	return state, nil
}

// SaveRealConnection 持久化一条真实对接绑定记录。
func (r *Repository) SaveRealConnection(ctx context.Context, conn RealConnection) error {
	key := conn.UpstreamKey
	if key != "" {
		var err error
		key, err = r.box.Seal([]byte(key), secretbox.AAD("real_connections.upstream_key", conn.UserID, conn.WorkspaceAdminAccountID, conn.ID))
		if err != nil {
			return secretbox.At("real_connections.upstream_key", conn.UserID, conn.WorkspaceAdminAccountID, conn.ID, err)
		}
	}
	ownGroupIDsJSON, err := json.Marshal(conn.OwnGroupIDs)
	if err != nil {
		return err
	}
	ownGroupNamesJSON, err := json.Marshal(conn.OwnGroupNames)
	if err != nil {
		return err
	}
	_, err = r.db.Exec(ctx, `
		INSERT INTO real_connections (
			id, user_id, workspace_admin_account_id, upstream_site_id, upstream_group_id,
			upstream_group_name, upstream_key_id, upstream_key, admin_account_id,
			admin_account_name, own_group_ids, own_group_names, group_type, provisioning_mode,
			status, upstream_platform, admin_platform, pricing_mapping_enabled, operation_id, created_at
		)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11::jsonb, $12::jsonb, $13, $14, $15, $16, $17, $18, $19, $20)
	`, conn.ID, conn.UserID, conn.WorkspaceAdminAccountID, conn.UpstreamSiteID, conn.UpstreamGroupID, conn.UpstreamGroupName,
		conn.UpstreamKeyID, key, conn.AdminAccountID, conn.AdminAccountName,
		string(ownGroupIDsJSON), string(ownGroupNamesJSON), conn.GroupType, conn.ProvisioningMode,
		conn.Status, conn.UpstreamPlatform, conn.AdminPlatform, conn.PricingMappingEnabled, conn.OperationID, conn.CreatedAt)
	return err
}

// SaveRealConnectionWithPricingMapping writes the connection and its optional
// pricing source in one transaction. Remote resources are created before this
// call; only a confirmed not-committed error permits remote compensation.
func (r *Repository) SaveRealConnectionWithPricingMapping(ctx context.Context, conn RealConnection) error {
	return saveRealConnectionWithPricingMapping(ctx, conn, r.db.Begin, r.box)
}

func saveRealConnectionWithPricingMapping(ctx context.Context, conn RealConnection, begin func(context.Context) (pgx.Tx, error), boxes ...*secretbox.Box) error {
	tx, err := begin(ctx)
	if err != nil {
		return &ConnectionCommitError{Outcome: CommitConfirmedNotCommitted, Cause: err}
	}
	return saveRealConnectionWithPricingMappingTx(ctx, tx, conn, boxes...)
}

func saveRealConnectionWithPricingMappingTx(ctx context.Context, tx pgx.Tx, conn RealConnection, boxes ...*secretbox.Box) error {
	return commitPricingConnection(ctx, tx, &conn, boxes...)
}

// An import must return the stable binding ID if the scheduler won the race.
func (r *Repository) saveImport(ctx context.Context, conn *RealConnection) error {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return &ConnectionCommitError{Outcome: CommitConfirmedNotCommitted, Cause: err}
	}
	return commitPricingConnection(ctx, tx, conn, r.box)
}

func commitPricingConnection(ctx context.Context, tx pgx.Tx, input *RealConnection, boxes ...*secretbox.Box) error {
	conn := *input
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback(ctx)
		}
	}()
	adopted := false
	if conn.PricingMappingEnabled || conn.AdminPlatform == string(upstream.PlatformSub2API) {
		// Take the same account lock as the scheduler before locking mappings.
		// The next statement must use a fresh READ COMMITTED snapshot after the wait.
		query := `SELECT user_id, admin_account_id, base_url, email, session, mappings, own_groups FROM my_site_states s`
		args := []any{conn.UserID, conn.WorkspaceAdminAccountID}
		if conn.AdminPlatform == string(upstream.PlatformSub2API) && conn.AdminAccountID != "" {
			query += " CROSS JOIN pg_advisory_xact_lock(hashtext($2),hashtext($3))"
			args = append(args, conn.AdminAccountID)
		}
		query += " WHERE user_id=$1 AND admin_account_id=$2 FOR UPDATE OF s"
		state, err := scanState(tx.QueryRow(ctx, query, args...), boxes...)
		if err != nil {
			return &ConnectionCommitError{Outcome: CommitConfirmedNotCommitted, Cause: err}
		}
		if state == nil {
			return &ConnectionCommitError{Outcome: CommitConfirmedNotCommitted, Cause: fmt.Errorf("save real connection: workspace state not found")}
		}
		if conn.AdminPlatform == string(upstream.PlatformSub2API) && (conn.UpstreamGroupID != "" || conn.AdminAccountID != "") {
			// The account owns the registration. A site, group or Key may be
			// shared. New remote accounts can race the automatic registrar.
			var exists bool
			err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM real_connections
 WHERE user_id=$1 AND workspace_admin_account_id=$2 AND admin_account_id=$3 AND admin_platform IN ('','sub2api')
 AND ($4::boolean OR (status IN ('active','') AND (upstream_site_id=$5 AND upstream_group_id=$6 OR EXISTS (
    SELECT 1 FROM real_connection_changes c WHERE c.user_id=$1 AND c.workspace_admin_account_id=$2
    AND c.admin_account_id=$3 AND c.connection_id=real_connections.id AND c.kind='auto_registered')))))`,
				conn.UserID, conn.WorkspaceAdminAccountID, conn.AdminAccountID, conn.ProvisioningMode == ProvisioningModeManagedKey || conn.ProvisioningMode == ProvisioningModeExisting, conn.UpstreamSiteID, conn.UpstreamGroupID).Scan(&exists)
			if err != nil {
				return &ConnectionCommitError{Outcome: CommitConfirmedNotCommitted, Cause: err}
			}
			if exists {
				if conn.AdminAccountID == "" || conn.UpstreamKeyID == "" || conn.UpstreamGroupID == "" || conn.UpstreamPlatform == "" {
					return &ConnectionCommitError{Outcome: CommitConfirmedNotCommitted, Cause: requestError(ErrorConnectionExists)}
				}
				if err := takeOverRegistration(ctx, tx, &conn); err != nil {
					return &ConnectionCommitError{Outcome: CommitConfirmedNotCommitted, Cause: err}
				}
				adopted = true
			}
		}
		if conn.PricingMappingEnabled {
			addMappingTargetForOwnGroups(state, conn.OwnGroupNames, UpstreamGroupRef{SiteID: conn.UpstreamSiteID, GroupName: conn.UpstreamGroupName})
			if err := updateStateInTx(ctx, tx, *state, boxes...); err != nil {
				return &ConnectionCommitError{Outcome: CommitConfirmedNotCommitted, Cause: err}
			}
		}
	}

	if !adopted {
		if err := insertRealConnection(ctx, tx, conn, boxes...); err != nil {
			return &ConnectionCommitError{Outcome: CommitConfirmedNotCommitted, Cause: err}
		}
	}
	if err := tx.Commit(ctx); err != nil {
		outcome := CommitUncertain
		if errors.Is(err, pgx.ErrTxCommitRollback) {
			outcome = CommitConfirmedNotCommitted
		}
		return &ConnectionCommitError{Outcome: outcome, Cause: err}
	}
	committed = true
	*input = conn
	return nil
}

// A transaction waiting behind a scheduler must check references in a
// subsequent READ COMMITTED statement. Never keep a DB lock during HTTP.
func (r *Repository) importReferenced(ctx context.Context, user, workspace, accountID, siteID, keyID string) (bool, error) {
	if user == "" || workspace == "" || siteID == "" {
		return false, requestError(ErrorRequest)
	}
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	if err = followAccountLock(ctx, tx, RealConnection{WorkspaceAdminAccountID: workspace, AdminAccountID: accountID}); err != nil {
		return false, err
	}
	var used bool
	err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM real_connections WHERE user_id=$1 AND workspace_admin_account_id=$2
 AND (($3<>'' AND admin_account_id=$3) OR ($5<>'' AND upstream_site_id=$4 AND upstream_key_id=$5)))`,
		user, workspace, accountID, siteID, keyID).Scan(&used)
	return used, err
}

// The caller holds the workspace state and account locks. Keep the binding,
// encrypted value, verification timestamps and history in place. A previously
// managed import (even if switched back to existing) is never a new winner.
func takeOverRegistration(ctx context.Context, tx pgx.Tx, conn *RealConnection) error {
	var created time.Time
	err := tx.QueryRow(ctx, `UPDATE real_connections r SET
 admin_account_name=$8,own_group_ids=$9::jsonb,own_group_names=$10::jsonb,group_type=$11,
 provisioning_mode=$12,upstream_platform=$13,admin_platform=$14,pricing_mapping_enabled=$15,
 operation_id=$7,upstream_group_name=$16,upstream_group_id=$6
 WHERE user_id=$1 AND workspace_admin_account_id=$2 AND admin_account_id=$3 AND admin_platform IN ('','sub2api')
 AND upstream_site_id=$4 AND upstream_key_id=$5 AND status IN ('active','') AND provisioning_mode='existing'
 AND operation_id='' AND upstream_platform IN ('',$13) AND upstream_state<>'key_deleted'
 AND EXISTS(SELECT 1 FROM real_connection_changes ch WHERE ch.user_id=$1 AND ch.workspace_admin_account_id=$2
 AND ch.connection_id=r.id AND ch.admin_account_id=$3 AND ch.kind='auto_registered')
 AND NOT EXISTS(SELECT 1 FROM real_connections other WHERE other.user_id=$1 AND other.workspace_admin_account_id=$2
 AND other.id<>r.id AND other.admin_platform IN ('','sub2api') AND other.admin_account_id=$3)
 RETURNING id,created_at`, conn.UserID, conn.WorkspaceAdminAccountID, conn.AdminAccountID, conn.UpstreamSiteID, conn.UpstreamKeyID, conn.UpstreamGroupID, conn.OperationID, conn.AdminAccountName, conn.OwnGroupIDs, conn.OwnGroupNames, conn.GroupType, conn.ProvisioningMode, conn.UpstreamPlatform, conn.AdminPlatform, conn.PricingMappingEnabled, conn.UpstreamGroupName).Scan(&conn.ID, &created)
	if errors.Is(err, pgx.ErrNoRows) {
		return requestError(ErrorConnectionExists)
	}
	if err == nil {
		conn.CreatedAt = created.UTC().Format(time.RFC3339Nano)
	}
	return err
}

func insertRealConnection(ctx context.Context, tx pgx.Tx, conn RealConnection, boxes ...*secretbox.Box) error {
	key := conn.UpstreamKey
	if key != "" {
		var err error
		key, err = secretbox.Optional(boxes).Seal([]byte(key), secretbox.AAD("real_connections.upstream_key", conn.UserID, conn.WorkspaceAdminAccountID, conn.ID))
		if err != nil {
			return secretbox.At("real_connections.upstream_key", conn.UserID, conn.WorkspaceAdminAccountID, conn.ID, err)
		}
	}
	ownGroupIDsJSON, err := json.Marshal(conn.OwnGroupIDs)
	if err != nil {
		return err
	}
	ownGroupNamesJSON, err := json.Marshal(conn.OwnGroupNames)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO real_connections (
			id, user_id, workspace_admin_account_id, upstream_site_id, upstream_group_id,
			upstream_group_name, upstream_key_id, upstream_key, admin_account_id,
			admin_account_name, own_group_ids, own_group_names, group_type, provisioning_mode,
			status, upstream_platform, admin_platform, pricing_mapping_enabled, operation_id, created_at
		)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11::jsonb, $12::jsonb, $13, $14, $15, $16, $17, $18, $19, $20)
	`, conn.ID, conn.UserID, conn.WorkspaceAdminAccountID, conn.UpstreamSiteID, conn.UpstreamGroupID, conn.UpstreamGroupName,
		conn.UpstreamKeyID, key, conn.AdminAccountID, conn.AdminAccountName,
		string(ownGroupIDsJSON), string(ownGroupNamesJSON), conn.GroupType, conn.ProvisioningMode,
		conn.Status, conn.UpstreamPlatform, conn.AdminPlatform, conn.PricingMappingEnabled, conn.OperationID, conn.CreatedAt)
	return err
}

func updateStateInTx(ctx context.Context, tx pgx.Tx, state State, boxes ...*secretbox.Box) error {
	sessionJSON, mappingsJSON, ownGroupsJSON, err := marshalStateJSON(state, boxes...)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `
		UPDATE my_site_states
		SET base_url = $3, email = $4, session = $5::jsonb, mappings = $6::jsonb,
			own_groups = $7::jsonb, updated_at = now()
		WHERE user_id = $1 AND admin_account_id = $2
	`, state.UserID, state.AdminAccountID, state.BaseURL, state.Email, string(sessionJSON), string(mappingsJSON), string(ownGroupsJSON))
	return err
}

func addMappingTargetForOwnGroups(state *State, ownGroupNames []string, target UpstreamGroupRef) {
	if state == nil {
		return
	}
	wanted := make(map[string]struct{}, len(ownGroupNames))
	for _, name := range ownGroupNames {
		if name != "" {
			wanted[name] = struct{}{}
		}
	}
	for i := range state.Mappings {
		delete(wanted, state.Mappings[i].OwnGroup)
		if state.Mappings[i].OwnGroup != "" && containsString(ownGroupNames, state.Mappings[i].OwnGroup) && !hasUpstreamTarget(state.Mappings[i].UpstreamTargets, target) {
			state.Mappings[i].UpstreamTargets = append(state.Mappings[i].UpstreamTargets, target)
		}
	}
	for name := range wanted {
		state.Mappings = append(state.Mappings, GroupMapping{OwnGroup: name, UpstreamTargets: []UpstreamGroupRef{target}})
	}
}

func removeMappingTargetForOwnGroups(state *State, ownGroupNames []string, target UpstreamGroupRef) {
	if state == nil {
		return
	}
	wanted := make(map[string]struct{}, len(ownGroupNames))
	for _, name := range ownGroupNames {
		wanted[name] = struct{}{}
	}
	for i := range state.Mappings {
		if _, ok := wanted[state.Mappings[i].OwnGroup]; !ok {
			continue
		}
		filtered := state.Mappings[i].UpstreamTargets[:0]
		for _, existing := range state.Mappings[i].UpstreamTargets {
			if existing.SiteID != target.SiteID || existing.GroupName != target.GroupName {
				filtered = append(filtered, existing)
			}
		}
		state.Mappings[i].UpstreamTargets = filtered
	}
}

// A removed connection may be the last reference to its primary source.
// Do not let the old primary become a valid source again after the row vanishes.
// Keep the strategy and unrelated targets unchanged.
func removeDisconnectedMappingTargetForOwnGroups(state *State, ownGroupNames []string, target UpstreamGroupRef, confirmedMissing bool) {
	if state == nil {
		return
	}
	removeMappingTargetForOwnGroups(state, ownGroupNames, target)
	for i := range state.Mappings {
		mapping := &state.Mappings[i]
		if !containsString(ownGroupNames, mapping.OwnGroup) || mapping.PrimaryUpstreamSiteID != target.SiteID || mapping.PrimaryUpstreamGroupName != target.GroupName {
			continue
		}
		mapping.PrimaryUpstreamSiteID = ""
		mapping.PrimaryUpstreamGroupName = ""
		if mapping.AutoPricingSource == "" || mapping.AutoPricingSource == "primary_upstream" {
			if confirmedMissing && mapping.EnableAutoPricing {
				// The original source was removed before a new price run. Preserve an
				// accurate stop reason even if no previous missing-account run existed.
				mapping.LastAutoPricingRun = &AutoPricingRunStatus{Status: "skipped", Reason: "main_account_missing", Trigger: "connection_cleanup", RanAt: time.Now()}
			}
			mapping.EnableAutoPricing = false
		}
	}
}

func containsString(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

type realConnectionScanner interface {
	Scan(dest ...any) error
}

func scanRealConnection(row realConnectionScanner, boxes ...*secretbox.Box) (*RealConnection, error) {
	return scanRealConnectionColumns(row, false, boxes...)
}

func scanListedRealConnection(row realConnectionScanner, boxes ...*secretbox.Box) (*RealConnection, error) {
	return scanRealConnectionColumns(row, true, boxes...)
}

func scanRealConnectionColumns(row realConnectionScanner, includeSiteName bool, boxes ...*secretbox.Box) (*RealConnection, error) {
	var conn RealConnection
	var ownGroupIDsJSON []byte
	var ownGroupNamesJSON []byte
	var createdAt time.Time
	destinations := []any{
		&conn.ID, &conn.UserID, &conn.WorkspaceAdminAccountID, &conn.UpstreamSiteID,
		&conn.UpstreamGroupID, &conn.UpstreamGroupName, &conn.UpstreamKeyID,
		&conn.UpstreamKey, &conn.AdminAccountID, &conn.AdminAccountName,
		&ownGroupIDsJSON, &ownGroupNamesJSON, &conn.GroupType, &conn.ProvisioningMode,
		&conn.Status, &conn.UpstreamPlatform, &conn.AdminPlatform,
		&conn.PricingMappingEnabled, &conn.OperationID, &createdAt,
	}
	if includeSiteName {
		destinations = append(destinations, &conn.SiteName)
	}
	if err := row.Scan(destinations...); err != nil {
		return nil, err
	}
	// Several read-only projections deliberately select an empty key; keep it empty.
	if conn.UpstreamKey != "" {
		plain, err := secretbox.Optional(boxes).Open(conn.UpstreamKey, secretbox.AAD("real_connections.upstream_key", conn.UserID, conn.WorkspaceAdminAccountID, conn.ID))
		if err != nil {
			return nil, secretbox.At("real_connections.upstream_key", conn.UserID, conn.WorkspaceAdminAccountID, conn.ID, err)
		}
		conn.UpstreamKey = string(plain)
	}
	if err := json.Unmarshal(ownGroupIDsJSON, &conn.OwnGroupIDs); err != nil {
		return nil, err
	}
	if err := json.Unmarshal(ownGroupNamesJSON, &conn.OwnGroupNames); err != nil {
		return nil, err
	}
	conn.CanDeleteRemote = conn.ProvisioningMode == ProvisioningModeManaged
	conn.CreatedAt = createdAt.Format(time.RFC3339)
	return &conn, nil
}

type realConnectionRows interface {
	realConnectionScanner
	Close()
	Next() bool
	Err() error
}

type realConnectionQuery func(context.Context, string, ...any) (realConnectionRows, error)

const listRealConnectionsPrefix = `
	SELECT connection_row.id, connection_row.user_id, connection_row.workspace_admin_account_id,
	       connection_row.upstream_site_id, connection_row.upstream_group_id, connection_row.upstream_group_name,
	       connection_row.upstream_key_id, `

const listRealConnectionsSuffix = `, connection_row.admin_account_id,
	       connection_row.admin_account_name, connection_row.own_group_ids, connection_row.own_group_names,
	       connection_row.group_type, connection_row.provisioning_mode, connection_row.status,
	       connection_row.upstream_platform, connection_row.admin_platform, connection_row.pricing_mapping_enabled,
	       connection_row.operation_id, connection_row.created_at, COALESCE(site.name, '')
	FROM real_connections connection_row
	LEFT JOIN upstream_sites site ON site.id = connection_row.upstream_site_id
		AND site.user_id = connection_row.user_id
		AND site.admin_account_id = connection_row.workspace_admin_account_id
	WHERE connection_row.user_id = $1 AND connection_row.workspace_admin_account_id = $2
	ORDER BY connection_row.created_at DESC
`

const listRealConnectionsSQL = listRealConnectionsPrefix + "connection_row.upstream_key" + listRealConnectionsSuffix
const listRealConnectionMetadataSQL = listRealConnectionsPrefix + "''::text" + listRealConnectionsSuffix

// ListRealConnections 查询指定用户的所有真实对接绑定记录，按创建时间倒序。
func (r *Repository) ListRealConnections(ctx context.Context, userID string, adminAccountID string) ([]RealConnection, error) {
	return listRealConnections(ctx, userID, adminAccountID, func(ctx context.Context, query string, args ...any) (realConnectionRows, error) {
		return r.db.Query(ctx, query, args...)
	}, r.box)
}

// ListRealConnectionMetadata reads the same scoped business bindings without
// selecting or decrypting the upstream credential.
func (r *Repository) ListRealConnectionMetadata(ctx context.Context, user, workspace string) ([]RealConnection, error) {
	return listRealConnectionsWithSQL(ctx, user, workspace, listRealConnectionMetadataSQL, func(ctx context.Context, query string, args ...any) (realConnectionRows, error) {
		return r.db.Query(ctx, query, args...)
	})
}

// ReconcileRealConnectionStatuses atomically updates every checkable Sub2API
// main-site connection in one workspace from one complete account inventory.
// Connections without an admin account ID and explicitly non-Sub2API rows are
// outside this check and remain unchanged.
func (r *Repository) ReconcileRealConnectionStatuses(ctx context.Context, userID string, adminAccountID string, mainAccountIDs []string) (RealConnectionCheckResponse, error) {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return RealConnectionCheckResponse{}, err
	}
	defer tx.Rollback(ctx)

	if _, err := tx.Exec(ctx, `
		UPDATE real_connections
		SET status = CASE
			WHEN admin_account_id = ANY($3::text[]) THEN $4
			ELSE $5
		END
		WHERE user_id = $1
			AND workspace_admin_account_id = $2
			AND btrim(admin_account_id) <> ''
			AND (admin_platform = '' OR admin_platform = $6)
	`, userID, adminAccountID, mainAccountIDs, ConnectionStatusActive, ConnectionStatusMissing, string(upstream.PlatformSub2API)); err != nil {
		return RealConnectionCheckResponse{}, err
	}

	var response RealConnectionCheckResponse
	if err := tx.QueryRow(ctx, `
		SELECT count(*)::int,
			count(*) FILTER (WHERE status = $3)::int,
			count(*) FILTER (WHERE status = $4)::int
		FROM real_connections
		WHERE user_id = $1
			AND workspace_admin_account_id = $2
			AND btrim(admin_account_id) <> ''
			AND (admin_platform = '' OR admin_platform = $5)
	`, userID, adminAccountID, ConnectionStatusActive, ConnectionStatusMissing, string(upstream.PlatformSub2API)).Scan(
		&response.Checked, &response.Active, &response.Missing,
	); err != nil {
		return RealConnectionCheckResponse{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return RealConnectionCheckResponse{}, err
	}
	return response, nil
}

func listRealConnections(ctx context.Context, userID string, adminAccountID string, query realConnectionQuery, boxes ...*secretbox.Box) ([]RealConnection, error) {
	return listRealConnectionsWithSQL(ctx, userID, adminAccountID, listRealConnectionsSQL, query, boxes...)
}

func listRealConnectionsWithSQL(ctx context.Context, userID, adminAccountID, sql string, query realConnectionQuery, boxes ...*secretbox.Box) ([]RealConnection, error) {
	rows, err := query(ctx, sql, userID, adminAccountID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var connections []RealConnection
	for rows.Next() {
		conn, err := scanListedRealConnection(rows, boxes...)
		if err != nil {
			return nil, err
		}
		connections = append(connections, *conn)
	}
	return connections, rows.Err()
}

// GetRealConnection 根据 ID 和用户 ID 查询单条真实对接绑定记录。
func (r *Repository) GetRealConnection(ctx context.Context, id string, userID string, adminAccountID string) (*RealConnection, error) {
	row := r.db.QueryRow(ctx, `
		SELECT id, user_id, workspace_admin_account_id, upstream_site_id, upstream_group_id, upstream_group_name,
		       upstream_key_id, upstream_key, admin_account_id, admin_account_name,
		       own_group_ids, own_group_names, group_type, provisioning_mode, status,
		       upstream_platform, admin_platform, pricing_mapping_enabled, operation_id, created_at
		FROM real_connections WHERE id = $1 AND user_id = $2 AND workspace_admin_account_id = $3
	`, id, userID, adminAccountID)
	conn, err := scanRealConnection(row, r.box)
	if err != nil {
		if err == pgx.ErrNoRows {
			return nil, nil
		}
		return nil, err
	}
	return conn, nil
}

// GetRealConnectionByOperationID supports retry-safe connect requests. The
// partial unique index guarantees at most one non-empty operation ID per workspace.
func (r *Repository) GetRealConnectionByOperationID(ctx context.Context, userID string, adminAccountID string, operationID string) (*RealConnection, error) {
	if operationID == "" {
		return nil, nil
	}
	row := r.db.QueryRow(ctx, `
		SELECT id, user_id, workspace_admin_account_id, upstream_site_id, upstream_group_id, upstream_group_name,
		       upstream_key_id, upstream_key, admin_account_id, admin_account_name,
		       own_group_ids, own_group_names, group_type, provisioning_mode, status,
		       upstream_platform, admin_platform, pricing_mapping_enabled, operation_id, created_at
		FROM real_connections WHERE user_id = $1 AND workspace_admin_account_id = $2 AND operation_id = $3
	`, userID, adminAccountID, operationID)
	conn, err := scanRealConnection(row, r.box)
	if err == pgx.ErrNoRows {
		return nil, nil
	}
	return conn, err
}

// DeleteRealConnection 根据 ID 和用户 ID 删除一条真实对接绑定记录。
func (r *Repository) DeleteRealConnection(ctx context.Context, id string, userID string, adminAccountID string) error {
	_, err := r.db.Exec(ctx, `DELETE FROM real_connections WHERE id = $1 AND user_id = $2 AND workspace_admin_account_id = $3`, id, userID, adminAccountID)
	return err
}

// ReassignRealConnectionGroups atomically updates the local group binding and
// its pricing mapping. It never calls an upstream API.
func (r *Repository) ReassignRealConnectionGroups(ctx context.Context, conn RealConnection, ownGroupIDs []string, ownGroupNames []string) error {
	ownGroupIDsJSON, err := json.Marshal(ownGroupIDs)
	if err != nil {
		return err
	}
	ownGroupNamesJSON, err := json.Marshal(ownGroupNames)
	if err != nil {
		return err
	}
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return err
	}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback(ctx)
		}
	}()

	state, err := scanState(tx.QueryRow(ctx, `SELECT user_id, admin_account_id, base_url, email, session, mappings, own_groups FROM my_site_states WHERE user_id = $1 AND admin_account_id = $2 FOR UPDATE`, conn.UserID, conn.WorkspaceAdminAccountID), r.box)
	if err != nil {
		return err
	}
	if state != nil {
		if conn.PricingMappingEnabled {
			target := UpstreamGroupRef{SiteID: conn.UpstreamSiteID, GroupName: conn.UpstreamGroupName}
			for _, oldName := range normalizedConnectionGroupNames(conn.OwnGroupNames) {
				var shared bool
				if err := tx.QueryRow(ctx, `
					SELECT EXISTS (
						SELECT 1 FROM real_connections
						WHERE user_id = $1 AND workspace_admin_account_id = $2 AND id <> $3
							AND pricing_mapping_enabled
							AND upstream_site_id = $4 AND upstream_group_name = $5
							AND own_group_names ? $6
					)
				`, conn.UserID, conn.WorkspaceAdminAccountID, conn.ID, conn.UpstreamSiteID, conn.UpstreamGroupName, oldName).Scan(&shared); err != nil {
					return err
				}
				if !shared {
					removeMappingTargetForOwnGroups(state, []string{oldName}, target)
				}
			}
			addMappingTargetForOwnGroups(state, ownGroupNames, target)
		}
		sessionJSON, mappingsJSON, ownGroupsJSON, err := marshalStateJSON(*state, r.box)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			UPDATE my_site_states
			SET base_url = $3, email = $4, session = $5::jsonb, mappings = $6::jsonb,
				own_groups = $7::jsonb, updated_at = now()
			WHERE user_id = $1 AND admin_account_id = $2
		`, state.UserID, state.AdminAccountID, state.BaseURL, state.Email, string(sessionJSON), string(mappingsJSON), string(ownGroupsJSON)); err != nil {
			return err
		}
	}
	commandTag, err := tx.Exec(ctx, `
		UPDATE real_connections
		SET own_group_ids = $4::jsonb, own_group_names = $5::jsonb
		WHERE id = $1 AND user_id = $2 AND workspace_admin_account_id = $3
	`, conn.ID, conn.UserID, conn.WorkspaceAdminAccountID, string(ownGroupIDsJSON), string(ownGroupNamesJSON))
	if err != nil {
		return err
	}
	if commandTag.RowsAffected() == 0 {
		return fmt.Errorf("reassign real connection: no rows affected")
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	committed = true
	return nil
}

func normalizedConnectionGroupNames(values []string) []string {
	seen := make(map[string]struct{}, len(values))
	result := make([]string, 0, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		if _, exists := seen[value]; exists {
			continue
		}
		seen[value] = struct{}{}
		result = append(result, value)
	}
	return result
}

// DeleteRealConnectionWithPricingMapping removes only the mappings created for
// this connection. If another pricing-enabled connection still references the
// same target, its shared mapping is preserved.
func (r *Repository) DeleteRealConnectionWithPricingMapping(ctx context.Context, conn RealConnection, removePricingMapping bool) error {
	return r.deleteRealConnectionWithPricingMapping(ctx, conn, removePricingMapping, true)
}

func (r *Repository) deleteRealConnectionWithPricingMapping(ctx context.Context, conn RealConnection, removePricingMapping, localOnly bool) error {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return err
	}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback(ctx)
		}
	}()

	localUnlink := localOnly && conn.AdminAccountID != "" && conn.Status != ConnectionStatusMissing
	if localUnlink && (conn.AdminPlatform == "sub2api" || needsLegacyDisconnectPlatform(conn)) {
		if err = followAccountLock(ctx, tx, conn); err != nil {
			return err
		}
	}
	mappingNeeded := removePricingMapping && conn.PricingMappingEnabled
	var legacyPlatform upstream.Platform
	if mappingNeeded || localUnlink && needsLegacyDisconnectPlatform(conn) {
		state, err := scanState(tx.QueryRow(ctx, `SELECT user_id, admin_account_id, base_url, email, session, mappings, own_groups FROM my_site_states WHERE user_id = $1 AND admin_account_id = $2 FOR UPDATE`, conn.UserID, conn.WorkspaceAdminAccountID), r.box)
		if err != nil {
			return err
		}
		if state != nil {
			legacyPlatform = state.Session.Platform
		}
		if mappingNeeded && state != nil {
			target := UpstreamGroupRef{SiteID: conn.UpstreamSiteID, GroupName: conn.UpstreamGroupName}
			for _, oldName := range normalizedConnectionGroupNames(conn.OwnGroupNames) {
				var shared bool
				if err := tx.QueryRow(ctx, `
					SELECT EXISTS (
						SELECT 1 FROM real_connections
						WHERE user_id = $1 AND workspace_admin_account_id = $2 AND id <> $3
							AND pricing_mapping_enabled
							AND upstream_site_id = $4 AND upstream_group_name = $5
							AND own_group_names ? $6
					)
				`, conn.UserID, conn.WorkspaceAdminAccountID, conn.ID, conn.UpstreamSiteID, conn.UpstreamGroupName, oldName).Scan(&shared); err != nil {
					return err
				}
				if !shared {
					removeDisconnectedMappingTargetForOwnGroups(state, []string{oldName}, target, conn.Status == ConnectionStatusMissing)
				}
			}
			if err := updateStateInTx(ctx, tx, *state, r.box); err != nil {
				return err
			}
		}
	}
	if localUnlink && needsDisconnectRuntimeCleanup(conn, legacyPlatform) {
		if err = recordManualUnlink(ctx, tx, conn); err != nil {
			return err
		}
	}
	commandTag, err := tx.Exec(ctx, `DELETE FROM real_connections WHERE id = $1 AND user_id = $2 AND workspace_admin_account_id = $3`, conn.ID, conn.UserID, conn.WorkspaceAdminAccountID)
	if err != nil {
		return err
	}
	if commandTag.RowsAffected() == 0 {
		return fmt.Errorf("delete real connection: no rows affected")
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	committed = true
	return nil
}

// RemoveUpstreamMappingAndDeleteConnection atomically removes the mapping target and local connection row.
func (r *Repository) RemoveUpstreamMappingAndDeleteConnection(ctx context.Context, userID string, adminAccountID string, connectionID string, siteID string, groupName string) error {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return err
	}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback(ctx)
		}
	}()

	state, err := scanState(tx.QueryRow(ctx, `SELECT user_id, admin_account_id, base_url, email, session, mappings, own_groups FROM my_site_states WHERE user_id = $1 AND admin_account_id = $2 FOR UPDATE`, userID, adminAccountID), r.box)
	if err != nil {
		return err
	}
	if state != nil {
		removeMappingTargetFromState(state, siteID, groupName)
		sessionJSON, mappingsJSON, ownGroupsJSON, err := marshalStateJSON(*state, r.box)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			UPDATE my_site_states
			SET base_url = $3,
				email = $4,
				session = $5::jsonb,
				mappings = $6::jsonb,
				own_groups = $7::jsonb,
				updated_at = now()
			WHERE user_id = $1 AND admin_account_id = $2
		`, state.UserID, state.AdminAccountID, state.BaseURL, state.Email, string(sessionJSON), string(mappingsJSON), string(ownGroupsJSON)); err != nil {
			return err
		}
	}
	commandTag, err := tx.Exec(ctx, `DELETE FROM real_connections WHERE id = $1 AND user_id = $2 AND workspace_admin_account_id = $3`, connectionID, userID, adminAccountID)
	if err != nil {
		return err
	}
	if commandTag.RowsAffected() == 0 {
		return fmt.Errorf("delete real connection: no rows affected")
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	committed = true
	return nil
}
