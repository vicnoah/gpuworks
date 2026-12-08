package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/api/dto"
	"gpuworks.ai/gpuworks/internal/server/placement"
	"gpuworks.ai/gpuworks/internal/server/store"
)

func installDPTemplate(t *testing.T, r *autoRig, degree int) uint {
	t.Helper()
	model := store.InferenceModel{ModelID: "org/auto", DisplayTitle: "DP recipe", Source: "upstream",
		Specs: []store.InferenceSpecRow{{Name: "dp-recipe", Engine: "vllm", Scenario: "balanced",
			Image: "vllm/vllm-openai:v0.25.1", Quantization: "bf16", WeightBytes: 1 << 30,
			WeightSources: `[{"provider":"huggingface","repo_id":"org/auto","revision":"main"}]`,
			GPUs:          `{"vendor":"nvidia"}`, Args: fmt.Sprintf(`["--data-parallel-size","%d"]`, degree)}}}
	if err := r.st.ReconcileInferenceCatalog([]store.InferenceModel{model}); err != nil {
		t.Fatal(err)
	}
	stored, err := r.st.InferenceModelByModelID(model.ModelID)
	if err != nil {
		t.Fatal(err)
	}
	return stored.ID
}

func TestAutoMultiNodeCountsTemplateDataParallelBeforePickingNodes(t *testing.T) {
	for _, named := range []bool{true, false} {
		t.Run(fmt.Sprintf("named=%v", named), func(t *testing.T) {
			r := newAutoRig(t, 4)
			templateID := installDPTemplate(t, r, 2)
			r.occupy(t, "au-3", 0)
			extra := fmt.Sprintf(`,"template_id":%d`, templateID)
			if named {
				extra += `,"template_spec_name":"dp-recipe"`
			}
			body := r.multiBody("template-dp", extra)
			out := r.mustCreate(t, body)
			if slices.Contains(out.NodeUUIDs, "au-3") {
				t.Fatalf("template DP2 needs two free cards on each node, selected busy node: %v", out.NodeUUIDs)
			}
			if !slices.Equal(out.NodeUUIDs, []string{"au-1", "au-2"}) {
				t.Fatalf("selected %v, want the first two fully free nodes", out.NodeUUIDs)
			}
		})
	}
}

func TestAutomaticSingleNodeUsesEffectiveTemplateDP(t *testing.T) {
	for _, override := range []string{`"quick_params":{"data_parallel_size":1}`, `"quick_params_unset":["data_parallel_size"]`} {
		t.Run(override, func(t *testing.T) {
			r := newAutoRig(t, 1)
			templateID := installDPTemplate(t, r, 4)
			body := fmt.Sprintf(`{"model_id":%d,"engine":"vllm","template_id":%d,"template_spec_name":"dp-recipe","placement_mode":"auto",%s}`, r.modelID, templateID, override)
			rec := r.do(r.session, http.MethodPost, "/api/v1/evaluate", body)
			var preview dto.EvaluateResponse
			if err := json.Unmarshal(rec.Body.Bytes(), &preview); err != nil || rec.Code != http.StatusOK || !preview.OK {
				t.Fatalf("evaluate=%d %s, %v", rec.Code, rec.Body.String(), err)
			}
		})
	}
}

func TestAutoMultiNodeTemplateDPMaySupplyTheNodeRanks(t *testing.T) {
	r := newAutoRig(t, 2)
	templateID := installDPTemplate(t, r, 2)
	// Each node runs one independent TP1 replica. Before resolving the
	// template, TP1 alone cannot be divided over two nodes.
	body := fmt.Sprintf(`{"name":"dp-ranks","model_id":%d,"engine":"vllm","template_id":%d,"nnodes":2,"placement_mode":"auto","placement":{"tp":1,"pp":1}}`, r.modelID, templateID)
	out := r.mustCreate(t, body)
	if !slices.Equal(out.NodeUUIDs, []string{"au-1", "au-2"}) {
		t.Fatalf("TP1 DP2 selected nodes=%v", out.NodeUUIDs)
	}
}

func TestMultiNodeEditDefaultsTPFromRetainedDP(t *testing.T) {
	r := newAutoRig(t, 2)
	body := fmt.Sprintf(`{"name":"retained-dp","model_id":%d,"engine":"vllm","image":"vllm/vllm-openai:v0.25.1","nnodes":2,"node_uuids":["au-1","au-2"],"placement":{"tp":2,"pp":1},"quick_params":{"data_parallel_size":2}}`, r.modelID)
	out := r.mustCreate(t, body)
	rec := r.do(r.session, http.MethodGet, fmt.Sprintf("/api/v1/deployments/%d/draft", out.ID), "")
	var draft dto.DeploymentDraft
	if err := json.Unmarshal(rec.Body.Bytes(), &draft); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("draft=%d %s, %v", rec.Code, rec.Body.String(), err)
	}
	draft.Deployment.QuickParams = nil
	one := 1
	draft.Deployment.Placement = &placement.Document{PP: &one}
	edit := jsonOf(t, dto.DeploymentEditRequest{Deployment: draft.Deployment, BaseRevision: draft.Revision})
	rec = r.do(r.session, http.MethodPut, fmt.Sprintf("/api/v1/deployments/%d?dry_run=1", out.ID), edit)
	if rec.Code != http.StatusOK {
		t.Fatalf("edit=%d %s", rec.Code, rec.Body.String())
	}
	plan := decodePlan(t, rec.Body.String())
	if len(plan.Changes) != 0 {
		t.Fatalf("omitted DP must retain TP2/DP2, changes=%+v", plan.Changes)
	}
}

func TestMultiNodeCreateUsesTheEvaluatedDataParallelOverride(t *testing.T) {
	r := newAutoRig(t, 2)
	templateID := installDPTemplate(t, r, 4)
	body := fmt.Sprintf(`{"name":"dp-override","model_id":%d,"engine":"vllm","template_id":%d,"template_spec_name":"dp-recipe","nnodes":2,"node_uuids":["au-1","au-2"],"placement":{"tp":2,"pp":1},"quick_params":{"data_parallel_size":1}}`, r.modelID, templateID)
	rec := r.do(r.session, http.MethodPost, "/api/v1/evaluate", body)
	var preview dto.EvaluateResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &preview); err != nil || rec.Code != http.StatusOK || !preview.OK {
		t.Fatalf("evaluate=%d %s, %v", rec.Code, rec.Body.String(), err)
	}
	out := r.mustCreate(t, body)
	dep := r.storedDeployment(t, out.ID)
	var quick map[string]any
	if err := json.Unmarshal([]byte(dep.QuickParams), &quick); err != nil || quick["data_parallel_size"] != float64(1) {
		t.Fatalf("stored quick=%s, %v", dep.QuickParams, err)
	}
}

// installPlacedDPTemplate is a template whose tensor-parallel size lives
// where every catalog recipe keeps it, in the placement resolver
// (TP_SIZE 4 on eight cards), while its arguments state only the
// data-parallel degree: two TP4 replicas.
func installPlacedDPTemplate(t *testing.T, r *autoRig, extraArgs ...string) uint {
	t.Helper()
	args, err := json.Marshal(append([]string{"--data-parallel-size", "2"}, extraArgs...))
	if err != nil {
		t.Fatal(err)
	}
	resolver := `{"language":"starlark","resolver":"def resolve(gpu):\n    if gpu.count != 8:\n        return reject(\"this recipe runs on exactly 8 GPUs\")\n    return {\"GPU_COUNT\": 8, \"TP_SIZE\": 4, \"SP_DEGREE\": 1}\n"}`
	model := store.InferenceModel{ModelID: "org/auto", DisplayTitle: "DP recipe", Source: "upstream",
		Specs: []store.InferenceSpecRow{{Name: "dp2-tp4", Engine: "vllm", Scenario: "throughput",
			Image: "vllm/vllm-openai:v0.25.1", Quantization: "bf16", WeightBytes: 1 << 30,
			WeightSources: `[{"provider":"huggingface","repo_id":"org/auto","revision":"main"}]`,
			GPUs:          `{"vendor":"nvidia"}`, Args: string(args), Placement: resolver}}}
	if err := r.st.ReconcileInferenceCatalog([]store.InferenceModel{model}); err != nil {
		t.Fatal(err)
	}
	stored, err := r.st.InferenceModelByModelID(model.ModelID)
	if err != nil {
		t.Fatal(err)
	}
	return stored.ID
}

func eightGPUNode(t *testing.T, r *autoRig, uuid string) {
	t.Helper()
	status := nodeStatusTwoGPUs(uuid, 1)
	status.GPUs = nil
	for index := 0; index < 8; index++ {
		status.GPUs = append(status.GPUs, proto.GPUInfo{Index: index, Name: "NVIDIA H200", Vendor: "nvidia", ArchID: "sm_90", ComputeCapability: "9.0", MemoryTotalBytes: 141 << 30, Healthy: true})
	}
	if err := r.st.UpdateNodeStatus(uuid, status); err != nil {
		t.Fatal(err)
	}
}

// A template that states only --data-parallel-size takes its tensor-parallel
// size from its placement resolver, like every other recipe. The checks made
// before placement must not read the missing TP flag as TP1 and refuse the
// request; the launch gets the resolver's TP4 next to the template's DP2.
func TestTemplateDataParallelTakesTensorParallelFromPlacement(t *testing.T) {
	r := newAutoRig(t, 1)
	eightGPUNode(t, r, "au-1")
	templateID := installPlacedDPTemplate(t, r)
	body := fmt.Sprintf(`{"name":"placed-dp","served_name":"placed-dp","template_id":%d,"template_spec_name":"dp2-tp4","placement_mode":"auto","quick_params":{}}`, templateID)

	rec := r.do(r.session, http.MethodPost, "/api/v1/evaluate", body)
	var preview dto.EvaluateResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &preview); err != nil || rec.Code != http.StatusOK || !preview.OK {
		t.Fatalf("evaluate=%d %s, %v", rec.Code, rec.Body.String(), err)
	}
	command := strings.Join(preview.Argv, " ")
	for _, want := range []string{"--tensor-parallel-size 4", "--data-parallel-size 2"} {
		if !strings.Contains(command, want) {
			t.Fatalf("launch %q lacks %s", command, want)
		}
	}
	r.mustCreate(t, body)
}

// When the recipe does not fit, the answer is the schedule's own reason (the
// eight cards are too small), not a topology error made up by previewing the
// launch on one card at TP1 against the template's --data-parallel-size.
func TestTemplateDataParallelThatDoesNotFitSaysWhy(t *testing.T) {
	r := newAutoRig(t, 1)
	eightGPUNode(t, r, "au-1")
	templateID := installPlacedDPTemplate(t, r)
	for _, table := range []string{"inference_specs", "models"} {
		if err := r.st.DB().Exec("UPDATE "+table+" SET weight_bytes = ?", int64(626)<<30).Error; err != nil {
			t.Fatal(err)
		}
	}
	body := fmt.Sprintf(`{"name":"placed-dp","served_name":"placed-dp","template_id":%d,"template_spec_name":"dp2-tp4","placement_mode":"auto","quick_params":{}}`, templateID)
	rec := r.do(r.session, http.MethodPost, "/api/v1/deployments", body)
	var refusal struct {
		Code   string         `json:"code"`
		Params map[string]any `json:"params"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &refusal); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusBadRequest || refusal.Code != "DEPLOYMENT_NEVER_FITS" {
		t.Fatalf("create = %d %s, want DEPLOYMENT_NEVER_FITS", rec.Code, rec.Body)
	}
	reasonParams, _ := refusal.Params["reason_params"].(map[string]any)
	if refusal.Params["reason"] != "no_fit" || reasonParams["gpus"] != float64(8) {
		t.Fatalf("refusal = %s, want the eight-card set the resolver accepted, refused for memory", rec.Body)
	}
}

// With the routed experts spread over both replicas (vLLM
// --enable-expert-parallel), a replica's four cards hold the non-expert part
// and half of the experts, not the whole 626 GiB checkpoint over TP4: the
// recipe fits eight 141 GiB cards (Amazon Ergo's DP2 x TP4 measured 82.4 GiB
// per card) with no memory contract in the template.
func TestExpertParallelTemplateIsSizedByItsShareOfTheExperts(t *testing.T) {
	r := newAutoRig(t, 1)
	eightGPUNode(t, r, "au-1")
	templateID := installPlacedDPTemplate(t, r, "--enable-expert-parallel")
	for _, table := range []string{"inference_specs", "models"} {
		if err := r.st.DB().Exec("UPDATE "+table+" SET weight_bytes = ?", int64(626)<<30).Error; err != nil {
			t.Fatal(err)
		}
	}
	body := fmt.Sprintf(`{"name":"placed-ep","served_name":"placed-ep","template_id":%d,"template_spec_name":"dp2-tp4","placement_mode":"auto","quick_params":{}}`, templateID)
	rec := r.do(r.session, http.MethodPost, "/api/v1/evaluate", body)
	var preview struct {
		OK        bool `json:"ok"`
		Breakdown struct {
			WeightBytes    int64 `json:"weight_bytes"`
			TensorParallel int   `json:"tensor_parallel"`
		} `json:"breakdown"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &preview); err != nil || rec.Code != http.StatusOK || !preview.OK {
		t.Fatalf("evaluate=%d %s, %v", rec.Code, rec.Body.String(), err)
	}
	perCard := float64(preview.Breakdown.WeightBytes) / float64(max(preview.Breakdown.TensorParallel, 1)) / float64(1<<30)
	if preview.Breakdown.TensorParallel != 4 || perCard < 80 || perCard > 90 {
		t.Fatalf("breakdown = %+v (%.1f GiB per card), want TP4 and about 86 GiB of weights per card", preview.Breakdown, perCard)
	}
	r.mustCreate(t, body)
}
