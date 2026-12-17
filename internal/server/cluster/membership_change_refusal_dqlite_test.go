//go:build linux && dqlite

package cluster

import (
	"context"
	"errors"
	"fmt"
	"io"
	"testing"
	"time"

	dqlitedriver "github.com/canonical/go-dqlite/v3/driver"

	"gpuworks.ai/gpuworks/internal/server/cluster/identity"
)

// gatewayFailure renders a failure response the way the go-dqlite client's
// request error does (internal/protocol/errors.go: "%s (%d)" of the
// description and the code), which this package cannot construct.
type gatewayFailure struct {
	code        uint64
	description string
}

func (e gatewayFailure) Error() string { return fmt.Sprintf("%s (%d)", e.description, e.code) }

// The leader gateway answers a role change or a removal made while another
// membership change is in progress with raft's RAFT_CANTCHANGE text and
// SQLITE_BUSY (dqlite src/translate.c, src/raft/err.h). The adapter turns
// exactly that answer into ErrMembershipChangeInProgress and leaves every
// other answer as it is.
func TestTheLeadersChangeInProgressRefusalIsTyped(t *testing.T) {
	inProgress := gatewayFailure{code: 5, description: "a configuration change is already in progress"}
	err := membershipChangeRefusal(inProgress)
	if !errors.Is(err, ErrMembershipChangeInProgress) || err.Error() != "the database leader is still carrying out another membership change: a configuration change is already in progress (5)" {
		t.Fatalf("refusal = %v", err)
	}
	var kept gatewayFailure
	if !errors.As(err, &kept) || kept != inProgress {
		t.Fatalf("the gateway's answer is not kept: %v", err)
	}
	for _, other := range []error{
		nil,
		gatewayFailure{code: 1, description: "a configuration change is already in progress"},
		gatewayFailure{code: 5, description: "database is locked"},
		gatewayFailure{code: 10506, description: "server has lost leadership"},
		gatewayFailure{code: 1, description: "no connection to remote server available"},
		fmt.Errorf("assign: %w", inProgress),
		dqlitedriver.ErrNoAvailableLeader,
		io.ErrUnexpectedEOF,
	} {
		if got := membershipChangeRefusal(other); got != other || errors.Is(got, ErrMembershipChangeInProgress) {
			t.Fatalf("%v became %v", other, got)
		}
	}
}

// The real leader refuses a second role change while it is still promoting a
// member, and the refusal reaches callers as ErrMembershipChangeInProgress.
// This pins the text the adapter matches to what the database process and
// the go-dqlite client actually send: if either changes it, this test fails
// instead of the callers' retry silently stopping.
//
// A stopped member that has fallen behind cannot catch up, so promoting it
// keeps the leader's promotion open until raft gives up on the catch-up
// round (5 s). Two promotions asked at the same moment overlap in that
// window, whichever reaches the leader first.
//
//	GPUWORKS_DQLITE_BIN=<gpuworks-dqlite> GPUWORKS_TEST_STRICT=1 CGO_ENABLED=0 \
//	  go test -tags=dqlite,nosqlite3 -count=1 -run '^TestTheLeaderRefusesARoleChangeDuringAPromotion$' ./internal/server/cluster/
func TestTheLeaderRefusesARoleChangeDuringAPromotion(t *testing.T) {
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
		dbs[i] = openAuthorizedFixture(t, ctx, trust, fixtures[i])
	}
	roleOf := func(id uint64) string {
		members, err := dbs[0].Members(ctx)
		if err != nil {
			return ""
		}
		for _, m := range members {
			if m.ID == id {
				return m.Role
			}
		}
		return ""
	}
	conversionWait(t, ctx, "every member a voter", func() bool {
		for _, db := range dbs {
			if roleOf(db.ID) != "voter" {
				return false
			}
		}
		return true
	})
	leader := agreedLeader(t, ctx, dbs)
	var behind *Database
	for _, db := range dbs {
		if db.ID != leader {
			behind = db
			break
		}
	}
	if err := behind.Close(); err != nil {
		t.Fatal(err)
	}
	// Demoting the stopped member is a configuration entry it never receives,
	// so it is behind the leader's log from here on.
	conversionWait(t, ctx, "the stopped member a spare", func() bool {
		if roleOf(behind.ID) == "spare" {
			return true
		}
		short, done := context.WithTimeout(ctx, 5*time.Second)
		defer done()
		_ = dbs[0].Assign(short, behind.ID, "spare")
		return roleOf(behind.ID) == "spare"
	})

	results := make(chan error, 2)
	for range 2 {
		go func() {
			ask, done := context.WithTimeout(ctx, 60*time.Second)
			defer done()
			results <- dbs[0].Assign(ask, behind.ID, "voter")
		}()
	}
	var refused error
	var answers []error
	for range 2 {
		err := <-results
		answers = append(answers, err)
		if errors.Is(err, ErrMembershipChangeInProgress) {
			refused = err
		}
	}
	if refused == nil {
		t.Fatalf("no promotion was refused for the one in progress: %v", answers)
	}
	if want := "the database leader is still carrying out another membership change: " + membershipChangeInProgressText; refused.Error() != want {
		t.Fatalf("refusal = %q, want %q", refused, want)
	}
	if role := roleOf(behind.ID); role == "voter" {
		t.Fatalf("a member that could not catch up became a voter: %v", answers)
	}
	t.Logf("answers: %v", answers)
}
