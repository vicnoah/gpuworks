package hub

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/messages"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// takeoverAgents answers the image-copy RPCs of a target and a source the
// way their agents do, and records what the server asked.
type takeoverAgents struct {
	mu sync.Mutex
	// exists is the target's answer to image.exists.
	exists bool
	// receiving is the transfer id of a receiver the target still runs; its
	// listen answers in_progress with it, as the agent does.
	receiving string
	calls     []string
	stopped   []string
	sending   chan string
}

func (a *takeoverAgents) answer(node string, request rpcRequest) rpcResponse {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.calls = append(a.calls, node+" "+request.Method)
	params, _ := json.Marshal(request.Params)
	switch request.Method {
	case proto.RPCImageExists:
		return rpcResponse{Result: json.RawMessage(`{"exists":` + map[bool]string{true: "true", false: "false"}[a.exists] + `}`)}
	case proto.RPCImageSyncStop:
		var p proto.ImageSyncStopParams
		_ = json.Unmarshal(params, &p)
		a.stopped = append(a.stopped, node+" "+p.TransferID)
		if node == "target" && p.TransferID == a.receiving {
			// The agent answers before its receiver is gone: it forgets the
			// receiver once the receive returns.
			go func() {
				time.Sleep(20 * time.Millisecond)
				a.mu.Lock()
				if a.receiving == p.TransferID {
					a.receiving = ""
				}
				a.mu.Unlock()
			}()
			return rpcResponse{Result: json.RawMessage(`{"status":"stopping"}`)}
		}
		return rpcResponse{Result: json.RawMessage(`{"status":"not_running"}`)}
	case proto.RPCImageSyncListen:
		var p proto.ImageSyncListenParams
		_ = json.Unmarshal(params, &p)
		if a.receiving != "" {
			body, _ := json.Marshal(proto.ImageSyncListenResult{InProgress: true, TransferID: a.receiving})
			return rpcResponse{Result: body}
		}
		a.receiving = p.TransferID
		return rpcResponse{Result: json.RawMessage(`{"endpoints":["192.0.2.2:12001"],"fingerprint":"fixture-fingerprint","transfer_id":"` + p.TransferID + `"}`)}
	case proto.RPCImageSyncSend:
		var p proto.ImageSyncSendParams
		_ = json.Unmarshal(params, &p)
		select {
		case a.sending <- p.TransferID:
		default:
		}
		return rpcResponse{} // no verdict yet: the archive is still on its way
	default:
		return rpcResponse{Error: "unknown method " + request.Method}
	}
}

func (a *takeoverAgents) stops() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]string(nil), a.stopped...)
}

// connect gives node a session on h whose RPCs agents answers.
func (a *takeoverAgents) connect(h *Hub, node *store.Node, name string) {
	s := newSession(h, nil, nil)
	s.NodeUUID = node.UUID
	s.sendFn = func(kind string, id uint64, value any) error {
		request, ok := value.(rpcRequest)
		if !ok {
			return nil
		}
		response := a.answer(name, request)
		if request.Method == proto.RPCImageSyncSend && response.Error == "" && response.Result == nil {
			return nil // held: the source has not finished sending
		}
		body, _ := json.Marshal(response)
		go s.dispatchRPCResp(proto.Envelope{T: proto.TRPCResp, ID: id, D: body})
		return nil
	}
	h.mu.Lock()
	h.sessions[node.UUID] = s
	h.mu.Unlock()
}

// orphanedImageCopy is a peer image row that a server process that is gone
// left syncing: its transfer has no owner in this hub, and the node's
// inventory has just refreshed its updated_at, as it does every minute.
func orphanedImageCopy(t *testing.T, name string) (*Hub, *store.Image, *store.Node, *store.Node, *takeoverAgents) {
	t.Helper()
	h, image, source, target := imageStallFixture(t, name)
	h.SetNetworks(imageEpochNetworks{})
	if _, err := h.store.UpsertImageNode(&store.ImageNode{ImageID: image.ID, NodeID: source.ID, State: store.ImageStatePresent, SizeBytes: 15}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.store.UpsertImageNode(&store.ImageNode{ImageID: image.ID, NodeID: target.ID, SourceNodeID: source.ID, Source: "peer", State: store.ImageStateSyncing, SizeBytes: 15, RateLimitKiB: 2, TransferID: "gone-driver", Message: "starting direct peer sync"}); err != nil {
		t.Fatal(err)
	}
	if err := h.store.UpdateNodeStatus(target.UUID, proto.NodeStatus{Images: []proto.ImagePresence{{ImageRef: image.ImageRef, Present: false}}}); err != nil {
		t.Fatal(err)
	}
	row, err := h.store.ImageNode(image.ID, target.ID)
	if err != nil || row.State != store.ImageStateSyncing || time.Since(row.UpdatedAt) > time.Minute {
		t.Fatalf("fixture row = %+v err=%v", row, err)
	}
	agents := &takeoverAgents{sending: make(chan string, 4), receiving: "gone-driver"}
	return h, image, source, target, agents
}

func waitImageRow(t *testing.T, h *Hub, imageID, nodeID uint, what string, ok func(*store.ImageNode) bool) *store.ImageNode {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		row, err := h.store.ImageNode(imageID, nodeID)
		if err == nil && ok(row) {
			return row
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s: row = %+v err=%v", what, row, err)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// GWKS-778: the server process driving a peer image copy went away (killed,
// its database helper killed, or stopped without a majority) and recorded
// nothing. The nodes reconnect to the server that leads now. Their
// inventory keeps the row's updated_at fresh, so neither the reconnect resume
// nor the stall watch used to act: the row stayed syncing forever. A row no
// driver here holds has lost its driver, and the reconnect takes it over.
// Agents run a peer transfer on their own, so the old receiver is still
// there: the takeover adopts it under its own id instead of stopping it, and
// the target's verdict on it finishes the row.
func TestAReconnectTakesOverAPeerImageCopyWhoseDriverIsGone(t *testing.T) {
	h, image, source, target, agents := orphanedImageCopy(t, "takeover_reconnect")
	agents.connect(h, target, "target")
	agents.connect(h, source, "source")
	h.resumeDirectImageTransfers(source.UUID)

	waitImageRow(t, h, image.ID, target.ID, "adoption", func(r *store.ImageNode) bool {
		return r.TransferID == "gone-driver" && h.ownsImageSync("gone-driver")
	})
	row, _ := h.store.ImageNode(image.ID, target.ID)
	if row.State != store.ImageStateSyncing || row.TransferID != "gone-driver" || row.SourceNodeID != source.ID || row.RateLimitKiB != 2 {
		t.Fatalf("taken-over row = %+v, want the receiver adopted under its own id", row)
	}
	if stops := agents.stops(); len(stops) != 0 {
		t.Fatalf("stops = %v, want the running receiver left alone", stops)
	}
	select {
	case id := <-agents.sending:
		t.Fatalf("sent %s again although the target still received the old attempt", id)
	default:
	}
	// The adopted attempt is owned here: a second reconnect leaves it alone.
	h.resumeDirectImageTransfers(target.UUID)
	if again, _ := h.store.ImageNode(image.ID, target.ID); again.TransferID != "gone-driver" {
		t.Fatalf("a second reconnect replaced the live attempt: %+v", again)
	}
	if err := h.store.ApplyImageNodeStatus(image.ID, target.ID, proto.ImageNodeStatus{ImageRef: image.ImageRef, State: store.ImageStatePresent, TransferID: "gone-driver", SizeBytes: 15, TransferredBytes: 15}); err != nil {
		t.Fatal(err)
	}
	waitImageRow(t, h, image.ID, target.ID, "verdict", func(r *store.ImageNode) bool { return r.State == store.ImageStatePresent })
}

// When no receiver of the old attempt is left on the target, the takeover
// copies again from the recorded source at the recorded rate, and stops
// nothing.
func TestAReconnectCopiesAgainWhenTheOldReceiverIsGone(t *testing.T) {
	h, image, source, target, agents := orphanedImageCopy(t, "takeover_copy_again")
	agents.receiving = ""
	agents.connect(h, target, "target")
	agents.connect(h, source, "source")
	h.resumeDirectImageTransfers(target.UUID)
	var sent string
	select {
	case sent = <-agents.sending:
	case <-time.After(5 * time.Second):
		t.Fatalf("the reconnect never took the copy over; calls=%v", agents.calls)
	}
	row := waitImageRow(t, h, image.ID, target.ID, "takeover", func(r *store.ImageNode) bool { return r.TransferID == sent })
	if row.State != store.ImageStateSyncing || row.SourceNodeID != source.ID || row.RateLimitKiB != 2 || len(agents.stops()) != 0 {
		t.Fatalf("taken-over row = %+v stops = %v", row, agents.stops())
	}
	if _, err := h.CancelImageTransfer(context.Background(), image.ID, target.UUID); err != nil {
		t.Fatal(err)
	}
}

// An adopted receiver whose sender went with the old process receives
// nothing more. Its wait starts again while its bytes move; once they have
// not moved for a whole wait, it is stopped, so a retry does not adopt it
// again, and the row fails with PEER_TRANSFER_INTERRUPTED.
func TestAnAdoptedImageReceiverThatStopsReceivingFailsRetryably(t *testing.T) {
	previous := imageTransferConfirmWait
	imageTransferConfirmWait = 200 * time.Millisecond
	t.Cleanup(func() { imageTransferConfirmWait = previous })
	h, image, source, target, agents := orphanedImageCopy(t, "takeover_adopted_stall")
	agents.connect(h, target, "target")
	agents.connect(h, source, "source")
	h.resumeDirectImageTransfers(target.UUID)
	waitImageRow(t, h, image.ID, target.ID, "adoption", func(r *store.ImageNode) bool {
		return r.TransferID == "gone-driver" && h.ownsImageSync("gone-driver")
	})
	for done := int64(1); done <= 12; done++ {
		if err := h.store.ApplyImageNodeStatus(image.ID, target.ID, proto.ImageNodeStatus{ImageRef: image.ImageRef, State: store.ImageStateSyncing, TransferID: "gone-driver", SizeBytes: 15, TransferredBytes: done}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(imageTransferConfirmWait / 4)
		if row, _ := h.store.ImageNode(image.ID, target.ID); row.State != store.ImageStateSyncing {
			t.Fatalf("a receiver still receiving was ended after %d bytes: %+v", done, row)
		}
	}
	row := waitImageRow(t, h, image.ID, target.ID, "stalled receiver", func(r *store.ImageNode) bool { return r.State != store.ImageStateSyncing })
	if row.State != store.ImageStateFailed || row.TransferErrorCode != messages.ErrorPeerTransferInterrupted {
		t.Fatalf("row = %+v, want failed with %s", row, messages.ErrorPeerTransferInterrupted)
	}
	deadline := time.Now().Add(5 * time.Second)
	for !containsString(agents.stops(), "target gone-driver") {
		if time.Now().After(deadline) {
			t.Fatalf("stops = %v, want the stalled receiver stopped", agents.stops())
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// Only the old attempt's own receiver is adopted. A target that answers with
// another receiver (a path probe, or a copy another driver still runs) fails
// the takeover at once, as a copy that meets a busy target always did.
func TestATakeoverDoesNotAdoptAnotherReceiver(t *testing.T) {
	h, image, source, target, agents := orphanedImageCopy(t, "takeover_other_receiver")
	agents.receiving = "probe-receiver"
	agents.connect(h, target, "target")
	agents.connect(h, source, "source")
	h.resumeDirectImageTransfers(target.UUID)
	row := waitImageRow(t, h, image.ID, target.ID, "busy target", func(r *store.ImageNode) bool { return r.State != store.ImageStateSyncing })
	if row.State != store.ImageStateFailed || row.TransferID == "probe-receiver" || row.LastTransferID == "probe-receiver" {
		t.Fatalf("row = %+v, want the takeover failed without adopting the probe", row)
	}
}

func containsString(values []string, want string) bool {
	for _, v := range values {
		if v == want {
			return true
		}
	}
	return false
}

// GWKS-778, the case the issue was found in: the archive reached the target
// and its load finished, but the driver died before the target's report
// landed. Asked first, the target says it holds the image, and the row
// becomes present without copying again.
func TestATakeoverFindsTheImageAlreadyOnTheTarget(t *testing.T) {
	h, image, source, target, agents := orphanedImageCopy(t, "takeover_present")
	agents.exists, agents.receiving = true, ""
	agents.connect(h, target, "target")
	agents.connect(h, source, "source")
	h.resumeDirectImageTransfers(target.UUID)
	row := waitImageRow(t, h, image.ID, target.ID, "repair", func(r *store.ImageNode) bool { return r.State != store.ImageStateSyncing })
	if row.State != store.ImageStatePresent || row.LastTransferID != "gone-driver" {
		t.Fatalf("row = %+v, want present", row)
	}
	select {
	case id := <-agents.sending:
		t.Fatalf("copied %s again although the target had the image", id)
	default:
	}
}

// GWKS-778: a manual retry used to return the stuck row ("already syncing").
// A start on a row no driver here holds takes it over.
func TestAStartOnAPeerImageCopyWhoseDriverIsGoneCopiesAgain(t *testing.T) {
	h, image, source, target, agents := orphanedImageCopy(t, "takeover_start")
	agents.receiving = ""
	agents.connect(h, target, "target")
	agents.connect(h, source, "source")
	got, err := h.SyncImageFromRate(context.Background(), image.ID, target.UUID, source.UUID, 2)
	if err != nil {
		t.Fatal(err)
	}
	if got.TransferID == "gone-driver" {
		t.Fatalf("the start returned the stuck attempt: %+v", got)
	}
	select {
	case <-agents.sending:
	case <-time.After(5 * time.Second):
		t.Fatal("the start did not copy")
	}
	if _, err := h.CancelImageTransfer(context.Background(), image.ID, target.UUID); err != nil {
		t.Fatal(err)
	}
}

// A row whose driver is gone and whose source does not reconnect fails with
// a code after the grace, so the operator gets a retry instead of a frozen
// row. Only a hub that holds the target's session acts: one that does not,
// like a member that does not lead, leaves the row to the silence rule.
func TestAPeerImageCopyWhoseDriverIsGoneFailsWhenItsSourceStaysAway(t *testing.T) {
	previousCheck, previousGrace := imageDirectStallCheck, imageTakeoverGrace
	imageDirectStallCheck, imageTakeoverGrace = 5*time.Millisecond, 50*time.Millisecond
	t.Cleanup(func() { imageDirectStallCheck, imageTakeoverGrace = previousCheck, previousGrace })

	h, image, _, target, agents := orphanedImageCopy(t, "takeover_source_away")
	h.watchDirectImageTransfer(image.ID, target.ID)
	time.Sleep(150 * time.Millisecond)
	if row, _ := h.store.ImageNode(image.ID, target.ID); row.State != store.ImageStateSyncing {
		t.Fatalf("a hub without the target's session acted on the row: %+v", row)
	}

	agents.connect(h, target, "target")
	h.resumeDirectImageTransfers(target.UUID)
	row := waitImageRow(t, h, image.ID, target.ID, "source stayed away", func(r *store.ImageNode) bool { return r.State != store.ImageStateSyncing })
	if row.State != store.ImageStateFailed || row.TransferErrorCode != messages.ErrorPeerTransferInterrupted || row.LastTransferID != "gone-driver" || row.LastRateLimitKiB != 2 {
		t.Fatalf("row = %+v, want failed with %s and the rate kept for a retry", row, messages.ErrorPeerTransferInterrupted)
	}
}

// A copy this process drives is never taken over, however its row looks.
func TestAReconnectLeavesAPeerImageCopyThisProcessDrivesAlone(t *testing.T) {
	h, image, source, target, agents := orphanedImageCopy(t, "takeover_owned")
	agents.receiving = ""
	agents.connect(h, target, "target")
	agents.connect(h, source, "source")
	first, err := h.SyncImageFromRate(context.Background(), image.ID, target.UUID, source.UUID, 2)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-agents.sending:
	case <-time.After(5 * time.Second):
		t.Fatal("the copy did not start")
	}
	h.resumeDirectImageTransfers(source.UUID)
	h.resumeDirectImageTransfers(target.UUID)
	row, _ := h.store.ImageNode(image.ID, target.ID)
	if row.TransferID != first.TransferID {
		t.Fatalf("a reconnect replaced a copy this process drives: %s -> %s", first.TransferID, row.TransferID)
	}
	if _, err := h.CancelImageTransfer(context.Background(), image.ID, target.UUID); err != nil {
		t.Fatal(err)
	}
}

// A process that stops serving the nodes (its session epoch ends, as on a
// leader's step-down) writes nothing about the copies it drives: the copy is
// left for the server that holds the target's session next, which takes it
// over. Writing the cancel as a failure would end a copy the agents may
// still be running, and could fail it after the next server adopted it.
func TestAnEndedSessionEpochWritesNothingAboutItsImageCopies(t *testing.T) {
	h, image, source, target, agents := orphanedImageCopy(t, "takeover_epoch_end")
	agents.receiving = ""
	agents.connect(h, target, "target")
	agents.connect(h, source, "source")
	started, err := h.SyncImageFromRate(context.Background(), image.ID, target.UUID, source.UUID, 2)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-agents.sending:
	case <-time.After(5 * time.Second):
		t.Fatal("the copy did not start")
	}
	h.StopSessions()
	row, _ := h.store.ImageNode(image.ID, target.ID)
	if row.State != store.ImageStateSyncing || row.TransferID != started.TransferID || h.ownsImageSync(row.TransferID) {
		t.Fatalf("row = %+v owned=%v, want it left syncing with no driver", row, h.ownsImageSync(row.TransferID))
	}
}
