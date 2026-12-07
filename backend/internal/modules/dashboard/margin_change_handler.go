package dashboard

import (
	"errors"
	"net/http"
	"time"
	"unicode/utf8"

	"transithub/backend/internal/shared/authctx"
	"transithub/backend/internal/shared/httpjson"
	"transithub/backend/internal/shared/workspacescope"
)

// writeMarginError 返回 {message, reason}：message 是错误类别，reason 是页面直接显示的一句白话。
func writeMarginError(w http.ResponseWriter, status int, message, reason string) {
	httpjson.Write(w, status, map[string]string{"message": message, "reason": reason})
}

// marginChange 处理 GET /api/dashboard/margin-change?mode=…&workspaceAdminAccountId=…&workspaceCreatedAt=…。
func (h *Handler) marginChange(w http.ResponseWriter, r *http.Request) {
	userID, ok := authctx.UserID(r.Context())
	if !ok {
		httpjson.WriteError(w, http.StatusUnauthorized, "auth.errors.unauthorized")
		return
	}
	query := r.URL.Query()
	scope := workspacescope.Scope{UserID: userID, AdminAccountID: query.Get("workspaceAdminAccountId"), CreatedAt: query.Get("workspaceCreatedAt")}
	mode := query.Get("mode")
	for key, values := range query {
		if (key != "mode" && key != "workspaceAdminAccountId" && key != "workspaceCreatedAt") || len(values) != 1 {
			if key == "mode" {
				writeMarginError(w, http.StatusBadRequest, ErrorMarginInvalidMode, errMarginInvalidModeMsg)
				return
			}
			writeMarginError(w, http.StatusBadRequest, ErrorMarginInvalidWorkspace, "利润率对比只接受对比方式、工作区编号和原创建时间，不能包含额外或重复的参数；请重新打开当前工作区后再读取。")
			return
		}
	}
	if mode != MarginModeTodayVs7d && mode != MarginMode7dVsPrev7d {
		writeMarginError(w, http.StatusBadRequest, ErrorMarginInvalidMode, errMarginInvalidModeMsg)
		return
	}
	_, timeErr := time.Parse(time.RFC3339Nano, scope.CreatedAt)
	if scope.AdminAccountID == "" || utf8.RuneCountInString(scope.AdminAccountID) > 128 || len(scope.CreatedAt) > 64 || timeErr != nil {
		writeMarginError(w, http.StatusBadRequest, ErrorMarginInvalidWorkspace, "工作区编号或创建时间缺失、格式不正确；请重新读取当前工作区后再读取利润率对比。")
		return
	}
	response, err := h.metricsService.MarginChange(r.Context(), scope, mode)
	if err != nil {
		writeMarginChangeError(w, r, scope, err)
		return
	}
	httpjson.Write(w, http.StatusOK, response)
}

func writeMarginChangeError(w http.ResponseWriter, r *http.Request, scope workspacescope.Scope, err error) {
	if r.Context().Err() != nil && errors.Is(err, r.Context().Err()) {
		w.WriteHeader(499)
		return
	}
	var readErr *marginReadError
	var reqErr requestError
	switch {
	case errors.Is(err, ErrMarginInvalidMode):
		writeMarginError(w, http.StatusBadRequest, ErrorMarginInvalidMode, errMarginInvalidModeMsg)
	case errors.Is(err, ErrMarginTodayIncomplete):
		writeMarginError(w, http.StatusUnprocessableEntity, ErrorMarginTodayIncomplete, ErrMarginTodayIncomplete.Error()+"。")
	case errors.Is(err, workspacescope.ErrChanged):
		writeMarginError(w, http.StatusConflict, ErrorMarginWorkspaceChanged, "工作区已变化，这次利润率对比已丢弃。请重新读取当前工作区后，再点“重新读取”。")
	case errors.Is(err, ErrOperatingInsightsUnavailable):
		writeMarginError(w, http.StatusServiceUnavailable, ErrorMarginUnavailable, "本站的只读服务暂时不可用，请稍后点“重新读取”。")
	case errors.Is(err, requestError(ErrorAdminOnly)):
		writeMarginError(w, http.StatusForbidden, ErrorAdminOnly, adminSessionReason+"。处理后点“重新读取”。")
	case errors.As(err, &readErr):
		writeMarginError(w, http.StatusBadGateway, ErrorMarginReadFailed, readErr.Reason())
	case errors.As(err, &reqErr):
		writeError(w, err)
	default:
		wrapped := newMarginReadError("检查工作区或取得主站登录状态", scope.AdminAccountID, err)
		writeMarginError(w, http.StatusBadGateway, ErrorMarginReadFailed, wrapped.Reason())
	}
}
