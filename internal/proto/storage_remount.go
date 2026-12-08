package proto

// Remounting a storage on demand (ADR 0116): a node keeps an NFS mount with
// the options it was mounted with; an admin remounts it, one node at a time,
// to pick up the storage's options now. Nothing remounts by itself.

// CapStorageRemount: the agent serves RPCStorageRemount. A node without it
// cannot be remounted (STORAGE_REMOUNT_AGENT_TOO_OLD on the server).
const CapStorageRemount = "storage.remount"

// RPCStorageRemount remounts one storage on the node with the options it has
// now. Params StorageRemountParams; result StorageRemountResult, or a refusal
// coded with one of the ErrorStorageRemount* codes below.
const RPCStorageRemount = "storage.remount"

// StorageRemountParams names the storage to remount. The agent takes its
// definition (export, mount point, options) from the last desired state, not
// from the request.
type StorageRemountParams struct {
	StorageID uint `json:"storage_id"`
}

// StorageRemountResult is a remount that finished: the storage is mounted
// with MountOptions, what the agent passed to mount -o.
type StorageRemountResult struct {
	MountOptions string `json:"mount_options"`
}

// Refusals of RPCStorageRemount, and of the users that wait for one to end.
const (
	// ErrorStorageRemountInUse: something on the node reads or writes under
	// the mount point (an instance, a download, a copy, a transfer in or out),
	// so it was left as it is. The server's can_remount uses it too, with
	// param instances (how many live instances read the storage there).
	ErrorStorageRemountInUse = "STORAGE_REMOUNT_IN_USE"
	// ErrorStorageRemountUmountFailed: the old mount could not be taken off
	// (busy, or umount did not return); it is still there and usable.
	// Params: detail.
	ErrorStorageRemountUmountFailed = "STORAGE_REMOUNT_UMOUNT_FAILED"
	// ErrorStorageRemountBusy: the node's storage check or a forced remount
	// of a hung mount held the storages longer than a mount takes; nothing
	// changed, try again later.
	ErrorStorageRemountBusy = "STORAGE_REMOUNT_BUSY"
	// ErrorStorageRemounting: a user of the storage met a remount under way.
	// An instance about to start or a transfer in or out waited longer than a
	// remount may take and failed; it is retried as any transient failure is.
	// A download or copy does not wait (it registers on the state sync): it
	// reports itself pending with this code and goes on after the remount.
	ErrorStorageRemounting = "STORAGE_REMOUNTING"
	// ErrorStorageRemountProbeFailed: a trial mount with the new options in a
	// scratch directory failed, so the old mount was not touched. Params:
	// reason (a storage reason such as unreachable or permission_denied) and
	// detail.
	ErrorStorageRemountProbeFailed = "STORAGE_REMOUNT_PROBE_FAILED"
	// ErrorStorageRemountMountFailed: the old mount came off but the new one
	// failed; the storage is failed on the node until the storage check
	// mounts it with the new options. Params: reason and detail.
	ErrorStorageRemountMountFailed = "STORAGE_REMOUNT_MOUNT_FAILED"
)
