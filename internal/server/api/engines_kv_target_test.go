package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
)

// GWKS-546 (reopened): GET /engines for an Ascend target went on publishing
// vLLM's KV offload tier keys and the backend selector, so the deploy form
// offered a memory and a disk tier whose every value the create refused
// (KV_OFFLOAD_BACKEND_UNSUPPORTED_ON_TARGET, backend native). The wire for
// an Ascend target carries none of them; an NVIDIA target and a request
// without a target carry them all.
func TestEnginesPublishKVOffloadKeysOnlyForTargetsThatRunThem(t *testing.T) {
	h := &apiHandlers{}
	keys := []string{"kv_offloading_size", "kv_disk_offload", "shared_kv_dir", "kv_disk_limit_gib", "kv_offload_read_threads", "kv_offload_write_threads", "kv_offload_backend"}
	for query, published := range map[string]bool{"?target_vendor=ascend": false, "?target_vendor=nvidia": true, "": true} {
		rec := httptest.NewRecorder()
		h.engines(rec, httptest.NewRequest(http.MethodGet, "/api/v1/engines"+query, nil))
		var list struct {
			Items []struct {
				Name          string            `json:"name"`
				QuickFormKeys []string          `json:"quick_form_keys"`
				ParamDict     map[string]string `json:"param_dict"`
				ParamSpecs    []struct {
					Key  string   `json:"key"`
					Enum []string `json:"enum"`
				} `json:"param_specs"`
				KVBackends []struct {
					ID string `json:"id"`
				} `json:"kv_backends"`
			} `json:"items"`
		}
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &list) != nil {
			t.Fatalf("engines%s = %d %s", query, rec.Code, rec.Body.String())
		}
		found := false
		for _, profile := range list.Items {
			if profile.Name != "vllm" {
				continue
			}
			found = true
			specs := map[string][]string{}
			for _, spec := range profile.ParamSpecs {
				specs[spec.Key] = spec.Enum
			}
			for _, key := range keys {
				_, inSpecs := specs[key]
				// The backend selector is not a form key of its own: the
				// form renders kv_backends.
				inForm := slices.Contains(profile.QuickFormKeys, key) || key == "kv_offload_backend" && published
				if inSpecs != published || inForm != published {
					t.Errorf("engines%s: %s in param_specs=%v, quick_form_keys=%v, want %v", query, key, inSpecs, inForm, published)
				}
				if _, inDict := profile.ParamDict[key]; inDict && !published {
					t.Errorf("engines%s: param_dict still maps %s", query, key)
				}
			}
			if (len(profile.KVBackends) > 0) != published {
				t.Errorf("engines%s: kv_backends = %v", query, profile.KVBackends)
			}
			if published && !slices.Equal(specs["kv_offload_backend"], []string{"lmcache"}) {
				t.Errorf("engines%s: selector enum = %v", query, specs["kv_offload_backend"])
			}
			if _, ok := specs["max_model_len"]; !ok {
				t.Errorf("engines%s: an unrelated parameter left the profile", query)
			}
		}
		if !found {
			t.Fatalf("engines%s lists no vLLM profile", query)
		}
	}
}
