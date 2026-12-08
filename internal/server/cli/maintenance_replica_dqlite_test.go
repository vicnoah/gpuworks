//go:build linux && dqlite

package cli

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/securefile"
	"gpuworks.ai/gpuworks/internal/server/app"
	"gpuworks.ai/gpuworks/internal/server/bus"
	"gpuworks.ai/gpuworks/internal/server/messages"
	"gpuworks.ai/gpuworks/internal/server/selfinstall"
	"gpuworks.ai/gpuworks/internal/server/store"
	"gpuworks.ai/gpuworks/pkg/extapi"
)

// useServedBackend makes the maintenance commands of the test open the
// database with the backend this build serves, as the installed binary does.
func useServedBackend(t *testing.T) {
	t.Helper()
	previous := servingBackend
	servingBackend = app.ServingBackend
	t.Cleanup(func() { servingBackend = previous })
	if !servingBackend().Replicated() {
		t.Fatal("a build with the cluster runtime serves SQLite")
	}
}

// singleMemberData creates the data directory of a single server built with
// the cluster runtime, as its first serve leaves it: a replicated database
// with the admin user, and no gpuworks.db.
func singleMemberData(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	st, err := store.OpenRuntimeWith(ctx, filepath.Join(dir, "gpuworks.db"), bus.New(), store.OpenOptions{Backend: store.ReplicatedBackend()})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := st.EnsureAdmin("admin", "old-admin-password-2026"); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	return dir
}

func replicaPassword(t *testing.T, dir, password string) bool {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	st, err := store.OpenRuntime(ctx, filepath.Join(dir, "gpuworks.db"), bus.New(), store.ReplicatedBackend())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	_, ok := st.VerifyUser("admin", password)
	return ok
}

func noSQLiteFile(t *testing.T, dir string) {
	t.Helper()
	if _, err := os.Lstat(filepath.Join(dir, "gpuworks.db")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a SQLite file appeared beside the replicated database: %v", err)
	}
}

// reset-password changes the administrator's password in a single member's
// replicated database, which the next start uses (GWKS-603). It used to
// refuse: it looked for gpuworks.db only.
func TestResetPasswordOnASingleMember(t *testing.T) {
	useServedBackend(t)
	dir := singleMemberData(t)
	if err := (Options{}).resetPassword(discardLog(), []string{"--data", dir, "--password", "new-admin-password-2026"}); err != nil {
		t.Fatal(err)
	}
	noSQLiteFile(t, dir)
	if !replicaPassword(t, dir, "new-admin-password-2026") {
		t.Fatal("the replicated database still holds the old password")
	}
}

// migrate migrates a single member's replicated database and leaves no
// SQLite file beside it (GWKS-604). It used to create and migrate an empty
// gpuworks.db there, which the next start refuses.
func TestMigrateOnASingleMember(t *testing.T) {
	useServedBackend(t)
	dir := singleMemberData(t)
	if err := (Options{}).migrate(discardLog(), []string{"--data", dir}); err != nil {
		t.Fatal(err)
	}
	noSQLiteFile(t, dir)
	if !replicaPassword(t, dir, "old-admin-password-2026") {
		t.Fatal("migrate lost the replicated database's rows")
	}
}

// While a server holds the data directory, the maintenance commands refuse
// with the server.lock refusal and change nothing; a server that starts
// while one runs waits for it instead of failing on the database lease.
func TestMaintenanceOnASingleMemberAndTheServerLock(t *testing.T) {
	useServedBackend(t)
	dir := singleMemberData(t)
	release, err := takeServerLock(dir, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	var running *serverRunningError
	if err := (Options{}).resetPassword(discardLog(), []string{"--data", dir, "--password", "new-admin-password-2026"}); !errors.As(err, &running) {
		t.Fatalf("reset-password beside a server = %v", err)
	}
	if err := (Options{}).migrate(discardLog(), []string{"--data", dir}); !errors.As(err, &running) {
		t.Fatalf("migrate beside a server = %v", err)
	}
	items := uninstallInventory(context.Background(), filepath.Join(dir, "gpuworks.db"), servingBackend())
	if len(items) != 1 || items[0].Code != messages.ErrorUninstallDatabaseInUse {
		t.Fatalf("uninstall inventory beside a server = %+v", items)
	}
	release()

	st, err := (Options{}).openMaintenanceStore(filepath.Join(dir, "gpuworks.db"), maintenancePolicy(t, dir), false)
	if err != nil {
		t.Fatal(err)
	}
	closed := make(chan struct{})
	go func() {
		time.Sleep(500 * time.Millisecond)
		st.Close()
		close(closed)
	}()
	release, err = takeServerLock(dir, 30*time.Second)
	if err != nil {
		t.Fatalf("a starting server did not wait for the maintenance command: %v", err)
	}
	<-closed
	release()
	noSQLiteFile(t, dir)
}

func maintenancePolicy(t *testing.T, dir string) securefile.Policy {
	t.Helper()
	policy, err := maintenanceDatabasePolicy(filepath.Join(dir, "gpuworks.db"))
	if err != nil {
		t.Fatal(err)
	}
	return policy
}

// The host setup step of install and upgrade keeps what is applied when it
// cannot read a replicated database (here: a SQLite file that still needs
// converting): applying nothing with prune would remove every package's
// host setup, and failing would fail the whole install.
func TestHostSetupInstallHookKeepsAppliedSetupWhenTheReplicaCannotBeRead(t *testing.T) {
	run, _, records := fakeHostSetup(t)
	e := newPluginEnv(t, testPluginSite)
	e.installWithHostSetup("1.0.0", usbKey)
	l := selfinstall.Layout{Dir: filepath.Dir(e.config), DataDir: e.data}
	hooks := e.opt.installHooks(l)
	if len(hooks) != 2 {
		t.Fatalf("hooks = %v", hooks)
	}
	if err := hooks[1].Install(context.Background(), nil, l, "gpuworks"); err != nil {
		t.Fatal(err)
	}
	applied := len(run.cmds)
	useServedBackend(t)
	var warnings strings.Builder
	previous := hostSetupWarnings
	hostSetupWarnings = &warnings
	t.Cleanup(func() { hostSetupWarnings = previous })
	if err := hooks[1].Install(context.Background(), nil, l, "gpuworks"); err != nil {
		t.Fatalf("the hook failed the install: %v", err)
	}
	if len(run.cmds) != applied {
		t.Fatalf("the hook ran %q after the read was refused", run.cmds[applied:])
	}
	if ok, _ := records.Matches("acme_backup", []extapi.HostSetupStep{usbKey}); !ok {
		t.Fatal("the applied host setup was pruned")
	}
	if !strings.Contains(warnings.String(), "sudo gpuworks plugin host-setup") {
		t.Fatalf("warning = %q", warnings.String())
	}
}
