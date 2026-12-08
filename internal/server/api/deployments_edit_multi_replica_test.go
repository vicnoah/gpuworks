package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/api/dto"
)

// A multi-node deployment is created with one replica and grows on PUT
// /deployments/{id}/replicas; its replica count is then not an edit's to
// change (the draft locks it). So an edit of anything else - here
// max_model_len - is judged with the count it has, not refused by the create's
// "a new multi-node deployment has one replica" rule, in the edit form's
// evaluation, the edit preview and the edit itself (GWKS-680). A count the
// edit does change is still refused, and so is a new multi-node deployment
// with two replicas.
func TestEditingAMultiNodeDeploymentWithTwoReplicas(t *testing.T) {
	r := newAutoRig(t, 4)
	dep := r.mustCreate(t, r.multiBody("two-replicas", ""))
	if err := (&apiHandlers{d: Deps{Store: r.st}}).scaling().ScaleScheduled(dep.ID, "", 2); err != nil {
		t.Fatal(err)
	}
	if stored := r.storedDeployment(t, dep.ID); stored.Replicas != 2 {
		t.Fatalf("replicas = %d, want 2", stored.Replicas)
	}
	draft := multiReplicaDraft(t, r, dep.ID)
	if draft.Deployment.Replicas != 2 {
		t.Fatalf("draft replicas = %d, want 2", draft.Deployment.Replicas)
	}
	edit := draft.Deployment
	edit.QuickParams = cloneAnyMap(edit.QuickParams)
	edit.QuickParams["max_model_len"] = 2048

	preview := r.evaluateBody(t, jsonOf(t, dto.EvaluateRequest{DeployRequest: edit, DeploymentID: dep.ID}))
	for _, fieldErr := range preview.Errors {
		if fieldErr.Field == "replicas" {
			t.Fatalf("the edit form's evaluation refuses the stored replica count: %+v", preview.Errors)
		}
	}
	for _, query := range []string{"?dry_run=1", ""} {
		rec := r.do(r.session, http.MethodPut, fmt.Sprintf("/api/v1/deployments/%d%s", dep.ID, query), jsonOf(t, dto.DeploymentEditRequest{Deployment: edit, BaseRevision: draft.Revision, Apply: "none"}))
		if rec.Code != http.StatusOK {
			t.Fatalf("edit of max_model_len%s = %d %s", query, rec.Code, rec.Body.String())
		}
	}
	after := r.storedDeployment(t, dep.ID)
	var quick map[string]any
	if err := json.Unmarshal([]byte(after.QuickParams), &quick); err != nil || quick["max_model_len"] != float64(2048) || after.Replicas != 2 {
		t.Fatalf("stored: quick %s, replicas %d", after.QuickParams, after.Replicas)
	}

	// The count itself is still not the edit's.
	draft = multiReplicaDraft(t, r, dep.ID)
	changed := draft.Deployment
	changed.Replicas = 3
	rec := r.do(r.session, http.MethodPut, fmt.Sprintf("/api/v1/deployments/%d", dep.ID), jsonOf(t, dto.DeploymentEditRequest{Deployment: changed, BaseRevision: draft.Revision, Apply: "none"}))
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"field":"replicas"`) {
		t.Fatalf("edit changing the replica count = %d %s", rec.Code, rec.Body.String())
	}
	refused := r.evaluateBody(t, jsonOf(t, dto.EvaluateRequest{DeployRequest: changed, DeploymentID: dep.ID}))
	if !hasFieldError(refused.Errors, "replicas", ErrorDistributedReplicaCount) {
		t.Fatalf("evaluating a changed replica count = %+v, want %s on replicas", refused.Errors, ErrorDistributedReplicaCount)
	}
	// A new multi-node deployment still starts with one replica.
	fresh := r.evaluateBody(t, r.multiBody("fresh", `,"replicas":2`))
	if !hasFieldError(fresh.Errors, "replicas", ErrorDistributedReplicaCount) {
		t.Fatalf("evaluating a new two-replica multi-node deployment = %+v", fresh.Errors)
	}
}

func multiReplicaDraft(t *testing.T, r *autoRig, id uint) dto.DeploymentDraft {
	t.Helper()
	rec := r.do(r.session, http.MethodGet, fmt.Sprintf("/api/v1/deployments/%d/draft", id), "")
	var draft dto.DeploymentDraft
	if err := json.Unmarshal(rec.Body.Bytes(), &draft); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("draft = %d %s, %v", rec.Code, rec.Body.String(), err)
	}
	return draft
}

func hasFieldError(errs []dto.FieldError, field, code string) bool {
	for _, e := range errs {
		if e.Field == field && e.Code == code {
			return true
		}
	}
	return false
}
