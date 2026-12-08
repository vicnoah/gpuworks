package engine

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/agent/runtime"
	"gpuworks.ai/gpuworks/internal/proto"
)

// probingDriver is a docker-named fake that answers the limits probe with err
// and counts how often it is asked.
type probingDriver struct {
	imageToleranceDriver
	probeErr   error
	probeCalls int
}

func (d *probingDriver) ProbeResourceLimits(context.Context) error {
	d.probeCalls++
	return d.probeErr
}

// healthyLaunch is a launch whose engine answers its health check at once, so
// a launch that does reach the runtime finishes starting instead of waiting.
func healthyLaunch(t *testing.T, uuid string) proto.InstanceDesiredState {
	h := newSleepHTTPServer(t)
	return proto.InstanceDesiredState{UUID: uuid, Image: "repo:v1", APIPort: h.port(t), Ports: []int{h.port(t)}, StartTimeout: 1}
}

func limitedLaunch(t *testing.T, uuid string) proto.InstanceDesiredState {
	spec := healthyLaunch(t, uuid)
	spec.Resources = &proto.ContainerResources{CPUMillis: 2500, MemoryBytes: 8 << 30, CPUSource: proto.ContainerResourceSourceDeployment, MemorySource: proto.ContainerResourceSourceTemplate}
	return spec
}

// A launch's limits reach the driver as the workload's resources; a launch
// without limits reaches it with none, as before.
func TestLaunchLimitsReachTheDriver(t *testing.T) {
	launch := func(spec proto.InstanceDesiredState) []runtime.WorkloadSpec {
		driver := &probingDriver{imageToleranceDriver: imageToleranceDriver{exists: []bool{true}}}
		driver.name = "docker"
		e := NewWithProber(driver, func(proto.InstanceStatus) {}, slog.Default(), t.TempDir(), injectionProber{})
		e.startOrAdopt(t.Context(), spec)
		return driver.runSpecs
	}
	if runs := launch(limitedLaunch(t, "limited")); len(runs) != 1 || runs[0].Resources != (runtime.ResourceLimits{CPUMillis: 2500, MemoryBytes: 8 << 30}) {
		t.Fatalf("workloads = %+v", runs)
	}
	if runs := launch(healthyLaunch(t, "unlimited")); len(runs) != 1 || runs[0].Resources.Limited() {
		t.Fatalf("an unlimited launch: workloads = %+v", runs)
	}
}

// A launch with limits that this node's runtime cannot hold to them fails
// before anything is pulled or created, with why: the agent never starts a
// container without the limits the server resolved. A launch without limits
// starts there as before.
func TestLaunchLimitsRefusedWhereTheRuntimeCannotEnforceThem(t *testing.T) {
	for _, tc := range []struct {
		name     string
		driver   string
		probeErr error
		code     string
	}{
		{"runveil has no limits", "udocker", nil, proto.ErrorResourceLimitsRuntimeUnsupported},
		{"host processes have no limits", "host", nil, proto.ErrorResourceLimitsRuntimeUnsupported},
		{"an unregistered runtime", "headless-test", nil, proto.ErrorResourceLimitsRuntimeUnsupported},
		{"docker without the controllers", "docker", errors.New("no CPU quota"), proto.ErrorResourceLimitsCgroupUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var statuses []proto.InstanceStatus
			driver := &probingDriver{imageToleranceDriver: imageToleranceDriver{exists: []bool{true}}, probeErr: tc.probeErr}
			driver.name = tc.driver
			e := NewWithProber(driver, func(st proto.InstanceStatus) { statuses = append(statuses, st) }, slog.Default(), t.TempDir(), injectionProber{})
			e.startOrAdopt(t.Context(), limitedLaunch(t, "refused"))
			f := failedReport(t, statuses).RuntimeFailure
			if f.Code != tc.code || f.Runtime != tc.driver || f.Phase != proto.PhaseContainerPrepare {
				t.Fatalf("reason = %+v, want %s on %s", f, tc.code, tc.driver)
			}
			if driver.runCalls != 0 || driver.pullCalls != 0 {
				t.Fatalf("refused launch reached the runtime: runs=%d pulls=%d", driver.runCalls, driver.pullCalls)
			}
		})
	}
}

// What the node says in its hello: nothing missing on a runtime that
// enforces limits, the reason code otherwise. The probe runs once per
// runtime, not once per hello or launch, and again after a runtime switch.
func TestResourceLimitsUnavailableIsProbedOncePerRuntime(t *testing.T) {
	docker := &probingDriver{}
	docker.name = "docker"
	e := newHermeticEngine(docker, nil, slog.Default(), t.TempDir())
	for range 3 {
		if got := e.ResourceLimitsUnavailable(t.Context()); got != "" {
			t.Fatalf("docker with cgroups = %q, want none missing", got)
		}
	}
	if docker.probeCalls != 1 {
		t.Fatalf("probed %d times, want once", docker.probeCalls)
	}
	e.SetDesiredFull(context.Background(), nil)
	rootless := &probingDriver{probeErr: errors.New("no CPU quota")}
	rootless.name = "nerdctl"
	if err := e.SwitchDriver(context.Background(), rootless); err != nil {
		t.Fatal(err)
	}
	if got := e.ResourceLimitsUnavailable(t.Context()); got != proto.ErrorResourceLimitsCgroupUnavailable || rootless.probeCalls != 1 {
		t.Fatalf("after the switch = %q with %d probes", got, rootless.probeCalls)
	}
	udocker := &probingDriver{}
	udocker.name = "udocker"
	if err := e.SwitchDriver(context.Background(), udocker); err != nil {
		t.Fatal(err)
	}
	if got := e.ResourceLimitsUnavailable(t.Context()); got != proto.ErrorResourceLimitsRuntimeUnsupported || udocker.probeCalls != 0 {
		t.Fatalf("runveil = %q with %d probes; a runtime without limits is not asked", got, udocker.probeCalls)
	}
}

// A probe that was cancelled says nothing about the runtime: it is not kept,
// and the next question asks again.
func TestResourceLimitsProbeCancelledIsNotKept(t *testing.T) {
	docker := &probingDriver{probeErr: context.Canceled}
	docker.name = "docker"
	e := newHermeticEngine(docker, nil, slog.Default(), t.TempDir())
	if got := e.ResourceLimitsUnavailable(t.Context()); got != proto.ErrorResourceLimitsCgroupUnavailable {
		t.Fatalf("cancelled probe = %q", got)
	}
	docker.probeErr = nil
	if got := e.ResourceLimitsUnavailable(t.Context()); got != "" || docker.probeCalls != 2 {
		t.Fatalf("after a cancelled probe = %q with %d probes, want asked again", got, docker.probeCalls)
	}
}

// A probe that failed is asked again once its answer is old, so a runtime
// that was busy or reconfigured is not refused until the agent restarts; a
// yes is kept.
func TestResourceLimitsProbeFailureExpires(t *testing.T) {
	docker := &probingDriver{probeErr: errors.New("docker info: deadline exceeded")}
	docker.name = "docker"
	e := newHermeticEngine(docker, nil, slog.Default(), t.TempDir())
	now := time.Unix(1_800_000_000, 0)
	e.resourceLimits.now = func() time.Time { return now }
	if got := e.ResourceLimitsUnavailable(t.Context()); got != proto.ErrorResourceLimitsCgroupUnavailable {
		t.Fatalf("failed probe = %q", got)
	}
	docker.probeErr = nil
	now = now.Add(resourceLimitsRetry - time.Second)
	if got := e.ResourceLimitsUnavailable(t.Context()); got != proto.ErrorResourceLimitsCgroupUnavailable || docker.probeCalls != 1 {
		t.Fatalf("within the retry interval = %q with %d probes, want the kept answer", got, docker.probeCalls)
	}
	now = now.Add(2 * time.Second)
	if got := e.ResourceLimitsUnavailable(t.Context()); got != "" || docker.probeCalls != 2 {
		t.Fatalf("after the retry interval = %q with %d probes", got, docker.probeCalls)
	}
	now = now.Add(24 * time.Hour)
	if got := e.ResourceLimitsUnavailable(t.Context()); got != "" || docker.probeCalls != 2 {
		t.Fatalf("a yes was asked again: %q with %d probes", got, docker.probeCalls)
	}
}

// slowProbingDriver blocks its probe until released, to model the agent's
// startup probe still running when the first hello asks.
type slowProbingDriver struct {
	probingDriver
	started, release chan struct{}
}

func (d *slowProbingDriver) ProbeResourceLimits(ctx context.Context) error {
	d.probeCalls++
	close(d.started)
	<-d.release
	return d.probeErr
}

// The agent starts the probe while it dials; a hello that asks before it
// ends waits for that probe and takes its answer, rather than asking the
// runtime a second time.
func TestResourceLimitsHelloSharesTheStartupProbe(t *testing.T) {
	docker := &slowProbingDriver{started: make(chan struct{}), release: make(chan struct{})}
	docker.name = "docker"
	e := newHermeticEngine(docker, nil, slog.Default(), t.TempDir())
	warm := make(chan string, 1)
	go func() { warm <- e.ResourceLimitsUnavailable(t.Context()) }()
	<-docker.started
	hello := make(chan string, 1)
	go func() { hello <- e.ResourceLimitsUnavailable(t.Context()) }()
	close(docker.release)
	if got := <-warm; got != "" {
		t.Fatalf("startup probe = %q", got)
	}
	if got := <-hello; got != "" || docker.probeCalls != 1 {
		t.Fatalf("hello = %q after %d probes, want the startup probe's answer", got, docker.probeCalls)
	}
}
