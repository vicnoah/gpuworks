package runtime

import (
	"slices"
	"strings"
	"testing"
)

// The docker CLI options of a container's limits (ADR 0121): CPU as decimal
// cores, memory in bytes, and swap equal to memory so the container gets no
// swap on top of its limit. No limit writes no option.
func TestResourceLimitsDockerArgs(t *testing.T) {
	for _, tc := range []struct {
		limits ResourceLimits
		want   []string
	}{
		{ResourceLimits{}, nil},
		{ResourceLimits{CPUMillis: 2500, MemoryBytes: 64 << 30}, []string{"--cpus", "2.5", "--memory", "68719476736", "--memory-swap", "68719476736"}},
		{ResourceLimits{CPUMillis: 4000}, []string{"--cpus", "4"}},
		{ResourceLimits{CPUMillis: 1}, []string{"--cpus", "0.001"}},
		{ResourceLimits{MemoryBytes: 1 << 30}, []string{"--memory", "1073741824", "--memory-swap", "1073741824"}},
	} {
		if got := tc.limits.DockerArgs(); !slices.Equal(got, tc.want) {
			t.Errorf("%+v: args = %q, want %q", tc.limits, got, tc.want)
		}
	}
	if (ResourceLimits{}).Limited() || !(ResourceLimits{MemoryBytes: 1}).Limited() || !(ResourceLimits{CPUMillis: 1}).Limited() {
		t.Fatal("Limited must say whether either limit is set")
	}
}

// Which registered runtimes can enforce container limits is part of each
// driver's entry: the container runtimes with cgroups can, runveil (PRoot)
// and host processes cannot.
func TestDriversDeclareResourceLimits(t *testing.T) {
	want := map[string]bool{DriverDocker: true, DriverNerdctl: true, DriverKube: true, DriverUdocker: false, DriverHost: false}
	for _, d := range Drivers() {
		enforce, listed := want[d.Name]
		if !listed {
			t.Fatalf("driver %s is not classified here", d.Name)
		}
		if d.ResourceLimits != enforce {
			t.Errorf("%s ResourceLimits = %v, want %v", d.Name, d.ResourceLimits, enforce)
		}
	}
}

// Fixtures of `docker info --format '{{json .}}'` and nerdctl's, cut to the
// keys the check reads. Rootful is captured from a Docker 29.1 host. The
// rootless ones follow how the daemon fills these keys (pkg/sysinfo): on
// cgroup v2 it reads the controllers of its own cgroup, so a rootless daemon
// reports what was delegated to it, and systemd delegates memory and pids by
// default but not cpu. On cgroup v1 a rootless daemon runs without cgroups
// (driver "none") while the v1 controllers it can see still read as present,
// so the driver decides.
const (
	infoRootful            = `{"ServerVersion":"29.1.3","MemoryLimit":true,"SwapLimit":true,"CpuCfsPeriod":true,"CpuCfsQuota":true,"CgroupDriver":"systemd","CgroupVersion":"2","SecurityOptions":["name=apparmor","name=seccomp,profile=builtin","name=cgroupns"]}`
	infoRootlessDelegated  = `{"ServerVersion":"29.1.3","MemoryLimit":true,"SwapLimit":true,"CpuCfsPeriod":true,"CpuCfsQuota":true,"CgroupDriver":"systemd","CgroupVersion":"2","SecurityOptions":["name=seccomp,profile=builtin","name=rootless","name=cgroupns"]}`
	infoRootlessNoCPU      = `{"ServerVersion":"29.1.3","MemoryLimit":true,"SwapLimit":true,"CpuCfsPeriod":false,"CpuCfsQuota":false,"CgroupDriver":"systemd","CgroupVersion":"2","SecurityOptions":["name=seccomp,profile=builtin","name=rootless","name=cgroupns"]}`
	infoRootlessCgroupV1   = `{"ServerVersion":"29.1.3","MemoryLimit":true,"SwapLimit":true,"CpuCfsPeriod":true,"CpuCfsQuota":true,"CgroupDriver":"none","CgroupVersion":"1","SecurityOptions":["name=seccomp,profile=builtin","name=rootless"]}`
	infoNoMemoryController = `{"ServerVersion":"29.1.3","MemoryLimit":false,"SwapLimit":false,"CpuCfsPeriod":true,"CpuCfsQuota":true,"CgroupDriver":"cgroupfs","CgroupVersion":"2"}`
)

// A runtime enforces limits only when its info says it has both a memory
// limit and a CPU quota under a cgroup driver; anything else, or info it
// cannot read, is a no with the reason.
func TestResourceLimitsFromInfo(t *testing.T) {
	for _, tc := range []struct {
		name, info string
		ok         bool
		why        string
	}{
		{"rootful", infoRootful, true, ""},
		{"rootless with cpu and memory delegated", infoRootlessDelegated, true, ""},
		{"rootless with the default delegation", infoRootlessNoCPU, false, "CPU quota"},
		{"rootless on cgroup v1", infoRootlessCgroupV1, false, "cgroup"},
		{"no memory controller", infoNoMemoryController, false, "memory limit"},
		{"not JSON", "Cannot connect to the Docker daemon", false, "decode"},
		{"empty", "", false, "decode"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := ResourceLimitsFromInfo([]byte(tc.info))
			if tc.ok != (err == nil) {
				t.Fatalf("err = %v, want ok=%v", err, tc.ok)
			}
			if err != nil && !strings.Contains(err.Error(), tc.why) {
				t.Fatalf("err = %v, want it to say %q", err, tc.why)
			}
		})
	}
}
