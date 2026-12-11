package upstream

import (
	"context"
	"encoding/json"

	"github.com/jackc/pgx/v5"
	"transithub/backend/internal/shared/secretbox"
)

// LockStoredConnectionCleanupSite uses the caller's deletion transaction. Its
// row share lock holds the verified durable login/endpoint through the remote
// mutation and local commit. It reads no other owner's site.
func LockStoredConnectionCleanupSite(ctx context.Context, tx pgx.Tx, user, workspace, siteID string, box *secretbox.Box) (*Site, error) {
	rows, err := tx.Query(ctx, `SELECT id,user_id,admin_account_id,name,base_url,platform,requested_platform,account,remark,
		recharge_rate,status,error_key,metrics,session,settings,last_synced_at,enabled,pinned,website_url,api_url
		FROM upstream_sites WHERE id=$1 AND user_id=$2 AND admin_account_id=$3 FOR SHARE`, siteID, user, workspace)
	if err != nil {
		return nil, err
	}
	sites, err := scanSites(rows, box)
	if err != nil || len(sites) == 0 {
		return nil, err
	}
	return &sites[0], nil
}

// DecodeConnectionCleanupReferenceSession uses the same encrypted site-session
// representation as scanSites. It is limited to internal ownership checks for
// another saved same-user reference whose full Key cannot itself be matched.
func DecodeConnectionCleanupReferenceSession(site Site, raw []byte, box *secretbox.Box) (*Session, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	plain, err := openSiteSessionJSON(raw, site, box)
	if err != nil {
		return nil, err
	}
	var session Session
	if err := json.Unmarshal(plain, &session); err != nil {
		return nil, err
	}
	return &session, nil
}

// CleanupDiagnosticText keeps the existing upstream credential/URL scrubber
// when moving a specific upstream failure into a local cleanup issue/notice.
func CleanupDiagnosticText(value string, secrets ...string) string {
	return safeUpstreamMessage(messageURL.ReplaceAllString(value, "[地址已遮盖]"), secrets...)
}
