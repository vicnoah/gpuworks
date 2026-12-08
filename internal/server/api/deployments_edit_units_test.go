package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/api/dto"
	"gpuworks.ai/gpuworks/internal/server/placement"
	"gpuworks.ai/gpuworks/internal/server/planning"
)

func (r *autoRig) draft(t *testing.T, id uint) dto.DeploymentDraft {
	t.Helper()
	rec := r.do(r.session, http.MethodGet, fmt.Sprintf("/api/v1/deployments/%d/draft", id), "")
	var draft dto.DeploymentDraft
	if err := json.Unmarshal(rec.Body.Bytes(), &draft); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("draft = %d %s, %v", rec.Code, rec.Body.String(), err)
	}
	return draft
}

// storedNodes are the deployment's stored node list and the nodes its
// placement's replicas run on, as UUIDs.
func (r *autoRig) storedNodes(t *testing.T, id uint) (listed, units []string) {
	t.Helper()
	dep := r.storedDeployment(t, id)
	ids, err := dep.StoredNodeIDs()
	if err != nil {
		t.Fatal(err)
	}
	for _, nodeID := range ids {
		node, err := r.st.NodeByID(nodeID)
		if err != nil {
			t.Fatal(err)
		}
		listed = append(listed, node.UUID)
	}
	return listed, planning.ReplicaUnitNodes(planning.ReplicaUnitsOf(dep, listed))
}

// An edit of a multi-node deployment does not move its replicas: they are
// changed on PUT /deployments/{id}/replicas, which writes the node list with
// them. An edit that names other units is refused, and one that leaves them
// out keeps the stored ones, so the node list and the placement's replicas
// never part - the controller starts ranks only on listed nodes, and a node
// deletion checks the list (GWKS-602).
func TestEditingAMultiNodeDeploymentKeepsItsReplicas(t *testing.T) {
	r := newAutoRig(t, 4)
	dep := r.mustCreate(t, r.multiBody("units", ""))
	// Growing and shrinking again leaves the replica listed in the placement.
	scale := (&apiHandlers{d: Deps{Store: r.st}}).scaling().ScaleScheduled
	for _, n := range []int{2, 1} {
		if err := scale(dep.ID, "", n); err != nil {
			t.Fatal(err)
		}
	}
	listed, units := r.storedNodes(t, dep.ID)
	if !slices.Equal(listed, units) || len(listed) != 2 {
		t.Fatalf("before the edit: node list %v, replicas on %v", listed, units)
	}
	stored := r.storedDeployment(t, dep.ID).Placement

	draft := r.draft(t, dep.ID)
	if draft.Deployment.Placement == nil || len(draft.Deployment.Placement.Units) != 1 {
		t.Fatalf("draft placement = %+v, want the stored replica", draft.Deployment.Placement)
	}
	moved := draft.Deployment
	moved.Placement = moved.Placement.Clone()
	moved.Placement.Units = []placement.Unit{{NodeUUID: "au-3", Followers: []placement.Rank{{NodeUUID: "au-4"}}}}
	for _, query := range []string{"?dry_run=1", ""} {
		rec := r.do(r.session, http.MethodPut, fmt.Sprintf("/api/v1/deployments/%d%s", dep.ID, query), jsonOf(t, dto.DeploymentEditRequest{Deployment: moved, BaseRevision: draft.Revision, Apply: "none"}))
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"code":"DEPLOYMENT_FIELD_NOT_EDITABLE"`) || !strings.Contains(rec.Body.String(), `"field":"placement.units"`) {
			t.Fatalf("edit moving the replicas%s = %d %s", query, rec.Code, rec.Body.String())
		}
	}
	if got := r.storedDeployment(t, dep.ID).Placement; got != stored {
		t.Fatalf("a refused edit wrote the placement: %s, was %s", got, stored)
	}

	// The same units, or none, keep them; the edit changes only what it says.
	for _, keep := range []func(*placement.Document){func(*placement.Document) {}, func(d *placement.Document) { d.Units = nil }} {
		draft = r.draft(t, dep.ID)
		edit := draft.Deployment
		edit.Placement = edit.Placement.Clone()
		keep(edit.Placement)
		edit.QuickParams = cloneAnyMap(edit.QuickParams)
		edit.QuickParams["max_model_len"] = 2048 + len(edit.Placement.Units)
		rec := r.do(r.session, http.MethodPut, fmt.Sprintf("/api/v1/deployments/%d", dep.ID), jsonOf(t, dto.DeploymentEditRequest{Deployment: edit, BaseRevision: draft.Revision, Apply: "none"}))
		if rec.Code != http.StatusOK {
			t.Fatalf("edit with units %v = %d %s", edit.Placement.Units, rec.Code, rec.Body.String())
		}
		after := r.storedDeployment(t, dep.ID)
		if after.Placement != stored {
			t.Fatalf("edit with units %v stored placement %s, want %s", edit.Placement.Units, after.Placement, stored)
		}
		if gotListed, gotUnits := r.storedNodes(t, dep.ID); !slices.Equal(gotListed, listed) || !slices.Equal(gotUnits, units) {
			t.Fatalf("after the edit: node list %v, replicas on %v", gotListed, gotUnits)
		}
	}
}
