package api

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/api/dto"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// An edit that changes nothing is judged on how it asks to apply as an edit
// with changes is: an apply, a wake or a start the plan does not offer is
// refused with the options it does, rather than answered 200 and dropped
// (GWKS-593: an apply of all sent back with an unchanged draft restarted
// nothing and said nothing).
func TestUnchangedEditRefusesAnApplyThePlanDoesNotOffer(t *testing.T) {
	h, st := automaticPlacementFixture(t)
	dep := editableDeployment(t, h, automaticPlacementModel(t, st))
	draft, _ := getDraft(t, h, dep.ID)
	for _, tc := range []struct {
		name string
		edit dto.DeploymentEditRequest
	}{
		{"apply all", dto.DeploymentEditRequest{Apply: string(store.EditApplyAll)}},
		{"apply rolling", dto.DeploymentEditRequest{Apply: string(store.EditApplyRolling)}},
		{"wake", dto.DeploymentEditRequest{Apply: string(store.EditApplyAll), Wake: true}},
		{"start an active deployment", dto.DeploymentEditRequest{Start: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.edit.Deployment, tc.edit.BaseRevision = draft.Deployment, draft.Revision
			status, body := putEdit(t, h, dep.ID, tc.edit, false)
			if status != http.StatusBadRequest {
				t.Fatalf("unchanged edit with %s = %d %s, want 400", tc.name, status, body)
			}
			var refusal struct {
				Code   string         `json:"code"`
				Params map[string]any `json:"params"`
			}
			if err := json.Unmarshal([]byte(body), &refusal); err != nil {
				t.Fatal(err)
			}
			if refusal.Code != ErrorDeploymentEditApplyInvalid || refusal.Params["options"] != string(store.EditApplyNone) {
				t.Fatalf("refusal = %s, want %s with options none", body, ErrorDeploymentEditApplyInvalid)
			}
		})
	}
	if slices.Contains(deploymentEventCodes(t, st, dep.ID), store.EventDeploymentEdited) {
		t.Fatal("a refused edit was recorded")
	}
	// Stating the apply the plan offers, or none, is still the no-op it was.
	for _, apply := range []string{"", string(store.EditApplyNone)} {
		status, body := putEdit(t, h, dep.ID, dto.DeploymentEditRequest{Deployment: draft.Deployment, BaseRevision: draft.Revision, Apply: apply}, false)
		if status != http.StatusOK || len(decodeEditResult(t, body).Plan.Changes) != 0 {
			t.Fatalf("unchanged edit with apply %q = %d %s", apply, status, body)
		}
	}
}

// A stopped deployment's plan offers to start it, with or without changes:
// asked to, an unchanged edit starts it instead of answering 200 and leaving
// it stopped, and records no edit.
func TestUnchangedEditOfAStoppedDeploymentStartsIt(t *testing.T) {
	h, st := automaticPlacementFixture(t)
	dep := editableDeployment(t, h, automaticPlacementModel(t, st))
	if err := st.SetDeploymentState(dep.ID, store.DeployStopped); err != nil {
		t.Fatal(err)
	}
	draft, _ := getDraft(t, h, dep.ID)
	status, body := putEdit(t, h, dep.ID, dto.DeploymentEditRequest{Deployment: draft.Deployment, BaseRevision: draft.Revision, Start: true}, false)
	if status != http.StatusOK {
		t.Fatalf("unchanged save and start = %d %s", status, body)
	}
	result := decodeEditResult(t, body)
	if len(result.Plan.Changes) != 0 || result.Deployment.State == string(store.DeployStopped) {
		t.Fatalf("unchanged save and start answered %s", body)
	}
	if row, _ := st.GetDeployment(dep.ID); row.State != store.DeployActive {
		t.Fatalf("after an unchanged save and start: state=%s", row.State)
	}
	if slices.Contains(deploymentEventCodes(t, st, dep.ID), store.EventDeploymentEdited) {
		t.Fatal("an edit that changed nothing was recorded")
	}
}
