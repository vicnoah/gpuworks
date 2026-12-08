package hub

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/imagecatalog"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// An operator's image request names a node whose agent has just lost its
// session and is reconnecting, as it does when the control-plane member it
// dialled through stops. The request waits for the agent's next session,
// within the same budget a tunnel waits, instead of answering "target node is
// offline" for a node that is about to be back (image_request_wait.go).

// pullingSession is an agent session for uuid that answers every image pull
// with "pulling" and reports each pull it was sent.
func pullingSession(h *Hub, uuid string, pulls chan<- proto.ImagePullParams) *Session {
	s := newSession(h, nil, nil)
	s.NodeUUID = uuid
	s.sendFn = func(_ string, id uint64, value any) error {
		request, ok := value.(rpcRequest)
		if !ok {
			return nil
		}
		if request.Method == proto.RPCImagePull {
			pulls <- request.Params.(proto.ImagePullParams)
		}
		body, _ := json.Marshal(rpcResponse{Result: json.RawMessage(`{"state":"pulling"}`)})
		s.dispatchRPCResp(proto.Envelope{T: proto.TRPCResp, ID: id, D: body})
		return nil
	}
	return s
}

// dropSession removes uuid's session as a disconnect would, leaving the
// node's row with its recent heartbeat.
func dropSession(h *Hub, uuid string) {
	h.mu.Lock()
	delete(h.sessions, uuid)
	h.waits.notify(uuid)
	h.recent.forget(uuid)
	h.mu.Unlock()
}

func TestPullImageWaitsForAReconnectingTarget(t *testing.T) {
	h, image, _, target := imageStallFixture(t, "pull_waits_for_reconnect")
	parked := parkSignal(t, h)

	type result struct {
		row *store.ImageNode
		err error
	}
	done := make(chan result, 1)
	go func() {
		row, err := h.PullImageForRequest(context.Background(), image.ID, target.UUID, imagecatalog.FetchRequest{Source: imagecatalog.SourceDefault})
		done <- result{row, err}
	}()
	parked(waitSiteSession)

	pulls := make(chan proto.ImagePullParams, 4)
	h.register(pullingSession(h, target.UUID, pulls))
	select {
	case r := <-done:
		if r.err != nil {
			t.Fatalf("PullImage while the target's agent reconnects: %v", r.err)
		}
		if r.row.State != store.ImageStatePulling || r.row.TransferID == "" {
			t.Fatalf("row = %+v, want a pulling transfer", r.row)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("PullImage never went on once the target's agent reconnected")
	}
	select {
	case params := <-pulls:
		if params.CanonicalRef != image.ImageRef {
			t.Fatalf("pull params = %+v, want the image %q", params, image.ImageRef)
		}
	case <-time.After(time.Second):
		t.Fatal("the pull was not sent on the agent's new session")
	}
}

func TestPullImageGivesUpOnAReconnectingTargetAfterTheBudget(t *testing.T) {
	h, image, _, target := imageStallFixture(t, "pull_reconnect_budget")
	h.waits.tunnelBudget = 100 * time.Millisecond

	start := time.Now()
	_, err := h.PullImageForRequest(context.Background(), image.ID, target.UUID, imagecatalog.FetchRequest{Source: imagecatalog.SourceDefault})
	elapsed := time.Since(start)
	if err == nil || !strings.Contains(err.Error(), "target node is offline") {
		t.Fatalf("err = %v, want the unchanged target-offline answer", err)
	}
	if elapsed < 100*time.Millisecond || elapsed > 2*time.Second {
		t.Fatalf("gave up after %v, want the 100ms budget", elapsed)
	}
	if rows, _ := h.store.ImageNodesForImage(image.ID); len(rows) != 0 {
		t.Fatalf("rows = %+v, want none for a pull that never started", rows)
	}
}

func TestPullImageAnswersAGoneTargetAtOnce(t *testing.T) {
	h, image, _, target := imageStallFixture(t, "pull_gone_target")
	if err := h.store.TouchNodesAt(map[string]time.Time{target.UUID: time.Now().Add(-time.Minute)}); err != nil {
		t.Fatal(err)
	}

	start := time.Now()
	_, err := h.PullImageForRequest(context.Background(), image.ID, target.UUID, imagecatalog.FetchRequest{Source: imagecatalog.SourceDefault})
	if err == nil || !strings.Contains(err.Error(), "target node is offline") {
		t.Fatalf("err = %v, want the target-offline answer", err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("a node gone for a minute took %v to be refused, want at once", elapsed)
	}
}

// A copy waits for its target's agent to reconnect and is then sent on the
// source's session.
func TestPeerImageSyncWaitsForAReconnectingTarget(t *testing.T) {
	h, image, source, target, sent := relayWiringFixture(t, "peer_sync_waits_for_reconnect")
	h.mu.RLock()
	targetSession := h.sessions[target.UUID]
	h.mu.RUnlock()
	dropSession(h, target.UUID)
	parked := parkSignal(t, h)

	done := make(chan error, 1)
	go func() {
		_, err := h.SyncImageFromRateForRequest(context.Background(), image.ID, target.UUID, source.UUID, 0)
		done <- err
	}()
	parked(waitSiteSession)
	h.register(targetSession)

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("peer sync while the target's agent reconnects: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("peer sync never went on once the target reconnected")
	}
	select {
	case <-sent:
	case <-time.After(time.Second):
		t.Fatal("the copy did not reach the source")
	}
}

func TestPeerImageSyncGivesUpOnAReconnectingTargetAfterTheBudget(t *testing.T) {
	h, image, source, target, _ := relayWiringFixture(t, "peer_sync_reconnect_budget")
	h.waits.tunnelBudget = 100 * time.Millisecond
	dropSession(h, target.UUID)

	start := time.Now()
	_, err := h.SyncImageFromRateForRequest(context.Background(), image.ID, target.UUID, source.UUID, 0)
	elapsed := time.Since(start)
	if err == nil || !strings.Contains(err.Error(), "target node is offline") {
		t.Fatalf("err = %v, want the unchanged target-offline answer", err)
	}
	if elapsed < 100*time.Millisecond || elapsed > 2*time.Second {
		t.Fatalf("gave up after %v, want the 100ms budget", elapsed)
	}
}

// The controller's queues have one worker each, so its image calls never wait
// for a reconnecting agent: a source or target that dropped a moment ago is
// answered at once, as before, and the next reconcile tries again.
func TestControllerImageCallsAnswerAReconnectingNodeAtOnce(t *testing.T) {
	for _, tc := range []struct {
		name string
		drop func(source, target *store.Node) string
		call func(h *Hub, image *store.Image, source, target *store.Node) error
	}{
		{"direct copy, source dropped", func(s, _ *store.Node) string { return s.UUID }, func(h *Hub, image *store.Image, s, tg *store.Node) error {
			_, err := h.SyncImageDirectFrom(context.Background(), image.ID, tg.UUID, s.UUID, 0)
			return err
		}},
		{"relayed copy, source dropped", func(s, _ *store.Node) string { return s.UUID }, func(h *Hub, image *store.Image, s, tg *store.Node) error {
			_, err := h.SyncImageFromRate(context.Background(), image.ID, tg.UUID, s.UUID, 0)
			return err
		}},
		{"relayed copy, target dropped", func(_, tg *store.Node) string { return tg.UUID }, func(h *Hub, image *store.Image, s, tg *store.Node) error {
			_, err := h.SyncImageFromRate(context.Background(), image.ID, tg.UUID, s.UUID, 0)
			return err
		}},
		{"pull, target dropped", func(_, tg *store.Node) string { return tg.UUID }, func(h *Hub, image *store.Image, _, tg *store.Node) error {
			_, err := h.PullImage(context.Background(), image.ID, tg.UUID, imagecatalog.FetchRequest{Source: imagecatalog.SourceDefault})
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, image, source, target, _ := relayWiringFixture(t, "controller_at_once_"+strings.ReplaceAll(tc.name, " ", "_"))
			dropSession(h, tc.drop(source, target))
			start := time.Now()
			err := tc.call(h, image, source, target)
			if err == nil || !strings.Contains(err.Error(), "offline") {
				t.Fatalf("err = %v, want the node-offline answer", err)
			}
			if elapsed := time.Since(start); elapsed > time.Second {
				t.Fatalf("answered after %v, want at once", elapsed)
			}
		})
	}
}

// A retry waits for its target's agent to reconnect, as a first copy does.
func TestPeerImageRetryWaitsForAReconnectingTarget(t *testing.T) {
	h, image, source, target, sent := relayWiringFixture(t, "peer_retry_waits_for_target")
	if _, err := h.store.UpsertImageNode(&store.ImageNode{ImageID: image.ID, NodeID: target.ID, SourceNodeID: source.ID, Source: "peer", State: store.ImageStateFailed}); err != nil {
		t.Fatal(err)
	}
	h.mu.RLock()
	targetSession := h.sessions[target.UUID]
	h.mu.RUnlock()
	dropSession(h, target.UUID)
	parked := parkSignal(t, h)

	done := make(chan error, 1)
	go func() {
		_, err := h.RetryImageSyncForRequest(context.Background(), image.ID, target.UUID)
		done <- err
	}()
	parked(waitSiteSession)
	h.register(targetSession)
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("retry while the target's agent reconnects: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("retry never went on once the target reconnected")
	}
	select {
	case <-sent:
	case <-time.After(time.Second):
		t.Fatal("the retried copy did not reach the source")
	}
}

// A request whose caller goes away while it waits ends with the caller's own
// error, not with "target node is offline": the node was never found offline.
func TestImageRequestCancelledWhileWaitingKeepsTheCallersError(t *testing.T) {
	h, image, source, target, _ := relayWiringFixture(t, "request_cancelled_while_waiting")
	dropSession(h, target.UUID)
	for _, tc := range []struct {
		name string
		call func(ctx context.Context) error
	}{
		{"pull", func(ctx context.Context) error {
			_, err := h.PullImageForRequest(ctx, image.ID, target.UUID, imagecatalog.FetchRequest{Source: imagecatalog.SourceDefault})
			return err
		}},
		{"copy", func(ctx context.Context) error {
			_, err := h.SyncImageFromRateForRequest(ctx, image.ID, target.UUID, source.UUID, 0)
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			parked := parkSignal(t, h)
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan error, 1)
			go func() { done <- tc.call(ctx) }()
			parked(waitSiteSession)
			cancel()
			select {
			case err := <-done:
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("err = %v, want context.Canceled", err)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("the request kept waiting after its caller went away")
			}
		})
	}
}

// StopSessions does not wait out a request's reconnect wait: the request ends
// at once with errSessionsStopped. The fixture has no session at all, so no
// session's own work holds StopSessions either.
func TestImageRequestWaitEndsWithStopSessions(t *testing.T) {
	h, image, source, target := imageStallFixture(t, "request_wait_stop_sessions")
	parked := parkSignal(t, h)
	done := make(chan error, 1)
	go func() {
		_, err := h.SyncImageFromRateForRequest(context.Background(), image.ID, target.UUID, source.UUID, 0)
		done <- err
	}()
	parked(waitSiteSession)

	start := time.Now()
	h.StopSessions()
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("StopSessions took %v, held by the request's wait", elapsed)
	}
	if err := <-done; !errors.Is(err, errSessionsStopped) {
		t.Fatalf("err = %v, want errSessionsStopped", err)
	}
}

// The node a copy is for is its target; the source is the operator's choice
// among the nodes that hold the image. A source with no session is refused at
// once, so the operator can choose another, even when its agent was heard
// from a moment ago: a stopped agent looks just like a reconnecting one.
func TestPeerImageRequestAnswersADroppedSourceAtOnce(t *testing.T) {
	h, image, source, target, _ := relayWiringFixture(t, "peer_request_dropped_source")
	if _, err := h.store.UpsertImageNode(&store.ImageNode{ImageID: image.ID, NodeID: target.ID, SourceNodeID: source.ID, Source: "peer", State: store.ImageStateFailed}); err != nil {
		t.Fatal(err)
	}
	dropSession(h, source.UUID)
	for _, tc := range []struct {
		name string
		call func() error
	}{
		{"sync", func() error {
			_, err := h.SyncImageFromRateForRequest(context.Background(), image.ID, target.UUID, source.UUID, 0)
			return err
		}},
		{"retry", func() error {
			_, err := h.RetryImageSyncForRequest(context.Background(), image.ID, target.UUID)
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			start := time.Now()
			err := tc.call()
			if err == nil || !strings.Contains(err.Error(), "selected source node is offline") {
				t.Fatalf("err = %v, want the source-offline answer", err)
			}
			if elapsed := time.Since(start); elapsed > time.Second {
				t.Fatalf("a dropped source took %v to be refused, want at once", elapsed)
			}
		})
	}
}
