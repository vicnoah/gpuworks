package hostproc

import (
	"bytes"
	"context"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"

	"gpuworks.ai/gpuworks/internal/agent/runtime"
)

// A host workload's argv carries the deployment's extra_args, and with them
// credentials such as --api-key: the run record names the flag, not its value.
func TestRunRecordRedactsCredentialArguments(t *testing.T) {
	const image = "gpuworks/env-test:1"
	d := newTestDriver(t, image)
	var buf bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })

	spec := runtime.WorkloadSpec{
		Name: "gpuworks-inst-1", Image: image,
		Cmd: []string{"--api-key", "s3cret-key", "--hf-token=s3cret-hf"},
		Env: map[string]string{"OUT": filepath.Join(t.TempDir(), "out")},
	}
	id, err := d.Run(context.Background(), spec)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Remove(context.Background(), id) })
	logged := buf.String()
	if !strings.Contains(logged, `msg="runtime command"`) || strings.Contains(logged, "s3cret") {
		t.Fatalf("run record = %q", logged)
	}
}
