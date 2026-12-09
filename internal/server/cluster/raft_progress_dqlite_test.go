//go:build linux && dqlite

package cluster

import (
	"context"
	"errors"
	"fmt"
	"net"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/server/cluster/identity"
)

// Each member's own database node answers its own Raft progress, and a
// follower that fell behind while its database process was stopped is seen
// catching up (docs/adr/0109-member-serving-state.md decision 16). Needs the
// helper built with the progress patch:
//
//	GPUWORKS_DQLITE_BIN=/path/to/gpuworks-dqlite go test -tags dqlite -run TestEachMemberAnswersItsOwnRaftProgressAndAFollowerCatchesUp ./internal/server/cluster/
func TestEachMemberAnswersItsOwnRaftProgressAndAFollowerCatchesUp(t *testing.T) {
	requireDatabaseHelper(t)
	ctx, cancel := context.WithTimeout(t.Context(), 120*time.Second)
	defer cancel()
	trust, policy, fixtures := authorizedDatabaseFixtures(t, 3)
	dbs := make([]*Database, len(fixtures))
	for i := range fixtures {
		if i > 0 {
			fixtures[i].config.Seeds = []string{fixtures[0].config.Address}
		}
		if err := identity.PublishTransportPolicy(fixtures[i].policyPath, 0, policy); err != nil {
			t.Fatal(err)
		}
		db, err := OpenAuthorizedDatabase(ctx, fixtures[i].config, fixtures[i].policyPath, trust, fixtures[i].certificate, fixtures[i].key)
		if err != nil {
			t.Fatal(err)
		}
		dbs[i] = db
	}
	t.Cleanup(func() {
		for _, db := range dbs {
			if db != nil {
				_ = db.Close()
			}
		}
	})
	conversionWait(t, ctx, "three voters", func() bool {
		members, err := dbs[0].Members(ctx)
		return err == nil && len(members) == 3 && members[0].Role == "voter" && members[1].Role == "voter" && members[2].Role == "voter"
	})
	proof := settledQuorumProof(t, ctx, "first proof", dbs[0])
	// Each question goes over the member transport and checks that the
	// answering endpoint holds the asked member's key. (OpenAuthorizedDatabase
	// builds the member TLS itself; the fixture's config carries none.)
	dials := make([]func(context.Context, string) (net.Conn, error), len(fixtures))
	for i := range fixtures {
		dials[i] = materialQuorumTLS(t, trust, policy, fixtures[i])
	}
	// last says what the latest check saw, for a wait that runs out.
	var last string
	defer func() {
		if t.Failed() {
			t.Logf("last progress check: %s", last)
		}
	}()
	// ask returns an error only for the connection; an answer that is not
	// the member's own, or a refusal (a helper without the progress patch),
	// fails the test at once instead of being waited out.
	ask := func(i int) (RaftProgress, error) {
		p, err := ReadRaftProgress(ctx, dbs[i].Address, dbs[i].ID, dials[i])
		var unusable *RaftProgressUnusable
		var failure *NodeFailure
		switch {
		case errors.As(err, &failure):
			t.Fatalf("member %d refused the progress question (is the helper built with raft-progress.patch?): %v", dbs[i].ID, err)
		case errors.As(err, &unusable):
			t.Fatalf("member %d: %v", dbs[i].ID, err)
		}
		return p, err
	}
	leader, follower := -1, -1
	for i, db := range dbs {
		if db.ID == proof.LeaderID {
			leader = i
		} else if follower < 0 {
			follower = i
		}
	}
	if leader < 0 || follower < 0 {
		t.Fatalf("no leader or follower among %d, %d, %d (leader %d)", dbs[0].ID, dbs[1].ID, dbs[2].ID, proof.LeaderID)
	}

	// Every node answers for itself; the followers name the leader. A
	// moment of another term or a failed handshake is waited out.
	conversionWait(t, ctx, "every member answers and the followers have applied what the leader committed", func() bool {
		top, err := ask(leader)
		if err != nil {
			last = fmt.Sprintf("leader %d: %v", dbs[leader].ID, err)
			return false
		}
		for i := range dbs {
			p, err := ask(i)
			if err != nil {
				last = fmt.Sprintf("member %d: %v", dbs[i].ID, err)
				return false
			}
			want := RaftStateFollower
			if i == leader {
				want = RaftStateLeader
			}
			if p.State != want || p.Leader != dbs[leader].ID || p.Term != proof.Term || p.Applied < top.Commit {
				last = fmt.Sprintf("member %d answered %+v; want state %s, leader %d, term %d, applied >= %d", dbs[i].ID, p, want, dbs[leader].ID, proof.Term, top.Commit)
				return false
			}
		}
		return true
	})
	before, err := ask(follower)
	if err != nil {
		t.Fatal(err)
	}

	// The follower's database process stops: its question gets no answer,
	// which is not a zero.
	stopped := fixtures[follower]
	if err := dbs[follower].Close(); err != nil {
		t.Fatal(err)
	}
	dbs[follower] = nil
	if p, err := ReadRaftProgress(ctx, stopped.config.Address, before.ID, dials[follower]); err == nil || p != (RaftProgress{}) {
		t.Fatalf("a stopped member answered %+v err=%v", p, err)
	}

	// The two others commit without it.
	if _, err := dbs[leader].SQL.ExecContext(ctx, "CREATE TABLE progress_fixture (id INTEGER PRIMARY KEY, value TEXT)"); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 50; i++ {
		if _, err := dbs[leader].SQL.ExecContext(ctx, "INSERT INTO progress_fixture (value) VALUES (?)", fmt.Sprint(i)); err != nil {
			t.Fatal(err)
		}
	}
	committed, err := ask(leader)
	if err != nil {
		t.Fatal(err)
	}
	if committed.Commit <= before.Applied {
		t.Fatalf("the leader's commit index %d is not beyond the stopped follower's applied %d", committed.Commit, before.Applied)
	}

	// Started again, the follower reports its own progress until it reaches
	// what the leader had committed.
	restarted, err := OpenAuthorizedDatabase(ctx, stopped.config, stopped.policyPath, trust, stopped.certificate, stopped.key)
	if err != nil {
		t.Fatal(err)
	}
	dbs[follower] = restarted
	if restarted.ID != before.ID {
		t.Fatalf("restarted as %d, was %d", restarted.ID, before.ID)
	}
	began := time.Now()
	var seen []RaftProgress
	conversionWait(t, ctx, "the restarted follower applies what the leader committed", func() bool {
		p, err := ask(follower)
		if err != nil {
			// The node may not take questions for a moment after it starts.
			last = fmt.Sprintf("restarted member %d: %v", before.ID, err)
			return false
		}
		last = fmt.Sprintf("restarted member %d answered %+v; want applied >= %d as a follower of %d", before.ID, p, committed.Commit, dbs[leader].ID)
		if len(seen) == 0 || seen[len(seen)-1] != p {
			seen = append(seen, p)
		}
		return p.Applied >= committed.Commit && p.State == RaftStateFollower && p.Leader == dbs[leader].ID
	})
	t.Logf("CATCH_UP before=%+v leader_commit=%d after=%s answers=%+v", before, committed.Commit, time.Since(began), seen)
	if seen[0].Applied >= committed.Commit {
		// The first answer already had it all: the catching up was not seen,
		// only its end. That still proves the answer is the follower's own.
		t.Logf("the restarted follower had caught up by its first answer")
	}
}
