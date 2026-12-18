package chanshui

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/godbus/dbus/v5"
)

const managerPath dbus.ObjectPath = "/org/freedesktop/systemd1"
const managerInterface = "org.freedesktop.systemd1.Manager"

const detectorUnit = "transithub-chanshui-server.service"
const detectorAddr = "127.0.0.1:8770"
const cgroupRoot = "/sys/fs/cgroup"

type unitProperty struct {
	Name  string
	Value dbus.Variant
}
type unitAux struct {
	Name       string
	Properties []unitProperty
}
type unitExec struct {
	Path          string
	Args          []string
	IgnoreFailure bool
}
type managerConnection interface {
	Object(string, dbus.ObjectPath) dbus.BusObject
	Close() error
}
type systemManager struct {
	conn managerConnection
}

func connectManager(ctx context.Context, cfg RuntimeConfig) (*systemManager, error) {
	address := "unix:path=/run/dbus/system_bus_socket"
	if cfg.Manager == "user" {
		address = "unix:path=/run/user/" + strconv.Itoa(os.Geteuid()) + "/bus"
	} else if cfg.Manager != "system" {
		return nil, fmt.Errorf("systemd管理器必须设置为system或user")
	}
	c, err := dbus.Dial(address)
	if err != nil {
		return nil, fmt.Errorf("无法连接%s systemd管理器：%w", cfg.Manager, err)
	}
	if err = c.Auth(nil); err == nil {
		err = c.Hello()
	}
	if err != nil {
		c.Close()
		return nil, fmt.Errorf("systemd连接认证失败：%w", err)
	}
	m := &systemManager{conn: c}
	if err = checkManagerVersion(m.props(ctx, managerPath, "Manager")); err != nil {
		c.Close()
		return nil, err
	}
	if _, err = os.Stat("/sys/fs/cgroup/cgroup.controllers"); err != nil {
		c.Close()
		return nil, fmt.Errorf("当前环境没有cgroup v2，不能启用服务器硬内存限制：%w", err)
	}
	return m, nil
}

// minSystemdVersion is the oldest systemd whose official source was checked
// for every required D-Bus property and method here (v249, Ubuntu 22.04).
const minSystemdVersion = 249

func checkManagerVersion(props map[string]dbus.Variant, readErr error) error {
	if readErr != nil {
		return fmt.Errorf("无法读取服务器systemd版本，尚未启动检测；请按下面的原因核对systemd管理器是否正常运行、连接是否中断或超时、本程序是否有权限访问，再重试：%w", readErr)
	}
	version, _ := props["Version"].Value().(string)
	end := 0
	for end < len(version) && version[end] >= '0' && version[end] <= '9' {
		end++
	}
	major, err := strconv.Atoi(version[:end])
	if err != nil {
		return fmt.Errorf("无法识别服务器systemd版本（读到“%s”），尚未启动检测；请在服务器执行systemctl --version核对后重试", version)
	}
	if major < minSystemdVersion {
		return fmt.Errorf("检测需要systemd %d或更新版本，服务器当前为%s，尚未启动检测；请升级systemd后重试", minSystemdVersion, version)
	}
	return nil
}
func (m *systemManager) call(ctx context.Context, method string, args ...any) *dbus.Call {
	return m.conn.Object("org.freedesktop.systemd1", managerPath).CallWithContext(ctx, managerInterface+"."+method, 0, args...)
}
func (m *systemManager) path(ctx context.Context, name string) (dbus.ObjectPath, error) {
	var p dbus.ObjectPath
	err := m.call(ctx, "GetUnit", name).Store(&p)
	return p, err
}
func (m *systemManager) props(ctx context.Context, p dbus.ObjectPath, iface string) (map[string]dbus.Variant, error) {
	var out map[string]dbus.Variant
	err := m.conn.Object("org.freedesktop.systemd1", p).CallWithContext(ctx, "org.freedesktop.DBus.Properties.GetAll", 0, "org.freedesktop.systemd1."+iface).Store(&out)
	return out, err
}

type unitJob struct {
	ID   uint32
	Path dbus.ObjectPath
}

func jobOf(unit map[string]dbus.Variant) (unitJob, error) {
	var job unitJob
	value, ok := unit["Job"]
	if !ok {
		return job, errors.New("systemd未返回单元的排队任务")
	}
	if err := dbus.Store([]any{value.Value()}, &job); err != nil {
		return job, fmt.Errorf("无法识别systemd的排队任务：%w", err)
	}
	return job, nil
}

func unitMissing(err error) bool {
	return namedBusError(err, "org.freedesktop.systemd1.NoSuchUnit") || namedBusError(err, "org.freedesktop.DBus.Error.UnknownObject")
}

func (m *systemManager) sliceUnit(ctx context.Context, load bool) (dbus.ObjectPath, map[string]dbus.Variant, error) {
	p, err := m.path(ctx, sliceName)
	if load && namedBusError(err, "org.freedesktop.systemd1.NoSuchUnit") {
		// Loading checks for a file or drop-in without queuing a start job.
		err = m.call(ctx, "LoadUnit", sliceName).Store(&p)
	}
	if err != nil {
		return "", nil, err
	}
	unit, err := m.props(ctx, p, "Unit")
	return p, unit, err
}

func syntheticSlice(unit map[string]dbus.Variant, job unitJob) bool {
	state, _ := unit["ActiveState"].Value().(string)
	load, _ := unit["LoadState"].Value().(string)
	transient, transientKnown := unit["Transient"].Value().(bool)
	fragment, fragmentKnown := unit["FragmentPath"].Value().(string)
	source, sourceKnown := unit["SourcePath"].Value().(string)
	dropIns, dropInsKnown := unit["DropInPaths"].Value().([]string)
	return state == "inactive" && (load == "loaded" || load == "not-found") && job.ID == 0 &&
		transientKnown && !transient && fragmentKnown && fragment == "" && sourceKnown && source == "" && dropInsKnown && len(dropIns) == 0
}

func (m *systemManager) validateSliceUnit(ctx context.Context, p dbus.ObjectPath, unit map[string]dbus.Variant) error {
	props, err := m.props(ctx, p, "Slice")
	if err != nil {
		return err
	}
	return validateSlice(props, unit)
}

// A true result means the worker transaction must supply the transient budget.
func (m *systemManager) prepareSlice(ctx context.Context) (bool, error) {
	referenced := false
	for ctx.Err() == nil {
		p, unit, err := m.sliceUnit(ctx, true)
		if p == "" && namedBusError(err, "org.freedesktop.systemd1.NoSuchUnit") {
			return true, nil
		}
		if unitMissing(err) {
			continue
		}
		if err != nil {
			return false, fmt.Errorf("无法读取检测资源组配置，请核查systemd运行状态：%w", err)
		}
		job, err := jobOf(unit)
		if err != nil {
			return false, err
		}
		if syntheticSlice(unit, job) {
			return true, nil
		}
		if state, _ := unit["LoadState"].Value().(string); state != "loaded" {
			return false, fmt.Errorf("检测资源组配置无法使用（状态：%s），请核查原systemd配置后重试", state)
		}
		limits, err := m.props(ctx, p, "Slice")
		if err == nil {
			err = validateSlice(limits, unit)
		}
		if err != nil {
			if unitMissing(err) {
				continue
			}
			return false, fmt.Errorf("无法核验检测资源组限制：%w", err)
		}
		state, _ := unit["ActiveState"].Value().(string)
		var populated bool
		if state == "inactive" || state == "failed" {
			populated, err = slicePopulated(limits)
			if err != nil {
				return false, err
			}
		}
		stopping, err := m.isStopJob(ctx, job)
		if unitMissing(err) || namedBusError(err, "org.freedesktop.systemd1.NoSuchJob") {
			continue
		}
		if err != nil {
			return false, fmt.Errorf("无法核查检测资源组的停止任务：%w", err)
		}
		if !stopping && !populated && state != "deactivating" {
			if referenced {
				return false, nil
			}
			if err = m.call(ctx, "RefUnit", sliceName).Err; err != nil {
				if unitMissing(err) {
					continue
				}
				return false, fmt.Errorf("无法保持检测资源组供本次启动，请核查systemd权限：%w", err)
			}
			referenced = true
			continue // Recheck properties and jobs after holding the unit.
		}
		if !waitUnitChange(ctx) {
			break
		}
	}
	return false, fmt.Errorf("上一项检测的资源组没有在准备时限内结束：%w", ctx.Err())
}

func (m *systemManager) isStopJob(ctx context.Context, job unitJob) (bool, error) {
	if job.ID == 0 {
		return false, nil
	}
	kind, err := m.jobType(ctx, job.Path)
	return kind == "stop", err
}

func (m *systemManager) jobType(ctx context.Context, path dbus.ObjectPath) (string, error) {
	props, err := m.props(ctx, path, "Job")
	if err != nil {
		return "", err
	}
	kind, ok := props["JobType"].Value().(string)
	if !ok {
		return "", errors.New("systemd未返回排队任务的类型")
	}
	return kind, nil
}

func waitUnitChange(ctx context.Context) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(20 * time.Millisecond):
		return true
	}
}
func namedBusError(err error, name string) bool {
	var busError dbus.Error
	return errors.As(err, &busError) && busError.Name == name
}
func limitValue(v dbus.Variant) (uint64, bool) {
	switch n := v.Value().(type) {
	case uint64:
		return n, true
	case uint32:
		return uint64(n), true
	case int64:
		if n >= 0 {
			return uint64(n), true
		}
	}
	return 0, false
}
func validateSlice(props, unit map[string]dbus.Variant) error {
	if stop, ok := unit["StopWhenUnneeded"].Value().(bool); !ok || !stop {
		return fmt.Errorf("检测进程组未配置空闲回收，请在slice的[Unit]中设置StopWhenUnneeded=yes后重试；尚未启动检测")
	}
	max, maxOK := limitValue(props["MemoryMax"])
	swap, swapOK := limitValue(props["MemorySwapMax"])
	tasks, tasksOK := limitValue(props["TasksMax"])
	if !maxOK || !swapOK || !tasksOK {
		return fmt.Errorf("无法完整读取检测内存、swap或进程硬限制；请核查systemd版本和原slice配置，尚未启动检测")
	}
	if max == 0 || max > MemoryCeiling || swap != 0 || tasks == 0 || tasks > 64 {
		return fmt.Errorf("检测专用限制不符合要求：内存上限%d字节、swap上限%d字节、进程上限%d；须内存不超过500000000字节、swap为0、进程不超过64；请修正原slice配置后重试", max, swap, tasks)
	}
	return nil
}

// state returns the active state and actual queued job of the fixed unit.
// A D-Bus error is never treated as "missing" unless systemd says so.
func (m *systemManager) state(ctx context.Context) (state string, job unitJob, stopping bool, err error) {
	p, err := m.path(ctx, detectorUnit)
	if err != nil {
		return "", job, false, err
	}
	unit, err := m.props(ctx, p, "Unit")
	if err != nil {
		return "", job, false, err
	}
	state, ok := unit["ActiveState"].Value().(string)
	if !ok || state == "" {
		return "", job, false, errors.New("systemd 未返回检测单元的运行状态")
	}
	job, err = jobOf(unit)
	if err != nil {
		return state, job, false, err
	}
	if state == "deactivating" {
		return state, job, true, nil
	}
	stopping, err = m.isStopJob(ctx, job)
	if namedBusError(err, "org.freedesktop.systemd1.NoSuchJob") || unitMissing(err) {
		// The job ended between reading the Unit and reading the Job.
		return m.state(ctx)
	}
	return state, job, stopping, err
}

func (m *systemManager) reset(ctx context.Context) {
	_ = m.call(ctx, "UnrefUnit", detectorUnit).Err
	_ = m.call(ctx, "ResetFailedUnit", detectorUnit).Err
}

func (m *systemManager) start(ctx context.Context, cfg RuntimeConfig) error {
	cold, err := m.prepareSlice(ctx)
	if err != nil {
		return err
	}
	aux := []unitAux{}
	if cold {
		aux = append(aux, unitAux{sliceName, []unitProperty{
			{"Description", dbus.MakeVariant("TransitHub isolated model detection budget")},
			{"AddRef", dbus.MakeVariant(true)},
			{"MemoryAccounting", dbus.MakeVariant(true)}, {"MemoryMax", dbus.MakeVariant(MemoryCeiling)},
			{"MemoryHigh", dbus.MakeVariant(uint64(450000000))}, {"MemorySwapMax", dbus.MakeVariant(uint64(0))},
			{"TasksMax", dbus.MakeVariant(uint64(64))}, {"StopWhenUnneeded", dbus.MakeVariant(true)},
		}})
	}
	args := []string{cfg.BinaryPath, "-addr", detectorAddr, "-db", filepath.Join(cfg.DataDir, "history.db"), "-web", cfg.WebDir, "-allow-plain", "-detect-rate", "60"}
	if cfg.AllowPrivateTargets {
		args = append(args, "-allow-private")
	}
	props := []unitProperty{
		{"Description", dbus.MakeVariant("TransitHub isolated model detection")}, {"Type", dbus.MakeVariant("exec")},
		{"AddRef", dbus.MakeVariant(true)},
		{"Slice", dbus.MakeVariant(sliceName)}, {"MemoryAccounting", dbus.MakeVariant(true)}, {"MemoryMax", dbus.MakeVariant(MemoryCeiling)},
		{"MemorySwapMax", dbus.MakeVariant(uint64(0))}, {"KillMode", dbus.MakeVariant("control-group")},
		{"TimeoutStopUSec", dbus.MakeVariant(uint64(60000000))},
		{"NoNewPrivileges", dbus.MakeVariant(true)}, {"Restart", dbus.MakeVariant("no")},
		{"WorkingDirectory", dbus.MakeVariant(cfg.ProjectDir)},
		{"Environment", dbus.MakeVariant([]string{"GOMAXPROCS=1", "GOMEMLIMIT=" + strconv.FormatUint(MemoryCeiling*3/4, 10)})},
		{"ExecStart", dbus.MakeVariant([]unitExec{{cfg.BinaryPath, args, false}})},
	}
	if cfg.Manager == "system" {
		props = append(props, unitProperty{"User", dbus.MakeVariant(strconv.Itoa(os.Geteuid()))}, unitProperty{"Group", dbus.MakeVariant(strconv.Itoa(os.Getegid()))})
	}
	var job dbus.ObjectPath
	if err := m.call(ctx, "StartTransientUnit", detectorUnit, "fail", props, aux).Store(&job); err != nil {
		return err
	}
	if job == "" || job == "/" {
		return errors.New("systemd 未返回检测程序启动任务编号")
	}
	p, unit, err := m.sliceUnit(ctx, false)
	if err == nil {
		err = m.validateSliceUnit(ctx, p, unit)
	}
	if err != nil {
		return errors.Join(fmt.Errorf("无法核验检测资源组限制：%w", err), m.stop(ctx))
	}
	return nil
}

func (m *systemManager) stop(ctx context.Context) error {
	return m.call(ctx, "StopUnit", detectorUnit, "replace").Err
}

func (m *systemManager) close() { _ = m.conn.Close() }

func slicePopulated(props map[string]dbus.Variant) (bool, error) {
	group, _ := props["ControlGroup"].Value().(string)
	if group == "" {
		return false, nil
	}
	raw, err := os.ReadFile(filepath.Join(cgroupRoot, group, "cgroup.events"))
	if err != nil && !os.IsNotExist(err) {
		return false, fmt.Errorf("无法确认检测空进程组是否还有程序：%w", err)
	}
	return strings.Contains(string(raw), "populated 1"), nil
}
