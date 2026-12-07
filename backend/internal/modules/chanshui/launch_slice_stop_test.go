package chanshui

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
)

func sliceStopRefusal(worker, budget string) dbus.Error {
	return dbus.Error{
		Name: "org.freedesktop.systemd1.TransactionIsDestructive",
		Body: []any{fmt.Sprintf("Transaction for %s/start is destructive (%s has 'stop' job queued, but 'start' is included in transaction).", worker, budget)},
	}
}

func TestChanshuiLaunchOnlyResubmitsAfterAnExactSliceStopRefusal(t *testing.T) {
	cases := []struct {
		name              string
		starts, unrefs    int
		stopBeforeStart   bool
		secondDisconnect  bool
		noCollection      bool
		cancelOnCollected bool
	}{
		{name: "exact refusal twice", starts: 2, unrefs: 1},
		{name: "other unit conflict", starts: 1},
		{name: "permission denied", starts: 1},
		{name: "cold conflict", starts: 1},
		{name: "other reference retains old worker", starts: 1, unrefs: 1, noCollection: true},
		{name: "cancel between workers", starts: 1, unrefs: 1, cancelOnCollected: true},
		{name: "cancel while second worker waits", starts: 1, unrefs: 1, stopBeforeStart: true},
		{name: "disconnect while second worker waits", starts: 1, unrefs: 1, secondDisconnect: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m, bus, runner := fakeLaunchRunner(t)
			ctx, cancel := context.WithTimeout(t.Context(), 250*time.Millisecond)
			defer cancel()
			bus.exists = tc.name != "cold conflict"
			stopped := dbus.ObjectPath("/job/2")
			bus.jobTypes = map[dbus.ObjectPath]string{stopped: "stop"}
			var names, workerPipes []string
			unreffed := false
			bus.beforeCall = func(method string, path dbus.ObjectPath, args []any) {
				switch {
				case method == managerInterface+".StartTransientUnit":
					name := args[0].(string)
					assertActualWorkerPipesClosed(t, workerPipes)
					workerPipes = append(workerPipes, actualWorkerPipes(t, args[2].([]unitProperty))...)
					names = append(names, name)
					bus.startErr = sliceStopRefusal(name, sliceName)
					if len(names) != 1 {
						return
					}
					switch tc.name {
					case "other unit conflict":
						bus.startErr = sliceStopRefusal(name, "other.slice")
					case "permission denied":
						bus.startErr = dbus.Error{Name: "org.freedesktop.DBus.Error.AccessDenied"}
					}
					fakeRefusedWorker(bus, m.binary, name)
				case method == managerInterface+".UnrefUnit" && args[0] == bus.workerName:
					unreffed = true
					if !tc.noCollection {
						bus.workerUnit = nil
					}
					if tc.stopBeforeStart || tc.secondDisconnect {
						bus.unit["Job"] = dbus.MakeVariant([]any{uint32(2), stopped})
					}
				case unreffed && method == managerInterface+".GetUnit" && args[0] == bus.workerName && tc.cancelOnCollected:
					cancel()
				case path == stopped && tc.stopBeforeStart:
					cancel()
				case unreffed && tc.secondDisconnect && method == "org.freedesktop.DBus.Properties.GetAll" && args[0] == "org.freedesktop.systemd1.Slice":
					bus.propsErr = dbus.ErrClosed
				}
			}
			connections := 0
			p, err := runner.launchWithConnector(ctx, "query", Envelope{}, 64<<20, 15, func(context.Context, RunnerConfig) (*systemManager, error) {
				connections++
				return m, nil
			})
			if p != nil || err == nil || asProblem(err).OperationResult != "not_started" {
				t.Fatalf("expected a definitive unstarted result, process=%v error=%v", p != nil, err)
			}
			if len(names) != tc.starts || len(callsNamed(bus, "UnrefUnit")) != tc.unrefs ||
				connections != 1 || bus.closed != 1 || len(callsNamed(bus, "StopUnit")) != 0 || len(callsNamed(bus, "KillUnit")) != 0 {
				t.Fatalf("incorrect retry or cleanup: names=%v unrefs=%v connections=%d closes=%d err=%v", names, callsNamed(bus, "UnrefUnit"), connections, bus.closed, err)
			}
			if len(names) == 2 && names[0] == names[1] {
				t.Fatal("retry reused the rejected worker name")
			}
			assertActualWorkerPipesClosed(t, workerPipes)
		})
	}
}

func TestChanshuiSecondUnknownSubmissionRetainsTheNewWorker(t *testing.T) {
	m, bus, runner := fakeLaunchRunner(t)
	bus.exists = true
	ctx, cancel := context.WithTimeout(t.Context(), 350*time.Millisecond)
	defer cancel()
	var names, rejectedPipes []string
	bus.beforeCall = func(method string, _ dbus.ObjectPath, args []any) {
		switch {
		case method == managerInterface+".StartTransientUnit":
			name := args[0].(string)
			names = append(names, name)
			if len(names) == 1 {
				rejectedPipes = actualWorkerPipes(t, args[2].([]unitProperty))
				fakeRefusedWorker(bus, m.binary, name)
				bus.startErr = sliceStopRefusal(name, sliceName)
			} else {
				assertActualWorkerPipesClosed(t, rejectedPipes)
				bus.startErr = dbus.Error{Name: "org.freedesktop.DBus.Error.NoReply"}
			}
		case method == managerInterface+".UnrefUnit" && args[0] == bus.workerName:
			bus.workerUnit = nil
		}
	}
	p, err := runner.launchWithConnector(ctx, "query", Envelope{}, 64<<20, 15, func(context.Context, RunnerConfig) (*systemManager, error) {
		return m, nil
	})
	if len(names) != 2 || p == nil || p.name != names[1] || p.info().Exited || asProblem(err).OperationResult != "unknown" || bus.closed != 0 {
		t.Fatalf("second worker not retained as unknown: starts=%v process=%v err=%v closes=%d", names, p != nil, err, bus.closed)
	}
	if _, err := p.input.Stat(); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("unknown launch still allowed writing credentials: %v", err)
	}
	bus.beforeCall = nil
	bus.workerName = p.name
	lateJob := dbus.ObjectPath("/job/3")
	bus.jobTypes = map[dbus.ObjectPath]string{lateJob: "start"}
	bus.workerUnit = map[string]dbus.Variant{"Job": dbus.MakeVariant([]any{uint32(3), lateJob}), "ActiveState": dbus.MakeVariant("activating")}
	if !p.checkStart(t.Context()) {
		t.Fatal("did not recognize the late start of the new worker")
	}
	bus.workerUnit = nil
	delete(bus.jobTypes, lateJob)
	if !p.awaitExit(t.Context()) {
		t.Fatal("the accepted worker was not confirmed gone after its Job")
	}
	if err := p.close(); err != nil || bus.closed != 1 {
		t.Fatalf("the new worker did not uniquely close its manager: %v, closes=%d", err, bus.closed)
	}
}

func TestChanshuiRefusedWorkerKeepsOneTimeEvidenceUntilExit(t *testing.T) {
	for _, evidence := range []string{"MainPID", "ControlPID", "start Job"} {
		t.Run(evidence, func(t *testing.T) {
			m, bus, runner := fakeLaunchRunner(t)
			bus.exists = true
			const job = dbus.ObjectPath("/job/7")
			var observed bool
			var jobReads int
			var recordedInput *os.File
			bus.beforeCall = func(method string, path dbus.ObjectPath, args []any) {
				switch {
				case method == managerInterface+".StartTransientUnit":
					name := args[0].(string)
					for _, prop := range args[2].([]unitProperty) {
						if prop.Name == "StandardInputFileDescriptor" {
							fd := prop.Value.Value().(dbus.UnixFD)
							input, err := os.Open(filepath.Join("/proc/self/fd", strconv.Itoa(int(fd))))
							if err != nil {
								t.Fatal(err)
							}
							t.Cleanup(func() { _ = input.Close() })
							recordedInput = input
						}
					}
					fakeRefusedWorker(bus, m.binary, name)
					bus.startErr = sliceStopRefusal(name, sliceName)
					if evidence == "start Job" {
						bus.workerUnit["Job"] = dbus.MakeVariant([]any{uint32(7), job})
						bus.jobTypes = map[dbus.ObjectPath]string{job: "start"}
					} else {
						bus.worker[evidence] = dbus.MakeVariant(uint32(123))
					}
				case path == "/unit/worker" && method == "org.freedesktop.DBus.Properties.GetAll" && args[0] == "org.freedesktop.systemd1.Service":
					observed = evidence != "start Job"
				case path == job && method == "org.freedesktop.DBus.Properties.GetAll":
					jobReads++
					observed = true
					if jobReads == 3 {
						delete(bus.jobTypes, job)
					}
				case observed && method == managerInterface+".GetUnit" && args[0] == bus.workerName:
					// The first successful evidence read is followed by full GC.
					bus.workerUnit = nil
				}
			}
			owner := Owner{UserID: "short-lived-worker", WorkspaceID: "isolated"}
			res, err := runner.query(t.Context(), Envelope{Owner: owner}, &Credential{Key: "isolated-never-delivered"}, false,
				func(ctx context.Context, role string, env Envelope, limit uint64, seconds int) (*process, error) {
					return runner.launchWithConnector(ctx, role, env, limit, seconds, func(context.Context, RunnerConfig) (*systemManager, error) {
						return m, nil
					})
				})
			if res != nil || err == nil || asProblem(err).OperationResult != "not_started" || !observed || bus.closed != 1 || runner.QueryStatus(owner).State != "" {
				t.Fatalf("one-time evidence was lost: response=%v error=%v observed=%t closes=%d query=%+v", res != nil, err, observed, bus.closed, runner.QueryStatus(owner))
			}
			if len(callsNamed(bus, "StartTransientUnit")) != 1 || evidence == "start Job" && jobReads < 3 || recordedInput == nil {
				t.Fatalf("unexpected submit or missing evidence: starts=%d JobReads=%d inputRecorded=%t", len(callsNamed(bus, "StartTransientUnit")), jobReads, recordedInput != nil)
			}
			if data, err := io.ReadAll(recordedInput); err != nil || len(data) != 0 {
				t.Fatalf("the refused process received %d bytes: %v", len(data), err)
			}
		})
	}
}

func TestChanshuiRefusedWorkerDoesNotTreatOtherJobsOrStateAsStartEvidence(t *testing.T) {
	for _, evidence := range []string{"stop", "unreadable Job", "activating"} {
		t.Run(evidence, func(t *testing.T) {
			m, bus := managerFixture(t)
			fakeRefusedWorker(bus, m.binary, "old-worker.service")
			job := dbus.ObjectPath("/job/8")
			if evidence == "activating" {
				bus.workerUnit["ActiveState"] = dbus.MakeVariant(evidence)
			} else {
				bus.workerUnit["Job"] = dbus.MakeVariant([]any{uint32(8), job})
				if evidence == "stop" {
					bus.jobTypes = map[dbus.ObjectPath]string{job: "stop"}
				}
			}
			got, err := m.reclaimRefusedWorker(t.Context(), bus.workerName)
			if err == nil || !got.possible || got.observed || got.job != "" || len(callsNamed(bus, "UnrefUnit")) != 0 {
				t.Fatalf("ambiguous worker lost its protection: %+v %v", got, err)
			}
		})
	}
}

func TestChanshuiPartialPipeAllocationClosesAllResources(t *testing.T) {
	for _, failAt := range []int{2, 6} {
		t.Run(fmt.Sprintf("pipe %d", failAt), func(t *testing.T) {
			m, bus, runner := fakeLaunchRunner(t)
			bus.exists = true
			bus.beforeCall = func(method string, _ dbus.ObjectPath, args []any) {
				switch method {
				case managerInterface + ".StartTransientUnit":
					worker := args[0].(string)
					fakeRefusedWorker(bus, m.binary, worker)
					bus.startErr = sliceStopRefusal(worker, sliceName)
				case managerInterface + ".UnrefUnit":
					bus.workerUnit = nil
				}
			}
			wantErr := errors.New("isolated pipe allocation failure")
			pipeCalls, connections := 0, 0
			var files []*os.File
			pipe := func() (*os.File, *os.File, error) {
				pipeCalls++
				if pipeCalls == failAt {
					return nil, nil, wantErr
				}
				r, w, err := os.Pipe()
				if err == nil {
					files = append(files, r, w)
				}
				return r, w, err
			}
			p, err := runner.launchWithResources(t.Context(), "query", Envelope{}, 64<<20, 15,
				func(context.Context, RunnerConfig) (*systemManager, error) { connections++; return m, nil }, pipe)
			wantStarts := (failAt - 1) / 3
			if err == nil || !strings.Contains(err.Error(), wantErr.Error()) || p != nil || asProblem(err).OperationResult != "not_started" ||
				pipeCalls != failAt || connections != 1 || bus.closed != 1 || len(callsNamed(bus, "StartTransientUnit")) != wantStarts {
				t.Fatalf("partial allocation escaped cleanup: process=%v error=%v pipe calls=%d starts=%d connections/closes=%d/%d",
					p != nil, err, pipeCalls, len(callsNamed(bus, "StartTransientUnit")), connections, bus.closed)
			}
			for _, file := range files {
				if _, err := file.Stat(); !errors.Is(err, os.ErrClosed) {
					_ = file.Close()
					t.Errorf("allocated pipe end %s remained open: %v", file.Name(), err)
				}
			}
		})
	}
}

func fakeLaunchRunner(t *testing.T) (*systemManager, *fakeManagerConnection, *Runner) {
	t.Helper()
	m, bus := managerFixture(t)
	root := t.TempDir()
	binary := filepath.Join(root, "worker")
	if err := os.WriteFile(binary, nil, 0700); err != nil {
		t.Fatal(err)
	}
	m.binary = binary
	runner := NewRunner(RunnerConfig{ProjectDir: root, DataDir: root, BinaryPath: binary, Manager: "user"})
	return m, bus, runner
}

func fakeRefusedWorker(bus *fakeManagerConnection, binary, worker string) {
	bus.workerName = worker
	bus.worker = map[string]dbus.Variant{
		"Slice": dbus.MakeVariant(sliceName), "ExecStart": dbus.MakeVariant([]unitExec{{Path: binary}}),
		"MainPID": dbus.MakeVariant(uint32(0)), "ControlPID": dbus.MakeVariant(uint32(0)), "ControlGroup": dbus.MakeVariant(""),
	}
	bus.workerUnit = map[string]dbus.Variant{
		"Job": dbus.MakeVariant([]any{uint32(0), dbus.ObjectPath("/")}), "ActiveState": dbus.MakeVariant("inactive"),
	}
}
