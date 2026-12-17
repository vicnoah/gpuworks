//go:build linux && dqlite

package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/canonical/go-dqlite/v3/client"
	dqlitedriver "github.com/canonical/go-dqlite/v3/driver"

	"gpuworks.ai/gpuworks/internal/server/cluster"
	"gpuworks.ai/gpuworks/internal/server/enrollment"
	"gpuworks.ai/gpuworks/internal/server/store"
)

func allAnswer(context.Context, []cluster.Member) bool { return true }

// scriptedMembers answers Members with the next view of a script and then
// keeps answering the last one, as the database's leader does between role
// changes. An entry with an error is a read that failed.
type scriptedMembers struct {
	mu    sync.Mutex
	views []scriptedView
	reads int
}

type scriptedView struct {
	members []cluster.Member
	err     error
}

func (s *scriptedMembers) Members(context.Context) ([]cluster.Member, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	view := s.views[min(s.reads, len(s.views)-1)]
	s.reads++
	return slices.Clone(view.members), view.err
}

func joinView(roles ...string) []cluster.Member {
	out := make([]cluster.Member, 0, len(roles))
	for i, role := range roles {
		out = append(out, cluster.Member{ID: uint64(i + 1), Address: "10.0.0." + string(rune('1'+i)) + ":9001", Role: role})
	}
	return out
}

// GWKS-453: with four members the database keeps three voters, so a fourth
// member that joins stays a spare. The join used to wait for a voting role
// that never comes and time out. A spare beside three voters for the settle
// time is accepted; a spare that the leader promotes meanwhile is a voter.
func TestAFourthMemberIsAcceptedAsASpareBesideThreeVoters(t *testing.T) {
	const self = 4
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	// Four members, three healthy voters: the joiner stays a spare.
	spare := &scriptedMembers{views: []scriptedView{{members: joinView("voter", "voter", "voter", "spare")}}}
	started := time.Now()
	got, err := observeJoinedRole(ctx, spare, self, allAnswer, 200*time.Millisecond, 5*time.Millisecond)
	if err != nil {
		t.Fatalf("a spare beside three voters never completed the join: %v", err)
	}
	if got.Role != "spare" || got.Voters != 3 || got.FaultTolerant || got.ID != self {
		t.Fatalf("accepted spare = %+v", got)
	}
	if waited := time.Since(started); waited < 200*time.Millisecond {
		t.Fatalf("a spare was accepted after %s, before the settle time", waited)
	}

	// One voter is down: the leader promotes the joiner, which then completes as a voter.
	promoted := &scriptedMembers{views: []scriptedView{
		{members: joinView("voter", "voter", "voter", "spare")},
		{err: errors.New("no leader during the role change")},
		{members: joinView("voter", "voter", "spare", "voter")},
	}}
	got, err = observeJoinedRole(ctx, promoted, self, allAnswer, time.Hour, 5*time.Millisecond)
	if err != nil || got.Role != "voter" || !got.FaultTolerant {
		t.Fatalf("promoted joiner = %+v, %v", got, err)
	}

	// A spare beside fewer than three voters waits for its promotion: it is
	// not accepted however long it waits.
	short, stop := context.WithTimeout(ctx, 300*time.Millisecond)
	defer stop()
	twoVoters := &scriptedMembers{views: []scriptedView{{members: joinView("voter", "voter", "spare", "spare")}}}
	if got, err := observeJoinedRole(short, twoVoters, self, allAnswer, 50*time.Millisecond, 5*time.Millisecond); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("a spare beside two voters completed the join: %+v, %v", got, err)
	}

	// Seeing a spare, then not being listed, then a spare again starts the
	// settle time over.
	flapping := &scriptedMembers{views: []scriptedView{
		{members: joinView("voter", "voter", "voter", "spare")},
		{members: joinView("voter", "voter", "voter")},
		{members: joinView("voter", "voter", "voter", "spare")},
		{members: joinView("voter", "voter", "voter")},
	}}
	short2, stop2 := context.WithTimeout(ctx, 300*time.Millisecond)
	defer stop2()
	if got, err := observeJoinedRole(short2, flapping, self, allAnswer, 50*time.Millisecond, 5*time.Millisecond); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("a member that left the listing was accepted: %+v, %v", got, err)
	}

	// A voter is down: the leader is promoting the spare, which may take a
	// catch-up or a snapshot. The spare waits for its voting role, however
	// long the settle time passes.
	short3, stop3 := context.WithTimeout(ctx, 300*time.Millisecond)
	defer stop3()
	oneDown := func(_ context.Context, members []cluster.Member) bool { return false }
	if got, err := observeJoinedRole(short3, spare, self, oneDown, 20*time.Millisecond, 5*time.Millisecond); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("a spare beside a voter that does not answer completed the join: %+v, %v", got, err)
	}
	// The voter that did not answer is replaced: the spare is promoted.
	replaced := &scriptedMembers{views: []scriptedView{
		{members: joinView("voter", "voter", "voter", "spare")},
		{members: joinView("voter", "voter", "voter", "spare")},
		{members: joinView("voter", "voter", "spare", "voter")},
	}}
	if got, err := observeJoinedRole(ctx, replaced, self, oneDown, 20*time.Millisecond, 5*time.Millisecond); err != nil || got.Role != "voter" {
		t.Fatalf("replacement = %+v, %v", got, err)
	}
	// votersListen itself: a closed port does not answer, a listening one does.
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	closed, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closedAddress := closed.Addr().String()
	_ = closed.Close()
	if !votersListen(ctx, []cluster.Member{{ID: 1, Address: listener.Addr().String(), Role: "voter"}, {ID: 2, Address: closedAddress, Role: "spare"}}) {
		t.Fatal("a listening voter beside a closed spare did not answer")
	}
	if votersListen(ctx, []cluster.Member{{ID: 1, Address: listener.Addr().String(), Role: "voter"}, {ID: 2, Address: closedAddress, Role: "voter"}}) {
		t.Fatal("a voter with a closed port answered")
	}

	// Fewer than three members: the current role, as before.
	small := &scriptedMembers{views: []scriptedView{{members: joinView("voter", "spare")}}}
	if got, err := observeJoinedRole(ctx, small, 2, allAnswer, time.Hour, 5*time.Millisecond); err != nil || got.Role != "spare" || got.FaultTolerant {
		t.Fatalf("second member = %+v, %v", got, err)
	}
}

// fakeJoinRoles is the database as giving up a voting role sees it: its
// answers follow the role changes it was asked for, and any step can fail.
type fakeJoinRoles struct {
	scriptedMembers
	leader      uint64
	leaderErr   error
	transferErr error
	assignErr   error
	removeErr   error
	// changing is how many role changes the leader refuses first because
	// it is still carrying out another membership change.
	changing int
	calls    []string
}

// changeInProgress is the leader's refusal as the cluster adapter returns
// it (cluster.membershipChangeRefusal): the sentinel over the gateway's
// answer, which the client renders as its description and code.
var changeInProgress = fmt.Errorf("%w: %w", cluster.ErrMembershipChangeInProgress, errors.New("a configuration change is already in progress (5)"))

func (f *fakeJoinRoles) Leader(context.Context) (cluster.Member, error) {
	if f.leaderErr != nil {
		return cluster.Member{}, f.leaderErr
	}
	return cluster.Member{ID: f.leader}, nil
}

func (f *fakeJoinRoles) Transfer(_ context.Context, id uint64) error {
	f.calls = append(f.calls, "transfer "+string(rune('0'+id)))
	if f.transferErr != nil {
		return f.transferErr
	}
	f.leader = id
	return nil
}

func (f *fakeJoinRoles) Assign(_ context.Context, id uint64, role string) error {
	f.calls = append(f.calls, "assign "+string(rune('0'+id))+" "+role)
	if f.assignErr != nil {
		return f.assignErr
	}
	if f.changing > 0 {
		f.changing--
		return changeInProgress
	}
	if f.leader == id {
		// The leader refuses to demote itself, as dqlite does.
		return errors.New("the leader cannot change its own role")
	}
	view := &f.views[len(f.views)-1]
	for i := range view.members {
		if view.members[i].ID == id {
			view.members[i].Role = role
		}
	}
	return nil
}

func (f *fakeJoinRoles) Remove(_ context.Context, id uint64) error {
	f.calls = append(f.calls, "remove "+string(rune('0'+id)))
	if f.removeErr != nil {
		return f.removeErr
	}
	view := &f.views[len(f.views)-1]
	view.members = slices.DeleteFunc(view.members, func(m cluster.Member) bool { return m.ID == id })
	return nil
}

// retireInto records each retirement in calls.
func retireInto(calls *[]string) MemberRetirement {
	return func(_ context.Context, id uint64) error {
		*calls = append(*calls, "retire "+string(rune('0'+id)))
		return nil
	}
}

// GWKS-453 (comments 2 and 3): a member whose admission is revoked while it
// is still in the database membership makes every other member's grant
// fail. A membership change removes from the database first and revokes
// second, and a run that failed between the two finishes on the next run
// without judging the removal again.
func TestAMembershipChangeRemovesBeforeItRevokes(t *testing.T) {
	ctx := t.Context()
	online := func(context.Context, cluster.Member) bool { return true }
	revokeFails := errors.New("revocation write failed")
	db := &fakeJoinRoles{scriptedMembers: scriptedMembers{views: []scriptedView{{members: joinView("voter", "voter", "voter", "spare")}}}, leader: 1}
	var revoked []string
	failRevoke := true
	revoke := func(_ context.Context, key string) error {
		db.calls = append(db.calls, "revoke "+key)
		if failRevoke {
			return revokeFails
		}
		revoked = append(revoked, key)
		return nil
	}
	change := MembershipChange{db: db, online: online, revoke: revoke, retire: retireInto(&db.calls)}
	if err := change.Remove(ctx, 2, "key-2", false); !errors.Is(err, revokeFails) {
		t.Fatalf("removal with a failing revocation = %v", err)
	}
	if want := []string{"remove 2", "retire 2", "revoke key-2"}; !slices.Equal(db.calls, want) {
		t.Fatalf("calls = %v, want %v", db.calls, want)
	}
	// The rerun finds the member gone and only retires it again and
	// revokes; with three members left a fresh removal would have been
	// refused.
	failRevoke, db.calls = false, nil
	if err := change.Remove(ctx, 2, "key-2", false); err != nil || !slices.Equal(db.calls, []string{"retire 2", "revoke key-2"}) || !slices.Equal(revoked, []string{"key-2"}) {
		t.Fatalf("rerun: %v, calls %v, revoked %v", err, db.calls, revoked)
	}
	// A refused removal changes nothing and revokes nothing.
	db.calls = nil
	if err := change.Remove(ctx, 3, "key-3", false); !errors.Is(err, ErrRemovalBreaksQuorum) || len(db.calls) != 0 {
		t.Fatalf("refused removal: %v, calls %v", err, db.calls)
	}
	// A removal that fails in the database does not revoke.
	failing := &fakeJoinRoles{scriptedMembers: scriptedMembers{views: []scriptedView{{members: joinView("voter", "voter", "voter", "spare")}}}, removeErr: dqlitedriver.ErrNoAvailableLeader}
	failing.calls = nil
	if err := (MembershipChange{db: failing, online: online, revoke: revoke, retire: retireInto(&failing.calls)}).Remove(ctx, 4, "key-4", false); !errors.Is(err, dqlitedriver.ErrNoAvailableLeader) || slices.Contains(failing.calls, "retire 4") || slices.Contains(failing.calls, "revoke key-4") || slices.Contains(revoked, "key-4") {
		t.Fatalf("failed database removal: %v, calls %v, revoked %v", err, failing.calls, revoked)
	}
	// Naming a key without a way to revoke it is refused before anything changes.
	bare := &fakeJoinRoles{scriptedMembers: scriptedMembers{views: []scriptedView{{members: joinView("voter", "voter", "voter", "spare")}}}}
	if err := (MembershipChange{db: bare, online: online, retire: retireInto(&bare.calls)}).Remove(ctx, 4, "key-4", false); err == nil || len(bare.calls) != 0 {
		t.Fatalf("removal with a key but no revocation: %v, calls %v", err, bare.calls)
	}
	// A replacement promotes the successor, removes, retires, then revokes.
	replacing := &fakeJoinRoles{scriptedMembers: scriptedMembers{views: []scriptedView{{members: joinView("voter", "voter", "voter", "spare")}}}, leader: 1}
	if err := (MembershipChange{db: replacing, online: online, retire: retireInto(&replacing.calls), revoke: func(_ context.Context, key string) error {
		replacing.calls = append(replacing.calls, "revoke "+key)
		return nil
	}}).Replace(ctx, 3, 4, "key-3", false); err != nil || !slices.Equal(replacing.calls, []string{"assign 4 voter", "remove 3", "retire 3", "revoke key-3"}) {
		t.Fatalf("replacement: %v, calls %v", err, replacing.calls)
	}
}

// storeRevocations answers as store.RevokeClusterAdmission does: an
// unknown key is ErrClusterAdmissionRejected, the first revocation of an
// admitted key writes its tombstone, and revoking a revoked key again
// returns nil and writes nothing.
type storeRevocations struct {
	admitted   map[string]bool
	tombstones []string
}

func (r *storeRevocations) revoke(_ context.Context, key string) error {
	revoked, known := r.admitted[key]
	if !known {
		return store.ErrClusterAdmissionRejected
	}
	if !revoked {
		r.admitted[key] = true
		r.tombstones = append(r.tombstones, key)
	}
	return nil
}

// A removal cut off after the database dropped the member and before its
// admission was revoked (the leader committed the removal, then the
// connection to it broke before the reply, or the process was stopped)
// ends, when run again, in the same state as one that was never
// interrupted: the member is out of the membership, its admission has one
// tombstone, and it cannot come back as a voter through the change.
func TestAnInterruptedRemovalFinishesOnTheNextRun(t *testing.T) {
	ctx := t.Context()
	online := func(context.Context, cluster.Member) bool { return true }
	revocations := &storeRevocations{admitted: map[string]bool{"key-2": false, "key-4": false}}
	// The removal is applied, then the reply is lost with the connection.
	lost := &net.OpError{Op: "read", Net: "tcp", Err: io.ErrUnexpectedEOF}
	appliedThenLost := &fakeJoinRoles{scriptedMembers: scriptedMembers{views: []scriptedView{{members: joinView("voter", "voter", "voter", "spare")}}}, leader: 1}
	change := MembershipChange{db: removeThenFail{appliedThenLost, lost}, online: online, revoke: revocations.revoke, retire: retireInto(&appliedThenLost.calls)}
	if err := change.Remove(ctx, 2, "key-2", false); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("interrupted removal = %v", err)
	}
	if len(revocations.tombstones) != 0 || slices.Contains(appliedThenLost.calls, "retire 2") {
		t.Fatalf("a removal whose outcome was unknown went on: tombstones %v, calls %v", revocations.tombstones, appliedThenLost.calls)
	}
	after, _ := appliedThenLost.Members(ctx)
	if slices.ContainsFunc(after, func(m cluster.Member) bool { return m.ID == 2 }) {
		t.Fatalf("the removal was not applied in this scenario: %+v", after)
	}
	// Run again, twice: the first finishes the revocation, the second
	// finds nothing left to do.
	rerun := MembershipChange{db: appliedThenLost, online: online, revoke: revocations.revoke, retire: retireInto(&appliedThenLost.calls)}
	for run := range 2 {
		appliedThenLost.calls = nil
		if err := rerun.Remove(ctx, 2, "key-2", false); err != nil {
			t.Fatalf("rerun %d: %v", run, err)
		}
		if slices.ContainsFunc(appliedThenLost.calls, func(call string) bool { return strings.HasPrefix(call, "remove") || strings.HasPrefix(call, "assign") }) {
			t.Fatalf("rerun %d changed the membership again: %v", run, appliedThenLost.calls)
		}
		if !slices.Equal(appliedThenLost.calls, []string{"retire 2"}) {
			t.Fatalf("rerun %d did not retire the removed member: %v", run, appliedThenLost.calls)
		}
	}
	if !slices.Equal(revocations.tombstones, []string{"key-2"}) {
		t.Fatalf("tombstones = %v, want one for key-2", revocations.tombstones)
	}
	final, _ := appliedThenLost.Members(ctx)
	if len(final) != 3 || slices.ContainsFunc(final, func(m cluster.Member) bool { return m.ID == 2 }) {
		t.Fatalf("final membership %+v", final)
	}
	// The removed member cannot be made a voter again through the change:
	// a replacement needs a joined successor, and it is no longer joined.
	appliedThenLost.calls = nil
	if err := rerun.Replace(ctx, 1, 2, "", true); err == nil || len(appliedThenLost.calls) != 0 {
		t.Fatalf("promoting the removed member: %v, calls %v", err, appliedThenLost.calls)
	}
	// Its key stays revoked; revoking an unknown key is the store's refusal.
	if err := revocations.revoke(ctx, "key-9"); !errors.Is(err, store.ErrClusterAdmissionRejected) {
		t.Fatalf("unknown key = %v", err)
	}
}

// removeThenFail is the database whose Remove commits and then loses its
// reply, as a connection to the leader cut after the request was sent.
type removeThenFail struct {
	*fakeJoinRoles
	err error
}

func (r removeThenFail) Remove(ctx context.Context, id uint64) error {
	if err := r.fakeJoinRoles.Remove(ctx, id); err != nil {
		return err
	}
	return r.err
}

// GWKS-453: a join that timed out after the database had promoted the
// joining member left an offline voter behind; with a spare that was not
// promoted the cluster had two voters, one of them down, and no leader. A
// join that does not finish gives its voting role up before it stops.
func TestAJoinThatDoesNotFinishGivesUpItsVotingRole(t *testing.T) {
	ctx := t.Context()
	log := slog.New(slog.DiscardHandler)

	// The joiner (3) votes and leads: it hands over first, then becomes a spare.
	leading := &fakeJoinRoles{scriptedMembers: scriptedMembers{views: []scriptedView{{members: joinView("voter", "spare", "voter")}}}, leader: 3}
	if err := (MembershipChange{db: leading}).GiveUpVotingRole(ctx, 3, log); err != nil {
		t.Fatal(err)
	}
	if want := []string{"transfer 1", "assign 3 spare"}; !slices.Equal(leading.calls, want) {
		t.Fatalf("calls = %v, want %v", leading.calls, want)
	}
	if after, _ := leading.Members(ctx); after[2].Role != "spare" {
		t.Fatalf("joiner kept its role: %+v", after)
	}

	// A follower voter only changes its role.
	following := &fakeJoinRoles{scriptedMembers: scriptedMembers{views: []scriptedView{{members: joinView("voter", "voter", "voter")}}}, leader: 1}
	if err := (MembershipChange{db: following}).GiveUpVotingRole(ctx, 3, log); err != nil || !slices.Equal(following.calls, []string{"assign 3 spare"}) {
		t.Fatalf("follower: %v, calls %v", err, following.calls)
	}

	// A spare, and a member not yet listed, have nothing to give up.
	for _, view := range [][]cluster.Member{joinView("voter", "voter", "voter", "spare"), joinView("voter", "voter", "voter")} {
		idle := &fakeJoinRoles{scriptedMembers: scriptedMembers{views: []scriptedView{{members: view}}}, leader: 1}
		if err := (MembershipChange{db: idle}).GiveUpVotingRole(ctx, 4, log); err != nil || len(idle.calls) != 0 {
			t.Fatalf("non-voter: %v, calls %v", err, idle.calls)
		}
	}

	// Each failing step is reported, and nothing after it is attempted.
	unread := &fakeJoinRoles{scriptedMembers: scriptedMembers{views: []scriptedView{{err: dqlitedriver.ErrNoAvailableLeader}}}}
	if err := (MembershipChange{db: unread}).GiveUpVotingRole(ctx, 3, log); !errors.Is(err, dqlitedriver.ErrNoAvailableLeader) || len(unread.calls) != 0 {
		t.Fatalf("unreadable membership: %v, calls %v", err, unread.calls)
	}
	noLeader := &fakeJoinRoles{scriptedMembers: scriptedMembers{views: []scriptedView{{members: joinView("voter", "voter", "voter")}}}, leaderErr: dqlitedriver.ErrNoAvailableLeader}
	if err := (MembershipChange{db: noLeader}).GiveUpVotingRole(ctx, 3, log); !errors.Is(err, dqlitedriver.ErrNoAvailableLeader) || len(noLeader.calls) != 0 {
		t.Fatalf("no leader: %v, calls %v", err, noLeader.calls)
	}
	stuck := &fakeJoinRoles{scriptedMembers: scriptedMembers{views: []scriptedView{{members: joinView("voter", "voter", "voter")}}}, leader: 3, transferErr: errors.New("transfer refused")}
	if err := (MembershipChange{db: stuck}).GiveUpVotingRole(ctx, 3, log); err == nil || !strings.Contains(err.Error(), "transfer refused") || !slices.Equal(stuck.calls, []string{"transfer 1"}) {
		t.Fatalf("failed transfer: %v, calls %v", err, stuck.calls)
	}
	refused := &fakeJoinRoles{scriptedMembers: scriptedMembers{views: []scriptedView{{members: joinView("voter", "voter", "voter")}}}, leader: 1, assignErr: dqlitedriver.ErrNoAvailableLeader}
	if err := (MembershipChange{db: refused}).GiveUpVotingRole(ctx, 3, log); !errors.Is(err, dqlitedriver.ErrNoAvailableLeader) {
		t.Fatalf("failed role change: %v", err)
	}

	// While the leader is still promoting another member it refuses the
	// role change; the join asks again until the promotion has ended
	// (GWKS-453: a join that gave up after one refusal left an offline voter
	// and the cluster without a leader).
	initial, most := membershipChangeRetryInitial, membershipChangeRetryMax
	membershipChangeRetryInitial, membershipChangeRetryMax = time.Millisecond, 4*time.Millisecond
	t.Cleanup(func() { membershipChangeRetryInitial, membershipChangeRetryMax = initial, most })
	promoting := &fakeJoinRoles{scriptedMembers: scriptedMembers{views: []scriptedView{{members: joinView("voter", "spare", "voter")}}}, leader: 1, changing: 2}
	if err := (MembershipChange{db: promoting}).GiveUpVotingRole(ctx, 3, log); err != nil || !slices.Equal(promoting.calls, []string{"assign 3 spare", "assign 3 spare", "assign 3 spare"}) {
		t.Fatalf("role change refused twice: %v, calls %v", err, promoting.calls)
	}
	if after, _ := promoting.Members(ctx); after[2].Role != "spare" {
		t.Fatalf("joiner kept its role after the promotion ended: %+v", after)
	}
	// A promotion that outlasts the bound leaves the error, with the
	// bound's, and the role as it was.
	endless := &fakeJoinRoles{scriptedMembers: scriptedMembers{views: []scriptedView{{members: joinView("voter", "spare", "voter")}}}, leader: 1, changing: 1 << 30}
	bounded, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	err := (MembershipChange{db: endless}).GiveUpVotingRole(bounded, 3, log)
	cancel()
	if !errors.Is(err, cluster.ErrMembershipChangeInProgress) || !errors.Is(err, context.DeadlineExceeded) || len(endless.calls) < 2 {
		t.Fatalf("endless promotion: %v, calls %d", err, len(endless.calls))
	}
	if after, _ := endless.Members(ctx); after[2].Role != "voter" {
		t.Fatalf("refused role change applied: %+v", after)
	}
	// Any other refusal is not asked again.
	if len(refused.calls) != 1 {
		t.Fatalf("a refusal that is not a change in progress was retried: %v", refused.calls)
	}

	// The only voter keeps its role: giving it up would leave no voter.
	alone := &fakeJoinRoles{scriptedMembers: scriptedMembers{views: []scriptedView{{members: joinView("spare", "voter")}}}, leader: 2}
	if err := (MembershipChange{db: alone}).GiveUpVotingRole(ctx, 2, log); err == nil || len(alone.calls) != 0 {
		t.Fatalf("only voter: %v, calls %v", err, alone.calls)
	}
}

// refusedProbeError is what probing a member whose database port is closed
// returns: go-dqlite's own dial failure.
func refusedProbeError(t *testing.T) error {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	_ = listener.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	c, err := client.New(ctx, address)
	if err == nil {
		_ = c.Close()
		t.Fatal("a closed port accepted the probe")
	}
	return err
}

// GWKS-453: the join probed every member and stopped at the first that did
// not answer, so no member could join while another was down, which is
// when a replacement is needed. A member that does not answer is tolerated
// while a majority of the voters answers; a member that answers with a
// refusal or another key still ends the join.
func TestAJoinProbesPastAMemberThatIsDown(t *testing.T) {
	refused := refusedProbeError(t)
	// cluster.ProbeMember's own deadline, as it reports it.
	timedOut := errors.Join(context.DeadlineExceeded, &net.OpError{Op: "read", Net: "tcp", Err: os.ErrDeadlineExceeded})
	wrongKey := errors.New("member probe endpoint public key differs from expected member")
	info := ClusterJoinInfo{ClusterJoinTarget: ClusterJoinTarget{Address: "10.0.0.9:9001"}, KeyFingerprint: strings.Repeat("9", 64)}
	view := []enrollment.ClusterMember{
		{ID: 1, Address: "10.0.0.1:9001", Role: "voter", KeyFingerprint: strings.Repeat("1", 64)},
		{ID: 2, Address: "10.0.0.2:9001", Role: "voter", KeyFingerprint: strings.Repeat("2", 64)},
		{ID: 3, Address: "10.0.0.3:9001", Role: "voter", KeyFingerprint: strings.Repeat("3", 64)},
	}
	run := func(answers map[uint64]error, members []enrollment.ClusterMember) (error, []uint64) {
		var probed []uint64
		err := probeJoinMembers(t.Context(), info, members, func(_ context.Context, member enrollment.ClusterMember) error {
			probed = append(probed, member.ID)
			return answers[member.ID]
		}, slog.New(slog.DiscardHandler))
		return err, probed
	}

	for name, down := range map[string]error{"refused": refused, "timed out": timedOut} {
		err, probed := run(map[uint64]error{1: down}, view)
		if err != nil {
			t.Fatalf("one voter %s stopped the join: %v", name, err)
		}
		if !slices.Equal(probed, []uint64{1, 2, 3}) {
			t.Fatalf("probed %v after one voter %s", probed, name)
		}
	}

	// Two of three voters down: the database could not admit the member.
	if err, _ := run(map[uint64]error{1: refused, 3: timedOut}, view); err == nil || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("two voters down = %v", err)
	}
	// An answer that refuses this member ends the join at once.
	if err, probed := run(map[uint64]error{1: refused, 2: wrongKey}, view); !errors.Is(err, wrongKey) || !slices.Equal(probed, []uint64{1, 2}) {
		t.Fatalf("a wrong key = %v after probing %v", err, probed)
	}
	// A spare that is down neither counts nor stops the join; a spare that
	// answers does not stand in for a voter.
	withSpare := append(slices.Clone(view), enrollment.ClusterMember{ID: 4, Address: "10.0.0.4:9001", Role: "spare", KeyFingerprint: strings.Repeat("4", 64)})
	if err, _ := run(map[uint64]error{4: refused, 1: refused}, withSpare); err != nil {
		t.Fatalf("a spare and a voter down = %v", err)
	}
	if err, _ := run(map[uint64]error{1: refused, 2: refused}, withSpare); err == nil {
		t.Fatal("an answering spare stood in for two voters that are down")
	}
	// A retried join skips its own entry, which does not answer yet and
	// counts towards the voters a majority is taken of.
	retried := append(slices.Clone(view[:2]), enrollment.ClusterMember{ID: 9, Address: info.Address, Role: "voter", KeyFingerprint: info.KeyFingerprint})
	if err, probed := run(nil, retried); err != nil || !slices.Equal(probed, []uint64{1, 2}) {
		t.Fatalf("retried join = %v after probing %v", err, probed)
	}
	if err, _ := run(map[uint64]error{1: refused}, retried); err == nil {
		t.Fatal("a retried voter counted itself towards the majority")
	}
	// The caller's own deadline ends the probing; it is not a member that is down.
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := probeJoinMembers(ctx, info, view, func(context.Context, enrollment.ClusterMember) error { return nil }, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled probing = %v", err)
	}
}

// GWKS-997: every removal entry states how it handles the member it removes
// (docs/adr/0137, decision 17). A membership change without a retirement
// does not remove or replace anything, so an entry that offers removal or
// replacement without one fails here, in the change, before the membership
// is read. Two replacements in a row retire each removed member once per
// run, after it has left the membership and before its admission is
// revoked.
func TestEveryRemovedMemberIsRetiredBeforeItsAdmissionIsRevoked(t *testing.T) {
	ctx := t.Context()
	online := func(context.Context, cluster.Member) bool { return true }
	revocations := &storeRevocations{admitted: map[string]bool{"key-1": false, "key-2": false}}
	start := func() *fakeJoinRoles {
		return &fakeJoinRoles{scriptedMembers: scriptedMembers{views: []scriptedView{{members: joinView("voter", "voter", "voter", "spare", "spare")}}}, leader: 3}
	}

	// Without a retirement neither operation reads or changes anything.
	unretired := start()
	change := MembershipChange{db: unretired, online: online, revoke: revocations.revoke}
	if err := change.Replace(ctx, 1, 4, "key-1", false); !errors.Is(err, ErrRemovalWithoutRetirement) {
		t.Fatalf("replacement without a retirement = %v", err)
	}
	if err := change.Remove(ctx, 1, "key-1", true); !errors.Is(err, ErrRemovalWithoutRetirement) {
		t.Fatalf("forced removal without a retirement = %v", err)
	}
	if err := NewMembershipChange(nil, online, revocations.revoke, nil).Remove(ctx, 1, "key-1", true); err == nil {
		t.Fatal("removal without a database or a retirement was accepted")
	}
	if len(unretired.calls) != 0 || unretired.reads != 0 || len(revocations.tombstones) != 0 {
		t.Fatalf("a change without a retirement went on: calls %v, reads %d, tombstones %v", unretired.calls, unretired.reads, revocations.tombstones)
	}

	// Two replacements in a row: each removed member is retired after it
	// has left the membership and before its admission is revoked.
	db := start()
	change = MembershipChange{db: db, online: online, retire: retireInto(&db.calls), revoke: func(ctx context.Context, key string) error {
		db.calls = append(db.calls, "revoke "+key)
		return revocations.revoke(ctx, key)
	}}
	if err := change.Replace(ctx, 1, 4, "key-1", false); err != nil {
		t.Fatal("first replacement", err)
	}
	if err := change.Replace(ctx, 2, 5, "key-2", false); err != nil {
		t.Fatal("second replacement", err)
	}
	want := []string{"assign 4 voter", "remove 1", "retire 1", "revoke key-1", "assign 5 voter", "remove 2", "retire 2", "revoke key-2"}
	if !slices.Equal(db.calls, want) {
		t.Fatalf("calls = %v, want %v", db.calls, want)
	}
	final, _ := db.Members(ctx)
	if voters := slices.DeleteFunc(slices.Clone(final), func(m cluster.Member) bool { return m.Role != "voter" }); len(final) != 3 || len(voters) != 3 {
		t.Fatalf("final membership %+v", final)
	}

	// A retirement that fails stops the removal before the revocation, and
	// the rerun retires and revokes without removing again.
	failing := start()
	retireFails := errors.New("retirement write failed")
	attempts := 0
	change = MembershipChange{db: failing, online: online, revoke: func(_ context.Context, key string) error {
		failing.calls = append(failing.calls, "revoke "+key)
		return nil
	}, retire: func(_ context.Context, id uint64) error {
		attempts++
		failing.calls = append(failing.calls, "retire "+string(rune('0'+id)))
		if attempts == 1 {
			return retireFails
		}
		return nil
	}}
	if err := change.Replace(ctx, 1, 4, "key-1", false); !errors.Is(err, retireFails) {
		t.Fatalf("replacement with a failing retirement = %v", err)
	}
	if want := []string{"assign 4 voter", "remove 1", "retire 1"}; !slices.Equal(failing.calls, want) {
		t.Fatalf("calls = %v, want %v", failing.calls, want)
	}
	failing.calls = nil
	if err := change.Replace(ctx, 1, 4, "key-1", false); err != nil || !slices.Equal(failing.calls, []string{"retire 1", "revoke key-1"}) {
		t.Fatalf("rerun: %v, calls %v", err, failing.calls)
	}
}
