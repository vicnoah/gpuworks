package docker

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/agent/runtime"
)

// StampedLogs asks docker for its time of each line and, given since, for the
// lines from then on, written as seconds.nanoseconds; the stream is docker's
// output as it is (`--timestamps` writes RFC 3339 with nine digits, a space,
// the line).
func TestStampedLogsAsksDockerForTimesFromSince(t *testing.T) {
	binDir := t.TempDir()
	argsFile := filepath.Join(t.TempDir(), "args")
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$DOCKER_ARGS_FILE\"\n" +
		"printf '2026-12-09T10:00:00.000000001Z same line\\n2026-12-09T10:00:00.000000001Z same line\\n'\n"
	if err := os.WriteFile(filepath.Join(binDir, "docker"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir)
	t.Setenv("DOCKER_ARGS_FILE", argsFile)
	var d runtime.StampedLogReader = New()
	since := time.Unix(1765274400, 123).UTC()
	for _, tc := range []struct {
		follow bool
		tail   int
		since  time.Time
		want   string
	}{
		{true, 0, since, "logs --timestamps -f --since 1765274400.000000123 c1"},
		{true, 50, time.Time{}, "logs --timestamps -f --tail 50 c1"},
		{false, 0, since, "logs --timestamps --since 1765274400.000000123 c1"},
	} {
		rc, err := d.StampedLogs(context.Background(), "c1", tc.follow, tc.tail, tc.since)
		if err != nil {
			t.Fatal(err)
		}
		out, err := io.ReadAll(rc)
		_ = rc.Close()
		if err != nil || string(out) != "2026-12-09T10:00:00.000000001Z same line\n2026-12-09T10:00:00.000000001Z same line\n" {
			t.Fatalf("output %q, %v", out, err)
		}
		raw, err := os.ReadFile(argsFile)
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Join(strings.Fields(string(raw)), " "); got != tc.want {
			t.Fatalf("argv %q, want %q", got, tc.want)
		}
	}
}
