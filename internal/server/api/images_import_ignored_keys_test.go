package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// A key an older release's export states and a version no longer carries is
// taken, not used, and named back in ignored_keys by its path, so a file
// that sets env or docker_args expecting them to apply is told they did not
// (#289 review). A file without such keys answers an empty list; the items
// are the imported series as before.
func TestImageImportNamesTheOlderKeysItIgnored(t *testing.T) {
	run := newImageImportRun(t, "image_import_ignored_keys")
	post := func(contentType, body string) (int, map[string]json.RawMessage) {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/api/v1/images/import", strings.NewReader(body))
		req.Header.Set("Content-Type", contentType)
		req.Header.Set("Authorization", "Bearer "+run.admin)
		rec := httptest.NewRecorder()
		run.router.ServeHTTP(rec, req)
		var answer map[string]json.RawMessage
		_ = json.Unmarshal(rec.Body.Bytes(), &answer)
		return rec.Code, answer
	}
	for _, tc := range []struct {
		name, contentType, body, want string
	}{
		{"JSON", "application/json",
			`{"series":[{"name":"ignored-json","engine":"vllm","source":"custom","vendors":["nvidia"],"versions":[` +
				`{"image_ref":"example/ignored:1","engine_version":"1","env":{"A":"1"}},` +
				`{"image_ref":"example/ignored:2","engine_version":"2","docker_args":["--ipc=host"],"supported_gpus":["h100"]}]}]}`,
			`["series[0].vendors","series[0].versions[0].env","series[0].versions[1].supported_gpus","series[0].versions[1].docker_args"]`},
		{"YAML", "application/yaml",
			"series:\n  - name: ignored-yaml\n    engine: vllm\n    source: custom\n    versions:\n      - image_ref: example/ignored-yaml:1\n        engine_version: \"1\"\n        command_mode: manual\n        extra_mounts: []\n",
			`["series[0].versions[0].command_mode","series[0].versions[0].extra_mounts"]`},
		{"none", "application/json",
			`{"series":[{"name":"ignored-none","engine":"vllm","source":"custom","versions":[{"image_ref":"example/ignored-none:1","engine_version":"1"}]}]}`,
			`[]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status, answer := post(tc.contentType, tc.body)
			if status != http.StatusOK {
				t.Fatalf("= %d %v", status, answer)
			}
			if got := string(answer["ignored_keys"]); got != tc.want {
				t.Fatalf("ignored_keys = %s, want %s", got, tc.want)
			}
			var items []map[string]any
			if err := json.Unmarshal(answer["items"], &items); err != nil || len(items) != 1 || string(answer["total"]) != "1" {
				t.Fatalf("items = %s total %s (%v), want the one series", answer["items"], answer["total"], err)
			}
			if fmt.Sprint(len(answer)) != "3" {
				t.Fatalf("answer keys = %v, want items, total, ignored_keys", answer)
			}
		})
	}
}
