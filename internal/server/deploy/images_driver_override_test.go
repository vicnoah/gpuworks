package deploy

import (
	"testing"

	"gpuworks.ai/gpuworks/internal/server/messages"
)

const cuda13Runner = "gpuworks/gpuworks-runner:cuda13.0-vllm0.30.0-r4"

func cuda13Candidate(source string) ImageCandidate {
	return ImageCandidate{Engine: "vllm", EngineVersion: "0.30.0", Framework: "cuda", FrameworkVersion: "13.0", Arch: "multi", ImageRef: cuda13Runner, Source: source, Enabled: true}
}

func nvidiaTarget(driver, override string, trusted bool) ImageTarget {
	return ImageTarget{Engine: "vllm", Vendor: "nvidia", Framework: "cuda", PlatformArch: "amd64", PlatformOS: "linux", DriverVersion: driver, Override: override, TrustedOverride: trusted}
}

func warningOf(res ImageResolution, code string) *messages.Warning {
	for i := range res.Warnings {
		if res.Warnings[i].Code == code {
			return &res.Warnings[i]
		}
	}
	return nil
}

// ADR 0019, 2026-12-02 amendment: the platform's own CUDA image cannot start
// below its driver floor, so a template or an explicit choice of it on a 550
// node is refused before anything is pulled (GWKS-608).
func TestOfficialCUDAImageBelowTheDriverFloorIsRefused(t *testing.T) {
	candidates := []ImageCandidate{cuda13Candidate("official")}
	for _, trusted := range []bool{true, false} {
		got := ResolveImageCatalog(nvidiaTarget("550.144.03", cuda13Runner, trusted), candidates)
		if !got.Blocking || got.Image != cuda13Runner || len(got.Warnings) == 0 || got.Warnings[0].Code != messages.WarningImageDriverTooOld {
			t.Fatalf("trusted=%v: %+v, want a blocking IMAGE_DRIVER_TOO_OLD first", trusted, got)
		}
		want := map[string]any{"image": cuda13Runner, "framework": "cuda", "framework_version": "13.0", "minimum_driver": 580, "driver": "550.144.03"}
		for key, value := range want {
			if got.Warnings[0].Params[key] != value {
				t.Errorf("trusted=%v param %s = %#v, want %#v", trusted, key, got.Warnings[0].Params[key], value)
			}
		}
		if warningOf(got, messages.WarningImageDriverCompatibility) != nil {
			t.Errorf("trusted=%v: the refusal also carries the advisory: %+v", trusted, got.Warnings)
		}
	}
}

func TestOfficialCUDAImageIsNotRefusedWithoutAProvenShortfall(t *testing.T) {
	candidates := []ImageCandidate{cuda13Candidate("official")}
	for _, driver := range []string{"580.126.09", "595.104.02", "", "N/A"} {
		for _, trusted := range []bool{true, false} {
			got := ResolveImageCatalog(nvidiaTarget(driver, cuda13Runner, trusted), candidates)
			if got.Blocking || warningOf(got, messages.WarningImageDriverTooOld) != nil || warningOf(got, messages.WarningImageDriverCompatibility) != nil {
				t.Errorf("driver %q trusted=%v: %+v, want neither refusal nor advisory", driver, trusted, got)
			}
		}
	}
}

// An image a user registered states its own CUDA version; the platform does
// not know its library path, so a shortfall stays advisory and says what the
// node has and what the image asks for.
func TestUserCUDAImageBelowTheDriverFloorStaysAdvisory(t *testing.T) {
	for _, source := range []string{"custom", "community"} {
		got := ResolveImageCatalog(nvidiaTarget("550.144.03", cuda13Runner, false), []ImageCandidate{cuda13Candidate(source)})
		advisory := warningOf(got, messages.WarningImageDriverCompatibility)
		if got.Blocking || advisory == nil || warningOf(got, messages.WarningImageDriverTooOld) != nil {
			t.Fatalf("%s: %+v, want the advisory only", source, got)
		}
		want := map[string]any{"framework": "cuda", "framework_version": "13.0", "driver": "550.144.03", "driver_requirement": "CUDA driver >= 580", "level": "warning"}
		for key, value := range want {
			if advisory.Params[key] != value {
				t.Errorf("%s param %s = %#v, want %#v", source, key, advisory.Params[key], value)
			}
		}
	}
}

// A CUDA image chosen for an Ascend, Hygon or PPU node is already reported as
// incompatible; their HDK, DTK or KMD version is not a CUDA driver, so it is
// never judged against a CUDA floor. A node reporting neither vendor nor
// framework is unknown, not NVIDIA.
func TestNonNVIDIANodesAreNotJudgedAgainstACUDAFloor(t *testing.T) {
	for _, source := range []string{"official", "custom"} {
		candidates := []ImageCandidate{cuda13Candidate(source)}
		for _, tc := range []struct {
			name, vendor, framework, driver string
		}{
			{"ascend 910B3", "ascend", "cann", "25.0.rc1"},
			{"hygon", "hygon", "dtk", "6.3.16"},
			{"ppu", "ppu", "hggc", "1.6.1"},
			{"kunlun", "kunlunxin", "xre", "5.0.21.47"},
			{"amd", "amd", "rocm", "6.3.4"},
			{"ascend framework only", "", "cann", "25.0.rc1"},
			{"nothing reported", "", "", "25.0.rc1"},
		} {
			for _, trusted := range []bool{true, false} {
				target := ImageTarget{Engine: "vllm", Vendor: tc.vendor, Framework: tc.framework, PlatformArch: "arm64", PlatformOS: "linux", DriverVersion: tc.driver, Override: cuda13Runner, TrustedOverride: trusted}
				got := ResolveImageCatalog(target, candidates)
				if warningOf(got, messages.WarningImageDriverTooOld) != nil || warningOf(got, messages.WarningImageDriverCompatibility) != nil {
					t.Errorf("%s %s trusted=%v: %+v, want no driver judgement", source, tc.name, trusted, got.Warnings)
				}
			}
		}
	}
}

// Automatic selection still sinks an image the driver cannot run, so an
// older official CUDA build wins on a 550 node; when only the official CUDA 13
// build is left, the pick is refused instead of shipped with a warning.
func TestAutomaticSelectionRefusesAnOfficialImageBelowTheFloor(t *testing.T) {
	cuda129 := ImageCandidate{Engine: "vllm", EngineVersion: "0.30.0", Framework: "cuda", FrameworkVersion: "12.9", Arch: "multi", ImageRef: "gpuworks/gpuworks-runner:cuda12.9-vllm0.30.0-r4", Source: "official", Enabled: true}
	if got := ResolveImageCatalog(nvidiaTarget("550.144.03", "", false), []ImageCandidate{cuda13Candidate("official"), cuda129}); got.Image != cuda129.ImageRef || got.Blocking {
		t.Fatalf("with a 12.9 build: %+v, want %s", got, cuda129.ImageRef)
	}
	got := ResolveImageCatalog(nvidiaTarget("550.144.03", "", false), []ImageCandidate{cuda13Candidate("official")})
	if !got.Blocking || len(got.Warnings) == 0 || got.Warnings[0].Code != messages.WarningImageDriverTooOld || got.Image != cuda13Runner {
		t.Fatalf("only the 13.0 build: %+v, want a blocking IMAGE_DRIVER_TOO_OLD", got)
	}
	user := ResolveImageCatalog(nvidiaTarget("550.144.03", "", false), []ImageCandidate{cuda13Candidate("custom")})
	if user.Blocking || warningOf(user, messages.WarningImageDriverCompatibility) == nil {
		t.Fatalf("only a user 13.0 build: %+v, want the advisory", user)
	}
}

// An automatic pick the driver cannot be checked against says so under its
// own code; it has no driver to set against the requirement.
func TestAutomaticSelectionOnAnUnknownDriverIsUnverified(t *testing.T) {
	got := ResolveImageCatalog(nvidiaTarget("", "", false), []ImageCandidate{cuda13Candidate("official")})
	if got.Blocking || warningOf(got, messages.WarningImageDriverUnverified) == nil || warningOf(got, messages.WarningImageDriverCompatibility) != nil {
		t.Fatalf("unknown driver: %+v, want IMAGE_DRIVER_UNVERIFIED only", got)
	}
}
