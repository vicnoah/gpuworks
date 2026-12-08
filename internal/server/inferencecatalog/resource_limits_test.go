package inferencecatalog

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/deploy"
	"gpuworks.ai/gpuworks/internal/server/messages"
)

// A spec's container limits are read from the document, kept in the spec
// row's typed columns and read back, so the editor's YAML round-trips them;
// -1 (no limit) survives as itself.
func TestSpecResourceLimitsRoundTripThroughTheStoreRows(t *testing.T) {
	yaml := strings.Replace(dockerArgsSpecYAML, "docker_args: [--cap-add=SYS_PTRACE, --security-opt=seccomp=unconfined]",
		"cpu_limit_millis: -1\n    memory_limit_bytes: 68719476736", 1)
	catalog, err := ParseYAML([]byte(yaml))
	if err != nil {
		t.Fatal(err)
	}
	spec := catalog.Models[0].Specs[0]
	if spec.CPULimitMillis != -1 || spec.MemoryLimitBytes != 64<<30 {
		t.Fatalf("parsed limits = %d, %d", spec.CPULimitMillis, spec.MemoryLimitBytes)
	}
	rows, err := ToFlatStoreModels(catalog)
	if err != nil {
		t.Fatal(err)
	}
	if row := rows[0].Specs[0]; row.CPULimitMillis != -1 || row.MemoryLimitBytes != 64<<30 {
		t.Fatalf("stored limits = %d, %d", row.CPULimitMillis, row.MemoryLimitBytes)
	}
	restored, err := FromFlatStoreModel(rows[0])
	if err != nil || restored.Specs[0].CPULimitMillis != -1 || restored.Specs[0].MemoryLimitBytes != 64<<30 {
		t.Fatalf("restored = %+v, %v", restored.Specs, err)
	}
}

// A value below -1 is no limit at all, and is refused at import with a code
// naming the spec.
func TestSpecResourceLimitsRefuseAValueThatIsNotALimit(t *testing.T) {
	for key, code := range map[string]string{
		"cpu_limit_millis":   messages.ErrorCatalogCPULimitInvalid,
		"memory_limit_bytes": messages.ErrorCatalogMemoryLimitInvalid,
	} {
		yaml := strings.Replace(dockerArgsSpecYAML, "docker_args: [--cap-add=SYS_PTRACE, --security-opt=seccomp=unconfined]", key+": -2", 1)
		_, err := ParseYAML([]byte(yaml))
		var product *messages.ProductError
		if !errors.As(err, &product) || product.Code() != code || product.Params()["spec"] != "deepinfer" || product.Params()["value"] != int64(-2) {
			t.Fatalf("%s -2: err = %v, want %s", key, err, code)
		}
	}
}

func TestSpecResourceLimitsAreInTheEditorSchema(t *testing.T) {
	modelProps := schemaProperties(items(schemaProperties(JSONSchema())["models"].(map[string]any)))
	specProps := schemaProperties(items(modelProps["specs"].(map[string]any)))
	for _, key := range []string{"cpu_limit_millis", "memory_limit_bytes"} {
		property, ok := specProps[key].(map[string]any)
		if !ok {
			t.Fatalf("editor schema does not describe %s", key)
		}
		if !reflect.DeepEqual(property["type"], "integer") || !reflect.DeepEqual(property["minimum"], deploy.ResourceNoLimit) {
			t.Fatalf("schema %s = %#v", key, property)
		}
	}
}
