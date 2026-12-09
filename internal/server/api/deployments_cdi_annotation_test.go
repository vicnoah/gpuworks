package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/deployment"
	"gpuworks.ai/gpuworks/internal/server/messages"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// An annotation among a deployment's own docker args whose key asks for CDI
// devices (cdi.k8s.io/<name>, nvidia.cdi.k8s.io/<name>, any case, after
// "=", a space or as the next argument), or a label with such a key (nerdctl
// passes labels on as annotations), is host access (ADR 0129 decision 2):
// refused while container_host_access is off, accepted with
// DOCKER_ARG_HOST_ACCESS while it is on. Any other annotation is accepted
// either way and warned about with DOCKER_ARG_ANNOTATION.
//
//	go test -timeout 40m ./internal/server/api/ -run TestDeploymentCDIAnnotation
func TestDeploymentCDIAnnotation(t *testing.T) {
	h, st := automaticPlacementFixture(t)
	modelID := automaticPlacementModel(t, st)
	request := func(name, dockerArgs string) string {
		return fmt.Sprintf(`{"name":%q,"served_name":%q,"model_id":%d,"engine":"vllm","image":"example/vllm:test","node_uuid":"auto-big","quick_params":{},"container_overrides":{"docker_args":%s}}`, name, name, modelID, dockerArgs)
	}
	allow := func(t *testing.T, on bool) {
		t.Helper()
		if err := st.SetSecurityPolicy(store.SecurityPolicy{ContainerHostAccess: on}); err != nil {
			t.Fatal(err)
		}
	}
	create := func(t *testing.T, body string) (int, map[string]any) {
		t.Helper()
		rec := httptest.NewRecorder()
		h.createDeployment(rec, asDeploymentCaller(httptest.NewRequest(http.MethodPost, "/api/v1/deployments", strings.NewReader(body))))
		var out map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("body is not JSON: %s", rec.Body)
		}
		return rec.Code, out
	}
	warningsOf := func(t *testing.T, raw map[string]json.RawMessage) []string {
		t.Helper()
		var warnings []messages.Warning
		if err := json.Unmarshal(raw["warnings"], &warnings); err != nil {
			t.Fatalf("warnings %s: %v", raw["warnings"], err)
		}
		var got []string
		for _, w := range warnings {
			switch w.Code {
			case messages.WarningDockerArgHostAccess:
				got = append(got, fmt.Sprintf("%s %v %v", w.Code, w.Params["arg"], w.Params["option"]))
			case messages.WarningDockerArgAnnotation:
				got = append(got, fmt.Sprintf("%s %v", w.Code, w.Params["arg"]))
			}
		}
		return got
	}
	const devices = `["--annotation","cdi.k8s.io/x=nvidia.com/gpu=all","--annotation=NVIDIA.CDI.K8S.IO/y=nvidia.com/gpu=all","-l","cdi.k8s.io/z=nvidia.com/gpu=all","--annotation=io.example/trace=on"]`
	const plain = `["--annotation","io.example/trace=on"]`

	t.Run("refused by default", func(t *testing.T) {
		allow(t, false)
		status, raw := evaluateForFieldErrors(t, h, request("evaluated", devices))
		if status != http.StatusOK || string(raw["ok"]) != "false" {
			t.Fatalf("evaluate = %d ok=%s", status, raw["ok"])
		}
		var refused []string
		for _, e := range fieldErrorsOf(t, raw) {
			if e.Code != messages.ErrorDockerArgHostAccessRefused || e.Field != deployment.FieldContainerDocker {
				t.Fatalf("unexpected error %+v", e)
			}
			refused = append(refused, fmt.Sprintf("%v %v", e.Params["arg"], e.Params["option"]))
		}
		if want := []string{"--annotation --annotation", "--annotation=NVIDIA.CDI.K8S.IO/y=nvidia.com/gpu=all --annotation", "-l --label"}; !slices.Equal(refused, want) {
			t.Fatalf("refusals = %v, want %v", refused, want)
		}
		if got, want := warningsOf(t, raw), []string{"DOCKER_ARG_ANNOTATION --annotation=io.example/trace=on"}; !slices.Equal(got, want) {
			t.Fatalf("warnings = %v, want %v", got, want)
		}
		status, out := create(t, request("refused", devices))
		params, _ := out["params"].(map[string]any)
		if status != http.StatusBadRequest || out["code"] != messages.ErrorDockerArgHostAccessRefused || params["arg"] != "--annotation" || params["option"] != "--annotation" {
			t.Fatalf("create = %d %v", status, out)
		}
		if stored, err := st.DeploymentsByServedName(store.DefaultTenantID, "refused"); err != nil || len(stored) != 0 {
			t.Fatal("a refused create stored the deployment")
		}

		// An annotation that asks for no devices refuses nothing.
		status, raw = evaluateForFieldErrors(t, h, request("plain", plain))
		if status != http.StatusOK || len(fieldErrorsOf(t, raw)) != 0 {
			t.Fatalf("evaluate plain = %d %s", status, raw["errors"])
		}
		if got, want := warningsOf(t, raw), []string{"DOCKER_ARG_ANNOTATION --annotation io.example/trace=on"}; !slices.Equal(got, want) {
			t.Fatalf("plain warnings = %v, want %v", got, want)
		}
		if status, out := create(t, request("plain", plain)); status != http.StatusCreated {
			t.Fatalf("create plain = %d %v", status, out)
		}
	})

	t.Run("allowed by the setting", func(t *testing.T) {
		allow(t, true)
		status, raw := evaluateForFieldErrors(t, h, request("evaluated", devices))
		if status != http.StatusOK || len(fieldErrorsOf(t, raw)) != 0 {
			t.Fatalf("evaluate = %d %s", status, raw["errors"])
		}
		want := []string{
			"DOCKER_ARG_HOST_ACCESS --annotation --annotation",
			"DOCKER_ARG_HOST_ACCESS --annotation=NVIDIA.CDI.K8S.IO/y=nvidia.com/gpu=all --annotation",
			"DOCKER_ARG_HOST_ACCESS -l --label",
			"DOCKER_ARG_ANNOTATION --annotation=io.example/trace=on",
		}
		if got := warningsOf(t, raw); !slices.Equal(got, want) {
			t.Fatalf("warnings = %v\nwant %v", got, want)
		}
		if status, out := create(t, request("allowed", devices)); status != http.StatusCreated {
			t.Fatalf("create = %d %v", status, out)
		}
	})
}
