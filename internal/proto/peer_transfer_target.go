package proto

import "slices"

// Codes the target of a peer copy (a model or an image copied from another
// node) gives the copy's failure: in the transfer_error_code of its failure
// report, and as the code of a refusal its listen answers with. The server
// records them on the copy's row (ADR 0127 decision 5).
const (
	// ErrorPeerReceiveInterrupted: the target's receiver ended before the
	// whole archive arrived: the connection broke or stopped, or the receiver
	// expired before the source connected. The copy can be retried.
	ErrorPeerReceiveInterrupted = "PEER_RECEIVE_INTERRUPTED"
	// ErrorPeerTargetDiskFull: the target has no room for the copy, by its
	// free-space check before listening or a write that ran out of space or
	// quota.
	ErrorPeerTargetDiskFull = "PEER_TARGET_DISK_FULL"
	// ErrorPeerCopyInvalid: the archive that arrived is not a valid copy: it
	// does not unpack, or the model directory it holds does not pass its
	// check. Repeated, it says the source's copy may be damaged.
	ErrorPeerCopyInvalid = "PEER_COPY_INVALID"
	// ErrorPeerTargetStorageUnavailable: the storage the copy is written to is
	// not usable on the target: not ready, not mounted, not answering, or its
	// filesystem is unavailable. Message holds why.
	ErrorPeerTargetStorageUnavailable = "PEER_TARGET_STORAGE_UNAVAILABLE"
	// ErrorPeerTargetUnsupported: the target's container runtime cannot load
	// an image archive, so it cannot receive an image copy.
	ErrorPeerTargetUnsupported = "PEER_TARGET_UNSUPPORTED"
	// ErrorPeerArchiveTooLarge: the copy's archive exceeds the peer transfer
	// size limit, by its expected size before listening or by what arrived.
	ErrorPeerArchiveTooLarge = "PEER_ARCHIVE_TOO_LARGE"
	// ErrorPeerTransferFailed: the copy failed in a way no other peer
	// transfer code describes; message holds the error.
	ErrorPeerTransferFailed = "PEER_TRANSFER_FAILED"
)

// peerTargetCauseCodes are the codes a peer copy's target gives a failure
// whose cause it knows: the codes above but the fallback, and
// IMAGE_ARCHIVE_LOAD_FAILED for an image archive that arrived but did not
// load. It is the one list of them; a new target code is added here.
var peerTargetCauseCodes = []string{
	ErrorPeerReceiveInterrupted, ErrorPeerTargetDiskFull, ErrorPeerCopyInvalid,
	ErrorPeerTargetStorageUnavailable, ErrorPeerTargetUnsupported, ErrorPeerArchiveTooLarge,
	ErrorArchiveLoad,
}

// PeerTargetCauseCodes returns the codes a peer copy's target gives a failure
// whose cause it knows: every code IsPeerTargetErrorCode accepts but the
// fallback PEER_TRANSFER_FAILED.
func PeerTargetCauseCodes() []string { return slices.Clone(peerTargetCauseCodes) }

// IsPeerTargetErrorCode reports whether code is one a peer copy's target
// gives its failure: a cause code (PeerTargetCauseCodes) or the fallback
// PEER_TRANSFER_FAILED.
func IsPeerTargetErrorCode(code string) bool {
	return code == ErrorPeerTransferFailed || slices.Contains(peerTargetCauseCodes, code)
}
