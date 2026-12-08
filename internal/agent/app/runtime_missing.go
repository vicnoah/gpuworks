package app

import (
	"context"
	"log/slog"
	"math/rand/v2"
	"os"
	"time"

	"gpuworks.ai/gpuworks/internal/agent/gpu"
	"gpuworks.ai/gpuworks/internal/agent/runtime/kube"
	"gpuworks.ai/gpuworks/internal/agent/runtime/kube/kubeapi"
	"gpuworks.ai/gpuworks/internal/proto"
)

// A node whose agent was told which runtime to use (--driver) and could not
// bring it up has no engine: nothing can be started, checked or removed on
// it. It says so instead of going quiet (ADR 0097):
//
//   - the status report carries the code for why (RuntimeGPU, as
//     SysInfo.RuntimeGPUBlocked), which the server cordons on;
//   - a removal is answered as still pending, with that reason, and never
//     as done (answerWithoutRuntime);
//   - a Kubernetes node keeps asking its API server and restarts the agent
//     once it answers (waitForRuntime), the way a late accelerator tool
//     restarts it (accelerator_reprobe.go): the engine, the kube driver's
//     loops, the card release and Slurm are all built once at start.

// kubeFromEnvironment builds the kube driver from the pod's environment; a
// test replaces it to talk to a fake API server.
var kubeFromEnvironment = kube.FromEnvironment

// How the wait for a forced runtime asks again: from the first delay,
// doubling up to the last, each wait moved by up to a fifth either way
// (forcedRuntimeJitter), each attempt - the one at startup too - given at
// most attemptTimeout. The restart replaces the process; a test observes
// it instead. Variables so a test need not wait.
var (
	forcedRuntimeRetryFirst      = 5 * time.Second
	forcedRuntimeRetryMax        = time.Minute
	forcedRuntimeAttemptTimeout  = 30 * time.Second
	forcedRuntimeRestart         = reexecAgent
	forcedRuntimeDetectionLogger = slog.New(slog.DiscardHandler)
	forcedRuntimeJitter          = jitterFifth
)

// forcedRuntimeRetryEnv carries the backoff across the restart the wait
// makes: the next process starts its own wait from there instead of from
// the first delay. An API server that answers one detection and not the
// next would otherwise have the agent restart, and reconnect to the
// server, every five seconds.
const forcedRuntimeRetryEnv = "GPUWORKS_FORCED_RUNTIME_RETRY"

// jitterFifth is d moved by up to a fifth either way, so agents that lost
// the same API server at the same moment neither ask it nor restart in
// step when it returns.
func jitterFifth(d time.Duration) time.Duration {
	if d <= 0 {
		return d
	}
	spread := int64(d) / 5
	return d - time.Duration(spread) + time.Duration(rand.Int64N(2*spread+1))
}

// takeCarriedRetry is the delay the process that restarted this one had
// reached (forcedRuntimeRetryEnv), within the backoff's bounds, or the first
// delay; it unsets the variable, so nothing the agent starts inherits it.
func takeCarriedRetry() time.Duration {
	value, set := os.LookupEnv(forcedRuntimeRetryEnv)
	if set {
		_ = os.Unsetenv(forcedRuntimeRetryEnv)
	}
	carried, err := time.ParseDuration(value)
	if err != nil || carried < forcedRuntimeRetryFirst {
		return forcedRuntimeRetryFirst
	}
	return min(carried, forcedRuntimeRetryMax)
}

// carryingRestart is exec with the backoff the wait reached put where the
// next process reads it; an exec that fails leaves this process's
// environment as it was.
func carryingRestart(exec func() error) func(time.Duration) error {
	return func(next time.Duration) error {
		_ = os.Setenv(forcedRuntimeRetryEnv, next.String())
		err := exec()
		if err != nil {
			_ = os.Unsetenv(forcedRuntimeRetryEnv)
		}
		return err
	}
}

// runtimeMissing is the runtime the agent was told to use and could not
// bring up: its driver name, the proto.RuntimeUnavailable* code saying why,
// and the error, for the operator. The zero value is no missing runtime.
type runtimeMissing struct {
	driver, code, detail string
}

// setMissing records what the last attempt to bring the forced runtime up
// found.
func (c *runtimeChoice) setMissing(m runtimeMissing) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.missing = m
}

// missingRuntime is the forced runtime that did not come up, zero when
// there is none.
func (c *runtimeChoice) missingRuntime() runtimeMissing {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.missing
}

// firstUnappliedSpecs reports whether this is the first time desired
// instances reached the agent without a runtime, so it is logged once.
func (c *runtimeChoice) firstUnappliedSpecs() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	first := !c.specsLogged
	c.specsLogged = true
	return first
}

// detectKube builds the kube driver and asks the API server about the
// agent's node, pod and DaemonSet. A failure is returned as the missing
// runtime, classed by what the API server did: no answer passes with time,
// a refusal does not.
func detectKube(ctx context.Context, log *slog.Logger, baseDir string, prober gpu.Prober) runtimeSelection {
	missing := func(err error, code string) runtimeSelection {
		log.Error("kube runtime unavailable", "err", err, "cause", code)
		return runtimeSelection{missing: runtimeMissing{driver: kube.DriverName, code: code, detail: err.Error()}}
	}
	d, err := kubeFromEnvironment(baseDir, cardUUIDs(prober), cardBDFs(prober), cardDevices(prober, log), log)
	if err != nil {
		return missing(err, proto.RuntimeUnavailableSetupFailed)
	}
	// Bounded however it is called: startup connects to the server only
	// once this returns, and the API client has no overall timeout.
	ctx, cancel := context.WithTimeout(ctx, forcedRuntimeAttemptTimeout)
	defer cancel()
	if _, err := d.Detect(ctx); err != nil {
		if kubeapi.Unreachable(err) {
			return missing(err, proto.RuntimeUnavailableUnreachable)
		}
		return missing(err, proto.RuntimeUnavailableSetupFailed)
	}
	log.Info("runtime driver forced", "driver", kube.DriverName)
	return runtimeSelection{driver: d}
}

// waitForRuntime asks detect again, backing off from first (doubling up to
// forcedRuntimeRetryMax, each wait jittered), until it finds the runtime;
// then restart replaces the process, so the next start builds the engine on
// it, and is given the delay the backoff reached so that process goes on
// from there. Each answer is restarted on once: a restart that fails leaves
// the agent as it was, still asking, and the next answer tries again. The
// cause the status report carries follows the last attempt. It logs when it
// starts, when the cause changes, when the runtime answers and when a
// restart fails, not on every attempt. It returns when ctx ends or a
// restart did not fail.
func (c *runtimeChoice) waitForRuntime(ctx context.Context, log *slog.Logger, first time.Duration, detect func(context.Context) runtimeSelection, after func(time.Duration) <-chan time.Time, restart func(next time.Duration) error) {
	last := c.missingRuntime()
	log.Warn("the forced container runtime is unavailable; asking again until it answers, then restarting to use it",
		"driver", last.driver, "cause", last.code, "err", last.detail, "first_wait", first)
	delay := first
	for {
		select {
		case <-ctx.Done():
			return
		case <-after(forcedRuntimeJitter(delay)):
		}
		delay = min(2*delay, forcedRuntimeRetryMax)
		attempt, cancel := context.WithTimeout(ctx, forcedRuntimeAttemptTimeout)
		selection := detect(attempt)
		cancel()
		if ctx.Err() != nil {
			return
		}
		if selection.driver == nil {
			if selection.missing.code != last.code {
				log.Warn("the forced container runtime is still unavailable, for another reason",
					"driver", selection.missing.driver, "cause", selection.missing.code, "was", last.code, "err", selection.missing.detail)
			}
			last = selection.missing
			c.setMissing(last)
			continue
		}
		log.Info("the forced container runtime answers now; restarting to use it", "driver", selection.driver.Name())
		if err := restart(delay); err != nil {
			log.Error("restarting to use the forced container runtime failed; asking again", "driver", selection.driver.Name(), "err", err)
			continue
		}
		return
	}
}

// watchForced starts the wait for a node told to run on Kubernetes whose
// runtime did not come up, for the life of ctx, and reports whether it did.
// Other forced drivers are built without asking anything, or cannot run
// here at all, which no wait changes. stateDir is where the kube driver
// keeps its host tools, as at startup.
func (c *runtimeChoice) watchForced(ctx context.Context, log *slog.Logger, force, stateDir string, prober gpu.Prober) bool {
	if force != kube.DriverName || c.missingRuntime().code == "" {
		return false
	}
	detect := func(ctx context.Context) runtimeSelection {
		return detectKube(ctx, forcedRuntimeDetectionLogger, stateDir, prober)
	}
	go c.waitForRuntime(ctx, log, takeCarriedRetry(), detect, time.After, carryingRestart(func() error { return forcedRuntimeRestart() }))
	return true
}

// answerWithoutRuntime is what an agent without a runtime says about the
// instances the server sent: a removal stays pending, with the reason, since
// nothing could be checked (a Kubernetes pod may still run behind an API
// server that does not answer); a desired instance is not answered at all,
// for the same reason: it may be one that runs, and a failure would release
// its cards and have it replaced. The node's cordon is what keeps new
// instances away. Without a missing runtime (--driver=none) it says nothing.
func (c *runtimeChoice) answerWithoutRuntime(log *slog.Logger, specs []proto.InstanceDesiredState, removed []string, report func(proto.InstanceStatus)) {
	missing := c.missingRuntime()
	if missing.code == "" {
		return
	}
	if len(specs) > 0 && c.firstUnappliedSpecs() {
		log.Warn("desired instances not applied: the container runtime is unavailable; they start once it is",
			"driver", missing.driver, "cause", missing.code, "instances", len(specs))
	}
	for _, uuid := range removed {
		failure := proto.RuntimeFailure{Code: proto.ErrorContainerRuntimeUnavailable, Runtime: missing.driver, Detail: missing.detail}.Bounded()
		report(proto.InstanceStatus{UUID: uuid, State: proto.InstRemoving, RuntimeFailure: &failure,
			Message: "removal pending: the " + missing.driver + " container runtime is unavailable: " + missing.detail})
	}
}
