package cli

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"time"

	"gpuworks.ai/gpuworks/internal/logging"
	"gpuworks.ai/gpuworks/internal/server/app"
	"gpuworks.ai/gpuworks/internal/server/selfinstall"
	"gpuworks.ai/gpuworks/internal/server/store"
	"gpuworks.ai/gpuworks/internal/version"
)

// consoleUpgradeConfirmTimeout is how long a new binary started by a console
// upgrade has to answer on /healthz as its own release, migrations included.
var consoleUpgradeConfirmTimeout = 15 * time.Minute

// guardConsoleUpgrade runs before the database is opened. When a console
// upgrade is waiting for this start it counts the start; when the new binary
// has used up its starts the previous version and its database come back and
// the process exits for the service manager to start them (ADR 0040).
func guardConsoleUpgrade(cfg app.Config, log *slog.Logger, policy selfinstall.StartPolicy) (*selfinstall.PendingUpgrade, selfinstall.Layout, error) {
	if cfg.ConfigPath == "" {
		return nil, selfinstall.Layout{}, nil
	}
	layout := selfinstall.NewLayout(selfinstall.DirOfConfig(cfg.ConfigPath), cfg.DataDir, "")
	guard, err := selfinstall.GuardStartFor(layout, version.Version, serviceMode(), time.Now(), policy)
	if err != nil && guard.RolledBack && guard.Pending != nil {
		// This release refuses the database the console upgrade left it:
		// the previous version is back without waiting for its starts, and
		// the database was never opened (docs/adr/0093 amendment R3).
		log.Error("console upgrade refused by this release before it opened the database; the previous version is restored and the database was left as it was",
			append(failureAttrs(err), "from", guard.Pending.From, "to", guard.Pending.To, "backup", guard.Pending.Backup)...)
		return nil, layout, fmt.Errorf("upgrade to %s rolled back to %s: %w", guard.Pending.To, guard.Pending.From, err)
	}
	if err != nil {
		// The snapshot lacks the replicated database, or a restore of it is
		// half done: opening the database now could migrate the only copy
		// (docs/adr/0108 decision 5). The service manager starts us again.
		if guard.Hold {
			log.Error("console upgrade guard; the database is not opened", "error", err)
			return nil, layout, fmt.Errorf("console upgrade guard: %w", err)
		}
		log.Error("console upgrade guard", "error", err)
	}
	if d := guard.Discarded; d != nil {
		log.Warn("removed a console upgrade marker left for another release; this binary was installed some other way",
			"marker_to", d.To, "marker_from", d.From, "running", version.Version)
	}
	if guard.RolledBack && guard.Pending == nil {
		log.Error("finished an interrupted restore; exiting so the restored version starts", "backup", guard.Finished)
		return nil, layout, fmt.Errorf("finished the interrupted restore of %s", guard.Finished)
	}
	if guard.RolledBack {
		log.Error("console upgrade did not come up; the previous version and its database are restored",
			"from", guard.Pending.From, "to", guard.Pending.To, "backup", guard.Pending.Backup)
		return nil, layout, fmt.Errorf("upgrade to %s rolled back to %s", guard.Pending.To, guard.Pending.From)
	}
	if guard.Pending != nil {
		log.Info("console upgrade starting", "from", guard.Pending.From, "to", guard.Pending.To, "start", guard.Pending.Starts)
	}
	return guard.Pending, layout, nil
}

// countConsoleUpgradeStart counts this start against a console upgrade's
// marker before serve parses its flags or reads its configuration
// (selfinstall.CountStartEarly), and reports whether it did, so the start
// guard does not count it again. When the count used up the new release's
// starts the previous release is restored, and serve exits for the service
// manager to start it. A count that fails otherwise is left to the guard.
// The supervisor is not counted: it starts serve without the flag, and each
// of those starts is counted, so counting the supervisor too would use one
// of the new release's starts up before any of them.
func countConsoleUpgradeStart(log *slog.Logger, args []string) (bool, error) {
	if selfinstall.SuperviseRequested(args) {
		return false, nil
	}
	early, err := selfinstall.CountStartEarly(configFlag(args), version.Version, serviceMode(), time.Now(),
		func(dataDir string) (func(), error) { return takeServerLock(dataDir, serverLockWait) })
	if g := early.Guard; g != nil && g.Pending != nil {
		if g.RolledBack {
			log.Error("console upgrade did not come up; the previous version and its database are restored",
				"from", g.Pending.From, "to", g.Pending.To, "backup", g.Pending.Backup)
			return true, fmt.Errorf("upgrade to %s rolled back to %s", g.Pending.To, g.Pending.From)
		}
		log.Error("console upgrade did not come up and its rollback failed", "to", g.Pending.To, "backup", g.Pending.Backup, "error", err)
		return true, fmt.Errorf("console upgrade guard: %w", err)
	}
	if err != nil {
		log.Warn("console upgrade: this start was not counted before the configuration was read; the start guard counts it", "error", err)
		return false, nil
	}
	return early.Counted, nil
}

// configFlag is the --config of serve's arguments as given, read without
// parsing them: the count runs before the flags are parsed, so a flag this
// release does not know cannot stop it. Both "-config" and "--config", with
// the value joined by "=" or as the next argument, as package flag reads
// them: the last one given counts, the argument after a bare one is its
// value whatever it is, and nothing after "--" is a flag. "" without one.
func configFlag(args []string) string {
	config := ""
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			break
		}
		name, value, joined := strings.Cut(strings.TrimPrefix(strings.TrimPrefix(a, "-"), "-"), "=")
		if !strings.HasPrefix(a, "-") || name != "config" {
			continue
		}
		switch {
		case joined:
			config = value
		case i+1 < len(args):
			config = args[i+1]
			i++
		}
	}
	return config
}

// confirmConsoleUpgrade waits for this server to answer as the new release and
// records the upgrade. A server that never answers exits, so the next start
// rolls back instead of leaving a binary that does not work in place.
func confirmConsoleUpgrade(ctx context.Context, log *slog.Logger, layout selfinstall.Layout, pending selfinstall.PendingUpgrade, loopback string) {
	err := selfinstall.WaitConfirmed(ctx, layout, pending, serviceMode(), loopback+"/healthz", consoleUpgradeConfirmTimeout, selfinstall.DefaultBackupKeep)
	switch {
	case err == nil:
		log.Info("console upgrade confirmed", "from", pending.From, "to", pending.To)
	case errors.Is(err, selfinstall.ErrHistoryNotRecorded):
		log.Warn("console upgrade confirmed without an install history entry", "from", pending.From, "to", pending.To, "error", err)
	case ctx.Err() != nil:
	default:
		log.Error("console upgrade did not become healthy; exiting so the next start rolls back", "to", pending.To, "error", err)
		// The server's deferred log closer does not run past os.Exit.
		logging.Flush()
		exitProcess(1)
	}
}

// startPolicy is what the start guard knows of this build: where the main
// database is, whether the build refuses a SQLite one (it serves the
// replicated database), and its error-code mapping. The community build
// opens SQLite and maps nothing, so its guard is the one it always was.
func (o Options) startPolicy(cfg app.Config) selfinstall.StartPolicy {
	policy := selfinstall.StartPolicy{DBPath: cfg.DBPath, ErrorCodes: o.ErrorCodes}
	if o.servingBackend().Replicated() {
		installDir := selfinstall.DirOfConfig(cfg.ConfigPath)
		policy.RefuseSQLite = func(path string) error {
			return &store.SQLiteConversionRequiredError{Database: path, InstallDir: installDir}
		}
	}
	return policy
}

// serviceMode is how this server is kept running, as the install history
// names it: a systemd unit, a launch daemon, or the detached supervisor of
// --no-systemd.
func serviceMode() string {
	if mode := selfinstall.ManagedMode(); mode != "" {
		return mode
	}
	return selfinstall.ModeNohup
}

// exitProcess ends the process; a test replaces it.
var exitProcess = os.Exit
