package selfinstall

import (
	"context"
	"fmt"
	"os"
	osuser "os/user"
	"strings"
	"time"
)

// The start preflight and the early start count make a console upgrade roll
// back a release that exits before its start guard (docs/adr/0040
// amendment 2026-12-09). The guard runs inside the release being installed:
// a release that fails earlier (its flags, its configuration, a panic while
// it initialises) never counts a start, and the service manager restarts it
// for ever. So the release that is known to work, the running one, starts
// the new one once before it stops (preflight), and the new one counts its
// start before anything else it does (CountStartEarly).
const (
	// StartPreflightEnv set to "1" makes `serve` a preflight: it does what a
	// start does up to the start guard - parse its flags, read its
	// configuration, set up its logging to stderr - then prints
	// StartPreflightOK and exits 0, before it takes the server lock, counts a
	// start or opens anything.
	StartPreflightEnv = "GPUWORKS_START_PREFLIGHT"
	// StartPreflightOK is the line a preflight prints when it got to the
	// guard. Exiting 0 is not enough: a release that printed its usage and
	// exited 0 never got there.
	StartPreflightOK = "gpuworks start preflight: ok"
	// consoleProtocolPreflight is the console upgrade protocol from which a
	// release answers the preflight.
	consoleProtocolPreflight = 3
	// startPreflightTimeout bounds the preflight; a start that does not get
	// to its guard in this time would not come up either.
	startPreflightTimeout = time.Minute
	// preflightDetailBytes is how much of the start and of the end of what a
	// failed preflight printed on stderr its error carries: the cause is
	// first when serve's flags refuse (the usage follows it) or a package
	// panics (its stack follows), and last when serve returns an error.
	preflightDetailBytes = 1 << 10
)

// StartPreflight reports whether this process is a start preflight.
func StartPreflight() bool { return os.Getenv(StartPreflightEnv) == "1" }

// StartPreflightError is a release that does not get to its start guard when
// started with the running server's arguments. Nothing was changed; the
// running server stays as it is.
type StartPreflightError struct {
	Release string
	// Detail is how the preflight failed: its exit and the end of what it
	// printed on stderr.
	Detail string
}

func (e *StartPreflightError) Error() string {
	return fmt.Sprintf("release %s does not start with this server's arguments and configuration (%s); nothing was changed", e.Release, e.Detail)
}

// preflightStart starts staged as the service would, with the running
// server's arguments (Deps.ServeArgs) and StartPreflightEnv, and refuses the
// release unless it gets to its start guard.
func (i *Installer) preflightStart(ctx context.Context, staged, releaseID string) error {
	args := i.deps.ServeArgs
	if len(args) == 0 {
		return &StartPreflightError{Release: releaseID, Detail: "the running server's arguments are not known"}
	}
	ctx, cancel := context.WithTimeout(ctx, startPreflightTimeout)
	defer cancel()
	stderr := &headTailBuffer{limit: preflightDetailBytes}
	out, err := i.deps.Run.Output(ctx, Command{Path: staged, Args: args, Env: []string{StartPreflightEnv + "=1"}, Stderr: stderr})
	if err == nil && lastLine(out) == StartPreflightOK {
		return nil
	}
	detail := "it exited before its start guard"
	if err != nil {
		detail = err.Error()
	}
	if s := strings.TrimSpace(stderr.String()); s != "" {
		detail += ": " + s
	}
	return &StartPreflightError{Release: releaseID, Detail: detail}
}

// headTailBuffer keeps the first limit bytes written to it and the last
// limit bytes after them.
type headTailBuffer struct {
	head    []byte
	tail    tailBuffer
	dropped bool
	limit   int
}

func (b *headTailBuffer) Write(p []byte) (int, error) {
	n := len(p)
	if room := b.limit - len(b.head); room > 0 {
		take := min(room, len(p))
		b.head = append(b.head, p[:take]...)
		p = p[take:]
	}
	if len(p) == 0 {
		return n, nil
	}
	b.tail.limit = b.limit
	if len(b.tail.buf)+len(p) > b.limit {
		b.dropped = true
	}
	_, _ = b.tail.Write(p)
	return n, nil
}

func (b *headTailBuffer) String() string {
	if !b.dropped {
		return string(b.head) + string(b.tail.buf)
	}
	return string(b.head) + "\n...\n" + string(b.tail.buf)
}

func lastLine(out string) string {
	out = strings.TrimSpace(out)
	if i := strings.LastIndexByte(out, '\n'); i >= 0 {
		out = out[i+1:]
	}
	return strings.TrimSpace(out)
}

// EarlyStart is what CountStartEarly did.
type EarlyStart struct {
	// Counted means this start is counted in the marker; the start guard
	// does not count it again (StartPolicy.Counted).
	Counted bool
	// Guard is set when the count used up the new release's starts: the
	// previous release is restored (Guard.RolledBack) or its restore
	// failed (the error).
	Guard *StartGuard
}

// CountStartEarly counts this start of release running against the console
// upgrade marker before the server reads anything else, from configPath as
// the command line gave it, and rolls back when the release has used up its
// starts - so a release that fails before its start guard is still rolled
// back. lock takes the server lock of a data directory for the rollback,
// which offline maintenance commands also take.
//
// It does nothing (the start guard counts as before) when there is no
// marker, the marker is for another release (the guard discards it), a
// restore is half done (the guard finishes it), or the marker does not name
// the data directory: a release from before this count wrote it, and the
// data directory is in the configuration this count does not read.
func CountStartEarly(configPath, running, mode string, now time.Time, lock func(dataDir string) (func(), error)) (EarlyStart, error) {
	return countStartEarly(configPath, running, mode, now, lock, Deps{LookupGroup: osuser.LookupGroup})
}

func countStartEarly(configPath, running, mode string, now time.Time, lock func(dataDir string) (func(), error), deps Deps) (EarlyStart, error) {
	if configPath == "" || StartPreflight() {
		return EarlyStart{}, nil
	}
	dir := DirOfConfig(absolutePath(configPath))
	pending, err := readPending(NewLayout(dir, "", ""))
	if err != nil || pending == nil || pending.To != running || pending.DataDir == "" {
		return EarlyStart{}, err
	}
	layout := NewLayout(dir, pending.DataDir, "")
	release, err := lock(layout.DataDir)
	if err != nil {
		return EarlyStart{}, err
	}
	defer release()
	// Read again under the lock: the marker is the lock holder's to change.
	if journal, err := readRestoreJournal(layout.DataDir); err != nil || journal != nil {
		return EarlyStart{}, err
	}
	pending, err = readPending(layout)
	if err != nil || pending == nil || pending.To != running {
		return EarlyStart{}, err
	}
	pending.Starts++
	if err := writePending(layout, *pending); err != nil {
		return EarlyStart{}, err
	}
	if pending.Starts <= maxUpgradeStarts {
		return EarlyStart{Counted: true}, nil
	}
	installer := &Installer{layout: layout, deps: deps}
	guard, err := installer.rollBackStart(pending, mode, now, exhaustedCause(pending), pending.ReplicaPending)
	return EarlyStart{Counted: true, Guard: &guard}, err
}

// exhaustedCause is the install history's error for a release that used up
// its starts; HistoryEntry.ConfirmedRollback recognises its first part.
func exhaustedCause(pending *PendingUpgrade) string {
	cause := fmt.Sprintf("%s did not come up after %d starts", pending.To, maxUpgradeStarts)
	if pending.ReplicaPending {
		cause += "; the snapshot of the replicated database never completed"
	}
	return cause
}
