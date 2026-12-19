package upstream

import (
	"context"
	"encoding/json"
	"errors"
	"time"
	"transithub/backend/internal/shared/credentialstore"
	"transithub/backend/internal/shared/secretbox"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"transithub/backend/internal/modules/notifications"
)

type Repository struct {
	box                      *secretbox.Box
	db                       *pgxpool.Pool
	rateNoticeWriter         rateNoticeWriter
	rateNoticeKeyAssignments RateNoticeKeyAssignmentReader
}

func NewRepository(db *pgxpool.Pool, boxes ...*secretbox.Box) *Repository {
	return &Repository{db: db, box: secretbox.Optional(boxes), rateNoticeWriter: notifications.NewRepository(db)}
}

func (r *Repository) EnsureSchema(ctx context.Context) error {
	// upstream_sites is intentionally independent from group_rate_snapshots: site
	// configuration and session restore are operational state, while historical
	// multiplier snapshots must remain readable even after a site is deleted.
	if _, err := r.db.Exec(ctx, `
		CREATE TABLE IF NOT EXISTS upstream_sites (
			id text PRIMARY KEY,
			user_id text NOT NULL DEFAULT '',
			name text NOT NULL,
			base_url text NOT NULL,
			platform text NOT NULL,
			requested_platform text NOT NULL,
			account text NOT NULL,
			remark text NOT NULL DEFAULT '',
			recharge_rate double precision NOT NULL DEFAULT 1,
			enabled boolean NOT NULL DEFAULT true,
			status text NOT NULL,
			error_key text NULL,
			metrics jsonb NOT NULL,
			session jsonb NULL,
			last_synced_at bigint NULL,
			created_at timestamptz NOT NULL,
			updated_at timestamptz NOT NULL
		)
	`); err != nil {
		return err
	}
	if _, err := r.db.Exec(ctx, `
		ALTER TABLE upstream_sites ADD COLUMN IF NOT EXISTS user_id text NOT NULL DEFAULT ''
	`); err != nil {
		return err
	}
	if _, err := r.db.Exec(ctx, `
		ALTER TABLE upstream_sites ADD COLUMN IF NOT EXISTS settings jsonb NOT NULL DEFAULT '{}'::jsonb
	`); err != nil {
		return err
	}
	if _, err := r.db.Exec(ctx, `
		ALTER TABLE upstream_sites ADD COLUMN IF NOT EXISTS enabled boolean NOT NULL DEFAULT true
	`); err != nil {
		return err
	}
	if _, err := r.db.Exec(ctx, `ALTER TABLE upstream_sites ADD COLUMN IF NOT EXISTS website_url text NOT NULL DEFAULT ''`); err != nil {
		return err
	}
	// API 地址只给自动导入用；旧站点默认空，导入时沿用网站地址。
	if _, err := r.db.Exec(ctx, `ALTER TABLE upstream_sites ADD COLUMN IF NOT EXISTS api_url text NOT NULL DEFAULT ''`); err != nil {
		return err
	}
	// 置顶只影响上游站点页排列顺序；旧站点默认不置顶。
	if _, err := r.db.Exec(ctx, `
		ALTER TABLE upstream_sites ADD COLUMN IF NOT EXISTS pinned boolean NOT NULL DEFAULT false
	`); err != nil {
		return err
	}
	// 工作区隔离字段：每个站点归属到一个 admin workspace。
	if _, err := r.db.Exec(ctx, `
		ALTER TABLE upstream_sites ADD COLUMN IF NOT EXISTS admin_account_id text NOT NULL DEFAULT ''
	`); err != nil {
		return err
	}
	// The next legacy UPDATE changes user ownership; encrypted rows must be readable
	// under their original identity before any rebind can occur.
	if err := credentialstore.VerifyPostgresTable(ctx, r.db, r.box, "upstream_sites"); err != nil {
		return err
	}
	if _, err := r.db.Exec(ctx, `
		WITH single_user AS (
			SELECT min(id) AS id
			FROM users
			HAVING count(*) = 1
		)
		UPDATE upstream_sites
		SET user_id = single_user.id
		FROM single_user
		WHERE upstream_sites.user_id = ''
	`); err != nil {
		return err
	}
	_, err := r.db.Exec(ctx, `
		CREATE INDEX IF NOT EXISTS idx_upstream_sites_user_created
		ON upstream_sites (user_id, created_at ASC, id ASC)
	`)
	return err
}

func (r *Repository) ListSites(ctx context.Context) ([]Site, error) {
	rows, err := r.db.Query(ctx, `
		SELECT id, user_id, admin_account_id, name, base_url, platform, requested_platform, account, remark,
			recharge_rate, status, error_key, metrics, session, settings, last_synced_at, enabled, pinned, website_url, api_url
		FROM upstream_sites
		WHERE user_id <> ''
		ORDER BY created_at ASC, id ASC
	`)
	if err != nil {
		return nil, err
	}
	return scanSites(rows, r.box)
}

func (r *Repository) ListSitesForUser(ctx context.Context, userID string) ([]Site, error) {
	rows, err := r.db.Query(ctx, `
		SELECT id, user_id, admin_account_id, name, base_url, platform, requested_platform, account, remark,
			recharge_rate, status, error_key, metrics, session, settings, last_synced_at, enabled, pinned, website_url, api_url
		FROM upstream_sites
		WHERE user_id = $1
		ORDER BY created_at ASC, id ASC
	`, userID)
	if err != nil {
		return nil, err
	}
	return scanSites(rows, r.box)
}

func (r *Repository) GetSiteForRemoval(ctx context.Context, userID, workspace, id string) (*Site, error) {
	rows, err := r.db.Query(ctx, `
		SELECT id, user_id, admin_account_id, name, base_url, platform, requested_platform, account, remark,
			recharge_rate, status, error_key, metrics, session, settings, last_synced_at, enabled, pinned, website_url, api_url
		FROM upstream_sites WHERE user_id=$1 AND admin_account_id=$2 AND id=$3
	`, userID, workspace, id)
	if err != nil {
		return nil, err
	}
	sites, err := scanSites(rows, r.box)
	if err != nil || len(sites) == 0 {
		return nil, err
	}
	return &sites[0], nil
}

func (r *Repository) SaveSite(ctx context.Context, site Site) error {
	metricsJSON, err := json.Marshal(site.Metrics)
	if err != nil {
		return err
	}

	var sessionJSON []byte
	if site.Session != nil {
		sessionJSON, err = r.marshalSiteSession(site)
		if err != nil {
			return err
		}
	}

	settingsJSON, err := json.Marshal(site.Settings)
	if err != nil {
		return err
	}

	now := time.Now()
	result, err := r.db.Exec(ctx, `
		INSERT INTO upstream_sites (
			id, user_id, admin_account_id, name, base_url, platform, requested_platform, account, remark,
			recharge_rate, status, error_key, metrics, session, settings, last_synced_at, enabled, pinned, website_url, api_url,
			created_at, updated_at
		)
		SELECT $1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13::jsonb, $14::jsonb, $15::jsonb, $16, $17, $18, $20, $21, $19, $19
		WHERE EXISTS (SELECT 1 FROM admin_accounts WHERE user_id = $2 AND id = $3)
		ON CONFLICT (id) DO UPDATE SET
			user_id = EXCLUDED.user_id,
			admin_account_id = EXCLUDED.admin_account_id,
			name = EXCLUDED.name,
			base_url = EXCLUDED.base_url,
			platform = EXCLUDED.platform,
			requested_platform = EXCLUDED.requested_platform,
			account = EXCLUDED.account,
			remark = EXCLUDED.remark,
			recharge_rate = EXCLUDED.recharge_rate,
			status = EXCLUDED.status,
			error_key = EXCLUDED.error_key,
			metrics = EXCLUDED.metrics,
			session = EXCLUDED.session,
			settings = EXCLUDED.settings,
			last_synced_at = EXCLUDED.last_synced_at,
			enabled = EXCLUDED.enabled,
			pinned = EXCLUDED.pinned,
			website_url = EXCLUDED.website_url,
			api_url = EXCLUDED.api_url,
			updated_at = EXCLUDED.updated_at
		WHERE EXISTS (SELECT 1 FROM admin_accounts WHERE user_id = EXCLUDED.user_id AND id = EXCLUDED.admin_account_id)
	`, site.ID, site.UserID, site.AdminAccountID, site.Name, site.BaseURL, site.Platform, site.RequestedPlatform, site.Account, site.Remark,
		site.RechargeRate, site.Status, site.ErrorKey, string(metricsJSON), nullableJSONString(sessionJSON), string(settingsJSON), site.LastSyncedAt, enabledOrDefault(site.Enabled), site.Pinned, now, site.WebsiteURL, site.APIURL)
	if err != nil {
		return err
	}
	if result.RowsAffected() == 0 {
		return newRequestError(ErrorNotFound, "")
	}
	return nil
}

func (r *Repository) SaveSiteWithSnapshotVersion(ctx context.Context, site Site, noticeInputs ...*RateNoticeInput) (sourceVersion string, resultErr error) {
	input := rateNoticeInput(noticeInputs)
	setRateNoticeObservation(&site, input)
	metricsJSON, err := json.Marshal(site.Metrics)
	if err != nil {
		return "", err
	}

	var sessionJSON []byte
	if site.Session != nil {
		sessionJSON, err = r.marshalSiteSession(site)
		if err != nil {
			return "", err
		}
	}

	settingsJSON, err := json.Marshal(site.Settings)
	if err != nil {
		return "", err
	}

	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer rollbackSnapshotSiteTransaction(tx, &resultErr)
	if _, err = tx.Exec(ctx, `SET LOCAL lock_timeout='2s'`); err != nil {
		return "", err
	}
	now := time.Now()
	var version string
	err = tx.QueryRow(ctx, `
		WITH parent AS (SELECT id FROM admin_accounts WHERE user_id=$2 AND id=$3 FOR KEY SHARE)
		INSERT INTO upstream_sites (
			id, user_id, admin_account_id, name, base_url, platform, requested_platform, account, remark,
			recharge_rate, status, error_key, metrics, session, settings, last_synced_at, enabled, pinned, website_url, api_url,
			created_at, updated_at
		)
		SELECT $1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13::jsonb, $14::jsonb, $15::jsonb, $16, $17, $18, $20, $21, $19, $19
		WHERE EXISTS (SELECT 1 FROM parent)
		ON CONFLICT (id) DO UPDATE SET
			user_id = EXCLUDED.user_id,
			admin_account_id = EXCLUDED.admin_account_id,
			name = EXCLUDED.name,
			base_url = EXCLUDED.base_url,
			platform = EXCLUDED.platform,
			requested_platform = EXCLUDED.requested_platform,
			account = EXCLUDED.account,
			remark = EXCLUDED.remark,
			recharge_rate = EXCLUDED.recharge_rate,
			status = EXCLUDED.status,
			error_key = EXCLUDED.error_key,
			metrics = EXCLUDED.metrics,
			session = EXCLUDED.session,
			settings = EXCLUDED.settings,
			last_synced_at = EXCLUDED.last_synced_at,
			enabled = EXCLUDED.enabled,
			pinned = EXCLUDED.pinned,
			website_url = EXCLUDED.website_url,
			api_url = EXCLUDED.api_url,
			updated_at = EXCLUDED.updated_at
		WHERE EXISTS (SELECT 1 FROM parent)
		RETURNING xmin::text
	`, site.ID, site.UserID, site.AdminAccountID, site.Name, site.BaseURL, site.Platform, site.RequestedPlatform, site.Account, site.Remark,
		site.RechargeRate, site.Status, site.ErrorKey, string(metricsJSON), nullableJSONString(sessionJSON), string(settingsJSON), site.LastSyncedAt, enabledOrDefault(site.Enabled), site.Pinned, now, site.WebsiteURL, site.APIURL).Scan(&version)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", newRequestError(ErrorNotFound, "")
	}
	if err != nil {
		return "", err
	}
	if err = r.recordRateNoticesTx(ctx, tx, site, input); err != nil {
		return "", err
	}
	if err = tx.Commit(ctx); err != nil {
		return "", &siteCommitError{err: err}
	}
	return version, nil
}

type SiteReferencesCleanup func(context.Context, pgx.Tx, string, string, string) error

func (r *Repository) DeleteSite(ctx context.Context, userID string, id string, cleanup ...SiteReferencesCleanup) (resultErr error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer rollbackSnapshotSiteTransaction(tx, &resultErr)
	if _, err = tx.Exec(ctx, `SET LOCAL lock_timeout='2s'`); err != nil {
		return err
	}
	var workspace string
	err = tx.QueryRow(ctx, `SELECT admin_account_id FROM upstream_sites WHERE user_id=$1 AND id=$2`, userID, id).Scan(&workspace)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	var parent string
	err = tx.QueryRow(ctx, `SELECT id FROM admin_accounts WHERE user_id=$1 AND id=$2 FOR KEY SHARE`, userID, workspace).Scan(&parent)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	var locked string
	err = tx.QueryRow(ctx, `SELECT admin_account_id FROM upstream_sites WHERE user_id=$1 AND id=$2 FOR UPDATE`, userID, id).Scan(&locked)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if locked != workspace {
		return staleSiteRequestError()
	}
	for _, removeReferences := range cleanup {
		if err = removeReferences(ctx, tx, userID, workspace, id); err != nil {
			return err
		}
	}
	if _, err = tx.Exec(ctx, `DELETE FROM group_rate_snapshots WHERE user_id=$1 AND admin_account_id=$2 AND site_id=$3`, userID, workspace, id); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `DELETE FROM upstream_sites WHERE user_id=$1 AND admin_account_id=$2 AND id=$3`, userID, workspace, id); err != nil {
		return err
	}
	if err = tx.Commit(ctx); err != nil {
		if errors.Is(err, pgx.ErrTxCommitRollback) {
			return err
		}
		return &siteCommitError{err: err}
	}
	return nil
}

func scanSites(rows pgx.Rows, boxes ...*secretbox.Box) ([]Site, error) {
	defer rows.Close()

	sites := make([]Site, 0)
	for rows.Next() {
		var site Site
		var metricsJSON []byte
		var sessionJSON []byte
		var settingsJSON []byte
		var enabled bool
		if err := rows.Scan(
			&site.ID,
			&site.UserID,
			&site.AdminAccountID,
			&site.Name,
			&site.BaseURL,
			&site.Platform,
			&site.RequestedPlatform,
			&site.Account,
			&site.Remark,
			&site.RechargeRate,
			&site.Status,
			&site.ErrorKey,
			&metricsJSON,
			&sessionJSON,
			&settingsJSON,
			&site.LastSyncedAt,
			&enabled,
			&site.Pinned,
			&site.WebsiteURL,
			&site.APIURL,
		); err != nil {
			return nil, err
		}
		site.Enabled = boolPointer(enabled)
		if err := json.Unmarshal(metricsJSON, &site.Metrics); err != nil {
			return nil, err
		}
		if len(sessionJSON) > 0 {
			var err error
			sessionJSON, err = openSiteSessionJSON(sessionJSON, site, secretbox.Optional(boxes))
			if err != nil {
				return nil, err
			}
			var session Session
			if err := json.Unmarshal(sessionJSON, &session); err != nil {
				return nil, err
			}
			site.Session = &session
		}
		if len(settingsJSON) > 0 {
			_ = json.Unmarshal(settingsJSON, &site.Settings)
		}
		sites = append(sites, site)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return sites, nil
}

func nullableJSONString(value []byte) any {
	if len(value) == 0 {
		return nil
	}
	return string(value)
}

// IsSiteNotificationEnabled reads only the persisted ownership and lifecycle.
// It intentionally does not use the runtime cache or load credentials/metrics.
func (r *Repository) IsSiteNotificationEnabled(ctx context.Context, userID, workspaceID, siteID string) (bool, error) {
	return readSiteNotificationEnabled(ctx, r.db, userID, workspaceID, siteID)
}

type siteNotificationRowReader interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

func readSiteNotificationEnabled(ctx context.Context, db siteNotificationRowReader, userID, workspaceID, siteID string) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, persistenceTimeout)
	defer cancel()
	var enabled bool
	err := db.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM upstream_sites WHERE user_id=$1 AND admin_account_id=$2 AND id=$3 AND enabled=true)`, userID, workspaceID, siteID).Scan(&enabled)
	return enabled, err
}

func (r *Repository) marshalSiteSession(site Site) ([]byte, error) {
	if site.Session == nil {
		return nil, nil
	}
	raw, err := json.Marshal(site.Session)
	if err != nil {
		return nil, err
	}
	raw, err = r.box.SealJSON(raw, secretbox.AAD("upstream_sites.session", site.UserID, site.AdminAccountID, site.ID))
	return raw, secretbox.At("upstream_sites.session", site.UserID, site.AdminAccountID, site.ID, err)
}

func openSiteSessionJSON(raw []byte, site Site, box *secretbox.Box) ([]byte, error) {
	plain, err := box.OpenJSON(raw, secretbox.AAD("upstream_sites.session", site.UserID, site.AdminAccountID, site.ID))
	return plain, secretbox.At("upstream_sites.session", site.UserID, site.AdminAccountID, site.ID, err)
}
