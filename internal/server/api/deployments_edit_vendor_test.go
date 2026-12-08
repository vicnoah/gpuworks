package api

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/api/dto"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// A manual multi-node deployment stored across GPU vendors before the rule
// existed is left alone (ADR 0057, 2026-12-02 revision): an edit that keeps
// its nodes - here only max_model_len - is planned and saved, through the
// edit preview and the edit itself. Only a changed node list is checked.
func TestEditKeepsAStoredCrossVendorMultiNodeDeployment(t *testing.T) {
	st, model := kunlunRankStore(t, "edit_cross_vendor", []struct{ uuid, vendor, card, archID string }{
		{uuid: "nvidia-a", vendor: "nvidia", card: "H100", archID: "sm_90"},
		{uuid: "p800-b", vendor: "kunlunxin", card: "P800 PCIe", archID: "kl3"},
	})
	useDefaultImage(t, "vllm", "example/vllm:test")
	h := &apiHandlers{d: Deps{Store: st}}
	nvidia, kunlun := nodeIDOf(t, st, "nvidia-a"), nodeIDOf(t, st, "p800-b")
	dep, err := createDeployment(st, &store.Deployment{
		Name: "mixed", ServedName: "mixed", ModelID: model.ID, Engine: "vllm", Image: "example/generic:test", State: store.DeployActive,
		NodeID: nvidia, NodeIDs: fmt.Sprintf("[%d,%d]", nvidia, kunlun), NNodes: 2, Replicas: 1,
		Placement: `{"tp":1,"pp":2}`, QuickParams: `{"max_model_len":8192}`, MasterAddr: "192.0.2.20", MasterPort: 29500,
	})
	if err != nil {
		t.Fatal(err)
	}
	draft, _ := getDraft(t, h, dep.ID)
	edit := draft.Deployment
	edit.QuickParams = cloneAnyMap(edit.QuickParams)
	edit.QuickParams["max_model_len"] = 4096
	for _, preview := range []bool{true, false} {
		code, body := putEdit(t, h, dep.ID, dto.DeploymentEditRequest{Deployment: edit, BaseRevision: draft.Revision, Apply: "none"}, preview)
		if code != http.StatusOK {
			t.Fatalf("editing max_model_len (preview %v) = %d %s", preview, code, body)
		}
	}
	after, _ := st.GetDeployment(dep.ID)
	if !strings.Contains(after.QuickParams, `"max_model_len":4096`) {
		t.Fatalf("stored quick params = %s", after.QuickParams)
	}
	// The edit form's evaluation of the same deployment keeps it too.
	code, _, body := evaluateKunlunRanks(t, st, fmt.Sprintf(`{"deployment_id":%d,"model_id":%d,"engine":"vllm","image":"example/generic:test","nnodes":2,"node_uuids":["nvidia-a","p800-b"],"placement":{"tp":1,"pp":2}}`, dep.ID, model.ID))
	if code != http.StatusOK || strings.Contains(body, "VENDOR_MISMATCH") {
		t.Fatalf("evaluating the stored deployment's edit = %d %s", code, body)
	}
	// A create of the same nodes is refused.
	code, _, body = evaluateKunlunRanks(t, st, fmt.Sprintf(`{"model_id":%d,"engine":"vllm","image":"example/generic:test","nnodes":2,"node_uuids":["nvidia-a","p800-b"],"placement":{"tp":1,"pp":2}}`, model.ID))
	if code != http.StatusOK || !strings.Contains(body, `"code":"DISTRIBUTED_VENDOR_MISMATCH"`) {
		t.Fatalf("evaluating a new deployment on the same nodes = %d %s", code, body)
	}
}

// PUT replicas keeps a listed cross-vendor replica as it is and refuses one
// added across vendors: only replicas the list adds or changes are checked.
func TestScaleReplicasKeepsAStoredCrossVendorReplica(t *testing.T) {
	st, _ := kunlunRankStore(t, "replicas_cross_vendor", []struct{ uuid, vendor, card, archID string }{
		{uuid: "nvidia-a", vendor: "nvidia", card: "H100", archID: "sm_90"},
		{uuid: "p800-b", vendor: "kunlunxin", card: "P800 PCIe", archID: "kl3"},
		{uuid: "nvidia-c", vendor: "nvidia", card: "H100", archID: "sm_90"},
	})
	h := &apiHandlers{d: Deps{Store: st}}
	nvidia, kunlun := nodeIDOf(t, st, "nvidia-a"), nodeIDOf(t, st, "p800-b")
	dep, err := createDeployment(st, &store.Deployment{Name: "mixed", ServedName: "mixed", State: store.DeployActive, NodeID: nvidia,
		NodeIDs: fmt.Sprintf("[%d,%d]", nvidia, kunlun), NNodes: 2, Replicas: 1, Placement: `{"tp":2,"pp":1}`})
	if err != nil {
		t.Fatal(err)
	}
	kept := `{"node_uuid":"nvidia-a","followers":[{"node_uuid":"p800-b"}]}`
	if rec := pdOpsRequest(h.scaleReplicas, http.MethodPut, dep.ID, `{"units":[`+kept+`]}`); rec.Code != http.StatusOK {
		t.Fatalf("keeping the stored replica = %d %s", rec.Code, rec.Body.String())
	}
	rec := pdOpsRequest(h.scaleReplicas, http.MethodPut, dep.ID, `{"units":[`+kept+`,{"node_uuid":"nvidia-c","followers":[{"node_uuid":"p800-b"}]}]}`)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"code":"REPLICA_UNIT_VENDOR_MISMATCH"`) || !strings.Contains(rec.Body.String(), `"replica":2`) {
		t.Fatalf("adding a cross-vendor replica = %d %s", rec.Code, rec.Body.String())
	}
}
