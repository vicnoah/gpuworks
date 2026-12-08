package deploy

import (
	"os"
	"slices"
	"testing"

	"gopkg.in/yaml.v3"

	enginenames "gpuworks.ai/gpuworks/internal/engines"
	"gpuworks.ai/gpuworks/internal/server/kvbackend"
	"gpuworks.ai/gpuworks/internal/server/messages"
)

// The declarations ADR 0098 starts from, measured on a Hygon K100_AI node
// on 2026-12-02.
var (
	hygonVLLM021 = ImageKVOffload{Image: "gpuworks/gpuworks-runner:dtk26.04-vllm0.21.0-r4", MemoryTier: enginenames.KVTierUnsupported, DiskTier: enginenames.KVTierUnsupported}
	hygonVLLM018 = ImageKVOffload{Image: "gpuworks/gpuworks-runner:dtk26.04-vllm0.18.1-r2", MemoryTier: enginenames.KVTierSupported, DiskTier: enginenames.KVTierUnsupported, NeedsHMAOff: true}
)

func kvImageParams(quick LaunchConfig, image ImageKVOffload) Params {
	p := kvTestParams(quick, "hygon")
	p.ImageKV = image
	return p
}

const (
	diskOn       = true
	hmaOffFlag   = "--disable-hybrid-kv-cache-manager"
	hmaOnFlag    = "--no-disable-hybrid-kv-cache-manager"
	sharedKVPath = "/kv-cache"
)

func TestImageRefusesATierItDeclaresUnsupported(t *testing.T) {
	for _, tc := range []struct {
		name  string
		quick LaunchConfig
		image ImageKVOffload
		tier  string
		key   string
	}{
		{"memory tier on 0.21", LaunchConfig{KVOffloadingSize: 2}, hygonVLLM021, "memory", "kv_offloading_size"},
		{"both tiers on 0.21 name the memory tier", LaunchConfig{KVOffloadingSize: 2, KVDiskOffload: diskOn, SharedKVDir: sharedKVPath}, hygonVLLM021, "memory", "kv_offloading_size"},
		{"disk tier on 0.18.1", LaunchConfig{KVOffloadingSize: 2, KVDiskOffload: diskOn, SharedKVDir: sharedKVPath}, hygonVLLM018, "disk", "kv_disk_offload"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, mode := range []TargetValidationMode{ValidateTargetCapabilities, ValidateAssignedTarget} {
				_, err := resolveKVTest(kvImageParams(tc.quick, tc.image), mode)
				params := wantCode(t, err, messages.ErrorKVOffloadTierUnsupportedByImage)
				if params["image"] != tc.image.Image || params["tier"] != tc.tier || params["key"] != tc.key {
					t.Fatalf("params = %v, want image %s, tier %s, key %s", params, tc.image.Image, tc.tier, tc.key)
				}
			}
		})
	}
}

// A tier stated in the template's own arguments is the same tier: the check
// reads the final command, not the quick parameters alone.
func TestImageTierRefusalReadsTheFinalCommand(t *testing.T) {
	p := kvImageParams(LaunchConfig{}, hygonVLLM021)
	p.TemplateArgs = []string{"--kv-offloading-size", "2"}
	_, err := resolveKVTest(p, ValidateAssignedTarget)
	wantCode(t, err, messages.ErrorKVOffloadTierUnsupportedByImage)

	p.ExtraArgs = []string{"--kv-offloading-size=0"}
	if _, err := resolveKVTest(p, ValidateAssignedTarget); err != nil {
		t.Fatalf("a tier the final command turns off is not in effect: %v", err)
	}
}

func TestImageDeclarationsLeaveOtherLaunchesAlone(t *testing.T) {
	for _, tc := range []struct {
		name  string
		quick LaunchConfig
		image ImageKVOffload
	}{
		{"no KV offload on 0.21", LaunchConfig{}, hygonVLLM021},
		{"memory tier on 0.18.1", LaunchConfig{KVOffloadingSize: 2}, hygonVLLM018},
		{"an image that declares nothing", LaunchConfig{KVOffloadingSize: 2, KVDiskOffload: diskOn, SharedKVDir: sharedKVPath}, ImageKVOffload{Image: "example/custom:1"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := resolveKVTest(kvImageParams(tc.quick, tc.image), ValidateAssignedTarget); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// An external backend replaces the native tiers, so what an image declares
// about them says nothing about it.
func TestImageDeclarationsDoNotJudgeAnExternalBackend(t *testing.T) {
	p := kvTestParams(LaunchConfig{KVOffloadBackend: kvbackend.LMCache}, "nvidia")
	p.ImageKV = ImageKVOffload{Image: "example/vllm:1", MemoryTier: enginenames.KVTierUnsupported, DiskTier: enginenames.KVTierUnsupported, NeedsHMAOff: true}
	launch, err := resolveKVTest(p, ValidateAssignedTarget)
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(launch.Argv, hmaOffFlag) {
		t.Fatalf("argv = %v: the HMA flag belongs to the native tiers only", launch.Argv)
	}
}

// The image runs the memory tier only with the hybrid KV cache manager off,
// so the platform states the flag, and states it in the command the preview
// shows: it is not a hidden change.
func TestImageThatNeedsHMAOffGetsTheFlag(t *testing.T) {
	launch, err := resolveKVTest(kvImageParams(LaunchConfig{KVOffloadingSize: 2}, hygonVLLM018), ValidateAssignedTarget)
	if err != nil {
		t.Fatal(err)
	}
	if count(launch.Argv, hmaOffFlag) != 1 || slices.Contains(launch.Argv, hmaOnFlag) {
		t.Fatalf("argv = %v, want %s once", launch.Argv, hmaOffFlag)
	}

	launch, err = resolveKVTest(kvImageParams(LaunchConfig{}, hygonVLLM018), ValidateAssignedTarget)
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(launch.Argv, hmaOffFlag) {
		t.Fatalf("argv = %v: without KV offload the image needs no flag", launch.Argv)
	}

	p := kvImageParams(LaunchConfig{KVOffloadingSize: 2}, hygonVLLM018)
	p.ExtraArgs = []string{hmaOffFlag}
	launch, err = resolveKVTest(p, ValidateAssignedTarget)
	if err != nil {
		t.Fatal(err)
	}
	if count(launch.Argv, hmaOffFlag) != 1 {
		t.Fatalf("argv = %v: the user's own flag is not repeated", launch.Argv)
	}
}

func TestImageThatNeedsHMAOffRefusesALaunchThatKeepsHMAOn(t *testing.T) {
	p := kvImageParams(LaunchConfig{KVOffloadingSize: 2}, hygonVLLM018)
	p.ExtraArgs = []string{hmaOnFlag}
	_, err := resolveKVTest(p, ValidateAssignedTarget)
	params := wantCode(t, err, messages.ErrorKVOffloadNeedsHMAOff)
	if params["image"] != hygonVLLM018.Image || params["key"] != "kv_offloading_size" || params["source"] != "user" {
		t.Fatalf("params = %v", params)
	}
	p.ExtraArgs, p.TemplateArgs = nil, []string{hmaOnFlag}
	_, err = resolveKVTest(p, ValidateAssignedTarget)
	if params := wantCode(t, err, messages.ErrorKVOffloadNeedsHMAOff); params["source"] != "template" {
		t.Fatalf("a template's flag: params = %v", params)
	}

	p.Quick = LaunchConfig{}
	if _, err := resolveKVTest(p, ValidateAssignedTarget); err != nil {
		t.Fatalf("without KV offload the image runs with HMA on: %v", err)
	}
}

// deepseek-v4-flash's template keeps the hybrid KV cache manager on
// (--no-disable-hybrid-kv-cache-manager): with the memory tier on an image
// that needs it off, the launch cannot start, and the platform does not drop
// the template's flag to make it.
func TestDeepSeekV4FlashTemplateWithTheMemoryTierOnAnHMAOffImage(t *testing.T) {
	raw, err := os.ReadFile("../inferencecatalog/seed/catalog/models/deepseek-ai/deepseek-v4-flash-0731/model.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var model struct {
		Specs []struct {
			Args []string `yaml:"args"`
		} `yaml:"specs"`
	}
	if err := yaml.Unmarshal(raw, &model); err != nil {
		t.Fatal(err)
	}
	var templateArgs []string
	for _, spec := range model.Specs {
		if slices.Contains(spec.Args, hmaOnFlag) {
			templateArgs = spec.Args
			break
		}
	}
	if templateArgs == nil {
		t.Fatalf("no deepseek-v4-flash spec states %s any more", hmaOnFlag)
	}
	// The target vendor is not known yet, as when evaluating without a node:
	// the vendor gate passes it and the image decides.
	p := kvTestParams(LaunchConfig{KVOffloadingSize: 2}, "")
	p.ImageKV = ImageKVOffload{Image: "example/vllm-needs-hma-off:1", NeedsHMAOff: true}
	p.TemplateArgs = templateArgs
	// The spec runs on eight cards with data parallelism of eight.
	p.AssignedGPUs = 8
	_, err = resolveKVTest(p, ValidateTargetCapabilities)
	if params := wantCode(t, err, messages.ErrorKVOffloadNeedsHMAOff); params["source"] != "template" {
		t.Fatalf("params = %v", params)
	}
}

// A PD instance of a model with recurrent layers keeps the hybrid KV cache
// manager on because the platform states it: the refusal says so, since the
// user has no argument to remove.
func TestImageThatNeedsHMAOffNamesThePlatformsPDFlag(t *testing.T) {
	p := kvImageParams(LaunchConfig{KVOffloadingSize: 2}, hygonVLLM018)
	p.PD = &PDLaunch{Mode: "vllm-mooncake", Role: "prefill", RecurrentLayers: true}
	_, err := resolveKVTest(p, ValidateAssignedTarget)
	if params := wantCode(t, err, messages.ErrorKVOffloadNeedsHMAOff); params["source"] != "pd" {
		t.Fatalf("params = %v", params)
	}
}

func count(values []string, want string) int {
	n := 0
	for _, value := range values {
		if value == want {
			n++
		}
	}
	return n
}

// A complete command the deployment states can keep the hybrid KV cache
// manager on too; the refusal names the command, not PD, which this launch
// is not.
func TestImageThatNeedsHMAOffNamesACompleteCommand(t *testing.T) {
	p := kvImageParams(LaunchConfig{}, hygonVLLM018)
	_, err := ResolveLaunch(ResolveLaunchInput{
		Engine: vLLMEngine{}, Params: p, TargetValidation: ValidateAssignedTarget, ModelWeightBytes: 16 << 30,
		ContainerOverrides: ContainerOverrides{CmdDisplay: `vllm serve /model --port 30000 --kv-offloading-size 2 ` + hmaOnFlag},
	})
	if params := wantCode(t, err, messages.ErrorKVOffloadNeedsHMAOff); params["source"] != "command" {
		t.Fatalf("params = %v", params)
	}
}
