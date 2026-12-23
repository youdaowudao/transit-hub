package system

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"transithub/backend/internal/config"
)

const detectionIdle = "ActiveState=inactive\nJob=\n\nActiveState=failed\nJob=\n"

type autoUpgradeFixture struct {
	service    *Service
	upgrade    *fakeUpgradeExecutor
	restart    *fakeRestartExecutor
	rollback   *fakeRollbackExecutor
	dir        string
	latest     string
	fetchErr   error
	fetchCalls int
	detection  string
}

func newAutoUpgradeFixture(t *testing.T) *autoUpgradeFixture {
	t.Helper()
	previousOutput := log.Writer()
	log.SetOutput(io.Discard)
	t.Cleanup(func() { log.SetOutput(previousOutput) })
	f := &autoUpgradeFixture{
		upgrade:   &fakeUpgradeExecutor{status: UpgradeStatusResponse{State: UpgradeStateIdle}},
		restart:   &fakeRestartExecutor{status: RestartStatusResponse{State: RestartStateIdle}},
		rollback:  newIdleRollbackExecutor(),
		dir:       t.TempDir(),
		latest:    "V3.3.20",
		detection: detectionIdle,
	}
	f.service = newServiceWithExecutors(config.Config{AppVersion: "V3.3.19"}, f.upgrade, f.restart, f.rollback)
	f.service.autoUpgrade = &autoUpgrade{
		settingPath:   filepath.Join(f.dir, "state", "auto-upgrade.json"),
		attemptedPath: filepath.Join(f.dir, "attempted-version.json"),
		runCommand: func(_ context.Context, name string, args ...string) ([]byte, error) {
			if name+" "+strings.Join(args, " ") != "systemctl show transithub-chanshui.slice transithub-chanshui-server.service --property=ActiveState --property=Job --no-pager" {
				t.Errorf("unexpected command %s %v", name, args)
			}
			return []byte(f.detection), nil
		},
	}
	f.service.updateChecker.fetch = func(context.Context) (string, error) {
		f.fetchCalls++
		return `defaultAppVersion = "` + f.latest + `"`, f.fetchErr
	}
	return f
}

// handOver 在测试改过或读过夹具之后调用：后台检查每次都先取维护锁，借它把先后顺序告诉竞态检测。
func handOver(service *Service) {
	service.maintenanceMu.Lock()
	defer service.maintenanceMu.Unlock()
}

func (f *autoUpgradeFixture) enable(t *testing.T) {
	t.Helper()
	if _, err := f.service.SetAutoUpgrade(true); err != nil {
		t.Fatal(err)
	}
}

func (f *autoUpgradeFixture) attempted(t *testing.T, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(f.dir, "attempted-version.json"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// 跑真实的定时循环：启动检查不安装，白天的下一次检查安装一次，之后同一版本不再安装，更新的版本再装一次。
func TestAutoUpgradeInstallsEachVersionOnceFromHourlyCheck(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newAutoUpgradeFixture(t)
		f.enable(t)
		start := time.Date(2000, 1, 2, 21, 30, 0, 0, updateCheckLocation)
		time.Sleep(time.Until(start))
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		f.service.StartUpdateCheck(ctx)
		synctest.Wait()
		if f.fetchCalls != 1 || f.upgrade.startCalls != 0 || f.service.Version().NewVersion != "V3.3.20" {
			t.Fatalf("startup check must only display: fetch=%d start=%d", f.fetchCalls, f.upgrade.startCalls)
		}
		handOver(f.service)
		time.Sleep(time.Hour)
		synctest.Wait()
		if f.upgrade.startCalls != 1 {
			t.Fatalf("first hourly check started %d upgrades, want 1", f.upgrade.startCalls)
		}
		// 升级脚本开始安装时留下记录；这次安装失败并恢复了旧版本，后台继续运行。
		f.attempted(t, `{"version":"V3.3.20","attemptedAt":"2000-01-02T14:30:05Z"}`)
		f.upgrade.status = UpgradeStatusResponse{State: UpgradeStateFailed}
		handOver(f.service)
		time.Sleep(24 * time.Hour)
		synctest.Wait()
		if f.upgrade.startCalls != 1 {
			t.Fatalf("the same version was installed again: %d", f.upgrade.startCalls)
		}
		f.latest = "V3.3.21"
		handOver(f.service)
		time.Sleep(time.Hour)
		synctest.Wait()
		if f.upgrade.startCalls != 2 {
			t.Fatalf("a newer version must be installed once, started %d", f.upgrade.startCalls)
		}
		f.attempted(t, `{"version":"V3.3.21"}`)
		handOver(f.service)
		time.Sleep(24 * time.Hour)
		synctest.Wait()
		if f.upgrade.startCalls != 2 {
			t.Fatalf("the newer version was installed again: %d", f.upgrade.startCalls)
		}
	})
}

func TestAutoUpgradeDoesNothingUnlessEveryConditionHolds(t *testing.T) {
	for _, tc := range []struct {
		name      string
		prepare   func(*testing.T, *autoUpgradeFixture)
		wantStart int
		wantFetch int
	}{
		{"条件齐全时安装", func(t *testing.T, f *autoUpgradeFixture) { f.enable(t) }, 1, 1},
		{"没有设置过开关", func(*testing.T, *autoUpgradeFixture) {}, 0, 1},
		{"开关已关闭", func(t *testing.T, f *autoUpgradeFixture) {
			f.enable(t)
			if _, err := f.service.SetAutoUpgrade(false); err != nil {
				t.Fatal(err)
			}
		}, 0, 1},
		{"没有新版本", func(t *testing.T, f *autoUpgradeFixture) { f.enable(t); f.latest = "V3.3.19" }, 0, 1},
		{"本次没有查到结果", func(t *testing.T, f *autoUpgradeFixture) {
			f.enable(t)
			f.service.updateChecker.newVersion = "V3.3.20"
			f.fetchErr = errors.New("offline")
		}, 0, 1},
		{"该版本已经装过", func(t *testing.T, f *autoUpgradeFixture) { f.enable(t); f.attempted(t, `{"version":"V3.3.20"}`) }, 0, 1},
		{"装过更新的版本", func(t *testing.T, f *autoUpgradeFixture) { f.enable(t); f.attempted(t, `{"version":"V3.4.0"}`) }, 0, 1},
		{"只装过更早的版本", func(t *testing.T, f *autoUpgradeFixture) { f.enable(t); f.attempted(t, `{"version":"V3.3.9"}`) }, 1, 1},
		{"安装记录损坏", func(t *testing.T, f *autoUpgradeFixture) { f.enable(t); f.attempted(t, `{"version":`) }, 0, 1},
		{"安装记录不是版本号", func(t *testing.T, f *autoUpgradeFixture) { f.enable(t); f.attempted(t, `{"version":"main"}`) }, 0, 1},
		{"开关文件损坏", func(t *testing.T, f *autoUpgradeFixture) {
			f.enable(t)
			if err := os.WriteFile(f.service.autoUpgrade.settingPath, []byte("{"), 0o644); err != nil {
				t.Fatal(err)
			}
		}, 0, 1},
		{"模型检测正在运行", func(t *testing.T, f *autoUpgradeFixture) {
			f.enable(t)
			f.detection = "ActiveState=active\nJob=\n\nActiveState=active\nJob=\n"
		}, 0, 1},
		{"模型检测已排队还没启动", func(t *testing.T, f *autoUpgradeFixture) {
			f.enable(t)
			f.detection = "ActiveState=inactive\nJob=\n\nActiveState=inactive\nJob=812\n"
		}, 0, 1},
		{"无法确认检测是否运行", func(t *testing.T, f *autoUpgradeFixture) { f.enable(t); f.detection = "" }, 0, 1},
		{"升级正在执行", func(t *testing.T, f *autoUpgradeFixture) { f.enable(t); f.upgrade.status.State = UpgradeStateRunning }, 0, 0},
		{"升级正在启动", func(t *testing.T, f *autoUpgradeFixture) { f.enable(t); f.upgrade.status.State = UpgradeStateStarting }, 0, 0},
		{"重启正在执行", func(t *testing.T, f *autoUpgradeFixture) { f.enable(t); f.restart.status.State = RestartStateRunning }, 0, 0},
		{"回滚正在执行", func(t *testing.T, f *autoUpgradeFixture) { f.enable(t); f.rollback.status.State = RollbackStateRunning }, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newAutoUpgradeFixture(t)
			tc.prepare(t, f)
			f.service.scheduledUpdateCheck(t.Context())
			if f.upgrade.startCalls != tc.wantStart || f.fetchCalls != tc.wantFetch {
				t.Fatalf("starts=%d fetches=%d, want %d and %d", f.upgrade.startCalls, f.fetchCalls, tc.wantStart, tc.wantFetch)
			}
		})
	}
}

// 手动点击升级后，即使状态文件还没有更新，定时检查也不能再启动第二次。
func TestManualUpgradeBlocksScheduledCheck(t *testing.T) {
	f := newAutoUpgradeFixture(t)
	f.enable(t)
	if _, err := f.service.StartUpgrade(t.Context()); err != nil {
		t.Fatal(err)
	}
	f.service.scheduledUpdateCheck(t.Context())
	if f.upgrade.startCalls != 1 || f.fetchCalls != 0 {
		t.Fatalf("starts=%d fetches=%d, want 1 and 0", f.upgrade.startCalls, f.fetchCalls)
	}
}

// 查询新版本期间用户点了升级：自动安装必须让位，不能再启动一次。
func TestAutoUpgradeYieldsToManualUpgradeStartedDuringCheck(t *testing.T) {
	f := newAutoUpgradeFixture(t)
	f.enable(t)
	f.service.updateChecker.fetch = func(ctx context.Context) (string, error) {
		if _, err := f.service.StartUpgrade(ctx); err != nil {
			t.Error(err)
		}
		return `defaultAppVersion = "V3.3.20"`, nil
	}
	f.service.scheduledUpdateCheck(t.Context())
	if f.upgrade.startCalls != 1 {
		t.Fatalf("starts=%d, want only the manual one", f.upgrade.startCalls)
	}
}

// 查询新版本期间用户手动装了同一版本并很快失败：维护已经结束，但自动安装不能再装一次。
func TestAutoUpgradeSkipsVersionThatFailedManuallyDuringCheck(t *testing.T) {
	f := newAutoUpgradeFixture(t)
	f.enable(t)
	f.service.restartExecutor = restartStatusHook{f.restart, func() {
		// 自动安装已读过开关，正要确认没有维护动作。
		if f.fetchCalls > 0 {
			f.attempted(t, `{"version":"V3.3.20"}`)
			f.upgrade.status = UpgradeStatusResponse{State: UpgradeStateFailed}
		}
	}}
	f.service.scheduledUpdateCheck(t.Context())
	if f.upgrade.startCalls != 0 {
		t.Fatal("a version that was just installed by hand was installed again")
	}
}

// 查到新版本之后、启动安装之前用户关掉了开关：以最后保存的设置为准。
func TestAutoUpgradeUsesSettingSavedDuringCheck(t *testing.T) {
	f := newAutoUpgradeFixture(t)
	f.enable(t)
	f.service.restartExecutor = restartStatusHook{f.restart, func() {
		if f.fetchCalls > 0 {
			if err := f.service.autoUpgrade.SetEnabled(false); err != nil {
				t.Error(err)
			}
		}
	}}
	f.service.scheduledUpdateCheck(t.Context())
	if f.upgrade.startCalls != 0 {
		t.Fatal("installed although the switch had been turned off")
	}
}

// 读取升级状态会把残留的“正在启动”改写成失败，必须与启动升级互斥，否则会盖掉刚开始的升级。
func TestUpgradeStatusIsExclusiveWithStartingUpgrade(t *testing.T) {
	f := newAutoUpgradeFixture(t)
	read := false
	f.service.upgradeExecutor = upgradeStatusHook{f.upgrade, func() {
		read = true
		if f.service.maintenanceMu.TryLock() {
			t.Error("an upgrade could start while its status is being reconciled")
		}
	}}
	if _, err := f.service.UpgradeStatus(t.Context()); err != nil || !read {
		t.Fatalf("read=%t err=%v", read, err)
	}
}

type upgradeStatusHook struct {
	*fakeUpgradeExecutor
	before func()
}

func (h upgradeStatusHook) Status(ctx context.Context) (UpgradeStatusResponse, error) {
	h.before()
	return h.fakeUpgradeExecutor.Status(ctx)
}

type restartStatusHook struct {
	*fakeRestartExecutor
	before func()
}

func (h restartStatusHook) Status(ctx context.Context) (RestartStatusResponse, error) {
	h.before()
	return h.fakeRestartExecutor.Status(ctx)
}

// 新后端启动时升级往往还在收尾：等它结束再查，不能边装边查。
func TestStartupCheckWaitsForMaintenanceToFinish(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newAutoUpgradeFixture(t)
		f.upgrade.status = UpgradeStatusResponse{State: UpgradeStateRunning}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		f.service.StartUpdateCheck(ctx)
		time.Sleep(5 * time.Minute)
		synctest.Wait()
		if f.fetchCalls != 0 {
			t.Fatalf("checked %d times while an upgrade was running", f.fetchCalls)
		}
		f.upgrade.status = UpgradeStatusResponse{State: UpgradeStateFailed}
		handOver(f.service)
		time.Sleep(startupCheckRetry)
		synctest.Wait()
		if f.fetchCalls != 1 || f.service.Version().NewVersion != "V3.3.20" {
			t.Fatalf("startup check did not run after the upgrade finished: %d", f.fetchCalls)
		}
	})
}

// 检测启动和升级启动互斥：升级期间不启动检测，检测启动完成之前不启动升级。
func TestStartOutsideMaintenance(t *testing.T) {
	f := newAutoUpgradeFixture(t)
	started := false
	if err := f.service.StartOutsideMaintenance(t.Context(), func() {
		started = true
		if f.service.maintenanceMu.TryLock() {
			t.Error("an upgrade could start while detection is starting")
		}
	}); err != nil || !started {
		t.Fatalf("idle system refused detection: %t %v", started, err)
	}
	if _, err := f.service.StartUpgrade(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := f.service.StartOutsideMaintenance(t.Context(), func() { t.Error("detection started during an upgrade") }); !errors.Is(err, ErrUpgradeInProgress) {
		t.Fatalf("err=%v", err)
	}
}

func TestAutoUpgradeSettingAPI(t *testing.T) {
	f := newAutoUpgradeFixture(t)
	mux := http.NewServeMux()
	RegisterRoutes(mux, f.service)
	call := func(method, body string) (int, map[string]any) {
		t.Helper()
		response := httptest.NewRecorder()
		mux.ServeHTTP(response, httptest.NewRequest(method, "/api/system/auto-upgrade", strings.NewReader(body)))
		var payload map[string]any
		if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
			t.Fatal(err)
		}
		return response.Code, payload
	}

	if code, body := call(http.MethodGet, ""); code != http.StatusOK || body["enabled"] != false || body["attemptedVersion"] != "" {
		t.Fatalf("default must be off: %d %v", code, body)
	}
	if code, body := call(http.MethodPut, `{"enabled":true}`); code != http.StatusOK || body["enabled"] != true {
		t.Fatalf("enable: %d %v", code, body)
	}
	f.attempted(t, `{"version":"V3.3.20"}`)
	// 服务重启后仍读到保存的开关。
	if enabled, err := (&autoUpgrade{settingPath: f.service.autoUpgrade.settingPath}).Enabled(); err != nil || !enabled {
		t.Fatalf("setting was not kept: %t %v", enabled, err)
	}
	for _, body := range []string{"", "{}", `{"enabled":null}`, `{"enabled":"yes"}`, `{"enabled":false,"other":1}`} {
		if code, _ := call(http.MethodPut, body); code != http.StatusBadRequest {
			t.Fatalf("body %q returned %d", body, code)
		}
	}
	if code, body := call(http.MethodGet, ""); code != http.StatusOK || body["enabled"] != true || body["attemptedVersion"] != "V3.3.20" {
		t.Fatalf("invalid requests changed the setting: %d %v", code, body)
	}
	if code, body := call(http.MethodPut, `{"enabled":false}`); code != http.StatusOK || body["enabled"] != false {
		t.Fatalf("disable: %d %v", code, body)
	}
	if f.upgrade.startCalls != 0 {
		t.Fatal("changing the setting must not start an upgrade")
	}

	// 保存不了时给出失败原因，不能假装已经打开。
	blocked := filepath.Join(f.dir, "blocked")
	if err := os.WriteFile(blocked, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	f.service.autoUpgrade.settingPath = filepath.Join(blocked, "auto-upgrade.json")
	if code, body := call(http.MethodPut, `{"enabled":true}`); code != http.StatusInternalServerError || !strings.Contains(body["message"].(string), "保存自动安装设置失败") {
		t.Fatalf("save failure: %d %v", code, body)
	}
}
