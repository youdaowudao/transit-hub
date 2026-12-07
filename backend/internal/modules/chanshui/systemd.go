package chanshui

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/godbus/dbus/v5"
)

const managerPath dbus.ObjectPath = "/org/freedesktop/systemd1"
const managerInterface = "org.freedesktop.systemd1.Manager"

// Serialize unit creation with stopping the empty shared slice. There is one
// Hub instance, but queries and a run may close/start at the same time.
var unitLifecycle sync.Mutex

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
type listedUnit struct {
	Name, Description, LoadState, ActiveState, SubState, Following string
	Path                                                           dbus.ObjectPath
	JobID                                                          uint32
	JobType                                                        string
	JobPath                                                        dbus.ObjectPath
}
type managerConnection interface {
	Object(string, dbus.ObjectPath) dbus.BusObject
	Close() error
}
type systemManager struct {
	conn           managerConnection
	binary         string
	sliceValidated bool
	sliceReference bool
}

func connectManager(ctx context.Context, cfg RunnerConfig) (*systemManager, error) {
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
	if !c.SupportsUnixFDs() {
		c.Close()
		return nil, fmt.Errorf("systemd连接不支持管道传递，不能安全交付检测密钥")
	}
	m := &systemManager{conn: c, binary: cfg.BinaryPath}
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
// The optional D-Bus MemoryPeak property only exists from v255; without it,
// inspect takes the peak from the unit's own cgroup files (cgroupMemoryPeak).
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
func number(v dbus.Variant) uint64 {
	switch n := v.Value().(type) {
	case uint64:
		return n
	case uint32:
		return uint64(n)
	case int64:
		if n >= 0 {
			return uint64(n)
		}
	}
	return 0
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

func (m *systemManager) checkSlice(ctx context.Context) error {
	if err := lockContext(ctx, &unitLifecycle); err != nil {
		return err
	}
	defer unitLifecycle.Unlock()
	_, err := m.prepareSlice(ctx, false)
	return err
}

// A true result means the worker transaction must supply the transient budget.
func (m *systemManager) prepareSlice(ctx context.Context, starting bool) (bool, error) {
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
		if !starting {
			m.sliceValidated = true
			return false, nil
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
			if m.sliceReference {
				m.sliceValidated = true
				return false, nil
			}
			if err = m.call(ctx, "RefUnit", sliceName).Err; err != nil {
				if unitMissing(err) {
					continue
				}
				return false, fmt.Errorf("无法保持检测资源组供本次启动，请核查systemd权限：%w", err)
			}
			m.sliceReference = true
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

type startSubmission struct {
	job               dbus.ObjectPath
	possible          bool
	observed          bool
	sliceStopConflict bool
}

func refusedBySliceStop(err error, worker string) bool {
	var refusal dbus.Error
	if !errors.As(err, &refusal) || refusal.Name != "org.freedesktop.systemd1.TransactionIsDestructive" || len(refusal.Body) != 1 {
		return false
	}
	message, _ := refusal.Body[0].(string)
	return message == fmt.Sprintf("Transaction for %s/start is destructive (%s has 'stop' job queued, but 'start' is included in transaction).", worker, sliceName)
}

func (m *systemManager) start(ctx context.Context, name, role string, cfg RunnerConfig, limit uint64, seconds int, in, out, stderr *os.File) (startSubmission, error) {
	if seconds < 1 || seconds > maxTaskSeconds {
		return startSubmission{}, fmt.Errorf("检测运行时限超出支持范围，未启动进程；请使用1～9223371976秒")
	}
	if err := lockContext(ctx, &unitLifecycle); err != nil {
		return startSubmission{}, err
	}
	defer unitLifecycle.Unlock()
	cold, err := m.prepareSlice(ctx, true)
	if err != nil {
		return startSubmission{}, err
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
	props := []unitProperty{
		{"Description", dbus.MakeVariant("TransitHub isolated model detection")}, {"Type", dbus.MakeVariant("exec")},
		{"AddRef", dbus.MakeVariant(true)},
		{"Slice", dbus.MakeVariant(sliceName)}, {"MemoryAccounting", dbus.MakeVariant(true)}, {"MemoryMax", dbus.MakeVariant(limit)},
		{"MemorySwapMax", dbus.MakeVariant(uint64(0))}, {"KillMode", dbus.MakeVariant("control-group")},
		{"TimeoutStopUSec", dbus.MakeVariant(uint64(5000000))}, {"RuntimeMaxUSec", dbus.MakeVariant(uint64(seconds+10) * 1000000)},
		{"NoNewPrivileges", dbus.MakeVariant(true)}, {"Restart", dbus.MakeVariant("no")},
		{"WorkingDirectory", dbus.MakeVariant(cfg.ProjectDir)},
		{"Environment", dbus.MakeVariant([]string{"GOMAXPROCS=1", "GOMEMLIMIT=" + strconv.FormatUint(limit*3/4, 10)})},
		{"ExecStart", dbus.MakeVariant([]unitExec{{cfg.BinaryPath, []string{cfg.BinaryPath, role, "--db", filepath.Join(cfg.DataDir, "hub.sqlite")}, false}})},
		{"StandardInputFileDescriptor", dbus.MakeVariant(dbus.UnixFD(in.Fd()))},
		{"StandardOutputFileDescriptor", dbus.MakeVariant(dbus.UnixFD(out.Fd()))},
		{"StandardErrorFileDescriptor", dbus.MakeVariant(dbus.UnixFD(stderr.Fd()))},
	}
	if cfg.Manager == "system" {
		props = append(props, unitProperty{"User", dbus.MakeVariant(strconv.Itoa(os.Geteuid()))}, unitProperty{"Group", dbus.MakeVariant(strconv.Itoa(os.Getegid()))})
	}
	if err := ctx.Err(); err != nil {
		return startSubmission{}, err
	}
	submission := startSubmission{possible: true}
	if err := m.call(ctx, "StartTransientUnit", name, "fail", props, aux).Store(&submission.job); err != nil {
		switch {
		case namedBusError(err, "org.freedesktop.systemd1.TransactionIsDestructive"):
			return startSubmission{sliceStopConflict: !cold && refusedBySliceStop(err, name)}, fmt.Errorf("systemd的启动任务与正在处理的任务冲突，请核查检测资源组的运行状态：%w", err)
		case namedBusError(err, "org.freedesktop.DBus.Error.AccessDenied") || namedBusError(err, "org.freedesktop.systemd1.UnitExists"):
			return startSubmission{}, fmt.Errorf("systemd拒绝提交检测进程，请按原始原因核查启动权限或已有单元配置：%w", err)
		default:
			return submission, fmt.Errorf("未收到systemd的检测启动确认，请核查本次进程的运行状态：%w", err)
		}
	}
	if submission.job == "" || submission.job == "/" {
		return submission, errors.New("systemd未返回本次检测的启动任务编号，请核查运行状态")
	}
	submission.observed = true
	m.sliceReference = true
	// The worker has only pipes at this point. No envelope or credential
	// can be written until both this check and its cgroup handshake pass.
	p, unit, err := m.sliceUnit(ctx, false)
	if err == nil {
		err = m.validateSliceUnit(ctx, p, unit)
	}
	if err != nil {
		m.sliceValidated = false
		return submission, fmt.Errorf("检测程序已交给systemd，但无法核验资源限制：%w", err)
	}
	m.sliceValidated = true
	return submission, nil
}
func firstExecPath(v dbus.Variant) string {
	x := reflect.ValueOf(v.Value())
	if x.Kind() != reflect.Slice || x.Len() == 0 {
		return ""
	}
	x = x.Index(0)
	for x.Kind() == reflect.Interface {
		x = x.Elem()
	}
	if x.Kind() == reflect.Struct && x.NumField() > 0 {
		if s, ok := x.Field(0).Interface().(string); ok {
			return s
		}
	}
	if x.Kind() == reflect.Slice && x.Len() > 0 {
		if s, ok := x.Index(0).Interface().(string); ok {
			return s
		}
	}
	return ""
}

// cgroupMemoryPeak reads the unit's own cgroup while it still exists, so the
// peak works on systemd below 255 (no MemoryPeak property). memory.peak is the
// exact kernel peak (Linux 5.19+); older kernels fall back to memory.current,
// sampled on every 75ms check. Unreadable values mean "no peak" (0).
// cgroupRoot is where inspect reads unit cgroups; tests point it at a fixture.
var cgroupRoot = "/sys/fs/cgroup"

func cgroupMemoryPeak(dir string) uint64 {
	for _, name := range []string{"memory.peak", "memory.current"} {
		raw, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			continue
		}
		if n, err := strconv.ParseUint(strings.TrimSpace(string(raw)), 10, 64); err == nil {
			return n
		}
		return 0
	}
	return 0
}
func (m *systemManager) workerProperties(ctx context.Context, name string) (dbus.ObjectPath, map[string]dbus.Variant, error) {
	p, err := m.path(ctx, name)
	if err != nil {
		return "", nil, err
	}
	props, err := m.props(ctx, p, "Service")
	if err != nil {
		return "", nil, err
	}
	if s, _ := props["Slice"].Value().(string); s != sliceName || firstExecPath(props["ExecStart"]) != m.binary {
		return "", nil, fmt.Errorf("检测程序归属与预期不符，拒绝操作不明进程")
	}
	return p, props, nil
}

// The caller has a definitive refusal for this exact name. Only its own
// transient definition can be released here, without stopping either unit.
func (m *systemManager) reclaimRefusedWorker(ctx context.Context, name string) (startSubmission, error) {
	if err := lockContext(ctx, &unitLifecycle); err != nil {
		return startSubmission{}, err
	}
	defer unitLifecycle.Unlock()
	path, service, err := m.workerProperties(ctx, name)
	if namedBusError(err, "org.freedesktop.systemd1.NoSuchUnit") {
		return startSubmission{}, nil
	}
	if err != nil {
		return startSubmission{}, err
	}
	main, mainKnown := service["MainPID"].Value().(uint32)
	control, controlKnown := service["ControlPID"].Value().(uint32)
	if main != 0 || control != 0 {
		return startSubmission{possible: true, observed: true}, errors.New("首次被拒绝的检测程序仍有进程，需要核查退出")
	}
	unit, err := m.props(ctx, path, "Unit")
	if err != nil {
		return startSubmission{}, err
	}
	job, err := jobOf(unit)
	if err != nil {
		return startSubmission{}, err
	}
	state, _ := unit["ActiveState"].Value().(string)
	if job.ID != 0 || state != "" && state != "inactive" {
		startJob := m.pendingStartJob(ctx, job)
		return startSubmission{possible: true, observed: startJob != "", job: startJob}, errors.New("首次被拒绝的检测程序仍有任务或未停止，需要核查退出")
	}
	if _, known := service["ControlGroup"].Value().(string); !mainKnown || !controlKnown || !known || state == "" {
		return startSubmission{}, errors.New("无法完整核对首次被拒绝的检测程序")
	}
	populated, err := slicePopulated(service)
	if err != nil {
		return startSubmission{}, err
	}
	if populated {
		return startSubmission{possible: true}, errors.New("首次被拒绝的检测程序所在组仍有进程，需要核查退出")
	}
	if err := m.call(ctx, "UnrefUnit", name).Err; err != nil && !namedBusError(err, "org.freedesktop.systemd1.NoSuchUnit") {
		return startSubmission{}, err
	}
	for ctx.Err() == nil {
		if _, err := m.path(ctx, name); namedBusError(err, "org.freedesktop.systemd1.NoSuchUnit") {
			return startSubmission{}, nil
		} else if err != nil {
			return startSubmission{}, err
		}
		if !waitUnitChange(ctx) {
			break
		}
	}
	return startSubmission{}, fmt.Errorf("首次被拒绝的检测单元没有在准备时限内卸载：%w", ctx.Err())
}

func (m *systemManager) observedStart(ctx context.Context, name string) (dbus.ObjectPath, bool) {
	p, props, err := m.workerProperties(ctx, name)
	if err != nil {
		return "", false
	}
	hasPID := workerHasPID(props)
	unit, err := m.props(ctx, p, "Unit")
	if err != nil {
		return "", hasPID
	}
	job, err := jobOf(unit)
	if err != nil {
		return "", hasPID
	}
	startJob := m.pendingStartJob(ctx, job)
	return startJob, startJob != "" || hasPID
}

func (m *systemManager) pendingStartJob(ctx context.Context, job unitJob) dbus.ObjectPath {
	if job.ID == 0 || job.Path == "" || job.Path == "/" {
		return ""
	}
	if kind, err := m.jobType(ctx, job.Path); err == nil && kind == "start" {
		return job.Path
	}
	return ""
}

func workerHasPID(props map[string]dbus.Variant) bool {
	return number(props["MainPID"]) != 0 || number(props["ControlPID"]) != 0
}

func (m *systemManager) inspect(ctx context.Context, name string) (ExitInfo, error) {
	p, props, err := m.workerProperties(ctx, name)
	if err != nil {
		return ExitInfo{}, err
	}
	info := ExitInfo{Result: fmt.Sprint(props["Result"].Value())}
	// systemd 255+ answers UINT64_MAX when it cannot read the peak.
	if peak := number(props["MemoryPeak"]); peak != math.MaxUint64 {
		info.MemoryPeak = peak
	}
	group, _ := props["ControlGroup"].Value().(string)
	populated := workerHasPID(props)
	if group != "" {
		events, e := os.ReadFile(filepath.Join(cgroupRoot, group, "cgroup.events"))
		if e == nil {
			populated = populated || strings.Contains(string(events), "populated 1")
		} else if !os.IsNotExist(e) {
			return info, fmt.Errorf("无法确认检测进程组是否清空：%w", e)
		}
		info.MemoryPeak = max(info.MemoryPeak, cgroupMemoryPeak(filepath.Join(cgroupRoot, group)))
	}
	if !populated {
		unit, err := m.props(ctx, p, "Unit")
		if err != nil {
			return info, err
		}
		job, err := jobOf(unit)
		if err != nil {
			return info, err
		}
		state, _ := unit["ActiveState"].Value().(string)
		info.Exited = job.ID == 0 && (state == "inactive" || state == "failed")
	}
	info.OOM = info.Result == "oom-kill"
	return info, nil
}

func (m *systemManager) jobGone(ctx context.Context, job dbus.ObjectPath) (bool, error) {
	if job == "" {
		return true, nil
	}
	_, err := m.props(ctx, job, "Job")
	if unitMissing(err) || namedBusError(err, "org.freedesktop.systemd1.NoSuchJob") {
		return true, nil
	}
	return false, err
}

func (m *systemManager) stop(ctx context.Context, name string) error {
	if _, err := m.inspect(ctx, name); err != nil {
		return err
	}
	if err := m.call(ctx, "StopUnit", name, "replace").Err; err != nil {
		return err
	}
	return nil
}
func (m *systemManager) kill(ctx context.Context, name string) error {
	if _, err := m.inspect(ctx, name); err != nil {
		return err
	}
	return m.call(ctx, "KillUnit", name, "all", int32(9)).Err
}
func (m *systemManager) release(name string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	return m.releaseContext(ctx, name)
}
func (m *systemManager) releaseContext(ctx context.Context, name string) (err error) {
	defer func() { err = errors.Join(err, m.conn.Close()) }()
	if err = lockContext(ctx, &unitLifecycle); err != nil {
		return err
	}
	defer unitLifecycle.Unlock()
	if name != "" {
		_ = m.call(ctx, "UnrefUnit", name).Err
		_ = m.call(ctx, "ResetFailedUnit", name).Err
	}
	if m.sliceValidated {
		err = m.stopEmptySlice(ctx, name)
	}
	if m.sliceReference {
		if unrefErr := m.call(ctx, "UnrefUnit", sliceName).Err; unrefErr != nil && !unitMissing(unrefErr) {
			err = errors.Join(err, fmt.Errorf("检测程序已关闭，但无法释放内存限制的连接引用；请核查systemd运行状态：%w", unrefErr))
		}
	}
	return err
}

// StopWhenUnneeded is rate limited by systemd (16 automatic stops/10 seconds).
// Explicitly stop only after all our services/jobs and the whole slice are empty.
// The creation lock prevents a new start between the check and StopUnit.
func (m *systemManager) stopEmptySlice(ctx context.Context, released string) error {
	for {
		var units []listedUnit
		if err := m.call(ctx, "ListUnitsByPatterns", []string{}, []string{"transithub-chanshui-run-*.service", "transithub-chanshui-query-*.service"}).Store(&units); err != nil {
			return fmt.Errorf("检测已退出，但无法核查空进程组回收：%w", err)
		}
		ownTransition := false
		for _, u := range units {
			if u.JobID == 0 && (u.ActiveState == "inactive" || u.ActiveState == "failed") {
				continue
			}
			if u.Name != released {
				return nil // Another run/query is active or has a start job queued.
			}
			ownTransition = true
		}
		if !ownTransition {
			break
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("检测程序已结束，但仍无法确认结束处理完成，请核查运行状态后重试：%w", ctx.Err())
		case <-time.After(20 * time.Millisecond):
		}
	}
	p, unit, err := m.sliceUnit(ctx, false)
	if err != nil {
		if unitMissing(err) {
			return nil
		}
		return fmt.Errorf("无法核查检测空进程组：%w", err)
	}
	props, err := m.props(ctx, p, "Slice")
	if err != nil {
		if unitMissing(err) {
			return nil
		}
		return err
	}
	if err := validateSlice(props, unit); err != nil {
		return fmt.Errorf("无法复核资源限制，未停止现有检测资源组：%w", err)
	}
	populated, err := slicePopulated(props)
	if err != nil || populated {
		return err
	}
	job, err := jobOf(unit)
	if err != nil {
		return err
	}
	state, _ := unit["ActiveState"].Value().(string)
	if job.ID == 0 && (state == "inactive" || state == "failed") {
		return nil
	}
	if job.ID != 0 && state != "deactivating" {
		stopping, err := m.isStopJob(ctx, job)
		if err != nil {
			return fmt.Errorf("无法确认现有资源组任务，未请求停止：%w", err)
		}
		if !stopping {
			return nil
		}
	}
	stopJob := job.Path
	if job.ID == 0 && state != "deactivating" {
		if err := m.call(ctx, "StopUnit", sliceName, "fail").Store(&stopJob); err != nil {
			return fmt.Errorf("检测程序已退出，但空进程组尚未回收，请核查运行状态后重试：%w", err)
		}
	} else if job.ID == 0 {
		stopJob = ""
	}
	for {
		gone, err := m.jobGone(ctx, stopJob)
		if err != nil {
			return err
		}
		props, err := m.props(ctx, p, "Unit")
		if gone && unitMissing(err) {
			return nil
		}
		if err != nil && !unitMissing(err) {
			return err
		}
		if gone && err == nil {
			current, err := jobOf(props)
			if err != nil {
				return err
			}
			state, _ := props["ActiveState"].Value().(string)
			if current.ID == 0 && (state == "inactive" || state == "failed") {
				limits, err := m.props(ctx, p, "Slice")
				if unitMissing(err) {
					return nil
				}
				if err != nil {
					return err
				}
				populated, err := slicePopulated(limits)
				if err != nil || !populated {
					return err
				}
			}
		}
		if !waitUnitChange(ctx) {
			return fmt.Errorf("检测程序已退出，但空进程组回收等待超时，请核查运行状态后重试：%w", ctx.Err())
		}
	}
}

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
