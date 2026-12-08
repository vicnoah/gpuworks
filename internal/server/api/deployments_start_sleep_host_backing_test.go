package api

import (
	"encoding/json"
	"net/http"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/api/dto"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// stoppedSleepableDeployment is a sleepable deployment created on
// hostBackingFixture's node and then stopped: no engine of its holds any of
// the node's host memory.
func stoppedSleepableDeployment(t *testing.T, h *apiHandlers, modelID uint) uint {
	t.Helper()
	id := sleepableHostBackingDeployment(t, h, modelID, `{"max_model_len":512}`)
	if rec := pdOpsRequest(h.stopDeployment, http.MethodPost, id, ""); rec.Code != http.StatusOK {
		t.Fatalf("stop = %d %s", rec.Code, rec.Body.String())
	}
	return id
}

// Starting a stopped sleepable deployment starts an engine no host memory
// is held for, so it asks the create's question: a Hygon host that cannot
// back the sleep pool is refused with the create's code and params, and the
// deployment stays stopped. Before, POST /start only flipped the desired
// state and the engine was killed for memory as it started (GWKS-646).
func TestStartingAStoppedSleepableDeploymentIsJudgedForHostBacking(t *testing.T) {
	h, modelID := hostBackingFixture(t, "hygon", "K100_AI")
	id := stoppedSleepableDeployment(t, h, modelID)
	h.d.MetricsLatest = metricsFor("host-node", 62*hostGiB, 7*hostGiB)
	const wantParams = `{"available_gib":"55.0","need_gib":"65.6","node":"host-node","vendor":"Hygon"}`

	rec := pdOpsRequest(h.startDeployment, http.MethodPost, id, "")
	var refusal struct {
		Code   string          `json:"code"`
		Params json.RawMessage `json:"params"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &refusal); err != nil {
		t.Fatalf("%v: %s", err, rec.Body.String())
	}
	if rec.Code != http.StatusConflict || refusal.Code != "SLEEP_HOST_BACKING_INSUFFICIENT" || string(refusal.Params) != wantParams {
		t.Fatalf("start = %d %s, want 409 SLEEP_HOST_BACKING_INSUFFICIENT with %s", rec.Code, rec.Body.String(), wantParams)
	}
	if row, _ := h.d.Store.GetDeployment(id); row.State != store.DeployStopped {
		t.Fatalf("a refused start left the deployment %s", row.State)
	}

	// A host with the memory starts it.
	h.d.MetricsLatest = metricsFor("host-node", 256*hostGiB, 7*hostGiB)
	if rec := pdOpsRequest(h.startDeployment, http.MethodPost, id, ""); rec.Code != http.StatusOK {
		t.Fatalf("start on a host with the memory = %d %s", rec.Code, rec.Body.String())
	}
	if row, _ := h.d.Store.GetDeployment(id); row.State != store.DeployActive {
		t.Fatalf("start left the deployment %s", row.State)
	}

	// Starting a deployment that already runs starts nothing and is not
	// judged: its own engine holds the memory the node no longer has.
	h.d.MetricsLatest = metricsFor("host-node", 62*hostGiB, 7*hostGiB)
	if rec := pdOpsRequest(h.startDeployment, http.MethodPost, id, ""); rec.Code != http.StatusOK {
		t.Fatalf("start of a running deployment = %d %s", rec.Code, rec.Body.String())
	}
}

// An edit with start:true starts the stopped deployment it saves, so it is
// judged as POST /start is, even when the deployment already slept and the
// edit keeps its node and share: the exemption for a sleeping deployment's
// own engine does not hold for one that is stopped. Nothing is saved.
func TestEditThatStartsAStoppedSleepableDeploymentIsJudgedForHostBacking(t *testing.T) {
	h, modelID := hostBackingFixture(t, "hygon", "K100_AI")
	id := stoppedSleepableDeployment(t, h, modelID)
	h.d.MetricsLatest = metricsFor("host-node", 62*hostGiB, 7*hostGiB)
	draft, _ := getDraft(t, h, id)
	edit := withExtra(draft.Deployment, "--custom-flag x")

	status, body := putEdit(t, h, id, dto.DeploymentEditRequest{Deployment: edit, BaseRevision: draft.Revision, Start: true}, false)
	wantHostBackingRefusal(t, status, body, "host-node")
	row, _ := h.d.Store.GetDeployment(id)
	if row.State != store.DeployStopped || row.ExtraArgs != "" {
		t.Fatalf("a refused edit-and-start saved: state %s, extra_args %q", row.State, row.ExtraArgs)
	}
	// The same edit without start only saves: nothing starts.
	if status, body := putEdit(t, h, id, dto.DeploymentEditRequest{Deployment: edit, BaseRevision: draft.Revision}, false); status != http.StatusOK {
		t.Fatalf("saving the edit without start = %d %s", status, body)
	}
	// A start with nothing changed is judged too.
	draft, _ = getDraft(t, h, id)
	status, body = putEdit(t, h, id, dto.DeploymentEditRequest{Deployment: draft.Deployment, BaseRevision: draft.Revision, Start: true}, false)
	wantHostBackingRefusal(t, status, body, "host-node")

	h.d.MetricsLatest = metricsFor("host-node", 256*hostGiB, 7*hostGiB)
	if status, body := putEdit(t, h, id, dto.DeploymentEditRequest{Deployment: draft.Deployment, BaseRevision: draft.Revision, Start: true}, false); status != http.StatusOK {
		t.Fatalf("edit-and-start on a host with the memory = %d %s", status, body)
	}
	if row, _ := h.d.Store.GetDeployment(id); row.State != store.DeployActive {
		t.Fatalf("edit-and-start left the deployment %s", row.State)
	}
}
