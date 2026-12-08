//go:build docker

package l3

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"testing"

	"gpuworks.ai/gpuworks/internal/agent/runtime"
	dockerdrv "gpuworks.ai/gpuworks/internal/agent/runtime/docker"
)

// A real Docker daemon takes the limits the driver writes and holds the
// container to them: memory and swap equal (no swap on top), CPU as a quota.
// The daemon on this host says it can, through the same probe the agent's
// hello uses.
//
//	go test -tags=docker ./test/l3 -run TestDockerContainerTakesTheResourceLimits -v
func TestDockerContainerTakesTheResourceLimits(t *testing.T) {
	if _, err := exec.LookPath("docker"); err != nil {
		skipDocker(t, err)
	}
	if err := exec.Command("docker", "info").Run(); err != nil {
		skipDocker(t, err)
	}
	_, file, _, _ := goruntime.Caller(0)
	if err := ensureFakeImage(t, filepath.Clean(filepath.Join(filepath.Dir(file), "../.."))); err != nil {
		if os.Getenv("GPUWORKS_TEST_STRICT") == "1" {
			t.Fatal(err)
		}
		t.Skip(err)
	}
	driver := dockerdrv.New()
	ctx := context.Background()
	if err := driver.ProbeResourceLimits(ctx); err != nil {
		t.Fatalf("this host's docker cannot enforce limits: %v", err)
	}
	name := "gpuworks-l3-limits-" + filepath.Base(t.TempDir())
	t.Cleanup(func() { _ = driver.Remove(context.Background(), name) })
	if _, err := driver.Run(ctx, runtime.WorkloadSpec{
		// Host networking: the test reads the container's limits, not its
		// network, so it does not depend on the daemon's default bridge.
		Name: name, Image: "gpuworks/fake-engine:test", Cmd: []string{"--model", "/nonexistent", "--port", "1"}, HostNetwork: true,
		Resources: runtime.ResourceLimits{CPUMillis: 1500, MemoryBytes: 256 << 20},
	}); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("docker", "inspect", "--format", "{{json .HostConfig}}", name).Output()
	if err != nil {
		t.Fatal(err)
	}
	var host struct {
		Memory, MemorySwap, NanoCpus int64
	}
	if err := json.Unmarshal(out, &host); err != nil {
		t.Fatal(err)
	}
	if host.Memory != 256<<20 || host.MemorySwap != 256<<20 || host.NanoCpus != 1_500_000_000 {
		t.Fatalf("host config = %+v, want memory and swap 268435456, 1.5 CPUs", host)
	}
}
