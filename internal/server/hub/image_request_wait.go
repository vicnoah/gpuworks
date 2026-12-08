package hub

import (
	"context"
	"strings"

	"gpuworks.ai/gpuworks/internal/server/imagecatalog"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// Image actions an operator asks for through the API wait for a reconnecting
// target agent; the same actions started by the controller or a background
// resume do not.
//
// An operator's pull or copy names, in its URL, the node it is for: its
// target. That node's agent may have dropped a moment ago and be reconnecting,
// for example through another control-plane member after the one it dialled
// stopped. Answering "offline" then fails a request the reconnect makes
// possible seconds later, so the request first waits for the target's next
// session, within the budget a gateway tunnel waits (tunnelWaitBudget). A
// target that does not come back in time, or was not reconnecting at all, is
// answered by the plain method exactly as before.
//
// A copy's source is not waited for. It is the operator's choice among the
// nodes that hold the image, and a source with no session is refused at once
// so that another can be chosen: an agent stopped on purpose is heard from as
// recently as one that is reconnecting, and cannot be told apart from it.
//
// The controller calls the plain methods (PullImage, SyncImageFromRate,
// SyncImageDirectFrom, WatchImageTransfer). Its queues have one worker each,
// and a wait there would hold every other deployment behind one dropped
// agent; the next reconcile tries again instead.

// PullImageForRequest is PullImage for an operator's request: a target whose
// agent is reconnecting is waited for first.
func (h *Hub) PullImageForRequest(ctx context.Context, imageID uint, targetNodeUUID string, fetch imagecatalog.FetchRequest) (*store.ImageNode, error) {
	if err := h.awaitReconnecting(ctx, targetNodeUUID); err != nil {
		return nil, err
	}
	return h.PullImage(ctx, imageID, targetNodeUUID, fetch)
}

// SyncImageFromRateForRequest is SyncImageFromRate for an operator's request:
// a target whose agent is reconnecting is waited for first.
func (h *Hub) SyncImageFromRateForRequest(ctx context.Context, imageID uint, targetNodeUUID, sourceNodeUUID string, rateLimitKiB int64) (*store.ImageNode, error) {
	if err := h.awaitReconnecting(ctx, targetNodeUUID); err != nil {
		return nil, err
	}
	return h.SyncImageFromRate(ctx, imageID, targetNodeUUID, sourceNodeUUID, rateLimitKiB)
}

// RetryImageSyncForRequest is RetryImageSync for an operator's request: a
// target whose agent is reconnecting is waited for first.
func (h *Hub) RetryImageSyncForRequest(ctx context.Context, imageID uint, targetNodeUUID string) (*store.ImageNode, error) {
	if err := h.awaitReconnecting(ctx, targetNodeUUID); err != nil {
		return nil, err
	}
	return h.RetryImageSync(ctx, imageID, targetNodeUUID)
}

// awaitReconnecting waits for a node with no session here, whose agent was
// seen within nodeRecentlyOnlineWindow, to register its next one. It returns
// nil when the request can go on: the node has a session, or it did not come
// back in time or was not reconnecting, which the action then answers as it
// always has. It fails only when the request itself ended: the caller's own
// cancel or deadline (ctx's error, never read as the node being offline), or
// StopSessions, which does not wait for it.
func (h *Hub) awaitReconnecting(ctx context.Context, uuid string) error {
	uuid = strings.TrimSpace(uuid)
	if uuid == "" {
		return nil
	}
	epoch, done, ok := h.sessionWork.begin()
	if !ok {
		return errSessionsStopped
	}
	defer done()
	waitCtx, cancel := context.WithTimeout(ctx, h.tunnelWaitBudget())
	defer cancel()
	stop := context.AfterFunc(epoch, cancel)
	defer stop()
	if _, _, err := h.awaitSession(ctx, waitCtx, uuid, nil); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if epoch.Err() != nil {
			return errSessionsStopped
		}
	}
	return nil
}
