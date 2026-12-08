package docker

import (
	"context"
	"slices"
	"strings"
	"testing"

	"gpuworks.ai/gpuworks/internal/agent/runtime"
)

// A workload's limits reach docker run before the image; a workload with
// none gets no limit options, as before.
func TestBuildRunArgsRendersResourceLimits(t *testing.T) {
	args := buildRunArgs(runtime.WorkloadSpec{Name: "gpuworks-test", Image: "fake", Resources: runtime.ResourceLimits{CPUMillis: 1500, MemoryBytes: 2 << 30}})
	image := slices.Index(args, "fake")
	for _, pair := range [][2]string{{"--cpus", "1.5"}, {"--memory", "2147483648"}, {"--memory-swap", "2147483648"}} {
		i := slices.Index(args, pair[0])
		if i < 0 || i+1 >= len(args) || args[i+1] != pair[1] || i > image {
			t.Fatalf("%s %s missing or after the image: %q", pair[0], pair[1], args)
		}
	}
	for _, opt := range []string{"--cpus", "--memory", "--memory-swap"} {
		if slices.Contains(buildRunArgs(runtime.WorkloadSpec{Name: "gpuworks-test", Image: "fake"}), opt) {
			t.Fatalf("a workload without limits got %s", opt)
		}
	}
}

// The probe asks the daemon's info and reads it with the shared rule; a
// daemon that does not answer is a no with its error, and the probe never
// passes a cancelled context.
func TestProbeResourceLimits(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"rootful", `printf '%s\n' '{"MemoryLimit":true,"CpuCfsQuota":true,"CgroupDriver":"systemd","CgroupVersion":"2"}'`, ""},
		{"no cpu quota", `printf '%s\n' '{"MemoryLimit":true,"CpuCfsQuota":false,"CgroupDriver":"systemd","CgroupVersion":"2"}'`, "CPU quota"},
		{"daemon down", "echo 'Cannot connect to the Docker daemon' >&2; exit 1", "Cannot connect"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("PATH", t.TempDir())
			installFakeDocker(t, "[ \"$*\" = 'info --format {{json .}}' ] || exit 42\n"+tc.body)
			err := New().ProbeResourceLimits(context.Background())
			if (tc.want == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), tc.want)) {
				t.Fatalf("probe = %v, want %q", err, tc.want)
			}
		})
	}
	var _ runtime.ResourceLimitProber = New()
}
