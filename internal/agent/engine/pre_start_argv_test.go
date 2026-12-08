package engine

import (
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gpuworks.ai/gpuworks/internal/agent/runtime"
	"gpuworks.ai/gpuworks/internal/proto"
)

// The pre-start wrapper is a shell script, the one place the agent writes a
// launch as shell text. Run by a real shell, each pre_start_argv word must
// reach the preparation command as one argument, and the engine command must
// still be exec'd after it.
func TestPreStartWrapperPassesEachArgvWordWhole(t *testing.T) {
	words := []string{"x y", `it's "q"`, "$HOME `id` $(id)", "line1\nline2", "a=b=c", "中文 值"}
	record := filepath.Join(t.TempDir(), "argv")
	ws := runtime.WorkloadSpec{Entrypoint: []string{"/bin/sh", "-c"}, Cmd: []string{"echo engine started"}}
	argv := append([]string{"/bin/sh", "-c", `for a in "$@"; do printf '%s\0' "$a"; done > "$0"`, record}, words...)
	e := &Engine{stateDir: t.TempDir(), log: slog.New(slog.DiscardHandler)}
	if err := e.applyPreStart(&ws, proto.InstanceDesiredState{UUID: "instance/pre-start-words", ResolvedLaunch: proto.ResolvedLaunch{PreStartArgv: argv}}); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("/bin/sh", append([]string{ws.Mounts[0].Source}, ws.Cmd...)...).CombinedOutput()
	if err != nil || strings.TrimSpace(string(out)) != "engine started" {
		t.Fatalf("wrapper = %q, %v", out, err)
	}
	data, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Split(strings.TrimSuffix(string(data), "\x00"), "\x00"); !slices.Equal(got, words) {
		t.Fatalf("preparation received %q, want %q", got, words)
	}
}
