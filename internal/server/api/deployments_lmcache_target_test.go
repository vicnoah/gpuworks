package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/bus"
	"gpuworks.ai/gpuworks/internal/server/deploy"
	"gpuworks.ai/gpuworks/internal/server/messages"
	"gpuworks.ai/gpuworks/internal/server/store"
	"gpuworks.ai/gpuworks/internal/testenv/memdb"
)

// No Ascend runner image ships lmcache, so an Ascend launch that selected the
// LMCache KV offload backend exited at every start with ModuleNotFoundError
// (GWKS-546). The backend's vendor allow-list now names NVIDIA only: evaluate
// and create refuse the Ascend draft with KV_OFFLOAD_BACKEND_UNSUPPORTED_ON_TARGET
// and persist nothing, the engines dictionary stops offering LMCache for an
// Ascend target, and an NVIDIA draft keeps the backend.
func TestLMCacheOnAscendIsRefusedBeforeDeployment(t *testing.T) {
	st, err := store.Open(memdb.DSN(t, "api_lmcache_ascend_target"), bus.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	model, err := st.UpsertModel(&store.Model{Source: "huggingface", SourceID: "Qwen/Qwen3-4B", Revision: "main", Name: "qwen", WeightBytes: 1 << 30})
	if err != nil {
		t.Fatal(err)
	}
	for uuid, status := range map[string]proto.NodeStatus{
		"node-ascend": {
			Sys:  proto.SysInfo{Hostname: "ascend", OS: "linux", Arch: "arm64", RuntimeDriver: "docker", GPUVendor: "ascend", Framework: "cann", FrameworkVersion: "9.2"},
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
	// What the deploy form sends for the LMCache card: the selector alone.
	body := func(name, node, image string) string {
		return fmt.Sprintf(`{"name":%q,"model_id":%d,"node_uuid":%q,"engine":"vllm","image":%q,"quick_params":{"kv_offload_backend":"lmcache"}}`, name, model.ID, node, image)
	}

	ascend := body("ascend-lmcache", "node-ascend", "gpuworks/gpuworks-runner:cann9.2-910b-vllm0.32.0rc1-r1")
	status, raw := evaluateForFieldErrors(t, h, ascend)
	if status != http.StatusOK || string(raw["ok"]) != "false" {
		t.Fatalf("evaluate Ascend LMCache status=%d ok=%s errors=%s", status, raw["ok"], raw["errors"])
	}
	refused := false
	for _, e := range fieldErrorsOf(t, raw) {
		if e.Code == messages.ErrorKVOffloadBackendUnsupportedOnTarget && e.Params["backend"] == "lmcache" && e.Params["vendor"] == "Ascend" {
			refused = true
		}
	}
	if !refused {
		t.Fatalf("evaluate Ascend LMCache errors = %s, want %s for lmcache on Ascend", raw["errors"], messages.ErrorKVOffloadBackendUnsupportedOnTarget)
	}
	rec := httptest.NewRecorder()
	h.createDeployment(rec, asDeploymentCaller(httptest.NewRequest(http.MethodPost, "/api/v1/deployments", strings.NewReader(ascend))))
	var wire struct {
		Code   string         `json:"code"`
		Params map[string]any `json:"params"`
	}
	if rec.Code != http.StatusBadRequest || json.Unmarshal(rec.Body.Bytes(), &wire) != nil || wire.Code != messages.ErrorKVOffloadBackendUnsupportedOnTarget || wire.Params["backend"] != "lmcache" || wire.Params["vendor"] != "Ascend" {
		t.Fatalf("create Ascend LMCache = %d %s", rec.Code, rec.Body.String())
	}
	if deps, err := st.ListDeployments(); err != nil || len(deps) != 0 {
		t.Fatalf("a refused draft was persisted: %v %v", deps, err)
	}

	offered := func(vendor string) bool {
		t.Helper()
		rec := httptest.NewRecorder()
		h.engines(rec, httptest.NewRequest(http.MethodGet, "/api/v1/engines?target_vendor="+vendor, nil))
		var list struct {
			Items []deploy.Profile `json:"items"`
		}
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &list) != nil {
			t.Fatalf("engines %s = %d %s", vendor, rec.Code, rec.Body.String())
		}
		for _, profile := range list.Items {
			if profile.Name != deploy.EngineVLLM {
				continue
			}
			for _, backend := range profile.KVBackends {
				if backend.ID == "lmcache" {
					return true
				}
			}
			return false
		}
		t.Fatalf("engines %s lists no vLLM profile", vendor)
		return false
	}
	if offered("ascend") {
		t.Fatal("the engines dictionary still offers LMCache for an Ascend target")
	}
	if !offered("nvidia") {
		t.Fatal("the engines dictionary stopped offering LMCache for an NVIDIA target")
	}

	nvidia := body("nvidia-lmcache", "node-nvidia", "example/vllm:test")
	if status, raw := evaluateForFieldErrors(t, h, nvidia); status != http.StatusOK || string(raw["ok"]) != "true" {
		t.Fatalf("evaluate NVIDIA LMCache status=%d errors=%s", status, raw["errors"])
	}
	rec = httptest.NewRecorder()
	h.createDeployment(rec, asDeploymentCaller(httptest.NewRequest(http.MethodPost, "/api/v1/deployments", strings.NewReader(nvidia))))
	if rec.Code != http.StatusCreated {
		t.Fatalf("create NVIDIA LMCache = %d %s", rec.Code, rec.Body.String())
	}
}
