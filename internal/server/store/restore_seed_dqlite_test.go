//go:build linux && dqlite

package store

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/bus"
	"gpuworks.ai/gpuworks/internal/server/cluster"
)

// GWKS-683: the image of a member that joined by invitation, restored onto
// that member, qualifies it as the established seed it now is. This is the
// read an expanded member makes when it restarts without a join directory;
// before the restore moved the seed admission it answered
// ErrClusterAdmissionRejected once the restored cluster had grown back.
func TestNativeRestoredInvitedMemberQualifiesAsTheSeed(t *testing.T) {
	ctx := dqliteTestContext(t)
	source, id, admissions := membershipFixture(t)
	invited := admissions[1]
	image := filepath.Join(t.TempDir(), "image.db")
	if err := source.SnapshotTo(image); err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "gpuworks.db")
	db, err := cluster.OpenSingleDatabase(ctx, path+".dqlite", filepath.Base(path))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	st, err := OpenReplicated(ctx, db.SQL, db.Scheduling, bus.New(), ReplicatedBackend())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.RestoreDatabaseImage(ctx, image); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.RevokeOtherClusterAdmissions(ctx, id.ClusterID, invited.KeyFingerprint); err != nil {
		t.Fatal(err)
	}

	expected := ClusterIdentity{ClusterID: id.ClusterID, CAFingerprint: id.CAFingerprint, Protocol: id.Protocol}
	raftDir := path + ".dqlite"
	if _, err := observeEstablishedRuntimeSnapshot(ctx, st.db, expected, invited.KeyFingerprint, invited.Address, raftDir); err != nil {
		t.Fatalf("the restored member restarting without a join directory: %v", err)
	}
	// The previous seed's key stays refused.
	if _, err := observeEstablishedRuntimeSnapshot(ctx, st.db, expected, admissions[0].KeyFingerprint, admissions[0].Address, raftDir); !errors.Is(err, ErrClusterAdmissionRejected) {
		t.Fatalf("the revoked previous seed: %v; want the admission refused", err)
	}
	// A join directory beside it would make it a joined member, which the
	// seed admission does not qualify.
	if err := os.Mkdir(path+".join", 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := observeEstablishedRuntimeSnapshot(ctx, st.db, expected, invited.KeyFingerprint, invited.Address, raftDir); !errors.Is(err, ErrClusterAdmissionRejected) {
		t.Fatalf("the restored seed with a join directory: %v; want the admission refused", err)
	}
}
