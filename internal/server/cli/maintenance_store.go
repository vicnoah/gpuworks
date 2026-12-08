package cli

import (
	"context"
	"errors"
	"log/slog"
	"path/filepath"

	"gpuworks.ai/gpuworks/internal/securefile"
	"gpuworks.ai/gpuworks/internal/server/app"
	"gpuworks.ai/gpuworks/internal/server/bus"
	"gpuworks.ai/gpuworks/internal/server/selfinstall"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// servingBackend is the database this build serves (app.ServingBackend).
// Tests replace it.
var servingBackend = app.ServingBackend

// servingBackend is the backend every maintenance command opens the
// database with: the one serve opens it with (docs/adr/0107 decision 1).
func (o Options) servingBackend() store.RuntimeBackend { return servingBackend() }

// openMaintenanceStore opens the database for migrate, reset-password,
// the plugin commands and extra commands: the core migrations, then the
// build's extension migrations, exactly as the server runs them when it
// starts. lockHeld says the caller already holds the data directory's
// server.lock (openStoppedHost).
func (o Options) openMaintenanceStore(dbPath string, policy securefile.Policy, lockHeld bool) (*store.Store, error) {
	opts := o.maintenanceOptions(policy)
	release, err := lockReplicatedDatabase(dbPath, opts.Backend, lockHeld)
	if err != nil {
		return nil, err
	}
	opts.Release = release
	return store.OpenMaintenance(context.Background(), dbPath, bus.New(), opts)
}

func (o Options) maintenanceOptions(policy securefile.Policy) store.OpenOptions {
	return store.OpenOptions{
		Policies:   []securefile.Policy{policy},
		Extensions: app.MigrationSets(o.Extensions),
		Backend:    o.servingBackend(),
	}
}

// lockReplicatedDatabase takes what a maintenance command needs before it
// opens a replicated database (docs/adr/0107 decisions 2, 3 and 5), in this
// order: the refusals the files decide, which create nothing; the data
// directory's server.lock, so that no server runs meanwhile and a starting
// one waits; and the refusal of a cluster member's directory. The returned
// function releases the lock; the store runs it once closed. SQLite needs
// none of this: it returns nil.
func lockReplicatedDatabase(dbPath string, backend store.RuntimeBackend, lockHeld bool) (func(), error) {
	if !backend.Replicated() {
		return nil, nil
	}
	if abs, err := filepath.Abs(dbPath); err == nil {
		dbPath = abs
	}
	if err := store.CheckMaintenanceDatabase(dbPath, backend); err != nil {
		return nil, err
	}
	dataDir := filepath.Dir(dbPath)
	release := func() {}
	if !lockHeld {
		var err error
		if release, err = requireServerStopped(dataDir); err != nil {
			return nil, err
		}
	}
	member, err := selfinstall.ClusterMember(dataDir)
	if err == nil && member {
		err = &store.ClusterMemberDatabaseError{Path: dbPath, Reason: "the cluster's enrollment configuration"}
	}
	if err != nil {
		release()
		return nil, err
	}
	return release, nil
}

// replicatedReadRefused reports that a replicated database refused a
// maintenance open for what it is or who holds it: a running server, another
// process, no database, another owner, a cluster member, or a SQLite file
// still to convert. The install-time host setup step reports these instead
// of failing; any other error (server.yaml, the package host) still fails.
func replicatedReadRefused(err error) bool {
	var running *serverRunningError
	var inUse *store.DatabaseInUseError
	var none *store.NoDatabaseError
	var owner *store.DatabaseOwnerError
	var member *store.ClusterMemberDatabaseError
	var convert *store.SQLiteConversionRequiredError
	return errors.As(err, &running) || errors.As(err, &inUse) || errors.As(err, &none) || errors.As(err, &owner) || errors.As(err, &member) || errors.As(err, &convert)
}

// logNamespaceVersions reports, after migrate, the schema version of each of
// the build's extension migration sets beside the core version.
func logNamespaceVersions(log *slog.Logger, st *store.Store, ext app.Extensions) error {
	for _, set := range app.MigrationSets(ext) {
		v, err := st.NamespaceVersion(set.Namespace)
		if err != nil {
			return err
		}
		log.Info("extension schema migrated", "namespace", set.Namespace, "version", v)
	}
	return nil
}
