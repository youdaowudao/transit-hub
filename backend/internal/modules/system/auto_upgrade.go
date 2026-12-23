package system

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
)

const (
	defaultAutoUpgradePath      = "/var/lib/transithub/auto-upgrade.json"
	defaultAttemptedVersionPath = "/var/lib/transithub/attempted-version.json"
	detectionSliceName          = "transithub-chanshui.slice"
	detectionUnitName           = "transithub-chanshui-server.service"
)

// autoUpgrade 保存“自动安装新版本”的开关，并读取升级脚本记下的“已经装过一次”的版本。
// 安装本身沿用手动升级的同一条链路。
type autoUpgrade struct {
	settingPath   string
	attemptedPath string
	runCommand    commandRunner
}

func newAutoUpgrade() *autoUpgrade {
	return &autoUpgrade{
		settingPath:   defaultAutoUpgradePath,
		attemptedPath: defaultAttemptedVersionPath,
		runCommand:    runCombinedOutput,
	}
}

// Enabled 没有保存过设置时为关闭。
func (a *autoUpgrade) Enabled() (bool, error) {
	var setting struct {
		Enabled bool `json:"enabled"`
	}
	if err := readStateFile(a.settingPath, &setting); err != nil {
		return false, fmt.Errorf("读取自动安装设置失败：%w", err)
	}
	return setting.Enabled, nil
}

func (a *autoUpgrade) SetEnabled(enabled bool) error {
	if err := writeStateFile(a.settingPath, map[string]bool{"enabled": enabled}); err != nil {
		return fmt.Errorf("保存自动安装设置失败：%w", err)
	}
	return nil
}

// AttemptedVersion 是升级脚本最近一次开始安装的版本，不论手动还是自动、成功还是失败；没有记录时为空。
func (a *autoUpgrade) AttemptedVersion() (string, error) {
	var attempted struct {
		Version string `json:"version"`
	}
	if err := readStateFile(a.attemptedPath, &attempted); err != nil {
		return "", fmt.Errorf("读取已安装过的版本失败：%w", err)
	}
	return attempted.Version, nil
}

// detectionRunning 模型检测运行期间升级会中断检测，自动安装要避开；无法确认时按正在运行处理。
func (a *autoUpgrade) detectionRunning(ctx context.Context) bool {
	output, err := a.runCommand(ctx, "systemctl", "show", detectionSliceName, detectionUnitName,
		"--property=ActiveState", "--property=Job", "--no-pager")
	if err != nil {
		return true
	}
	idleUnits := 0
	for _, line := range strings.Split(string(output), "\n") {
		switch key, value, _ := strings.Cut(strings.TrimSpace(line), "="); key {
		case "ActiveState":
			if value != "inactive" && value != "failed" {
				return true
			}
			idleUnits++
		case "Job":
			// 已经排队、还没启动完的检测也算正在运行。
			if value != "" {
				return true
			}
		}
	}
	return idleUnits != 2
}

// allow 开关打开时才安装，每个版本只自动安装一次，且不打断正在运行的模型检测。
func (a *autoUpgrade) allow(ctx context.Context, version string) error {
	enabled, err := a.Enabled()
	if err != nil {
		return err
	}
	if !enabled {
		return errors.New("自动安装新版本没有打开")
	}
	attempted, err := a.AttemptedVersion()
	if err != nil {
		return err
	}
	if attempted != "" {
		attemptedParts, attemptedOK := parseAppVersion(attempted)
		versionParts, versionOK := parseAppVersion(version)
		if !attemptedOK || !versionOK || !versionGreater(versionParts, attemptedParts) {
			return fmt.Errorf("已经安装过 %s", attempted)
		}
	}
	if a.detectionRunning(ctx) {
		return errors.New("模型检测正在运行，推迟到下一次检查")
	}
	return nil
}

func readStateFile(path string, target any) error {
	payload, err := os.ReadFile(path)
	if errorsIsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	return json.Unmarshal(payload, target)
}

func writeStateFile(path string, value any) error {
	payload, err := json.Marshal(value)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	nextPath := path + ".next"
	if err := os.WriteFile(nextPath, append(payload, '\n'), 0o644); err != nil {
		return err
	}
	if err := os.Rename(nextPath, path); err != nil {
		_ = os.Remove(nextPath)
		return err
	}
	return nil
}

// scheduledUpdateCheck 是白天每小时一次的检查。升级、重启或回滚正在执行时整次跳过；
// 查到新版本且开关打开时启动安装。
func (s *Service) scheduledUpdateCheck(ctx context.Context) {
	if err := s.maintenanceRunning(ctx); maintenanceConflict(err) {
		log.Printf("[system] update check skipped: %v", err)
		return
	}
	if version := s.updateChecker.checkOnce(ctx); version != "" {
		s.autoInstall(ctx, version)
	}
}

func (s *Service) autoInstall(ctx context.Context, version string) {
	// 在维护锁内核对，避免核对之后用户又关掉开关，或手动装过同一版本。
	_, err := s.startUpgrade(ctx, func() error { return s.autoUpgrade.allow(ctx, version) })
	if err != nil {
		log.Printf("[system] auto upgrade not started version=%s: %v", version, err)
		return
	}
	log.Printf("[system] auto upgrade started version=%s", version)
}

// AutoUpgradeStatus 返回开关和最近一次开始安装的版本。
func (s *Service) AutoUpgradeStatus() (AutoUpgradeResponse, error) {
	enabled, err := s.autoUpgrade.Enabled()
	if err != nil {
		return AutoUpgradeResponse{}, err
	}
	attempted, err := s.autoUpgrade.AttemptedVersion()
	if err != nil {
		return AutoUpgradeResponse{}, err
	}
	return AutoUpgradeResponse{Enabled: enabled, AttemptedVersion: attempted}, nil
}

// SetAutoUpgrade 在维护锁内保存开关，保存成功后定时检查不会再按旧设置安装；打开后从下一次白天的定时检查开始生效，不会立即安装。
func (s *Service) SetAutoUpgrade(enabled bool) (AutoUpgradeResponse, error) {
	s.maintenanceMu.Lock()
	defer s.maintenanceMu.Unlock()
	if err := s.autoUpgrade.SetEnabled(enabled); err != nil {
		return AutoUpgradeResponse{}, err
	}
	return s.AutoUpgradeStatus()
}
