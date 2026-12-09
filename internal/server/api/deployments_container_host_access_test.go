package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"gorm.io/gorm"

	"gpuworks.ai/gpuworks/internal/server/api/dto"
	"gpuworks.ai/gpuworks/internal/server/deployment"
	"gpuworks.ai/gpuworks/internal/server/messages"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// A deployment's own container options that take host access (ADR 0129) are
// refused while the security setting container_host_access is off, the
// default: evaluation lists every one beside its field, and create, edit and
// clone answer 400 with the same code and params. With the setting on they
// are accepted and warned about. An edit may keep what the deployment
// already states; a clone is a new deployment and keeps nothing.
//
//	go test ./internal/server/api/ -run TestDeploymentContainerHostAccess
func TestDeploymentContainerHostAccess(t *testing.T) {
	h, st := automaticPlacementFixture(t)
	modelID := automaticPlacementModel(t, st)
	request := func(name, overrides string) string {
		return fmt.Sprintf(`{"name":%q,"served_name":%q,"model_id":%d,"engine":"vllm","image":"example/vllm:test","node_uuid":"auto-big","quick_params":{},"container_overrides":%s}`, name, name, modelID, overrides)
	}
	const hostAccess = `{"docker_args":["--group-add","video","--privileged","--cap-add","SYS_ADMIN"],"extra_mounts":[{"host_path":"/data/cache","container_path":"/cache"},{"host_path":"/var/run/docker.sock","container_path":"/var/run/docker.sock"}]}`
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
	hostAccessWarnings := func(t *testing.T, raw map[string]json.RawMessage) []string {
		t.Helper()
		var warnings []messages.Warning
		if err := json.Unmarshal(raw["warnings"], &warnings); err != nil {
			t.Fatalf("warnings %s: %v", raw["warnings"], err)
		}
		var got []string
		for _, w := range warnings {
			switch w.Code {
			case messages.WarningDockerArgHostAccess:
				got = append(got, fmt.Sprint(w.Params["arg"]))
			case messages.WarningMountHostPathHostAccess:
				got = append(got, fmt.Sprint(w.Params["host_path"]))
			}
		}
		return got
	}

	t.Run("refused by default", func(t *testing.T) {
		allow(t, false)
		status, raw := evaluateForFieldErrors(t, h, request("evaluated", hostAccess))
		if status != http.StatusOK || string(raw["ok"]) != "false" {
			t.Fatalf("evaluate = %d ok=%s", status, raw["ok"])
		}
		var got []string
		for _, e := range fieldErrorsOf(t, raw) {
			switch e.Code {
			case messages.ErrorDockerArgHostAccessRefused:
				if e.Field != deployment.FieldContainerDocker {
					t.Fatalf("docker refusal on %s", e.Field)
				}
				got = append(got, fmt.Sprintf("%v %v", e.Params["arg"], e.Params["option"]))
			case messages.ErrorMountHostPathHostAccessRefused:
				if e.Field != deployment.FieldContainerMounts {
					t.Fatalf("mount refusal on %s", e.Field)
				}
				got = append(got, fmt.Sprintf("%v %v", e.Params["host_path"], e.Params["protected"]))
			default:
				t.Fatalf("unexpected error %+v", e)
			}
		}
		if want := "[--privileged --privileged --cap-add --cap-add /var/run/docker.sock /var/run]"; fmt.Sprint(got) != want {
			t.Fatalf("refusals = %v, want %s", got, want)
		}

		status, out := create(t, request("refused", hostAccess))
		params, _ := out["params"].(map[string]any)
		if status != http.StatusBadRequest || out["code"] != messages.ErrorDockerArgHostAccessRefused || params["arg"] != "--privileged" || params["option"] != "--privileged" {
			t.Fatalf("create = %d %v", status, out)
		}
		status, out = create(t, request("refused-mount", `{"extra_mounts":[{"host_path":"/etc","container_path":"/host-etc"}]}`))
		params, _ = out["params"].(map[string]any)
		if status != http.StatusBadRequest || out["code"] != messages.ErrorMountHostPathHostAccessRefused || params["host_path"] != "/etc" || params["protected"] != "/etc" {
			t.Fatalf("mount create = %d %v", status, out)
		}
		for _, name := range []string{"refused", "refused-mount"} {
			if stored, err := st.DeploymentsByServedName(store.DefaultTenantID, name); err != nil || len(stored) != 0 {
				t.Fatalf("a refused create stored %s: %v err=%v", name, stored, err)
			}
		}
		// Options outside the closed set are not affected.
		if status, out := create(t, request("ordinary", `{"docker_args":["--group-add","video","--cap-add","CHOWN"],"extra_mounts":[{"host_path":"/data/cache","container_path":"/cache"}]}`)); status != http.StatusCreated {
			t.Fatalf("ordinary create = %d %v", status, out)
		}
	})

	var allowedID uint
	t.Run("allowed by the setting", func(t *testing.T) {
		allow(t, true)
		status, raw := evaluateForFieldErrors(t, h, request("evaluated", hostAccess))
		if status != http.StatusOK || len(fieldErrorsOf(t, raw)) != 0 {
			t.Fatalf("evaluate = %d %s", status, raw["errors"])
		}
		if got, want := fmt.Sprint(hostAccessWarnings(t, raw)), "[--privileged --cap-add /var/run/docker.sock]"; got != want {
			t.Fatalf("warnings = %s, want %s", got, want)
		}
		status, out := create(t, request("allowed", hostAccess))
		if status != http.StatusCreated {
			t.Fatalf("create = %d %v", status, out)
		}
		allowedID = uint(out["id"].(float64))
	})
	if allowedID == 0 {
		t.Fatal("no allowed deployment to edit")
	}

	t.Run("an edit keeps what the deployment states", func(t *testing.T) {
		allow(t, false)
		draft, _ := getDraft(t, h, allowedID)
		// The edit form's preview keeps them too, as warnings.
		preview := draft.Deployment
		encoded, err := json.Marshal(preview)
		if err != nil {
			t.Fatal(err)
		}
		body := strings.TrimSuffix(string(encoded), "}") + fmt.Sprintf(`,"deployment_id":%d}`, allowedID)
		status, raw := evaluateForFieldErrors(t, h, body)
		if status != http.StatusOK || len(fieldErrorsOf(t, raw)) != 0 {
			t.Fatalf("edit preview = %d %s", status, raw["errors"])
		}
		if got := hostAccessWarnings(t, raw); len(got) != 3 {
			t.Fatalf("edit preview warnings = %v", got)
		}
		// Another spelling of a kept item is the same item.
		edit := draft.Deployment
		edit.ContainerOverrides["docker_args"] = []any{"--privileged=true", "--cap-add=sys_admin"}
		status, out := putEdit(t, h, allowedID, dto.DeploymentEditRequest{Deployment: edit, BaseRevision: draft.Revision, Apply: string(store.EditApplyNone)}, false)
		if status != http.StatusOK {
			t.Fatalf("edit keeping the items = %d %s", status, out)
		}
		// An item the deployment does not state is judged by the setting.
		draft, _ = getDraft(t, h, allowedID)
		edit = draft.Deployment
		edit.ContainerOverrides["docker_args"] = []any{"--privileged=true", "--cap-add=sys_admin", "--pid=host"}
		status, out = putEdit(t, h, allowedID, dto.DeploymentEditRequest{Deployment: edit, BaseRevision: draft.Revision}, false)
		if status != http.StatusBadRequest || !strings.Contains(out, messages.ErrorDockerArgHostAccessRefused) || !strings.Contains(out, `"arg":"--pid=host"`) {
			t.Fatalf("edit adding --pid=host = %d %s", status, out)
		}
		row, err := st.GetDeployment(allowedID)
		if err != nil || strings.Contains(row.ContainerOverrides, "--pid") {
			t.Fatalf("a refused edit wrote %s err=%v", row.ContainerOverrides, err)
		}
	})

	t.Run("a clone is a new deployment", func(t *testing.T) {
		allow(t, false)
		rec := httptest.NewRecorder()
		h.cloneDeployment(rec, asDeploymentCaller(withID(httptest.NewRequest(http.MethodPost, fmt.Sprintf("/api/v1/deployments/%d/clone", allowedID), strings.NewReader(`{}`)), allowedID)))
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), messages.ErrorDockerArgHostAccessRefused) {
			t.Fatalf("clone with the setting off = %d %s", rec.Code, rec.Body)
		}
		allow(t, true)
		rec = httptest.NewRecorder()
		h.cloneDeployment(rec, asDeploymentCaller(withID(httptest.NewRequest(http.MethodPost, fmt.Sprintf("/api/v1/deployments/%d/clone", allowedID), strings.NewReader(`{}`)), allowedID)))
		if rec.Code != http.StatusCreated {
			t.Fatalf("clone with the setting on = %d %s", rec.Code, rec.Body)
		}
	})
}

// When the security setting cannot be read, a request that needs it answers
// an internal error (500): neither the refusal of a closed setting nor the
// allowance of an open one, and nothing is written. Requests that need no
// answer from the setting do not read it, so they are unaffected: a create
// without host access items, and an edit that only keeps what the
// deployment already states (ADR 0129 decisions 4 and 6).
//
//	go test ./internal/server/api/ -run TestDeploymentContainerHostAccessSettingUnreadable
func TestDeploymentContainerHostAccessSettingUnreadable(t *testing.T) {
	h, st := automaticPlacementFixture(t)
	modelID := automaticPlacementModel(t, st)
	request := func(name, overrides string) string {
		return fmt.Sprintf(`{"name":%q,"served_name":%q,"model_id":%d,"engine":"vllm","image":"example/vllm:test","node_uuid":"auto-big","quick_params":{},"container_overrides":%s}`, name, name, modelID, overrides)
	}
	const hostAccess = `{"docker_args":["--privileged"],"extra_mounts":[{"host_path":"/etc","container_path":"/host-etc"}]}`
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

	// A deployment that states host access, created while the setting allows it.
	if err := st.SetSecurityPolicy(store.SecurityPolicy{ContainerHostAccess: true}); err != nil {
		t.Fatal(err)
	}
	status, out := create(t, request("stored", hostAccess))
	if status != http.StatusCreated {
		t.Fatalf("create = %d %v", status, out)
	}
	storedID := uint(out["id"].(float64))

	// From here every read of the security setting fails.
	failedReads := 0
	const hook = "test:security-policy-unreadable"
	if err := st.DB().Callback().Query().After("gorm:query").Register(hook, func(tx *gorm.DB) {
		if tx.Statement.Table != "settings" {
			return
		}
		for _, v := range tx.Statement.Vars {
			if v == string(store.SettingSecurityPolicy) {
				failedReads++
				tx.AddError(errors.New("private storage read failure details"))
				return
			}
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.DB().Callback().Query().Remove(hook) })

	status, out = create(t, request("unreadable", hostAccess))
	if status != http.StatusInternalServerError || out["code"] == messages.ErrorDockerArgHostAccessRefused || out["code"] == messages.ErrorMountHostPathHostAccessRefused {
		t.Fatalf("create with the setting unreadable = %d %v, want 500 and no refusal", status, out)
	}
	if failedReads == 0 {
		t.Fatal("the create did not read the security setting")
	}
	if stored, err := st.DeploymentsByServedName(store.DefaultTenantID, "unreadable"); err != nil || len(stored) != 0 {
		t.Fatalf("a create whose setting could not be read stored the deployment: %v err=%v", stored, err)
	}

	status, raw := evaluateForFieldErrors(t, h, request("evaluated", hostAccess))
	if status != http.StatusInternalServerError || raw["errors"] != nil {
		t.Fatalf("evaluate with the setting unreadable = %d %s, want 500 without field errors", status, raw["errors"])
	}

	reads := failedReads
	if status, out := create(t, request("ordinary", `{"docker_args":["--group-add","video"]}`)); status != http.StatusCreated {
		t.Fatalf("a create without host access items = %d %v", status, out)
	}
	draft, _ := getDraft(t, h, storedID)
	edit := draft.Deployment
	edit.ContainerOverrides["docker_args"] = []any{"--privileged=true"}
	if status, body := putEdit(t, h, storedID, dto.DeploymentEditRequest{Deployment: edit, BaseRevision: draft.Revision, Apply: string(store.EditApplyNone)}, false); status != http.StatusOK {
		t.Fatalf("an edit keeping only stored items = %d %s", status, body)
	}
	if failedReads != reads {
		t.Fatalf("requests that need no answer from the setting read it %d times", failedReads-reads)
	}
}
