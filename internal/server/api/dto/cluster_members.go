package dto

// ClusterMembersResponse is GET /api/v1/cluster/members on a member's
// enrollment listener: the database membership as the leader reports it,
// each member with whether its database node answers now and the admission
// its address holds (docs/adr/0137 decision 6).
type ClusterMembersResponse struct {
	ClusterID string `json:"cluster_id"`
	// Leader is the id of the member that leads the database, "" when the
	// member serving the request was told none.
	Leader string `json:"leader"`
	// Voters counts the voting members; AnsweringVoters those of them
	// whose database node answered.
	Voters          int             `json:"voters"`
	AnsweringVoters int             `json:"answering_voters"`
	Members         []ClusterMember `json:"members"`
}

// ClusterMember is one member of the database membership.
type ClusterMember struct {
	ID      string `json:"id"`
	Address string `json:"address"`
	// Role is voter, stand-by or spare.
	Role string `json:"role"`
	// Answers is whether the member's database node answered an
	// authenticated request within two seconds; the removal rules count
	// voters by it.
	Answers bool `json:"answers"`
	// KeyFingerprint names the member in a removal or a replacement; ""
	// when its address holds no admission.
	KeyFingerprint string `json:"key_fingerprint"`
	// Admission is active, revoked (only revoked admissions at its
	// address: a removal that revoked before it left) or none.
	Admission string `json:"admission"`
}

// ClusterMemberRemoveRequest is POST /api/v1/cluster/members/remove.
type ClusterMemberRemoveRequest struct {
	KeyFingerprint string `json:"key_fingerprint"`
	// Force allows a removal that leaves fewer than three members or one
	// voter that answers; never one that leaves voters without a majority
	// that answers.
	Force bool `json:"force,omitempty"`
}

// ClusterMemberReplaceRequest is POST /api/v1/cluster/members/replace.
type ClusterMemberReplaceRequest struct {
	KeyFingerprint string `json:"key_fingerprint"`
	// ReplacementKeyFingerprint names a member that has already joined.
	ReplacementKeyFingerprint string `json:"replacement_key_fingerprint"`
	Force                     bool   `json:"force,omitempty"`
}

// ClusterMembershipChangeResponse is the answer to a removal or a
// replacement: the steps this call took, in order, and the membership
// after them. A call that finds every step already taken answers with no
// steps, so a client that lost an answer sends the same request again.
type ClusterMembershipChangeResponse struct {
	// Steps are replacement_promoted, left_membership and
	// admission_revoked.
	Steps []string `json:"steps"`
	// RevocationUndelivered names, by id, the members whose transport did
	// not confirm within ten seconds that it refuses the removed member's
	// key. A member that is down applies the revocation when it starts;
	// sending the same request again asks the others again. Empty when
	// every member confirmed.
	RevocationUndelivered []string               `json:"revocation_undelivered"`
	Members               ClusterMembersResponse `json:"members"`
}
