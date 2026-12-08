package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/api/dto"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// A create that pins a card twice is refused with the card and the path of
// the second statement, before anything is placed (verify on 122 after #281:
// {"gpus":[0,0],"tp":4} on two nodes waited as no_free_gpu, and
// {"gpus":[1,1],"tp":2} on one node as insufficient_empty_gpus). The
// evaluation answers it on the same field.
func TestCreateRefusesACardPinnedTwice(t *testing.T) {
	for _, tc := range []struct {
		name, shape, placement, field string
		gpu                           float64
	}{
		{"two nodes", `"nnodes":2,"node_uuid":"au-1","node_uuids":["au-1","au-2"]`, `{"gpus":[0,0],"tp":4}`, "placement.gpus[1]", 0},
		{"one node", `"node_uuid":"au-1"`, `{"gpus":[1,1],"tp":2}`, "placement.gpus[1]", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newAutoRig(t, 2)
			body := fmt.Sprintf(`{"name":"dup","served_name":"dup","model_id":%d,"engine":"vllm","image":"vllm/vllm-openai:v0.25.1",%s,"placement":%s,"placement_mode":"manual","quick_params":{"max_model_len":4096}}`, r.modelID, tc.shape, tc.placement)
			rec := r.do(r.session, http.MethodPost, "/api/v1/deployments", body)
			var refusal struct {
				Code   string         `json:"code"`
				Params map[string]any `json:"params"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &refusal); err != nil {
				t.Fatal(err)
			}
			if rec.Code != http.StatusBadRequest || refusal.Code != ErrorPlacementGPUDuplicate || refusal.Params["field"] != tc.field || refusal.Params["gpu"] != tc.gpu {
				t.Fatalf("create = %d %s, want 400 %s on %s", rec.Code, rec.Body, ErrorPlacementGPUDuplicate, tc.field)
			}
			if deps, _ := r.st.ListDeployments(); len(deps) != 0 {
				t.Fatalf("a refused create stored %d deployment(s)", len(deps))
			}
			status, _, resp := autoEvaluate(t, r, body)
			if status != http.StatusOK || resp.OK {
				t.Fatalf("evaluate = %d ok %v", status, resp.OK)
			}
			found := false
			for _, item := range resp.Errors {
				found = found || (item.Code == ErrorPlacementGPUDuplicate && item.Field == tc.field)
			}
			if !found {
				t.Fatalf("evaluate errors = %+v, want %s on %s", resp.Errors, ErrorPlacementGPUDuplicate, tc.field)
			}
		})
	}
}

// A multi-node row an older server stored with a card pinned twice on a
// rank reads its cards once, in the edit draft as in every other reader: an
// edit of another field saves (#289 review), and the draft sent back with the
// card stated twice again is still refused.
func TestAStoredUnitPinningACardTwiceStillEdits(t *testing.T) {
	r := newAutoRig(t, 2)
	created := r.mustCreate(t, fmt.Sprintf(`{"name":"dup-units","served_name":"dup-units","model_id":%d,"engine":"vllm","image":"vllm/vllm-openai:v0.25.1","nnodes":2,"node_uuid":"au-1","node_uuids":["au-1","au-2"],"placement":{"gpus":[0,1],"tp":4,"pp":1},"placement_mode":"manual","quick_params":{"max_model_len":4096}}`, r.modelID))
	stored := `{"gpus":[0,1],"pp":1,"tp":4,"units":[{"node_uuid":"au-1","gpus":[0,1,1],"followers":[{"node_uuid":"au-2","gpus":[0,0,1]}]}]}`
	if err := r.st.DB().Model(&store.Deployment{}).Where("id = ?", created.ID).Update("placement", stored).Error; err != nil {
		t.Fatal(err)
	}
	rec := r.do(r.session, http.MethodGet, fmt.Sprintf("/api/v1/deployments/%d/draft", created.ID), "")
	var draft dto.DeploymentDraft
	if err := json.Unmarshal(rec.Body.Bytes(), &draft); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("draft = %d %s (%v)", rec.Code, rec.Body, err)
	}
	units := draft.Deployment.Placement.Units
	if len(units) != 1 || fmt.Sprint(units[0].GPUIndexes) != "[0 1]" || len(units[0].Followers) != 1 || fmt.Sprint(units[0].Followers[0].GPUIndexes) != "[0 1]" {
		t.Fatalf("draft units = %+v, want each rank's cards once", units)
	}
	other := draft.Deployment
	other.StartTimeoutSec = 900
	edit, _ := json.Marshal(map[string]any{"deployment": other, "base_revision": draft.Revision, "apply": "none"})
	if rec := r.do(r.session, http.MethodPut, fmt.Sprintf("/api/v1/deployments/%d", created.ID), string(edit)); rec.Code != http.StatusOK {
		t.Fatalf("edit of start_timeout_sec = %d %s", rec.Code, rec.Body)
	}
	rec = r.do(r.session, http.MethodGet, fmt.Sprintf("/api/v1/deployments/%d/draft", created.ID), "")
	if err := json.Unmarshal(rec.Body.Bytes(), &draft); err != nil {
		t.Fatal(err)
	}
	again := draft.Deployment
	again.Placement = again.Placement.Clone()
	again.Placement.Units[0].Followers[0].GPUIndexes = []int{0, 0, 1}
	edit, _ = json.Marshal(map[string]any{"deployment": again, "base_revision": draft.Revision, "apply": "none"})
	rec = r.do(r.session, http.MethodPut, fmt.Sprintf("/api/v1/deployments/%d", created.ID), string(edit))
	if rec.Code != http.StatusBadRequest || answerOf(t, rec).Code != ErrorPlacementGPUDuplicate {
		t.Fatalf("an edit stating a card twice = %d %s, want 400 %s", rec.Code, rec.Body, ErrorPlacementGPUDuplicate)
	}
}
