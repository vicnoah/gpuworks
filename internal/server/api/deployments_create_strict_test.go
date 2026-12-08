package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// A create, an evaluation or a clone that carries a key its request does not
// take is refused by that key, and nothing is created; the same request
// without it goes through. The deploy form's own names for the PD shape
// (pd_mode, pd_roles: GWKS-543) are such keys: a PD deployment is asked for
// as placement.pd, and a create that carried them was deployed as an
// ordinary one. The old top-level placement and PD fields are refused
// individually as well (GWKS-571).
func TestDeploymentWritesRefuseKeysTheyDoNotTake(t *testing.T) {
	h, st := automaticPlacementFixture(t)
	modelID := automaticPlacementModel(t, st)
	valid := fmt.Sprintf(`{"name":"strict","model_id":%d,"engine":"vllm","image":"example/vllm:test","node_uuid":"auto-big","quick_params":{}`, modelID)
	for _, tc := range []struct {
		name, extra, code, field string
	}{
		{"PD as the form names it", `,"pd_mode":"vllm-ppu-mooncake","pd_roles":{"prefill":{"tp":1,"units":[]},"decode":{"tp":1,"units":[]}}`, ErrorRequestFieldUnknown, "pd_mode"},
		{"legacy node selection mode", `,"node_selection_mode":"pd"`, ErrorRequestFieldUnknown, "node_selection_mode"},
		{"legacy PD fallback", `,"pd_fallback":"fail"`, ErrorRequestFieldUnknown, "pd_fallback"},
		{"legacy PD roles on their own", `,"pd_roles":{"prefill":{"tp":1,"units":[]},"decode":{"tp":1,"units":[]}}`, ErrorRequestFieldUnknown, "pd_roles"},
		{"a read-model field", `,"sleep_wakes_on_request":true`, ErrorRequestFieldUnknown, "sleep_wakes_on_request"},
		{"a retired model source key", `,"model_source":{"kind":"public"}`, ErrorRequestFieldUnknown, "model_source.kind"},
		{"a wrong type", `,"replicas":"2"`, ErrorRequestFieldType, "replicas"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := valid + tc.extra + "}"
			for route, handler := range map[string]http.HandlerFunc{"/api/v1/deployments": withDeploymentCaller(h.createDeployment), "/api/v1/evaluate": h.evaluate} {
				rec := httptest.NewRecorder()
				handler(rec, httptest.NewRequest(http.MethodPost, route, strings.NewReader(body)))
				var refusal struct {
					Code   string         `json:"code"`
					Params map[string]any `json:"params"`
				}
				if err := json.Unmarshal(rec.Body.Bytes(), &refusal); err != nil {
					t.Fatal(err)
				}
				if rec.Code != http.StatusBadRequest || refusal.Code != tc.code || refusal.Params["field"] != tc.field {
					t.Fatalf("POST %s = %d %s, want 400 %s on %s", route, rec.Code, rec.Body, tc.code, tc.field)
				}
			}
			if deployments, err := st.ListDeployments(); err != nil || len(deployments) != 0 {
				t.Fatalf("a refused create stored %d deployments (%v)", len(deployments), err)
			}
		})
	}
	evaluated := httptest.NewRecorder()
	h.evaluate(evaluated, httptest.NewRequest(http.MethodPost, "/api/v1/evaluate", strings.NewReader(valid+`,"deployment_id":0}`)))
	if evaluated.Code != http.StatusOK {
		t.Fatalf("evaluate of the valid request = %d %s", evaluated.Code, evaluated.Body)
	}
	created := httptest.NewRecorder()
	h.createDeployment(created, asDeploymentCaller(httptest.NewRequest(http.MethodPost, "/api/v1/deployments", strings.NewReader(valid+"}"))))
	if created.Code != http.StatusCreated {
		t.Fatalf("create of the valid request = %d %s", created.Code, created.Body)
	}
	var dep struct {
		ID uint `json:"id"`
	}
	if err := json.Unmarshal(created.Body.Bytes(), &dep); err != nil {
		t.Fatal(err)
	}

	clone := func(body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		h.cloneDeployment(rec, asDeploymentCaller(withID(httptest.NewRequest(http.MethodPost, "/api/v1/deployments/x/clone", strings.NewReader(body)), dep.ID)))
		return rec
	}
	if rec := clone(`{"name":"copy","replicas":3}`); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"code":"REQUEST_FIELD_UNKNOWN"`) || !strings.Contains(rec.Body.String(), `"field":"replicas"`) {
		t.Fatalf("clone with replicas = %d %s", rec.Code, rec.Body)
	}
	for _, body := range []string{``, `{"name":"copy"}`} {
		if rec := clone(body); rec.Code != http.StatusCreated {
			t.Fatalf("clone %q = %d %s", body, rec.Code, rec.Body)
		}
	}
}
