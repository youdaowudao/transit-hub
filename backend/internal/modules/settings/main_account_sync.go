package settings

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/jackc/pgx/v5"
	"net/http"
	"time"
	"transithub/backend/internal/shared/authctx"
	"transithub/backend/internal/shared/httpjson"
	"transithub/backend/internal/shared/workspacescope"
)

type MainAccountSyncConfig struct {
	Enabled         bool `json:"enabled"`
	IntervalMinutes int  `json:"intervalMinutes"`
}
type MainAccountSyncRecord struct {
	StartedAt            time.Time  `json:"startedAt"`
	FinishedAt           *time.Time `json:"finishedAt,omitempty"`
	LastSuccessAt        *time.Time `json:"lastSuccessAt,omitempty"`
	Error                string     `json:"error,omitempty"`
	Updated              int        `json:"updated"`
	Registered           int        `json:"registered"`
	Verified             int        `json:"verified"`
	VerificationFailures int        `json:"verificationFailures"`
	Failures             int        `json:"failures"`
}
type MainAccountSyncWorkspace struct {
	workspacescope.Scope
	MainAccountSyncConfig
	Latest  *MainAccountSyncRecord `json:"latest,omitempty"`
	Problem string                 `json:"problem,omitempty"`
}

var errAccountSyncInput = errors.New("请选择是否开启同步，并填写 10 到 360 之间的整数分钟。")

func decodeAccountSync(raw []byte) (MainAccountSyncConfig, error) {
	if len(raw) == 0 {
		return MainAccountSyncConfig{true, 30}, nil
	}
	var v struct {
		Enabled         *bool
		IntervalMinutes int
	}
	if json.Unmarshal(raw, &v) != nil || v.Enabled == nil || v.IntervalMinutes < 10 || v.IntervalMinutes > 360 {
		return MainAccountSyncConfig{}, errAccountSyncInput
	}
	return MainAccountSyncConfig{*v.Enabled, v.IntervalMinutes}, nil
}
func (s *Service) ListAccountSyncWorkspaces(ctx context.Context) ([]MainAccountSyncWorkspace, error) {
	rows, err := s.repository.db.Query(ctx, `SELECT a.user_id,a.id,a.created_at,s.settings->'mainAccountSync' FROM admin_accounts a LEFT JOIN strategy_settings s ON s.user_id=a.user_id AND s.admin_account_id=a.id WHERE a.platform='sub2api' ORDER BY a.user_id,a.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []MainAccountSyncWorkspace
	for rows.Next() {
		var v MainAccountSyncWorkspace
		var stamp time.Time
		var raw []byte
		if err = rows.Scan(&v.UserID, &v.AdminAccountID, &stamp, &raw); err != nil {
			return nil, err
		}
		v.CreatedAt = stamp.Format(time.RFC3339Nano)
		v.MainAccountSyncConfig, err = decodeAccountSync(raw)
		if err != nil {
			v.Problem = err.Error()
		}
		result = append(result, v)
	}
	return result, rows.Err()
}
func (s *Service) AccountSyncWorkspace(ctx context.Context, scope workspacescope.Scope, current bool) (MainAccountSyncWorkspace, error) {
	item := MainAccountSyncWorkspace{Scope: scope}
	if !validMainCheckScope(scope) {
		return item, workspacescope.ErrChanged
	}
	if current {
		if err := workspacescope.Resolve(ctx, s.repository.db, scope); err != nil {
			return item, err
		}
	}
	var created time.Time
	var raw []byte
	err := s.repository.db.QueryRow(ctx, `SELECT a.created_at,s.settings->'mainAccountSync' FROM admin_accounts a LEFT JOIN strategy_settings s ON s.user_id=a.user_id AND s.admin_account_id=a.id WHERE a.user_id=$1 AND a.id=$2 AND a.platform='sub2api'`, scope.UserID, scope.AdminAccountID).Scan(&created, &raw)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && created.Format(time.RFC3339Nano) != scope.CreatedAt {
		return item, workspacescope.ErrChanged
	}
	if err != nil {
		return item, err
	}
	item.MainAccountSyncConfig, err = decodeAccountSync(raw)
	if err != nil {
		item.Problem = err.Error()
	}
	return item, nil
}

type AccountSyncRecent interface {
	RecentSync(context.Context, workspacescope.Scope) (*MainAccountSyncRecord, error)
}

func RegisterMainAccountSyncRoutes(mux *http.ServeMux, s *Service, recent AccountSyncRecent) {
	const path = "/api/settings/main-account-sync"
	mux.HandleFunc("GET "+path, func(w http.ResponseWriter, req *http.Request) {
		ctx := req.Context()
		user, ok := authctx.UserID(ctx)
		if !ok {
			httpjson.WriteError(w, 401, "auth.errors.unauthorized")
			return
		}
		scope := workspacescope.Scope{UserID: user, AdminAccountID: req.URL.Query().Get("workspaceAdminAccountId"), CreatedAt: req.URL.Query().Get("workspaceCreatedAt")}
		item, err := s.AccountSyncWorkspace(ctx, scope, true)
		if err != nil {
			writeMainAccountCheckError(w, err, false)
			return
		}
		item.Latest, err = recent.RecentSync(ctx, scope)
		if err != nil {
			item.Problem = "无法读取最近同步结果，请检查调度站 Redis 后重试。"
		}
		if err = workspacescope.Resolve(ctx, s.repository.db, scope); err != nil {
			writeMainAccountCheckError(w, err, false)
			return
		}
		httpjson.Write(w, 200, item)
	})
	mux.HandleFunc("PUT "+path, func(w http.ResponseWriter, req *http.Request) {
		user, ok := authctx.UserID(req.Context())
		if !ok {
			httpjson.WriteError(w, 401, "auth.errors.unauthorized")
			return
		}
		var reqBody struct {
			workspacescope.Scope
			Enabled  *bool `json:"enabled"`
			Interval int   `json:"intervalMinutes"`
		}
		if _, err := httpjson.DecodeStrictObject(w, req, &reqBody); err != nil || reqBody.Enabled == nil || reqBody.Interval < 10 || reqBody.Interval > 360 {
			httpjson.WriteError(w, 400, errAccountSyncInput.Error())
			return
		}
		reqBody.UserID = user
		cfg := MainAccountSyncConfig{*reqBody.Enabled, reqBody.Interval}
		if err := s.saveInventoryScheduleConfig(req.Context(), reqBody.Scope, "mainAccountSync", cfg); err != nil {
			writeMainAccountCheckError(w, err, true)
			return
		}
		httpjson.Write(w, 200, MainAccountSyncWorkspace{Scope: reqBody.Scope, MainAccountSyncConfig: cfg})
	})
}
