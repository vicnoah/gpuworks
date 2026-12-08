package messages

// Results of a storage node row's mount_options check (ADR 0116 decision
// 3): what a node mounted a storage with, as it reported it, against the
// storage's options now with the agent's defaults
// (storagerules.EffectiveMountOptions). The check passes when the two are
// the same and is not applicable to a storage the agent does not mount (a
// local storage, a shared directory, a node that uses an existing mount).
const (
	// CheckStorageMountOptionsOutdated (warn): the node mounted the storage
	// with {mounted}; its options are now {wanted}. The mount stays usable; a
	// remount applies the new options.
	CheckStorageMountOptionsOutdated = "STORAGE_MOUNT_OPTIONS_OUTDATED"
	// CheckStorageMountOptionsUnknown (skip): the storage is ready on the
	// node, but the node did not report what it mounted it with (its agent
	// did not mount it, mounted it before it kept the options, or predates
	// them).
	CheckStorageMountOptionsUnknown = "STORAGE_MOUNT_OPTIONS_UNKNOWN"
	// CheckStorageMountOptionsNotMounted (skip): the storage is not ready on
	// the node, so there is no mount to compare.
	CheckStorageMountOptionsNotMounted = "STORAGE_MOUNT_OPTIONS_NOT_MOUNTED"
	// CheckStorageMountOptionsNodeOffline (skip): the node is offline; only
	// its last report is known.
	CheckStorageMountOptionsNodeOffline = "STORAGE_MOUNT_OPTIONS_NODE_OFFLINE"
)
