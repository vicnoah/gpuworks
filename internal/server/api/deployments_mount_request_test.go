package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/api/dto"
	"gpuworks.ai/gpuworks/internal/server/store"
)

func TestDeploymentMountRequestsNameMisplacedFields(t *testing.T) {
	h, st := automaticPlacementFixture(t)
	modelID := automaticPlacementModel(t, st)
	dep := editableDeployment(t, h, modelID)
	for _, tc := range []struct{ name, overrides, field, use string }{
		{"mounts", `{"mounts":[{"storage":"no-such-storage","container_path":"/data","read_only":true}]}`, "container_overrides.mounts", "container_overrides.extra_mounts"},
		{"storage", `{"extra_mounts":[{"storage":"no-such-storage","host_path":"/srv/data","container_path":"/data"}]}`, "container_overrides.extra_mounts[0].storage", "container_overrides.extra_mounts[0].host_path"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := fmt.Sprintf(`{"model_id":%d,"node_uuid":"auto-big","engine":"vllm","served_name":%q,"container_overrides":%s}`, modelID, "bad-"+tc.name, tc.overrides)
			status, preview := evaluateForFieldErrors(t, h, body)
			fields := fieldErrorsOf(t, preview)
			if status != http.StatusOK || string(preview["ok"]) != "false" || len(fields) != 1 || fields[0].Field != tc.field ||
				fields[0].Code != ErrorRequestFieldMisplaced || fields[0].Params["use"] != tc.use {
				t.Errorf("evaluate = %d ok=%s errors=%+v, want %s on %s", status, preview["ok"], fields, ErrorRequestFieldMisplaced, tc.field)
			}
			create := httptest.NewRecorder()
			h.createDeployment(create, asDeploymentCaller(httptest.NewRequest(http.MethodPost, "/api/v1/deployments", strings.NewReader(body))))
			refusal := decodeRefusal(t, create.Body.String())
			if create.Code != http.StatusBadRequest || refusal.Code != ErrorRequestFieldMisplaced || refusal.Params["field"] != tc.field || refusal.Params["use"] != tc.use {
				t.Errorf("create = %d code=%s params=%+v, want %s on %s", create.Code, refusal.Code, refusal.Params, ErrorRequestFieldMisplaced, tc.field)
			}
			draft, _ := getDraft(t, h, dep.ID)
			edit := draft.Deployment
			edit.ContainerOverrides = nil
			if err := json.Unmarshal([]byte(tc.overrides), &edit.ContainerOverrides); err != nil {
				t.Fatal(err)
			}
			for _, dryRun := range []bool{true, false} {
				status, body := putEdit(t, h, dep.ID, dto.DeploymentEditRequest{Deployment: edit, BaseRevision: draft.Revision}, dryRun)
				refusal := decodeRefusal(t, body)
				if status != http.StatusBadRequest || refusal.Code != ErrorRequestFieldMisplaced ||
					refusal.Params["field"] != "deployment."+tc.field || refusal.Params["use"] != "deployment."+tc.use {
					t.Errorf("edit dry_run=%v = %d code=%s params=%+v", dryRun, status, refusal.Code, refusal.Params)
				}
			}
		})
	}
}

func TestLegacyMountDraftCanBeEdited(t *testing.T) {
	h, st := automaticPlacementFixture(t)
	dep := editableDeployment(t, h, automaticPlacementModel(t, st))
	const legacy = `{"mounts":[{"storage":"models-nfs","container_path":"/ignored"}],"extra_mounts":[{"storage":"legacy","host_path":"/srv/data","container_path":"/data"}]}`
	if err := st.DB().Model(&store.Deployment{}).Where("id = ?", dep.ID).Update("container_overrides", legacy).Error; err != nil {
		t.Fatal(err)
	}
	draft, _ := getDraft(t, h, dep.ID)
	const effective = `{"extra_mounts":[{"host_path":"/srv/data","container_path":"/data"}]}`
	if !sameJSON(draft.Deployment.ContainerOverrides, effective) {
		t.Fatalf("draft overrides = %+v, want %s", draft.Deployment.ContainerOverrides, effective)
	}
	// The console sends writable mount rows with read_only explicitly false.
	draft.Deployment.ContainerOverrides["extra_mounts"].([]any)[0].(map[string]any)["read_only"] = false
	previewBody, err := json.Marshal(dto.EvaluateRequest{DeployRequest: draft.Deployment, DeploymentID: dep.ID})
	if err != nil {
		t.Fatal(err)
	}
	status, preview := evaluateForFieldErrors(t, h, string(previewBody))
	if status != http.StatusOK || string(preview["ok"]) != "true" {
		t.Fatalf("legacy edit preview = %d ok=%s errors=%+v", status, preview["ok"], fieldErrorsOf(t, preview))
	}
	status, body := putEdit(t, h, dep.ID, dto.DeploymentEditRequest{Deployment: draft.Deployment, BaseRevision: draft.Revision}, false)
	if status != http.StatusOK || len(decodeEditResult(t, body).Plan.Changes) != 0 {
		t.Fatalf("unchanged legacy edit = %d %s", status, body)
	}
	row, err := st.GetDeployment(dep.ID)
	if err != nil || row.ContainerOverrides != legacy || row.RestartRequestedAt != nil || row.TemplateDeviated {
		t.Fatalf("legacy draft round trip: row=%+v err=%v", row, err)
	}

	draft.Deployment.ContainerOverrides["env"] = map[string]string{"NEW_FLAG": "1"}
	status, body = putEdit(t, h, dep.ID, dto.DeploymentEditRequest{Deployment: draft.Deployment, BaseRevision: draft.Revision}, false)
	if status != http.StatusOK {
		t.Fatalf("legacy edit with env = %d %s", status, body)
	}
	changes := decodeEditResult(t, body).Plan.Changes
	if len(changes) != 1 || changes[0].Field != "container_overrides.env.NEW_FLAG" || !changes[0].Masked {
		t.Fatalf("legacy edit with env changes = %+v, want only the masked env change", changes)
	}
	row, err = st.GetDeployment(dep.ID)
	const edited = `{"env":{"NEW_FLAG":"1"},"extra_mounts":[{"host_path":"/srv/data","container_path":"/data","read_only":false}]}`
	if err != nil || !sameJSON(row.ContainerOverrides, edited) {
		t.Fatalf("legacy edit with env: row=%+v err=%v, want overrides %s", row, err, edited)
	}
}
