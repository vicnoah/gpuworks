package udocker

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"gpuworks.ai/gpuworks/internal/agent/runtime"
)

// awkwardEnv holds everything a deployment's environment rows accept: each
// value must reach udocker as one --env=K=V argument.
var awkwardEnv = map[string]string{
	"A": "x y", "B": `it's "q"`, "C": "$HOME `id` $(id)", "D": "line1\nline2",
	"E": "a=b=c", "F": "中文 值", "G": "",
}

// A root agent runs udocker as the dedicated user through `bash -lc` with
// one command string: the only place a launch passes through a shell. The
// string is run by a real shell against a udocker that records each argument
// NUL-terminated, so the test sees what udocker would receive.
func TestRunUserInvocationPassesEachEnvironmentValueAsOneArgument(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash is not installed")
	}
	dir := t.TempDir()
	record := filepath.Join(dir, "argv")
	fake := filepath.Join(dir, "udocker")
	if err := os.WriteFile(fake, []byte("#!/bin/sh\nfor a in \"$@\"; do printf '%s\\0' \"$a\"; done > '"+record+"'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	d := New(filepath.Join(dir, "base"))
	d.udockerExe = fake
	d.runUser, d.runUserHome = "udocker", dir
	spec := runtime.WorkloadSpec{Name: "gpuworks-x", Image: "img", Env: awkwardEnv, Entrypoint: []string{"vllm"}, Cmd: []string{"serve", "it's a model"}}
	inv := d.udockerInvocation(d.containerRunArgs(spec))
	if len(inv) != 7 || inv[0] != "runuser" || inv[4] != "bash" || inv[5] != "-lc" {
		t.Fatalf("invocation = %q", inv)
	}
	if out, err := exec.Command("bash", "-c", inv[6]).CombinedOutput(); err != nil {
		t.Fatalf("shell rejected the invocation %q: %v: %s", inv[6], err, out)
	}
	data, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	argv := strings.Split(strings.TrimSuffix(string(data), "\x00"), "\x00")
	got := map[string]string{}
	for _, arg := range argv {
		if kv, ok := strings.CutPrefix(arg, "--env="); ok {
			key, value, _ := strings.Cut(kv, "=")
			got[key] = value
		}
	}
	for key, want := range awkwardEnv {
		if value, ok := got[key]; !ok || value != want {
			t.Errorf("--env=%s = %q (present %v), want %q; argv %q", key, value, ok, want, argv)
		}
	}
	if n := len(argv); n < 2 || argv[n-2] != "serve" || argv[n-1] != "it's a model" {
		t.Errorf("command tail = %q", argv)
	}
}
