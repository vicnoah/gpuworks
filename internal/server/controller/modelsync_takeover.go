package controller

import (
	"context"
	"time"

	"gpuworks.ai/gpuworks/internal/server/messages"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// A peer model copy is coordinated by the leadership term that started it
// (runModelSync). When that term ends, the copy's goroutine records nothing,
// because an ended term must not write. This covers both ways a term ends:
// the member loses leadership, or its process stops. The row stays syncing
// under the copy's transfer id, and no run of the next term drives it.
// Agents run peer transfers on their own, so the copy itself may still be
// going: the source keeps sending to the target's receiver.
//
// So each term takes over the syncing peer rows that no run of its own
// drives, once their target is connected to this server, which is the
// leader's. A member that does not lead never acts on a row. A takeover
// resumes the copy through the path a reconcile uses (trySyncModelFromPeer),
// under the row's own transfer id, from the source and at the rate the row
// records:
//   - A receiver of that attempt still running on the target answers the
//     new listen, and the run adopts it. Its confirmation waits as long as
//     its bytes keep moving, and ends it with PEER_TRANSFER_INTERRUPTED once
//     they stop (expireModelSyncConfirmation).
//   - Otherwise the copy starts again from byte zero.
//   - A row whose recorded source is offline waits modelSyncTakeoverGrace
//     for it, counted from when this term first saw it waiting. Then it
//     becomes download_required with PEER_TRANSFER_INTERRUPTED, which can be
//     retried.
//
// A pass looks for these rows when the term starts. The agents of an ended
// term reconnect only after the term that replaced it has started, so a pass
// remembers the offline nodes the rows it left wait for, and the routing tick
// queues the next pass when an event names one of them (flushEventRoutes);
// other node events cost nothing. An operator's start or retry takes a row over
// at once (syncModelToNode).
//
// Operator copies need this. A copy that a deployment waits for would also
// be resumed by that deployment's reconcile; both paths go through the run
// table, so only one of them starts the copy.

// peerCopiesKey is the work queue key of a takeover pass.
const peerCopiesKey = "peercopies/0"

const peerCopiesKind = "peercopies"

// modelSyncTakeoverGrace is how long a copy taken over from an ended term
// waits for its recorded source to reconnect. It is a variable so a test can
// shrink it.
var modelSyncTakeoverGrace = time.Minute

// modelSyncInterrupted is the English fallback of PEER_TRANSFER_INTERRUPTED
// on a model row whose source did not come back.
const modelSyncInterrupted = "The server that coordinated this peer sync stopped before it finished, and the source node did not reconnect. Retry peer sync or choose public download."

// takeOverPeerCopies takes over the syncing peer rows that no run of this
// term drives (see the comment above). It records the offline nodes that the
// rows it had to leave wait for, so the routing tick can queue the next pass
// when one of them comes back.
func (c *Controller) takeOverPeerCopies(ctx context.Context) {
	rows, err := c.store.SyncingPeerModelFiles()
	if err != nil {
		c.log.Warn("list peer model syncs to take over", "err", err)
		c.q.addAfter(peerCopiesKey, modelSyncTakeoverGrace)
		return
	}
	var next time.Time
	awaited := map[string]struct{}{}
	for i := range rows {
		if ctx.Err() != nil {
			return
		}
		mf := &rows[i]
		if c.syncs.current(store.ModelFileKey(mf.ID)) != nil {
			continue
		}
		due, waitFor := c.takeOverPeerCopy(ctx, mf, false)
		if waitFor != "" {
			awaited[waitFor] = struct{}{}
		}
		if !due.IsZero() && (next.IsZero() || due.Before(next)) {
			next = due
		}
	}
	c.syncs.setAwaited(awaited)
	if !next.IsZero() {
		c.q.addAfter(peerCopiesKey, next.Sub(c.now()))
	}
}

// takeOverPeerCopy takes over one syncing row that no run of this term
// drives. A row whose target is offline is left for when it returns; one
// whose recorded source is offline waits for it, unless now is set. It
// returns when that wait ends (zero when there is none) and the UUID of the
// offline node the row waits for (empty when it waits for none).
func (c *Controller) takeOverPeerCopy(ctx context.Context, mf *store.ModelFile, now bool) (time.Time, string) {
	key := store.ModelFileKey(mf.ID)
	target, err := c.store.NodeByID(mf.NodeID)
	if err != nil {
		c.syncs.stopWaiting(key)
		return time.Time{}, ""
	}
	if !c.hub.Online(target.UUID) {
		c.syncs.stopWaiting(key)
		return time.Time{}, target.UUID
	}
	if mf.TransferSourceNodeID != 0 {
		source, err := c.store.NodeByID(mf.TransferSourceNodeID)
		if err == nil && !c.hub.Online(source.UUID) {
			since := c.syncs.waitingSince(key, c.now())
			if due := since.Add(modelSyncTakeoverGrace); !now && c.now().Before(due) {
				return due, source.UUID
			}
			c.syncs.stopWaiting(key)
			c.log.Warn("peer model sync taken over from an ended term: its source did not reconnect", "model_file", key, "transfer", mf.TransferID, "source_node_id", mf.TransferSourceNodeID)
			_ = c.store.SetModelSyncDownloadRequiredCode(refOf(mf), mf.TransferID, modelSyncInterrupted, messages.ErrorPeerTransferInterrupted)
			return time.Time{}, ""
		}
	}
	c.syncs.stopWaiting(key)
	model, err := c.store.GetModel(mf.ModelID)
	if err != nil {
		return time.Time{}, ""
	}
	c.log.Info("taking over a peer model sync that no run of this term drives", "model_file", key, "transfer", mf.TransferID, "source_node_id", mf.TransferSourceNodeID)
	c.trySyncModelFromPeer(ctx, target, model, mf)
	return time.Time{}, ""
}
