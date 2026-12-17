package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/api/dto"
	"gpuworks.ai/gpuworks/internal/server/bus"
	"gpuworks.ai/gpuworks/internal/server/inferenceapi"
	"gpuworks.ai/gpuworks/internal/server/store"
	"gpuworks.ai/gpuworks/internal/testenv/memdb"
)

// A deployment created from a callable template that declares routes and a
// health probe stores both in its snapshot, where the gateway reads them,
// even when its model row already has operations of its own (inferred at
// registration or set by an earlier deployment), which replace the
// template's operations (ADR 0139).
func TestCreatedDeploymentKeepsTheTemplatesRoutesWhenTheModelHasOperations(t *testing.T) {
	st, err := store.Open(memdb.DSN(t, "deployment_routes_snapshot"), bus.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	args, _ := json.Marshal([]string{"--port", "${GPUWORKS_API_PORT}"})
	entrypoint, _ := json.Marshal([]string{"python3", "/opt/serve.py"})
	fixture := store.InferenceModel{
		ModelID: "demo/bianque", DisplayTitle: "Bianque", Source: "upstream", Architecture: "custom",
		Specs: []store.InferenceSpecRow{{
			Name: "own-interface", Scenario: "balanced", Engine: "callable", Image: "demo/bianque:1", Quantization: "fp32", WeightBytes: 1 << 30,
			WeightSources: `[{"provider":"huggingface","repo_id":"Demo/Bianque"}]`,
			GPUs:          `{"vendor":"nvidia"}`,
			Entrypoint:    string(entrypoint),
			Args:          string(args),
			APIContract:   `{"health_probe":"responds","operations":[],"routes":[{"name":"inference","path":"/api/v4/bianque-inference","upstream":"/api/v4/bianque-inference","methods":["POST"]}]}`,
		}},
	}
	if err := st.ReconcileInferenceCatalog([]store.InferenceModel{fixture}); err != nil {
		t.Fatal(err)
	}
	template, err := st.InferenceModelByModelID(fixture.ModelID)
	if err != nil {
		t.Fatal(err)
	}
	model, err := st.UpsertModel(&store.Model{Source: "huggingface", SourceID: "Demo/Bianque", Revision: "main", Name: "Demo/Bianque", WeightBytes: 1 << 30,
		Operations: `[{"type":"openai.chat","endpoint":"/v1/chat/completions","mode":"stream"}]`})
	if err != nil {
		t.Fatal(err)
	}
	launchConfigNode(t, st, "bianque-node")
	handler := &apiHandlers{d: Deps{Store: st}}
	body, _ := json.Marshal(dto.DeployRequest{
		Name: "bianque", ServedName: "bianque", TemplateID: template.ID, TemplateSpecSource: "upstream", TemplateSpecName: "own-interface",
		ModelID: model.ID, NodeUUID: "bianque-node", QuickParams: map[string]any{},
	})
	created := httptest.NewRecorder()
	handler.createDeployment(created, asDeploymentCaller(httptest.NewRequest(http.MethodPost, "/api/v1/deployments", strings.NewReader(string(body)))))
	if created.Code != http.StatusCreated {
		t.Fatalf("create = %d: %s", created.Code, created.Body.String())
	}
	deployments, err := st.ListDeployments()
	if err != nil || len(deployments) != 1 {
		t.Fatalf("deployments = %+v, error = %v", deployments, err)
	}
	routes := inferenceapi.DeploymentRoutes(&deployments[0])
	if len(routes) != 1 || routes[0].Path != "/api/v4/bianque-inference" {
		t.Fatalf("stored routes = %+v; snapshot %s", routes, deployments[0].CatalogSelectionSnapshot)
	}
	var snapshot struct {
		API inferenceapi.Contract `json:"api"`
	}
	if err := json.Unmarshal([]byte(deployments[0].CatalogSelectionSnapshot), &snapshot); err != nil || snapshot.API.HealthProbe != inferenceapi.HealthProbeResponds {
		t.Fatalf("stored health probe = %q (%v)", snapshot.API.HealthProbe, err)
	}
}
