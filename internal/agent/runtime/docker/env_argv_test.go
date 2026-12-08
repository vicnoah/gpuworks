package docker

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gpuworks.ai/gpuworks/internal/agent/runtime"
)

// awkwardEnv holds everything a deployment's environment rows accept: each
// value must reach the CLI as the one argument "-e" is followed by.
var awkwardEnv = map[string]string{
	"A": "x y", "B": `it's "q"`, "C": "$HOME `id` $(id)", "D": "line1\nline2",
	"E": "a=b=c", "F": "中文 值", "G": "",
}

// envFlagValues reads every "-e K=V" pair from argv.
func envFlagValues(t *testing.T, argv []string) map[string]string {
	t.Helper()
	got := map[string]string{}
	for i := 0; i < len(argv); i++ {
		if argv[i] != "-e" {
			continue
		}
		if i+1 == len(argv) {
			t.Fatalf("argv ends with -e: %q", argv)
		}
		i++
		key, value, ok := strings.Cut(argv[i], "=")
		if !ok {
			t.Fatalf("-e %q has no =", argv[i])
		}
		got[key] = value
	}
	return got
}

// The fake docker records each argument NUL-terminated, so the test sees the
// argv Run handed to exec, not a rendering of it.
func TestRunPassesEachEnvironmentValueAsOneArgument(t *testing.T) {
	record := filepath.Join(t.TempDir(), "argv")
	installFakeDocker(t, "for a in \"$@\"; do printf '%s\\0' \"$a\"; done > '"+record+"'; echo abc123")
	id, err := New().Run(context.Background(), runtime.WorkloadSpec{Name: "gpuworks-x", Image: "img", Env: awkwardEnv})
	if err != nil || id != "abc123" {
		t.Fatalf("Run = %q, %v", id, err)
	}
	data, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	argv := strings.Split(strings.TrimSuffix(string(data), "\x00"), "\x00")
	got := envFlagValues(t, argv)
	for key, want := range awkwardEnv {
		if value, ok := got[key]; !ok || value != want {
			t.Errorf("-e %s = %q (present %v), want %q; argv %q", key, value, ok, want, argv)
		}
	}
}
