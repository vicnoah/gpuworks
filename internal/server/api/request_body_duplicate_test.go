package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/api/dto"
)

// A key stated twice in one object is refused with its path, never read as
// its last value (GWKS-596 decision: reject duplicate keys). A request field
// is matched case-insensitively, as decoding matches it, so "tp" and "TP" are
// the same field; the keys of a map are its own and are compared exactly.
func TestDecodeJSONBodyRefusesADuplicateKeyByPath(t *testing.T) {
	for _, tc := range []struct{ name, body, field string }{
		{"top level", `{"name":"a","name":"b"}`, "name"},
		{"top level, another case", `{"name":"a","Name":"b"}`, "Name"},
		{"field without a tag", `{"Untagged":"a","untagged":"b"}`, "untagged"},
		{"in a map value", `{"roles":{"prefill":{"tp":1,"tp":2}}}`, "roles.prefill.tp"},
		{"in an array element", `{"roles":{"decode":{"units":[{"node_uuid":"a"},{"node_uuid":"a","NODE_UUID":"b"}]}}}`, "roles.decode.units[1].NODE_UUID"},
		{"a map key stated twice", `{"roles":{"prefill":{},"prefill":{}}}`, "roles.prefill"},
		{"inside an open object", `{"open":{"a":{"x":1,"x":2}}}`, "open.a.x"},
		{"inside a raw document", `{"raw":{"k":1,"k":1}}`, "raw.k"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec, _, ok := decodeProbe(t, tc.body, jsonBody{})
			if ok || rec.Code != http.StatusBadRequest {
				t.Fatalf("decode = %v %d %s, want 400", ok, rec.Code, rec.Body)
			}
			answer := answerOf(t, rec)
			if answer.Code != ErrorRequestFieldDuplicate || answer.Params["field"] != tc.field || !strings.Contains(answer.Error, tc.field) {
				t.Fatalf("answer %+v, want %s on %s", answer, ErrorRequestFieldDuplicate, tc.field)
			}
		})
	}
	// A map's keys differ by case and are kept apart; distinct fields pass.
	for _, body := range []string{`{"open":{"A":1,"a":2}}`, `{"roles":{"Prefill":{},"prefill":{}}}`, `{"name":"a","enabled":true}`} {
		if rec, _, ok := decodeProbe(t, body, jsonBody{}); !ok {
			t.Fatalf("%s refused: %s", body, rec.Body)
		}
	}
	// An agent's body is read leniently, duplicates included.
	if rec, _, ok := decodeProbe(t, `{"name":"a","name":"b"}`, jsonBody{FromAgent: true}); !ok {
		t.Fatalf("an agent body was refused: %s", rec.Body)
	}
}

// The deploy request, through the real type: the shapes the review probed.
func TestDeployRequestRefusesADuplicatePlacementKey(t *testing.T) {
	for body, field := range map[string]string{
		`{"placement":{"tp":1,"tp":2}}`:                                "placement.tp",
		`{"placement":{"tp":1,"TP":2}}`:                                "placement.TP",
		`{"name":"a","Name":"b"}`:                                      "Name",
		`{"quick_params":{"max_model_len":1,"max_model_len":2}}`:       "quick_params.max_model_len",
		`{"placement":{"pd":{"roles":{"decode":{"tp":1,"Tp":2}}}}}`:    "placement.pd.roles.decode.Tp",
		`{"container_overrides":{"env":{"A":"1","A":"2"}},"name":"x"}`: "container_overrides.env.A",
	} {
		rec := httptest.NewRecorder()
		var req dto.DeployRequest
		if decodeJSONBody(rec, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body)), &req) {
			t.Fatalf("%s decoded, want 400 %s on %s", body, ErrorRequestFieldDuplicate, field)
		}
		if answer := answerOf(t, rec); answer.Code != ErrorRequestFieldDuplicate || answer.Params["field"] != field {
			t.Fatalf("%s: answer %+v, want %s on %s", body, answer, ErrorRequestFieldDuplicate, field)
		}
	}
}

// A field read through the ,string option takes its value as a JSON string:
// another type is refused by its path, as for any field.
func TestDecodeJSONBodyRefusesAQuotedFieldOfTheWrongType(t *testing.T) {
	for _, body := range []string{`{"count":3}`, `{"count":true}`, `{"count":[]}`} {
		rec, _, ok := decodeProbe(t, body, jsonBody{})
		if ok || rec.Code != http.StatusBadRequest {
			t.Fatalf("%s = %v %d %s, want 400", body, ok, rec.Code, rec.Body)
		}
		answer := answerOf(t, rec)
		if answer.Code != ErrorRequestFieldType || answer.Params["field"] != "count" || answer.Params["expected"] != "string" {
			t.Fatalf("%s: answer %+v, want %s on count expecting string", body, answer, ErrorRequestFieldType)
		}
	}
	if rec, out, ok := decodeProbe(t, `{"count":"3"}`, jsonBody{}); !ok || out.Count != 3 {
		t.Fatalf("a quoted number = %v %d %s", ok, out.Count, rec.Body)
	}
}
