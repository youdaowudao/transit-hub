package settings

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"transithub/backend/internal/modules/upstream"
	"transithub/backend/internal/shared/authctx"
	"transithub/backend/internal/shared/httpjson"
	"transithub/backend/internal/shared/workspacescope"
)

type NewAPIGroupRegistrationConfig struct {
	Enabled bool   `json:"enabled"`
	Time    string `json:"time"`
}

type NewAPIGroupRegistrationRecord struct {
	ScheduledAt             time.Time                                `json:"scheduledAt"`
	StartedAt               time.Time                                `json:"startedAt"`
	FinishedAt              *time.Time                               `json:"finishedAt,omitempty"`
	Status                  string                                   `json:"status"`
	Reason                  string                                   `json:"reason,omitempty"`
	Next                    string                                   `json:"next,omitempty"`
	NewAPIGroupRegistration *upstream.NewAPIGroupRegistrationSummary `json:"newAPIGroupRegistration,omitempty"`
}

type NewAPIGroupRegistrationRecentReader interface {
	RecentNewAPIGroupRegistration(context.Context, workspacescope.Scope) (*NewAPIGroupRegistrationRecord, error)
}

var errRegistrationTime = errors.New("请输入 00:00 至 23:59 的时间，设置尚未保存。")

func validRegistrationTime(value string) bool {
	at, err := time.Parse("15:04", value)
	return err == nil && at.Format("15:04") == value
}

func decodeNewAPIGroupRegistrationConfig(raw []byte) (NewAPIGroupRegistrationConfig, string) {
	fallback := NewAPIGroupRegistrationConfig{Enabled: true, Time: "05:30"}
	if len(raw) == 0 {
		return fallback, ""
	}
	var input struct {
		Enabled *bool  `json:"enabled"`
		Time    string `json:"time"`
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if !json.Valid(raw) || decoder.Decode(&input) != nil || input.Enabled == nil || !validRegistrationTime(input.Time) {
		fallback.Enabled = false
		return fallback, "原登记设置无法读取，定时登记已暂停。请修正时间并保存。"
	}
	return NewAPIGroupRegistrationConfig{Enabled: *input.Enabled, Time: input.Time}, ""
}

func (s *Service) SaveNewAPIGroupRegistrationConfig(ctx context.Context, scope workspacescope.Scope, config NewAPIGroupRegistrationConfig) error {
	if !validRegistrationTime(config.Time) {
		return errRegistrationTime
	}
	return s.saveInventoryScheduleConfig(ctx, scope, "newAPIGroupRegistrationSchedule", config)
}

func writeRegistrationSettingsError(w http.ResponseWriter, err error, saving bool) {
	var commit *workspacescope.CommitError
	switch {
	case errors.Is(err, workspacescope.ErrChanged):
		httpjson.WriteError(w, http.StatusConflict, workspacescope.ErrChanged.Error())
	case errors.Is(err, errMainAccountCheckPlatform):
		httpjson.WriteError(w, http.StatusBadRequest, "只有 Sub2API 主站支持 New API 分组登记。本次未修改设置，请切换工作区后重试。")
	case errors.Is(err, errRegistrationTime):
		httpjson.WriteError(w, http.StatusBadRequest, errRegistrationTime.Error())
	case errors.As(err, &commit):
		httpjson.WriteError(w, http.StatusServiceUnavailable, "未能确认设置是否保存，请重新读取后再决定是否重试。")
	case saving:
		httpjson.WriteError(w, http.StatusInternalServerError, "登记设置保存失败，"+dailyReportSaveReason(err)+"本次未保存设置，请重新读取后重试。")
	default:
		httpjson.WriteError(w, http.StatusInternalServerError, strings.TrimSuffix(dailyReportSaveReason(err), "。"))
	}
}

func RegisterNewAPIGroupRegistrationRoutes(mux *http.ServeMux, s *Service, recent NewAPIGroupRegistrationRecentReader) {
	const path = "/api/settings/newapi-group-registration"
	mux.HandleFunc("GET "+path, func(w http.ResponseWriter, r *http.Request) {
		user, ok := authctx.UserID(r.Context())
		if !ok {
			httpjson.WriteError(w, http.StatusUnauthorized, "auth.errors.unauthorized")
			return
		}
		query := r.URL.Query()
		if len(query) != 2 || len(query["workspaceAdminAccountId"]) != 1 || len(query["workspaceCreatedAt"]) != 1 {
			httpjson.WriteError(w, http.StatusBadRequest, "读取登记设置需要当前工作区和创建时间，请刷新设置页后重试。")
			return
		}
		scope := workspacescope.Scope{UserID: user, AdminAccountID: query.Get("workspaceAdminAccountId"), CreatedAt: query.Get("workspaceCreatedAt")}
		item, err := s.ReadMainAccountCheckConfig(r.Context(), scope, true)
		if err != nil {
			writeRegistrationSettingsError(w, err, false)
			return
		}
		out := struct {
			workspacescope.Scope
			NewAPIGroupRegistrationConfig
			ConfigError     string                         `json:"configError,omitempty"`
			RecentScheduled *NewAPIGroupRegistrationRecord `json:"recentScheduled"`
			RecentReadError string                         `json:"recentReadError,omitempty"`
		}{Scope: scope, NewAPIGroupRegistrationConfig: item.Registration, ConfigError: item.RegistrationError}
		if recent == nil {
			out.RecentReadError = "Hub 未提供定时登记记录读取服务。请维护人员检查后端配置"
		} else if record, readErr := recent.RecentNewAPIGroupRegistration(r.Context(), scope); readErr != nil {
			out.RecentReadError = "Hub 未能读取完整的定时登记记录，请检查 Redis 连接和记录内容"
		} else {
			out.RecentScheduled = record
		}
		if err = workspacescope.Resolve(r.Context(), s.repository.db, scope); err != nil {
			writeRegistrationSettingsError(w, err, false)
			return
		}
		httpjson.Write(w, http.StatusOK, out)
	})
	mux.HandleFunc("PUT "+path, func(w http.ResponseWriter, r *http.Request) {
		user, ok := authctx.UserID(r.Context())
		if !ok {
			httpjson.WriteError(w, http.StatusUnauthorized, "auth.errors.unauthorized")
			return
		}
		var input struct {
			workspacescope.Scope
			Enabled *bool  `json:"enabled"`
			Time    string `json:"time"`
		}
		if _, err := httpjson.DecodeStrictObject(w, r, &input); err != nil {
			httpjson.WriteError(w, http.StatusBadRequest, "登记设置未保存。"+err.Error())
			return
		}
		if input.Enabled == nil {
			httpjson.WriteError(w, http.StatusBadRequest, "登记设置未保存。请选择是否自动登记 New API 分组后再保存。")
			return
		}
		input.UserID = user
		config := NewAPIGroupRegistrationConfig{Enabled: *input.Enabled, Time: input.Time}
		if err := s.SaveNewAPIGroupRegistrationConfig(r.Context(), input.Scope, config); err != nil {
			writeRegistrationSettingsError(w, err, true)
			return
		}
		httpjson.Write(w, http.StatusOK, input)
	})
}
