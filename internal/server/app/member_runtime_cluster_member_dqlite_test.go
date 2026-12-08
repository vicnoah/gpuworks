//go:build linux && dqlite

package app

import "testing"

// A member runtime is a cluster member's when it is a generation or has
// enrollment material; the single-member runtime of a server never
// initialized as a cluster is not (ADR 0110 decision 10.8: such a server's
// direct data lanes are left to the keepalive).
//
//	go test -tags dqlite ./internal/server/app -count=1 -run '^TestAMemberRuntimeIsAClusterMembersWithEnrollmentOrAsAGeneration$'
func TestAMemberRuntimeIsAClusterMembersWithEnrollmentOrAsAGeneration(t *testing.T) {
	never, err := newSingleMemberRuntime(Config{DataDir: t.TempDir()}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if never.clusterMember() {
		t.Fatal("a server never initialized as a cluster counts as a cluster member")
	}
	seed, err := newSingleMemberRuntime(Config{DataDir: t.TempDir()}, &enrollmentBundle{})
	if err != nil {
		t.Fatal(err)
	}
	if !seed.clusterMember() {
		t.Fatal("a single member with enrollment material does not count as a cluster member")
	}
	if generation := (&memberRuntime{borrowed: true}); !generation.clusterMember() {
		t.Fatal("a business generation does not count as a cluster member")
	}
}
