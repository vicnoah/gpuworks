package testenv

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// A harness agent stands for no machine, so it must not follow the test
// machine's journal: with a thousand of them (the fleet tests) that was one
// journalctl per agent, restarted every 30 s. A journalctl first on PATH
// records any run; the agent comes online, runs its background loops (the
// node-log follower starts with them), and none is recorded.
func TestHarnessAgentsRunNoJournalctl(t *testing.T) {
	dir := t.TempDir()
	record := filepath.Join(dir, "calls")
	script := "#!/bin/sh\necho \"$@\" >> '" + record + "'\n"
	if err := os.WriteFile(filepath.Join(dir, "journalctl"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	env := New(t)
	node := env.AddNode("quiet", WithGPUs(1, GPUSpec{Model: "A100", VRAMMB: 24576}))
	env.WaitNodeOnline(t, node.Name)
	// The background loops start at registration; the follower would have
	// opened its stream within this window.
	time.Sleep(500 * time.Millisecond)
	if data, err := os.ReadFile(record); err == nil {
		t.Fatalf("a harness agent ran journalctl %q", data)
	} else if !os.IsNotExist(err) {
		t.Fatal(err)
	}
}
