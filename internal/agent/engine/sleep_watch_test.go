package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/agent/runtime"
	"gpuworks.ai/gpuworks/internal/proto"
)

// dyingEngineDriver is a runtime whose container status a test changes while
// a sleep request waits, the way the engine's death shows in the runtime: a
// container docker reports killed for memory while it still runs (observed on
// GWKS-808: OOMKilled=true, Running=true), one that exited, one that is gone,
// or a runtime that cannot be asked.
type dyingEngineDriver struct {
	*headlessTestDriver
	mu        sync.Mutex
	st        runtime.Status
	statusErr error
	logs      string
	removed   bool
}

func (d *dyingEngineDriver) Status(context.Context, string) (runtime.Status, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.st, d.statusErr
}

func (d *dyingEngineDriver) set(st runtime.Status, err error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.st, d.statusErr = st, err
}

func (d *dyingEngineDriver) Logs(context.Context, string, bool, int) (io.ReadCloser, error) {
	return io.NopCloser(strings.NewReader(d.logs)), nil
}

func (d *dyingEngineDriver) Remove(context.Context, string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.removed = true
	return nil
}

// hangingSleepEngine is a vLLM API server that answers health and the
// sleep-state probe and never answers a sleep or wake request, as the API
// process does once its engine core is gone: it waits for the agent's own
// request to close. closePort stops it listening, which is what it does
// first when it shuts down; the hung request stays open.
type hangingSleepEngine struct {
	server  *httptest.Server
	calls   chan string
	release chan struct{}
}

func newHangingSleepEngine(t *testing.T, hang bool) *hangingSleepEngine {
	t.Helper()
	h := &hangingSleepEngine{calls: make(chan string, 64), release: make(chan struct{})}
	h.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case h.calls <- r.Method + " " + r.URL.Path:
		default:
		}
		switch r.URL.Path {
		case "/sleep", "/wake_up":
			if hang {
				select {
				case <-r.Context().Done():
				case <-h.release:
				}
				return
			}
		case "/is_sleeping":
			_, _ = w.Write([]byte(`{"is_sleeping":false}`))
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(func() {
		close(h.release)
		h.server.Close()
	})
	return h
}

func (h *hangingSleepEngine) port(t *testing.T) int {
	t.Helper()
	_, port, err := net.SplitHostPort(h.server.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	var n int
	if _, err := fmt.Sscan(port, &n); err != nil {
		t.Fatal(err)
	}
	return n
}

func (h *hangingSleepEngine) closePort() { _ = h.server.Listener.Close() }

// awaitCall waits for the engine to receive a request to path.
func (h *hangingSleepEngine) awaitCall(t *testing.T, call string) {
	t.Helper()
	timeout := time.After(10 * time.Second)
	for {
		select {
		case got := <-h.calls:
			if got == call {
				return
			}
		case <-timeout:
			t.Fatalf("the engine never got %s", call)
		}
	}
}

// fastSleepWatch shortens the watch so a test sees the engine's death in
// milliseconds rather than the 5 s the agent uses.
func fastSleepWatch(t *testing.T) {
	interval, wait := sleepWatchInterval, engineDeathExitWait
	sleepWatchInterval, engineDeathExitWait = 5*time.Millisecond, 50*time.Millisecond
	t.Cleanup(func() { sleepWatchInterval, engineDeathExitWait = interval, wait })
}

type reports struct {
	mu  sync.Mutex
	all []proto.InstanceStatus
}

func (r *reports) add(st proto.InstanceStatus) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.all = append(r.all, st)
}

func (r *reports) last() proto.InstanceStatus {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.all) == 0 {
		return proto.InstanceStatus{}
	}
	return r.all[len(r.all)-1]
}

func (r *reports) states() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []string
	for _, st := range r.all {
		out = append(out, st.State)
	}
	return out
}

// When the engine dies under the startup prewarm's L1 sleep, the instance
// fails at once with what the container died of, in the health check phase,
// instead of hanging until the 10-minute order timeout and failing as a
// prewarm failure (GWKS-808). Each case changes the runtime and the port the
// way that death looks; the hung request is never answered.
func TestAnEngineThatDiesUnderThePrewarmFailsWithItsOwnReason(t *testing.T) {
	fastSleepWatch(t)
	exit137, exit1 := 137, 1
	for _, tc := range []struct {
		name      string
		die       func(d *dyingEngineDriver, h *hangingSleepEngine)
		logs      string
		wantCode  string
		wantOOM   bool
		wantExit  *int
		wantInMsg string
		// wantState is the last report's state: failed, or removing when the
		// runtime still cannot be asked and the reclaim is pending.
		wantState string
		// keepsContainer: there is no container left to remove.
		keepsContainer bool
	}{
		{
			name: "killed for memory while the container still runs",
			die: func(d *dyingEngineDriver, h *hangingSleepEngine) {
				h.closePort()
				d.set(runtime.Status{Exists: true, Running: true, OOMKilled: true}, nil)
			},
			wantCode: proto.ErrorContainerOOMKilled, wantOOM: true, wantInMsg: "OOM-killed during the sleep prewarm",
		},
		{
			name: "killed for memory and exited",
			die: func(d *dyingEngineDriver, h *hangingSleepEngine) {
				d.set(runtime.Status{Exists: true, Running: false, ExitCode: 137, OOMKilled: true}, nil)
			},
			wantCode: proto.ErrorContainerOOMKilled, wantOOM: true, wantExit: &exit137, wantInMsg: "OOM-killed during the sleep prewarm (code 137)",
		},
		{
			name: "exited for another reason",
			die: func(d *dyingEngineDriver, h *hangingSleepEngine) {
				d.set(runtime.Status{Exists: true, Running: false, ExitCode: 1}, nil)
			},
			logs:     "RuntimeError: worker crashed\n",
			wantCode: proto.ErrorContainerExited, wantExit: &exit1, wantInMsg: "exited during the sleep prewarm",
		},
		{
			name: "the container is gone",
			die: func(d *dyingEngineDriver, h *hangingSleepEngine) {
				d.set(runtime.Status{}, nil)
			},
			wantCode: proto.ErrorContainerDisappeared, wantInMsg: "disappeared during the sleep prewarm", keepsContainer: true,
		},
		{
			name: "the port refuses and the container keeps running without an OOM flag",
			die: func(d *dyingEngineDriver, h *hangingSleepEngine) {
				h.closePort()
			},
			wantCode: proto.ErrorSleepPrewarmFailed, wantInMsg: "refused 3 connections in a row",
		},
		{
			name: "the port refuses and the runtime cannot be asked",
			die: func(d *dyingEngineDriver, h *hangingSleepEngine) {
				d.set(runtime.Status{}, errors.New("inspect timed out"))
				h.closePort()
			},
			wantCode: proto.ErrorSleepPrewarmFailed, wantInMsg: "refused 3 connections in a row",
			wantState: proto.InstRemoving, keepsContainer: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHangingSleepEngine(t, true)
			driver := &dyingEngineDriver{headlessTestDriver: &headlessTestDriver{}, st: runtime.Status{Exists: true, Running: true}, logs: tc.logs}
			var got reports
			e := newHermeticEngine(driver, got.add, slog.Default(), t.TempDir())
			spec := proto.InstanceDesiredState{UUID: "dies-in-prewarm", Sleepable: true, APIPort: h.port(t), StartTimeout: 60}
			done := make(chan bool, 1)
			start := time.Now()
			go func() { done <- e.probeAndReport(t.Context(), spec, "this-engine") }()
			h.awaitCall(t, "POST /sleep")
			tc.die(driver, h)
			select {
			case ok := <-done:
				if ok {
					t.Fatal("the instance was reported running")
				}
			case <-time.After(10 * time.Second):
				t.Fatal("the prewarm still waits on a dead engine")
			}
			if elapsed := time.Since(start); elapsed > 5*time.Second {
				t.Fatalf("the death took %v to report", elapsed)
			}
			failed := got.last()
			f := failed.RuntimeFailure
			wantState := tc.wantState
			if wantState == "" {
				wantState = proto.InstFailed
			}
			if failed.State != wantState || f == nil {
				t.Fatalf("last report = %+v, want %s; all %v", failed, wantState, got.states())
			}
			if f.Code != tc.wantCode || f.OOMKilled != tc.wantOOM || f.Phase != proto.PhaseHealthCheck {
				t.Fatalf("failure = %+v, want %s oom=%v in %s", *f, tc.wantCode, tc.wantOOM, proto.PhaseHealthCheck)
			}
			if (f.ExitCode == nil) != (tc.wantExit == nil) || (f.ExitCode != nil && *f.ExitCode != *tc.wantExit) {
				t.Fatalf("exit code = %v, want %v", f.ExitCode, tc.wantExit)
			}
			if !strings.Contains(failed.Message, tc.wantInMsg) {
				t.Fatalf("message = %q, want it to say %q", failed.Message, tc.wantInMsg)
			}
			if driver.removed == tc.keepsContainer {
				t.Fatalf("container removed = %v, want %v", driver.removed, !tc.keepsContainer)
			}
		})
	}
}

// A runtime that cannot be asked, and a port that answers, prove nothing: a
// prewarm whose engine is alive and answers completes, and the instance runs.
func TestAPrewarmIsNotGivenUpOnAnEngineThatAnswers(t *testing.T) {
	fastSleepWatch(t)
	h := newHangingSleepEngine(t, true)
	driver := &dyingEngineDriver{headlessTestDriver: &headlessTestDriver{}, statusErr: errors.New("inspect failed")}
	var got reports
	e := newHermeticEngine(driver, got.add, slog.Default(), t.TempDir())
	spec := proto.InstanceDesiredState{UUID: "slow-prewarm", Sleepable: true, APIPort: h.port(t), StartTimeout: 60}
	done := make(chan bool, 1)
	go func() { done <- e.probeAndReport(t.Context(), spec, "this-engine") }()
	h.awaitCall(t, "POST /sleep")
	// Many watch rounds pass while the request waits on a live engine.
	time.Sleep(100 * sleepWatchInterval)
	h.release <- struct{}{}
	h.awaitCall(t, "POST /wake_up")
	h.release <- struct{}{}
	select {
	case ok := <-done:
		if !ok || got.last().State != proto.InstRunning {
			t.Fatalf("a live engine's prewarm ended %v, last report %+v", ok, got.last())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the prewarm did not finish")
	}
}

// The server's SkipSleepPrewarm is followed: no sleep request is sent, the
// instance never reports optimizing, it runs awake with its level known, and
// it holds no L1 host buffer.
func TestAPrewarmTheServerSkipsIsNotRun(t *testing.T) {
	h := newHangingSleepEngine(t, true)
	driver := &dyingEngineDriver{headlessTestDriver: &headlessTestDriver{}, st: runtime.Status{Exists: true, Running: true}}
	var got reports
	e := newHermeticEngine(driver, got.add, slog.Default(), t.TempDir())
	spec := proto.InstanceDesiredState{UUID: "skips-prewarm", Sleepable: true, APIPort: h.port(t), StartTimeout: 60,
		ResolvedLaunch: proto.ResolvedLaunch{SkipSleepPrewarm: true}}
	if !e.probeAndReport(t.Context(), spec, "this-engine") {
		t.Fatalf("the instance did not run: %v", got.states())
	}
	for _, st := range got.all {
		if st.State == proto.InstOptimizing {
			t.Fatal("the instance reported a prewarm the server skipped")
		}
	}
	for drained := false; !drained; {
		select {
		case call := <-h.calls:
			if call == "POST /sleep" || call == "POST /wake_up" {
				t.Fatalf("the engine got %s", call)
			}
		default:
			drained = true
		}
	}
	running := got.last()
	if running.State != proto.InstRunning || running.SleepLevel != 0 || running.L1HostBufferHeld {
		t.Fatalf("running report = %+v", running)
	}
	e.mu.Lock()
	process := e.processOfLocked(spec.UUID)
	e.mu.Unlock()
	if !process.prewarmed || !process.sleepKnown || process.sleepLevel != 0 {
		t.Fatalf("process facts = %+v, want prewarm done and awake", process)
	}
}

// A prewarm the agent's own context ends (the instance was removed, the agent
// stops) is not taken for the engine's death: nothing is reported failed for
// it, and the watch ends with the request.
func TestACancelledPrewarmIsNotAnEngineDeath(t *testing.T) {
	fastSleepWatch(t)
	h := newHangingSleepEngine(t, true)
	driver := &dyingEngineDriver{headlessTestDriver: &headlessTestDriver{}, st: runtime.Status{Exists: true, Running: true}}
	var got reports
	e := newHermeticEngine(driver, got.add, slog.Default(), t.TempDir())
	spec := proto.InstanceDesiredState{UUID: "cancelled-prewarm", Sleepable: true, APIPort: h.port(t), StartTimeout: 60}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan bool, 1)
	go func() { done <- e.probeAndReport(ctx, spec, "this-engine") }()
	h.awaitCall(t, "POST /sleep")
	cancel()
	select {
	case ok := <-done:
		if ok {
			t.Fatal("a cancelled prewarm reported the instance running")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the cancelled prewarm still waits")
	}
	for _, st := range got.all {
		if st.RuntimeFailure != nil && st.RuntimeFailure.Code != proto.ErrorSleepPrewarmFailed {
			t.Fatalf("a cancelled prewarm was reported as %s", st.RuntimeFailure.Code)
		}
	}
}

// A sleep order whose engine dies under it fails the instance with what the
// container died of, in the sleep phase, rather than waiting out the order
// timeout and reporting the sleep state uncertain. Its retry is the
// controller's ordinary one (the phase is not a start).
func TestAnEngineThatDiesUnderASleepOrderFailsWithItsOwnReason(t *testing.T) {
	fastSleepWatch(t)
	h := newHangingSleepEngine(t, true)
	driver := &dyingEngineDriver{headlessTestDriver: &headlessTestDriver{}, st: runtime.Status{Exists: true, Running: true}}
	var got reports
	e := newHermeticEngine(driver, got.add, slog.Default(), t.TempDir())
	spec := proto.InstanceDesiredState{UUID: "dies-in-order", Sleepable: true, APIPort: h.port(t), DesiredSleep: 1}
	e.mu.Lock()
	e.setSleepLevelLocked(spec.UUID, 0)
	e.mu.Unlock()
	done := make(chan struct{})
	go func() {
		e.reconcileSleep(t.Context(), spec)
		close(done)
	}()
	h.awaitCall(t, "POST /sleep")
	h.closePort()
	driver.set(runtime.Status{Exists: true, Running: false, ExitCode: 137, OOMKilled: true}, nil)
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the sleep order still waits on a dead engine")
	}
	failed := got.last()
	f := failed.RuntimeFailure
	if failed.State != proto.InstFailed || f == nil || f.Code != proto.ErrorContainerOOMKilled || f.Phase != proto.PhaseSleep || !f.OOMKilled {
		t.Fatalf("last report = %+v (failure %+v), want %s in %s", failed, f, proto.ErrorContainerOOMKilled, proto.PhaseSleep)
	}
	if !driver.removed {
		t.Fatal("the dead container was not reclaimed")
	}
}

// A sleep order whose engine's port stops answering while its container
// keeps running without an OOM flag is reported as any uncertain sleep is:
// SLEEP_STATE_UNCERTAIN in the sleep phase, once the exit wait is over rather
// than after the order timeout, with the container kept for the controller to
// rebuild.
func TestASleepOrderWhoseContainerOutlivesItsEngineKeepsTheContainer(t *testing.T) {
	fastSleepWatch(t)
	h := newHangingSleepEngine(t, true)
	driver := &dyingEngineDriver{headlessTestDriver: &headlessTestDriver{}, st: runtime.Status{Exists: true, Running: true}}
	var got reports
	e := newHermeticEngine(driver, got.add, slog.Default(), t.TempDir())
	spec := proto.InstanceDesiredState{UUID: "outlived", Sleepable: true, APIPort: h.port(t), DesiredSleep: 1}
	e.mu.Lock()
	e.setSleepLevelLocked(spec.UUID, 0)
	e.mu.Unlock()
	done := make(chan struct{})
	go func() {
		e.reconcileSleep(t.Context(), spec)
		close(done)
	}()
	h.awaitCall(t, "POST /sleep")
	h.closePort()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the sleep order still waits on a dead engine")
	}
	failed := got.last()
	f := failed.RuntimeFailure
	if failed.State != proto.InstFailed || f == nil || f.Code != proto.ErrorSleepStateUncertain || f.Phase != proto.PhaseSleep || f.OOMKilled {
		t.Fatalf("last report = %+v (failure %+v), want %s in %s", failed, f, proto.ErrorSleepStateUncertain, proto.PhaseSleep)
	}
	if failed.Phase != proto.PhaseSleep || !strings.Contains(failed.Message, "refused 3 connections in a row") {
		t.Fatalf("report phase %q message %q", failed.Phase, failed.Message)
	}
	if driver.removed {
		t.Fatal("the container was removed; an uncertain sleep keeps it for the controller")
	}
}

// An order that times out on an engine that is still there keeps today's
// handling: the watch saw nothing, so the reason is the request's own.
func TestASleepOrderTimeoutOnALiveEngineIsNotAnEngineDeath(t *testing.T) {
	fastSleepWatch(t)
	h := newHangingSleepEngine(t, true)
	driver := &dyingEngineDriver{headlessTestDriver: &headlessTestDriver{}, st: runtime.Status{Exists: true, Running: true}}
	e := newHermeticEngine(driver, nil, slog.Default(), t.TempDir())
	spec := proto.InstanceDesiredState{UUID: "times-out", Sleepable: true, APIPort: h.port(t)}
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	err := e.prewarmSleep(ctx, spec, "this-engine")
	var died *engineDied
	if err == nil || errors.As(err, &died) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("a timed-out prewarm on a live engine returned %v", err)
	}
}
