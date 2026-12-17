package messages

// Control-plane cluster membership changes (docs/adr/0137 decision 6): why
// a removal or a replacement of a member was refused or is unfinished.
const (
	// ErrorClusterMemberNotFound: no member of this cluster was ever
	// admitted with the key {key_fingerprint}.
	ErrorClusterMemberNotFound = "CLUSTER_MEMBER_NOT_FOUND"
	// ErrorClusterMemberRemovalBreaksQuorum: removing the member would
	// leave voters without a majority that answers, or a single voter that
	// answers; {voters} voters would remain and {answering_voters} of them
	// answer. Nothing changed. Force does not override a lost majority.
	ErrorClusterMemberRemovalBreaksQuorum = "CLUSTER_MEMBER_REMOVAL_BREAKS_QUORUM"
	// ErrorClusterMemberRemovalTooFewMembers: removing the member would
	// leave {members_after} members, fewer than three. Nothing changed.
	// Join the replacement first, or force the removal when the cluster has
	// lost the member for good and there is no replacement host.
	ErrorClusterMemberRemovalTooFewMembers = "CLUSTER_MEMBER_REMOVAL_TOO_FEW_MEMBERS"
	// ErrorClusterMemberReplacementRefused: the replacement cannot go
	// ahead, for {reason}: replacement_not_joined (the member with
	// {replacement_key_fingerprint} is not in the database membership, or
	// its admission is not active), not_a_voter (neither the member being
	// replaced nor the replacement votes; remove the member instead),
	// same_member. Nothing changed.
	ErrorClusterMemberReplacementRefused = "CLUSTER_MEMBER_REPLACEMENT_REFUSED"
	// ErrorClusterMemberRemovalSelf: the member serving the request is the
	// one to be removed or replaced; it does not remove itself. Send the
	// request to another member. Nothing changed.
	ErrorClusterMemberRemovalSelf = "CLUSTER_MEMBER_REMOVAL_SELF"
	// ErrorClusterMemberRevocationPending: the member with
	// {key_fingerprint} has left the database membership, but its admission
	// is not revoked yet. Send the same request again; it revokes only.
	ErrorClusterMemberRevocationPending = "CLUSTER_MEMBER_REVOCATION_PENDING"
	// ErrorClusterMembershipUnavailable: the membership or the leader
	// could not be read, or the database refused the change for now (no
	// leader, another membership change in progress). Send the same
	// request again: it reads the membership first and takes only the
	// steps still to take.
	ErrorClusterMembershipUnavailable = "CLUSTER_MEMBERSHIP_UNAVAILABLE"
)
