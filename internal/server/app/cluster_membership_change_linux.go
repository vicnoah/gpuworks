//go:build linux && dqlite

package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"gpuworks.ai/gpuworks/internal/server/cluster"
	"gpuworks.ai/gpuworks/internal/server/clustermembers"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// removalObservation binds the caller's observation to one call. A nil observation
// stays nil, and the removal rules refuse it.
func removalObservation(ctx context.Context, online func(context.Context, cluster.Member) bool) func(cluster.Member) bool {
	if online == nil {
		return nil
	}
	return func(member cluster.Member) bool { return online(ctx, member) }
}

// membershipDatabase is what a membership change asks of the database;
// *cluster.Database is one.
type membershipDatabase interface {
	Members(context.Context) ([]cluster.Member, error)
	Leader(context.Context) (cluster.Member, error)
	Transfer(context.Context, uint64) error
	Assign(context.Context, uint64, string) error
	Remove(context.Context, uint64) error
}

// MembershipChange is the one way this server changes the database
// membership, a member's role in it, or a member's admission
// (docs/adr/0137, decision 6). It fixes the order of the steps: a member
// leaves the database membership before its admission is revoked, a
// replacement votes before the member it replaces leaves, and a joining
// member that gives up hands its leadership over before it stops voting.
// Every step reads the membership first and does only what is still to do,
// so a change that failed half-way is completed by running it again.
// No other production code calls the database's Remove or Assign or the
// store's admission revocation (budget
// cluster_membership_mutations_outside_change).
type MembershipChange struct {
	db     membershipDatabase
	online func(context.Context, cluster.Member) bool
	revoke func(context.Context, string) error
	retire MemberRetirement
}

// NewMembershipChange binds a change to the database. online reports
// whether a member answers now; removals refuse without it. revoke revokes
// a member key's admission (the store's RevokeClusterAdmission for this
// cluster); a removal that names a key requires it. retire retires a
// removed member; removals and replacements refuse without it
// (ErrRemovalWithoutRetirement). A join that gives up its voting role
// needs neither revoke nor retire.
func NewMembershipChange(db *cluster.Database, online func(context.Context, cluster.Member) bool, revoke func(context.Context, string) error, retire MemberRetirement) MembershipChange {
	change := MembershipChange{online: online, revoke: revoke, retire: retire}
	if db != nil {
		change.db = db
	}
	return change
}

// Remove drops member id from the database membership when the removal
// rules allow it (memberRemovalRefusal), retires it, then revokes key's
// admission when key is given. A member already gone from the membership
// is not judged again; only its retirement and revocation are left to do.
// It refuses before reading anything when the change cannot retire.
func (c MembershipChange) Remove(ctx context.Context, id uint64, key string, force bool) error {
	if c.db == nil {
		return cluster.ErrUnavailable
	}
	if c.retire == nil {
		return ErrRemovalWithoutRetirement
	}
	if key != "" && c.revoke == nil {
		return errors.New("a removal that revokes an admission requires a revocation")
	}
	members, err := c.db.Members(ctx)
	if err != nil {
		return err
	}
	if slices.ContainsFunc(members, func(m cluster.Member) bool { return m.ID == id }) {
		if err := memberRemovalRefusal(members, removalObservation(ctx, c.online), id, force); err != nil {
			return err
		}
		if err := c.db.Remove(ctx, id); err != nil {
			return err
		}
	}
	if err := c.retire(ctx, id); err != nil {
		return fmt.Errorf("member %d left the database membership, but it was not retired; run the removal again: %w", id, err)
	}
	if key == "" {
		return nil
	}
	if err := c.revoke(ctx, key); err != nil {
		return fmt.Errorf("member %d left the database membership, but its admission was not revoked; run the removal again: %w", id, err)
	}
	return nil
}

// Replace removes oldID only after newID is already a voter. It promotes a
// joined spare when the current voter set can accept that promotion, and
// refuses before promoting when the removal that follows would be refused.
// oldID is retired and oldKey's admission revoked last, as in Remove.
func (c MembershipChange) Replace(ctx context.Context, oldID, newID uint64, oldKey string, force bool) error {
	if c.db == nil {
		return cluster.ErrUnavailable
	}
	if c.retire == nil {
		return ErrRemovalWithoutRetirement
	}
	members, err := c.db.Members(ctx)
	if err != nil {
		return err
	}
	if slices.ContainsFunc(members, func(m cluster.Member) bool { return m.ID == oldID }) {
		promote, err := memberReplacementRefusal(members, removalObservation(ctx, c.online), oldID, newID, force)
		if err != nil {
			return err
		}
		if promote {
			c.markLeaving(ctx, members, oldID)
			if err := c.db.Assign(ctx, newID, "voter"); err != nil {
				return err
			}
		}
	}
	return c.Remove(ctx, oldID, oldKey, force)
}

// leavingMemberWeight is the weight a replaced member gets before its
// replacement is promoted. The leader's role adjustment demotes the voter
// of the highest weight first when there are more voters than it keeps, so
// the voter it demotes is the one that is leaving and not a healthy one;
// every other member keeps the database process's default weight.
const leavingMemberWeight = 1 << 20

// memberWeigher is a database that can set a member's weight;
// cluster.MembershipNode is one.
type memberWeigher interface {
	Weigh(ctx context.Context, address string, weight uint64) error
}

// markLeaving raises the weight of member oldID when it answers. A member
// that does not answer needs none: the leader demotes a voter that does
// not answer first. A weight that cannot be set changes only which voter
// the leader demotes for a moment; the removal that follows takes the old
// member out whichever it is, and the leader promotes a spare in place of
// a healthy voter it demoted.
func (c MembershipChange) markLeaving(ctx context.Context, members []cluster.Member, oldID uint64) {
	weigher, ok := c.db.(memberWeigher)
	if !ok || c.online == nil {
		return
	}
	i := slices.IndexFunc(members, func(m cluster.Member) bool { return m.ID == oldID })
	if i < 0 || !c.online(ctx, members[i]) {
		return
	}
	_ = weigher.Weigh(ctx, members[i].Address, leavingMemberWeight)
}

// GiveUpVotingRole is the last step of a join that did not finish
// (docs/adr/0137, decision 10): when member id already votes, it hands the
// leadership to another voter if it holds it, and then becomes a spare.
// While the leader is still carrying out another membership change, such as
// promoting a spare that is catching up, it refuses the role change; that
// refusal is asked again until ctx ends.
// The leader then promotes another online spare as it would for any member
// that went away. A member that does not vote is left as it is; so is the
// only voter, with an error. The member stays in the membership, so a later
// join or start with the same identity resumes it.
func (c MembershipChange) GiveUpVotingRole(ctx context.Context, id uint64, log *slog.Logger) error {
	if c.db == nil || id == 0 {
		return nil
	}
	members, err := c.db.Members(ctx)
	if err != nil {
		return fmt.Errorf("read the membership to give up the joining member's voting role: %w", err)
	}
	self := summarizeCatchUp(id, members)
	if self.Role != "voter" {
		return nil
	}
	var successor uint64
	for _, member := range members {
		if member.ID != id && member.Role == "voter" {
			successor = member.ID
			break
		}
	}
	if successor == 0 {
		return errors.New("the joining member is the only voter; it keeps its role")
	}
	if leader, err := c.db.Leader(ctx); err != nil {
		return fmt.Errorf("find the leader to give up the joining member's voting role: %w", err)
	} else if leader.ID == id {
		if err := c.db.Transfer(ctx, successor); err != nil {
			return fmt.Errorf("hand the leadership over before giving up the joining member's voting role: %w", err)
		}
	}
	if err := retryWhileMembershipChanges(ctx, func() error { return c.db.Assign(ctx, id, "spare") }); err != nil {
		return fmt.Errorf("give up the joining member's voting role: %w", err)
	}
	if log != nil {
		log.Warn("a join that did not finish gave up its voting role", "member", id, "voters_before", self.Voters)
	}
	return nil
}

// membershipChangeRetry is how soon a role change the leader refused while
// another membership change was in progress is asked again, doubling up to
// its maximum. A promotion's catch-up rounds end within seconds each.
var (
	membershipChangeRetryInitial = 250 * time.Millisecond
	membershipChangeRetryMax     = 2 * time.Second
)

// retryWhileMembershipChanges calls change until the leader stops refusing
// it for another membership change in progress
// (cluster.ErrMembershipChangeInProgress), which raft bounds. Any other
// answer, and ctx ending, is returned; a refusal ctx ended joins ctx's error.
func retryWhileMembershipChanges(ctx context.Context, change func() error) error {
	delay := membershipChangeRetryInitial
	for {
		err := change()
		if !errors.Is(err, cluster.ErrMembershipChangeInProgress) {
			return err
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return errors.Join(err, ctx.Err())
		case <-timer.C:
		}
		delay = min(2*delay, membershipChangeRetryMax)
	}
}

// admissionRevoker revokes a member key's admission; *store.Store is one.
type admissionRevoker interface {
	RevokeClusterAdmission(ctx context.Context, clusterID, key string) (store.ClusterAdmission, error)
}

// newMembershipChangeOn binds a change to this member's database node, as
// the management routes use it: a member answers when its database node
// answers within the bound the member list uses (clustermembers.Answers),
// a removal revokes the admission in cluster clusterID, and the removed
// member is retired by the vote rule (RetiredByVoteRule).
func newMembershipChangeOn(node cluster.MembershipNode, admissions admissionRevoker, clusterID string) MembershipChange {
	return MembershipChange{
		db:     node,
		retire: RetiredByVoteRule,
		online: func(ctx context.Context, member cluster.Member) bool {
			return clustermembers.Answers(ctx, node, member)
		},
		revoke: func(ctx context.Context, key string) error {
			_, err := admissions.RevokeClusterAdmission(ctx, clusterID, key)
			return err
		},
	}
}

// RemoveClusterMember is MembershipChange.Remove without a revocation: the
// database step and the retirement. It does not open the application or
// create a cluster.
func RemoveClusterMember(ctx context.Context, db *cluster.Database, id uint64, online func(context.Context, cluster.Member) bool, retire MemberRetirement, force bool) error {
	return NewMembershipChange(db, online, nil, retire).Remove(ctx, id, "", force)
}

// ReplaceClusterMember is MembershipChange.Replace without a revocation. It
// does not open the application.
func ReplaceClusterMember(ctx context.Context, db *cluster.Database, oldID, newID uint64, online func(context.Context, cluster.Member) bool, retire MemberRetirement, force bool) error {
	return NewMembershipChange(db, online, nil, retire).Replace(ctx, oldID, newID, "", force)
}
