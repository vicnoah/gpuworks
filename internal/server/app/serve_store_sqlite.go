//go:build !linux || !dqlite

package app

import (
	"log/slog"

	"gpuworks.ai/gpuworks/internal/server/bus"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// openClosedMember never finds a member: this build has no replicated
// database, so every server is a single node.
func openClosedMember(Config, *bus.Bus, *slog.Logger) (*App, error) { return nil, nil }

// ServingBackend is the database this build serves: SQLite, the zero
// backend. serve and every maintenance command open the database with it
// (docs/adr/0107).
func ServingBackend() store.RuntimeBackend { return store.RuntimeBackend{} }

// openServeStore opens the single-node SQLite store.
func openServeStore(cfg Config, events *bus.Bus, log *slog.Logger) (*store.Store, string, haRuntime, error) {
	st, master, err := openCredentialStore(cfg, events, log)
	return st, master, nil, err
}
