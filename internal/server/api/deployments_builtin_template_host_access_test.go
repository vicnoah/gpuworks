package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/bus"
	"gpuworks.ai/gpuworks/internal/server/deploy"
	"gpuworks.ai/gpuworks/internal/server/inferencecatalog/seed"
	"gpuworks.ai/gpuworks/internal/server/messages"
	"gpuworks.ai/gpuworks/internal/server/store"
	"gpuworks.ai/gpuworks/internal/testenv/memdb"
)

// The built-in DeepSeek V4.1 Flash recipes need host access in their own
// docker_args (seccomp=unconfined for io_uring, --ipc=host). The template
// layer is written by platform administrators only, so with the security
// setting at its default (off) a deployment from such a recipe is still
// accepted and only warned about, while the same args written in the
// deployment's own container overrides are refused (ADR 0129 decision 1).
//
// The recipes' real GPU rules need GB10 nodes, so the template here is a
// fixture spec carrying each built-in recipe's docker_args as shipped.
//
//	go test ./internal/server/api/ -run TestBuiltinTemplateHostAccessIsWarnedAndTheSameOwnArgsRefused
func TestBuiltinTemplateHostAccessIsWarnedAndTheSameOwnArgsRefused(t *testing.T) {
	catalog, err := seed.Catalog()
	if err != nil {
		t.Fatal(err)
	}
	builtin := map[string][]string{}
	for _, model := range catalog.Models {
		if !strings.Contains(model.ModelID, "deepseek-v4.1-flash") {
			continue
		}
		for _, spec := range model.Specs {
			if len(deploy.DockerArgHostAccess(spec.DockerArgs)) > 0 {
				builtin[model.ModelID+"/"+spec.Name] = spec.DockerArgs
			}
		}
	}
	var seccomp, hostIPC bool
	for _, args := range builtin {
		joined := strings.Join(args, " ")
		seccomp = seccomp || strings.Contains(joined, "seccomp=unconfined")
		hostIPC = hostIPC || strings.Contains(joined, "--ipc=host")
	}
	if !seccomp || !hostIPC {
		t.Fatalf("built-in DeepSeek V4.1 Flash recipes with host access = %v; want seccomp=unconfined and --ipc=host among them", builtin)
	}

	st, err := store.Open(memdb.DSN(t, "builtin_template_host_access"), bus.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if _, err := st.UpsertModel(&store.Model{Source: "huggingface", SourceID: "Acme/HostAccess", Revision: "main", Name: "Acme/HostAccess", WeightBytes: 1 << 30}); err != nil {
		t.Fatal(err)
	}
	h := evaluateFieldErrorFixture(t, st)
	if policy, err := st.ReadSecurityPolicy(); err != nil || policy.ContainerHostAccess {
		t.Fatalf("security policy = %+v err=%v, want the default (host access off)", policy, err)
	}
	spec := func(name string, dockerArgs []string) store.InferenceSpecRow {
		encoded, err := json.Marshal(dockerArgs)
		if err != nil {
			t.Fatal(err)
		}
		if dockerArgs == nil {
			encoded = nil
		}
		return store.InferenceSpecRow{
			Name: name, Scenario: "balanced", Engine: "vllm", Quantization: "bf16", Image: "vllm/vllm-openai:latest", WeightBytes: 1 << 30, DockerArgs: string(encoded),
			WeightSources: `[{"provider":"huggingface","repo_id":"Acme/HostAccess"}]`, GPUs: `{"vendor":"nvidia"}`,
		}
	}
	specs := []store.InferenceSpecRow{spec("plain", nil)}
	names := map[string]string{}
	for recipe, args := range builtin {
		name := fmt.Sprintf("builtin-%d", len(names))
		names[recipe] = name
		specs = append(specs, spec(name, args))
	}
	if err := st.ReconcileInferenceCatalog([]store.InferenceModel{{
		ModelID: "acme/host-access", DisplayTitle: "HostAccess", Source: "upstream", Architecture: "qwen3", ContextLength: 4096, Specs: specs,
	}}); err != nil {
		t.Fatal(err)
	}
	template, err := st.InferenceModelByModelID("acme/host-access")
	if err != nil {
		t.Fatal(err)
	}
	body := func(specName, extra string) string {
		return fmt.Sprintf(`{"template_id":%d,"template_spec_name":%q,"node_uuid":"field-errors-node"%s}`, template.ID, specName, extra)
	}
	for recipe, args := range builtin {
		want := deploy.DockerArgHostAccess(args)
		t.Run(recipe, func(t *testing.T) {
			status, raw := evaluateForFieldErrors(t, h, body(names[recipe], ""))
			if status != http.StatusOK || string(raw["ok"]) != "true" {
				t.Fatalf("template layer: evaluate = %d %s", status, raw["errors"])
			}
			var warnings []messages.Warning
			if err := json.Unmarshal(raw["warnings"], &warnings); err != nil {
				t.Fatal(err)
			}
			var warned []string
			for _, w := range warnings {
				if w.Code == messages.WarningDockerArgHostAccess {
					warned = append(warned, fmt.Sprint(w.Params["arg"]))
				}
			}
			var wantArgs []string
			for _, item := range want {
				wantArgs = append(wantArgs, item.Arg)
			}
			if fmt.Sprint(warned) != fmt.Sprint(wantArgs) {
				t.Fatalf("template layer warnings = %v, want %v", warned, wantArgs)
			}

			own, err := json.Marshal(args)
			if err != nil {
				t.Fatal(err)
			}
			status, raw = evaluateForFieldErrors(t, h, body("plain", fmt.Sprintf(`,"container_overrides":{"docker_args":%s}`, own)))
			if status != http.StatusOK || string(raw["ok"]) != "false" {
				t.Fatalf("own layer: evaluate = %d ok=%s", status, raw["ok"])
			}
			var refused []string
			for _, e := range fieldErrorsOf(t, raw) {
				if e.Code == messages.ErrorDockerArgHostAccessRefused {
					refused = append(refused, fmt.Sprint(e.Params["arg"]))
				}
			}
			if fmt.Sprint(refused) != fmt.Sprint(wantArgs) {
				t.Fatalf("own layer refusals = %v, want %v", refused, wantArgs)
			}
		})
	}
}
