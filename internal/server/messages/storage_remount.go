package messages

// Why a storage cannot be remounted on a node now (remount_blocked on a
// storage's node row, ADR 0116 decision 4), and the per-node refusal of a
// remount request. STORAGE_REMOUNT_IN_USE, shared with the agent's refusal,
// is proto.ErrorStorageRemountInUse.
const (
	// ErrorStorageRemountNotNeeded: the node's mount already has the
	// storage's options, the storage is not an NFS mount the agent makes on
	// the node, or it is not mounted there yet (the storage check mounts it
	// with the options it has now).
	ErrorStorageRemountNotNeeded = "STORAGE_REMOUNT_NOT_NEEDED"
	// ErrorStorageRemountNodeOffline: the node is offline.
	ErrorStorageRemountNodeOffline = "STORAGE_REMOUNT_NODE_OFFLINE"
	// ErrorStorageRemountAgentTooOld: the node's agent cannot remount a
	// storage (it does not claim proto.CapStorageRemount).
	ErrorStorageRemountAgentTooOld = "STORAGE_REMOUNT_AGENT_TOO_OLD"
	// ErrorStorageRemountNotApplicable: a node in a remount request that the
	// storage does not apply to; no RPC was sent.
	ErrorStorageRemountNotApplicable = "STORAGE_REMOUNT_NOT_APPLICABLE"
)
