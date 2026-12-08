package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/messages"
	"gpuworks.ai/gpuworks/pkg/model/modelmetadata"
)

func TestRegisterLocalModelPreservesRecognitionReasons(t *testing.T) {
	for _, tc := range []struct {
		name                string
		report              modelmetadata.Report
		check, path, detail string
	}{
		{"detailed", modelmetadata.Report{Issues: []modelmetadata.Issue{{Path: "config.json", Code: "unrecognized_model", Detail: "Transformers identity is absent: neither model_type nor architectures is declared"}}}, "unrecognized_model", "config.json", "neither model_type nor architectures"},
		{"empty report", modelmetadata.Report{}, modelmetadata.CheckNoModelEntry, "", ""},
		{"missing shard", modelmetadata.Report{Entries: []modelmetadata.Entry{{Path: ".", Incomplete: true, Missing: []string{"weights-00002.safetensors"}}}}, modelmetadata.CheckDeclaredFileMissing, "weights-00002.safetensors", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, st := registerPathRig(t, "diagnostics_"+strings.ReplaceAll(tc.name, " ", "_"), func(map[string]any) (json.RawMessage, error) {
				return inspectionAnswer(t, "/models/example", 1, tc.report), nil
			})
			rec := httptest.NewRecorder()
			h.registerLocalModel(rec, httptest.NewRequest(http.MethodPost, "/api/v1/models/local", strings.NewReader(`{"node_uuid":"node-1","path":"/models/example"}`)))
			body := rec.Body.String()
			findings := requireDirHTTPError(t, rec, http.StatusBadRequest, messages.ErrorModelDirectoryRejected)
			requireFailedFinding(t, findings, tc.check, tc.path, tc.detail)
			if tc.check == modelmetadata.CheckNoModelEntry && len(findings) != 1 {
				t.Fatalf("empty report has extra findings: %+v", findings)
			}
			for _, guess := range []string{"upgrade", "Server version", "Agent version"} {
				if strings.Contains(body, guess) {
					t.Errorf("invented cause %q: %s", guess, body)
				}
			}
			models, err := st.ListModels()
			if err != nil || len(models) != 0 {
				t.Fatalf("rejected model persisted: %+v %v", models, err)
			}
		})
	}
}
