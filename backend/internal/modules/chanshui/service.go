package chanshui

import (
	"context"
	"log"
	"net/http/httputil"
	"os"
	"path/filepath"
	"sync"
	"time"

	"transithub/backend/internal/config"
	"transithub/backend/internal/modules/auth"
	"transithub/backend/internal/modules/connection_health"
)

type WorkspaceResolver interface {
	RequireCurrentID(context.Context, string) (string, error)
}

type TargetReader interface {
	ListAuditTargets(context.Context, string) ([]connection_health.AuditTarget, error)
	ResolveAuditContext(context.Context, string, string, string, bool) (connection_health.AuditContext, error)
}

type sessionAuthenticator interface {
	CurrentUser(context.Context, string) (auth.CurrentUser, error)
}

type Service struct {
	cfg       config.Config
	workspace WorkspaceResolver
	targets   TargetReader
	auth      sessionAuthenticator
	webDir    string
	runtime   *authorRuntime
	proxy     *httputil.ReverseProxy
	reports   reportRepository

	ctx     context.Context
	cancel  context.CancelFunc
	workers sync.WaitGroup
	mu      sync.Mutex // protects batch changes and new worker admission at shutdown
	batches map[string]*Batch
}

func projectDir() string {
	cwd, _ := os.Getwd()
	if filepath.Base(cwd) == "backend" {
		cwd = filepath.Dir(cwd)
	}
	return cwd
}

func NewService(cfg config.Config, workspace WorkspaceResolver, targets TargetReader) *Service {
	if cfg.APIOnly {
		cfg.ChanshuiEnabled = false
	}
	if cfg.ChanshuiSystemdManager == "" {
		if os.Geteuid() == 0 {
			cfg.ChanshuiSystemdManager = "system"
		} else {
			cfg.ChanshuiSystemdManager = "user"
		}
	}
	root := projectDir()
	binary := cfg.ChanshuiBinaryPath
	if binary == "" {
		binary = filepath.Join(root, "chanshui/.artifacts/bin/transithub-chanshui")
	}
	data := cfg.ChanshuiDataDir
	if data == "" {
		data = filepath.Join(root, "data/chanshui")
	}
	web := cfg.ChanshuiWebDir
	if web == "" {
		web = filepath.Join(root, "chanshui/web/out-build")
	}
	binary, _ = filepath.Abs(binary)
	data, _ = filepath.Abs(data)
	web, _ = filepath.Abs(web)
	runtime := newAuthorRuntime(RuntimeConfig{
		BinaryPath: binary, DataDir: data, ProjectDir: root, WebDir: web,
		Manager: cfg.ChanshuiSystemdManager, AllowPrivateTargets: cfg.ChanshuiTestAllowPrivateTargets,
	})
	ctx, cancel := context.WithCancel(context.Background())
	s := &Service{cfg: cfg, workspace: workspace, targets: targets, webDir: web, runtime: runtime, ctx: ctx, cancel: cancel, batches: map[string]*Batch{}}
	s.proxy = s.newProxy()
	return s
}

// SetMaintenanceGuard 让检测程序只在没有升级、重启或回滚时启动。
func (s *Service) SetMaintenanceGuard(guard func(ctx context.Context, start func()) error) {
	s.runtime.outsideMaintenance = guard
}

func (s *Service) SetSessionAuthenticator(auth sessionAuthenticator) { s.auth = auth }

// StartMaintenance is called by the running server, not by the constructor or
// request tests. It also reaps an idle instance inherited after a Hub restart.
func (s *Service) StartMaintenance() {
	if !s.cfg.ChanshuiEnabled {
		return
	}
	s.workers.Add(1)
	go func() {
		defer s.workers.Done()
		ticker := time.NewTicker(time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-s.ctx.Done():
				return
			case now := <-ticker.C:
				if err := s.runtime.stopIfIdle(s.ctx, now); err != nil && s.ctx.Err() == nil {
					log.Printf("chanshui idle stop: %v", err)
				}
			}
		}
	}()
}

func (s *Service) Shutdown(ctx context.Context) error {
	s.mu.Lock()
	s.cancel()
	s.mu.Unlock()
	done := make(chan struct{})
	go func() { s.workers.Wait(); close(done) }()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func within(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && rel != ".." && (len(rel) <= 2 || rel[:3] != ".."+string(filepath.Separator))
}

func (s *Service) owner(ctx context.Context, user string) (Owner, error) {
	if user == "" {
		return Owner{}, problem(401, "login", "登录已失效，请重新登录后打开模型检测")
	}
	if s.workspace == nil {
		return Owner{}, problem(409, "workspace", "请先选择自己的工作区，再打开模型检测")
	}
	workspace, err := s.workspace.RequireCurrentID(ctx, user)
	if err != nil || workspace == "" {
		return Owner{}, problem(409, "workspace", "请先选择自己的工作区，再打开模型检测")
	}
	return Owner{user, workspace}, nil
}

type ExpectedContext struct {
	WorkspaceID string `json:"workspaceId"`
	TargetID    string `json:"targetId"`
	GroupID     string `json:"groupId"`
	BaseURL     string `json:"baseURL"`
	Protocol    string `json:"protocol"`
}

func expected(c connection_health.AuditContext) ExpectedContext {
	return ExpectedContext{c.WorkspaceID, c.TargetID, c.GroupID, c.BaseURL, c.Protocol}
}

func credential(c connection_health.AuditContext) Credential {
	scheme := c.Credential.AnthropicAuth
	if scheme == "authorization_bearer" {
		scheme = "bearer"
	}
	return Credential{c.Credential.BaseURL, c.Credential.Key, c.Protocol, scheme}
}

func checkedCredential(c connection_health.AuditContext) (Credential, error) {
	switch c.Credential.AnthropicAuth {
	case "authorization_bearer", "x_api_key":
		return credential(c), nil
	case "":
		if c.Protocol != "anthropic" {
			return credential(c), nil
		}
	}
	return Credential{}, problem(422, "authentication", "无法确认此账号配置的Messages认证方式，请在主站检查API Key或Bearer认证配置后重新打开账号；尚未发送检测请求")
}
