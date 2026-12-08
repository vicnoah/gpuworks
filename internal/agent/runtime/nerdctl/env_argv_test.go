package nerdctl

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

// The fake nerdctl records each argument of the run NUL-terminated (and
// refuses the image inspect Run makes first, which Run tolerates), so the
// test sees the argv handed to exec, not a rendering of it.
func TestRunPassesEachEnvironmentValueAsOneArgument(t *testing.T) {
	record := filepath.Join(t.TempDir(), "argv")
	installFakeNerdctl(t, "case \"$3\" in run) for a in \"$@\"; do printf '%s\\0' \"$a\"; done > '"+record+"'; echo abc123; exit 0;; esac; echo 'no such image' >&2; exit 1")
	id, err := New().Run(context.Background(), runtime.WorkloadSpec{Name: "gpuworks-x", Image: "img", Env: awkwardEnv})
	if err != nil || id != "abc123" {
		t.Fatalf("Run = %q, %v", id, err)
	}
	data, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	argv := strings.Split(strings.TrimSuffix(string(data), "\x00"), "\x00")
	got := map[string]string{}
	for i := 0; i+1 < len(argv); i++ {
		if argv[i] == "-e" {
			key, value, _ := strings.Cut(argv[i+1], "=")
			got[key] = value
			i++
		}
	}
	for key, want := range awkwardEnv {
		if value, ok := got[key]; !ok || value != want {
			t.Errorf("-e %s = %q (present %v), want %q; argv %q", key, value, ok, want, argv)
		}
	}
}
