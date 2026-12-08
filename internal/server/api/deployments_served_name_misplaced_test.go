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

type productRefusal struct {
	Code   string         `json:"code"`
	Params map[string]any `json:"params"`
}

func decodeRefusal(t *testing.T, body string) productRefusal {
	t.Helper()
	var refusal productRefusal
	if err := json.Unmarshal([]byte(body), &refusal); err != nil {
		t.Fatalf("%v: %s", err, body)
	}
	return refusal
}

// The name a deployment answers under is its served_name. Stated in
// quick_params, create and evaluate dropped it without a word: the
// deployment was stored under the model's name (and a second deployment of
// the model refused with SERVED_NAME_IN_USE), while an edit took it into
// the engine's argv under a public name that no longer matched (GWKS-618).
// Each is told where the name goes.
func TestServedModelNameInQuickParamsIsRefusedWithItsField(t *testing.T) {
	h, st := automaticPlacementFixture(t)
	modelID := automaticPlacementModel(t, st)
	for _, served := range []string{"", "auto-place", "alias-a"} {
		body := fmt.Sprintf(`{"name":"misplaced","model_id":%d,"engine":"vllm","image":"example/vllm:test","node_uuid":"auto-big","served_name":%q,"quick_params":{"served_model_name":"alias-b"}}`, modelID, served)
		t.Run("create served_name="+served, func(t *testing.T) {
			rec := httptest.NewRecorder()
			h.createDeployment(rec, asDeploymentCaller(httptest.NewRequest(http.MethodPost, "/api/v1/deployments", strings.NewReader(body))))
			refusal := decodeRefusal(t, rec.Body.String())
			if rec.Code != http.StatusBadRequest || refusal.Code != ErrorRequestFieldMisplaced ||
				refusal.Params["field"] != "quick_params.served_model_name" || refusal.Params["use"] != "served_name" {
				t.Fatalf("create = %d %s, want 400 %s naming served_name", rec.Code, rec.Body, ErrorRequestFieldMisplaced)
			}
		})
		t.Run("evaluate served_name="+served, func(t *testing.T) {
			rec := httptest.NewRecorder()
			h.evaluate(rec, httptest.NewRequest(http.MethodPost, "/api/v1/evaluate", strings.NewReader(body)))
			var preview dto.EvaluateResponse
			if err := json.Unmarshal(rec.Body.Bytes(), &preview); err != nil {
				t.Fatal(err)
			}
			found := false
			for _, fieldErr := range preview.Errors {
				if fieldErr.Field == "quick_params.served_model_name" && fieldErr.Code == ErrorRequestFieldMisplaced && fieldErr.Params["use"] == "served_name" {
					found = true
				}
			}
			if preview.OK || !found {
				t.Fatalf("evaluate = %d %s, want a %s field error on quick_params.served_model_name", rec.Code, rec.Body, ErrorRequestFieldMisplaced)
			}
		})
	}

	dep := editableDeployment(t, h, modelID)
	draft, _ := getDraft(t, h, dep.ID)
	edit := draft.Deployment
	edit.QuickParams = cloneAnyMap(edit.QuickParams)
	edit.QuickParams["served_model_name"] = "alias-b"
	for _, dryRun := range []bool{true, false} {
		status, body := putEdit(t, h, dep.ID, dto.DeploymentEditRequest{Deployment: edit, BaseRevision: draft.Revision}, dryRun)
		refusal := decodeRefusal(t, body)
		if status != http.StatusBadRequest || refusal.Code != ErrorRequestFieldMisplaced ||
			refusal.Params["field"] != "quick_params.served_model_name" || refusal.Params["use"] != "served_name" {
			t.Fatalf("edit (dry run %v) = %d %s, want 400 %s naming served_name", dryRun, status, body, ErrorRequestFieldMisplaced)
		}
	}
	if row, _ := st.GetDeployment(dep.ID); strings.Contains(row.QuickParams, "alias-b") {
		t.Fatalf("a refused edit was stored: %s", row.QuickParams)
	}
}

// A deployment created without an alias keeps the model's public name and
// stores that the engine answers under its default (the model mount). The
// draft does not state that marker - it is no request field - so the draft
// sent back unchanged, from the form or by hand, changes nothing and keeps
// the engine's name.
func TestAliaslessDeploymentDraftRoundTripsWithoutTheEngineNameMarker(t *testing.T) {
	h, st := automaticPlacementFixture(t)
	dep := editableDeployment(t, h, automaticPlacementModel(t, st))
	row, err := st.GetDeployment(dep.ID)
	if err != nil {
		t.Fatal(err)
	}
	if row.ServedName != "auto-place" || !strings.Contains(row.QuickParams, `"served_model_name":""`) {
		t.Fatalf("alias-less deployment stored served_name=%q quick_params=%s", row.ServedName, row.QuickParams)
	}
	draft, raw := getDraft(t, h, dep.ID)
	if strings.Contains(raw, "served_model_name") {
		t.Fatalf("the draft states the engine name marker: %s", raw)
	}
	status, body := putEdit(t, h, dep.ID, dto.DeploymentEditRequest{Deployment: draft.Deployment, BaseRevision: draft.Revision}, false)
	if status != http.StatusOK || len(decodeEditResult(t, body).Plan.Changes) != 0 {
		t.Fatalf("unchanged draft = %d %s", status, body)
	}
	edit := withExtra(withRouting(draft.Deployment, deploy.Failover), "--custom-flag x")
	status, body = putEdit(t, h, dep.ID, dto.DeploymentEditRequest{Deployment: edit, BaseRevision: draft.Revision}, false)
	if status != http.StatusOK {
		t.Fatalf("edit = %d %s", status, body)
	}
	after, err := st.GetDeployment(dep.ID)
	if err != nil {
		t.Fatal(err)
	}
	var quick deploy.LaunchConfig
	if err := json.Unmarshal([]byte(after.QuickParams), &quick); err != nil {
		t.Fatal(err)
	}
	engine, _ := deploy.SelectEngine(after.Engine)
	launch := engine.Build(deploy.Params{ModelPath: "/model", ServedName: after.ServedName, Quick: quick})
	if got := deploy.ServedModelName(proto.ResolvedLaunch{Entrypoint: launch.Entrypoint, Argv: launch.Argv}); got != "/model" {
		t.Fatalf("after an edit the engine answers as %q, want the model mount; quick_params=%s", got, after.QuickParams)
	}
}

// Before the key was refused, an edit could store an engine name of its own
// in quick_params.served_model_name, behind a served_name that no longer
// matched it. The draft does not state the key, so such a row is repaired by
// an edit that unsets it: the engine is then named after served_name again.
// Unsetting it is an edit's only; a create has nothing stored to unset.
func TestEditUnsetsAServedModelNameAnOlderServerStored(t *testing.T) {
	h, st := automaticPlacementFixture(t)
	modelID := automaticPlacementModel(t, st)
	dep := editableDeployment(t, h, modelID)
	if err := st.DB().Model(&store.Deployment{}).Where("id = ?", dep.ID).
		Update("quick_params", `{"dtype":"auto","gpu_memory_utilization":0.9,"served_model_name":"alias-old"}`).Error; err != nil {
		t.Fatal(err)
	}
	draft, raw := getDraft(t, h, dep.ID)
	if strings.Contains(raw, "alias-old") {
		t.Fatalf("the draft states the stored engine name: %s", raw)
	}
	edit := draft.Deployment
	edit.QuickParamsUnset = []string{"served_model_name"}
	// The edit's preview takes the same request.
	preview, err := json.Marshal(edit)
	if err != nil {
		t.Fatal(err)
	}
	if wire := evaluateWire(t, h, fmt.Sprintf(`%s,"deployment_id":%d}`, strings.TrimSuffix(string(preview), "}"), dep.ID)); strings.Contains(string(wire["errors"]), "quick_params_unset") {
		t.Fatalf("edit preview errors = %s", wire["errors"])
	}
	status, body := putEdit(t, h, dep.ID, dto.DeploymentEditRequest{Deployment: edit, BaseRevision: draft.Revision}, false)
	if status != http.StatusOK {
		t.Fatalf("edit unsetting served_model_name = %d %s", status, body)
	}
	if changes := decodeEditResult(t, body).Plan.Changes; len(changes) != 1 || changes[0].Field != "quick_params.served_model_name" || changes[0].From != "alias-old" {
		t.Fatalf("changes = %+v, want the stored engine name removed", changes)
	}
	row, err := st.GetDeployment(dep.ID)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(row.QuickParams, "served_model_name") {
		t.Fatalf("quick_params after the edit = %s", row.QuickParams)
	}
	var quick deploy.LaunchConfig
	if err := json.Unmarshal([]byte(row.QuickParams), &quick); err != nil {
		t.Fatal(err)
	}
	engine, _ := deploy.SelectEngine(row.Engine)
	launch := engine.Build(deploy.Params{ModelPath: "/model", ServedName: row.ServedName, Quick: quick})
	if got := deploy.ServedModelName(proto.ResolvedLaunch{Entrypoint: launch.Entrypoint, Argv: launch.Argv}); got != row.ServedName {
		t.Fatalf("engine answers as %q, want served_name %q", got, row.ServedName)
	}

	body = fmt.Sprintf(`{"name":"unset-create","model_id":%d,"engine":"vllm","image":"example/vllm:test","node_uuid":"auto-big","quick_params_unset":["served_model_name"]}`, modelID)
	rec := httptest.NewRecorder()
	h.createDeployment(rec, asDeploymentCaller(httptest.NewRequest(http.MethodPost, "/api/v1/deployments", strings.NewReader(body))))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("create unsetting served_model_name = %d %s, want 400", rec.Code, rec.Body)
	}
}
