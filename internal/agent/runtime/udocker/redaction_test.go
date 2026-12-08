package udocker

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gpuworks.ai/gpuworks/internal/agent/runtime"
)

// The udocker CLI launch states each variable as --env=K=V, so the run
// record would print a credential the deployment set in its environment; it
// names the variable and redacts its whole value.
func TestRunRecordRedactsCredentialEnvironment(t *testing.T) {
	t.Setenv(launcherEnv, "udocker") // pins the udocker CLI launcher
	base := t.TempDir()
	d := New(base)
	d.provisioned = true
	d.udockerExe = filepath.Join(base, "fake-udocker")
	d.prootPath = filepath.Join(base, "proot")
	d.stateDir = filepath.Join(base, "state")
	d.udockerDir = filepath.Join(base, "udocker")
	d.hostTmpRoot = t.TempDir()
	if err := os.MkdirAll(d.stateDir, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.procs().Forget("demo") })
	if err := os.MkdirAll(filepath.Join(d.udockerDir, "containers", "demo", "ROOT", "etc"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(d.udockerExe, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })

	spec := runtime.WorkloadSpec{Name: "demo", Image: "fixture:latest", Env: map[string]string{"HF_TOKEN": "s3cret with space", "A": "x y"}}
	if _, err := d.RunWithProgress(context.Background(), spec, func(string, string) {}); err != nil {
		t.Fatalf("RunWithProgress: %v", err)
	}
	var record string
	for _, line := range strings.Split(buf.String(), "\n") {
		if strings.Contains(line, `msg="runtime command"`) && strings.Contains(line, `args="run `) {
			record = line
		}
	}
	if record == "" || strings.Contains(record, "s3cret") || strings.Contains(record, " space") ||
		!strings.Contains(record, "--env=HF_TOKEN=<redacted>") || !strings.Contains(record, `'--env=A=x y'`) {
		t.Fatalf("run record = %q (log %q)", record, buf.String())
	}
}
