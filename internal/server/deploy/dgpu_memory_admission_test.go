package deploy

import (
	"errors"
	"testing"

	"gpuworks.ai/gpuworks/internal/accelerator"
	"gpuworks.ai/gpuworks/internal/server/messages"
)

func TestImageDGPUMemoryQuotaAdmission(t *testing.T) {
	const ppu = "swr.cn-southwest-2.myhuaweicloud.com/gpuworks/gpuworks-runner:hggc13.0-vllm0.34.0-r1"
	const ascend = "quay.io/gpuworks/gpuworks-runner:cann9.2-910b-vllm0.32.0rc1-r1-arm64"
	for _, tc := range []struct {
		name, vendor, backend, engine, image string
		limit                                int64
		supported                            *bool
		refuse                               bool
	}{
		{"PPU has no declaration", accelerator.VendorPPU, accelerator.BackendPPULogical, EngineVLLM, ppu, 8 << 30, nil, false},
		{"Ascend known", accelerator.VendorAscend, "", EngineVLLM, ascend, 8 << 30, new(false), true},
		{"Ascend declared support", accelerator.VendorAscend, accelerator.BackendAscendLogical, EngineVLLM, ascend, 8 << 30, new(true), false},
		{"no vendor or backend", "", "", EngineVLLM, ascend, 8 << 30, new(false), true},
		{"affected Ascend image on a whole card", accelerator.VendorAscend, "", EngineVLLM, ascend, 0, new(false), false},
		{"other Ascend vLLM release", accelerator.VendorAscend, "", EngineVLLM, "gpuworks/gpuworks-runner:cann9.1-910b-vllm0.26.0rc1-r2", 8 << 30, nil, false},
		{"other PPU vLLM release", accelerator.VendorPPU, "", EngineVLLM, "gpuworks/gpuworks-runner:hggc13.0-vllm0.23.0-r2", 8 << 30, nil, false},
		{"Ascend SGLang", accelerator.VendorAscend, accelerator.BackendAscendLogical, EngineSGLang, "gpuworks/gpuworks-runner:cann9.0-910b-sglang0.5.18-r2", 8 << 30, nil, false},
		{"NVIDIA vLLM", accelerator.VendorNVIDIA, accelerator.BackendNVIDIALogical, EngineVLLM, "gpuworks/gpuworks-runner:cuda13.0-vllm0.34.0-r1", 8 << 30, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			engine, err := SelectEngine(tc.engine)
			if err != nil {
				t.Fatal(err)
			}
			for _, mode := range []TargetValidationMode{ValidateTargetCapabilities, CollectTargetCapabilities, ValidateAssignedTarget} {
				_, err := ResolveLaunch(ResolveLaunchInput{Engine: engine, Image: tc.image, TargetValidation: mode, Params: Params{
					ModelPath: "/model", APIPort: 30000, AssignedGPUs: 1, TensorParallel: 1,
					Vendor: tc.vendor, PartitionBackend: tc.backend, VRAMLimitBytes: tc.limit,
					ImageCapabilities: ImageCapabilities{DGPUSupported: tc.supported, Vendor: accelerator.VendorBrand(tc.vendor)},
				}})
				if !tc.refuse {
					if err != nil {
						t.Fatalf("mode %d refused a supported launch: %v", mode, err)
					}
					continue
				}
				var failure *messages.ProductError
				if !errors.As(err, &failure) || failure.Code() != messages.ErrorDGPUQuotaImageUnsupported || failure.Params()["image"] != tc.image {
					t.Fatalf("mode %d: want a vLLM dGPU memory quota refusal, got %v", mode, err)
				}
			}
		})
	}
}
