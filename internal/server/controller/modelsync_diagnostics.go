package controller

import (
	"context"
	"time"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/messages"
	"gpuworks.ai/gpuworks/internal/server/netplan"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// modelSyncDiagnosticAttrs uses the addresses selected for this attempt,
// rather than re-resolving networks after a failure or configuration change.
func modelSyncDiagnosticAttrs(key string, run *modelSyncRun, src peerSource, dst *store.Node, path netplan.StoragePath, err error) []any {
	attrs := []any{"model_file", key, "transfer", run.transferID, "observation_scope", "control_plane",
		"source_node", src.node.UUID, "target_node", dst.UUID, "source_ip", path.SourceIP, "target_ip", path.TargetIP}
	if err != nil {
		attrs = append(attrs, "err", err)
	}
	return attrs
}

// armModelSyncConfirmation waits for the target's report of a copy whose
// bytes were sent, or whose receiver was adopted. baseline is the row's
// transferred byte count when the wait began; -1 reads it now.
func (c *Controller) armModelSyncConfirmation(key string, run *modelSyncRun, dstMF *store.ModelFile, src peerSource, dst *store.Node, path netplan.StoragePath, baseline int64) {
	if baseline < 0 {
		baseline = 0
		if mf, err := c.store.ModelFileByID(dstMF.ID); err == nil {
			baseline = mf.TransferredBytes
		}
	}
	time.AfterFunc(modelSyncConfirmationTimeout, func() { c.expireModelSyncConfirmation(key, run, dstMF, src, dst, path, baseline) })
}

// expireModelSyncConfirmation ends the wait for a target that did not report.
// An adopted receiver whose bytes moved since the wait began is still
// receiving, from a sender that outlived its coordinator, so the wait starts
// again. One that did not move has nothing left to wait for: it is stopped,
// so a retry does not adopt it again, and the row can be retried with
// PEER_TRANSFER_INTERRUPTED.
func (c *Controller) expireModelSyncConfirmation(key string, run *modelSyncRun, dstMF *store.ModelFile, src peerSource, dst *store.Node, path netplan.StoragePath, baseline int64) {
	c.syncs.mu.Lock()
	active := c.syncs.byKey[key] == run
	c.syncs.mu.Unlock()
	if !active {
		return
	}
	mf, err := c.store.ModelFileByID(dstMF.ID)
	if err == nil && mf.State == proto.MFSyncing && mf.TransferID == run.transferID {
		if run.adopted && mf.TransferredBytes > baseline {
			c.armModelSyncConfirmation(key, run, dstMF, src, dst, path, mf.TransferredBytes)
			return
		}
		c.log.Warn("model sync target confirmation timed out", modelSyncDiagnosticAttrs(key, run, src, dst, path, nil)...)
		if run.adopted {
			stopCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			if err := c.hub.StopModelSync(stopCtx, dst.UUID, key, run.transferID); err != nil {
				c.log.Info("stop an adopted model sync receiver that stopped receiving", "model_file", key, "transfer", run.transferID, "err", err)
			}
			cancel()
			_ = c.store.SetModelSyncDownloadRequiredCode(refOf(dstMF), run.transferID,
				"The target was receiving this transfer when it was taken over, but it stopped receiving and did not report completion. Retry peer sync or choose public download.",
				messages.ErrorPeerTransferInterrupted)
		} else {
			_ = c.store.SetModelSyncDownloadRequiredCode(refOf(dstMF), run.transferID,
				"Peer transfer was confirmed, but the target did not report completion. Retry peer verification or choose public download.",
				messages.ErrorPeerTargetUnconfirmed)
		}
	}
	c.clearModelSync(key, run)
}
