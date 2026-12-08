//go:build linux && dqlite

package store

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	"gorm.io/gorm"

	"gpuworks.ai/gpuworks/internal/server/bus"
)

// openMaintenance opens an existing single-member database for a
// maintenance command (OpenMaintenance): it refuses what the files decide
// before the lease, takes the lease without creating the data directory,
// decides again under it, runs the database process as the directory's
// owner, and applies the core and extension schemas as serve does.
func (replicatedRuntimeDatabase) openMaintenance(ctx context.Context, path string, b *bus.Bus, o OpenOptions) (*Store, error) {
	return openMaintenanceReplica(ctx, path, b, o, runtimeOpenMaintenance)
}

// readMaintenance is openMaintenance without migrations or a schema check,
// for the read-only maintenance reads: the database process still writes
// its Raft bookkeeping, but no business row is written.
func (replicatedRuntimeDatabase) readMaintenance(ctx context.Context, path string, o OpenOptions, read func(context.Context, *gorm.DB) error) error {
	st, err := openMaintenanceReplica(ctx, path, bus.New(), o, runtimeOpenRead)
	if err != nil {
		return err
	}
	return errors.Join(read(ctx, st.db.WithContext(ctx)), st.Close())
}

func openMaintenanceReplica(ctx context.Context, path string, b *bus.Bus, o OpenOptions, mode runtimeOpenMode) (*Store, error) {
	if _, err := inspectMaintenanceReplica(path); err != nil {
		return nil, err
	}
	if mode == runtimeOpenMaintenance {
		if err := checkRuntimeDirectoryPolicy(path, o.Policies...); err != nil {
			return nil, err
		}
	}
	st, err := openRuntimeWithLock(ctx, path, b, true, lockMaintenanceDatabase, func(ctx context.Context, path string, b *bus.Bus, _ bool) (*Store, error) {
		// The lease is held: what the files said before may have changed,
		// and only now is the account to run as decided.
		as, err := inspectMaintenanceReplica(path)
		if err != nil {
			return nil, err
		}
		if err := refuseMemberDatabase(path); err != nil {
			return nil, err
		}
		return openRuntimeDatabaseMode(ctx, path, b, mode, as)
	})
	if err != nil {
		return nil, err
	}
	if mode != runtimeOpenMaintenance {
		return st, nil
	}
	if err := st.initializeExtensionSchemas(ctx, o.Extensions); err != nil {
		return nil, errors.Join(err, st.Close())
	}
	if err := checkRuntimeDirectoryPolicy(path, o.Policies...); err != nil {
		return nil, errors.Join(err, st.Close())
	}
	return st, nil
}

// refuseMemberDatabase refuses, under the runtime lease, the native
// directory of a cluster member: one with a second member or with a
// transport identity. A single server's database has neither.
func refuseMemberDatabase(path string) error {
	expanded, err := HasExpandedRuntime(path)
	if err != nil {
		return err
	}
	if expanded {
		return &ClusterMemberDatabaseError{Path: path, Reason: "a second member"}
	}
	for _, name := range []string{".transport-required", ".transport"} {
		if _, err := os.Lstat(filepath.Join(path+".dqlite", name)); err == nil {
			return &ClusterMemberDatabaseError{Path: path, Reason: "a member transport identity"}
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}
