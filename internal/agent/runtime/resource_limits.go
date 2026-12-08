package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
)

// ResourceLimits are a workload's container CPU and memory limits (ADR 0121):
// CPU in millicores as a CFS quota, memory in bytes as a hard cgroup limit.
// Zero is no limit.
type ResourceLimits struct {
	CPUMillis   int64
	MemoryBytes int64
}

// Limited reports whether either limit is set.
func (r ResourceLimits) Limited() bool { return r.CPUMillis > 0 || r.MemoryBytes > 0 }

// DockerArgs are the docker run options of the limits, which nerdctl takes
// too. Swap equals memory: the container gets no swap on top of its limit.
func (r ResourceLimits) DockerArgs() []string {
	var args []string
	if r.CPUMillis > 0 {
		args = append(args, "--cpus", strconv.FormatFloat(float64(r.CPUMillis)/1000, 'f', -1, 64))
	}
	if r.MemoryBytes > 0 {
		memory := strconv.FormatInt(r.MemoryBytes, 10)
		args = append(args, "--memory", memory, "--memory-swap", memory)
	}
	return args
}

// ResourceLimitProber is a driver whose runtime can enforce limits in
// general (DriverInfo.ResourceLimits) saying whether it can on this host: its
// cgroups have a memory limit and a CPU quota, and a rootless runtime has the
// cpu and memory controllers delegated. The error is why not.
type ResourceLimitProber interface {
	ProbeResourceLimits(ctx context.Context) error
}

// ResourceLimitsFromInfo reads `docker info --format '{{json .}}'`, or
// nerdctl's, which has the same keys: nil when the runtime can hold a
// container to a memory limit and a CPU quota, else why not.
func ResourceLimitsFromInfo(raw []byte) error {
	var info struct {
		MemoryLimit  bool
		CPUCfsQuota  bool `json:"CpuCfsQuota"`
		CgroupDriver string
	}
	if err := json.Unmarshal(raw, &info); err != nil {
		return fmt.Errorf("decode runtime info: %w", err)
	}
	switch {
	case info.CgroupDriver == "none":
		return errors.New("the runtime runs containers without cgroups (a rootless runtime on cgroup v1)")
	case !info.MemoryLimit:
		return errors.New("the runtime's cgroups have no memory limit (a rootless runtime needs the memory controller delegated)")
	case !info.CPUCfsQuota:
		return errors.New("the runtime's cgroups have no CPU quota (a rootless runtime needs the cpu controller delegated)")
	}
	return nil
}
