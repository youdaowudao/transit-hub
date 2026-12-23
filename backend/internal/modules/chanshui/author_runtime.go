package chanshui

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"time"
)

const (
	startupTimeout = 60 * time.Second
	idleTimeout    = 10 * time.Minute
	startupMessage = "检测程序没有启动成功，这次检测没有提交；请稍后重试。"
	closingMessage = "检测程序正在关闭，这次没有提交，请稍后重试。"

	maintenanceMessage = "系统正在升级、重启或回滚，这次没有提交，请等几分钟再试。"
)

type RuntimeConfig struct {
	BinaryPath, DataDir, WebDir, ProjectDir, Manager string
	AllowPrivateTargets                              bool
}

type unitManager interface {
	state(context.Context) (string, unitJob, bool, error)
	reset(context.Context)
	start(context.Context, RuntimeConfig) error
	stop(context.Context) error
	close()
}

type authorRuntime struct {
	cfg      RuntimeConfig
	target   *url.URL
	client   *http.Client
	connect  func(context.Context) (unitManager, error)
	prepare  func() error
	readyFor time.Duration
	// outsideMaintenance 在升级、重启或回滚期间返回原因且不执行 start，否则刚启动的检测会被停掉。
	outsideMaintenance func(ctx context.Context, start func()) error

	mu         sync.Mutex // serializes access recording, start, and idle stop
	lastAccess time.Time
}

func newAuthorRuntime(cfg RuntimeConfig) *authorRuntime {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	return &authorRuntime{
		cfg: cfg, target: &url.URL{Scheme: "http", Host: detectorAddr},
		client:  &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		connect: func(ctx context.Context) (unitManager, error) { return connectManager(ctx, cfg) },
		prepare: cfg.preparePaths, readyFor: startupTimeout, lastAccess: time.Now(),
		outsideMaintenance: func(_ context.Context, start func()) error { start(); return nil },
	}
}

func (a *authorRuntime) ensure(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, a.readyFor)
	defer cancel()
	if err := a.ensureUnit(ctx); err != nil {
		return err
	}
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()
	for {
		if response, err := a.probe(ctx, "/api/ready"); err == nil {
			response.Body.Close()
			if response.StatusCode == http.StatusOK {
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return startupProblem("等不到检测程序的就绪确认，请检查检测服务日志和本机 8770 端口")
		case <-ticker.C:
		}
	}
}

func startupProblem(detail string) *Problem {
	p := problem(http.StatusServiceUnavailable, "startup", startupMessage)
	p.Detail = detail
	return p
}

func (a *authorRuntime) ensureUnit(ctx context.Context) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.lastAccess = time.Now()
	manager, err := a.connect(ctx)
	if err != nil {
		return startupProblem(err.Error())
	}
	defer manager.close()
	state, job, stopping, err := manager.state(ctx)
	missing := unitMissing(err)
	if err != nil && !missing {
		return startupProblem("读取检测服务状态失败：" + err.Error())
	}
	if stopping || state == "deactivating" {
		return problem(http.StatusServiceUnavailable, "closing", closingMessage)
	}
	if state == "active" || state == "activating" || job.ID != 0 {
		return nil
	}
	if !missing && state != "inactive" && state != "failed" {
		return startupProblem("无法接管当前状态的检测服务（" + state + "），请检查检测服务日志")
	}
	if err := a.prepare(); err != nil {
		return startupProblem(err.Error())
	}
	if !missing {
		manager.reset(ctx)
	}
	if a.outsideMaintenance(ctx, func() { err = manager.start(ctx, a.cfg) }) != nil {
		return problem(http.StatusServiceUnavailable, "maintenance", maintenanceMessage)
	}
	if err != nil {
		return startupProblem("systemd 启动检测服务失败：" + err.Error())
	}
	return nil
}

func (a *authorRuntime) probe(parent context.Context, path string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(parent, http.MethodGet, a.target.String()+path, nil)
	if err != nil {
		return nil, err
	}
	return a.client.Do(req)
}

func (a *authorRuntime) stopIfIdle(ctx context.Context, now time.Time) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	res, err := a.probe(ctx, "/api/health") // health does not count as access
	if err != nil {
		return nil // no local service responding
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil
	}
	var health struct {
		Queued *int `json:"queued_jobs"`
		Active *int `json:"active_jobs"`
	}
	if json.NewDecoder(io.LimitReader(res.Body, 4096)).Decode(&health) != nil || health.Queued == nil || health.Active == nil || *health.Queued != 0 || *health.Active != 0 {
		return nil
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if now.Sub(a.lastAccess) < idleTimeout {
		return nil
	}
	manager, err := a.connect(ctx)
	if err != nil {
		return err
	}
	defer manager.close()
	if err := manager.stop(ctx); err != nil && !unitMissing(err) {
		return err
	}
	return nil
}

func (cfg RuntimeConfig) preparePaths() error {
	for label, filename := range map[string]string{"可执行文件": cfg.BinaryPath, "页面目录": cfg.WebDir} {
		resolved, err := filepath.EvalSymlinks(filename)
		if err != nil {
			return fmt.Errorf("检测%s不可访问，请重新构建或核查路径：%w", label, err)
		}
		if !within(cfg.ProjectDir, resolved) {
			return fmt.Errorf("检测%s指向项目外，请修正部署路径后重试", label)
		}
	}
	info, err := os.Stat(cfg.BinaryPath)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0 || info.Mode().Perm()&0002 != 0 {
		return fmt.Errorf("检测程序不是可执行的普通文件，或允许其他用户修改；请修正权限后重试")
	}
	if info, err := os.Stat(filepath.Join(cfg.WebDir, "index.html")); err != nil || !info.Mode().IsRegular() {
		return fmt.Errorf("检测页面文件缺失，请重新执行整站升级并查看检测构建步骤后重试")
	}
	if !within(cfg.ProjectDir, cfg.DataDir) {
		return fmt.Errorf("检测数据目录必须位于当前项目内，请修正部署配置")
	}
	for parent := cfg.DataDir; ; parent = filepath.Dir(parent) {
		resolved, err := filepath.EvalSymlinks(parent)
		if err == nil {
			if !within(cfg.ProjectDir, resolved) {
				return fmt.Errorf("检测数据目录的父目录指向项目外，请修正目录后重试")
			}
			break
		}
		if !os.IsNotExist(err) || filepath.Dir(parent) == parent {
			return fmt.Errorf("无法核查检测数据目录，请检查目录权限后重试：%w", err)
		}
	}
	if err := os.MkdirAll(cfg.DataDir, 0700); err != nil {
		return fmt.Errorf("无法创建检测数据目录，请修正目录写入权限后重试：%w", err)
	}
	if err := os.Chmod(cfg.DataDir, 0700); err != nil {
		return fmt.Errorf("无法限制检测数据目录权限，请核对目录所有者后重试：%w", err)
	}
	return nil
}
