package messages

// Instance notes: non-blocking facts about a running instance that explain
// what a user may see of it, derived when the instance is read
// (deployment.InstanceNotes), never stored.
const (
	// InstanceCardSharedOutside: the instance's cards {gpu_indexes} are also
	// used by processes outside the platform, which hold up to
	// {foreign_bytes} ({foreign_gib} GiB) on one of them. Memory is
	// isolated; compute and bandwidth are shared.
	InstanceCardSharedOutside = "INSTANCE_CARD_SHARED_OUTSIDE"
	// InstanceCardSharedOutsideUnknown: as InstanceCardSharedOutside, but
	// what those processes hold is not known. Params: gpu_indexes.
	InstanceCardSharedOutsideUnknown = "INSTANCE_CARD_SHARED_OUTSIDE_UNKNOWN"
	// InstanceNodeRuntimeUnreachable: the container runtime of the
	// instance's node {node} does not answer (proto.RuntimeUnavailableUnreachable),
	// so the instance can be neither started, checked nor removed until it
	// does; the node's agent keeps asking (ADR 0097).
	InstanceNodeRuntimeUnreachable = "INSTANCE_NODE_RUNTIME_UNREACHABLE"
	// InstanceNodeRuntimeSetupFailed: the container runtime of the
	// instance's node {node} could not be set up
	// (proto.RuntimeUnavailableSetupFailed); the node's scheduling status
	// says why.
	InstanceNodeRuntimeSetupFailed = "INSTANCE_NODE_RUNTIME_SETUP_FAILED"
)
