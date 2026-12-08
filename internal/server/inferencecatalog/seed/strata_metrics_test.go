package seed

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"gpuworks.ai/gpuworks/internal/inferencemetrics"
	"gpuworks.ai/gpuworks/internal/server/deploy"
)

// Every path the Strata template maps is a number (a string, for a
// comparison) in a real Strata 0.1.38 /metrics document taken mid-request, so
// a renamed field fails here rather than as an empty panel; and the
// declaration resolves to a JSON observation.
func TestStrataMetricsMapRealDocumentNumbers(t *testing.T) {
	raw, err := os.ReadFile("../../../inferencemetrics/testdata/strata-gw6-metrics.json")
	if err != nil {
		t.Fatal(err)
	}
	var document any
	if err := json.Unmarshal(raw, &document); err != nil {
		t.Fatal(err)
	}
	_, spec := catalogSpec(t, "ista-daslab/qwen3.8-flash-next-strata", "iq2xs-strata-nvidia-single-gpu")
	if spec.API == nil || spec.API.Metrics == nil || spec.API.Metrics.Format != "json" || len(spec.API.Metrics.Map) == 0 {
		t.Fatalf("strata metrics = %+v", spec.API)
	}
	for source := range spec.API.Metrics.Map {
		parsed, ok := inferencemetrics.ParseJSONSource(source)
		if !ok {
			t.Fatalf("%s is not a JSON path", source)
		}
		current := document
		for _, key := range parsed.Keys {
			object, isObject := current.(map[string]any)
			if !isObject {
				t.Fatalf("%s: %s is not inside an object", source, key)
			}
			current = object[key]
		}
		if parsed.Compare != "" {
			if _, isString := current.(string); !isString {
				t.Errorf("%s compares %T in the document, not a string", source, current)
			}
		} else if _, isNumber := current.(float64); !isNumber {
			t.Errorf("%s is %T in the document, not a number", source, current)
		}
	}
	observation := deploy.ResolveObservation(spec.Engine, spec.API.Metrics)
	if observation.Instance.MetricFormat != "json" || len(observation.Instance.MetricRules) != len(spec.API.Metrics.Map) {
		t.Fatalf("resolved = %+v", observation.Instance)
	}
}

// The Strata 0.2 profiles read /metrics as Prometheus text with the built-in
// vLLM mapping. testdata/strata-0.2.24-qwen-parallel.metrics is the text an
// RTX 5090 served (Qwen3.8 IQ2_XS, four slots, after a benchmark) when asked
// with Accept: text/plain: every vLLM-named family it carries must be mapped,
// so the inherited mapping misses none of what Strata reports.
func TestStrata02MetricsMapRealExposition(t *testing.T) {
	raw, err := os.ReadFile("../../../inferencemetrics/testdata/strata-0.2.24-qwen-parallel.metrics")
	if err != nil {
		t.Fatal(err)
	}
	exposed := map[string]bool{}
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") || !strings.HasPrefix(line, "vllm:") {
			continue
		}
		name := line[:strings.IndexAny(line, "{ ")]
		for _, suffix := range []string{"_bucket", "_sum", "_count"} {
			name = strings.TrimSuffix(name, suffix)
		}
		exposed[name] = true
	}
	if len(exposed) != 14 {
		t.Fatalf("the captured exposition carries %d vLLM families, want 14: %v", len(exposed), exposed)
	}
	for _, specs := range []struct{ model, spec string }{
		{strataModelID, "iq2xs-strata-nvidia"},
		{"strata-engine/inkling-2-mini-strata", "sq15-strata-nvidia"},
	} {
		_, spec := catalogSpec(t, specs.model, specs.spec)
		observation := deploy.ResolveObservation(spec.Engine, spec.API.Metrics)
		mapped := map[string]bool{}
		for _, rule := range observation.Instance.MetricRules {
			mapped[rule.Source] = true
		}
		for family := range exposed {
			if !mapped[family] {
				t.Errorf("%s: Strata reports %s but the mapping does not read it", specs.spec, family)
			}
		}
		if observation.Instance.MetricFormat != "" {
			t.Errorf("%s: metric format %q, want Prometheus text", specs.spec, observation.Instance.MetricFormat)
		}
	}
}
