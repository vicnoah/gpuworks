package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/bus"
	"gpuworks.ai/gpuworks/internal/server/messages"
	"gpuworks.ai/gpuworks/internal/server/store"
	"gpuworks.ai/gpuworks/internal/testenv/memdb"
)

// What a template states among the environment keys a vendor's runtime
// reads, and an --annotation among its docker args (one asking for CDI
// devices is host access), is the template's (ADR 0129 decisions 1, 2 and
// 8): with the security setting at its default
// (off), a deployment from it is accepted and every key is warned about;
// the same device switch and platform-owned key in the deployment's own
// env are refused.
//
//	go test -timeout 40m ./internal/server/api/ -run TestTemplateRuntimeEnvIsWarnedAndTheSameOwnEnvRefused
func TestTemplateRuntimeEnvIsWarnedAndTheSameOwnEnvRefused(t *testing.T) {
	st, err := store.Open(memdb.DSN(t, "template_runtime_env"), bus.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if _, err := st.UpsertModel(&store.Model{Source: "huggingface", SourceID: "Acme/RuntimeEnv", Revision: "main", Name: "Acme/RuntimeEnv", WeightBytes: 1 << 30}); err != nil {
		t.Fatal(err)
	}
	h := evaluateFieldErrorFixture(t, st)
	const env = `{"NVIDIA_MOFED":"enabled","ASCEND_VNPU_SPECS":"vir02","NVIDIA_VISIBLE_DEVICES":"all","ASCEND_ALLOW_LINK":"True"}`
	row := func(name, env, dockerArgs string) store.InferenceSpecRow {
		return store.InferenceSpecRow{
			Name: name, Scenario: "balanced", Engine: "vllm", Quantization: "bf16", Image: "vllm/vllm-openai:latest", WeightBytes: 1 << 30, Env: env, DockerArgs: dockerArgs,
			WeightSources: `[{"provider":"huggingface","repo_id":"Acme/RuntimeEnv"}]`, GPUs: `{"vendor":"nvidia"}`,
		}
	}
	if err := st.ReconcileInferenceCatalog([]store.InferenceModel{{
		ModelID: "acme/runtime-env", DisplayTitle: "RuntimeEnv", Source: "upstream", Architecture: "qwen3", ContextLength: 4096,
		Specs: []store.InferenceSpecRow{row("plain", "", ""), row("keys", env, `["--annotation=cdi.k8s.io/x=nvidia.com/gpu=all","--annotation=io.example/trace=on"]`)},
	}}); err != nil {
		t.Fatal(err)
	}
	template, err := st.InferenceModelByModelID("acme/runtime-env")
	if err != nil {
		t.Fatal(err)
	}
	body := func(specName, extra string) string {
		return fmt.Sprintf(`{"template_id":%d,"template_spec_name":%q,"node_uuid":"field-errors-node"%s}`, template.ID, specName, extra)
	}

	status, raw := evaluateForFieldErrors(t, h, body("keys", ""))
	if status != http.StatusOK || string(raw["ok"]) != "true" {
		t.Fatalf("template layer: evaluate = %d %s", status, raw["errors"])
	}
	var warnings []messages.Warning
	if err := json.Unmarshal(raw["warnings"], &warnings); err != nil {
		t.Fatal(err)
	}
	var warned []string
	for _, w := range warnings {
		switch w.Code {
		case messages.WarningEnvHostAccess, messages.WarningEnvPlatformOwned, messages.WarningEnvIgnored, messages.WarningEnvVendorRuntimeOption:
			warned = append(warned, w.Code+" "+fmt.Sprint(w.Params["key"]))
		case messages.WarningDockerArgAnnotation, messages.WarningDockerArgHostAccess:
			warned = append(warned, w.Code+" "+fmt.Sprint(w.Params["arg"]))
		}
	}
	slices.Sort(warned)
	want := []string{
		"DOCKER_ARG_ANNOTATION --annotation=io.example/trace=on",
		"DOCKER_ARG_HOST_ACCESS --annotation=cdi.k8s.io/x=nvidia.com/gpu=all",
		"ENV_HOST_ACCESS NVIDIA_MOFED",
		"ENV_IGNORED NVIDIA_VISIBLE_DEVICES",
		"ENV_PLATFORM_OWNED ASCEND_VNPU_SPECS",
		"ENV_VENDOR_RUNTIME_OPTION ASCEND_ALLOW_LINK",
	}
	if !slices.Equal(warned, want) {
		t.Fatalf("template layer warnings = %v\nwant %v", warned, want)
	}

	status, raw = evaluateForFieldErrors(t, h, body("plain", `,"container_overrides":{"env":`+env+`}`))
	if status != http.StatusOK || string(raw["ok"]) != "false" {
		t.Fatalf("own layer: evaluate = %d ok=%s", status, raw["ok"])
	}
	var refused []string
	for _, e := range fieldErrorsOf(t, raw) {
		refused = append(refused, e.Code+" "+fmt.Sprint(e.Params["key"]))
	}
	if want := []string{"ENV_PLATFORM_OWNED_REFUSED ASCEND_VNPU_SPECS", "ENV_HOST_ACCESS_REFUSED NVIDIA_MOFED"}; !slices.Equal(refused, want) {
		t.Fatalf("own layer refusals = %v, want %v", refused, want)
	}
}
