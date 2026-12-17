package hub

import (
	"context"
	"time"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/messages"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// A peer image copy is driven by the server process that started it
// (runDirectImageSync), and only that process records its outcome. When the
// process goes away before the copy ends, the row stays syncing. The process
// can be killed, lose its database, or stop when no majority is left to
// commit the failure. Nothing records the outcome then. Its updated_at cannot
// tell a dead copy from a live one: the target's inventory refreshes it every
// minute for as long as the node is connected (node_image_presence.go).
//
// The rule is ownership. A syncing peer row is live while a driver in this
// process holds its transfer id (imageSyncOwners). A row that no driver here
// holds, whose target is connected to this process, has lost its driver: the
// copy's RPCs go through the target's session, and that session is here. So
// this process takes it over:
//   - It asks the target first. A target that already holds the image makes
//     the row present.
//   - Otherwise the copy starts again from the source and at the rate that
//     the row records. Agents run a peer transfer on their own, so the old
//     attempt may still be going: the source keeps sending to the target's
//     receiver, or the target loads the archive it got. That receiver answers
//     the new listen, and the new attempt adopts it instead of starting
//     another (runDirectImageSync). The adopted attempt's confirmation waits
//     as long as its bytes keep moving, and ends with
//     PEER_TRANSFER_INTERRUPTED once they stop (awaitAdoptedImageReceiver).
//   - A row whose source is not connected here gets imageTakeoverGrace for
//     the source to come back. Then it fails with PEER_TRANSFER_INTERRUPTED,
//     which can be retried.
//
// The takeover runs when either node reconnects (resumeDirectImageTransfers),
// on every check of the row's watcher, and on an explicit start or retry.
// A member that does not lead has no agent sessions, so it never takes a row
// over.

// imageTakeoverGrace is how long a copy whose driver is gone waits for its
// source to reconnect before it fails. It is a variable so a test can shrink it.
var imageTakeoverGrace = time.Minute

// imageTakeoverFailed is the English fallback of PEER_TRANSFER_INTERRUPTED.
const imageTakeoverFailed = "the server that coordinated this copy stopped before it finished, and the source node is not available to copy it again; retry it"

// imageTakeoverRetriesFailed ends a copy whose driver is gone and whose
// source is connected, but whose takeover kept failing for the whole grace.
const imageTakeoverRetriesFailed = "the server that coordinated this copy stopped before it finished, and the copy could not be started again from its source; retry it"

// takeOverImageSync starts a copy that no driver here holds again, from its
// recorded source at its recorded rate.
func (h *Hub) takeOverImageSync(ctx context.Context, row *store.ImageNode) error {
	target, err := h.store.NodeByID(row.NodeID)
	if err != nil {
		return err
	}
	source, err := h.store.NodeByID(row.SourceNodeID)
	if err != nil {
		return err
	}
	h.log.Info("taking over a peer image copy that no running copy drives", "image_id", row.ImageID, "node_id", row.NodeID, "source_node_id", row.SourceNodeID, "transfer", row.TransferID)
	_, err = h.syncImageDirect(ctx, row.ImageID, target.UUID, source.UUID, row.RateLimitKiB, true)
	if err != nil {
		h.log.Warn("peer image copy could not be taken over", "image_id", row.ImageID, "node_id", row.NodeID, "transfer", row.TransferID, "err", err)
	}
	return err
}

// repairOrphanImageSync asks the target of a copy whose driver is gone
// whether it holds the image: the copy may have finished, with only its
// report lost. It returns the row made present then, nil otherwise. It stops
// nothing: agents run a peer transfer on their own, so the old attempt may
// still be going, and the copy that starts next adopts its receiver
// (runDirectImageSync).
func (h *Hub) repairOrphanImageSync(ctx context.Context, image *store.Image, target *store.Node, row *store.ImageNode) *store.ImageNode {
	askCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	exists, err := h.ImageExists(askCtx, image.ImageRef, target.UUID)
	if err != nil || !exists {
		return nil
	}
	_ = h.store.ApplyImageNodeStatus(image.ID, target.ID, proto.ImageNodeStatus{
		ImageRef: image.ImageRef, State: store.ImageStatePresent, TransferID: row.TransferID,
		SizeBytes: row.SizeBytes, TransferredBytes: row.SizeBytes,
		Message: "the image was found on the node after the server that copied it stopped",
	})
	if current, err := h.store.ImageNode(image.ID, target.ID); err == nil && current.State == store.ImageStatePresent {
		return current
	}
	return nil
}

// interruptedImageSyncCode is the code of a copy whose driver is gone and
// that cannot be taken over: PEER_TRANSFER_INTERRUPTED when its recorded
// source is not connected here, none otherwise (the caller's message says
// what else is wrong with the source).
func (h *Hub) interruptedImageSyncCode(row *store.ImageNode) string {
	if source, err := h.store.NodeByID(row.SourceNodeID); err == nil && h.Online(source.UUID) {
		return ""
	}
	return messages.ErrorPeerTransferInterrupted
}

// imageOrphanWatch is a watcher's view of one transfer that no driver here
// holds: since when it has seen it so.
type imageOrphanWatch struct{ since time.Time }

// check runs the takeover for row on one watcher tick. It reports whether
// the watcher handled the row, in which case the silence rule does not apply.
// That is the case whenever the target is connected here. A row whose
// target is not connected here keeps the silence rule. On a member that does
// not lead, that holds for every row.
func (w *imageOrphanWatch) check(ctx context.Context, h *Hub, row *store.ImageNode) bool {
	if row.Source != "peer" || h.ownsImageSync(row.TransferID) {
		w.since = time.Time{}
		return false
	}
	target, err := h.store.NodeByID(row.NodeID)
	if err != nil || !h.Online(target.UUID) {
		w.since = time.Time{}
		return false
	}
	now := h.now()
	if w.since.IsZero() {
		w.since = now
	}
	if source, err := h.store.NodeByID(row.SourceNodeID); err == nil && h.Online(source.UUID) {
		if h.takeOverImageSync(ctx, row) == nil {
			return true
		}
	}
	if now.Sub(w.since) < imageTakeoverGrace {
		return true
	}
	if code := h.interruptedImageSyncCode(row); code != "" {
		if err := h.store.FailImageSyncIfActiveCode(row.ImageID, row.NodeID, row.TransferID, imageTakeoverFailed, code); err == nil {
			h.log.Warn("peer image copy without a coordinator failed after its source stayed away", "image_id", row.ImageID, "node_id", row.NodeID, "source_node_id", row.SourceNodeID, "transfer", row.TransferID)
		}
		return true
	}
	if err := h.store.FailImageSyncIfActiveCode(row.ImageID, row.NodeID, row.TransferID, imageTakeoverRetriesFailed, messages.ErrorPeerTakeoverFailed); err == nil {
		h.log.Warn("peer image copy without a coordinator failed: it could not be taken over within the grace", "image_id", row.ImageID, "node_id", row.NodeID, "source_node_id", row.SourceNodeID, "transfer", row.TransferID)
	}
	return true
}

// awaitAdoptedImageReceiver waits for the target's report of an attempt that
// outlived its driver and that this process adopted. Nothing here knows
// whether its source still sends. So the wait is counted from the receiver's
// last progress: it starts again while the receiver's bytes keep moving.
// Once they have not moved for a whole wait, the attempt is stopped on both
// nodes, so a retry does not adopt it again, and the row fails with
// PEER_TRANSFER_INTERRUPTED. A delivered archive that is still loading reports
// no bytes, so it gets the same wait after its last byte as a copy of this
// process gets after its sender confirms (finishDirectImageSync).
func (h *Hub) awaitAdoptedImageReceiver(ctx context.Context, image *store.Image, target *store.Node, transferID string, wait time.Duration) {
	row, err := h.store.ImageNode(image.ID, target.ID)
	if err != nil {
		return
	}
	last := row.TransferredBytes
	timer := time.NewTimer(wait)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		row, err = h.store.ImageNode(image.ID, target.ID)
		if err != nil || row.State != store.ImageStateSyncing || row.TransferID != transferID {
			return // reported, or moved on by a cancel or another attempt
		}
		if row.TransferredBytes != last {
			last = row.TransferredBytes
			timer.Reset(wait)
			continue
		}
		break
	}
	h.log.Warn("adopted image receiver stopped receiving without a verdict", "image_id", image.ID, "node_id", target.ID, "transfer", transferID, "transferred_bytes", last)
	h.imageSyncMu.Lock()
	owned := h.imageSyncOwners[transferID] != nil
	if owned {
		_ = h.store.FailImageSyncIfActiveCode(image.ID, target.ID, transferID, imageAdoptedStalled, messages.ErrorPeerTransferInterrupted)
	}
	h.imageSyncMu.Unlock()
	if owned {
		h.stopImageTransfer(context.WithoutCancel(ctx), image, target, row)
	}
}

// imageAdoptedStalled is the English fallback of PEER_TRANSFER_INTERRUPTED on
// an adopted attempt that stopped receiving.
const imageAdoptedStalled = "the server that coordinated this copy stopped before it finished; the target kept receiving for a while, then stopped without a verdict; retry it"
