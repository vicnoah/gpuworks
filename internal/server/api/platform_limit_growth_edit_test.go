package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/api/dto"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// putEditRefusingGrowth is putEdit for a request the growth limit let
// through to its handler (growthInHandler).
func putEditRefusingGrowth(t *testing.T, h *apiHandlers, id uint, body dto.DeploymentEditRequest) (int, string) {
	t.Helper()
	raw := mustJSON(t, body)
	req := httptest.NewRequest(http.MethodPut, fmt.Sprintf("/api/v1/deployments/%d", id), strings.NewReader(string(raw)))
	req = req.WithContext(context.WithValue(req.Context(), platformGrowthKey{}, growthNotice))
	rec := httptest.NewRecorder()
	h.editDeployment(rec, withID(req, id))
	return rec.Code, rec.Body.String()
}

// An edit is judged by the apply it takes effect with (ADR 0131 decision
// 3): one that names none takes the plan's default, which replaces the
// running instance, so it is refused like an explicit all and writes
// nothing; the same edit saved with apply none only writes configuration
// and is served.
//
//	go test ./internal/server/api -run '^TestAGrowthRefusedEditIsJudgedByItsEffectiveApply$' -count=1 -v
func TestAGrowthRefusedEditIsJudgedByItsEffectiveApply(t *testing.T) {
	h, st, dep := unappliedFixture(t)
	draft, _ := getDraft(t, h, dep.ID)
	before := mustDeployment(t, st, dep.ID)
	edit := draft.Deployment
	edit.QuickParams = cloneAnyMap(edit.QuickParams)
	edit.QuickParams["max_model_len"] = 4096

	// The premise: the plan's default replaces the running instance.
	status, body := putEdit(t, h, dep.ID, dto.DeploymentEditRequest{Deployment: edit, BaseRevision: draft.Revision}, true)
	if status != http.StatusOK {
		t.Fatalf("dry run = %d %s", status, body)
	}
	if plan := decodePlan(t, body); !plan.Restart || plan.DefaultApply == string(store.EditApplyNone) || plan.DefaultApply == "" {
		t.Fatalf("plan = %s, want a restart whose default replaces the instance", body)
	}

	for _, apply := range []string{"", string(store.EditApplyAll)} {
		status, body := putEditRefusingGrowth(t, h, dep.ID, dto.DeploymentEditRequest{Deployment: edit, BaseRevision: draft.Revision, Apply: apply})
		if status != http.StatusForbidden || strings.TrimSpace(body) != growthWire {
			t.Fatalf("apply %q = %d %s, want 403 %s", apply, status, body, growthWire)
		}
		if row := mustDeployment(t, st, dep.ID); row.QuickParams != before.QuickParams {
			t.Fatalf("apply %q: a refused edit wrote quick params %s", apply, row.QuickParams)
		}
		if slices.Contains(deploymentEventCodes(t, st, dep.ID), store.EventDeploymentEdited) {
			t.Fatalf("apply %q: a refused edit is on the timeline", apply)
		}
	}

	status, body = putEditRefusingGrowth(t, h, dep.ID, dto.DeploymentEditRequest{Deployment: edit, BaseRevision: draft.Revision, Apply: string(store.EditApplyNone)})
	if status != http.StatusOK {
		t.Fatalf("apply none = %d %s, want 200", status, body)
	}
	quick, _ := storedObject(mustDeployment(t, st, dep.ID).QuickParams)
	if quick["max_model_len"] != float64(4096) {
		t.Fatalf("apply none did not write the configuration: %v", quick)
	}
}
