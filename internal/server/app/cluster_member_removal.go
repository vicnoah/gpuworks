package app

import (
	"context"
	"errors"

	"gpuworks.ai/gpuworks/internal/server/cluster"
	"gpuworks.ai/gpuworks/internal/server/clustermembers"
)

// ErrRemovalBreaksQuorum and ErrRemovalLeavesTooFewMembers are the
// removal rules' refusals; the management routes tell them apart
// (clustermembers), so they are defined there.
var (
	ErrRemovalBreaksQuorum        = clustermembers.ErrRemovalBreaksQuorum
	ErrRemovalLeavesTooFewMembers = clustermembers.ErrRemovalLeavesTooFewMembers
)

// ErrRemovalWithoutRetirement means a removal or replacement was asked of a
// change that does not say what happens to the member it removes. A
// removed member keeps its data directory. The directory as the member
// left it cannot serve again by itself: the raft vote rules refuse it,
// because every removal is one voter at a time through the log, and the
// members that committed it hold entries the old directory lacks, so it
// never gathers a majority, alone or with other removed members (GWKS-997).
// A copy taken earlier, such as a restored VM snapshot, is a rollback that
// raft does not cover; that is GWKS-1010. The retirement exists so that
// every removal entry states explicitly how it handles the member it
// removes (docs/adr/0137, decision 17); a change without one removes
// nothing. The call does not change membership.
var ErrRemovalWithoutRetirement = errors.New("this removal does not say how it handles the member it removes")

// MemberRetirement is how a removal entry handles member id once id has
// left the database membership (docs/adr/0137, decision 17). A removal
// calls it after the member has left the membership and before its
// admission is revoked, on every run, so it must succeed again for a
// member it has already retired, and for one that is already gone.
type MemberRetirement func(ctx context.Context, id uint64) error

// RetiredByVoteRule is the retirement of a removal whose removed member
// keeps its data directory as it left it. It does nothing, by design: the
// raft vote rules already refuse that directory a majority, alone or with
// other removed members, under three preconditions (docs/adr/0137,
// decision 17):
//   - each committed configuration differs from the one before by at most
//     one voter;
//   - every membership change goes through the raft log;
//   - no member's persistent state goes back.
//
// The members that committed the removal hold entries the old directory
// lacks and refuse its votes; a member stopped before its replacement holds
// nothing later either. Starting a member from a copy or a VM snapshot
// breaks the third precondition and is a forbidden operator action
// (docs/explanation/control-plane-cluster.md); the cluster restore is the
// way back (GWKS-1010 tracks refusing such copies). The first precondition
// also leans on the database's configuration-change gate (GWKS-1011).
func RetiredByVoteRule(context.Context, uint64) error { return nil }

// memberRemovalRefusal decides whether member id may leave the membership the
// leader reports. online says which members answer now; a member it does not
// confirm counts as offline, and without it nothing is removed.
//
// The voters that remain must have a majority that answers, whatever the
// caller asks: a removal that leaves the cluster without a leader cannot be
// undone through the cluster. Unless forced, two voters that answer and three
// members must remain. Force gives up only those two, for a cluster that has
// already lost a member for good.
func memberRemovalRefusal(members []cluster.Member, online func(cluster.Member) bool, id uint64, force bool) error {
	if online == nil {
		return errors.New("member removal requires an observation of which members answer")
	}
	found := false
	remaining, voters, answering := 0, 0, 0
	for _, member := range members {
		if member.ID == id {
			found = true
			continue
		}
		remaining++
		if member.Role != "voter" {
			continue
		}
		voters++
		if online(member) {
			answering++
		}
	}
	if !found {
		return errors.New("member is not in the live cluster")
	}
	if answering*2 <= voters || (!force && answering < 2) {
		return ErrRemovalBreaksQuorum
	}
	if !force && remaining < 3 {
		return ErrRemovalLeavesTooFewMembers
	}
	return nil
}

// memberReplacementRefusal decides whether oldID may be replaced by newID,
// and whether newID has to be promoted first. It judges the membership as it
// will be once newID votes, so a refusal comes before any role changes.
func memberReplacementRefusal(members []cluster.Member, online func(cluster.Member) bool, oldID, newID uint64, force bool) (promote bool, err error) {
	if oldID == newID {
		return false, errors.New("replacement must be a different member")
	}
	oldRole, newRole := "", ""
	voters := 0
	after := make([]cluster.Member, len(members))
	copy(after, members)
	for i, member := range after {
		if member.Role == "voter" {
			voters++
		}
		switch member.ID {
		case oldID:
			oldRole = member.Role
		case newID:
			newRole = member.Role
			after[i].Role = "voter"
		}
	}
	if oldRole != "voter" || newRole == "" {
		return false, errors.New("replacement requires a live voter and its joined successor")
	}
	promote = newRole != "voter"
	if promote && voters < 2 {
		return false, ErrRemovalBreaksQuorum
	}
	if err := memberRemovalRefusal(after, online, oldID, force); err != nil {
		return false, err
	}
	return promote, nil
}
