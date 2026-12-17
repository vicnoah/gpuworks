//go:build linux && dqlite

package cluster

import "fmt"

// membershipChangeInProgressText is how the go-dqlite client renders the
// leader gateway's refusal of a role change or removal while another
// membership change is in progress: raft's RAFT_CANTCHANGE, sent as
// SQLITE_BUSY (5) with raft's own text. The client returns it as its
// internal request error type, which no caller outside go-dqlite can match
// with errors.As, so this adapter recognises it by its exact text, once, and
// turns it into ErrMembershipChangeInProgress.
const membershipChangeInProgressText = "a configuration change is already in progress (5)"

// membershipChangeRefusal returns err with ErrMembershipChangeInProgress in
// its chain when it is the leader's refusal for a change in progress, and err
// as it is otherwise. It sees errors straight from the client, unwrapped.
func membershipChangeRefusal(err error) error {
	if err != nil && err.Error() == membershipChangeInProgressText {
		return fmt.Errorf("%w: %w", ErrMembershipChangeInProgress, err)
	}
	return err
}
