package chanshui

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
)

// Unlike actualSlice, this deliberately does not install or pre-create a slice.
func TestChanshuiActualBootstrapWithoutManualSlice(t *testing.T) {
	if os.Getenv("TRANSITHUB_CHANSHUI_RESOURCE_TEST") != "1" {
		t.Skip("requires explicit resource test opt-in")
	}
	root, err := filepath.Abs("../../../..")
	if err != nil {
		t.Fatal(err)
	}
	dir, err := os.MkdirTemp(filepath.Join(root, ".cache"), "chanshui-bootstrap-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Error(err)
		}
	})
	helper := filepath.Join(dir, "memory-probe")
	build := exec.Command("/usr/local/go/bin/go", "build", "-p=1", "-o", helper, "./internal/modules/chanshui/testdata/memory_probe.go")
	build.Dir = filepath.Join(root, "backend")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build explicit resource probe: %v: %s", err, output)
	}
	conn, err := dbus.Dial("unix:path=/run/user/" + strconv.Itoa(os.Getuid()) + "/bus")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if err = conn.Auth(nil); err == nil {
		err = conn.Hello()
	}
	if err != nil {
		t.Fatal(err)
	}
	var existing dbus.ObjectPath
	err = conn.Object("org.freedesktop.systemd1", managerPath).Call(managerInterface+".GetUnit", 0, sliceName).Store(&existing)
	if err == nil {
		t.Fatal("本项必须在没有预装/预建检测slice的隔离现场执行，当前存在已加载单元，未运行探针")
	}
	if e, ok := err.(dbus.Error); !ok || e.Name != "org.freedesktop.systemd1.NoSuchUnit" {
		t.Fatalf("cannot confirm absent slice: %v", err)
	}
	runner := NewRunner(RunnerConfig{DisableBankSync: true, BinaryPath: helper, DataDir: dir, ProjectDir: root, Manager: "user"})
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	if err := runner.Available(ctx); err != nil {
		t.Fatalf("没有人工安装slice时，程序必须能自动核验冷启动环境：%v", err)
	}
	var loaded dbus.ObjectPath
	if err := conn.Object("org.freedesktop.systemd1", managerPath).Call(managerInterface+".GetUnit", 0, sliceName).Store(&loaded); err == nil {
		var props map[string]dbus.Variant
		if err := conn.Object("org.freedesktop.systemd1", loaded).Call("org.freedesktop.DBus.Properties.GetAll", 0, "org.freedesktop.systemd1.Unit").Store(&props); err != nil {
			t.Fatal(err)
		}
		job, err := jobOf(props)
		if err != nil || !syntheticSlice(props, job) {
			t.Fatalf("availability started or created a consumerless slice: %v %v", props["ActiveState"], err)
		}
	} else if !unitMissing(err) {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanup, done := context.WithTimeout(context.Background(), 12*time.Second)
		defer done()
		if err := runner.Shutdown(cleanup); err != nil {
			t.Error(err)
		}
		assertActualEmpty(t, conn)
	})
	assertActualEmpty(t, conn)
	owner := Owner{UserID: "bootstrap-resource", WorkspaceID: "isolated-bootstrap"}
	for i := 0; i < 20; i++ {
		response, err := runner.Query(ctx, Envelope{V: 1, Operation: "normal-query", Owner: owner}, nil, false)
		if err != nil {
			t.Fatal(err)
		}
		var body struct {
			PID   int    `json:"pid"`
			Max   uint64 `json:"memoryMax"`
			Slice uint64 `json:"sliceMax"`
			Swap  uint64 `json:"swapMax"`
			Tasks uint64 `json:"sliceTasksMax"`
		}
		err = json.NewDecoder(response.Body).Decode(&body)
		_, drainErr := io.Copy(io.Discard, response.Body)
		closeErr := response.Body.Close()
		if err != nil || drainErr != nil || closeErr != nil {
			t.Fatalf("query/cleanup: %v / %v / %v", err, drainErr, closeErr)
		}
		if body.Max != 64*1024*1024 || body.Slice > MemoryCeiling || MemoryCeiling-body.Slice >= uint64(os.Getpagesize()) || body.Swap != 0 || body.Tasks != 64 {
			t.Fatalf("query %d did not enforce actual limits: %+v", i, body)
		}
		if _, err := os.Stat(filepath.Join("/proc", strconv.Itoa(body.PID))); !os.IsNotExist(err) {
			t.Fatalf("query %d process remains", i)
		}
		if i == 0 {
			job, err := runner.Start(ctx, Envelope{V: 1, Operation: "normal-run", Owner: owner}, Credential{BaseURL: "https://unused.invalid", Key: "isolated-resource-test-placeholder", Protocol: "chat"}, 128, 60)
			if err != nil {
				t.Fatalf("first run after a cold query failed: %v", err)
			}
			waitActualJob(t, job, 10*time.Second)
			if info := job.Info(); info.TaskMemoryMaxBytes != 128<<20 || info.SliceMemoryMaxBytes != body.Slice || info.SwapMaxBytes != 0 || info.OOM {
				t.Fatalf("cold run did not confirm actual cgroup limits: %+v", info)
			}
		}
		assertActualEmpty(t, conn)
	}
	if err := runner.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	t.Log("absent slice bootstrapped by its first query; first run and 20 queries enforced limits and exited")
}

func TestChanshuiActualQueryWaitsForPendingSliceStop(t *testing.T) {
	if os.Getenv("TRANSITHUB_CHANSHUI_RESOURCE_TEST") != "1" {
		t.Skip("requires explicit systemd stop-job acceptance opt-in")
	}
	root, err := filepath.Abs("../../../..")
	if err != nil {
		t.Fatal(err)
	}
	dir := actualResourceDataDir(t, root, "chanshui-slice-stop-")
	helper := filepath.Join(dir, "memory-probe")
	build := exec.Command("/usr/local/go/bin/go", "build", "-p=1", "-o", helper, "./internal/modules/chanshui/testdata/memory_probe.go")
	build.Dir = filepath.Join(root, "backend")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build explicit resource probe: %v: %s", err, output)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	runner := NewRunner(RunnerConfig{DisableBankSync: true, BinaryPath: helper, DataDir: dir, ProjectDir: root, Manager: "user"})
	manager, err := connectManager(ctx, runner.cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.conn.Close()
	requireIsolatedSlice(t, ctx, manager)
	guard := fmt.Sprintf("transithub-chanshui-stop-fixture-%d.service", os.Getpid())
	waiting, release := filepath.Join(dir, "stopping"), filepath.Join(dir, "release")
	allowStop := func() error { return os.WriteFile(release, nil, 0600) }
	defer func() {
		cancel()
		if err := allowStop(); err != nil {
			t.Error(err)
		}
		cleanup, done := context.WithTimeout(context.Background(), 11*time.Second)
		defer done()
		var stop dbus.ObjectPath
		if err := manager.call(cleanup, "StopUnit", guard, "fail").Store(&stop); err != nil && !unitMissing(err) {
			t.Error(err)
		}
		for {
			gone, err := manager.jobGone(cleanup, stop)
			if err != nil || gone {
				if err != nil {
					t.Error(err)
				}
				break
			}
			if !waitUnitChange(cleanup) {
				t.Error("isolated stop fixture was not reclaimed before its deadline")
				break
			}
		}
		if err := runner.Shutdown(cleanup); err != nil {
			t.Error(err)
		}
	}()
	props := []unitProperty{
		{"Type", dbus.MakeVariant("oneshot")}, {"RemainAfterExit", dbus.MakeVariant(true)},
		{"Slice", dbus.MakeVariant(sliceName)}, {"TimeoutStopUSec", dbus.MakeVariant(uint64(8 * time.Second / time.Microsecond))},
		{"ExecStart", dbus.MakeVariant([]unitExec{{"/bin/sh", []string{"/bin/sh", "-c", "exit 0"}, false}})},
		{"ExecStop", dbus.MakeVariant([]unitExec{sliceStopBarrier(waiting, release)})},
	}
	startActualSliceFixture(t, ctx, manager, guard, props, sliceFixtureBudget(nil))
	var stopJob dbus.ObjectPath
	if err := manager.call(ctx, "StopUnit", sliceName, "fail").Store(&stopJob); err != nil {
		t.Fatal(err)
	}
	waitSliceFixtureFile(t, ctx, waiting)
	_, slice, err := manager.sliceUnit(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	sliceJob, err := jobOf(slice)
	if err != nil || sliceJob.ID == 0 || sliceJob.Path != stopJob {
		t.Fatalf("slice does not have the held stop Job %s: %+v %v", stopJob, sliceJob, err)
	}
	if kind, err := manager.jobType(ctx, stopJob); err != nil || kind != "stop" {
		t.Fatalf("expected a real pending stop Job: %s %v", kind, err)
	}

	type outcome struct {
		query *QueryResponse
		err   error
	}
	results := make(chan outcome, 1)
	go func() {
		response, err := runner.Query(ctx, Envelope{V: 1, Operation: "normal-query", Owner: Owner{UserID: "slice-stop-fixture", WorkspaceID: "isolated-stop"}}, nil, false)
		results <- outcome{response, err}
	}()
	for unitLifecycle.TryLock() {
		unitLifecycle.Unlock()
		select {
		case result := <-results:
			if result.query != nil {
				_ = result.query.Body.Close()
			}
			t.Fatalf("query returned before observing the pending stop Job: %v", result.err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(5 * time.Millisecond):
		}
	}
	select {
	case result := <-results:
		if result.query != nil {
			_ = result.query.Body.Close()
		}
		t.Fatalf("query returned before releasing the stop Job %s: %v", stopJob, result.err)
	case <-time.After(120 * time.Millisecond):
	}
	if gone, err := manager.jobGone(ctx, stopJob); err != nil || gone {
		t.Fatalf("did not hold the stop Job through the query's startup wait: gone=%v %v", gone, err)
	}
	if err := allowStop(); err != nil {
		t.Fatal(err)
	}
	var got outcome
	select {
	case got = <-results:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if got.err != nil {
		t.Fatal(got.err)
	}
	var body struct {
		PID   int    `json:"pid"`
		Max   uint64 `json:"memoryMax"`
		Slice uint64 `json:"sliceMax"`
		Swap  uint64 `json:"swapMax"`
		Tasks uint64 `json:"sliceTasksMax"`
	}
	decodeErr := json.NewDecoder(got.query.Body).Decode(&body)
	_, readErr := io.Copy(io.Discard, got.query.Body)
	closeErr := got.query.Body.Close()
	if decodeErr != nil || readErr != nil || closeErr != nil {
		t.Fatalf("real query response/cleanup: %v / %v / %v", decodeErr, readErr, closeErr)
	}
	if body.PID <= 0 || body.Max != 64<<20 || body.Slice > MemoryCeiling || MemoryCeiling-body.Slice >= uint64(os.Getpagesize()) || body.Swap != 0 || body.Tasks != 64 {
		t.Fatalf("query ran outside its original cgroup limits: %+v", body)
	}
	if _, err := os.Stat(filepath.Join("/proc", strconv.Itoa(body.PID))); !os.IsNotExist(err) {
		t.Fatalf("query pid %d still present: %v", body.PID, err)
	}
	if gone, err := manager.jobGone(ctx, stopJob); err != nil || !gone {
		t.Fatalf("old stop Job was not reclaimed: gone=%v %v", gone, err)
	}
	t.Logf("real stop Job %s held during preparation, then disappeared before successful limited query and process exit", stopJob)
}

func requireIsolatedSlice(t *testing.T, ctx context.Context, manager *systemManager) {
	t.Helper()
	_, existing, err := manager.sliceUnit(ctx, false)
	if err != nil {
		if !unitMissing(err) {
			t.Fatal(err)
		}
		return
	}
	job, err := jobOf(existing)
	if err != nil || !syntheticSlice(existing, job) {
		t.Fatal("isolated user manager already has a configured or active detection slice")
	}
}

func sliceStopBarrier(waiting, release string) unitExec {
	return unitExec{"/bin/sh", []string{"/bin/sh", "-c", `set -e; : > "$1"; while [ ! -e "$2" ]; do sleep 0.05; done`, "slice-fixture", waiting, release}, false}
}

func sliceFixtureBudget(extra []unitProperty) []unitAux {
	props := []unitProperty{
		{"MemoryAccounting", dbus.MakeVariant(true)}, {"MemoryMax", dbus.MakeVariant(MemoryCeiling)},
		{"MemoryHigh", dbus.MakeVariant(uint64(450000000))}, {"MemorySwapMax", dbus.MakeVariant(uint64(0))},
		{"TasksMax", dbus.MakeVariant(uint64(64))}, {"StopWhenUnneeded", dbus.MakeVariant(true)},
	}
	return []unitAux{{sliceName, append(props, extra...)}}
}

func startActualSliceFixture(t *testing.T, ctx context.Context, manager *systemManager, name string, props []unitProperty, aux []unitAux) {
	t.Helper()
	var startJob dbus.ObjectPath
	if err := manager.call(ctx, "StartTransientUnit", name, "fail", props, aux).Store(&startJob); err != nil {
		t.Fatal(err)
	}
	for {
		gone, err := manager.jobGone(ctx, startJob)
		if err != nil {
			t.Fatal(err)
		}
		if gone {
			return
		}
		if !waitUnitChange(ctx) {
			t.Fatalf("isolated prerequisite %s did not start", name)
		}
	}
}

func waitSliceFixtureFile(t *testing.T, ctx context.Context, path string) {
	t.Helper()
	for {
		if _, err := os.Stat(path); err == nil {
			return
		} else if !os.IsNotExist(err) {
			t.Fatal(err)
		}
		if !waitUnitChange(ctx) {
			t.Fatalf("isolated fixture did not reach %s", filepath.Base(path))
		}
	}
}

type startBarrierConnection struct {
	managerConnection
	before func(context.Context, dbus.ObjectPath, string, []any)
	after  func(dbus.ObjectPath, string, []any, *dbus.Call)
	closes int
}

type startBarrierObject struct {
	dbus.BusObject
	barrier *startBarrierConnection
	path    dbus.ObjectPath
}

func (c *startBarrierConnection) Object(name string, path dbus.ObjectPath) dbus.BusObject {
	return startBarrierObject{c.managerConnection.Object(name, path), c, path}
}

func (c *startBarrierConnection) Close() error {
	c.closes++
	return c.managerConnection.Close()
}

func (o startBarrierObject) CallWithContext(ctx context.Context, method string, flags dbus.Flags, args ...any) *dbus.Call {
	o.barrier.before(ctx, o.path, method, args)
	call := o.BusObject.CallWithContext(ctx, method, flags, args...)
	o.barrier.after(o.path, method, args, call)
	return call
}

func TestChanshuiActualSliceStopCanArriveAfterLaunchCheck(t *testing.T) {
	if os.Getenv("TRANSITHUB_CHANSHUI_RESOURCE_TEST") != "1" {
		t.Skip("requires explicit systemd stop-job acceptance opt-in")
	}
	root, err := filepath.Abs("../../../..")
	if err != nil {
		t.Fatal(err)
	}
	dir := actualResourceDataDir(t, root, "chanshui-late-slice-stop-")
	helper := filepath.Join(dir, "memory-probe")
	build := exec.Command("/usr/local/go/bin/go", "build", "-p=1", "-o", helper, "./internal/modules/chanshui/testdata/memory_probe.go")
	build.Dir = filepath.Join(root, "backend")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build explicit resource probe: %v: %s", err, output)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	cfg := RunnerConfig{BinaryPath: helper, DataDir: dir, ProjectDir: root, Manager: "user"}
	runner := NewRunner(cfg)
	manager, err := connectManager(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.conn.Close()
	requireIsolatedSlice(t, ctx, manager)
	raw := *manager
	prefix := "transithub-chanshui-late-slice-fixture-" + strconv.Itoa(os.Getpid())
	consumer, blocker := prefix+"-old.service", prefix+"-order.service"
	oldReady := filepath.Join(dir, "old-running")
	releaseOld := filepath.Join(dir, "old-release")
	stopWaiting := filepath.Join(dir, "order-stopping")
	releaseBlock := filepath.Join(dir, "order-release")
	defer func() {
		for _, path := range []string{releaseOld, releaseBlock} {
			if err := os.WriteFile(path, nil, 0600); err != nil {
				t.Error(err)
			}
		}
		cleanup, done := context.WithTimeout(context.Background(), 10*time.Second)
		defer done()
		for _, name := range []string{consumer, blocker} {
			var stop dbus.ObjectPath
			if err := raw.call(cleanup, "StopUnit", name, "fail").Store(&stop); err != nil && !unitMissing(err) {
				t.Error(err)
			}
			for {
				gone, err := raw.jobGone(cleanup, stop)
				if err != nil || gone {
					if err != nil {
						t.Error(err)
					}
					break
				}
				if !waitUnitChange(cleanup) {
					t.Errorf("isolated unit %s did not finish cleanup", name)
					break
				}
			}
		}
		if err := runner.Shutdown(cleanup); err != nil {
			t.Error(err)
		}
	}()
	guard := []unitProperty{
		{"Type", dbus.MakeVariant("oneshot")}, {"RemainAfterExit", dbus.MakeVariant(true)},
		{"TimeoutStopUSec", dbus.MakeVariant(uint64(8 * time.Second / time.Microsecond))},
		{"MemoryMax", dbus.MakeVariant(uint64(64 << 20))}, {"MemorySwapMax", dbus.MakeVariant(uint64(0))},
		{"ExecStart", dbus.MakeVariant([]unitExec{{"/bin/sh", []string{"/bin/sh", "-c", "exit 0"}, false}})},
		{"ExecStop", dbus.MakeVariant([]unitExec{sliceStopBarrier(stopWaiting, releaseBlock)})},
	}
	startActualSliceFixture(t, ctx, &raw, blocker, guard, nil)
	props := []unitProperty{
		{"Type", dbus.MakeVariant("exec")}, {"Slice", dbus.MakeVariant(sliceName)},
		{"RuntimeMaxUSec", dbus.MakeVariant(uint64(10 * time.Second / time.Microsecond))},
		{"MemoryMax", dbus.MakeVariant(uint64(64 << 20))}, {"MemorySwapMax", dbus.MakeVariant(uint64(0))},
		{"ExecStart", dbus.MakeVariant([]unitExec{sliceStopBarrier(oldReady, releaseOld)})},
	}
	startActualSliceFixture(t, ctx, &raw, consumer, props, sliceFixtureBudget([]unitProperty{{"Before", dbus.MakeVariant([]string{blocker})}}))
	waitSliceFixtureFile(t, ctx, oldReady)
	oldPath, err := raw.path(ctx, consumer)
	if err != nil {
		t.Fatal(err)
	}
	oldService, err := raw.props(ctx, oldPath, "Service")
	oldPID := number(oldService["MainPID"])
	if err != nil || oldPID == 0 {
		t.Fatalf("old consumer did not report a real MainPID: %d, %v", oldPID, err)
	}
	oldProcess := filepath.Join("/proc", strconv.FormatUint(oldPID, 10))
	if _, err := os.Stat(oldProcess); err != nil {
		t.Fatalf("old consumer process %d was not live before the barrier: %v", oldPID, err)
	}
	var autoJob unitJob
	started := time.Now()
	queueStop := func(ctx context.Context) {
		_, before, err := raw.sliceUnit(ctx, false)
		if err != nil {
			t.Fatal(err)
		}
		idleJob, err := jobOf(before)
		if err != nil || idleJob.ID != 0 || before["ActiveState"].Value() != "active" {
			t.Fatalf("slice was not active with no Job at the submission barrier: %v %v", idleJob, err)
		}
		t.Logf("T+%s: final check passed, slice active, no Job, old consumer MainPID=%d", time.Since(started), oldPID)
		if err := raw.call(ctx, "StopUnit", blocker, "fail").Err; err != nil {
			t.Fatal(err)
		}
		waitSliceFixtureFile(t, ctx, stopWaiting)
		if err := os.WriteFile(releaseOld, nil, 0600); err != nil {
			t.Fatal(err)
		}
		observed, done := context.WithTimeout(ctx, 4*time.Second)
		defer done()
		for {
			_, snapshot, err := raw.sliceUnit(observed, false)
			if err != nil {
				t.Fatal(err)
			}
			autoJob, err = jobOf(snapshot)
			if err != nil {
				t.Fatal(err)
			}
			if autoJob.ID != 0 {
				break
			}
			if !waitUnitChange(observed) {
				t.Fatal("could not observe an automatic stop Job after the old consumer left")
			}
		}
		kind, err := raw.jobType(ctx, autoJob.Path)
		if err != nil || kind != "stop" {
			t.Fatalf("expected an automatic stop after the final old consumer left: %v %v", kind, err)
		}
		if _, err := os.Stat(oldProcess); !os.IsNotExist(err) {
			t.Fatalf("old consumer was still present when the stop Job appeared: %v", err)
		}
		t.Logf("T+%s: old consumer pid %d gone, automatic stop Job %s, forwarding first submit", time.Since(started), oldPID, autoJob.Path)
	}
	var workerManager *startBarrierConnection
	connections, realAccepts := 0, 0
	rejected, observedStop := false, false
	names := make([]string, 0, 2)
	var oldPipes, newPipes []string
	connector := func(ctx context.Context, cfg RunnerConfig) (*systemManager, error) {
		connections++
		startManager, err := connectManager(ctx, cfg)
		if err != nil {
			return nil, err
		}
		workerManager = &startBarrierConnection{managerConnection: startManager.conn}
		workerManager.before = func(ctx context.Context, _ dbus.ObjectPath, method string, args []any) {
			if method != managerInterface+".StartTransientUnit" {
				return
			}
			name := args[0].(string)
			names = append(names, name)
			if args[1] != "fail" {
				t.Fatal("launch changed the systemd transaction mode")
			}
			if len(names) == 1 {
				oldPipes = actualWorkerPipes(t, args[2].([]unitProperty))
				queueStop(ctx)
				return
			}
			if len(names) != 2 || name == names[0] || !rejected || !observedStop {
				t.Fatalf("unexpected new submission before confirmed cleanup: %v rejection=%t stopObserved=%t", names, rejected, observedStop)
			}
			if _, err := raw.path(ctx, names[0]); !namedBusError(err, "org.freedesktop.systemd1.NoSuchUnit") {
				t.Fatalf("rejected worker was not collected: %v", err)
			}
			if gone, err := raw.jobGone(ctx, autoJob.Path); err != nil || !gone {
				t.Fatalf("new worker submitted while old stop Job remained: gone=%t %v", gone, err)
			}
			assertActualWorkerPipesClosed(t, oldPipes)
			newPipes = actualWorkerPipes(t, args[2].([]unitProperty))
		}
		workerManager.after = func(path dbus.ObjectPath, method string, args []any, call *dbus.Call) {
			if method == managerInterface+".StartTransientUnit" {
				if len(names) == 1 {
					rejected = refusedBySliceStop(call.Err, names[0])
					if !rejected {
						t.Fatalf("first submission did not receive the expected refusal: %v", call.Err)
					}
					t.Logf("T+%s: first worker %s explicitly refused", time.Since(started), names[0])
				} else if call.Err == nil {
					realAccepts++
				}
				return
			}
			if path != autoJob.Path || !rejected || observedStop || method != "org.freedesktop.DBus.Properties.GetAll" || args[0] != "org.freedesktop.systemd1.Job" {
				return
			}
			var props map[string]dbus.Variant
			if err := call.Store(&props); err != nil || props["JobType"].Value() != "stop" {
				t.Fatalf("second preparation did not see the held stop Job: %v %v", props["JobType"], err)
			}
			observedStop = true
			if err := os.WriteFile(releaseBlock, nil, 0600); err != nil {
				t.Fatal(err)
			}
			t.Logf("T+%s: second preparation observed old stop Job %s", time.Since(started), autoJob.Path)
		}
		startManager.conn = workerManager
		return startManager, nil
	}
	query, err := runner.query(ctx, Envelope{V: 1, Operation: "normal-query", Owner: Owner{UserID: "narrow-stop-fixture", WorkspaceID: "isolated-stop"}}, nil, false,
		func(ctx context.Context, role string, envelope Envelope, limit uint64, seconds int) (*process, error) {
			return runner.launchWithConnector(ctx, role, envelope, limit, seconds, connector)
		})
	if err != nil {
		t.Fatalf("T+%s: real query failed after last consumer exited: submits=%v oldStopJob=%s: %v", time.Since(started), names, autoJob.Path, err)
	}
	var body struct {
		PID   int    `json:"pid"`
		Max   uint64 `json:"memoryMax"`
		Slice uint64 `json:"sliceMax"`
		Swap  uint64 `json:"swapMax"`
		Tasks uint64 `json:"sliceTasksMax"`
	}
	decodeErr := json.NewDecoder(query.Body).Decode(&body)
	_, readErr := io.Copy(io.Discard, query.Body)
	closeErr := query.Body.Close()
	if decodeErr != nil || readErr != nil || closeErr != nil {
		t.Fatalf("real query response/cleanup: %v / %v / %v", decodeErr, readErr, closeErr)
	}
	worker := query.Body.(*queryBody).p
	if connections != 1 || len(names) != 2 || realAccepts != 1 || !observedStop || worker.name != names[1] || worker.startJob == "" ||
		!worker.info().Exited || workerManager.closes != 1 {
		t.Fatalf("expected one manager, one rejection and one accepted/closed worker: connections=%d names=%v accepts=%d stopObserved=%t state=%+v closes=%d",
			connections, names, realAccepts, observedStop, worker.info(), workerManager.closes)
	}
	if body.PID <= 0 || body.Max != 64<<20 || body.Slice > MemoryCeiling || MemoryCeiling-body.Slice >= uint64(os.Getpagesize()) || body.Swap != 0 || body.Tasks != 64 {
		t.Fatalf("query ran outside its original cgroup limits: %+v", body)
	}
	if _, err := os.Stat(filepath.Join("/proc", strconv.Itoa(body.PID))); !os.IsNotExist(err) {
		t.Fatalf("query pid %d still present: %v", body.PID, err)
	}
	assertActualWorkerPipesClosed(t, append(oldPipes, newPipes...))
	t.Logf("T+%s: second worker %s returned data under all limits, exited and closed the single manager", time.Since(started), worker.name)
}

func actualWorkerPipes(t *testing.T, props []unitProperty) []string {
	t.Helper()
	var links []string
	for _, property := range props {
		fd, ok := property.Value.Value().(dbus.UnixFD)
		if !ok {
			continue
		}
		link, err := os.Readlink(filepath.Join("/proc/self/fd", strconv.Itoa(int(fd))))
		if err != nil {
			t.Fatal(err)
		}
		links = append(links, link)
	}
	if len(links) != 3 {
		t.Fatalf("expected three worker pipes, got %d", len(links))
	}
	return links
}

func assertActualWorkerPipesClosed(t *testing.T, pipes []string) {
	t.Helper()
	entries, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		link, _ := os.Readlink(filepath.Join("/proc/self/fd", entry.Name()))
		for _, pipe := range pipes {
			if link == pipe {
				t.Fatalf("worker pipe %s remains open on fd %s", pipe, entry.Name())
			}
		}
	}
}
