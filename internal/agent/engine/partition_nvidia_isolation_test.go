package engine

import (
	"context"
	"os"
	"path"
	"path/filepath"
	"testing"

	"gpuworks.ai/gpuworks/internal/accelerator"
	"gpuworks.ai/gpuworks/internal/agent/gpu"
	"gpuworks.ai/gpuworks/internal/agent/runtime"
	"gpuworks.ai/gpuworks/internal/agent/runtime/runveil"
	"gpuworks.ai/gpuworks/internal/proto"
)

// guestFS is the filesystem a container started with mounts sees, as the
// root plus the bind table the udocker driver launches PRoot with (runveil).
// The image root is empty apart from the mountpoints a runtime creates for
// its binds (PRoot's glue, Docker's and kube's mountpoint directories), so
// anything found below a bind's parent comes from a bind.
func guestFS(t *testing.T, mounts []runtime.Mount) (string, []runveil.Bind) {
	t.Helper()
	root := t.TempDir()
	binds := make([]runveil.Bind, 0, len(mounts))
	for _, m := range mounts {
		binds = append(binds, runveil.Bind{Host: m.Source, Guest: m.Target})
		if err := os.MkdirAll(filepath.Join(root, filepath.FromSlash(path.Dir(path.Clean(m.Target)))), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return root, binds
}

// guestEntries lists what a container started with mounts sees directly
// under guestDir, mapped to the host file behind each entry. Docker, nerdctl
// and kube hostPath binds expose the same view as PRoot's bind table: a
// directory bind shows the live host directory (files created there after
// the container started included), a file bind shows exactly that file.
func guestEntries(t *testing.T, mounts []runtime.Mount, guestDir string) map[string]string {
	t.Helper()
	root, binds := guestFS(t, mounts)
	entries := map[string]string{}
	if host := runveil.ResolveGuestPath(root, binds, guestDir); host != "" {
		listed, err := os.ReadDir(host)
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range listed {
			guest := path.Join(guestDir, entry.Name())
			entries[guest] = runveil.ResolveGuestPath(root, binds, guest)
		}
	}
	for _, bind := range binds {
		if path.Dir(path.Clean(bind.Guest)) == guestDir {
			entries[path.Clean(bind.Guest)] = runveil.ResolveGuestPath(root, binds, bind.Guest)
		}
	}
	return entries
}

func nvidiaSliceEngine(t *testing.T) *Engine {
	t.Helper()
	e := NewWithProber(nil, nil, nil, t.TempDir(), &gpu.FixedProber{VendorName: accelerator.VendorNVIDIA})
	e.extractLibvgpu = func(path string) (string, error) {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return "", err
		}
		return path, os.WriteFile(path, []byte("fake-libvgpu"), 0o755)
	}
	return e
}

func startNvidiaSlice(t *testing.T, e *Engine, uuid string) runtime.WorkloadSpec {
	t.Helper()
	ws := runtime.WorkloadSpec{Env: map[string]string{}}
	ok, reason := e.applyPartition(context.Background(), &ws, proto.InstanceDesiredState{UUID: uuid, GPUIndexes: []int{0}, VRAMLimitBytes: 4 << 30, PartitionBackend: accelerator.BackendNVIDIALogical})
	if !ok {
		t.Fatal(reason)
	}
	return ws
}

// HAMi-core trusts whatever limit and usage the cache file holds, so the
// cache is the slice's isolation boundary: a slice must see its own cache
// and nothing else, whichever slice on the node started first.
func TestNvidiaSliceSeesOnlyItsOwnCache(t *testing.T) {
	e := nvidiaSliceEngine(t)
	a := startNvidiaSlice(t, e, "instance-a")
	b := startNvidiaSlice(t, e, "instance-b")

	for _, tc := range []struct {
		uuid string
		ws   runtime.WorkloadSpec
	}{{"instance-a", a}, {"instance-b", b}} {
		envPath := tc.ws.Env[accelerator.DGPUEnvMemoryCache]
		want := map[string]string{envPath: e.DGPUCachePath(tc.uuid)}
		got := guestEntries(t, tc.ws.Mounts, path.Dir(envPath))
		if len(got) != len(want) || got[envPath] != want[envPath] {
			t.Fatalf("%s sees %v under %s, want only its own cache %v", tc.uuid, got, path.Dir(envPath), want)
		}
	}
	// The other slice's cache is not reachable under the name libvgpu
	// would use for it either.
	root, binds := guestFS(t, a.Mounts)
	if host := runveil.ResolveGuestPath(root, binds, b.Env[accelerator.DGPUEnvMemoryCache]); host != "" {
		t.Fatalf("instance-a reaches instance-b's cache at %s", host)
	}
}

// The cache mount's source is the instance's own regular file, the one the
// agent reads usage from and rewrites live limits in.
func TestNvidiaSliceCacheMountSourceIsTheInstanceFile(t *testing.T) {
	e := nvidiaSliceEngine(t)
	startNvidiaSlice(t, e, "instance-b")
	ws := startNvidiaSlice(t, e, "instance-a")
	var cache []runtime.Mount
	for _, m := range ws.Mounts {
		if m.Target != accelerator.DGPULibraryTarget {
			cache = append(cache, m)
		}
	}
	if len(cache) != 1 || cache[0].Source != e.DGPUCachePath("instance-a") || cache[0].Target != ws.Env[accelerator.DGPUEnvMemoryCache] || cache[0].ReadOnly {
		t.Fatalf("cache mounts=%+v, want one writable bind of %s at %s", cache, e.DGPUCachePath("instance-a"), ws.Env[accelerator.DGPUEnvMemoryCache])
	}
	info, err := os.Lstat(cache[0].Source)
	if err != nil {
		t.Fatal(err)
	}
	if !info.Mode().IsRegular() {
		t.Fatalf("cache mount source mode=%v, want a regular file", info.Mode())
	}
}

// Removing an instance removes its cache; another instance's cache stays.
func TestNvidiaSliceCacheIsRemovedWithItsInstance(t *testing.T) {
	e := nvidiaSliceEngine(t)
	startNvidiaSlice(t, e, "instance-a")
	startNvidiaSlice(t, e, "instance-b")
	if err := e.cleanupPartitionState("instance-a"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(e.DGPUCachePath("instance-a")); !os.IsNotExist(err) {
		t.Fatalf("instance-a cache after cleanup: %v", err)
	}
	if _, err := os.Lstat(e.DGPUCachePath("instance-b")); err != nil {
		t.Fatalf("instance-b cache after instance-a cleanup: %v", err)
	}
	// Cleaning an instance that never had a cache is not an error.
	if err := e.cleanupPartitionState("never-started"); err != nil {
		t.Fatal(err)
	}
}

// A deployment that names another slice's cache in its own env gets neither
// that path nor that file: the platform's path replaces it before the cache
// mount is taken from the env, so the bind still carries only this slice's
// own file.
func TestNvidiaSliceCacheMountIgnoresADeploymentChosenCachePath(t *testing.T) {
	e := nvidiaSliceEngine(t)
	startNvidiaSlice(t, e, "instance-b")
	ws := runtime.WorkloadSpec{Env: map[string]string{accelerator.DGPUEnvMemoryCache: "/gpuworks/cache/instance-b.cache"}}
	ok, reason := e.applyPartition(context.Background(), &ws, proto.InstanceDesiredState{UUID: "instance-a", GPUIndexes: []int{0}, VRAMLimitBytes: 4 << 30, PartitionBackend: accelerator.BackendNVIDIALogical})
	if !ok {
		t.Fatal(reason)
	}
	if got := ws.Env[accelerator.DGPUEnvMemoryCache]; got != "/gpuworks/cache/instance-a.cache" {
		t.Fatalf("cache env=%q, want the platform's own path", got)
	}
	got := guestEntries(t, ws.Mounts, accelerator.DGPUCacheTarget)
	if len(got) != 1 || got["/gpuworks/cache/instance-a.cache"] != e.DGPUCachePath("instance-a") {
		t.Fatalf("instance-a sees %v, want only its own cache", got)
	}
}
