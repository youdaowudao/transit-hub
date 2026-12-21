package ai_call

import (
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"transithub/backend/internal/modules/chanshui"
	"transithub/backend/internal/modules/upstream"
	"transithub/backend/internal/shared/authctx"
)

var requestIDPattern = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,128}$`)

func RegisterRoutes(mux *http.ServeMux, s *Service) {
	// Normal Hub login is required by the server for these settings routes.
	mux.HandleFunc("GET /api/settings/ai-call", s.settings)
	mux.HandleFunc("PUT /api/settings/ai-call", s.settings)
	// Each AI endpoint checks the caller IP and the enabled workspace.
	mux.HandleFunc("GET /api/ai/workspaces", s.workspaces)
	mux.HandleFunc("GET /api/ai/detection-targets", s.targets)
	mux.HandleFunc("GET /api/ai/upstream-groups", s.upstreamGroups)
	mux.HandleFunc("GET /api/ai/upstream-targets", s.upstreamTargets)
	mux.HandleFunc("GET /api/ai/upstream-model-prices", s.upstreamModelPrices)
	mux.HandleFunc("GET /api/ai/upstream-performance", s.upstreamPerformance)
	mux.HandleFunc("POST /api/ai/upstream-billing", s.upstreamBilling)
	mux.HandleFunc("POST /api/ai/main-query", s.mainQuery)
	mux.HandleFunc("POST /api/ai/caddy-query", s.caddyQuery)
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

func (s *Service) allowedWorkspaces(w http.ResponseWriter, r *http.Request, workspace string, read ...bool) ([]authorizedWorkspace, bool) {
	feature := ""
	if len(read) > 0 && read[0] {
		feature = "upstream-read"
	}
	return s.allowedForFeature(w, r, workspace, feature)
}

func (s *Service) allowedForFeature(w http.ResponseWriter, r *http.Request, workspace, feature string) ([]authorizedWorkspace, bool) {
	if (feature == "" && !s.available) || (feature == "upstream-read" && s.upstreamRead == nil) || (feature == "main-read" && !s.mainReadAvailable()) {
		fail(w, 503, makeProblem("configuration", "当前实例无法提供所选 AI 功能，请检查调度站服务配置", "not_started", false))
		return nil, false
	}
	ips := sourceIP(r)
	ip := ips.address()
	if ip == "" {
		fail(w, 403, makeProblem("ip", "无法确认 AI 的真实来源 IP，请检查访问入口或本机反向代理；未执行操作", "not_started", false))
		return nil, false
	}
	if len(workspace) > 128 {
		fail(w, 422, makeProblem("workspace", "工作区编号过长，请查询可用工作区后重试", "not_started", true))
		return nil, false
	}
	var items []authorizedWorkspace
	var err error
	switch feature {
	case "main-read":
		items, err = s.store.mainWorkspaces(r.Context(), ips, workspace)
	case "caddy-read":
		items, err = s.store.caddyWorkspaces(r.Context(), ips, workspace)
	default:
		items, err = s.store.workspaces(r.Context(), ips, workspace, feature == "upstream-read")
	}
	if err != nil {
		fail(w, 503, makeProblem("permission", "读取 AI 调用权限失败，请检查调度站数据库后重试；未执行操作", "not_started", true))
		return nil, false
	}
	if len(items) == 0 {
		fail(w, 403, makeProblem("ip", "当前来源 IP "+ip+" 未获所选 AI 功能权限，请在对应工作区 AI 调用页面允许此 IP 并开启开关；未执行操作", "not_started", false))
		return nil, false
	}
	if feature == "caddy-read" {
		available := items[:0]
		reason := caddyNoSource
		for _, item := range items {
			reason = s.caddyUnavailableReason(item.WorkspaceID, item.CaddyConfig, item.CaddyOrigin, item.CaddyLocalAllowed)
			for _, source := range s.caddySources(item.WorkspaceID, item.CaddyConfig, item.CaddyOrigin, item.CaddyLocalAllowed) {
				if source.Available {
					available = append(available, item)
					break
				}
				if source.Reason != "" {
					reason = source.Reason
				}
			}
		}
		if len(available) == 0 {
			fail(w, 503, makeProblem("configuration", reason+"；未读取日志", "not_started", true))
			return nil, false
		}
		items = available
	}
	return items, true
}

func (s *Service) owner(w http.ResponseWriter, r *http.Request, workspace string, read ...bool) (chanshui.Owner, bool) {
	items, ok := s.allowedWorkspaces(w, r, workspace, read...)
	if !ok {
		return chanshui.Owner{}, false
	}
	if len(items) != 1 {
		fail(w, 409, makeProblem("workspace", "此 IP 可使用多个工作区，请先查询对应功能的 /api/ai/workspaces（上游读取加 feature=upstream-read）并选择工作区", "not_started", true))
		return chanshui.Owner{}, false
	}
	return items[0].Owner, true
}

func (s *Service) workspaces(w http.ResponseWriter, r *http.Request) {
	feature := r.URL.Query().Get("feature")
	if feature != "" && feature != "upstream-read" && feature != "main-read" && feature != "caddy-read" {
		fail(w, 422, makeProblem("feature", "未知功能，请查询模型检测、upstream-read、main-read 或 caddy-read 工作区", "not_started", true))
		return
	}
	items, ok := s.allowedForFeature(w, r, "", feature)
	if !ok {
		return
	}
	reply(w, 200, map[string]any{"workspaces": items})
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
			WorkspaceID            string            `json:"workspaceId"`
			Enabled                *bool             `json:"enabled"`
			UpstreamReadEnabled    *bool             `json:"upstreamReadEnabled"`
			MainReadEnabled        *bool             `json:"mainReadEnabled"`
			MainReadDetailsEnabled *bool             `json:"mainReadDetailsEnabled"`
			CaddyReadEnabled       *bool             `json:"caddyReadEnabled"`
			CaddyConfig            *localCaddyConfig `json:"caddyConfig"`
			AllowedIP              string            `json:"allowedIp"`
			IPSource               string            `json:"ipSource"`
		}
		if !readJSON(w, r, &input) {
			return
		}
		if input.WorkspaceID != current || (input.Enabled == nil && input.UpstreamReadEnabled == nil && input.MainReadEnabled == nil && input.MainReadDetailsEnabled == nil && input.CaddyReadEnabled == nil && input.CaddyConfig == nil) {
			fail(w, 409, makeProblem("workspace", "工作区已变化或缺少开关状态，请刷新设置后重试；原值未保存", "not_started", true))
			return
		}
		ip := allowedIP(input.AllowedIP)
		if input.AllowedIP != "" && ip == "" {
			fail(w, 422, makeProblem("ip", "请填写有效的 AI 来源 IP 地址（IPv4 或 IPv6），启用前必须保存 IP；原值未修改", "not_started", true))
			return
		}
		mode := input.IPSource
		if mode == "" {
			mode = directSource
		}
		if mode != directSource && mode != cloudflareSource {
			fail(w, 422, makeProblem("ip", "请选择直接连接或 Cloudflare Tunnel；原值未修改", "not_started", true))
			return
		}
		main := readPermissionUpdate{Enabled: input.MainReadEnabled, Details: input.MainReadDetailsEnabled, CaddyEnabled: input.CaddyReadEnabled}
		if input.CaddyConfig != nil {
			currentSettings, err := s.store.settings(r.Context(), owner)
			if err != nil {
				fail(w, 503, makeProblem("storage", "读取当前日志源授权失败；原值未保存", "not_started", true))
				return
			}
			_, editable := s.localCaddySettings(current, "", "", currentSettings.CaddyLocalAllowed)
			if !editable {
				fail(w, 422, makeProblem("configuration", "当前工作区使用服务端指定的 Caddy 日志源，请在原配置中调整；原值未保存", "not_started", false))
				return
			}
			input.CaddyConfig.AccessFile = strings.TrimSpace(input.CaddyConfig.AccessFile)
			for i, host := range input.CaddyConfig.Hosts {
				input.CaddyConfig.Hosts[i] = strings.ToLower(strings.TrimSpace(host))
			}
			if _, valid := input.CaddyConfig.source(current); !valid {
				fail(w, 422, makeProblem("configuration", "请填写 /var/log/caddy/ 下的 .log 文件和至少一个有效的主站域名（不含协议或路径）；原值未保存", "not_started", true))
				return
			}
			encoded, _ := json.Marshal(input.CaddyConfig)
			raw := string(encoded)
			main.CaddyConfig = &raw
		}
		if main.Details != nil && *main.Details {
			if !s.mainReadAvailable() {
				fail(w, 422, makeProblem("configuration", "当前服务无法读取主站明细，请检查服务配置；原值未修改", "not_started", false))
				return
			}
			session, exists, err := s.upstreamRead.sessions.StoredSession(r.Context(), owner.UserID, owner.WorkspaceID)
			if err != nil || !exists || session.Platform != upstream.PlatformSub2API || session.BaseURL == "" {
				fail(w, 422, makeProblem("main", "请先配置当前工作区主站连接；原值未修改", "not_started", true))
				return
			}
			if _, err := upstream.WithAIRead(r.Context(), session.BaseURL, true, nil, nil); err != nil {
				fail(w, 422, makeProblem("main", "主站地址格式无效，请先检查工作区主站连接；原值未修改", "not_started", true))
				return
			}
			main.Origin = session.BaseURL
		}
		if err := s.store.updatePermissions(r.Context(), owner, input.Enabled, input.UpstreamReadEnabled, ip, mode, main); err != nil {
			if errors.Is(err, errInvalidMainDetails) {
				fail(w, 422, makeProblem("permission", "请先开启主站运营读取，再开启明细读取；原值未修改", "not_started", true))
				return
			}
			if errors.Is(err, errInvalidPermissionIP) {
				fail(w, 422, makeProblem("ip", "启用 AI 功能必须设置有效来源 IP；原值未修改", "not_started", true))
				return
			}
			if errors.Is(err, errDisabled) {
				fail(w, 422, makeProblem("workspace", "AI 调用仅支持 Sub2API 工作区，请选择对应工作区；原值未保存", "not_started", true))
				return
			}
			fail(w, 503, makeProblem("storage", "保存 AI 调用权限失败，请检查调度站数据库并刷新页面确认实际状态", "unknown", false))
			return
		}
	}
	settings, err := s.store.settings(r.Context(), owner)
	if err != nil {
		fail(w, 503, makeProblem("storage", "读取 AI 调用设置失败，请检查调度站数据库后刷新", "not_started", true))
		return
	}
	detailsEnabled := false
	if settings.MainReadEnabled && settings.MainReadDetailsEnabled && s.mainReadAvailable() {
		session, exists, err := s.upstreamRead.sessions.StoredSession(r.Context(), owner.UserID, owner.WorkspaceID)
		detailsEnabled = err == nil && exists && session.Platform == upstream.PlatformSub2API && settings.MainDetailsOrigin != "" && settings.MainDetailsOrigin == session.BaseURL
	}
	ips := sourceIP(r)
	caddySources := s.caddySources(current, settings.CaddyConfig, settings.CaddyOrigin, settings.CaddyLocalAllowed)
	caddyConfig, caddyConfigEditable := s.localCaddySettings(current, settings.CaddyConfig, settings.CaddyOrigin, settings.CaddyLocalAllowed)
	caddyAvailable := false
	for _, source := range caddySources {
		if source.Available {
			caddyAvailable = true
			break
		}
	}
	caddyReason := ""
	if len(caddySources) == 0 {
		caddyReason = s.caddyUnavailableReason(current, settings.CaddyConfig, settings.CaddyOrigin, settings.CaddyLocalAllowed)
	}
	reply(w, 200, map[string]any{"mainReadEnabled": settings.MainReadEnabled, "mainReadDetailsEnabled": detailsEnabled, "mainReadAvailable": s.mainReadAvailable(), "caddyReadEnabled": settings.CaddyReadEnabled, "caddyReadAvailable": caddyAvailable, "caddySources": caddySources, "caddyReadReason": caddyReason, "caddyConfig": caddyConfig, "caddyConfigEditable": caddyConfigEditable, "workspaceId": current, "enabled": settings.Enabled, "upstreamReadEnabled": settings.UpstreamReadEnabled, "upstreamReadAvailable": s.upstreamRead != nil, "allowedIp": settings.IP, "ipSource": settings.Mode, "directIp": ips.Direct, "cloudflareIp": ips.Cloudflare, "available": s.available})
}

func (s *Service) create(w http.ResponseWriter, r *http.Request) {
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" {
		fail(w, 415, makeProblem("input", "检测提交请使用 application/json 格式；未提交任务", "not_started", true))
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
	presetOmitted := strings.TrimSpace(input.Preset) == ""
	if err := input.AIDetectionInput.Normalize(); err != nil {
		fail(w, 422, safeProblem(err))
		return
	}
	// With an existing request ID, omission means use its original preset.
	// For a new request the repository applies the current default.
	if presetOmitted {
		input.Preset = ""
	}
	item, err := s.store.enqueue(r.Context(), task{Owner: owner, RequestID: input.RequestID, AIDetectionInput: input.AIDetectionInput}, sourceIP(r))
	switch {
	case errors.Is(err, errDisabled):
		fail(w, 403, makeProblem("permission", "AI 模型检测权限或允许的 IP 已变化，请检查设置；未提交任务", "not_started", false))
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
