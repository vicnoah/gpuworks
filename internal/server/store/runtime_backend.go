package store

import (
	"context"

	"gorm.io/gorm"

	"gpuworks.ai/gpuworks/internal/server/bus"
)

// RuntimeBackend is the database a runtime Store runs on. The zero value is
// SQLite, the single-node database of the community server. A server built
// with the cluster runtime passes the replicated backend instead; nothing is
// selected at compile time and nothing is registered.
type RuntimeBackend struct {
	// database is nil for SQLite.
	database runtimeDatabase
}

// runtimeDatabase is what differs between the backends: how each kind of
// runtime open reaches its database under the runtime lease, and which of
// its errors mean only that a leader could not be reached.
type runtimeDatabase interface {
	// open is the single-member open, or with existing the open for offline
	// metadata operations.
	open(ctx context.Context, path string, b *bus.Bus, existing bool) (*Store, error)
	// openWith is the single-member open with OpenWith's options.
	openWith(ctx context.Context, path string, b *bus.Bus, o OpenOptions) (*Store, error)
	// openForMigration opens a stopped single-member database and applies
	// only schema migrations.
	openForMigration(ctx context.Context, path string, b *bus.Bus, existing bool) (*Store, error)
	// openEstablishedCluster reopens a multi-member database without startup
	// writes.
	openEstablishedCluster(ctx context.Context, path string, b *bus.Bus, existing bool) (*Store, error)
	// openLegacyExpanded reopens a multi-member database of the schema
	// before coordinated migration.
	openLegacyExpanded(ctx context.Context, path string, b *bus.Bus, existing bool) (*Store, error)
	// openMaintenance is the open of a maintenance command
	// (OpenMaintenance).
	openMaintenance(ctx context.Context, path string, b *bus.Bus, o OpenOptions) (*Store, error)
	// readMaintenance opens an existing database the way openMaintenance
	// does, without migrating or checking its schema, and hands read its
	// connection.
	readMaintenance(ctx context.Context, path string, o OpenOptions, read func(context.Context, *gorm.DB) error) error
	leaderUnavailable(err error) bool
	readInterrupted(err error) bool
	// writerBusy reports a statement that did not run because the
	// database's one writer stayed taken: the transaction changed nothing
	// and may be run again whole.
	writerBusy(err error) bool
}

func (b RuntimeBackend) runtimeDatabase() runtimeDatabase {
	if b.database == nil {
		return sqliteRuntimeDatabase{}
	}
	return b.database
}

// Replicated reports whether this backend is the replicated database of a server built with the cluster runtime; the zero value (SQLite) is not.
func (b RuntimeBackend) Replicated() bool { return b.database != nil }

// ReplicatedLeaderUnavailable reports a dial that found no elected leader.
// It is always false on SQLite: a local connection has no leader to elect.
func (b RuntimeBackend) ReplicatedLeaderUnavailable(err error) bool {
	return b.runtimeDatabase().leaderUnavailable(err)
}

// ReplicatedReadInterrupted reports a failure response of the replicated
// database that interrupted a read during a leadership transfer; callers may
// retry only side-effect-free reads on it. It is always false on SQLite: a
// local read has no leadership transfer to retry across.
func (b RuntimeBackend) ReplicatedReadInterrupted(err error) bool {
	return b.runtimeDatabase().readInterrupted(err)
}

// writerBusy reports a write that did not run because the database's one
// writer stayed taken; the transaction it was in changed nothing.
func (s *Store) writerBusy(err error) bool {
	return s.RuntimeBackend().runtimeDatabase().writerBusy(err)
}

// RuntimeBackend is the backend whose connections this Store holds, so a
// caller with one of its errors can classify it, or reopen the same database
// after the Store is closed. A Store that Open or OpenWith returned is on
// SQLite.
func (s *Store) RuntimeBackend() RuntimeBackend {
	if s == nil || s.storeState == nil {
		return RuntimeBackend{}
	}
	return s.backend
}
