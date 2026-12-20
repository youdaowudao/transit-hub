package ai_call

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"transithub/backend/internal/modules/chanshui"
	"transithub/backend/internal/shared/authctx"
)

var requestIDPattern = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,128}$`)

func RegisterRoutes(mux *http.ServeMux, s *Service) {
	// Normal Hub login is required by the server for these settings routes.
	mux.HandleFunc("GET /api/settings/ai-call", s.settings)
	mux.HandleFunc("PUT /api/settings/ai-call", s.settings)
	// Each machine endpoint validates the independent credential and workspace.
	mux.HandleFunc("GET /api/ai/detection-targets", s.targets)
	mux.HandleFunc("POST /api/ai/detections", s.create)
	mux.HandleFunc("GET /api/ai/detections/{requestId}", s.get)
	mux.HandleFunc("GET /api/ai/reports", s.history)
	mux.HandleFunc("GET /api/ai/reports/{reportId}", s.historyReport)
	mux.HandleFunc("GET /api/ai/reports/{reportId}/vision.png", s.historyImage)
}

func reply(w http.ResponseWriter, status int, data any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(data)
}

func fail(w http.ResponseWriter, status int, p *chanshui.Problem) { reply(w, status, p) }

func readJSON(w http.ResponseWriter, r *http.Request, dst any) bool {
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10))
	d.DisallowUnknownFields()
	var tail any
	if d.Decode(dst) != nil || d.Decode(&tail) != io.EOF {
		fail(w, 422, makeProblem("input", "请求格式无效，请检查已公开的业务参数后重试；未提交检测", "not_started", true))
		return false
	}
	return true
}

func (s *Service) machine(w http.ResponseWriter, r *http.Request) bool {
	values := r.Header.Values("Authorization")
	if len(values) == 1 {
		parts := strings.Fields(values[0])
		if len(parts) == 2 && strings.EqualFold(parts[0], "Bearer") && s.authorized(parts[1]) {
			return true
		}
	}
	fail(w, 401, makeProblem("authentication", "AI 调用凭证无效或服务尚未配置，请联系人类管理员检查独立调用配置；未执行操作", "not_started", false))
	return false
}

func (s *Service) owner(w http.ResponseWriter, r *http.Request, workspace string) (chanshui.Owner, bool) {
	owner := chanshui.Owner{UserID: s.user, WorkspaceID: workspace}
	if workspace == "" || len(workspace) > 128 {
		fail(w, 422, makeProblem("workspace", "请提供有效的工作区编号", "not_started", true))
		return owner, false
	}
	enabled, err := s.store.enabled(r.Context(), owner)
	if err != nil {
		fail(w, 503, makeProblem("permission", "读取 AI 调用权限失败，请检查调度站数据库后重试；未执行操作", "not_started", true))
		return owner, false
	}
	if !enabled {
		fail(w, 403, makeProblem("permission", "该工作区未开启 AI 模型检测权限，请联系人类管理员打开 AI 调用开关；未执行操作", "not_started", false))
		return owner, false
	}
	return owner, true
}

func (s *Service) settings(w http.ResponseWriter, r *http.Request) {
	user, ok := authctx.UserID(r.Context())
	if !ok || user == "" {
		fail(w, 401, makeProblem("login", "请登录调度站后设置 AI 调用权限", "not_started", true))
		return
	}
	current, err := s.workspace.RequireCurrentID(r.Context(), user)
	if err != nil || current == "" {
		fail(w, 409, makeProblem("workspace", "请先选择工作区，再打开 AI 调用设置", "not_started", true))
		return
	}
	owner := chanshui.Owner{UserID: user, WorkspaceID: current}
	if r.Method == http.MethodPut {
		var input struct {
			WorkspaceID string `json:"workspaceId"`
			Enabled     *bool  `json:"enabled"`
		}
		if !readJSON(w, r, &input) {
			return
		}
		if input.WorkspaceID != current || input.Enabled == nil {
			fail(w, 409, makeProblem("workspace", "工作区已变化或缺少开关状态，请刷新设置后重试；原值未保存", "not_started", true))
			return
		}
		if err := s.store.setEnabled(r.Context(), owner, *input.Enabled); err != nil {
			if errors.Is(err, errDisabled) {
				fail(w, 422, makeProblem("workspace", "AI 模型检测仅支持 Sub2API 工作区，请选择对应工作区；原值未保存", "not_started", true))
				return
			}
			fail(w, 503, makeProblem("storage", "保存 AI 调用权限失败，请检查调度站数据库并刷新页面确认实际状态", "unknown", false))
			return
		}
	}
	enabled, err := s.store.enabled(r.Context(), owner)
	if err != nil {
		fail(w, 503, makeProblem("storage", "读取 AI 调用设置失败，请检查调度站数据库后刷新", "not_started", true))
		return
	}
	reply(w, 200, map[string]any{"workspaceId": current, "enabled": enabled, "configured": s.configured() && user == s.user, "userId": user})
}

func (s *Service) create(w http.ResponseWriter, r *http.Request) {
	if !s.machine(w, r) {
		return
	}
	var input struct {
		WorkspaceID string `json:"workspaceId"`
		RequestID   string `json:"requestId"`
		chanshui.AIDetectionInput
	}
	if !readJSON(w, r, &input) {
		return
	}
	owner, ok := s.owner(w, r, input.WorkspaceID)
	if !ok {
		return
	}
	if !requestIDPattern.MatchString(input.RequestID) {
		fail(w, 422, makeProblem("requestId", "请提供唯一任务编号（1–128 位字母、数字、下划线或连字符），重试相同提交请继续使用原编号", "not_started", true))
		return
	}
	if err := input.AIDetectionInput.Normalize(); err != nil {
		fail(w, 422, safeProblem(err))
		return
	}
	item, err := s.store.enqueue(r.Context(), task{Owner: owner, RequestID: input.RequestID, AIDetectionInput: input.AIDetectionInput})
	switch {
	case errors.Is(err, errDisabled):
		fail(w, 403, makeProblem("permission", "AI 模型检测权限已关闭，未提交任务", "not_started", false))
	case errors.Is(err, errConflict):
		fail(w, 409, makeProblem("requestId", "此任务编号已用于不同的检测参数，请查询原任务或使用新的编号", "not_started", true))
	case errors.Is(err, errQueueFull):
		fail(w, 429, makeProblem("queue", "检测等待队列已满，请等待已有任务结束，再使用原编号提交", "not_started", true))
	case err != nil:
		fail(w, 503, makeProblem("storage", "无法确认任务是否已加入队列，请使用原编号查询或重新提交同一请求", "unknown", true))
	default:
		s.signal()
		reply(w, 202, item)
	}
}

func (s *Service) get(w http.ResponseWriter, r *http.Request) {
	if !s.machine(w, r) {
		return
	}
	owner, ok := s.owner(w, r, r.URL.Query().Get("workspaceId"))
	if !ok {
		return
	}
	id := r.PathValue("requestId")
	if !requestIDPattern.MatchString(id) {
		fail(w, 422, makeProblem("requestId", "任务编号无效，请核对原提交编号", "not_started", true))
		return
	}
	item, err := s.store.get(r.Context(), owner, id)
	if errors.Is(err, pgx.ErrNoRows) {
		fail(w, 404, makeProblem("task", "指定工作区中没有此任务，请检查原编号", "not_started", true))
		return
	}
	if err != nil {
		fail(w, 503, safeProblem(err))
		return
	}
	result := struct {
		task
		Report      json.RawMessage   `json:"report,omitempty"`
		ReportError *chanshui.Problem `json:"reportError,omitempty"`
	}{task: item}
	if item.ReportID != "" {
		report, err := s.detector.ReadAIReport(r.Context(), item.ReportID)
		if err != nil {
			result.ReportError = safeProblem(err)
		} else {
			result.Report = report
			if status := reportStatus(report); status != "" {
				result.Status = status
			}
		}
	}
	reply(w, 200, result)
}

func (s *Service) targets(w http.ResponseWriter, r *http.Request) {
	if !s.machine(w, r) {
		return
	}
	owner, ok := s.owner(w, r, r.URL.Query().Get("workspaceId"))
	if !ok {
		return
	}
	catalog, err := s.detector.AICatalog(r.Context(), owner)
	if err != nil {
		writeDetectorError(w, err)
		return
	}
	reply(w, 200, catalog)
}

func (s *Service) history(w http.ResponseWriter, r *http.Request) {
	if !s.machine(w, r) {
		return
	}
	owner, ok := s.owner(w, r, r.URL.Query().Get("workspaceId"))
	if !ok {
		return
	}
	to := time.Now().UTC().Add(time.Second)
	from := to.Add(-30 * 24 * time.Hour)
	for _, part := range []struct {
		name  string
		value *time.Time
	}{{"from", &from}, {"to", &to}} {
		if raw := r.URL.Query().Get(part.name); raw != "" {
			value, err := time.Parse(time.RFC3339, raw)
			if err != nil {
				fail(w, 422, makeProblem("time", "时间范围请使用 RFC3339 格式并带时区，例如 2026-12-20T00:00:00+09:00", "not_started", true))
				return
			}
			*part.value = value
		}
	}
	if !from.Before(to) {
		fail(w, 422, makeProblem("time", "开始时间必须早于结束时间，请修改时间范围", "not_started", true))
		return
	}
	reports, err := s.detector.AIHistory(r.Context(), owner, from, to)
	if err != nil {
		writeDetectorError(w, err)
		return
	}
	reply(w, 200, map[string]any{"reports": reports})
}

func (s *Service) historyReport(w http.ResponseWriter, r *http.Request) {
	if !s.machine(w, r) {
		return
	}
	owner, ok := s.owner(w, r, r.URL.Query().Get("workspaceId"))
	if !ok {
		return
	}
	report, err := s.detector.AIHistoryReport(r.Context(), owner, r.PathValue("reportId"))
	if err != nil {
		writeDetectorError(w, err)
		return
	}
	reply(w, 200, report)
}

func writeDetectorError(w http.ResponseWriter, err error) {
	p := safeProblem(err)
	status := p.Status
	if status < 400 {
		status = 503
	}
	fail(w, status, p)
}

func (s *Service) historyImage(w http.ResponseWriter, r *http.Request) {
	if !s.machine(w, r) {
		return
	}
	owner, ok := s.owner(w, r, r.URL.Query().Get("workspaceId"))
	if !ok {
		return
	}
	data, err := s.detector.AIHistoryImage(r.Context(), owner, r.PathValue("reportId"))
	if err != nil {
		writeDetectorError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "image/png")
	_, _ = w.Write(data)
}
