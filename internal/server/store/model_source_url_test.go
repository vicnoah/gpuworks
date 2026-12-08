package store

import (
	"errors"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/bus"
	"gpuworks.ai/gpuworks/internal/testenv/memdb"
)

// Only an HTTP directory model has an address to move; its identity stays.
func TestSetModelSourceURLMovesOnlyADirectoryModel(t *testing.T) {
	st, err := Open(memdb.DSN(t, "model_source_url"), bus.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	directory, err := st.UpsertModel(&Model{Source: "url", SourceID: "Qwen/Qwen3-0.6B", SourceURL: "http://files.example:28800/models/Qwen3-0.6B", Name: "Qwen3-0.6B"})
	if err != nil {
		t.Fatal(err)
	}
	public, err := st.UpsertModel(&Model{Source: "huggingface", SourceID: "Qwen/Qwen3-0.6B", Revision: "main", Name: "Qwen3-0.6B"})
	if err != nil {
		t.Fatal(err)
	}

	if err := st.SetModelSourceURL(directory.ID, " http://files.example:28900/models/Qwen3-0.6B "); err != nil {
		t.Fatal(err)
	}
	got, err := st.GetModel(directory.ID)
	if err != nil || got.SourceURL != "http://files.example:28900/models/Qwen3-0.6B" || got.SourceID != "Qwen/Qwen3-0.6B" {
		t.Fatalf("model = %+v err = %v", got, err)
	}
	if err := st.SetModelSourceURL(public.ID, "http://files.example/models"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a public repository model took an address: %v", err)
	}
	if err := st.SetModelSourceURL(directory.ID+public.ID+1, "http://files.example/models"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a missing model: %v", err)
	}
}
