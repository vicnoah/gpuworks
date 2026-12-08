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
	"gpuworks.ai/gpuworks/internal/server/deploy"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// hostBackingDeployment is a deployment created on hostBackingFixture's
// node with sleep off, on a host with the memory to spare.
func hostBackingDeployment(t *testing.T, h *apiHandlers, modelID uint) uint {
	t.Helper()
	h.d.MetricsLatest = metricsFor("host-node", 256*hostGiB, 7*hostGiB)
	body := fmt.Sprintf(`{"name":"hy-edit","model_id":%d,"node_uuid":"host-node","engine":"vllm","image":"example/vllm:test","quick_params":{"max_model_len":512}}`, modelID)
	created := httptest.NewRecorder()
	h.createDeployment(created, asDeploymentCaller(httptest.NewRequest(http.MethodPost, "/api/v1/deployments", strings.NewReader(body))))
	var deployment struct {
		ID uint `json:"id"`
	}
	if created.Code != http.StatusCreated || json.Unmarshal(created.Body.Bytes(), &deployment) != nil || deployment.ID == 0 {
		t.Fatalf("create=%d: %s", created.Code, created.Body.String())
	}
	return deployment.ID
}

// An edit that turns sleep on asks the question a create asks: on Hygon the
// sleepable engine keeps host memory behind its share of the card, and a
// host that cannot back it is refused before the edit is saved. Before, the
// edit saved and restarted the deployment, and the engine was killed for
// memory at each start (GWKS-622). The edit and its preview answer the same
// code with the same params as a create.
func TestEditTurningSleepOnRefusesWhatTheHostCannotBack(t *testing.T) {
	h, modelID := hostBackingFixture(t, "hygon", "K100_AI")
	id := hostBackingDeployment(t, h, modelID)
	h.d.MetricsLatest = metricsFor("host-node", 62*hostGiB, 7*hostGiB)
	const wantParams = `{"available_gib":"55.0","need_gib":"65.6","node":"host-node","vendor":"Hygon"}`

	draft, _ := getDraft(t, h, id)
	edit := draft.Deployment
	edit.Sleepable = true
	for _, dryRun := range []bool{true, false} {
		status, body := putEdit(t, h, id, dto.DeploymentEditRequest{Deployment: edit, BaseRevision: draft.Revision}, dryRun)
		var refusal struct {
			Code   string          `json:"code"`
			Params json.RawMessage `json:"params"`
		}
		if err := json.Unmarshal([]byte(body), &refusal); err != nil {
			t.Fatalf("%v: %s", err, body)
		}
		if status != http.StatusConflict || refusal.Code != "SLEEP_HOST_BACKING_INSUFFICIENT" || string(refusal.Params) != wantParams {
			t.Fatalf("edit (dry run %v) = %d %s, want 409 SLEEP_HOST_BACKING_INSUFFICIENT with %s", dryRun, status, body, wantParams)
		}
	}
	if row, _ := h.d.Store.GetDeployment(id); row.Sleepable {
		t.Fatal("a refused edit turned sleep on")
	}
	for _, code := range deploymentEventCodes(t, h.d.Store, id) {
		if code == store.EventDeploymentEdited {
			t.Fatal("a refused edit was recorded")
		}
	}

	// The edit's preview (evaluate with the deployment's id) says the same,
	// on the sleep switch.
	preview, err := json.Marshal(edit)
	if err != nil {
		t.Fatal(err)
	}
	wire := evaluateWire(t, h, fmt.Sprintf(`%s,"deployment_id":%d}`, strings.TrimSuffix(string(preview), "}"), id))
	var fieldErrors []struct {
		Field  string          `json:"field"`
		Code   string          `json:"code"`
		Params json.RawMessage `json:"params"`
	}
	if err := json.Unmarshal(wire["errors"], &fieldErrors); err != nil {
		t.Fatalf("errors = %s: %v", wire["errors"], err)
	}
	if len(fieldErrors) != 1 || fieldErrors[0].Field != "sleepable" || fieldErrors[0].Code != "SLEEP_HOST_BACKING_INSUFFICIENT" || string(fieldErrors[0].Params) != wantParams {
		t.Fatalf("edit preview errors = %s, want one SLEEP_HOST_BACKING_INSUFFICIENT on sleepable with %s", wire["errors"], wantParams)
	}

	// A host with the memory takes the same edit.
	h.d.MetricsLatest = metricsFor("host-node", 256*hostGiB, 7*hostGiB)
	if status, body := putEdit(t, h, id, dto.DeploymentEditRequest{Deployment: edit, BaseRevision: draft.Revision}, false); status != http.StatusOK {
		t.Fatalf("edit on a host with the memory = %d %s", status, body)
	}
	if row, _ := h.d.Store.GetDeployment(id); !row.Sleepable {
		t.Fatal("the edit did not turn sleep on")
	}
}

// A deployment that already sleeps is not asked again by an edit of other
// fields: its own engine holds the host memory the node no longer has.
func TestEditOfASleepableDeploymentIsNotAskedForHostBackingAgain(t *testing.T) {
	h, modelID := hostBackingFixture(t, "hygon", "K100_AI")
	id := hostBackingDeployment(t, h, modelID)
	draft, _ := getDraft(t, h, id)
	edit := draft.Deployment
	edit.Sleepable = true
	if status, body := putEdit(t, h, id, dto.DeploymentEditRequest{Deployment: edit, BaseRevision: draft.Revision}, false); status != http.StatusOK {
		t.Fatalf("turning sleep on = %d %s", status, body)
	}
	h.d.MetricsLatest = metricsFor("host-node", 256*hostGiB, 250*hostGiB)
	draft, _ = getDraft(t, h, id)
	if status, body := putEdit(t, h, id, dto.DeploymentEditRequest{Deployment: withExtra(draft.Deployment, "--custom-flag x"), BaseRevision: draft.Revision}, false); status != http.StatusOK {
		t.Fatalf("edit of a sleepable deployment on its full host = %d %s", status, body)
	}
}

// metricsForNodes answers MetricsLatest for several nodes' host series, each
// with its own total and used bytes.
func metricsForNodes(hosts map[string][2]float64) func(string, map[string]string, int64, ...int64) ([]MetricLatest, error) {
	return func(metric string, matchers map[string]string, sinceMS int64, extra ...int64) ([]MetricLatest, error) {
		host, ok := hosts[matchers["node"]]
		if !ok {
			return nil, nil
		}
		return metricsFor(matchers["node"], host[0], host[1])(metric, matchers, sinceMS, extra...)
	}
}

// addHygonNode registers a second node like hostBackingFixture's.
func addHygonNode(t *testing.T, h *apiHandlers, uuid string) *store.Node {
	t.Helper()
	node, err := h.d.Store.RegisterNode(uuid, store.HashToken("token"), uuid)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.d.Store.UpdateNodeStatus(uuid, proto.NodeStatus{
		Sys:  proto.SysInfo{Hostname: uuid, Arch: "amd64", GPUVendor: "hygon", RuntimeDriver: "docker", MemTotalKB: 62 << 20},
		GPUs: []proto.GPUInfo{{Index: 0, Name: "K100_AI", Vendor: "hygon", ArchID: "K100_AI", MemoryTotalBytes: 64 << 30, Healthy: true}},
	}); err != nil {
		t.Fatal(err)
	}
	return node
}

// sleepableHostBackingDeployment is hostBackingDeployment with sleep on,
// created with the given quick_params on a host with the memory to spare.
func sleepableHostBackingDeployment(t *testing.T, h *apiHandlers, modelID uint, quick string) uint {
	t.Helper()
	h.d.MetricsLatest = metricsFor("host-node", 256*hostGiB, 7*hostGiB)
	body := fmt.Sprintf(`{"name":"hy-sleeping","model_id":%d,"node_uuid":"host-node","engine":"vllm","image":"example/vllm:test","sleepable":true,"quick_params":%s}`, modelID, quick)
	created := httptest.NewRecorder()
	h.createDeployment(created, asDeploymentCaller(httptest.NewRequest(http.MethodPost, "/api/v1/deployments", strings.NewReader(body))))
	var deployment struct {
		ID uint `json:"id"`
	}
	if created.Code != http.StatusCreated || json.Unmarshal(created.Body.Bytes(), &deployment) != nil || deployment.ID == 0 {
		t.Fatalf("create=%d: %s", created.Code, created.Body.String())
	}
	return deployment.ID
}

func wantHostBackingRefusal(t *testing.T, status int, body, node string) {
	t.Helper()
	var refusal struct {
		Code   string         `json:"code"`
		Params map[string]any `json:"params"`
	}
	if err := json.Unmarshal([]byte(body), &refusal); err != nil {
		t.Fatalf("%v: %s", err, body)
	}
	if status != http.StatusConflict || refusal.Code != "SLEEP_HOST_BACKING_INSUFFICIENT" || refusal.Params["node"] != node {
		t.Fatalf("edit = %d %s, want 409 SLEEP_HOST_BACKING_INSUFFICIENT on %s", status, body, node)
	}
}

// A sleepable deployment's own engine holds the host memory of the node it
// runs on, at the share it runs with; nothing else. An edit that moves it to
// another node, or raises its share, starts an engine no memory is held for,
// and is judged as a create is (review of GWKS-622).
func TestEditOfASleepableDeploymentIsJudgedWhenItMovesOrGrows(t *testing.T) {
	t.Run("moved to a node that cannot back it", func(t *testing.T) {
		h, modelID := hostBackingFixture(t, "hygon", "K100_AI")
		addHygonNode(t, h, "host-node-2")
		id := sleepableHostBackingDeployment(t, h, modelID, `{"max_model_len":512}`)
		h.d.MetricsLatest = metricsForNodes(map[string][2]float64{"host-node": {256 * hostGiB, 7 * hostGiB}, "host-node-2": {62 * hostGiB, 7 * hostGiB}})
		draft, _ := getDraft(t, h, id)
		edit := draft.Deployment
		edit.NodeUUID = "host-node-2"
		for _, dryRun := range []bool{true, false} {
			status, body := putEdit(t, h, id, dto.DeploymentEditRequest{Deployment: edit, BaseRevision: draft.Revision}, dryRun)
			wantHostBackingRefusal(t, status, body, "host-node-2")
		}
		// The edit's preview says the same, on the sleep switch.
		preview, err := json.Marshal(edit)
		if err != nil {
			t.Fatal(err)
		}
		wire := evaluateWire(t, h, fmt.Sprintf(`%s,"deployment_id":%d}`, strings.TrimSuffix(string(preview), "}"), id))
		if !strings.Contains(string(wire["errors"]), `"field":"sleepable","code":"SLEEP_HOST_BACKING_INSUFFICIENT"`) {
			t.Fatalf("edit preview errors = %s, want the refusal on sleepable", wire["errors"])
		}
	})
	t.Run("share raised on its node", func(t *testing.T) {
		h, modelID := hostBackingFixture(t, "hygon", "K100_AI")
		id := sleepableHostBackingDeployment(t, h, modelID, `{"max_model_len":512,"gpu_memory_utilization":0.25}`)
		h.d.MetricsLatest = metricsFor("host-node", 62*hostGiB, 7*hostGiB)
		draft, _ := getDraft(t, h, id)
		edit := draft.Deployment
		edit.QuickParams = cloneAnyMap(edit.QuickParams)
		edit.QuickParams["gpu_memory_utilization"] = 0.9
		status, body := putEdit(t, h, id, dto.DeploymentEditRequest{Deployment: edit, BaseRevision: draft.Revision}, false)
		wantHostBackingRefusal(t, status, body, "host-node")
		// The share it already runs with, or a smaller one, is its own.
		edit.QuickParams["gpu_memory_utilization"] = 0.2
		if status, body := putEdit(t, h, id, dto.DeploymentEditRequest{Deployment: edit, BaseRevision: draft.Revision}, false); status != http.StatusOK {
			t.Fatalf("lowering the share = %d %s", status, body)
		}
	})
	t.Run("unchanged node and share", func(t *testing.T) {
		h, modelID := hostBackingFixture(t, "hygon", "K100_AI")
		id := sleepableHostBackingDeployment(t, h, modelID, `{"max_model_len":512}`)
		h.d.MetricsLatest = metricsFor("host-node", 62*hostGiB, 7*hostGiB)
		draft, _ := getDraft(t, h, id)
		if status, body := putEdit(t, h, id, dto.DeploymentEditRequest{Deployment: withRouting(draft.Deployment, deploy.Failover), BaseRevision: draft.Revision}, false); status != http.StatusOK {
			t.Fatalf("an edit that keeps node and share = %d %s", status, body)
		}
	})
}

// A single-node deployment's replicas may run on several nodes; turning
// sleep on restarts each of them where it runs, so every node an instance
// runs on is judged, not only the deployment's primary node (review of
// GWKS-622).
func TestEditTurningSleepOnJudgesEveryNodeItsReplicasRunOn(t *testing.T) {
	h, modelID := hostBackingFixture(t, "hygon", "K100_AI")
	second := addHygonNode(t, h, "host-node-2")
	id := hostBackingDeployment(t, h, modelID)
	if _, err := h.d.Store.CreateInstance(&store.Instance{UUID: "replica-2", DeploymentID: id, NodeID: second.ID, State: proto.InstRunning, APIPort: 31001, GPUIndexes: `[0]`}); err != nil {
		t.Fatal(err)
	}
	h.d.MetricsLatest = metricsForNodes(map[string][2]float64{"host-node": {256 * hostGiB, 7 * hostGiB}, "host-node-2": {62 * hostGiB, 7 * hostGiB}})
	draft, _ := getDraft(t, h, id)
	edit := draft.Deployment
	edit.Sleepable = true
	status, body := putEdit(t, h, id, dto.DeploymentEditRequest{Deployment: edit, BaseRevision: draft.Revision}, true)
	wantHostBackingRefusal(t, status, body, "host-node-2")
}
