package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/bus"
	"gpuworks.ai/gpuworks/internal/server/planning"
	"gpuworks.ai/gpuworks/internal/server/store"
	"gpuworks.ai/gpuworks/internal/testenv/memdb"
)

// schedulingFixture is two nodes and, on node "drain-a", a replica of each
// kind a drain treats differently: a pool replica, one of a deployment pinned
// to the node, and the follower rank of a multi-node replica whose leader runs
// on "drain-b".
func schedulingFixture(t *testing.T) (*apiHandlers, *store.Store, map[string]*store.Deployment) {
	t.Helper()
	st, err := store.Open(memdb.DSN(t, ""), bus.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	model, err := st.UpsertModel(&store.Model{Source: "huggingface", SourceID: "org/drain", Revision: "main", Name: "drain"})
	if err != nil {
		t.Fatal(err)
	}
	nodes := map[string]*store.Node{}
	for _, uuid := range []string{"drain-a", "drain-b"} {
		node, err := st.RegisterNode(uuid, store.HashToken(uuid), uuid)
		if err != nil {
			t.Fatal(err)
		}
		nodes[uuid] = node
	}
	a, b := nodes["drain-a"], nodes["drain-b"]
	deps := map[string]*store.Deployment{}
	create := func(name string, d store.Deployment, reqs map[string][]string) *store.Deployment {
		d.Name, d.ModelID, d.Engine, d.State = name, model.ID, "vllm", store.DeployActive
		dep, err := createDeploymentWithRequirements(st, &d, reqs)
		if err != nil {
			t.Fatal(err)
		}
		deps[name] = dep
		return dep
	}
	instance := func(uuid string, dep *store.Deployment, node *store.Node, extra store.Instance) {
		extra.UUID, extra.DeploymentID, extra.NodeID = uuid, dep.ID, node.ID
		if extra.State == "" {
			extra.State = proto.InstRunning
		}
		if _, err := st.CreateInstance(&extra); err != nil {
			t.Fatal(err)
		}
	}
	pool := create("pool", store.Deployment{NodeID: a.ID, Replicas: 1, Placement: `{"tp":1}`}, nil)
	instance("pool-1", pool, a, store.Instance{})
	pinned := create("pinned", store.Deployment{NodeID: a.ID, Replicas: 1, Placement: `{"tp":1}`}, map[string][]string{"gpuworks.ai/node": {"drain-a"}})
	instance("pinned-1", pinned, a, store.Instance{})
	nodeIDs, _ := json.Marshal([]uint{b.ID, a.ID})
	multi := create("multi", store.Deployment{NodeID: b.ID, NodeIDs: string(nodeIDs), NNodes: 2, Replicas: 1, DistGroup: "g-multi"}, nil)
	instance("multi-leader", multi, b, store.Instance{NNodes: 2, DistGroup: "g-multi", DistAttempt: 1,
		ScheduleExpl: planning.NewScheduleRecord(planning.LaunchPlan{}, false, nil, &planning.UnitRecord{Followers: "drain-a[]"}).Encode()})
	instance("multi-follower", multi, a, store.Instance{NNodes: 2, NodeRank: 1, Headless: true, DistGroup: "g-multi", DistAttempt: 1})
	instance("pool-old", pool, a, store.Instance{State: proto.InstStopped})
	return &apiHandlers{d: Deps{Store: st}}, st, deps
}

func callNode(t *testing.T, handler http.HandlerFunc, method, uuid, path, body string) (int, string) {
	t.Helper()
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("uuid", uuid)
	req := httptest.NewRequest(method, "/api/v1/nodes/"+uuid+path, strings.NewReader(body))
	req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))
	rec := httptest.NewRecorder()
	handler(rec, req)
	return rec.Code, rec.Body.String()
}

// A node is cordoned, drained and made schedulable again by name; the node
// reads back its state, and anything else is refused.
func TestSetNodeSchedulingWire(t *testing.T) {
	h, st, _ := schedulingFixture(t)
	for _, want := range []string{"cordoned", "draining", "schedulable"} {
		status, body := callNode(t, h.setNodeScheduling, http.MethodPut, "drain-a", "/scheduling", `{"scheduling":"`+want+`"}`)
		if status != http.StatusOK || !strings.Contains(body, `"uuid":"drain-a","scheduling":"`+want+`"`) {
			t.Fatalf("%s = %d %s", want, status, body)
		}
	}
	if node, _ := st.NodeByUUID("drain-a"); node.Scheduling != store.NodeSchedulable {
		t.Fatalf("stored %q after schedulable", node.Scheduling)
	}
	for name, c := range map[string]struct {
		body   string
		status int
		want   string
	}{
		"an unknown state":      {`{"scheduling":"paused"}`, http.StatusBadRequest, ErrorFieldInvalid},
		"the stored zero value": {`{"scheduling":""}`, http.StatusBadRequest, ErrorFieldInvalid},
		"an unknown field":      {`{"scheduling":"cordoned","force":true}`, http.StatusBadRequest, `"code":"REQUEST_FIELD_UNKNOWN","error":"request body field force is not part of this request","params":{"accepted":["scheduling"],"field":"force"}`},
		"not an object":         {`[]`, http.StatusBadRequest, `"code":"REQUEST_FIELD_TYPE","error":"request body field body must be a JSON object","params":{"expected":"object","field":"body"}`},
	} {
		if status, body := callNode(t, h.setNodeScheduling, http.MethodPut, "drain-a", "/scheduling", c.body); status != c.status || !strings.Contains(body, c.want) {
			t.Errorf("%s = %d %s", name, status, body)
		}
	}
	if status, _ := callNode(t, h.setNodeScheduling, http.MethodPut, "missing", "/scheduling", `{"scheduling":"cordoned"}`); status != http.StatusNotFound {
		t.Errorf("unknown node = %d", status)
	}
	rec := httptest.NewRecorder()
	Router(Deps{Store: st}).ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/api/v1/nodes/drain-a/scheduling", strings.NewReader(`{"scheduling":"cordoned"}`)))
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("unauthenticated = %d", rec.Code)
	}
}

// What still runs on a node, and whether a drain moves it: the pool replica
// is moved, the pinned one waits, the multi-node rank names its node.
// Stopped rows are history, not replicas.
func TestNodeReplicasSayWhatADrainMoves(t *testing.T) {
	h, _, deps := schedulingFixture(t)
	status, body := callNode(t, h.nodeReplicas, http.MethodGet, "drain-a", "/replicas", "")
	want := fmt.Sprintf(`{"scheduling":"schedulable","items":[`+
		`{"instance":"pool-1","deployment_id":%d,"deployment":"pool","state":"running","kind":"pool"},`+
		`{"instance":"pinned-1","deployment_id":%d,"deployment":"pinned","state":"running","kind":"pinned"},`+
		`{"instance":"multi-follower","deployment_id":%d,"deployment":"multi","state":"running","kind":"named"}]}`,
		deps["pool"].ID, deps["pinned"].ID, deps["multi"].ID)
	if status != http.StatusOK || strings.TrimSpace(body) != want {
		t.Fatalf("replicas = %d %s\nwant %s", status, body, want)
	}
	if status, _ := callNode(t, h.nodeReplicas, http.MethodGet, "missing", "/replicas", ""); status != http.StatusNotFound {
		t.Errorf("unknown node = %d", status)
	}
}

// Evicting takes every replica off a cordoned node at once: each generation
// with an instance there drains its leader - for the multi-node replica, the
// leader on the other node - and costs no retry. A schedulable node is
// refused.
func TestEvictNodeDrainsEveryGenerationOnIt(t *testing.T) {
	h, st, _ := schedulingFixture(t)
	if status, body := callNode(t, h.evictNode, http.MethodPost, "drain-a", "/evict", ""); status != http.StatusConflict || !strings.Contains(body, ErrorNodeSchedulable) {
		t.Fatalf("evicting a schedulable node = %d %s", status, body)
	}
	if _, err := st.SetNodeScheduling("drain-a", store.NodeCordoned); err != nil {
		t.Fatal(err)
	}
	status, body := callNode(t, h.evictNode, http.MethodPost, "drain-a", "/evict", "")
	if status != http.StatusAccepted || strings.TrimSpace(body) != `{"evicted":["multi-leader","pinned-1","pool-1"]}` {
		t.Fatalf("evict = %d %s", status, body)
	}
	for _, uuid := range []string{"pool-1", "pinned-1", "multi-leader"} {
		inst, _ := st.InstanceByUUID(uuid)
		if inst.State != proto.InstDraining || !strings.Contains(inst.Message, "evicted from node drain-a") {
			t.Errorf("%s = %s %q", uuid, inst.State, inst.Message)
		}
	}
	if follower, _ := st.InstanceByUUID("multi-follower"); follower.State != proto.InstRunning {
		t.Errorf("the follower was touched directly: %s (its leader's drain takes it)", follower.State)
	}
	// Nothing left that fills a replica: a second eviction evicts nothing.
	if status, body := callNode(t, h.evictNode, http.MethodPost, "drain-a", "/evict", ""); status != http.StatusAccepted || strings.TrimSpace(body) != `{"evicted":[]}` {
		t.Fatalf("second evict = %d %s", status, body)
	}

	if status, _ := callNode(t, h.evictNode, http.MethodPost, "missing", "/evict", ""); status != http.StatusNotFound {
		t.Errorf("unknown node = %d", status)
	}
}

// The deploy form never offers a cordoned node: it is ineligible with its
// reason, and automatic placement selects among the others.
func TestEvaluateSkipsACordonedNode(t *testing.T) {
	h, st := automaticPlacementFixture(t)
	modelID := automaticPlacementModel(t, st)
	if _, err := st.SetNodeScheduling("auto-big", store.NodeCordoned); err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	h.evaluate(rec, httptest.NewRequest(http.MethodPost, "/api/v1/evaluate", strings.NewReader(fmt.Sprintf(`{"model_id":%d,"engine":"vllm","placement_mode":"auto","target_vendor":"nvidia"}`, modelID))))
	var got struct {
		SelectedNode *struct {
			UUID string `json:"uuid"`
		} `json:"selected_node"`
		EligibleNodes []struct {
			UUID     string `json:"uuid"`
			Eligible bool   `json:"eligible"`
			Reasons  []struct {
				Code   string         `json:"code"`
				Params map[string]any `json:"params"`
			} `json:"reasons"`
		} `json:"eligible_nodes"`
	}
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &got) != nil {
		t.Fatalf("evaluate = %d %s", rec.Code, rec.Body)
	}
	if got.SelectedNode == nil || got.SelectedNode.UUID != "auto-labelled" {
		t.Fatalf("selected %+v, want auto-labelled: auto-big is cordoned", got.SelectedNode)
	}
	for _, node := range got.EligibleNodes {
		if node.UUID != "auto-big" {
			continue
		}
		if node.Eligible || len(node.Reasons) == 0 || node.Reasons[0].Code != "node_cordoned" || node.Reasons[0].Params["node"] != "auto-big" {
			t.Fatalf("auto-big = %+v", node)
		}
		return
	}
	t.Fatal("auto-big missing from eligible_nodes")
}

// An operator stops one card's scheduling, or makes it schedulable again; the
// node comes back with the card's state and what may be done to it next.
func TestSetCardScheduling(t *testing.T) {
	a, st, _ := schedulingFixture(t)
	ok := true
	cards := []proto.GPUInfo{
		{Index: 0, UUID: "GPU-a", Vendor: "nvidia", PCIeBDF: "0000:3f:00.0", MemoryTotalBytes: 24 << 30, Healthy: true},
		{Index: 1, UUID: "GPU-b", Vendor: "nvidia", PCIeBDF: "0000:40:00.0", MemoryTotalBytes: 24 << 30, Ownership: "passthrough"},
	}
	if err := st.UpdateNodeStatus("drain-a", proto.NodeStatus{GPUProbeOK: &ok, GPUs: cards, Sys: proto.SysInfo{RuntimeDriver: "docker"}}); err != nil {
		t.Fatal(err)
	}
	put := func(uuid, body string) (int, map[string]any) {
		code, out := callNode(t, a.setCardScheduling, http.MethodPut, uuid, "/gpus/scheduling", body)
		var parsed map[string]any
		_ = json.Unmarshal([]byte(out), &parsed)
		return code, parsed
	}
	card := func(node map[string]any, bdf string) map[string]any {
		for _, g := range node["gpus"].([]any) {
			if m := g.(map[string]any); m["pcie_bdf"] == bdf {
				return m
			}
		}
		t.Fatalf("no card %s in %v", bdf, node)
		return nil
	}

	code, node := put("drain-a", `{"pcie_bdf":"0000:3f:00.0","scheduling":"stopped"}`)
	if code != http.StatusOK {
		t.Fatalf("stop = %d %v", code, node)
	}
	c := card(node, "0000:3f:00.0")
	if c["scheduling_stopped"] != true || c["schedulable"] != false || fmt.Sprint(c["scheduling_actions"]) != "[schedulable]" {
		t.Fatalf("stopped card = %v", c)
	}
	if _, present := c["scheduling_allowed"]; present {
		t.Fatalf("stopped card says allowed: %v", c)
	}
	code, node = put("drain-a", `{"pcie_bdf":"0000:3F:00.0","scheduling":"schedulable"}`)
	if c := card(node, "0000:3f:00.0"); code != http.StatusOK || c["schedulable"] != true || fmt.Sprint(c["scheduling_actions"]) != "[stopped]" {
		t.Fatalf("schedulable again = %d %v", code, c)
	}
	if _, present := card(node, "0000:3f:00.0")["scheduling_stopped"]; present {
		t.Fatal("scheduling_stopped present on a card that is not stopped")
	}

	for _, tc := range []struct {
		uuid, body string
		code       int
		errCode    string
	}{
		{"drain-a", `{"pcie_bdf":"0000:3f:00.0","scheduling":"paused"}`, http.StatusBadRequest, "FIELD_INVALID"},
		{"drain-a", `{"scheduling":"stopped"}`, http.StatusBadRequest, "FIELD_INVALID"},
		{"drain-a", `{"pcie_bdf":"0000:3f:00.0","scheduling":"stopped","extra":1}`, http.StatusBadRequest, ""},
		{"drain-a", `{"pcie_bdf":"0000:99:00.0","scheduling":"stopped"}`, http.StatusNotFound, ""},
		{"missing", `{"pcie_bdf":"0000:3f:00.0","scheduling":"stopped"}`, http.StatusNotFound, ""},
		{"drain-a", `{"pcie_bdf":"0000:40:00.0","scheduling":"schedulable"}`, http.StatusConflict, "CARD_NOT_OWNED"},
	} {
		code, out := callNode(t, a.setCardScheduling, http.MethodPut, tc.uuid, "/gpus/scheduling", tc.body)
		if code != tc.code || (tc.errCode != "" && !strings.Contains(out, `"`+tc.errCode+`"`)) {
			t.Errorf("%s %s = %d %s, want %d %s", tc.uuid, tc.body, code, out, tc.code, tc.errCode)
		}
	}
}

// A node whose runtime never came up (ADR 0097) is refused by evaluate with
// node_cordoned, shows why on the node, and is offered again once the
// runtime answers. Through the status report, as its agent sends it.
func TestEvaluateRefusesANodeWithoutItsRuntime(t *testing.T) {
	h, st := automaticPlacementFixture(t)
	modelID := automaticPlacementModel(t, st)
	ok := true
	report := func(sys proto.SysInfo) {
		t.Helper()
		sys.Hostname, sys.Arch, sys.GPUVendor, sys.Framework, sys.FrameworkVersion = "auto-big", "amd64", "nvidia", "cuda", "12.4"
		if err := st.UpdateNodeStatus("auto-big", proto.NodeStatus{GPUProbeOK: &ok, Sys: sys,
			GPUs: []proto.GPUInfo{{Index: 0, Name: "NVIDIA H100", Vendor: "nvidia", ArchID: "sm_90", ComputeCapability: "9.0", MemoryTotalBytes: 80 << 30, Healthy: true}}}); err != nil {
			t.Fatal(err)
		}
	}
	bigNode := func() (eligible bool, reasons []string, params map[string]any) {
		t.Helper()
		rec := httptest.NewRecorder()
		h.evaluate(rec, httptest.NewRequest(http.MethodPost, "/api/v1/evaluate", strings.NewReader(fmt.Sprintf(`{"model_id":%d,"engine":"vllm","placement_mode":"auto","target_vendor":"nvidia"}`, modelID))))
		var got struct {
			EligibleNodes []struct {
				UUID     string `json:"uuid"`
				Eligible bool   `json:"eligible"`
				Reasons  []struct {
					Code   string         `json:"code"`
					Params map[string]any `json:"params"`
				} `json:"reasons"`
			} `json:"eligible_nodes"`
		}
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &got) != nil {
			t.Fatalf("evaluate = %d %s", rec.Code, rec.Body)
		}
		for _, node := range got.EligibleNodes {
			if node.UUID == "auto-big" {
				for _, r := range node.Reasons {
					reasons = append(reasons, r.Code)
					if params == nil {
						params = r.Params
					}
				}
				return node.Eligible, reasons, params
			}
		}
		t.Fatal("auto-big missing from eligible_nodes")
		return false, nil, nil
	}
	report(proto.SysInfo{RuntimeDriver: "kube"})
	if eligible, reasons, _ := bigNode(); !eligible {
		t.Fatalf("with its runtime: ineligible %v", reasons)
	}
	report(proto.SysInfo{RuntimeGPUBlocked: proto.RuntimeUnavailableUnreachable})
	if eligible, reasons, params := bigNode(); eligible || len(reasons) == 0 || reasons[0] != "node_cordoned" || params["node"] != "auto-big" {
		t.Fatalf("without its runtime: eligible %v reasons %v params %v, want node_cordoned", eligible, reasons, params)
	}
	node, err := st.NodeByUUID("auto-big")
	if err != nil {
		t.Fatal(err)
	}
	if got := nodeDTO(node, false, store.NodeHold{}); got.CordonReason != store.CordonRuntimeGPUBlocked || got.RuntimeGPUBlocked != proto.RuntimeUnavailableUnreachable || got.RuntimeDriver != "kube" || got.Uncordon != nodeUncordonConfirm {
		t.Fatalf("node = cordon %q blocked %q driver %q uncordon %q", got.CordonReason, got.RuntimeGPUBlocked, got.RuntimeDriver, got.Uncordon)
	}
	report(proto.SysInfo{RuntimeDriver: "kube"})
	if eligible, reasons, _ := bigNode(); !eligible {
		t.Fatalf("after the runtime answered: ineligible %v", reasons)
	}
}
