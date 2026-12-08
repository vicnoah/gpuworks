package hub

// resumeDirectImageTransfers re-coordinates persisted syncing rows whenever a
// source or target reconnects. A copy this process drives keeps going; one no
// driver here holds is taken over once both of its nodes are connected here
// (image_takeover.go). One whose source has not reconnected yet is watched, so
// the takeover grace runs out for it if the source never does.
func (h *Hub) resumeDirectImageTransfers(nodeUUID string) {
	ctx, done, ok := h.sessionWork.begin()
	if !ok {
		return
	}
	defer done()
	node, err := h.store.NodeByUUID(nodeUUID)
	if err != nil {
		return
	}
	rows, err := h.store.DirectImageTransfersForNode(node.ID)
	if err != nil {
		return
	}
	for i := range rows {
		row := &rows[i]
		if h.ownsImageSync(row.TransferID) {
			continue
		}
		target, targetErr := h.store.NodeByID(row.NodeID)
		if targetErr != nil || !h.Online(target.UUID) {
			continue
		}
		source, sourceErr := h.store.NodeByID(row.SourceNodeID)
		if sourceErr != nil || !h.Online(source.UUID) {
			h.watchDirectImageTransfer(row.ImageID, row.NodeID)
			continue
		}
		if err := h.takeOverImageSync(ctx, row); err != nil {
			// The row's watcher keeps trying, and fails it with
			// PEER_TRANSFER_INTERRUPTED once the takeover grace runs out.
			h.watchDirectImageTransfer(row.ImageID, row.NodeID)
		}
	}
}
