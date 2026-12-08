//go:build linux && dqlite

package cli

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/server/app"
	"gpuworks.ai/gpuworks/internal/server/bus"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// A cluster restored from a member's backup becomes three ready members
// again once the other two join anew, and stays ready across a restart of
// the restored member. The restored member takes the ID the previous seed
// had (GWKS-764): restored from an invited member's backup at that member's
// own data directory, its image named the previous seed's directory as this
// member's copies, the rejoining members never sent those copies again,
// every manifest handover to it was refused (MATERIAL_MANIFEST_NOT_CURRENT)
// and no member became ready. The seed's own backup restored at the seed's
// own path is the case that happened to work, and must go on working.
//
// Without the fix the restored member's replication also failed on every
// pass ("published material manifest differs from current sender") while a
// reference was pending, since the image's pointer under its reused ID
// carried the previous seed's key, so its own index rows were never
// rewritten and the members it joined stayed closed.
//
// The joiners' readiness is the proof that the restored member's material
// facts came back: a joined member is ready only once a manifest pointer
// exists (none survives the restore), and a pointer is published only with
// a matching receipt from a majority, each confirmed by the receiver's own
// check of its index.
//
//	GPUWORKS_DQLITE_BIN=<helper> GPUWORKS_TEST_STRICT=1 go test -tags=dqlite,nosqlite3 ./internal/server/cli -count=1 -timeout 40m -run '^TestRestoredClusterRejoinsAndStaysReady'
func TestRestoredClusterRejoinsAndStaysReady(t *testing.T) {
	for _, from := range []struct {
		name  string
		taker int
	}{
		{"from an invited member's backup at its own data directory", 1},
		{"from the seed's backup at the seed's own data directory", 0},
	} {
		t.Run(from.name, func(t *testing.T) {
			members := newThreeMemberServeCluster(t)
			taker := members[from.taker]
			ctx := t.Context()
			backup, err := app.BackupCluster(ctx, taker.cfg(), app.ClusterBackupOptions{Dir: t.TempDir(), Timeout: 2 * time.Minute})
			if err != nil {
				taker.dump(t)
				t.Fatal(err)
			}
			for _, m := range members {
				if err, _ := m.stop(t, time.Minute); err != nil {
					m.dump(t)
					t.Fatalf("%s stopped with %v", m.name, err)
				}
			}

			// The operator moves the old data directory aside and restores
			// at its path.
			if err := os.Rename(taker.data, taker.data+".before-restore"); err != nil {
				t.Fatal(err)
			}
			result, err := app.RestoreClusterMember(ctx, taker.cfg(), backup.Path, app.ClusterRestoreOptions{Timeout: 5 * time.Minute})
			if err != nil {
				t.Fatal(err)
			}
			if len(result.Notices) != 0 {
				t.Fatalf("restore notices = %+v, want none", result.Notices)
			}
			// A model whose logo was registered on another member and not yet
			// published when the backup was taken: the restored member holds a
			// reference to a logo no member has (ADR 0095). Its replication
			// then reads the manifest this member's ID published, which in the
			// image is the previous seed's, under another key.
			restoredStore, err := store.OpenRuntime(ctx, filepath.Join(taker.data, "gpuworks.db"), bus.New(), store.ReplicatedBackend())
			if err != nil {
				t.Fatal(err)
			}
			if err := restoredStore.DB().Create(&store.Model{Source: "local", SourceID: "pending-logo", LogoPath: "pending-logo.png"}).Error; err != nil {
				t.Fatal(err)
			}
			if err := restoredStore.Close(); err != nil {
				t.Fatal(err)
			}
			taker.start(t)
			taker.awaitStatus(t, "/api/v1/readyz", http.StatusOK, 3*time.Minute)

			// The revoked members join again with cleared state, as new
			// members do; then the restored member restarts as a member of
			// three, as the seed of an installation does.
			token := taker.login(t)
			joiners := []*clusterServeMember{newClusterServeMember(t, "rejoined-a"), newClusterServeMember(t, "rejoined-b")}
			var sessions []*app.ClusterRaftSession
			for _, joiner := range joiners {
				sessions = append(sessions, joiner.join(t, ctx, taker.invite(t, token, joiner)))
			}
			for i, joiner := range joiners {
				if err := sessions[i].Close(); err != nil {
					t.Fatalf("closing %s's join: %v", joiner.name, err)
				}
				joiner.start(t)
			}
			restartAndAwaitReady := func(why string) {
				t.Helper()
				if err, _ := taker.stop(t, time.Minute); err != nil {
					taker.dump(t)
					t.Fatalf("the restored member stopped with %v (%s)", err, why)
				}
				taker.start(t)
				for _, m := range append([]*clusterServeMember{taker}, joiners...) {
					m.awaitStatus(t, "/api/v1/readyz", http.StatusOK, 4*time.Minute)
				}
			}
			restartAndAwaitReady("as a member of three")
			// QA restarted the restored member once more; it must come back.
			restartAndAwaitReady("again")

			for _, m := range append([]*clusterServeMember{taker}, joiners...) {
				logged, _ := os.ReadFile(m.log)
				if n := strings.Count(string(logged), "MATERIAL_MANIFEST_NOT_CURRENT"); n != 0 {
					t.Logf("%s logged MATERIAL_MANIFEST_NOT_CURRENT %d times before all members were ready", m.name, n)
				}
			}
			logged, _ := os.ReadFile(taker.log)
			if n := strings.Count(string(logged), "published material manifest differs from current sender"); n != 0 {
				t.Errorf("the restored member read the image's manifest pointer as its own %d times", n)
			}
		})
	}
}
