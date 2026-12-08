//go:build linux && dqlite

package app_test

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/app"
	"gpuworks.ai/gpuworks/internal/testenv"
)

// TestRestoreResumesControllersAndSessionsFromTheBackupMoment: a three-member
// cluster is backed up while it serves a node and three deployments. After
// the backup a second node joins, a deployment is created, one is scaled out
// and one is stopped. Every member is stopped, the backup member's data is
// restored from the archive and it starts alone; the other two join again
// from empty data directories, and the restored member restarts once, as the
// operator's procedure says. The nodes keep running throughout and keep
// dialling the address they know.
//
// Afterwards the cluster is at the backup moment, and what runs follows it:
// the node of the backup moment comes back; the node added after the backup
// is not admitted. The deployment that was never touched keeps its
// container: it is adopted, not started again. The stopped one runs again,
// the scaled one is back to one replica, and the one created after the
// backup has no instance and no container left. Log and event streams open
// before the stop end, and open again afterwards on every member; chat,
// the node's file browser and doctor answer through every member.
//
//	GPUWORKS_DQLITE_BIN=<gpuworks-dqlite> GPUWORKS_TEST_STRICT=1 CGO_ENABLED=0 \
//	  go test -tags=dqlite,nosqlite3 ./internal/server/app -count=1 -run '^TestRestoreResumesControllersAndSessionsFromTheBackupMoment$'
func TestRestoreResumesControllersAndSessionsFromTheBackupMoment(t *testing.T) {
	requireServedDatabaseHelper(t)
	t.Setenv("GPUWORKS_MASTER_SECRET", "")
	start, end := testenv.ReserveEnginePorts(t)
	ports := proto.PortRange{Start: start, End: end}
	seed, second, third := newServedMember(t, "seed", ports), newServedMember(t, "second", ports), newServedMember(t, "third", ports)
	members := []*servedMember{seed, second, third}
	seed.seed(t)
	formServedCluster(t, seed, second, third)

	// The nodes dial the seed's address and keep dialling it while the
	// members stop, are restored and join again.
	// One card per replica: steady, kept and scaled before the backup, then
	// later and scaled's second replica after it.
	a := addServedNode(t, seed, "restore-a", 5)
	servedEventually(t, "node A online", 2*time.Minute, func() bool { return seed.online(t, a.uuid) })
	steady := seed.deploy(t, a, "steady")
	kept := seed.deploy(t, a, "kept")
	scaled := seed.deploy(t, a, "scaled")
	steadyBefore := seed.awaitRunning(t, steady, 1)[0]
	keptBefore := seed.awaitRunning(t, kept, 1)[0]
	scaledBefore := seed.awaitRunning(t, scaled, 1)[0]
	var key struct {
		Key string `json:"key"`
	}
	seed.must(t, http.MethodPost, "/api/v1/apikeys", map[string]any{"name": "restore"}, &key)
	if got := second.chat(t, key.Key, "steady"); got != http.StatusOK {
		t.Fatalf("chat before the backup: %d", got)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Minute)
	defer cancel()
	backup, err := app.BackupCluster(ctx, seed.cfg, app.ClusterBackupOptions{Dir: t.TempDir(), Timeout: time.Minute})
	if err != nil {
		t.Fatal(err)
	}

	// After the backup.
	b := addServedNode(t, seed, "restore-b", 1)
	servedEventually(t, "node B online", 2*time.Minute, func() bool { return seed.online(t, b.uuid) })
	later := seed.deploy(t, a, "later")
	laterBefore := seed.awaitRunning(t, later, 1)[0]
	seed.must(t, http.MethodPut, fmt.Sprintf("/api/v1/deployments/%d/replicas", scaled), map[string]any{"replicas": 2}, nil)
	scaledOut := seed.awaitRunning(t, scaled, 2)
	seed.must(t, http.MethodPost, fmt.Sprintf("/api/v1/deployments/%d/stop", kept), nil, nil)
	servedEventually(t, "the stopped deployment's container gone", time.Minute, func() bool {
		running, _ := a.driver.RunningContainers(ctx)
		return !slices.Contains(running, containerOf(keptBefore.UUID)) && len(seed.instances(t, kept)) == 0
	})
	steadyRuns := a.ran.of(containerOf(steadyBefore.UUID))
	if steadyRuns != 1 {
		t.Fatalf("the untouched deployment's container was started %d times before the restore; want 1", steadyRuns)
	}

	// Streams open across the stop.
	logs := second.openStream(t, "/api/v1/instances/"+steadyBefore.UUID+"/logs")
	events := second.openStream(t, "/api/v1/events")

	for _, m := range []*servedMember{third, second, seed} {
		m.stop(t)
	}
	for name, ended := range map[string]<-chan struct{}{"log": logs, "event": events} {
		select {
		case <-ended:
		case <-time.After(30 * time.Second):
			t.Fatalf("the %s stream outlived the stopped members", name)
		}
	}

	// The operator's restore: the backup member's data is restored and it
	// starts alone; the other two join again from empty data directories;
	// the restored member restarts once.
	for _, m := range members {
		if err := os.Rename(m.cfg.DataDir, m.cfg.DataDir+".before-restore"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := app.RestoreClusterMember(ctx, app.Config{DataDir: seed.cfg.DataDir}, backup.Path, app.ClusterRestoreOptions{Timeout: 2 * time.Minute}); err != nil {
		t.Fatal(err)
	}
	for _, m := range []*servedMember{second, third} {
		if err := os.Mkdir(m.cfg.DataDir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	formServedCluster(t, seed, second, third)

	// Sessions: the backup moment's node is back; the node added after the
	// backup is unknown and stays offline on every member.
	servedEventually(t, "node A online after the restore", 2*time.Minute, func() bool { return seed.online(t, a.uuid) })
	for _, m := range members {
		if status, body := m.call(t, http.MethodGet, "/api/v1/nodes/"+b.uuid, nil); status != http.StatusNotFound {
			t.Fatalf("%s answers the node added after the backup with %d %s", m.name, status, body)
		}
	}

	// Controllers: what runs follows the backup moment.
	steadyAfter := seed.awaitRunning(t, steady, 1)[0]
	keptAfter := seed.awaitRunning(t, kept, 1)[0]
	seed.awaitRunning(t, scaled, 1)
	if got := seed.instances(t, later); len(got) != 0 {
		t.Fatalf("the deployment created after the backup has instances: %+v", got)
	}
	want := []string{containerOf(steadyAfter.UUID), containerOf(keptAfter.UUID), containerOf(scaledBefore.UUID)}
	slices.Sort(want)
	gone := []string{containerOf(laterBefore.UUID)}
	for _, instance := range scaledOut {
		if instance.UUID != scaledBefore.UUID {
			gone = append(gone, containerOf(instance.UUID))
		}
	}
	// The replicas made after the backup are stopped and removed: none of
	// their containers is left on the node.
	var running, listed []string
	defer func() {
		if t.Failed() {
			t.Logf("node A runs %v and holds %v; want running %v and none of %v", running, listed, want, gone)
		}
	}()
	servedEventually(t, "node A runs the backup moment's containers and holds no later one", 2*time.Minute, func() bool {
		running, _ = a.driver.RunningContainers(ctx)
		listed, _ = a.driver.ListContainers(ctx)
		return slices.Equal(running, want) && !slices.ContainsFunc(gone, func(name string) bool { return slices.Contains(listed, name) })
	})
	if steadyAfter.UUID != steadyBefore.UUID || a.ran.of(containerOf(steadyBefore.UUID)) != steadyRuns {
		t.Fatalf("the untouched deployment's container was started again: instance %s -> %s, runs %d -> %d", steadyBefore.UUID, steadyAfter.UUID, steadyRuns, a.ran.of(containerOf(steadyBefore.UUID)))
	}
	if keptAfter.UUID != keptBefore.UUID {
		t.Fatalf("the stopped deployment came back as instance %s, the backup has %s", keptAfter.UUID, keptBefore.UUID)
	}

	// Streams and node operations answer again, through every member.
	for _, m := range members {
		if got := m.chat(t, key.Key, "steady"); got != http.StatusOK {
			t.Errorf("chat through %s after the restore: %d", m.name, got)
		}
		m.readSome(t, "/api/v1/instances/"+steadyAfter.UUID+"/logs")
		m.readSome(t, "/api/v1/events")
		m.must(t, http.MethodGet, "/api/v1/nodes/"+a.uuid+"/fs?path="+filepath.Dir(a.state), nil, nil)
		m.must(t, http.MethodPost, "/api/v1/nodes/"+a.uuid+"/doctor", map[string]any{}, nil)
	}
	// The node added after the backup kept dialling all along, and is still
	// not admitted.
	for _, m := range members {
		if status, body := m.call(t, http.MethodGet, "/api/v1/nodes/"+b.uuid, nil); status != http.StatusNotFound {
			t.Errorf("%s answers the node added after the backup with %d %s at the end", m.name, status, body)
		}
	}
}
