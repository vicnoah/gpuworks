package api

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/api/dto"
	"gpuworks.ai/gpuworks/internal/server/bus"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// A template's --speculative-config carries three dictionary keys at once, so
// the server keeps it whole in the deployment's template snapshot and
// quick_params names none of them. The draft lists them as the template's, and
// the deploy form leaves them unstated (ui/src/pages/deploy/deployDraftValues.ts)
// instead of clearing them: neither an edit nor a clone removes them. These
// requests have that shape.
func TestATemplatesSharedFlagSurvivesAnEditAndAClone(t *testing.T) {
	st, err := store.Open("file:template_shared_flag?mode=memory&cache=shared", bus.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	// The dspark spec of the release catalog.
	speculative := `{"method":"dspark","num_speculative_tokens":7,"draft_sample_method":"probabilistic"}`
	args, err := json.Marshal([]string{"--reasoning-parser", "qwen3", "--speculative-config", speculative})
	if err != nil {
		t.Fatal(err)
	}
	fixture := store.InferenceModel{
		ModelID: "acme/shared-flag", DisplayTitle: "Shared flag", Source: "upstream", Architecture: "llama", ContextLength: 8192,
		Specs: []store.InferenceSpecRow{{
			Name: "shared-flag-template", Scenario: "balanced", Engine: "vllm", Image: "vllm/vllm-openai:latest", Quantization: "bf16", WeightBytes: 4 << 30,
			WeightSources: `[{"provider":"huggingface","repo_id":"Acme/Shared-Flag"}]`,
			GPUs:          `{"vendor":"nvidia","cc":">=9.0"}`,
			Args:          string(args),
		}},
	}
	if err := st.ReconcileInferenceCatalog([]store.InferenceModel{fixture}); err != nil {
		t.Fatal(err)
	}
	template, err := st.InferenceModelByModelID(fixture.ModelID)
	if err != nil {
		t.Fatal(err)
	}
	model, err := st.UpsertModel(&store.Model{Source: "huggingface", SourceID: "Acme/Shared-Flag", Revision: "main", Name: "Acme/Shared-Flag", WeightBytes: 4 << 30})
	if err != nil {
		t.Fatal(err)
	}
	launchConfigNode(t, st, "shared-flag-node")
	h := &apiHandlers{d: Deps{Store: st}}
	create := func(req dto.DeployRequest) dto.Deployment {
		t.Helper()
		body, err := json.Marshal(req)
		if err != nil {
			t.Fatal(err)
		}
		rec := httptest.NewRecorder()
		h.createDeployment(rec, asDeploymentCaller(httptest.NewRequest(http.MethodPost, "/api/v1/deployments", strings.NewReader(string(body)))))
		if rec.Code != http.StatusCreated {
			t.Fatalf("create %s = %d %s", req.Name, rec.Code, rec.Body)
		}
		var created dto.Deployment
		if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
			t.Fatal(err)
		}
		return created
	}

	// The deployer cleared the template's reasoning parser when creating.
	dep := create(dto.DeployRequest{
		Name: "shared-flag", TemplateID: template.ID, TemplateSpecSource: "upstream", TemplateSpecName: "shared-flag-template",
		ModelID: model.ID, NodeUUID: "shared-flag-node", QuickParams: map[string]any{}, QuickParamsUnset: []string{"reasoning_parser"},
	})
	stopped := httptest.NewRecorder()
	h.stopDeployment(stopped, withID(asDeploymentCaller(httptest.NewRequest(http.MethodPost, "/stop", nil)), dep.ID))
	if stopped.Code != http.StatusOK {
		t.Fatalf("stop = %d %s", stopped.Code, stopped.Body)
	}
	original, err := st.GetDeployment(dep.ID)
	if err != nil {
		t.Fatal(err)
	}
	draft, raw := getDraft(t, h, dep.ID)
	for _, key := range []string{"speculative_algorithm", "speculative_draft_model", "speculative_tokens", "reasoning_parser"} {
		if _, stated := draft.Deployment.QuickParams[key]; stated {
			t.Fatalf("draft states %s: %v", key, draft.Deployment.QuickParams)
		}
	}
	// The wire form the deploy form reads: the shared flag's keys, the draft
	// model's included though dspark does not set it, and not the parser,
	// which is a key of its own.
	var wire map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &wire); err != nil {
		t.Fatal(err)
	}
	if got, want := string(wire["template_param_keys"]), `["speculative_algorithm","speculative_draft_model","speculative_tokens"]`; got != want {
		t.Fatalf("template_param_keys = %s, want %s", got, want)
	}
	if empty, err := json.Marshal(dto.DeploymentDraft{}); err != nil || strings.Contains(string(empty), "template_param_keys") {
		t.Fatalf("a draft whose template keeps no shared flag = %s (%v), want the field omitted", empty, err)
	}

	// The edit changes the context length and removes nothing.
	edit := dto.DeploymentEditRequest{BaseRevision: draft.Revision, Deployment: draft.Deployment}
	edit.Deployment.QuickParams = maps.Clone(draft.Deployment.QuickParams)
	edit.Deployment.QuickParams["max_model_len"] = 4096
	// A deployer who clears one of the shared flag's keys is still refused.
	cleared := edit
	cleared.Deployment.QuickParamsUnset = []string{"speculative_tokens"}
	if status, body := putEdit(t, h, dep.ID, cleared, true); status != http.StatusBadRequest || !strings.Contains(body, "LAUNCH_CONFIG_UNSET_CONFLICT") {
		t.Fatalf("clearing speculative_tokens = %d %s, want the unset conflict", status, body)
	}
	status, body := putEdit(t, h, dep.ID, edit, true)
	if status != http.StatusOK {
		t.Fatalf("dry run = %d %s", status, body)
	}
	if plan := decodePlan(t, body); len(plan.Changes) != 1 || plan.Changes[0].Field != "quick_params.max_model_len" {
		t.Fatalf("plan = %s, want max_model_len alone", body)
	}
	if status, body := putEdit(t, h, dep.ID, edit, false); status != http.StatusOK {
		t.Fatalf("edit = %d %s", status, body)
	}
	edited, err := st.GetDeployment(dep.ID)
	if err != nil {
		t.Fatal(err)
	}
	if edited.CatalogSelectionSnapshot != original.CatalogSelectionSnapshot {
		t.Fatalf("the edit changed the template snapshot:\nbefore %s\nafter  %s", original.CatalogSelectionSnapshot, edited.CatalogSelectionSnapshot)
	}

	// The clone reads the template again: it removes the parser the
	// deployment removed, and keeps the speculative configuration.
	clone := draft.Deployment
	clone.Name, clone.ServedName = "shared-flag-clone", "shared-flag-clone"
	clone.QuickParamsUnset = []string{"reasoning_parser"}
	copied, err := st.GetDeployment(create(clone).ID)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(copied.QuickParams, "reasoning_parser") {
		t.Fatalf("the clone revived the removed parser: %s", copied.QuickParams)
	}
	if !strings.Contains(copied.CatalogSelectionSnapshot, "--speculative-config") || strings.Contains(copied.CatalogSelectionSnapshot, "--reasoning-parser") {
		t.Fatalf("clone snapshot = %s", copied.CatalogSelectionSnapshot)
	}
}
