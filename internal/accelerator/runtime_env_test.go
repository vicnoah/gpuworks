package accelerator

import "testing"

// The server asks over every vendor, because it judges a deployment before
// it is placed; a prefix entry names longer keys only; names are matched
// as docker keeps them, case and all (ADR 0129 decision 8).
func TestRuntimeEnvIsAnsweredOverEveryVendor(t *testing.T) {
	seen := map[RuntimeEnvClass]bool{}
	for _, vendor := range KnownVendors() {
		for _, env := range VendorRuntimeEnv(vendor) {
			name := env.Key
			if env.Prefix {
				name += "X"
			}
			got, ok := RuntimeEnvOf(name)
			if !ok || got != env {
				t.Errorf("%s: RuntimeEnvOf(%s) = %+v, %v; want its own entry %+v", vendor, name, got, ok, env)
			}
			seen[env.Class] = true
		}
	}
	for _, class := range []RuntimeEnvClass{RuntimeEnvCardSelection, RuntimeEnvDeviceSwitch, RuntimeEnvPlatformOwned, RuntimeEnvRuntimeOption} {
		if !seen[class] {
			t.Errorf("no vendor declares a key of class %d", class)
		}
	}
	// Keys the runtimes do not read, a bare prefix, and the case docker
	// keeps apart are the workload's own.
	for _, name := range []string{"CUDA_VISIBLE_DEVICES", "HIP_VISIBLE_DEVICES", "ASCEND_RT_VISIBLE_DEVICES", "XPU_VISIBLE_DEVICES",
		"DOCKER_RESOURCE_", "nvidia_visible_devices", "NVIDIA_DRIVER_CAPABILITIES", "NVIDIA_VISIBLE_DEVICES_X"} {
		if got, ok := RuntimeEnvOf(name); ok {
			t.Errorf("RuntimeEnvOf(%s) = %+v, want none", name, got)
		}
	}
	// A key the agent writes over the image's own has its off value.
	for _, vendor := range KnownVendors() {
		for _, env := range VendorRuntimeEnv(vendor) {
			needsOff := env.Class == RuntimeEnvDeviceSwitch
			if needsOff && env.Off == "" {
				t.Errorf("%s %s: a device switch needs the value that turns it off", vendor, env.Key)
			}
			if !needsOff && env.Class != RuntimeEnvPlatformOwned && env.Off != "" {
				t.Errorf("%s %s: off value %q on a key the agent does not write", vendor, env.Key, env.Off)
			}
		}
	}
	if got := VendorRuntimeEnv(VendorKunlunxin); len(got) != 0 {
		t.Errorf("Kunlun pins the plain runtime and declares no runtime keys, got %+v", got)
	}
	if got := VendorRuntimeEnv("no-such-vendor"); got != nil {
		t.Errorf("unknown vendor: %+v", got)
	}
}
