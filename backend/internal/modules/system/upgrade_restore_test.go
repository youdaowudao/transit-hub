package system

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// 以下测试在隔离目录里执行真实的升级、回滚脚本，核对装坏之后线上到底剩下什么。

const earlierPoint = `{"commit":"` + maintenanceBare + `","version":"V3.1.9","schemaVersion":0,"dumpPath":"earlier","capturedAt":"2000-01-01T00:00:00Z"}` + "\n"

func newUpgradeRestoreFixture(t *testing.T) *maintenanceFixture {
	t.Helper()
	f := newMaintenanceFixture(t, maintenanceOld)
	f.set(t, "state/rollback-point.json", earlierPoint)
	f.set(t, "state/verified-commit.json", `{"commit":"`+maintenanceOld+`","version":"V3.1.12","schemaVersion":0}`)
	return f
}

func (f *maintenanceFixture) set(t *testing.T, name, value string) {
	t.Helper()
	makeDetectionArtifact(t, filepath.Join(f.base, name), value, false)
}

func (f *maintenanceFixture) assertAttempted(t *testing.T, want string) {
	t.Helper()
	version, err := (&autoUpgrade{attemptedPath: filepath.Join(f.base, "state/attempted-version.json")}).AttemptedVersion()
	if err != nil || version != want {
		t.Fatalf("attempted version=%q err=%v, want %q", version, err, want)
	}
}

func (f *maintenanceFixture) assertNoUpgradeStaging(t *testing.T) {
	t.Helper()
	f.assertNoStaging(t)
	for _, name := range []string{"frontend/dist.next", "frontend/dist.previous", "transithub-api.next", "transithub-api.previous"} {
		if _, err := os.Lstat(filepath.Join(f.project, name)); !os.IsNotExist(err) {
			t.Fatalf("upgrade left %s behind: %v", name, err)
		}
	}
}

// 线上、源码、已验证版本和还原点都必须与升级前完全一样。
func (f *maintenanceFixture) assertUntouched(t *testing.T) {
	t.Helper()
	f.assertArtifacts(t, "old", "old")
	assertFileContent(t, filepath.Join(f.base, "head"), maintenanceOld)
	assertFileContent(t, filepath.Join(f.base, "state/rollback-point.json"), earlierPoint)
	f.assertPoint(t, "verified-commit.json", maintenanceOld, "V3.1.12")
	f.assertNoUpgradeStaging(t)
	f.assertData(t)
}

func TestUpgradeSuccessMovesRollbackPointAndRemembersVersion(t *testing.T) {
	t.Parallel()
	f := newUpgradeRestoreFixture(t)
	if output, code := f.run(t, f.update); code != 0 {
		t.Fatalf("upgrade=%d %s", code, output)
	}
	f.assertArtifacts(t, "new", "new")
	f.assertPoint(t, "rollback-point.json", maintenanceOld, "V3.1.12")
	f.assertPoint(t, "verified-commit.json", maintenanceNew, "V3.1.14")
	f.assertAttempted(t, "V3.1.14")
	f.assertNoUpgradeStaging(t)

	// 装好之后用户手动回滚：回到升级前的版本，且该版本仍记为已经装过。
	if output, code := f.run(t, f.rollback); code != 0 {
		t.Fatalf("rollback=%d %s", code, output)
	}
	f.assertArtifacts(t, "old", "old")
	assertFileContent(t, filepath.Join(f.base, "head"), maintenanceOld)
	f.assertAttempted(t, "V3.1.14")
	f.assertData(t)
}

func TestFailedUpgradeRestoresPreviousVersionAndKeepsRollbackPoint(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, key, value, cause string
		liveChanged             bool
	}{
		{"后端构建失败", "fail-build", "api:" + maintenanceNew, "fixture api compiler failure", false},
		{"检测程序构建失败", "fail-build", "cli:" + maintenanceNew, "fixture cli compiler failure", false},
		{"新版本启动失败", "fail-start", maintenanceNew, "fixture service refused to start", true},
		{"新版本健康检查失败", "fail-health", maintenanceNew, "健康接口都没有返回", true},
		{"新版本卡住不响应", "hang-health", maintenanceNew, "健康接口都没有返回", true},
		{"增加过数据库结构", "migration", "additive", "健康接口都没有返回", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newUpgradeRestoreFixture(t)
			f.set(t, tc.key, tc.value)
			if tc.key == "migration" {
				f.set(t, "fail-health", maintenanceNew)
			}
			output, code := f.run(t, f.update)
			if code == 0 || !strings.Contains(output, tc.cause) {
				t.Fatalf("failure not reported: %d %s", code, output)
			}
			if restored := strings.Contains(output, "已自动恢复到升级前的版本 V3.1.12，服务已通过健康检查"); restored != tc.liveChanged {
				t.Fatalf("restored=%t, want %t: %s", restored, tc.liveChanged, output)
			}
			f.assertUntouched(t)
			f.assertAttempted(t, "V3.1.14")
		})
	}
}

func TestFailedFirstUpgradeLeavesNoRollbackPoint(t *testing.T) {
	t.Parallel()
	f := newMaintenanceFixture(t, maintenanceOld)
	f.set(t, "fail-health", maintenanceNew)
	if output, code := f.run(t, f.update); code == 0 {
		t.Fatalf("upgrade must fail: %s", output)
	}
	f.assertArtifacts(t, "old", "old")
	if _, err := os.Stat(filepath.Join(f.base, "state/rollback-point.json")); !os.IsNotExist(err) {
		t.Fatalf("failed first upgrade created a rollback point: %v", err)
	}
}

// 旧程序不能在新数据库上运行，或无法确认能不能运行时：不恢复，明确要求人工处理；安装没有成功，还原点不变。
func TestFailedUpgradeRefusesUnsafeRestore(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, key, value string }{
		{"数据库做了不可逆改动", "migration", "destructive"},
		{"停下新版本之前才完成不可逆改动", "late-migration", "destructive"},
		{"读不到数据库", "fail-psql", maintenanceNew},
		{"新版本停不下来", "fail-stop", maintenanceNew},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newUpgradeRestoreFixture(t)
			f.set(t, tc.key, tc.value)
			f.set(t, "fail-health", maintenanceNew)
			output, code := f.run(t, f.update)
			if code == 0 || !strings.Contains(output, "没有自动恢复到升级前的版本 V3.1.12") || strings.Contains(output, "已自动恢复") {
				t.Fatalf("unsafe restore must be refused: %d %s", code, output)
			}
			assertFileContent(t, filepath.Join(f.base, "head"), maintenanceNew)
			f.assertArtifacts(t, "new", "new")
			assertFileContent(t, filepath.Join(f.base, "state/rollback-point.json"), earlierPoint)
			f.assertPoint(t, "verified-commit.json", maintenanceOld, "V3.1.12")
			f.assertData(t)
			commands := readTestFile(t, filepath.Join(f.base, "commands.log"))
			if !strings.HasSuffix(strings.TrimSpace(commands[:strings.LastIndex(commands, "docker exec")]), "systemctl start transithub-api.service") {
				t.Fatalf("the new version was left stopped:\n%s", commands)
			}
		})
	}
}

// 文件只换了一半就失败时新版本还没启动过，不可能改过数据库：读不到数据库也要把旧文件完整换回来。
func TestFailedFileSwapRestoresEvenWhenDatabaseCannotBeRead(t *testing.T) {
	t.Parallel()
	for _, moved := range []string{"chanshui/.artifacts/build.next/web", "frontend/dist.next", "transithub-api.next"} {
		t.Run(moved, func(t *testing.T) {
			t.Parallel()
			f := newUpgradeRestoreFixture(t)
			f.set(t, "fail-psql", maintenanceNew)
			writeExecutable(t, filepath.Join(f.tools, "mv"), "#!/usr/bin/env bash\nif [[ \"$2\" == "+shellQuote(filepath.Join(f.project, moved))+" ]]; then echo 'fixture move denied' >&2; exit 7; fi\nexec /bin/mv \"$@\"\n")
			output, code := f.run(t, f.update)
			if code != 7 || !strings.Contains(output, "fixture move denied") || !strings.Contains(output, "已自动恢复到升级前的版本 V3.1.12") {
				t.Fatalf("half-finished swap was not undone: %d %s", code, output)
			}
			f.assertUntouched(t)
		})
	}
}

func TestUpgradeStopsBeforeAnyChangeWhenDatabaseCannotBeRead(t *testing.T) {
	t.Parallel()
	f := newUpgradeRestoreFixture(t)
	f.set(t, "fail-psql", maintenanceOld)
	output, code := f.run(t, f.update)
	if code != 70 || !strings.Contains(output, "无法读取数据库当前迁移版本") {
		t.Fatalf("unreadable database not reported: %d %s", code, output)
	}
	f.assertUntouched(t)
	f.assertAttempted(t, "")
}

func TestFailedUpgradeReportsFailedRestore(t *testing.T) {
	t.Parallel()
	f := newUpgradeRestoreFixture(t)
	f.set(t, "fail-health", maintenanceNew+" "+maintenanceOld)
	output, code := f.run(t, f.update)
	if code == 0 || !strings.Contains(output, "自动恢复失败：重启后未通过健康检查") || strings.Contains(output, "已自动恢复") {
		t.Fatalf("failed restore must be reported: %d %s", code, output)
	}
	f.assertUntouched(t)
}

// 替换线上文件途中被强杀时脚本来不及恢复：不清理任何残留，手动回滚和重新升级都要能直接成功。
func TestKilledUpgradeCanBeRolledBackOrInstalledAgain(t *testing.T) {
	t.Parallel()
	killed := func(t *testing.T) *maintenanceFixture {
		t.Helper()
		f := newMaintenanceFixture(t, maintenanceBare)
		f.set(t, "state/verified-commit.json", `{"commit":"`+maintenanceBare+`","version":"V3.1.9","schemaVersion":0}`)
		f.point(t, maintenanceOld)
		f.set(t, "kill-on-stop", maintenanceNew)
		if output, code := f.run(t, f.update); code == 0 {
			t.Fatalf("upgrade must be killed: %s", output)
		}
		assertFileContent(t, filepath.Join(f.project, "chanshui/.artifacts/build.previous/transithub-chanshui"), "bare-cli")
		f.assertPoint(t, "rollback-point.json", maintenanceOld, "V3.1.12")
		if err := os.Remove(filepath.Join(f.base, "kill-on-stop")); err != nil {
			t.Fatal(err)
		}
		return f
	}
	t.Run("手动回滚", func(t *testing.T) {
		t.Parallel()
		f := killed(t)
		if output, code := f.run(t, f.rollback); code != 0 {
			t.Fatalf("rollback=%d %s", code, output)
		}
		f.assertArtifacts(t, "old", "old")
		f.assertNoStaging(t)
	})
	t.Run("重新升级", func(t *testing.T) {
		t.Parallel()
		f := killed(t)
		if output, code := f.run(t, f.update); code != 0 {
			t.Fatalf("upgrade=%d %s", code, output)
		}
		f.assertArtifacts(t, "new", "new")
		// 还原点是最后一个通过验证的版本，不是被强杀的这一次。
		f.assertPoint(t, "rollback-point.json", maintenanceBare, "V3.1.9")
		f.assertNoUpgradeStaging(t)
	})
}

// 回滚构建期间，正在运行的新版本又改了数据库，或停下后读不到数据库：都不能启动旧程序，并说明原因。
func TestRollbackRechecksDatabaseAfterStoppingService(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, key, value, cause string }{
		{"结构已改变", "late-migration", "destructive", "构建期间数据库结构发生了变化（0 → 1）"},
		{"读不到数据库", "fail-psql", maintenanceOld, "停下服务后无法读取数据库当前迁移版本"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newMaintenanceFixture(t, maintenanceNew)
			f.point(t, maintenanceOld)
			f.set(t, "new-started", maintenanceNew)
			f.set(t, tc.key, tc.value)
			output, code := f.run(t, f.rollback)
			if code == 0 || !strings.Contains(output, tc.cause) || !strings.Contains(output, "已恢复到回滚前的版本") {
				t.Fatalf("rollback was not stopped: %d %s", code, output)
			}
			f.assertArtifacts(t, "new", "new")
			assertFileContent(t, filepath.Join(f.base, "head"), maintenanceNew)
			f.assertPoint(t, "rollback-point.json", maintenanceOld, "V3.1.12")
		})
	}
}

// 另一项维护正在执行时，抢锁失败的脚本不能删掉对方正在使用的暂存文件。
func TestMaintenanceScriptsLeaveStagingAloneWhenLockIsHeld(t *testing.T) {
	t.Parallel()
	f := newUpgradeRestoreFixture(t)
	lock, err := os.OpenFile(filepath.Join(f.base, "maintenance.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	staged := []string{"project/frontend/dist.next/index.html", "project/transithub-api.next"}
	for _, name := range staged {
		f.set(t, name, "in use")
	}
	for _, script := range []string{f.update, f.rollback} {
		if output, code := f.run(t, script); code != 75 {
			t.Fatalf("held lock must stop the script: %d %s", code, output)
		}
		for _, name := range staged {
			assertFileContent(t, filepath.Join(f.base, name), "in use")
		}
	}
}

// 重装同一版本不改还原点；升级前的源码没有通过验证时，还原点用最后一个通过验证的版本。
func TestRollbackPointIsAlwaysAnEarlierVerifiedVersion(t *testing.T) {
	t.Parallel()
	t.Run("重装同一版本", func(t *testing.T) {
		t.Parallel()
		f := newUpgradeRestoreFixture(t)
		f.set(t, "target", maintenanceOld)
		if output, code := f.run(t, f.update); code != 0 {
			t.Fatalf("upgrade=%d %s", code, output)
		}
		assertFileContent(t, filepath.Join(f.base, "state/rollback-point.json"), earlierPoint)
	})
	t.Run("升级前的版本未通过验证", func(t *testing.T) {
		t.Parallel()
		f := newUpgradeRestoreFixture(t)
		f.set(t, "state/verified-commit.json", `{"commit":"`+maintenanceBare+`","version":"V3.1.9","schemaVersion":0}`)
		f.set(t, "state/rollback-point.json", `{"commit":"`+maintenanceNew+`","version":"V0.0.1","schemaVersion":0}`)
		if output, code := f.run(t, f.update); code != 0 {
			t.Fatalf("upgrade=%d %s", code, output)
		}
		f.assertPoint(t, "rollback-point.json", maintenanceBare, "V3.1.9")
		f.assertPoint(t, "verified-commit.json", maintenanceNew, "V3.1.14")
	})
}

// 新版本已通过健康检查后，收尾步骤失败不能把正常运行的新版本换掉。
func TestUpgradeKeepsHealthyVersionWhenFinishingStepFails(t *testing.T) {
	t.Parallel()
	f := newUpgradeRestoreFixture(t)
	writeExecutable(t, filepath.Join(f.tools, "journalctl"), "#!/bin/sh\nexit 9\n")
	output, code := f.run(t, f.update)
	if code == 0 || !strings.Contains(output, "新版本已通过健康检查并正在运行") {
		t.Fatalf("finishing failure not explained: %d %s", code, output)
	}
	f.assertArtifacts(t, "new", "new")
	f.assertPoint(t, "rollback-point.json", maintenanceOld, "V3.1.12")
	f.assertPoint(t, "verified-commit.json", maintenanceNew, "V3.1.14")
	f.assertNoUpgradeStaging(t)
}

// systemd 停止升级单元时会同时通知包装脚本、升级脚本和写日志的进程，此时仍要恢复旧版本并写明结果。
func TestStoppedUpgradeUnitStillRestoresPreviousVersion(t *testing.T) {
	t.Parallel()
	f := newUpgradeRestoreFixture(t)
	f.set(t, "hang-health", maintenanceNew)
	wrapper := rewriteWrapper(t, "deploy/run-source-upgrade.sh", map[string]string{
		"UPGRADE_SCRIPT='/opt/transithub/update-source.sh'": "UPGRADE_SCRIPT=" + shellQuote(f.update),
		"STATE_DIR='/var/lib/transithub'":                   "STATE_DIR=" + shellQuote(filepath.Join(f.base, "state")),
	})
	command := exec.CommandContext(t.Context(), "bash", wrapper)
	command.Env = f.env()
	command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(30 * time.Second)
	for {
		if _, err := os.Stat(filepath.Join(f.base, "health-started")); err == nil {
			break
		}
		if time.Now().After(deadline) {
			_ = syscall.Kill(-command.Process.Pid, syscall.SIGKILL)
			t.Fatal("upgrade never reached the health check")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err := syscall.Kill(-command.Process.Pid, syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	var exit *exec.ExitError
	if err := command.Wait(); !errors.As(err, &exit) {
		t.Fatalf("stopped upgrade must fail, got %v", err)
	}
	log := readTestFile(t, filepath.Join(f.base, "state/upgrade.log"))
	if !strings.Contains(log, "已自动恢复到升级前的版本 V3.1.12") {
		t.Fatalf("restore did not finish: %s", log)
	}
	requireTextContains(t, readTestFile(t, filepath.Join(f.base, "state/upgrade-status.json")), `"state":"failed"`)
	f.assertUntouched(t)
}

func TestUpgradeUnitHasFiniteTimeouts(t *testing.T) {
	unit := readProjectFileForUpgradeTest(t, "deploy/transithub-upgrade.service")
	requireTextContains(t, unit, "TimeoutStartSec=2400\n")
	requireTextContains(t, unit, "TimeoutStopSec=300\n")
}

// 两个维护脚本各自独立安装，判定规则只能各带一份，内容必须一致。
func TestUpgradeAndRollbackShareSchemaRule(t *testing.T) {
	if extractShellFunction(t, "deploy/update-source.sh", "classify_rollback") != extractShellFunction(t, "deploy/rollback-source.sh", "classify_rollback") {
		t.Fatal("classify_rollback differs between update-source.sh and rollback-source.sh")
	}
}
