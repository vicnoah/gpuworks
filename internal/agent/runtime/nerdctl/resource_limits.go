package nerdctl

import (
	"context"
	"fmt"
	"strings"
	"time"

	"gpuworks.ai/gpuworks/internal/agent/runtime"
)

// ProbeResourceLimits asks nerdctl whether containerd's cgroups can hold a
// container to a memory limit and a CPU quota (runtime.ResourceLimitProber).
func (d *Driver) ProbeResourceLimits(ctx context.Context) error {
	out, err := d.output(ctx, 5*time.Second, "info", "--format", "{{json .}}")
	if err != nil {
		return fmt.Errorf("nerdctl info: %w: %s", err, strings.TrimSpace(out))
	}
	return runtime.ResourceLimitsFromInfo([]byte(out))
}
