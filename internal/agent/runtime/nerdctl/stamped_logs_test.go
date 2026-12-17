package nerdctl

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

// StampedLogs runs `nerdctl logs --timestamps` in the driver's namespace,
// from since on.
func TestStampedLogsAsksNerdctlForTimesFromSince(t *testing.T) {
	argsFile := filepath.Join(t.TempDir(), "args")
	installFakeNerdctl(t, "printf '%s\\n' \"$@\" > '"+argsFile+"'; printf '2026-12-09T10:00:00.5Z a\\n'")
	var d runtime.StampedLogReader = New()
	rc, err := d.StampedLogs(context.Background(), "c1", true, 0, time.Unix(1765274400, 500000000))
	if err != nil {
		t.Fatal(err)
	}
	out, _ := io.ReadAll(rc)
	_ = rc.Close()
	if string(out) != "2026-12-09T10:00:00.5Z a\n" {
		t.Fatalf("output %q", out)
	}
	raw, err := os.ReadFile(argsFile)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := strings.Join(strings.Fields(string(raw)), " "), "-n "+Namespace+" logs --timestamps -f --since 1765274400.500000000 c1"; got != want {
		t.Fatalf("argv %q, want %q", got, want)
	}
}
