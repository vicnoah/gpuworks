package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/messages"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// A user's own image below its driver floor stays deployable with an
// advisory (GWKS-608 decision C). A client that creates without evaluating
// first gets that advisory on the create response's warnings, once, with
// the node's driver and what the image asks for (GWKS-625).
func TestCreateResponseCarriesTheImageDriverAdvisory(t *testing.T) {
	h, st, modelID := driverFloorNodes(t)
	const own = "registry.example/own-cuda13:v1"
	if _, err := st.UpsertImage(&store.Image{Engine: "vllm", EngineVersion: "0.30.0", Framework: "cuda", FrameworkVersion: "13.0", Arch: "multi",
		ImageRef: own, Source: "custom", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	code, resp := createOnTwoCards(t, h, fmt.Sprintf(`{"name":"own","model_id":%d,"engine":"vllm","node_uuid":"one-card","image":%q,"placement":{"tp":1},"quick_params":{}}`, modelID, own))
	if code != http.StatusCreated {
		t.Fatalf("create on the 550 node = %d %s, want it created", code, resp)
	}
	var wire map[string]json.RawMessage
	if err := json.Unmarshal([]byte(resp), &wire); err != nil {
		t.Fatal(err)
	}
	var warnings []map[string]any
	if raw := wire["warnings"]; len(raw) > 0 {
		if err := json.Unmarshal(raw, &warnings); err != nil {
			t.Fatal(err)
		}
	}
	warnings = slices.DeleteFunc(warnings, func(w map[string]any) bool { return w["code"] != messages.WarningImageDriverCompatibility })
	got, err := json.Marshal(warnings)
	if err != nil {
		t.Fatal(err)
	}
	wantJSON(t, string(got), `[{"code":"IMAGE_DRIVER_COMPATIBILITY","params":{"driver":"550.144.03","driver_requirement":"CUDA driver \u003e= 580","framework":"cuda","framework_version":"13.0","level":"warning","reason":"driver is older than the minimum CUDA driver"}}]`)
}
