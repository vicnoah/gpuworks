package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The JSON form of a custom image import is read as every management JSON
// body is (docs/reference/api-conventions.md, request bodies): a key it does
// not declare, a value of the wrong type or a key stated twice is refused by
// its path, never dropped. The YAML form keeps its own reader; a body that is
// not JSON is still tried as YAML.
func TestImageImportReadsItsJSONBodyStrictly(t *testing.T) {
	run := newImageImportRun(t, "image_import_strict")
	post := func(contentType, body string) (int, map[string]any) {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/api/v1/images/import", strings.NewReader(body))
		req.Header.Set("Content-Type", contentType)
		req.Header.Set("Authorization", "Bearer "+run.admin)
		rec := httptest.NewRecorder()
		run.router.ServeHTTP(rec, req)
		var answer map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &answer)
		return rec.Code, answer
	}
	version := `{"engine_version":"1","arch":"amd64","image_ref":"example/strict:1","source":"custom"}`
	for _, tc := range []struct {
		name, body, code, field string
	}{
		{"unknown top-level key", `{"series":[{"name":"strict","engine":"vllm","source":"custom","versions":[` + version + `]}],"surprise":1}`, ErrorRequestFieldUnknown, "surprise"},
		{"unknown key in a version", `{"series":[{"name":"strict","engine":"vllm","source":"custom","versions":[{"image_ref":"example/strict:1","tag":"x"}]}]}`, ErrorRequestFieldUnknown, "series[0].versions[0].tag"},
		{"wrong type", `{"series":[{"name":"strict","engine":"vllm","source":"custom","enabled":"yes","versions":[` + version + `]}]}`, ErrorRequestFieldType, "series[0].enabled"},
		{"key stated twice", `{"series":[{"name":"a","name":"b","engine":"vllm","source":"custom","versions":[` + version + `]}]}`, ErrorRequestFieldDuplicate, "series[0].name"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status, answer := post("application/json", tc.body)
			params, _ := answer["params"].(map[string]any)
			if status != http.StatusBadRequest || answer["code"] != tc.code || params["field"] != tc.field {
				t.Fatalf("= %d %v, want 400 %s on %s", status, answer, tc.code, tc.field)
			}
		})
	}
	// The declared shape, as the console sends it, is taken in both forms.
	if status, answer := post("application/json", `{"series":[{"name":"strict-json","engine":"vllm","source":"custom","versions":[`+version+`]}]}`); status != http.StatusOK {
		t.Fatalf("declared JSON = %d %v", status, answer)
	}
	yaml := "series:\n  - name: strict-yaml\n    engine: vllm\n    source: custom\n    versions:\n      - engine_version: \"1\"\n        arch: amd64\n        image_ref: example/strict-yaml:1\n        source: custom\n"
	if status, answer := post("application/yaml", yaml); status != http.StatusOK {
		t.Fatalf("YAML = %d %v", status, answer)
	}
	// YAML sent without a YAML content type is still read as YAML.
	if status, answer := post("application/json", strings.ReplaceAll(yaml, "strict-yaml", "strict-yaml-untyped")); status != http.StatusOK {
		t.Fatalf("YAML without its content type = %d %v", status, answer)
	}
}
