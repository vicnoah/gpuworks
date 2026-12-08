package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/api/dto"
	"gpuworks.ai/gpuworks/internal/server/auth"
	"gpuworks.ai/gpuworks/internal/server/bus"
	"gpuworks.ai/gpuworks/internal/server/messages"
	"gpuworks.ai/gpuworks/internal/server/store"
	"gpuworks.ai/gpuworks/internal/testenv/memdb"
)

type parallelSummary struct {
	TP          int `json:"tp"`
	PP          int `json:"pp"`
	Nodes       int `json:"nodes"`
	GPUsPerNode int `json:"gpus_per_node"`
}

type parallelEvaluation struct {
	OK     bool `json:"ok"`
	Errors []struct {
		Field  string         `json:"field"`
		Code   string         `json:"code"`
		Params map[string]any `json:"params"`
	} `json:"errors"`
	Acquisition *struct {
		Nodes []map[string]any `json:"nodes"`

		Components []dto.AcquisitionComponent `json:"components"`
	} `json:"acquisition"`
	FormValues  map[string]any   `json:"form_values"`
	Parallelism *parallelSummary `json:"parallelism"`
	Plan        json.RawMessage  `json:"plan"`
	Warnings    json.RawMessage  `json:"warnings"`
	Argv        []string         `json:"argv"`
}

// newParallelEvaluate is an evaluate handler over two online nodes with two
// GPUs each, the shape the multi-node form starts from.
func newParallelEvaluate(t *testing.T) (func(string) parallelEvaluation, uint) {
	t.Helper()
	evaluate, modelID, _ := newParallelEvaluateWith(t, nil)
	return evaluate, modelID
}

// newParallelEvaluateWith lets a test add dependencies to the handler.
func newParallelEvaluateWith(t *testing.T, extend func(*Deps)) (func(string) parallelEvaluation, uint, *store.Store) {
	t.Helper()
	st, err := store.Open(memdb.DSN(t, ""), bus.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	model, err := st.UpsertModel(&store.Model{Source: "huggingface", SourceID: "org/parallel", Revision: "main", Name: "parallel", WeightBytes: 1 << 30})
	if err != nil {
		t.Fatal(err)
	}
	for i, uuid := range []string{"par-a", "par-b"} {
		launchConfigNode(t, st, uuid)
		if err := st.UpdateNodeStatus(uuid, nodeStatusTwoGPUs(uuid, i)); err != nil {
			t.Fatal(err)
		}
	}
	useDefaultImage(t, "vllm", "example/vllm:test")
	deps := Deps{Store: st}
	if extend != nil {
		extend(&deps)
	}
	h := &apiHandlers{d: deps}
	return func(body string) parallelEvaluation {
		t.Helper()
		rec := httptest.NewRecorder()
		h.evaluate(rec, httptest.NewRequest(http.MethodPost, "/api/v1/evaluate", strings.NewReader(body)))
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d body = %s", rec.Code, rec.Body.String())
		}
		var out parallelEvaluation
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}, model.ID, st
}

func TestEvaluateDefaultsMultiNodeParallelism(t *testing.T) {
	evaluate, modelID := newParallelEvaluate(t)
	out := evaluate(fmt.Sprintf(`{"model_id":%d,"engine":"vllm","nnodes":2,"node_uuids":["par-a","par-b"]}`, modelID))
	if !out.OK || len(out.Errors) != 0 || out.Acquisition == nil {
		t.Fatalf("default parallelism = ok %v errors %+v", out.OK, out.Errors)
	}
	if out.FormValues["tp"] != nil || out.FormValues["pp"] != nil {
		t.Fatalf("form_values = %v", out.FormValues)
	}
	if want := (parallelSummary{TP: 1, PP: 2, Nodes: 2, GPUsPerNode: 1}); out.Parallelism == nil || *out.Parallelism != want {
		t.Fatalf("parallelism = %+v, want %+v", out.Parallelism, want)
	}
	if !strings.Contains(strings.Join(out.Argv, " "), "--pipeline-parallel-size 2") {
		t.Fatalf("argv = %v", out.Argv)
	}
	// A node-list error still stops the preview: acquisition needs the nodes.
	out = evaluate(fmt.Sprintf(`{"model_id":%d,"engine":"vllm","nnodes":2,"node_uuids":["par-a","par-a"],"placement":{"tp":2}}`, modelID))
	if out.OK || len(out.Errors) != 1 || out.Errors[0].Field != "node_uuids" || out.Errors[0].Code != ErrorDistributedDuplicateNode {
		t.Fatalf("duplicate node errors = %+v", out.Errors)
	}
}

func TestMultiNodeRecommendationChangesWithModelSize(t *testing.T) {
	evaluate, smallID, st := newParallelEvaluateWith(t, nil)
	large, err := st.UpsertModel(&store.Model{Source: "huggingface", SourceID: "org/large", Revision: "main", Name: "large", WeightBytes: 170 << 30})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		id    uint
		cards int
	}{{smallID, 1}, {large.ID, 2}} {
		out := evaluate(fmt.Sprintf(`{"model_id":%d,"engine":"vllm","nnodes":2,"node_uuids":["par-a","par-b"]}`, tc.id))
		if !out.OK || out.Parallelism == nil || out.Parallelism.GPUsPerNode != tc.cards {
			t.Fatalf("model %d: want %d GPUs per node, got %+v errors %v", tc.id, tc.cards, out.Parallelism, out.Errors)
		}
	}
}

// A single-node draft states no TP: the summary follows the schedule.
func TestEvaluateSingleNodeParallelismFollowsTheSchedule(t *testing.T) {
	evaluate, modelID := newParallelEvaluate(t)
	out := evaluate(fmt.Sprintf(`{"model_id":%d,"engine":"vllm","node_uuid":"par-a"}`, modelID))
	if want := (parallelSummary{TP: 1, PP: 1, Nodes: 1, GPUsPerNode: 1}); !out.OK || out.Parallelism == nil || *out.Parallelism != want {
		t.Fatalf("single node = ok %v errors %+v parallelism %+v", out.OK, out.Errors, out.Parallelism)
	}
	if _, stated := out.FormValues["tp"]; stated {
		t.Fatalf("a single-node draft keeps TP automatic: %v", out.FormValues)
	}
	out = evaluate(fmt.Sprintf(`{"model_id":%d,"engine":"vllm","node_uuid":"par-a","placement":{"tp":1,"pp":2}}`, modelID))
	if want := (parallelSummary{TP: 1, PP: 2, Nodes: 1, GPUsPerNode: 2}); !out.OK || out.Parallelism == nil || *out.Parallelism != want ||
		!strings.Contains(strings.Join(out.Argv, " "), "--tensor-parallel-size 1 --pipeline-parallel-size 2") {
		t.Fatalf("single node PP 2 = ok %v errors %+v parallelism %+v argv %v", out.OK, out.Errors, out.Parallelism, out.Argv)
	}
}

// TP and PP are the deployment's own degrees; each node runs TP×PP ÷ nodes.
func TestEvaluateGlobalParallelism(t *testing.T) {
	evaluate, modelID := newParallelEvaluate(t)
	body := func(placement string) string {
		return fmt.Sprintf(`{"model_id":%d,"engine":"vllm","nnodes":2,"node_uuids":["par-a","par-b"],"placement":%s}`, modelID, placement)
	}
	argv := func(out parallelEvaluation) string { return strings.Join(out.Argv, " ") }

	// TP 2 spans the nodes, one GPU each.
	out := evaluate(body(`{"tp":2}`))
	if !out.OK || !strings.Contains(argv(out), "--tensor-parallel-size 2") || strings.Contains(argv(out), "--pipeline-parallel-size") {
		t.Fatalf("TP 2 = ok %v errors %+v argv %q", out.OK, out.Errors, argv(out))
	}
	if want := (parallelSummary{TP: 2, PP: 1, Nodes: 2, GPUsPerNode: 1}); out.Parallelism == nil || *out.Parallelism != want {
		t.Fatalf("TP 2 parallelism = %+v", out.Parallelism)
	}
	// TP 2 × PP 2 fills both GPUs of each node.
	out = evaluate(body(`{"tp":2,"pp":2}`))
	if !out.OK || !strings.Contains(argv(out), "--tensor-parallel-size 2 --pipeline-parallel-size 2") {
		t.Fatalf("TP 2 × PP 2 = ok %v errors %+v argv %q plan %s warnings %s", out.OK, out.Errors, argv(out), out.Plan, out.Warnings)
	}
	// TP 8 needs four GPUs per node.
	out = evaluate(body(`{"tp":8}`))
	if out.OK || len(out.Errors) != 1 || out.Errors[0].Field != "placement.tp" || out.Errors[0].Code != ErrorDistributedGPUCount ||
		out.Errors[0].Params["required"] != float64(4) || out.Errors[0].Params["available"] != float64(2) || out.Acquisition == nil {
		t.Fatalf("TP 8 = %+v acquisition %v", out.Errors, out.Acquisition != nil)
	}
	// The degrees the deployer typed stay on the form while they are wrong.
	out = evaluate(body(`{"tp":8,"pp":2}`))
	if out.OK || out.FormValues["tp"] != float64(8) || out.FormValues["pp"] != float64(2) {
		t.Fatalf("TP 8 × PP 2 form_values = %v errors %+v", out.FormValues, out.Errors)
	}
	// Three ranks cannot be shared by two nodes.
	out = evaluate(body(`{"tp":3}`))
	if out.OK || len(out.Errors) != 1 || out.Errors[0].Field != "placement.pp" || out.Errors[0].Code != ErrorDistributedParallelIndivisible ||
		out.Errors[0].Params["tp"] != float64(3) || out.Errors[0].Params["pp"] != float64(1) || out.Errors[0].Params["nodes"] != float64(2) || out.Acquisition == nil {
		t.Fatalf("TP 3 = %+v", out.Errors)
	}
}

// Each node of a multi-node draft reports its own image and weights; the
// node lookup answers per node, as the agent RPC does.
func TestEvaluateReportsAcquisitionPerNode(t *testing.T) {
	var asked []string
	evaluate, modelID, st := newParallelEvaluateWith(t, func(d *Deps) {
		d.ImageExists = func(_ context.Context, ref, nodeUUID string) (bool, error) {
			asked = append(asked, nodeUUID+" "+ref)
			return nodeUUID == "par-a", nil
		}
	})
	a, _ := st.NodeByUUID("par-a")
	if _, err := st.UpsertModelFile(&store.ModelFile{ModelID: modelID, NodeID: a.ID, State: proto.MFPresent, Path: "/models/parallel"}); err != nil {
		t.Fatal(err)
	}
	out := evaluate(fmt.Sprintf(`{"model_id":%d,"engine":"vllm","image":"example/vllm:test","nnodes":2,"node_uuids":["par-a","par-b"],"placement":{"tp":8}}`, modelID))
	// The parallelism does not fit, and the per-node facts still come back.
	if out.OK || out.Acquisition == nil || len(out.Acquisition.Nodes) != 2 {
		t.Fatalf("acquisition = %+v errors %+v", out.Acquisition, out.Errors)
	}
	jsonEqual(t, out.Acquisition.Nodes, `[
		{"node_uuid":"par-a","node_name":"par-a","image_cached":true,"image_plan":"present","weights_present":true,"weights_plan":"present"},
		{"node_uuid":"par-b","node_name":"par-b","image_cached":false,"image_plan":"pull","image_pull_refs":["example/vllm:test"],"image_pull_ranked":true,
		 "weights_present":false,"weights_plan":"copy","weights_copy_from":"par-a"}
	]`)
	if !slices.Contains(asked, "par-b example/vllm:test") {
		t.Fatalf("image lookups = %v", asked)
	}

	// A single named node (a manual placement) is forecast on its own.
	out = evaluate(fmt.Sprintf(`{"model_id":%d,"engine":"vllm","image":"example/vllm:test","node_uuid":"par-b"}`, modelID))
	if out.Acquisition == nil {
		t.Fatal("no acquisition for a single node draft")
	}
	jsonEqual(t, out.Acquisition.Nodes, `[
		{"node_uuid":"par-b","node_name":"par-b","image_cached":false,"image_plan":"pull","image_pull_refs":["example/vllm:test"],"image_pull_ranked":true,
		 "weights_present":false,"weights_plan":"copy","weights_copy_from":"par-a"}
	]`)
}

func TestRouterEvaluateTwoNodeDataParallel(t *testing.T) {
	_, modelID, st := newParallelEvaluateWith(t, nil)
	signer, err := auth.NewTokenSigner("parallel-dp-test-secret", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	token, err := managementSessionTestToken(t, st, signer, auth.Claims{Username: "admin", Role: "admin"})
	if err != nil {
		t.Fatal(err)
	}
	router := Router(Deps{Store: st, Bus: st.Bus, AuthSigner: signer})
	for _, tc := range []struct {
		name, suffix string
		ok           bool
	}{
		{"default DP1", "", false},
		{"quick DP2", `,"quick_params":{"data_parallel_size":2}`, true},
		{"explicit DP2", `,"extra_args":"--data-parallel-size 2"`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := fmt.Sprintf(`{"model_id":%d,"engine":"vllm","nnodes":2,"node_uuids":["par-a","par-b"],"placement":{"tp":1,"pp":1}%s}`, modelID, tc.suffix)
			req := httptest.NewRequest(http.MethodPost, "/api/v1/evaluate", strings.NewReader(body))
			req.Header.Set("Authorization", "Bearer "+token)
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d body = %s", rec.Code, rec.Body.String())
			}
			var out parallelEvaluation
			if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
				t.Fatal(err)
			}
			if out.OK != tc.ok {
				t.Fatalf("ok = %v, want %v; errors = %+v", out.OK, tc.ok, out.Errors)
			}
			if !tc.ok {
				if len(out.Errors) != 1 || out.Errors[0].Code != ErrorDistributedParallelIndivisible {
					t.Fatalf("DP1 should not split one rank: %+v", out.Errors)
				}
				return
			}
			if len(out.Errors) != 0 || out.Parallelism == nil || out.Parallelism.GPUsPerNode != 1 {
				t.Fatalf("DP2 parallelism = %+v, errors = %+v", out.Parallelism, out.Errors)
			}
			if !strings.Contains(strings.Join(out.Argv, " "), "--data-parallel-size 2") {
				t.Fatalf("DP2 command = %q", out.Argv)
			}
		})
	}
}

// A follower with three occupied GPUs is the limiting node. If its last free
// cards disappear, fixed creation may still queue where a recommendation fails.
func TestDistributedRecommendationAndFixedCreateUnderContention(t *testing.T) {
	evaluate, modelID, st := newParallelEvaluateWith(t, nil)
	for i, uuid := range []string{"par-a", "par-b"} {
		status := nodeStatusTwoGPUs(uuid, i)
		card := status.GPUs[0]
		for index := 2; index < 8; index++ {
			card.Index = index
			status.GPUs = append(status.GPUs, card)
		}
		if err := st.UpdateNodeStatus(uuid, status); err != nil {
			t.Fatal(err)
		}
	}
	n, err := st.NodeByUUID("par-b")
	if err != nil {
		t.Fatal(err)
	}
	holder, err := createDeployment(st, &store.Deployment{Name: "holder", ModelID: modelID, NodeID: n.ID, Engine: "vllm", State: store.DeployActive, Replicas: 1})
	if err != nil {
		t.Fatal(err)
	}
	occupy := func(id, indexes string) {
		_, err := st.CreateInstance(&store.Instance{UUID: id, DeploymentID: holder.ID, NodeID: n.ID, State: proto.InstRunning, GPUIndexes: indexes, NNodes: 1})
		if err != nil {
			t.Fatal(err)
		}
	}
	occupy("first", "[0,1,2]")
	body := func(name, placement string) string {
		return fmt.Sprintf(`{"model_id":%d,"name":%q,"served_name":%q,"engine":"vllm","image":"example/vllm:test","nnodes":2,"node_uuids":["par-a","par-b"]%s}`, modelID, name, name, placement)
	}
	auto := evaluate(body("automatic", ""))
	if !auto.OK || auto.Parallelism == nil || auto.Parallelism.GPUsPerNode != 1 {
		t.Fatalf("automatic: %+v", auto)
	}
	// Direct API creation may omit both fields, without a prior UI submit.
	create := func(body string) *httptest.ResponseRecorder {
		h := apiHandlers{d: Deps{Store: st}}
		w := httptest.NewRecorder()
		h.createDeployment(w, asDeploymentCaller(httptest.NewRequest(http.MethodPost, "/api/v1/deployments", strings.NewReader(body))))
		return w
	}
	checkCreated := func(w *httptest.ResponseRecorder, tp, pp int) {
		t.Helper()
		var dep struct{ ID uint }
		if w.Code != http.StatusCreated || json.Unmarshal(w.Body.Bytes(), &dep) != nil {
			t.Fatalf("create %d: %s", w.Code, w.Body.String())
		}
		row, err := st.GetDeployment(dep.ID)
		if err != nil {
			t.Fatal(err)
		}
		var degrees struct{ TP, PP int }
		if err := json.Unmarshal([]byte(row.Placement), &degrees); err != nil || degrees.TP != tp || degrees.PP != pp {
			t.Fatalf("stored placement %s: %v", row.Placement, err)
		}
	}
	checkCreated(create(body("automatic", "")), auto.Parallelism.TP, auto.Parallelism.PP)
	occupy("rest", "[3,4,5,6,7]")
	if out := evaluate(body("no-room", "")); out.OK || out.Parallelism != nil || len(out.Errors) == 0 {
		t.Fatalf("busy follower: %+v", out)
	}
	if w := create(body("no-room", "")); w.Code == http.StatusCreated {
		t.Fatal("unavailable automatic placement created")
	}
	checkCreated(create(body("wait", `,"placement":{"tp":1,"pp":2}`)), 1, 2)
}

// Evaluate recommends a template's layout as it previews any draft. Create
// recommends before its preflight, so a create refused there registers no
// artifact row.
func TestDistributedTemplateRecommendationRegistersNothingOnRefusedCreate(t *testing.T) {
	register := func(st *store.Store) uint {
		t.Helper()
		template := imageSourcesFixture()
		if err := st.ReconcileInferenceCatalog([]store.InferenceModel{template}); err != nil {
			t.Fatal(err)
		}
		row, err := st.InferenceModelByModelID(template.ModelID)
		if err != nil {
			t.Fatal(err)
		}
		return row.ID
	}
	body := func(id uint, placement string) string {
		return fmt.Sprintf(`{"template_id":%d,"name":"tmpl","served_name":"tmpl","template_spec_name":"fp8-balanced","template_spec_source":"upstream","engine":"vllm","nnodes":2,"node_uuids":["par-a","par-b"],"placement":{%s}}`, id, placement)
	}
	t.Run("evaluate", func(t *testing.T) {
		evaluate, _, st := newParallelEvaluateWith(t, nil)
		if result := evaluate(body(register(st), "")); !result.OK || result.Parallelism == nil {
			t.Fatalf("template preview: errors=%v plan=%s", result.Errors, result.Plan)
		}
	})
	t.Run("refused create", func(t *testing.T) {
		evaluate, heldModel, st := newParallelEvaluateWith(t, nil)
		id := register(st)
		n, err := st.NodeByUUID("par-b")
		if err != nil {
			t.Fatal(err)
		}
		holder, err := createDeployment(st, &store.Deployment{Name: "holder", ModelID: heldModel, NodeID: n.ID, Engine: "vllm", State: store.DeployActive, Replicas: 1})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.CreateInstance(&store.Instance{UUID: "held", DeploymentID: holder.ID, NodeID: n.ID, State: proto.InstRunning, GPUIndexes: "[0,1]", NNodes: 1}); err != nil {
			t.Fatal(err)
		}
		h := apiHandlers{d: Deps{Store: st}}
		w := httptest.NewRecorder()
		h.createDeployment(w, asDeploymentCaller(httptest.NewRequest(http.MethodPost, "/api/v1/deployments", strings.NewReader(body(id, "")))))
		if code, _ := errorBody(t, w.Body.String()); w.Code != http.StatusBadRequest || code != "DISTRIBUTED_PARALLELISM_UNAVAILABLE" {
			t.Fatalf("create on a busy follower: %d %s", w.Code, w.Body.String())
		}
		if models, err := st.ListModels("Acme/Sources-FP8"); err != nil || len(models) != 0 {
			t.Fatalf("refused create registered artifacts: %v, %v", models, err)
		}
		// The refusal names the rank and the scheduler's reason, beside the
		// degree left blank.
		for placement, field := range map[string]string{"": "placement.tp", `"tp":1`: "placement.pp"} {
			out := evaluate(body(id, placement))
			if len(out.Errors) != 1 || out.Errors[0].Field != field || out.Errors[0].Code != messages.ErrorDistributedParallelismUnavailable ||
				out.Errors[0].Params["node"] != "par-b" || out.Errors[0].Params["reason"] != "no_free_gpu" {
				t.Fatalf("placement {%s}: errors=%+v", placement, out.Errors)
			}
		}
		// A reason with params of its own carries them apart from node and
		// reason: one card left on par-b is short of a TP4 layout's two.
		if err := st.DB().Model(&store.Instance{}).Where("uuid = ?", "held").Select("GPUIndexes").Updates(store.Instance{GPUIndexes: "[0]"}).Error; err != nil {
			t.Fatal(err)
		}
		out := evaluate(body(id, `"tp":4`))
		if len(out.Errors) != 1 || out.Errors[0].Field != "placement.pp" || out.Errors[0].Params["reason"] != "insufficient_empty_gpus" {
			t.Fatalf("one free card: errors=%+v", out.Errors)
		}
		if shortfall, _ := out.Errors[0].Params["reason_params"].(map[string]any); shortfall["gpus"] != float64(2) || shortfall["available"] != float64(1) {
			t.Fatalf("one free card: reason params %+v", out.Errors[0].Params)
		}
	})
}

// Weights of unknown size cannot be planned: the draft keeps the node-derived
// default and stays creatable, as it was before recommendations.
func TestDistributedRecommendationKeepsNodeDefaultForUnsizedWeights(t *testing.T) {
	evaluate, _, st := newParallelEvaluateWith(t, nil)
	model, err := st.UpsertModel(&store.Model{Source: "huggingface", SourceID: "org/unsized", Revision: "main", Name: "unsized"})
	if err != nil {
		t.Fatal(err)
	}
	body := fmt.Sprintf(`{"model_id":%d,"name":"unsized","served_name":"unsized","engine":"vllm","image":"example/vllm:test","nnodes":2,"node_uuids":["par-a","par-b"]}`, model.ID)
	if out := evaluate(body); out.Parallelism == nil || out.Parallelism.TP != 2 || out.Parallelism.PP != 2 || out.FormValues["tp"] != nil || len(out.Errors) != 0 {
		t.Fatalf("unsized weights: parallelism=%+v form=%v errors=%+v", out.Parallelism, out.FormValues, out.Errors)
	}
	h := apiHandlers{d: Deps{Store: st}}
	w := httptest.NewRecorder()
	h.createDeployment(w, asDeploymentCaller(httptest.NewRequest(http.MethodPost, "/api/v1/deployments", strings.NewReader(body))))
	if w.Code != http.StatusCreated {
		t.Fatalf("create %d: %s", w.Code, w.Body.String())
	}
}

// A hand-written command is held to a layout by the launch check every layout
// gets, as on a single node: the recommendation is a layout that check
// accepts, and when it accepts none the draft keeps the node default and is
// refused as that layout stated in full is.
func TestDistributedRecommendationFollowsManualCommandCheck(t *testing.T) {
	evaluate, modelID, st := newParallelEvaluateWith(t, nil)
	body := func(command, placement string) string {
		return fmt.Sprintf(`{"name":"verify-command","model_id":%d,"engine":"vllm","nnodes":2,"node_uuids":["par-a","par-b"]%s%s}`, modelID, placement, manualOverrides(t, command+" --node-rank ${GPUWORKS_NODE_RANK}"))
	}
	for _, tc := range []struct {
		name, command string
		tp, pp        int
	}{
		{"stated PP", "exec vllm serve /model --pipeline-parallel-size 2", 1, 2},
		{"smaller layouts are short of the stated TP", "exec vllm serve /model --tensor-parallel-size 4", 2, 2},
		{"opaque wrapper", "exec custom-launcher --pp-size 2", 1, 2},
	} {
		if out := evaluate(body(tc.command, "")); !out.OK || out.Parallelism == nil || out.Parallelism.TP != tc.tp || out.Parallelism.PP != tc.pp {
			t.Errorf("%s: want TP%d PP%d, got %+v errors=%+v", tc.name, tc.tp, tc.pp, out.Parallelism, out.Errors)
		}
	}
	// No layout of two two-card nodes runs TP8.
	const command = "exec vllm serve /model --tensor-parallel-size 8"
	blank, fixed := evaluate(body(command, "")), evaluate(body(command, `,"placement":{"tp":2,"pp":2}`))
	if blank.OK || fixed.OK || len(blank.Errors) == 0 || fmt.Sprint(blank.Errors) != fmt.Sprint(fixed.Errors) {
		t.Fatalf("blank errors %+v, fixed errors %+v", blank.Errors, fixed.Errors)
	}
	h := apiHandlers{d: Deps{Store: st}}
	created := func(placement string) string {
		rec := httptest.NewRecorder()
		h.createDeployment(rec, asDeploymentCaller(httptest.NewRequest(http.MethodPost, "/api/v1/deployments", strings.NewReader(body(command, placement)))))
		code, _ := errorBody(t, rec.Body.String())
		return fmt.Sprint(rec.Code, " ", code)
	}
	if blankCreate, fixedCreate := created(""), created(`,"placement":{"tp":2,"pp":2}`); blankCreate != fixedCreate || !strings.HasPrefix(blankCreate, "400") {
		t.Fatalf("create blank %s, fixed %s", blankCreate, fixedCreate)
	}
}

// A degree below one is answered on its own field, never read as unset and
// replaced by the recommendation a blank one gets (GWKS-582/589); a fraction
// is refused when the body is decoded, by the same path.
func TestDistributedEvaluationRefusesAnUnusableDegreeByItsPath(t *testing.T) {
	st, err := store.Open(memdb.DSN(t, ""), bus.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	model, err := st.UpsertModel(&store.Model{Source: "huggingface", SourceID: "org/parallel", Revision: "main", Name: "parallel", WeightBytes: 1 << 30})
	if err != nil {
		t.Fatal(err)
	}
	for i, uuid := range []string{"par-a", "par-b"} {
		launchConfigNode(t, st, uuid)
		if err := st.UpdateNodeStatus(uuid, nodeStatusTwoGPUs(uuid, i)); err != nil {
			t.Fatal(err)
		}
	}
	useDefaultImage(t, "vllm", "example/vllm:test")
	h := &apiHandlers{d: Deps{Store: st}}
	for _, tc := range []struct {
		placement, code, field string
		status                 int
	}{
		{`{"tp":1,"pp":-1}`, ErrorPlacementNumberInvalid, "placement.pp", http.StatusOK},
		{`{"tp":0,"pp":2}`, ErrorPlacementNumberInvalid, "placement.tp", http.StatusOK},
		{`{"pp":1.5}`, ErrorRequestFieldType, "placement.pp", http.StatusBadRequest},
	} {
		rec := httptest.NewRecorder()
		h.evaluate(rec, httptest.NewRequest(http.MethodPost, "/api/v1/evaluate", strings.NewReader(fmt.Sprintf(`{"model_id":%d,"engine":"vllm","nnodes":2,"node_uuids":["par-a","par-b"],"placement":%s}`, model.ID, tc.placement))))
		if rec.Code != tc.status {
			t.Fatalf("%s: status %d %s, want %d", tc.placement, rec.Code, rec.Body, tc.status)
		}
		var out struct {
			OK     bool `json:"ok"`
			Code   string
			Params map[string]any
			Errors []struct {
				Field, Code string
			}
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		if tc.status != http.StatusOK {
			if out.Code != tc.code || out.Params["field"] != tc.field {
				t.Errorf("%s: %s, want %s on %s", tc.placement, rec.Body, tc.code, tc.field)
			}
			continue
		}
		if out.OK || len(out.Errors) == 0 || out.Errors[0].Code != tc.code || out.Errors[0].Field != tc.field {
			t.Errorf("%s: %s, want %s on %s", tc.placement, rec.Body, tc.code, tc.field)
		}
	}
}

// Nodes whose card count is not a power of two keep the layouts they had
// before recommendations: the node-derived default and a stated TP's layout
// on every card. Both are created as recommended.
func TestDistributedRecommendationReachesWholeThreeCardNodes(t *testing.T) {
	evaluate, smallID, st := newParallelEvaluateWith(t, nil)
	for i, uuid := range []string{"par-a", "par-b"} {
		status := nodeStatusTwoGPUs(uuid, i)
		card := status.GPUs[0]
		card.Index = 2
		status.GPUs = append(status.GPUs, card)
		if err := st.UpdateNodeStatus(uuid, status); err != nil {
			t.Fatal(err)
		}
	}
	large, err := st.UpsertModel(&store.Model{Source: "huggingface", SourceID: "org/three-card", Revision: "main", Name: "three-card", WeightBytes: 330 << 30})
	if err != nil {
		t.Fatal(err)
	}
	h := apiHandlers{d: Deps{Store: st}}
	for _, tc := range []struct {
		name, placement string
		model           uint
		tp, pp          int
	}{
		{"node default", "", large.ID, 3, 2},
		{"stated TP", `,"placement":{"tp":6}`, smallID, 6, 1},
	} {
		body := fmt.Sprintf(`{"model_id":%d,"name":%q,"served_name":%q,"engine":"vllm","image":"example/vllm:test","nnodes":2,"node_uuids":["par-a","par-b"]%s}`, tc.model, tc.name, tc.name, tc.placement)
		out := evaluate(body)
		if !out.OK || out.Parallelism == nil || out.Parallelism.TP != tc.tp || out.Parallelism.PP != tc.pp || out.Parallelism.GPUsPerNode != 3 {
			t.Fatalf("%s: want TP%d PP%d on 3 cards per node, got %+v errors=%+v", tc.name, tc.tp, tc.pp, out.Parallelism, out.Errors)
		}
		w := httptest.NewRecorder()
		h.createDeployment(w, asDeploymentCaller(httptest.NewRequest(http.MethodPost, "/api/v1/deployments", strings.NewReader(body))))
		var dep struct{ ID uint }
		if w.Code != http.StatusCreated || json.Unmarshal(w.Body.Bytes(), &dep) != nil {
			t.Fatalf("%s: create %d: %s", tc.name, w.Code, w.Body.String())
		}
		row, err := st.GetDeployment(dep.ID)
		if err != nil {
			t.Fatal(err)
		}
		var degrees struct{ TP, PP int }
		if err := json.Unmarshal([]byte(row.Placement), &degrees); err != nil || degrees.TP != tc.tp || degrees.PP != tc.pp {
			t.Fatalf("%s: stored placement %s: %v", tc.name, row.Placement, err)
		}
	}
}

// A create whose request is cancelled while its layout is being recommended
// is not a wrong request.
func TestDistributedRecommendationCreateCancelledIsNotInvalid(t *testing.T) {
	_, modelID, st := newParallelEvaluateWith(t, nil)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	body := fmt.Sprintf(`{"model_id":%d,"name":"cancelled","served_name":"cancelled","engine":"vllm","image":"example/vllm:test","nnodes":2,"node_uuids":["par-a","par-b"]}`, modelID)
	h := apiHandlers{d: Deps{Store: st}}
	w := httptest.NewRecorder()
	h.createDeployment(w, asDeploymentCaller(httptest.NewRequest(http.MethodPost, "/api/v1/deployments", strings.NewReader(body)).WithContext(ctx)))
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("cancelled create: %d %s", w.Code, w.Body.String())
	}
	if deps, err := st.ListDeployments(); err != nil || len(deps) != 0 {
		t.Fatalf("cancelled create stored %v, %v", deps, err)
	}
}

// The search keeps only the last candidate's error. A scheduler refusal seen
// earlier still outranks the launch check the last candidate failed: the
// draft is refused for the cards, not given the node default.
func TestDistributedRecommendationReportsRefusalOverLaterLaunchCheck(t *testing.T) {
	evaluate, _, st := newParallelEvaluateWith(t, nil)
	large, err := st.UpsertModel(&store.Model{Source: "huggingface", SourceID: "org/large", Revision: "main", Name: "large", WeightBytes: 170 << 30})
	if err != nil {
		t.Fatal(err)
	}
	// The command's TP1 x PP2 is refused for memory; every larger layout,
	// the last candidate TP1 x PP4 included, fails the command's degrees.
	command := "exec vllm serve /model --tensor-parallel-size 1 --pipeline-parallel-size 2 --node-rank ${GPUWORKS_NODE_RANK}"
	out := evaluate(fmt.Sprintf(`{"name":"large","model_id":%d,"engine":"vllm","nnodes":2,"node_uuids":["par-a","par-b"]%s}`, large.ID, manualOverrides(t, command)))
	if out.OK || len(out.Errors) != 1 || out.Errors[0].Field != "placement.tp" || out.Errors[0].Code != messages.ErrorDistributedParallelismUnavailable {
		t.Fatalf("errors=%+v parallelism=%+v", out.Errors, out.Parallelism)
	}
	if reason, _ := out.Errors[0].Params["reason"].(string); reason == "" || reason == messages.RecommendationReasonNoLayout {
		t.Fatalf("want a scheduler reason, got %+v", out.Errors[0].Params)
	}
}

// A draft with both a parallelism error and a rank network error reports the
// parallelism first, as the same draft with both degrees stated does.
func TestDistributedRecommendationReportsParallelismBeforeNetwork(t *testing.T) {
	evaluate, modelID := newParallelEvaluate(t)
	body := func(placement string) string {
		return fmt.Sprintf(`{"model_id":%d,"engine":"vllm","nnodes":2,"node_uuids":["par-a","par-b"],"master_addr":"not a host:1:2","placement":%s}`, modelID, placement)
	}
	blank, fixed := evaluate(body(`{"tp":3}`)), evaluate(body(`{"tp":3,"pp":1}`))
	if len(fixed.Errors) == 0 || fixed.Errors[0].Code != messages.ErrorDistributedParallelIndivisible || fmt.Sprint(blank.Errors) != fmt.Sprint(fixed.Errors) {
		t.Fatalf("TP only %+v, both stated %+v", blank.Errors, fixed.Errors)
	}
}

// An image a node cannot run is the image check's to report: the
// recommendation keeps the node default instead of refusing on the TP field.
func TestDistributedRecommendationLeavesIncompatibleImageToItsCheck(t *testing.T) {
	const image = "catalog/platform:v1"
	evaluate, _, st := newParallelEvaluateWith(t, nil)
	template := imageSourcesFixture()
	template.Specs[0].Image, template.Specs[0].ImageSources = image, ""
	if err := st.ReconcileInferenceCatalog([]store.InferenceModel{template}); err != nil {
		t.Fatal(err)
	}
	row, err := st.InferenceModelByModelID(template.ModelID)
	if err != nil {
		t.Fatal(err)
	}
	for _, uuid := range []string{"par-a", "par-b"} {
		node, err := st.NodeByUUID(uuid)
		if err != nil {
			t.Fatal(err)
		}
		if err := st.DB().Model(node).Updates(map[string]any{"arch": "amd64", "os": "linux"}).Error; err != nil {
			t.Fatal(err)
		}
	}
	if _, err := st.UpsertImage(&store.Image{Engine: "vllm", Framework: "cuda", Arch: "arm64", ImageRef: image, Source: "custom", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	body := fmt.Sprintf(`{"template_id":%d,"name":"arm","served_name":"arm","template_spec_name":"fp8-balanced","template_spec_source":"upstream","engine":"vllm","nnodes":2,"node_uuids":["par-a","par-b"]}`, row.ID)
	out := evaluate(body)
	for _, e := range out.Errors {
		if e.Code == messages.ErrorDistributedParallelismUnavailable {
			t.Fatalf("image reported as a parallelism error: %+v", out.Errors)
		}
	}
	if out.OK || out.Parallelism == nil {
		t.Fatalf("incompatible image preview: ok=%v parallelism=%+v errors=%+v", out.OK, out.Parallelism, out.Errors)
	}
	h := apiHandlers{d: Deps{Store: st}}
	w := httptest.NewRecorder()
	h.createDeployment(w, asDeploymentCaller(httptest.NewRequest(http.MethodPost, "/api/v1/deployments", strings.NewReader(body))))
	if code, _ := errorBody(t, w.Body.String()); w.Code != http.StatusBadRequest || code != messages.WarningImageOverrideIncompatible {
		t.Fatalf("create %d: %s", w.Code, w.Body.String())
	}
}
