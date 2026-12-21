package ai_call

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"transithub/backend/internal/modules/chanshui"
)

const taskColumns = `user_id, workspace_id, request_id, account_id, group_id, model, preset, detection_options, status, report_id, problem, message, created_at`

const permissionQuery = `SELECT EXISTS (SELECT 1 FROM ai_call_permissions p JOIN admin_accounts a ON a.id=p.workspace_id AND a.user_id=p.user_id WHERE p.user_id=$1 AND p.workspace_id=$2 AND a.platform='sub2api' AND p.model_detection_enabled AND p.allowed_ip <> '')`

var errDisabled = errors.New("disabled")
var errConflict = errors.New("conflict")
var errQueueFull = errors.New("queue full")

// task keeps only request metadata and the original report reference. The
// detector remains the only store for the report and its progress.
type task struct {
	Owner     chanshui.Owner `json:"-"`
	RequestID string         `json:"requestId"`
	chanshui.AIDetectionInput
	Status    string            `json:"status"`
	ReportID  string            `json:"reportId,omitempty"`
	Problem   *chanshui.Problem `json:"error,omitempty"`
	Message   string            `json:"message,omitempty"`
	CreatedAt time.Time         `json:"createdAt"`
}

func (t task) matchesRequest(input task) bool {
	if input.Preset == "" {
		input.Preset = t.Preset
	}
	if t.Protocol == chanshui.LegacyGroupProtocol && input.Protocol == "" {
		input.Protocol = t.Protocol
	}
	return t.AIDetectionInput == input.AIDetectionInput
}

type repository struct{ db *pgxpool.Pool }

func scanTask(row pgx.Row) (task, error) {
	var item task
	var raw, options []byte
	err := row.Scan(&item.Owner.UserID, &item.Owner.WorkspaceID, &item.RequestID, &item.AccountID, &item.GroupID, &item.Model, &item.Preset, &options, &item.Status, &item.ReportID, &raw, &item.Message, &item.CreatedAt)
	if err == nil {
		err = json.Unmarshal(options, &item.DetectionOptions)
	}
	if err == nil && len(raw) > 0 {
		err = json.Unmarshal(raw, &item.Problem)
	}
	return item, err
}

func (r repository) enabled(ctx context.Context, owner chanshui.Owner) (bool, error) {
	var enabled bool
	err := r.db.QueryRow(ctx, permissionQuery, owner.UserID, owner.WorkspaceID).Scan(&enabled)
	return enabled, err
}

type authorizedWorkspace struct {
	Owner             chanshui.Owner `json:"-"`
	WorkspaceID       string         `json:"workspaceId"`
	Name              string         `json:"name"`
	MainDetailsOrigin string         `json:"-"`
	CaddyConfig       string         `json:"-"`
	CaddyOrigin       string         `json:"-"`
	CaddyLocalAllowed bool           `json:"-"`
}

type permissionSettings struct {
	Enabled                bool
	UpstreamReadEnabled    bool
	MainReadEnabled        bool
	MainReadDetailsEnabled bool
	MainDetailsOrigin      string
	CaddyReadEnabled       bool
	CaddyConfig            string
	CaddyOrigin            string
	CaddyLocalAllowed      bool
	IP                     string
	Mode                   string
}

func (r repository) settings(ctx context.Context, owner chanshui.Owner) (permissionSettings, error) {
	result := permissionSettings{Mode: directSource}
	err := r.db.QueryRow(ctx, `SELECT COALESCE(p.model_detection_enabled,false),COALESCE(p.upstream_read_enabled,false),COALESCE(p.main_read_enabled,false),COALESCE(p.main_read_details_enabled,false),COALESCE(p.main_read_details_origin,''),COALESCE(p.caddy_read_enabled,a.platform='sub2api'),COALESCE(p.allowed_ip,''),COALESCE(p.ip_source,'direct'),COALESCE(p.caddy_source_config,''),a.base_url,a.platform='sub2api' AND EXISTS (SELECT 1 FROM users WHERE id=a.user_id) AND NOT EXISTS (SELECT 1 FROM users WHERE id<>a.user_id) FROM admin_accounts a LEFT JOIN ai_call_permissions p ON p.user_id=a.user_id AND p.workspace_id=a.id WHERE a.user_id=$1 AND a.id=$2`, owner.UserID, owner.WorkspaceID).Scan(&result.Enabled, &result.UpstreamReadEnabled, &result.MainReadEnabled, &result.MainReadDetailsEnabled, &result.MainDetailsOrigin, &result.CaddyReadEnabled, &result.IP, &result.Mode, &result.CaddyConfig, &result.CaddyOrigin, &result.CaddyLocalAllowed)
	if errors.Is(err, pgx.ErrNoRows) {
		return result, nil
	}
	return result, err
}

func (r repository) workspaces(ctx context.Context, ips sourceIPs, workspace string, upstreamRead ...bool) ([]authorizedWorkspace, error) {
	feature := ""
	if len(upstreamRead) > 0 && upstreamRead[0] {
		feature = "upstream-read"
	}
	return r.workspacesFor(ctx, ips, workspace, feature)
}

func (r repository) mainWorkspaces(ctx context.Context, ips sourceIPs, workspace string) ([]authorizedWorkspace, error) {
	return r.workspacesFor(ctx, ips, workspace, "main-read")
}

func (r repository) caddyWorkspaces(ctx context.Context, ips sourceIPs, workspace string) ([]authorizedWorkspace, error) {
	return r.workspacesFor(ctx, ips, workspace, "caddy-read")
}

func (r repository) workspacesFor(ctx context.Context, ips sourceIPs, workspace, feature string) ([]authorizedWorkspace, error) {
	rows, err := r.db.Query(ctx, `SELECT p.user_id,p.workspace_id,a.display_name,CASE WHEN p.main_read_details_enabled THEN p.main_read_details_origin ELSE '' END,p.caddy_source_config,a.base_url,EXISTS (SELECT 1 FROM users WHERE id=a.user_id) AND NOT EXISTS (SELECT 1 FROM users WHERE id<>a.user_id) FROM ai_call_permissions p JOIN admin_accounts a ON a.id=p.workspace_id AND a.user_id=p.user_id WHERE (CASE $4 WHEN 'main-read' THEN p.main_read_enabled WHEN 'upstream-read' THEN p.upstream_read_enabled WHEN 'caddy-read' THEN p.caddy_read_enabled ELSE p.model_detection_enabled END) AND p.allowed_ip<>'' AND ((p.ip_source='direct' AND p.allowed_ip=$1) OR (p.ip_source='cloudflare' AND p.allowed_ip=$2)) AND a.platform='sub2api' AND ($3='' OR p.workspace_id=$3) ORDER BY a.display_name,p.workspace_id`, ips.Direct, ips.Cloudflare, workspace, feature)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []authorizedWorkspace{}
	for rows.Next() {
		var item authorizedWorkspace
		if err := rows.Scan(&item.Owner.UserID, &item.Owner.WorkspaceID, &item.Name, &item.MainDetailsOrigin, &item.CaddyConfig, &item.CaddyOrigin, &item.CaddyLocalAllowed); err != nil {
			return nil, err
		}
		item.WorkspaceID = item.Owner.WorkspaceID
		result = append(result, item)
	}
	return result, rows.Err()
}

type readPermissionUpdate struct {
	Enabled      *bool
	Details      *bool
	Origin       string
	CaddyEnabled *bool
	CaddyConfig  *string
}

var errInvalidMainDetails = errors.New("main details require main read and confirmed origin")

var errInvalidPermissionIP = errors.New("invalid permission IP")

func (r repository) setEnabled(ctx context.Context, owner chanshui.Owner, enabled bool, ip, mode string) error {
	return r.updatePermissions(ctx, owner, &enabled, nil, ip, mode)
}

func (r repository) updatePermissions(ctx context.Context, owner chanshui.Owner, enabled, read *bool, ip, mode string, permissions ...readPermissionUpdate) error {
	return pgx.BeginFunc(ctx, r.db, func(tx pgx.Tx) error {
		var id string
		err := tx.QueryRow(ctx, `SELECT id FROM admin_accounts WHERE user_id=$1 AND id=$2 AND platform='sub2api' FOR SHARE`, owner.UserID, owner.WorkspaceID).Scan(&id)
		if errors.Is(err, pgx.ErrNoRows) {
			return errDisabled
		}
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `INSERT INTO ai_call_permissions(user_id, workspace_id) VALUES ($1,$2) ON CONFLICT DO NOTHING`, owner.UserID, owner.WorkspaceID)
		if err != nil {
			return err
		}
		var currentEnabled, currentRead, currentMain, currentDetails, currentCaddy bool
		var currentOrigin, currentCaddyConfig, currentIP, currentMode string
		if err = tx.QueryRow(ctx, `SELECT model_detection_enabled,upstream_read_enabled,main_read_enabled,main_read_details_enabled,main_read_details_origin,caddy_read_enabled,caddy_source_config,allowed_ip,ip_source FROM ai_call_permissions WHERE user_id=$1 AND workspace_id=$2 FOR UPDATE`, owner.UserID, owner.WorkspaceID).Scan(&currentEnabled, &currentRead, &currentMain, &currentDetails, &currentOrigin, &currentCaddy, &currentCaddyConfig, &currentIP, &currentMode); err != nil {
			return err
		}
		if enabled != nil {
			currentEnabled = *enabled
		}
		if read != nil {
			currentRead = *read
		}
		if len(permissions) > 0 {
			update := permissions[0]
			if update.Enabled != nil {
				currentMain = *update.Enabled
			}
			if update.Details != nil {
				if *update.Details && (!currentMain || update.Origin == "") {
					return errInvalidMainDetails
				}
				currentDetails, currentOrigin = *update.Details, update.Origin
			}
			if update.CaddyEnabled != nil {
				currentCaddy = *update.CaddyEnabled
			}
			if update.CaddyConfig != nil {
				currentCaddyConfig = *update.CaddyConfig
				if enabled == nil && read == nil && update.Enabled == nil && update.Details == nil && update.CaddyEnabled == nil {
					ip, mode = currentIP, currentMode
				}
			}
		}
		if !currentMain || !currentDetails {
			currentDetails, currentOrigin = false, ""
		}
		caddyRequiresIP := currentCaddy && (currentIP != "" || len(permissions) > 0 && permissions[0].CaddyEnabled != nil)
		if (currentEnabled || currentRead || currentMain || caddyRequiresIP) && ip == "" {
			return errInvalidPermissionIP
		}
		_, err = tx.Exec(ctx, `UPDATE ai_call_permissions SET model_detection_enabled=$3,upstream_read_enabled=$4,allowed_ip=$5,ip_source=$6,main_read_enabled=$7,main_read_details_enabled=$8,main_read_details_origin=$9,caddy_read_enabled=$10,caddy_source_config=$11 WHERE user_id=$1 AND workspace_id=$2`, owner.UserID, owner.WorkspaceID, currentEnabled, currentRead, ip, mode, currentMain, currentDetails, currentOrigin, currentCaddy, currentCaddyConfig)
		if err != nil || enabled == nil || *enabled {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE ai_detection_tasks SET status='failed', problem=$3 WHERE user_id=$1 AND workspace_id=$2 AND status='queued'`, owner.UserID, owner.WorkspaceID, makeProblem("permission", "模型检测权限已关闭，这项排队任务未提交；请重新开启权限后新建任务", "not_started", true))
		return err
	})
}

func (r repository) enqueue(ctx context.Context, item task, ips sourceIPs) (task, error) {
	var result task
	err := pgx.BeginFunc(ctx, r.db, func(tx pgx.Tx) error {
		// The permission row also serializes concurrent admissions per workspace.
		var enabled bool
		err := tx.QueryRow(ctx, `SELECT p.model_detection_enabled AND p.allowed_ip<>'' AND ((p.ip_source='direct' AND p.allowed_ip=$3) OR (p.ip_source='cloudflare' AND p.allowed_ip=$4)) FROM ai_call_permissions p JOIN admin_accounts a ON a.id=p.workspace_id AND a.user_id=p.user_id WHERE p.user_id=$1 AND p.workspace_id=$2 AND a.platform='sub2api' FOR UPDATE OF p`, item.Owner.UserID, item.Owner.WorkspaceID, ips.Direct, ips.Cloudflare).Scan(&enabled)
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && !enabled) {
			return errDisabled
		}
		if err != nil {
			return err
		}
		result, err = scanTask(tx.QueryRow(ctx, `SELECT `+taskColumns+` FROM ai_detection_tasks WHERE user_id=$1 AND workspace_id=$2 AND request_id=$3`, item.Owner.UserID, item.Owner.WorkspaceID, item.RequestID))
		if err == nil {
			if !result.matchesRequest(item) {
				return errConflict
			}
			return nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		var count int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM ai_detection_tasks WHERE user_id=$1 AND workspace_id=$2 AND status IN ('queued','submitting','running')`, item.Owner.UserID, item.Owner.WorkspaceID).Scan(&count); err != nil {
			return err
		}
		if count >= 128 {
			return errQueueFull
		}
		if item.Preset == "" {
			item.Preset = chanshui.DefaultDetectionPreset
		}
		result, err = scanTask(tx.QueryRow(ctx, `INSERT INTO ai_detection_tasks(user_id, workspace_id, request_id, account_id, group_id, model, preset, detection_options) VALUES ($1,$2,$3,$4,$5,$6,$7,$8) RETURNING `+taskColumns, item.Owner.UserID, item.Owner.WorkspaceID, item.RequestID, item.AccountID, item.GroupID, item.Model, item.Preset, item.DetectionOptions))
		return err
	})
	return result, err
}

func (r repository) get(ctx context.Context, owner chanshui.Owner, requestID string) (task, error) {
	return scanTask(r.db.QueryRow(ctx, `SELECT `+taskColumns+` FROM ai_detection_tasks WHERE user_id=$1 AND workspace_id=$2 AND request_id=$3`, owner.UserID, owner.WorkspaceID, requestID))
}

func (r repository) recover(ctx context.Context) error {
	_, err := r.db.Exec(ctx, `UPDATE ai_detection_tasks SET status='unknown', problem=$1 WHERE status='submitting'`, makeProblem("submission", "上次服务退出时未确认检测是否已提交，请核查原报告，勿重复提交", "unknown", false))
	return err
}

func (r repository) next(ctx context.Context) (task, error) {
	// A previously accepted task is resumed before another queued task is sent.
	item, err := scanTask(r.db.QueryRow(ctx, `SELECT `+taskColumns+` FROM ai_detection_tasks WHERE status='running' ORDER BY sequence LIMIT 1`))
	if !errors.Is(err, pgx.ErrNoRows) {
		return item, err
	}
	return scanTask(r.db.QueryRow(ctx, `UPDATE ai_detection_tasks SET status='submitting' WHERE sequence=(SELECT sequence FROM ai_detection_tasks WHERE status='queued' ORDER BY sequence LIMIT 1 FOR UPDATE) RETURNING `+taskColumns))
}

func (r repository) update(ctx context.Context, item task) error {
	if item.Status == "queued" {
		// Serialize authorization revocation and returning a rejected task to the queue.
		return pgx.BeginFunc(ctx, r.db, func(tx pgx.Tx) error {
			var enabled bool
			err := tx.QueryRow(ctx, `SELECT model_detection_enabled AND allowed_ip<>'' FROM ai_call_permissions WHERE user_id=$1 AND workspace_id=$2 FOR UPDATE`, item.Owner.UserID, item.Owner.WorkspaceID).Scan(&enabled)
			if errors.Is(err, pgx.ErrNoRows) || (err == nil && !enabled) {
				item.Status = "failed"
				item.Problem = makeProblem("permission", "AI 模型检测权限已关闭，这项检测尚未提交", "not_started", true)
			} else if err != nil {
				return err
			}
			_, err = tx.Exec(ctx, `UPDATE ai_detection_tasks SET status=$4, problem=$5 WHERE user_id=$1 AND workspace_id=$2 AND request_id=$3`, item.Owner.UserID, item.Owner.WorkspaceID, item.RequestID, item.Status, item.Problem)
			return err
		})
	}
	_, err := r.db.Exec(ctx, `UPDATE ai_detection_tasks SET status=$4, report_id=$5, problem=$6, message=$7 WHERE user_id=$1 AND workspace_id=$2 AND request_id=$3`, item.Owner.UserID, item.Owner.WorkspaceID, item.RequestID, item.Status, item.ReportID, item.Problem, item.Message)
	return err
}
