package nerdctl

import (
	"context"
	"slices"
	"strings"
	"testing"

	"gpuworks.ai/gpuworks/internal/agent/runtime"
)

// nerdctl takes the same limit options as docker run, before the image.
func TestBuildRunArgsRendersResourceLimits(t *testing.T) {
	args := New().buildRunArgs(runtime.WorkloadSpec{Name: "gpuworks-test", Image: "fake", Resources: runtime.ResourceLimits{CPUMillis: 1500, MemoryBytes: 2 << 30}})
	image := slices.Index(args, "fake")
	for _, pair := range [][2]string{{"--cpus", "1.5"}, {"--memory", "2147483648"}, {"--memory-swap", "2147483648"}} {
		i := slices.Index(args, pair[0])
		if i < 0 || i+1 >= len(args) || args[i+1] != pair[1] || i > image {
			t.Fatalf("%s %s missing or after the image: %q", pair[0], pair[1], args)
		}
	}
	for _, opt := range []string{"--cpus", "--memory", "--memory-swap"} {
		if slices.Contains(New().buildRunArgs(runtime.WorkloadSpec{Name: "gpuworks-test", Image: "fake"}), opt) {
			t.Fatalf("a workload without limits got %s", opt)
		}
	}
}

// nerdctl's info carries the same keys as docker's; the probe asks it in
// the platform's namespace and reads it with the shared rule.
func TestProbeResourceLimits(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"delegated", `printf '%s\n' '{"MemoryLimit":true,"CpuCfsQuota":true,"CgroupDriver":"systemd","CgroupVersion":"2"}'`, ""},
		{"cgroup v1 rootless", `printf '%s\n' '{"MemoryLimit":false,"CpuCfsQuota":false,"CgroupDriver":"none","CgroupVersion":"1"}'`, "cgroup"},
		{"containerd down", "echo 'cannot access containerd socket' >&2; exit 1", "containerd"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			installFakeNerdctl(t, "[ \"$*\" = '-n gpuworks info --format {{json .}}' ] || exit 42\n"+tc.body)
			err := New().ProbeResourceLimits(context.Background())
			if (tc.want == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), tc.want)) {
				t.Fatalf("probe = %v, want %q", err, tc.want)
			}
		})
	}
	var _ runtime.ResourceLimitProber = New()
}
