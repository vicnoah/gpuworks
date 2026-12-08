package deploy

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/messages"
)

// The launch carries its resolved limits, with where each came from, for the
// cards placement assigned it; a launch no layer limits carries none, so its
// wire form is what it was before limits existed.
func TestResolveLaunchCarriesTheContainerLimits(t *testing.T) {
	params := Params{ModelPath: "/model", APIPort: 30000, AssignedGPUs: 2, TensorParallel: 2}
	resolve := func(layers ResourceLayers) ResolvedLaunch {
		t.Helper()
		launch, err := ResolveLaunch(ResolveLaunchInput{Engine: vLLMEngine{}, Params: params, Resources: layers})
		if err != nil {
			t.Fatal(err)
		}
		return launch
	}
	if got := resolve(ResourceLayers{}); got.Resources != nil {
		t.Fatalf("no layer states a limit, launch has %+v", got.Resources)
	}
	got := resolve(ResourceLayers{
		Deployment: ResourceLayer{CPUMillis: 6000},
		Template:   ResourceLayer{CPUMillis: 3000, MemoryBytes: 96 << 30},
		Site:       SiteResourceDefault{CPUPerCardMillis: 4000, MemoryPerCardBytes: 32 << 30},
	})
	want := proto.ContainerResources{CPUMillis: 6000, MemoryBytes: 96 << 30, CPUSource: proto.ContainerResourceSourceDeployment, MemorySource: proto.ContainerResourceSourceTemplate}
	if got.Resources == nil || *got.Resources != want {
		t.Fatalf("resources = %+v, want %+v", got.Resources, want)
	}
	site := resolve(ResourceLayers{Site: SiteResourceDefault{MemoryPerCardBytes: 32 << 30}})
	if site.Resources == nil || site.Resources.MemoryBytes != 64<<30 || site.Resources.MemorySource != proto.ContainerResourceSourceSiteDefault || site.Resources.CPUMillis != 0 {
		t.Fatalf("site default for two cards = %+v, want 64 GiB", site.Resources)
	}
	// The docker args carry no limit option: the driver writes the typed
	// field (ADR 0121 decision 6).
	for _, arg := range got.DockerArgs {
		if dockerOptionName(arg) == "--cpus" || dockerOptionName(arg) == "--memory" {
			t.Fatalf("docker args restate the limit: %v", got.DockerArgs)
		}
	}
}

// A memory limit below what the engine writes in full - the CPU KV tier it
// runs with and its CPU weight offload - is refused, naming both; a limit a
// layer states wrongly is refused naming the resource.
func TestResolveLaunchChecksTheLimitsAgainstTheLaunch(t *testing.T) {
	params := Params{ModelPath: "/model", APIPort: 30000, AssignedGPUs: 1, TensorParallel: 1,
		Quick: LaunchConfig{KVOffloadingSize: 40, CPUOffloadGB: 8}}
	_, err := ResolveLaunch(ResolveLaunchInput{Engine: vLLMEngine{}, Params: params,
		Resources: ResourceLayers{Deployment: ResourceLayer{MemoryBytes: 32 << 30}}})
	var product *messages.ProductError
	if !errors.As(err, &product) || product.Code() != messages.ErrorContainerMemoryLimitBelowLaunchNeed ||
		product.Params()["tier_gib"] != float64(40) || product.Params()["offload_gib"] != float64(8) {
		t.Fatalf("err = %v, want %s with the tier and the offload", err, messages.ErrorContainerMemoryLimitBelowLaunchNeed)
	}
	launch, warnings, err := ResolveLaunchWithWarnings(ResolveLaunchInput{Engine: vLLMEngine{}, Params: params,
		Resources: ResourceLayers{Deployment: ResourceLayer{MemoryBytes: 48 << 30, CPUMillis: 500}}})
	if err != nil || launch.Resources == nil || launch.Resources.MemoryBytes != 48<<30 {
		t.Fatalf("a limit over the floor: %+v err=%v", launch.Resources, err)
	}
	var codes []string
	for _, w := range warnings {
		codes = append(codes, w.Code)
	}
	if !slices.Contains(codes, messages.WarningContainerCPULimitBelowEngineNeed) {
		t.Fatalf("warnings = %v, want %s for half a core", codes, messages.WarningContainerCPULimitBelowEngineNeed)
	}
	_, err = ResolveLaunch(ResolveLaunchInput{Engine: vLLMEngine{}, Params: params,
		Resources: ResourceLayers{Template: ResourceLayer{CPUMillis: -3}}})
	if !errors.As(err, &product) || product.Code() != messages.ErrorContainerLimitInvalid || product.Params()["resource"] != ResourceCPU {
		t.Fatalf("err = %v, want %s naming cpu", err, messages.ErrorContainerLimitInvalid)
	}
}

// A sleepable launch whose memory limit cannot hold an L1 sleep of one rank
// (its share of the weights and of the CPU KV tier, and the engine process's
// own memory) tells the agent to skip the startup prewarm, an L1 sleep (ADR
// 0121, amendment of 2026-12-06); the L1 refusal reads the same need. Unknown
// weights, no limit and a launch that is not sleepable do not skip it, and a
// launch that does not skip it has no such key on the wire.
func TestResolveLaunchSkipsTheSleepPrewarmTheLimitCannotHold(t *testing.T) {
	for _, tc := range []struct {
		name       string
		sleepable  bool
		nnodes     int
		weight     int64
		tierGB     float64
		limitBytes int64
		skip       bool
	}{
		{"weights over the limit", true, 1, 15 << 29, 0, 6 << 30, true},
		{"weights fit", true, 1, 4 << 30, 0, 6 << 30, false},
		{"weights and the tier over the limit", true, 1, 4 << 30, 4, 7 << 30, true},
		{"exactly at the limit", true, 1, 6 << 30, 0, 6 << 30, false},
		{"unknown weights", true, 1, 0, 0, 6 << 30, false},
		{"no memory limit", true, 1, 15 << 29, 0, 0, false},
		{"not sleepable", false, 1, 15 << 29, 0, 6 << 30, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			params := Params{ModelPath: "/model", APIPort: 30000, AssignedGPUs: 1, TensorParallel: 1, Sleepable: tc.sleepable, NNodes: tc.nnodes,
				Quick: LaunchConfig{KVOffloadingSize: tc.tierGB}}
			launch, err := ResolveLaunch(ResolveLaunchInput{Engine: vLLMEngine{}, Params: params, ModelWeightBytes: tc.weight,
				Resources: ResourceLayers{Deployment: ResourceLayer{MemoryBytes: tc.limitBytes}}})
			if err != nil {
				t.Fatal(err)
			}
			if launch.SkipSleepPrewarm != tc.skip {
				t.Fatalf("skip the prewarm = %v, want %v", launch.SkipSleepPrewarm, tc.skip)
			}
			wire, err := json.Marshal(launch)
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.Contains(string(wire), `"skip_sleep_prewarm":true`); got != tc.skip {
				t.Fatalf("wire carries skip_sleep_prewarm = %v, want %v: %s", got, tc.skip, wire)
			}
			if !tc.skip && strings.Contains(string(wire), "skip_sleep_prewarm") {
				t.Fatalf("a launch that prewarms names the key: %s", wire)
			}
		})
	}
	// Each rank of a multi-node replica holds its own share: 10 GiB of
	// weights over two ranks fit a 6 GiB limit, over one they do not.
	limit := &proto.ContainerResources{MemoryBytes: 6 << 30}
	if skipSleepPrewarm(Params{Sleepable: true, NNodes: 2}, limit, "vllm", 10<<30, 0) {
		t.Fatal("two ranks of 5 GiB each skip the prewarm under 6 GiB")
	}
	if !skipSleepPrewarm(Params{Sleepable: true, NNodes: 1}, limit, "vllm", 10<<30, 0) {
		t.Fatal("one rank of 10 GiB prewarms under 6 GiB")
	}
	if got := L1SleepHostNeedBytes(10<<30, 4<<30, 1<<30, 2); got != 8<<30 {
		t.Fatalf("two ranks need %d, want 8 GiB: half the weights and half the tier, and a whole process each", got)
	}
}
