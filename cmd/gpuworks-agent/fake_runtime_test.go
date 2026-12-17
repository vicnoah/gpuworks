package main

import (
	"io"
	"log/slog"
	"path/filepath"
	"testing"

	agentapp "gpuworks.ai/gpuworks/internal/agent/app"
)

// A process-test agent (the recording runtime) stands for no machine, so it
// ships no node logs; without the recording runtime the agent follows the
// host's journal as a real node does.
func TestProcessTestAgentFollowsNoHostJournal(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	t.Setenv("GPUWORKS_FAKE_RUNTIME_RECORD", filepath.Join(t.TempDir(), "record.jsonl"))
	var cfg agentapp.Config
	if err := applyFakeRuntime(&cfg, log); err != nil {
		t.Fatal(err)
	}
	if cfg.NodeLogs != agentapp.NoNodeLogs {
		t.Fatalf("NodeLogs = %v, want NoNodeLogs for a process-test agent", cfg.NodeLogs)
	}

	t.Setenv("GPUWORKS_FAKE_RUNTIME_RECORD", "")
	cfg = agentapp.Config{}
	if err := applyFakeRuntime(&cfg, log); err != nil {
		t.Fatal(err)
	}
	if cfg.NodeLogs != nil {
		t.Fatalf("NodeLogs = %v, want the host's journal (nil) for a real node", cfg.NodeLogs)
	}
}
