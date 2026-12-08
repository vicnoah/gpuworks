package inferencecatalog

import "testing"

// The catalog as the seed writes it: template IDs folded to lower case, weight
// sources in the repository's own case, and two orgs publishing models whose
// names share a stem.
func localIdentityCatalog() map[string]string {
	return KnownRepos(
		[]string{"qwen/qwen3-0.6b", "qwen/qwen3-8b", "dahye58/qwen3-0.6b-json-sft", "gpt2", "acme/shared-name", "other/shared-name"},
		weightRepoSpecs(
			weightRepoModel(2, `[{"provider":"huggingface","repo_id":"Qwen/Qwen3-0.6B"},{"provider":"modelscope","repo_id":"Qwen/Qwen3-0.6B"}]`),
			weightRepoModel(3, `[{"provider":"huggingface","repo_id":"Qwen/Qwen3-8B"},{"provider":"huggingface","repo_id":"Qwen/Qwen3-8B-FP8"}]`),
			weightRepoModel(9, `not json`),
		),
	)
}

func TestKnownReposKeepTheRepositorysOwnCase(t *testing.T) {
	known := localIdentityCatalog()
	for key, want := range map[string]string{
		"qwen/qwen3-0.6b":             "Qwen/Qwen3-0.6B",
		"qwen/qwen3-8b-fp8":           "Qwen/Qwen3-8B-FP8",
		"dahye58/qwen3-0.6b-json-sft": "dahye58/qwen3-0.6b-json-sft",
		"gpt2":                        "gpt2",
	} {
		if got := known[key]; got != want {
			t.Errorf("known[%q] = %q, want %q", key, got, want)
		}
	}
}

func TestLocalDirectoryIdentity(t *testing.T) {
	known := localIdentityCatalog()
	for _, tc := range []struct {
		name, dir, wantID, wantSuggestion string
	}{
		{name: "org and name the catalog knows take its spelling", dir: "/opt/host/gpuworks/models/Qwen/Qwen3-0.6B", wantID: "Qwen/Qwen3-0.6B"},
		{name: "case on disk does not matter", dir: "/data/qwen/qwen3-8b/", wantID: "Qwen/Qwen3-8B"},
		{name: "a quantized release declared as a weight source", dir: "/data/Qwen/Qwen3-8B-FP8", wantID: "Qwen/Qwen3-8B-FP8"},
		{name: "ModelScope writes a dot in the name as ___", dir: "/root/.cache/modelscope/hub/models/Qwen/Qwen3-0___6B", wantID: "Qwen/Qwen3-0.6B"},
		{name: "a Hugging Face cache snapshot names its repository", dir: "/root/.cache/huggingface/hub/models--Qwen--Qwen3-0.6B/snapshots/c1899de289a04d12100db370d81485cdf75e47ca", wantID: "Qwen/Qwen3-0.6B"},
		{name: "a cached repository the catalog does not know keeps the cache's spelling", dir: "/hub/models--Acme--Tiny-Chat/snapshots/0123456789abcdef0123456789abcdef01234567", wantID: "Acme/Tiny-Chat"},
		{name: "a cached repository without an org", dir: "/hub/models--gpt2/snapshots/607a30d783dfa663caf39e06633721c8d4cfcd7e", wantID: "gpt2"},
		{name: "a known repository without an org", dir: "/models/GPT2", wantID: "gpt2"},
		{name: "a parent that is not an org keeps the directory name and suggests the one repository with that name", dir: "/opt/models/Qwen3-0.6B", wantID: "Qwen3-0.6B", wantSuggestion: "Qwen/Qwen3-0.6B"},
		{name: "a ModelScope spelling is suggested under the catalog's spelling", dir: "/opt/models/Qwen3-0___6B", wantID: "Qwen3-0___6B", wantSuggestion: "Qwen/Qwen3-0.6B"},
		{name: "a name two orgs publish suggests nothing", dir: "/opt/models/shared-name", wantID: "shared-name"},
		{name: "an org the catalog does not pair with the name is not taken", dir: "/data/someone/Qwen3-8B", wantID: "Qwen3-8B", wantSuggestion: "Qwen/Qwen3-8B"},
		{name: "a name nobody publishes", dir: "/data/my-finetune", wantID: "my-finetune"},
		{name: "a folder that only looks like a cache", dir: "/hub/models--a--b--c/snapshots/rev", wantID: "rev"},
		{name: "a cache folder outside snapshots", dir: "/hub/models--Qwen--Qwen3-0.6B", wantID: "models--Qwen--Qwen3-0.6B"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := LocalDirectoryIdentity(tc.dir, known)
			if got.SourceID != tc.wantID || got.Suggestion != tc.wantSuggestion {
				t.Fatalf("LocalDirectoryIdentity(%q) = %+v, want {SourceID:%s Suggestion:%s}", tc.dir, got, tc.wantID, tc.wantSuggestion)
			}
		})
	}
}

func TestLocalDirectoryIdentityWithoutCatalog(t *testing.T) {
	if got := LocalDirectoryIdentity("/opt/models/Qwen/Qwen3-0.6B", nil); got.SourceID != "Qwen3-0.6B" || got.Suggestion != "" {
		t.Fatalf("empty catalog = %+v, want the directory name", got)
	}
	if got := LocalDirectoryIdentity("/", nil); got.SourceID != "/" {
		t.Fatalf("root = %+v", got)
	}
}
