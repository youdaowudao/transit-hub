package chanshui

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"transithub/backend/internal/config"

	"github.com/godbus/dbus/v5"
)

type managerCall struct {
	method string
	args   []any
}
type fakeManagerConnection struct {
	t                                                      *testing.T
	exists                                                 bool
	calls                                                  []managerCall
	props, unit                                            map[string]dbus.Variant
	units                                                  []listedUnit
	startErr, refErr, propsErr, stopErr, listErr, closeErr error
	closed                                                 int
	rejectEmptySlice                                       bool
	diskConfigured                                         bool
	jobTypes                                               map[dbus.ObjectPath]string
	workerName                                             string
	worker                                                 map[string]dbus.Variant
	workerUnit                                             map[string]dbus.Variant
	beforeCall                                             func(string, dbus.ObjectPath, []any)
}
type fakeManagerObject struct {
	dbus.BusObject
	conn *fakeManagerConnection
	path dbus.ObjectPath
}

func (f *fakeManagerConnection) Object(_ string, path dbus.ObjectPath) dbus.BusObject {
	return fakeManagerObject{conn: f, path: path}
}
func (f *fakeManagerConnection) Close() error { f.closed++; return f.closeErr }
func (o fakeManagerObject) CallWithContext(_ context.Context, method string, _ dbus.Flags, args ...any) *dbus.Call {
	f := o.conn
	f.calls = append(f.calls, managerCall{method, args})
	if f.beforeCall != nil {
		f.beforeCall(method, o.path, args)
	}
	result := &dbus.Call{}
	switch strings.TrimPrefix(method, managerInterface+".") {
	case "GetUnit":
		if f.workerName != "" && args[0] == f.workerName && f.workerUnit != nil {
			result.Body = []any{dbus.ObjectPath("/unit/worker")}
		} else if !f.exists || args[0] != sliceName {
			result.Err = dbus.Error{Name: "org.freedesktop.systemd1.NoSuchUnit"}
		} else {
			result.Body = []any{dbus.ObjectPath("/unit/slice")}
		}
	case "LoadUnit":
		f.exists = true
		if !f.diskConfigured {
			f.unit["ActiveState"] = dbus.MakeVariant("inactive")
			f.unit["FragmentPath"] = dbus.MakeVariant("")
		}
		result.Body = []any{dbus.ObjectPath("/unit/slice")}
	case "StartTransientUnit":
		if f.rejectEmptySlice && args[0] == sliceName {
			result.Err = dbus.Error{Name: "org.freedesktop.systemd1.TransactionIsDestructive", Body: []any{"slice has 'stop' job queued"}}
		} else if f.startErr != nil {
			result.Err = f.startErr
		} else {
			f.exists = true
			if len(args[3].([]unitAux)) > 0 {
				f.unit["Transient"] = dbus.MakeVariant(true)
				f.unit["FragmentPath"] = dbus.MakeVariant("/transient/transithub-chanshui.slice")
			}
			f.unit["ActiveState"] = dbus.MakeVariant("active")
			result.Body = []any{dbus.ObjectPath("/job/1")}
		}
	case "RefUnit":
		result.Err = f.refErr
	case "UnrefUnit", "ResetFailedUnit":
	case "ListUnitsByPatterns":
		result.Err = f.listErr
		result.Body = []any{f.units}
	case "StopUnit":
		result.Err = f.stopErr
		if f.stopErr == nil {
			f.unit["ActiveState"] = dbus.MakeVariant("inactive")
			result.Body = []any{dbus.ObjectPath("/job/2")}
		}
	case "org.freedesktop.DBus.Properties.GetAll":
		if strings.HasSuffix(args[0].(string), ".Job") {
			if job, ok := f.jobTypes[o.path]; ok {
				result.Body = []any{map[string]dbus.Variant{"JobType": dbus.MakeVariant(job)}}
			} else {
				result.Err = dbus.Error{Name: "org.freedesktop.systemd1.NoSuchJob"}
			}
		} else if o.path == "/unit/worker" {
			if strings.HasSuffix(args[0].(string), ".Service") {
				result.Body = []any{f.worker}
			} else {
				result.Body = []any{f.workerUnit}
			}
		} else if strings.HasSuffix(args[0].(string), ".Slice") {
			result.Body = []any{f.props}
			result.Err = f.propsErr
			f.propsErr = nil // A transient read failure must permit cleanup to recheck.
		} else {
			result.Body = []any{f.unit}
		}
	default:
		f.t.Errorf("unexpected manager operation %s", method)
		result.Err = errors.New("unexpected manager operation")
	}
	return result
}

func TestChanshuiColdLaunchSharesTransactionWithBudget(t *testing.T) {
	m, f := managerFixture(t)
	f.rejectEmptySlice = true
	if err := m.checkSlice(t.Context()); err != nil {
		t.Fatalf("availability started a consumerless slice: %v", err)
	}
	if got := len(callsNamed(f, "StartTransientUnit")); got != 0 {
		t.Fatalf("availability submitted %d start transactions", got)
	}
	file, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	const name = "transithub-chanshui-run-cold-fixture.service"
	_, err = m.start(t.Context(), name, "run", RunnerConfig{Manager: "user", BinaryPath: m.binary}, 128<<20, 60, file, file, file)
	if err != nil {
		t.Fatal(err)
	}
	starts := callsNamed(f, "StartTransientUnit")
	if len(starts) != 1 || starts[0].args[0] != name || starts[0].args[1] != "fail" {
		t.Fatalf("cold start must submit one worker transaction: %v", starts)
	}
	aux := starts[0].args[3].([]unitAux)
	if len(aux) != 1 || aux[0].Name != sliceName {
		t.Fatalf("worker transaction has no shared slice: %v", aux)
	}
	for _, props := range [][]unitProperty{starts[0].args[2].([]unitProperty), aux[0].Properties} {
		values := make(map[string]any)
		for _, p := range props {
			values[p.Name] = p.Value.Value()
		}
		if values["AddRef"] != true {
			t.Fatal("cannot retain the worker and slice before separate D-Bus calls")
		}
	}
	limits := make(map[string]any)
	for _, p := range aux[0].Properties {
		limits[p.Name] = p.Value.Value()
	}
	for key, want := range map[string]any{"MemoryAccounting": true, "MemoryMax": MemoryCeiling, "MemoryHigh": uint64(450000000), "MemorySwapMax": uint64(0), "TasksMax": uint64(64), "StopWhenUnneeded": true} {
		if limits[key] != want {
			t.Errorf("%s=%v want %v", key, limits[key], want)
		}
	}
	if len(callsNamed(f, "RefUnit")) != 0 {
		t.Fatal("transient creation added a duplicate reference")
	}
	if err := m.release(name); err != nil {
		t.Fatal(err)
	}
	if f.closed != 1 || len(callsNamed(f, "UnrefUnit")) != 2 || len(callsNamed(f, "StopUnit")) != 1 {
		t.Fatal("worker release failed to release references or reclaim its idle budget")
	}
}

func TestChanshuiUnresolvedSubmissionDoesNotConfirmExitFromMissingUnit(t *testing.T) {
	m, _ := managerFixture(t)
	p := &process{manager: m, name: "transithub-chanshui-run-late-fixture.service"}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Millisecond)
	defer cancel()
	if p.awaitExit(ctx) || p.info().Exited {
		t.Fatal("a missing unit before systemd confirms submission was treated as exited")
	}
}

func TestChanshuiUnresolvedSubmissionKeepsLateJobUntilActuallyFinished(t *testing.T) {
	m, f := managerFixture(t)
	const name = "transithub-chanshui-run-late-fixture.service"
	const job = dbus.ObjectPath("/job/8")
	f.workerName = name
	f.worker = map[string]dbus.Variant{
		"Slice": dbus.MakeVariant(sliceName), "ExecStart": dbus.MakeVariant([]unitExec{{Path: m.binary}}),
		"MainPID": dbus.MakeVariant(uint32(0)), "Result": dbus.MakeVariant("success"),
	}
	lookups := 0
	f.beforeCall = func(method string, _ dbus.ObjectPath, args []any) {
		if method != managerInterface+".GetUnit" || args[0] != name {
			return
		}
		lookups++
		if lookups == 2 {
			f.workerUnit = map[string]dbus.Variant{"Job": dbus.MakeVariant([]any{uint32(8), job}), "ActiveState": dbus.MakeVariant("inactive")}
			f.jobTypes = map[dbus.ObjectPath]string{job: "start"}
		}
		if lookups == 4 {
			f.workerUnit["Job"] = dbus.MakeVariant([]any{uint32(0), dbus.ObjectPath("/")})
		}
		if lookups == 5 {
			delete(f.jobTypes, job)
		}
	}
	p := &process{manager: m, name: name}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if !p.awaitExit(ctx) || lookups < 5 || !p.info().Exited || p.startJob != job {
		t.Fatalf("exit must wait for the late start job and its removal: %d %+v %s", lookups, p.info(), p.startJob)
	}
}

func TestChanshuiLaunchWaitsUntilExistingStopJobIsRemoved(t *testing.T) {
	m, f := managerFixture(t)
	f.exists = true
	const job = dbus.ObjectPath("/job/6")
	f.unit["Job"] = dbus.MakeVariant([]any{uint32(6), job})
	f.jobTypes = map[dbus.ObjectPath]string{job: "stop"}
	jobReads := 0
	f.beforeCall = func(method string, path dbus.ObjectPath, args []any) {
		if method == managerInterface+".StartTransientUnit" && f.jobTypes[job] != "" {
			t.Fatal("worker submitted before the old stop job disappeared")
		}
		if path == job {
			jobReads++
			f.unit["ActiveState"] = dbus.MakeVariant("inactive")
			if jobReads == 2 {
				delete(f.jobTypes, job)
				f.unit["Job"] = dbus.MakeVariant([]any{uint32(0), dbus.ObjectPath("/")})
			}
		}
	}
	file, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	result, err := m.start(ctx, "transithub-chanshui-run-waiter.service", "run", RunnerConfig{BinaryPath: m.binary}, 128<<20, 60, file, file, file)
	if err != nil || result.job == "" || jobReads != 2 || len(callsNamed(f, "StartTransientUnit")) != 1 {
		t.Fatalf("did not wait for one safe submission: %+v %d %v", result, jobReads, err)
	}
}
func managerFixture(t *testing.T) (*systemManager, *fakeManagerConnection) {
	f := &fakeManagerConnection{t: t, props: map[string]dbus.Variant{"MemoryMax": dbus.MakeVariant(MemoryCeiling), "MemorySwapMax": dbus.MakeVariant(uint64(0)), "TasksMax": dbus.MakeVariant(uint64(64)), "ControlGroup": dbus.MakeVariant("")}, unit: map[string]dbus.Variant{
		"StopWhenUnneeded": dbus.MakeVariant(true), "ActiveState": dbus.MakeVariant("active"), "LoadState": dbus.MakeVariant("loaded"),
		"Transient": dbus.MakeVariant(false), "FragmentPath": dbus.MakeVariant("/config/transithub-chanshui.slice"), "SourcePath": dbus.MakeVariant(""), "DropInPaths": dbus.MakeVariant([]string{}),
		"Job": dbus.MakeVariant([]any{uint32(0), dbus.ObjectPath("/")}),
	}}
	return &systemManager{conn: f, binary: "/project/probe"}, f
}
func callsNamed(f *fakeManagerConnection, name string) []managerCall {
	var found []managerCall
	for _, c := range f.calls {
		if c.method == managerInterface+"."+name {
			found = append(found, c)
		}
	}
	return found
}
func requireNoRuntimeCreation(t *testing.T, f *fakeManagerConnection) {
	t.Helper()
	for _, name := range []string{"StartTransientUnit", "LoadUnit", "SetUnitProperties"} {
		if len(callsNamed(f, name)) != 0 {
			t.Fatalf("existing configuration was changed: %s", name)
		}
	}
}

func TestChanshuiManagerUsesHubIdentityAndExplicitChoice(t *testing.T) {
	expected := "user"
	if os.Geteuid() == 0 {
		expected = "system"
	}
	for _, choice := range []string{"", "user", "system", "invalid-explicit"} {
		s := NewService(config.Config{ChanshuiEnabled: true, ChanshuiSystemdManager: choice}, nil, nil)
		want := choice
		if want == "" {
			want = expected
		}
		if got := s.runner.(*Runner).cfg.Manager; got != want {
			t.Fatalf("manager choice %q became %q; want %q", choice, got, want)
		}
	}
	s := NewService(config.Config{APIOnly: true, ChanshuiEnabled: true}, nil, nil)
	if err := s.ensureInitialized(t.Context()); err == nil || !strings.Contains(err.Error(), "接口") {
		t.Fatalf("APIOnly did not explain refusal: %v", err)
	}
	if s.cfg.ChanshuiEnabled {
		t.Fatal("APIOnly enabled model execution")
	}
}
func TestChanshuiLaunchLoadsUnloadedDiskConfiguration(t *testing.T) {
	for _, valid := range []bool{true, false} {
		m, f := managerFixture(t)
		f.diskConfigured = true
		if !valid {
			f.props["MemorySwapMax"] = dbus.MakeVariant(uint64(1))
		}
		file, err := os.Open(os.DevNull)
		if err != nil {
			t.Fatal(err)
		}
		defer file.Close()
		submission, err := m.start(t.Context(), "disk-fixture.service", "run", RunnerConfig{BinaryPath: m.binary}, 128<<20, 60, file, file, file)
		if len(callsNamed(f, "LoadUnit")) != 1 {
			t.Fatalf("launch did not check unloaded installed configuration: %v", f.calls)
		}
		starts := callsNamed(f, "StartTransientUnit")
		if valid {
			if err != nil || submission.job == "" || len(starts) != 1 || len(starts[0].args[3].([]unitAux)) != 0 {
				t.Fatalf("valid installed slice was not reused: %+v %v %v", submission, err, starts)
			}
		} else {
			if err == nil || submission.possible || len(starts) != 0 || m.sliceValidated {
				t.Fatalf("invalid installed slice permitted submission: %+v %v", submission, err)
			}
		}
		if err := m.release(""); err != nil {
			t.Fatal(err)
		}
		if !valid && len(callsNamed(f, "StopUnit")) != 0 {
			t.Fatal("failed validation stopped an installed slice")
		}
	}
}

func TestChanshuiSliceRejectsBadExistingLimitsWithoutChangingThem(t *testing.T) {
	for _, item := range []struct {
		name, key string
		value     any
		missing   bool
	}{
		{"missing-swap", "MemorySwapMax", nil, true}, {"invalid-swap", "MemorySwapMax", "0", false}, {"negative-swap", "MemorySwapMax", int64(-1), false}, {"nonzero-swap", "MemorySwapMax", uint64(1), false},
		{"missing-max", "MemoryMax", nil, true}, {"invalid-max", "MemoryMax", true, false}, {"excessive-max", "MemoryMax", MemoryCeiling + 1, false}, {"no-max", "MemoryMax", uint64(0), false},
		{"missing-tasks", "TasksMax", nil, true}, {"invalid-tasks", "TasksMax", "64", false}, {"excessive-tasks", "TasksMax", uint64(65), false},
	} {
		t.Run(item.name, func(t *testing.T) {
			m, f := managerFixture(t)
			f.exists = true
			if item.missing {
				delete(f.props, item.key)
			} else {
				f.props[item.key] = dbus.MakeVariant(item.value)
			}
			if err := m.checkSlice(t.Context()); err == nil {
				t.Fatal("bad existing limit accepted")
			}
			requireNoRuntimeCreation(t, f)
			if len(callsNamed(f, "StopUnit")) != 0 {
				t.Fatal("bad existing slice was modified")
			}
			_ = f.Close()
		})
	}
	m, f := managerFixture(t)
	f.exists = true
	f.unit["StopWhenUnneeded"] = dbus.MakeVariant(false)
	if err := m.checkSlice(t.Context()); err == nil {
		t.Fatal("disabled empty-group cleanup accepted")
	}
	requireNoRuntimeCreation(t, f)
	_ = f.Close()
}
func TestChanshuiExistingHighAndAccountingRemainCompatible(t *testing.T) {
	for _, custom := range []bool{false, true} {
		m, f := managerFixture(t)
		f.exists = true
		if custom {
			f.props["MemoryHigh"] = dbus.MakeVariant(uint64(480000000))
			f.props["MemoryAccounting"] = dbus.MakeVariant(false)
		}
		if err := m.checkSlice(t.Context()); err != nil {
			t.Fatalf("old valid hard budget rejected: %v", err)
		}
		requireNoRuntimeCreation(t, f)
		_ = m.release("")
	}
}
func TestChanshuiAcceptedWorkerWithFailedBudgetVerificationIsNotARefusedSubmission(t *testing.T) {
	for _, failure := range []string{"read", "limits"} {
		t.Run(failure, func(t *testing.T) {
			m, f := managerFixture(t)
			switch failure {
			case "read":
				f.propsErr = errors.New("properties denied")
			case "limits":
				f.props["MemoryMax"] = dbus.MakeVariant(MemoryCeiling + 1)
			}
			file, err := os.Open(os.DevNull)
			if err != nil {
				t.Fatal(err)
			}
			defer file.Close()
			submission, err := m.start(t.Context(), "limits-fixture.service", "run", RunnerConfig{BinaryPath: m.binary}, 128<<20, 60, file, file, file)
			if err == nil || !submission.possible || submission.job == "" || m.sliceValidated {
				t.Fatalf("post-submission failure lost the known worker job: %+v %v", submission, err)
			}
			if err := m.release(""); err != nil {
				t.Fatal(err)
			}
			if f.closed != 1 || len(callsNamed(f, "StopUnit")) != 0 {
				t.Fatal("unvalidated shared slice was stopped or connection leaked")
			}
		})
	}
}

func TestChanshuiExistingSliceReferenceFailureDoesNotReplaceConfiguration(t *testing.T) {
	m, f := managerFixture(t)
	f.exists = true
	f.refErr = errors.New("reference denied")
	file, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if submission, err := m.start(t.Context(), "ref-fixture.service", "run", RunnerConfig{BinaryPath: m.binary}, 128<<20, 60, file, file, file); err == nil || submission.possible || !strings.Contains(err.Error(), "无法保持检测资源组") {
		t.Fatalf("reference failure not reported: %+v %v", submission, err)
	}
	requireNoRuntimeCreation(t, f)
	if len(callsNamed(f, "StopUnit")) != 0 {
		t.Fatal("existing failed reference changed budget")
	}
	_ = f.Close()
}

func TestChanshuiReleaseNeverStopsAnotherActiveQueryOrRun(t *testing.T) {
	for _, name := range []string{"transithub-chanshui-query-other.service", "transithub-chanshui-run-other.service"} {
		m, f := managerFixture(t)
		f.exists = true
		m.sliceValidated, m.sliceReference = true, true
		f.units = []listedUnit{{Name: name, ActiveState: "active"}}
		if err := m.release("transithub-chanshui-query-finished.service"); err != nil {
			t.Fatal(err)
		}
		if len(callsNamed(f, "StopUnit")) != 0 {
			t.Fatal("closed connection stopped another active query/run")
		}
		if f.closed != 1 || len(callsNamed(f, "UnrefUnit")) != 2 {
			t.Fatal("active sibling prevented connection references from closing")
		}
	}
}
func TestChanshuiReleaseErrorsStillCloseAllConnectionReferences(t *testing.T) {
	for _, failure := range []string{"list", "stop", "close"} {
		t.Run(failure, func(t *testing.T) {
			m, f := managerFixture(t)
			f.exists = true
			m.sliceValidated, m.sliceReference = true, true
			switch failure {
			case "list":
				f.listErr = errors.New("cannot list units")
			case "stop":
				f.stopErr = errors.New("cannot stop slice")
			case "close":
				f.closeErr = errors.New("cannot close bus")
			}
			if err := m.release(""); err == nil {
				t.Fatal("cleanup failure swallowed")
			}
			if f.closed != 1 || len(callsNamed(f, "UnrefUnit")) != 1 {
				t.Fatal("cleanup error leaked slice connection reference")
			}
		})
	}
}
func TestChanshuiProcessCloseIsIdempotentAndClosesSlice(t *testing.T) {
	m, f := managerFixture(t)
	f.exists = true
	m.sliceValidated, m.sliceReference = true, true
	dir := t.TempDir()
	files := make([]*os.File, 3)
	for i, name := range []string{"in", "out", "err"} {
		file, err := os.Create(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		files[i] = file
	}
	p := &process{manager: m, name: "transithub-chanshui-query-finished.service", input: files[0], output: files[1], stderr: files[2], exit: ExitInfo{Exited: true}}
	if err := p.close(); err != nil {
		t.Fatal(err)
	}
	if err := p.close(); err != nil {
		t.Fatal(err)
	}
	if f.closed != 1 || len(callsNamed(f, "UnrefUnit")) != 2 || len(callsNamed(f, "StopUnit")) != 1 {
		t.Fatal("normal close leaked references or released twice")
	}
	for _, file := range files {
		if _, err := file.Stat(); err == nil {
			t.Fatal("normal close retained a pipe/file")
		}
	}
}
