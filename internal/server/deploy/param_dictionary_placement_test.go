package deploy

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/messages"
)

// The degrees are the placement's: a request that states them in
// quick_params is told where they go (GWKS-596), while a stored row that
// an older server kept them in still normalizes, the key dropped.
func TestPlacementOwnedQuickParamsAreRefusedOnRequestsOnly(t *testing.T) {
	for key, use := range map[string]string{"tensor_parallel_size": "placement.tp", "pipeline_parallel_size": "placement.pp"} {
		_, err := Materialize(MaterializeInput{Engine: EngineVLLM, Raw: map[string]any{"max_model_len": 4096, key: 2}})
		var product *messages.ProductError
		if !errors.As(err, &product) || product.Code() != messages.ErrorRequestFieldMisplaced ||
			product.Params()["field"] != "quick_params."+key || product.Params()["use"] != use {
			t.Fatalf("%s: err = %v, want %s naming quick_params.%s and %s", key, err, messages.ErrorRequestFieldMisplaced, key, use)
		}
		out, _, err := NormalizeStoredLaunchConfig(StoredLaunchConfig{Engine: EngineVLLM, QuickParamsJSON: `{"max_model_len":4096,"` + key + `":2}`})
		if err != nil {
			t.Fatalf("%s: a stored row was refused: %v", key, err)
		}
		if out.QuickParamsJSON == "" || containsKey(out.QuickParamsJSON, key) {
			t.Fatalf("%s: stored quick_params = %s, want the key dropped", key, out.QuickParamsJSON)
		}
	}
	if _, err := Materialize(MaterializeInput{Engine: EngineVLLM, Raw: map[string]any{"data_parallel_size": 2}}); err != nil {
		t.Fatalf("data_parallel_size is a dictionary row of its own: %v", err)
	}
}

// The engine's name is the request's served_name: stated in quick_params it
// is refused with the field it belongs to (GWKS-618), while a stored row
// keeps the server's own record that the alias was left empty, and the
// draft built from that row does not state it.
func TestServedModelNameIsRefusedOnRequestsAndKeptOnStoredRows(t *testing.T) {
	for _, value := range []any{"alias", ""} {
		_, err := Materialize(MaterializeInput{Engine: EngineSGLang, Raw: map[string]any{"served_model_name": value}})
		var product *messages.ProductError
		if !errors.As(err, &product) || product.Code() != messages.ErrorRequestFieldMisplaced ||
			product.Params()["field"] != "quick_params.served_model_name" || product.Params()["use"] != "served_name" {
			t.Fatalf("served_model_name=%q: err = %v, want %s naming served_name", value, err, messages.ErrorRequestFieldMisplaced)
		}
	}
	stored := `{"max_model_len":4096,"served_model_name":""}`
	out, _, err := NormalizeStoredLaunchConfig(StoredLaunchConfig{Engine: EngineSGLang, QuickParamsJSON: stored})
	if err != nil || !containsKey(out.QuickParamsJSON, "served_model_name") {
		t.Fatalf("stored row = %s err=%v, want the marker kept", out.QuickParamsJSON, err)
	}
	var base LaunchConfig
	if err := json.Unmarshal([]byte(stored), &base); err != nil {
		t.Fatal(err)
	}
	draft := RequestQuickParams(map[string]any{"max_model_len": 4096, "served_model_name": "", "tensor_parallel_size": 2})
	if len(draft) != 1 || draft["max_model_len"] != 4096 {
		t.Fatalf("draft quick_params = %v, want only max_model_len", draft)
	}
	edited, err := Materialize(MaterializeInput{Engine: EngineSGLang, Raw: draft, Base: &base})
	if err != nil {
		t.Fatal(err)
	}
	if edited.Quick.ServedModelName == nil || *edited.Quick.ServedModelName != "" {
		t.Fatalf("an edit from the draft lost the stored marker: %+v", edited.Quick.ServedModelName)
	}
}

func containsKey(document, key string) bool {
	return strings.Contains(document, `"`+key+`"`)
}

// The engine dictionary the deploy form reads states the placement degrees'
// rule, so the form's TP/PP inputs restate nothing: whole numbers of at
// least one, on every engine and target.
func TestProfilesStateThePlacementDegrees(t *testing.T) {
	for _, engine := range EngineNames() {
		for _, vendor := range []string{"", "ascend"} {
			profile, err := ProfileForTarget(engine, vendor)
			if err != nil {
				t.Fatal(err)
			}
			encoded, err := json.Marshal(profile.PlacementDegrees)
			if err != nil {
				t.Fatal(err)
			}
			if want := `[{"key":"tp","type":"integer","min":1,"step":1},{"key":"pp","type":"integer","min":1,"step":1}]`; string(encoded) != want {
				t.Fatalf("%s/%s placement_degrees = %s, want %s", engine, vendor, encoded, want)
			}
		}
	}
}
