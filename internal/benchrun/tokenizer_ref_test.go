package benchrun

import "testing"

func TestTokenizerFileRefNamesOnlyWhatTheLoaderWouldOpen(t *testing.T) {
	for _, tc := range []struct {
		ref, file string
		named     bool
	}{
		{"", "", false},
		{"  ", "", false},
		{"hf://org/model", "", false},
		{"ms://org/model@0123456789012345678901234567890123456789", "", false},
		{"https://example.invalid/tokenizer.json", "", false},
		{"http://example.invalid/tokenizer.json", "", false},
		{"engine:", "", false},
		{"engine:hf://org/model", "", false},
		{"engine:/models/m/tokenizer.json", "/models/m/tokenizer.json", true},
		{" /data/benchmark-artifacts/tokenizer-1.json\n", "/data/benchmark-artifacts/tokenizer-1.json", true},
		{"artifact://tokenizer-1.json", "artifact://tokenizer-1.json", true},
		{"tokenizer.json", "tokenizer.json", true},
		{"s3://bucket/tokenizer.json", "s3://bucket/tokenizer.json", true},
	} {
		file, named := TokenizerFileRef(tc.ref)
		if file != tc.file || named != tc.named {
			t.Errorf("TokenizerFileRef(%q) = %q, %v; want %q, %v", tc.ref, file, named, tc.file, tc.named)
		}
	}
}

func TestManagedTokenizerRefIsTheShapeUploadAndFetchWrite(t *testing.T) {
	for file, want := range map[string]bool{
		"/var/lib/gpuworks/benchmark-artifacts/tokenizer-1.json":       true,
		"/srv/other/benchmark-artifacts/tokenizer-fetched-ab.tiktoken": true,
		"/var/lib/gpuworks/benchmark-artifacts/./tokenizer-1.json":     false,
		"artifact://tokenizer-1.json":                                  true,
		"artifact://tokenizer-1.tiktoken":                              true,
		"artifact://tokenizer-1.txt":                                   false,
		"artifact://../tokenizer-1.json":                               false,
		"artifact://detail.json":                                       false,
		"/var/lib/gpuworks/benchmark-artifacts/detail-1.jsonl.gz":      false,
		"/var/lib/gpuworks/benchmark-artifacts/sub/tokenizer-1.json":   false,
		"/var/lib/gpuworks/benchmark-artifacts/../tokenizer-1.json":    false,
		"/tmp/TestA/008/tokenizer.json":                                false,
		"/models/m/tokenizer.json":                                     false,
		"benchmark-artifacts/tokenizer-1.json":                         false,
		"s3://bucket/tokenizer.json":                                   false,
	} {
		if got := ManagedTokenizerRef(file, "server"); got != want {
			t.Errorf("ManagedTokenizerRef(%q, server) = %v, want %v", file, got, want)
		}
		// A node reads its own disk: nothing it names is a server file.
		if ManagedTokenizerRef(file, "node-uuid") {
			t.Errorf("ManagedTokenizerRef(%q, node) is managed", file)
		}
	}
}

func TestArtifactTokenizerNameRefusesNamesThatLeaveTheDirectory(t *testing.T) {
	for _, tc := range []struct {
		file, name string
		artifact   bool
	}{
		{"artifact://tokenizer-1.json", "tokenizer-1.json", true},
		{"artifact://../tokenizer-1.json", "", true},
		{"artifact://a/tokenizer-1.json", "", true},
		{"artifact://tokenizer-1.txt", "", true},
		{"artifact://tokenizer-1.tiktoken", "tokenizer-1.tiktoken", true},
		{"artifact://.tiktoken", "", true},
		{"artifact://", "", true},
		{"/data/benchmark-artifacts/tokenizer-1.json", "", false},
	} {
		name, artifact := ArtifactTokenizerName(tc.file)
		if name != tc.name || artifact != tc.artifact {
			t.Errorf("ArtifactTokenizerName(%q) = %q, %v; want %q, %v", tc.file, name, artifact, tc.name, tc.artifact)
		}
	}
}

// ADR 0120 decision 2.4: a run keeps the reference it was created with, and
// the executing server resolves it by name in its own artifact directory,
// artifact:// and an older upload's absolute path of another member alike.
func TestManagedTokenizerNameResolvesNewAndOlderReferencesByName(t *testing.T) {
	for _, tc := range []struct {
		file, name string
		managed    bool
	}{
		{"artifact://tokenizer-0123456789abcdef.json", "tokenizer-0123456789abcdef.json", true},
		{"artifact://tokenizer-0123456789abcdef.tiktoken", "tokenizer-0123456789abcdef.tiktoken", true},
		{"/var/lib/other-member/benchmark-artifacts/tokenizer-1733412345678901234.json", "tokenizer-1733412345678901234.json", true},
		{"/srv/x/benchmark-artifacts/tokenizer-fetched-0123456789abcdef.tiktoken", "tokenizer-fetched-0123456789abcdef.tiktoken", true},
		{"artifact://../tokenizer-1.json", "", false},
		{"artifact://detail.json", "", false},
		{"/srv/x/benchmark-artifacts/detail-1.jsonl.gz", "", false},
		{"/srv/x/benchmark-artifacts/./tokenizer-1.json", "", false},
		{"/srv/x/other/tokenizer-1.json", "", false},
		{"benchmark-artifacts/tokenizer-1.json", "", false},
		{"/models/m/tokenizer.json", "", false},
	} {
		name, managed := ManagedTokenizerName(tc.file)
		if name != tc.name || managed != tc.managed {
			t.Errorf("ManagedTokenizerName(%q) = %q, %v; want %q, %v", tc.file, name, managed, tc.name, tc.managed)
		}
	}
	if got := ArtifactTokenizerRef("tokenizer-0123456789abcdef.json"); got != "artifact://tokenizer-0123456789abcdef.json" {
		t.Fatalf("ArtifactTokenizerRef = %q", got)
	}
}
