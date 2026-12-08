package engine

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"gpuworks.ai/gpuworks/internal/agent/runtime"
	"gpuworks.ai/gpuworks/internal/proto"
)

// resourceLimitsRetry is how long a failed probe's answer is kept before the
// runtime is asked again.
const resourceLimitsRetry = 5 * time.Minute

// resourceLimitsVerdict is whether the engine's current runtime can hold
// containers to CPU and memory limits (ADR 0121). It belongs to the driver it
// was asked of: a runtime switch makes it stale, and the next question asks
// the new runtime.
type resourceLimitsVerdict struct {
	mu     sync.Mutex
	driver runtime.Driver
	// unavailable is the reason code, "" when the runtime enforces limits.
	unavailable string
	detail      string
	// retryAt is when a failed probe is asked again; zero keeps the answer.
	retryAt time.Time
	now     func() time.Time
}

// ResourceLimitsUnavailable is why the engine's runtime cannot enforce a
// launch's limits, as a proto code, or "" when it can: the hello's
// ResourceLimitsUnavailable. The runtime is probed once and the answer kept
// (a failure for resourceLimitsRetry); a probe the caller cancelled is not.
func (e *Engine) ResourceLimitsUnavailable(ctx context.Context) string {
	code, _ := e.resourceLimits.answer(ctx, e.Driver())
	return code
}

func (v *resourceLimitsVerdict) answer(ctx context.Context, driver runtime.Driver) (code, detail string) {
	v.mu.Lock()
	defer v.mu.Unlock()
	now := time.Now
	if v.now != nil {
		now = v.now
	}
	if v.driver == driver && driver != nil && (v.retryAt.IsZero() || now().Before(v.retryAt)) {
		return v.unavailable, v.detail
	}
	code, detail, keep := probeResourceLimits(ctx, driver)
	if !keep {
		return code, detail
	}
	v.driver, v.unavailable, v.detail, v.retryAt = driver, code, detail, time.Time{}
	if code == proto.ErrorResourceLimitsCgroupUnavailable {
		v.retryAt = now().Add(resourceLimitsRetry)
	}
	return code, detail
}

// probeResourceLimits asks driver. keep is false for an answer that says
// nothing about the runtime: the caller gave up.
func probeResourceLimits(ctx context.Context, driver runtime.Driver) (code, detail string, keep bool) {
	if driver == nil {
		return proto.ErrorResourceLimitsRuntimeUnsupported, "no container runtime", false
	}
	if info, ok := runtime.DriverNamed(driver.Name()); !ok || !info.ResourceLimits {
		return proto.ErrorResourceLimitsRuntimeUnsupported, fmt.Sprintf("the %s runtime cannot limit a container's CPU or memory", driver.Name()), true
	}
	prober, ok := driver.(runtime.ResourceLimitProber)
	if !ok {
		// The runtime enforces limits through its own API (a pod's
		// resources); there is no host to ask.
		return "", "", true
	}
	if err := prober.ProbeResourceLimits(ctx); err != nil {
		keep := ctx.Err() == nil && !errors.Is(err, context.Canceled)
		return proto.ErrorResourceLimitsCgroupUnavailable, err.Error(), keep
	}
	return "", "", true
}

// checkResourceLimits refuses a launch with limits on a runtime that cannot
// enforce them, before anything is pulled or created: the agent never starts
// a container without the limits the server resolved. The server refuses
// such a node already (launch.resource_limits); this is the agent's own
// boundary, for a runtime switch the server has not heard of yet.
func (e *Engine) checkResourceLimits(ctx context.Context, spec proto.InstanceDesiredState, driver runtime.Driver) error {
	if !spec.Resources.Limited() {
		return nil
	}
	code, detail := e.resourceLimits.answer(ctx, driver)
	if code == "" {
		return nil
	}
	return withFailure(proto.RuntimeFailure{Code: code, Runtime: driver.Name(), Phase: proto.PhaseContainerPrepare},
		fmt.Errorf("the launch limits the container's CPU or memory, which this node's %s runtime cannot enforce: %s", driver.Name(), detail))
}

// workloadResources are the limits a launch gives its container.
func workloadResources(r *proto.ContainerResources) runtime.ResourceLimits {
	if r == nil {
		return runtime.ResourceLimits{}
	}
	return runtime.ResourceLimits{CPUMillis: r.CPUMillis, MemoryBytes: r.MemoryBytes}
}
