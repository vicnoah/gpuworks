package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/api/dto"
	"gpuworks.ai/gpuworks/internal/server/messages"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// A deployment's own container limits travel as container_resources (ADR 0121
// decision 12): {cpu_millis, memory_bytes}, each 0 to inherit the template's
// and then the site default, -1 for an explicit no limit, or a positive
// amount. The evaluation shows what the launch resolved and where each value
// came from; create stores the layer; the draft gives it back; an edit, and
// the preview of one, that leaves it out keeps it, one that states it replaces
// it, and anything below -1 is refused with CONTAINER_LIMIT_INVALID.
func TestDeploymentContainerResourcesRequestContract(t *testing.T) {
	encoded, err := json.Marshal(dto.ContainerResourcesRequest{CPUMillis: 0, MemoryBytes: -1})
	if err != nil || string(encoded) != `{"cpu_millis":0,"memory_bytes":-1}` {
		t.Fatalf("request wire = %s err=%v", encoded, err)
	}
	var decoded dto.DeployRequest
	if err := json.Unmarshal([]byte(`{"container_resources":{"memory_bytes":17179869184}}`), &decoded); err != nil ||
		decoded.ContainerResources == nil || *decoded.ContainerResources != (dto.ContainerResourcesRequest{MemoryBytes: 16 << 30}) {
		t.Fatalf("decoded = %+v err=%v", decoded.ContainerResources, err)
	}

	h, st := automaticPlacementFixture(t)
	if err := st.SetContainerResourcePolicy(store.ContainerResourcePolicy{CPUPerCardMillis: 4000, MemoryPerCardBytes: 32 << 30}); err != nil {
		t.Fatal(err)
	}
	modelID := automaticPlacementModel(t, st)
	request := func(name, extra string) string {
		return fmt.Sprintf(`{"name":%q,"served_name":%q,"model_id":%d,"engine":"vllm","image":"example/vllm:test","node_uuid":"auto-big","quick_params":{}%s}`, name, name, modelID, extra)
	}

	t.Run("evaluate", func(t *testing.T) {
		for _, tc := range []struct{ name, extra, want string }{
			{"set", `,"container_resources":{"cpu_millis":2000,"memory_bytes":17179869184}`,
				`{"cpu_millis":2000,"memory_bytes":17179869184,"cpu_source":"deployment","memory_source":"deployment"}`},
			{"explicit none", `,"container_resources":{"cpu_millis":0,"memory_bytes":-1}`,
				`{"cpu_millis":4000,"memory_bytes":0,"cpu_source":"site_default","memory_source":"deployment"}`},
			{"omitted", ``,
				`{"cpu_millis":4000,"memory_bytes":34359738368,"cpu_source":"site_default","memory_source":"site_default"}`},
			{"none at all", `,"container_resources":{"cpu_millis":-1,"memory_bytes":-1}`, ``},
		} {
			status, raw := evaluateForFieldErrors(t, h, request("evaluated", tc.extra))
			if status != http.StatusOK {
				t.Fatalf("%s: status = %d", tc.name, status)
			}
			if errs := fieldErrorsOf(t, raw); len(errs) != 0 {
				t.Fatalf("%s: errors = %+v", tc.name, errs)
			}
			if got := string(raw["resources"]); got != tc.want {
				t.Errorf("%s: resources = %s, want %s", tc.name, got, tc.want)
			}
		}
		status, raw := evaluateForFieldErrors(t, h, request("evaluated", `,"container_resources":{"cpu_millis":-2,"memory_bytes":0}`))
		errs := fieldErrorsOf(t, raw)
		if status != http.StatusOK || len(errs) != 1 || errs[0].Field != "container_resources" || errs[0].Code != messages.ErrorContainerLimitInvalid ||
			errs[0].Params["resource"] != "cpu" || errs[0].Params["value"] != float64(-2) {
			t.Fatalf("invalid limit: status %d errors %+v", status, errs)
		}
	})

	create := func(t *testing.T, name, extra string) (int, map[string]any) {
		t.Helper()
		rec := httptest.NewRecorder()
		h.createDeployment(rec, asDeploymentCaller(httptest.NewRequest(http.MethodPost, "/api/v1/deployments", strings.NewReader(request(name, extra)))))
		var out map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("body is not JSON: %s", rec.Body)
		}
		return rec.Code, out
	}
	stored := func(t *testing.T, out map[string]any) *store.Deployment {
		t.Helper()
		row, err := st.GetDeployment(uint(out["id"].(float64)))
		if err != nil {
			t.Fatal(err)
		}
		return row
	}

	t.Run("create and draft", func(t *testing.T) {
		status, out := create(t, "refused", `,"container_resources":{"cpu_millis":0,"memory_bytes":-3}`)
		if status != http.StatusBadRequest || out["code"] != messages.ErrorContainerLimitInvalid {
			t.Fatalf("invalid create = %d %v", status, out)
		}
		if stored, err := st.DeploymentsByServedName(store.DefaultTenantID, "refused"); err != nil || len(stored) != 0 {
			t.Fatalf("a refused create stored the deployment: %v, %v", stored, err)
		}
		for _, tc := range []struct {
			name, extra   string
			cpu, memory   int64
			draftFragment string
		}{
			{"limited", `,"container_resources":{"cpu_millis":2000,"memory_bytes":17179869184}`, 2000, 16 << 30, `"container_resources":{"cpu_millis":2000,"memory_bytes":17179869184}`},
			{"unlimited", `,"container_resources":{"cpu_millis":-1,"memory_bytes":0}`, -1, 0, `"container_resources":{"cpu_millis":-1,"memory_bytes":0}`},
			{"inherits", ``, 0, 0, ``},
		} {
			status, out := create(t, tc.name, tc.extra)
			if status != http.StatusCreated {
				t.Fatalf("%s: create = %d %v", tc.name, status, out)
			}
			row := stored(t, out)
			if row.CPULimitMillis != tc.cpu || row.MemoryLimitBytes != tc.memory {
				t.Fatalf("%s: stored cpu %d memory %d", tc.name, row.CPULimitMillis, row.MemoryLimitBytes)
			}
			_, raw := getDraft(t, h, row.ID)
			if tc.draftFragment == "" {
				if strings.Contains(raw, "container_resources") {
					t.Fatalf("%s: a deployment that states no limits has them in its draft: %s", tc.name, raw)
				}
			} else if !strings.Contains(raw, tc.draftFragment) {
				t.Fatalf("%s: draft lacks %s\n%s", tc.name, tc.draftFragment, raw)
			}
		}
	})

	t.Run("edit", func(t *testing.T) {
		status, out := create(t, "edited-limits", `,"container_resources":{"cpu_millis":2000,"memory_bytes":17179869184}`)
		if status != http.StatusCreated {
			t.Fatalf("create = %d %v", status, out)
		}
		id := stored(t, out).ID

		// The edit form's preview names the deployment and leaves the field
		// out when the user has not touched it: it shows the limits the edit
		// would keep, the deployment's own, not the site default.
		status, raw := evaluateForFieldErrors(t, h, request("edited-limits", fmt.Sprintf(`,"deployment_id":%d`, id)))
		if status != http.StatusOK || len(fieldErrorsOf(t, raw)) != 0 {
			t.Fatalf("edit preview = %d %s", status, raw["errors"])
		}
		if got, want := string(raw["resources"]), `{"cpu_millis":2000,"memory_bytes":17179869184,"cpu_source":"deployment","memory_source":"deployment"}`; got != want {
			t.Fatalf("edit preview resources = %s, want %s", got, want)
		}

		// A client that does not know the field leaves it out: nothing changes.
		draft, _ := getDraft(t, h, id)
		unaware := draft.Deployment
		unaware.ContainerResources = nil
		status, body := putEdit(t, h, id, dto.DeploymentEditRequest{Deployment: unaware, BaseRevision: draft.Revision}, true)
		if status != http.StatusOK || len(decodePlan(t, body).Changes) != 0 {
			t.Fatalf("an edit without the field = %d %s", status, body)
		}

		// Stating it replaces it: memory explicitly unlimited, CPU back to
		// inheriting. A limit applies when a container is created, so both
		// are restart changes.
		edit := draft.Deployment
		edit.ContainerResources = &dto.ContainerResourcesRequest{CPUMillis: 0, MemoryBytes: -1}
		status, body = putEdit(t, h, id, dto.DeploymentEditRequest{Deployment: edit, BaseRevision: draft.Revision, Apply: string(store.EditApplyNone)}, false)
		if status != http.StatusOK {
			t.Fatalf("edit = %d %s", status, body)
		}
		changes := map[string]dto.DeploymentChange{}
		for _, change := range decodeEditResult(t, body).Plan.Changes {
			changes[change.Field] = change
		}
		if c := changes["container_resources.cpu_millis"]; c.Layer != dto.DeploymentChangeRestart || c.From != "2000" || c.To != "0" {
			t.Fatalf("cpu change = %+v (%s)", c, body)
		}
		if c := changes["container_resources.memory_bytes"]; c.Layer != dto.DeploymentChangeRestart || c.From != "17179869184" || c.To != "-1" {
			t.Fatalf("memory change = %+v (%s)", c, body)
		}
		row, err := st.GetDeployment(id)
		if err != nil || row.CPULimitMillis != 0 || row.MemoryLimitBytes != -1 {
			t.Fatalf("after the edit: %+v err=%v", row, err)
		}

		// An invalid value is refused and nothing is written.
		draft, _ = getDraft(t, h, id)
		edit = draft.Deployment
		edit.ContainerResources = &dto.ContainerResourcesRequest{CPUMillis: -5}
		status, body = putEdit(t, h, id, dto.DeploymentEditRequest{Deployment: edit, BaseRevision: draft.Revision}, false)
		if status != http.StatusBadRequest || !strings.Contains(body, messages.ErrorContainerLimitInvalid) {
			t.Fatalf("invalid edit = %d %s", status, body)
		}
		if row, err := st.GetDeployment(id); err != nil || row.CPULimitMillis != 0 || row.MemoryLimitBytes != -1 {
			t.Fatalf("a refused edit wrote %+v err=%v", row, err)
		}
	})
}
