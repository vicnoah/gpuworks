package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/api/dto"
	"gpuworks.ai/gpuworks/internal/server/bus"
	"gpuworks.ai/gpuworks/internal/server/messages"
	"gpuworks.ai/gpuworks/internal/server/store"
	"gpuworks.ai/gpuworks/internal/testenv/memdb"
)

// A vLLM deployment with CPU weight offload on an Ascend card is refused by
// evaluate and create with ACCELERATOR_FEATURE_UNSUPPORTED naming the
// feature, instead of being placed and failing when vllm-ascend loads the
// weights (GWKS-817). The same draft without the offload is accepted, and so
// is the offload on an NVIDIA card.
func TestCPUWeightOffloadOnAscendIsRefusedBeforePlacement(t *testing.T) {
	st, err := store.Open(memdb.DSN(t, "api_cpu_weight_offload_ascend"), bus.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	model, err := st.UpsertModel(&store.Model{Source: "huggingface", SourceID: "org/qwen", Revision: "main", Name: "Qwen", WeightBytes: 1 << 30})
	if err != nil {
		t.Fatal(err)
	}
	for uuid, status := range map[string]proto.NodeStatus{
		"node-ascend": {
			Sys:  proto.SysInfo{Hostname: "ascend", OS: "linux", Arch: "arm64", RuntimeDriver: "docker", GPUVendor: "ascend", Framework: "cann", FrameworkVersion: "8.0"},
			GPUs: []proto.GPUInfo{{Index: 0, Name: "Ascend 910B4", Vendor: "ascend", ArchID: "910B4", MemoryTotalBytes: 32 << 30, Healthy: true}},
		},
		"node-nvidia": {
			Sys:  proto.SysInfo{Hostname: "nvidia", OS: "linux", Arch: "amd64", RuntimeDriver: "docker", GPUVendor: "nvidia", Framework: "cuda", FrameworkVersion: "12.4"},
			GPUs: []proto.GPUInfo{{Index: 0, Name: "NVIDIA H100", Vendor: "nvidia", ArchID: "sm_90", ComputeCapability: "9.0", MemoryTotalBytes: 80 << 30, Healthy: true}},
		},
	} {
		if _, err := st.RegisterNode(uuid, store.HashToken("t"), uuid); err != nil {
			t.Fatal(err)
		}
		if err := st.UpdateNodeStatus(uuid, status); err != nil {
			t.Fatal(err)
		}
	}
	h := &apiHandlers{d: Deps{Store: st}}
	body := func(name, node, offload string) string {
		return fmt.Sprintf(`{"name":%q,"model_id":%d,"node_uuid":%q,"engine":"vllm","image":"example/vllm:test"%s}`, name, model.ID, node, offload)
	}
	evaluate := func(body string) dto.EvaluateResponse {
		t.Helper()
		rec := httptest.NewRecorder()
		h.evaluate(rec, httptest.NewRequest(http.MethodPost, "/api/v1/evaluate", strings.NewReader(body)))
		var out dto.EvaluateResponse
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &out) != nil {
			t.Fatalf("evaluate: %d %s", rec.Code, rec.Body.String())
		}
		return out
	}
	create := func(body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		h.createDeployment(rec, asDeploymentCaller(httptest.NewRequest(http.MethodPost, "/api/v1/deployments", strings.NewReader(body))))
		return rec
	}
	refused := func(errors []dto.FieldError) bool {
		for _, e := range errors {
			if e.Code == messages.ErrorAcceleratorFeatureUnsupported && e.Params["feature"] == "cpu_weight_offload" && e.Params["vendor"] == "Ascend" {
				return true
			}
		}
		return false
	}

	for _, offload := range []string{
		`,"quick_params":{"cpu_offload_gb":1}`,
		`,"extra_args":"--cpu-offload-gb 1"`,
	} {
		draft := body("ascend-offload", "node-ascend", offload)
		if out := evaluate(draft); out.OK || !refused(out.Errors) {
			t.Fatalf("evaluate %s = ok %v errors %+v, want %s on cpu_weight_offload", offload, out.OK, out.Errors, messages.ErrorAcceleratorFeatureUnsupported)
		}
		rec := create(draft)
		var wire struct {
			Code   string         `json:"code"`
			Params map[string]any `json:"params"`
		}
		if rec.Code != http.StatusBadRequest || json.Unmarshal(rec.Body.Bytes(), &wire) != nil || wire.Code != messages.ErrorAcceleratorFeatureUnsupported || wire.Params["feature"] != "cpu_weight_offload" {
			t.Fatalf("create %s = %d %s", offload, rec.Code, rec.Body.String())
		}
	}
	if deps, err := st.ListDeployments(); err != nil || len(deps) != 0 {
		t.Fatalf("a refused draft was persisted: %v %v", deps, err)
	}

	if out := evaluate(body("ascend-plain", "node-ascend", "")); !out.OK {
		t.Fatalf("Ascend draft without offload = errors %+v", out.Errors)
	}
	nvidia := body("nvidia-offload", "node-nvidia", `,"quick_params":{"cpu_offload_gb":1}`)
	if out := evaluate(nvidia); !out.OK {
		t.Fatalf("NVIDIA draft with offload = errors %+v", out.Errors)
	}
	if rec := create(nvidia); rec.Code != http.StatusCreated {
		t.Fatalf("NVIDIA create with offload = %d %s", rec.Code, rec.Body.String())
	}
}
