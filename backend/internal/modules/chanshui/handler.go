package chanshui

import (
	"context"
	"encoding/json"
	"errors"
	"html"
	"io"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"transithub/backend/internal/modules/connection_health"
	"transithub/backend/internal/shared/authctx"
)

const WorkspaceHeader = "X-Chanshui-Workspace"
const sessionCookie = "transithub_chanshui_session"

func RegisterRoutes(mux *http.ServeMux, s *Service) {
	mux.Handle("/api/chanshui", s)
	mux.Handle("/api/chanshui/", s)
}
func reply(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}
func fail(w http.ResponseWriter, err error) {
	p := asProblem(err)
	if p.Status < 400 {
		p.Status = 503
	}
	if p.Status == 429 {
		w.Header().Set("Retry-After", "1")
	}
	reply(w, p.Status, p)
}
func decode(r *http.Request, dst any) error {
	r.Body = http.MaxBytesReader(nil, r.Body, 128*1024)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(dst); err != nil {
		return problem(422, "input", "输入格式不正确或超过128KiB，请检查填写内容后重试；原值没有被修改")
	}
	var tail any
	if err := decoder.Decode(&tail); err != io.EOF {
		return problem(422, "input", "输入只能包含一份JSON，请检查后重试；原值没有被修改")
	}
	return nil
}
func (s *Service) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	user, _ := authctx.UserID(r.Context())
	if user == "" {
		fail(w, problem(401, "login", "登录已失效，请重新登录后打开模型检测"))
		return
	}
	path := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/chanshui"), "/")
	if path == "session" || path == "session/clear" {
		if r.Method != http.MethodPost {
			w.WriteHeader(405)
			return
		}
		if path == "session" && !s.cfg.ChanshuiEnabled {
			fail(w, disabled())
			return
		}
		parts := strings.Fields(r.Header.Get("Authorization"))
		cookie := &http.Cookie{Name: sessionCookie, Path: "/chanshui", HttpOnly: true, SameSite: http.SameSiteStrictMode, Secure: isHTTPS(r)}
		if path == "session/clear" {
			cookie.MaxAge = -1
			cookie.Expires = time.Unix(1, 0)
		} else {
			if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") {
				fail(w, problem(401, "login", "没有可用的登录信息，请重新登录后打开模型检测"))
				return
			}
			cookie.Value = parts[1]
		}
		http.SetCookie(w, cookie)
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if !s.cfg.ChanshuiEnabled {
		fail(w, disabled())
		return
	}
	owner, err := s.owner(r.Context(), user)
	if err != nil {
		fail(w, err)
		return
	}
	if values := r.Header.Values(WorkspaceHeader); len(values) != 1 || strings.TrimSpace(values[0]) != owner.WorkspaceID {
		fail(w, problem(409, "workspace", "页面所属工作区已切换或尚未确认，请重新打开模型检测后重试；本次操作没有保存或发送检测请求"))
		return
	}
	parts := strings.Split(path, "/")
	if path == "targets" && r.Method == http.MethodGet {
		for _, parameter := range strings.Split(r.URL.RawQuery, "&") {
			name, _, _ := strings.Cut(parameter, "=")
			name, err := url.QueryUnescape(name)
			if err != nil || name != "catalog" {
				continue
			}
			query, err := url.ParseQuery(r.URL.RawQuery)
			values := query["catalog"]
			if err != nil || len(values) != 1 || values[0] != "1" {
				fail(w, problem(422, "input", "读取分组账号的选项不正确，请重新打开模型检测后更新名单；本次没有开始检测"))
				return
			}
			reader, ok := s.targets.(interface {
				ListAuditCatalog(context.Context, string, string) (connection_health.AuditCatalog, error)
			})
			if !ok {
				fail(w, problem(503, "catalog", "当前后端版本不能读取独立分组账号名单，请完成整站升级后重试；没有开始检测"))
				return
			}
			catalog, e := reader.ListAuditCatalog(r.Context(), owner.UserID, owner.WorkspaceID)
			if e != nil {
				status := 503
				message := "读取分组和账号失败，后端没有返回可安全展示的具体原因，请检查本次名单读取的后端日志后重试；没有开始检测"
				var detail *connection_health.AuditCatalogError
				if errors.As(e, &detail) {
					status = detail.Status
					message = detail.Message
				}
				fail(w, problem(status, "catalog", message))
				return
			}
			if catalog.WorkspaceID != owner.WorkspaceID {
				fail(w, problem(409, "catalog", "返回的分组账号名单与这次工作区不一致，请重新选择工作区后重试；本次没有返回名单或开始检测"))
				return
			}
			reply(w, 200, map[string]any{"catalog": catalog})
			return
		}
		items, e := s.targets.ListAuditTargets(r.Context(), owner.UserID)
		if e != nil {
			fail(w, problem(503, "account", e.Error()))
			return
		}
		reply(w, 200, map[string]any{"items": items})
		return
	}
	if len(parts) == 3 && parts[0] == "targets" && (parts[2] == "context" || parts[2] == "models") {
		s.targetInfo(w, r, owner, parts[1], parts[2])
		return
	}
	s.taskRoute(w, r, owner, parts)
}

func isHTTPS(r *http.Request) bool {
	if forwarded := strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")); forwarded != "" {
		return strings.EqualFold(forwarded, "https")
	}
	return r.TLS != nil
}

func disabled() *Problem {
	return problem(503, "configuration", "当前实例仅提供接口，不能运行检测；请打开正常调度站实例。原调度功能不受影响")
}

func (s *Service) newProxy() *httputil.ReverseProxy {
	return &httputil.ReverseProxy{
		Transport: s.runtime.client.Transport,
		Rewrite: func(p *httputil.ProxyRequest) {
			p.SetURL(s.runtime.target)
			p.Out.URL.Path = strings.TrimPrefix(p.In.URL.Path, "/chanshui")
			p.Out.URL.RawPath = ""
			p.Out.Host = p.In.Host // preserve Origin/Host matching in the author server
			for _, header := range []string{"Cookie", "Authorization", "CF-Connecting-IP", "X-Real-IP"} {
				p.Out.Header.Del(header)
			}
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, _ error) {
			if r.Method == http.MethodGet || r.Method == http.MethodHead {
				fail(w, problem(502, "proxy", "读取检测程序响应中断，请检查检测服务日志后重新打开页面；没有再次发送检测请求"))
			} else {
				fail(w, unknownSubmission("转发到检测程序后未收到响应"))
			}
		},
	}
}

func (s *Service) StaticHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cookie, e := r.Cookie(sessionCookie)
		if e != nil || s.auth == nil || cookie.Value == "" {
			rejectPage(w)
			return
		}
		if user, e := s.auth.CurrentUser(r.Context(), cookie.Value); e != nil || user.ID == "" {
			rejectPage(w)
			return
		}
		path := strings.TrimPrefix(r.URL.Path, "/chanshui")
		if strings.Contains(path, "..") || strings.ContainsRune(path, '\x00') || strings.HasPrefix(path, "/docs") || strings.HasPrefix(path, "/admin") || path == "/api/v1" || strings.HasPrefix(path, "/api/v1/") {
			http.NotFound(w, r)
			return
		}
		if !s.cfg.ChanshuiEnabled {
			fail(w, disabled())
			return
		}
		if strings.HasPrefix(path, "/api/") {
			if e := s.runtime.ensure(r.Context()); e != nil {
				fail(w, e)
				return
			}
			s.proxy.ServeHTTP(w, r)
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.WriteHeader(405)
			return
		}
		page := false
		switch strings.TrimSuffix(path, "/") {
		case "", "/index.html":
			path, page = "/index.html", true
		case "/history", "/history.html":
			path, page = "/history.html", true
		}
		clean := filepath.Join(s.webDir, filepath.FromSlash(strings.TrimPrefix(path, "/")))
		resolved, e := filepath.EvalSymlinks(clean)
		if e != nil || !within(s.webDir, resolved) {
			http.NotFound(w, r)
			return
		}
		info, e := os.Stat(resolved)
		if e != nil || !info.Mode().IsRegular() {
			http.NotFound(w, r)
			return
		}
		if page {
			if e := s.runtime.ensure(r.Context()); e != nil {
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				w.Header().Set("Cache-Control", "no-store")
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = io.WriteString(w, `<!doctype html><html lang="zh-CN"><head><meta charset="utf-8"><title>模型检测</title></head><body><p>`+
					html.EscapeString(asProblem(e).Message)+`</p><p>请关闭弹窗后重新打开。</p></body></html>`)
				return
			}
		}
		if strings.Contains(path, "/_next/") {
			w.Header().Set("Cache-Control", "private, max-age=31536000, immutable")
		} else {
			w.Header().Set("Cache-Control", "no-cache")
		}
		w.Header().Set("Content-Security-Policy", "frame-ancestors 'self'")
		http.ServeFile(w, r, resolved)
	})
}

func rejectPage(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
	fail(w, problem(401, "login", "请先登录调度站，再打开模型检测页面；没有启动检测"))
}
