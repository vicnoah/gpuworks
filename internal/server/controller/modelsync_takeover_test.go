package controller

import (
	"context"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/bus"
	"gpuworks.ai/gpuworks/internal/server/messages"
	"gpuworks.ai/gpuworks/internal/server/netplan"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// receivingHub is a model copy hub whose target behaves the way an agent
// does. A receiver still running for the row answers a new listen in
// progress, with its own transfer id. A stop answers at once and releases the
// receiver only afterwards, as the agent forgets it once the receive returns.
// Nodes may come online while a test runs.
type receivingHub struct {
	*modelSyncHub
	mu        sync.Mutex
	up        map[string]bool
	receiving string
	stopped   []string
}

func newReceivingHub(receiving string, online ...string) *receivingHub {
	h := &receivingHub{modelSyncHub: &modelSyncHub{called: make(chan struct{}), release: make(chan struct{})}, up: map[string]bool{}, receiving: receiving}
	for _, uuid := range online {
		h.up[uuid] = true
	}
	return h
}

func (h *receivingHub) Online(uuid string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.up[uuid]
}

func (h *receivingHub) setOnline(uuid string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.up[uuid] = true
}

func (h *receivingHub) CopyModelPath(ctx context.Context, req proto.ModelSyncCopyRequest) (proto.ModelSyncCopyResult, error) {
	h.mu.Lock()
	receiving := h.receiving
	if receiving == "" {
		h.receiving = req.TransferID
	}
	h.mu.Unlock()
	if receiving == "" {
		return h.modelSyncHub.CopyModelPath(ctx, req)
	}
	h.modelSyncHub.mu.Lock()
	h.modelSyncHub.requests = append(h.modelSyncHub.requests, req)
	if len(h.modelSyncHub.requests) == 1 {
		close(h.modelSyncHub.called)
	}
	h.modelSyncHub.mu.Unlock()
	// The target agent refuses a listen outside its model directory.
	if _, err := proto.CleanModelSyncTargetPath(req.TargetPath); err != nil {
		return proto.ModelSyncCopyResult{}, err
	}
	return proto.ModelSyncCopyResult{TransferID: receiving, InProgress: true}, nil
}

func (h *receivingHub) StopModelSync(ctx context.Context, node, key, transferID string) error {
	h.mu.Lock()
	h.stopped = append(h.stopped, transferID)
	h.mu.Unlock()
	go func() {
		time.Sleep(20 * time.Millisecond)
		h.mu.Lock()
		if h.receiving == transferID {
			h.receiving = ""
		}
		h.mu.Unlock()
	}()
	return h.modelSyncHub.StopModelSync(ctx, node, key, transferID)
}

func (h *receivingHub) stops() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.stopped...)
}

func (h *receivingHub) firstRequest(t *testing.T) proto.ModelSyncCopyRequest {
	t.Helper()
	select {
	case <-h.called:
	case <-time.After(5 * time.Second):
		t.Fatal("no copy was started")
	}
	h.modelSyncHub.mu.Lock()
	defer h.modelSyncHub.mu.Unlock()
	return h.modelSyncHub.requests[0]
}

// runTerm runs one leadership term of c until stop is called, which ends it
// the way the supervisor does: its context is cancelled, and Run returns.
func runTerm(t *testing.T, c *Controller) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); c.Run(ctx) }()
	var once sync.Once
	stop = func() {
		once.Do(func() {
			cancel()
			select {
			case <-done:
			case <-time.After(10 * time.Second):
				t.Fatal("the term did not end")
			}
		})
	}
	t.Cleanup(stop)
	return stop
}

func waitModelRow(t *testing.T, st *store.Store, modelID, nodeID uint, what string, ok func(*store.ModelFile) bool) *store.ModelFile {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		row, err := st.ModelFileByModelNode(modelID, nodeID)
		if err == nil && ok(row) {
			return row
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s: row = %+v err=%v", what, row, err)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func waitRun(t *testing.T, c *Controller, key string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for c.syncs.current(key) == nil {
		if time.Now().After(deadline) {
			t.Fatalf("no run holds %s", key)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// endedTermCopy is what a term leaves when it ends during an operator's copy
// at 2 KiB/s: the row syncing under the copy's id, with no run of any term.
// A real term starts the copy, and then ends.
func endedTermCopy(t *testing.T) (*store.Store, *store.Model, *store.Node, *store.Node, *store.ModelFile) {
	t.Helper()
	st, model, src, dst, _ := setupModelSyncController(t)
	first := &modelSyncHub{online: map[string]bool{"src": true, "dst": true}, called: make(chan struct{}), release: make(chan struct{})}
	ended := New(st, first, nil)
	stopEnded := runTerm(t, ended)
	if _, err := ended.Transfers().Sync(context.Background(), model.ID, dst.UUID, "src", 2); err != nil {
		t.Fatal(err)
	}
	select {
	case <-first.called:
	case <-time.After(5 * time.Second):
		t.Fatal("the operator's copy did not start")
	}
	left, err := st.ModelFileByModelNode(model.ID, dst.ID)
	if err != nil || left.State != proto.MFSyncing || left.TransferID == "" {
		t.Fatalf("operator copy row = %+v err=%v", left, err)
	}
	stopEnded()
	row, err := st.ModelFileByModelNode(model.ID, dst.ID)
	if err != nil || row.State != proto.MFSyncing || row.TransferID != left.TransferID {
		t.Fatalf("the ended term wrote an outcome: %+v err=%v", row, err)
	}
	return st, model, src, dst, row
}

func reportModelRow(t *testing.T, st *store.Store, dst *store.Node, key, transferID, state string, done int64) {
	t.Helper()
	if err := st.UpdateModelFileStatus(dst.ID, proto.ModelFileStatus{Key: key, State: state, TransferID: transferID, BytesTotal: 12, BytesDone: done, TransferBytesDone: done, Acquisition: proto.ModelAcquirePeer}); err != nil {
		t.Fatal(err)
	}
}

// GWKS-779: when a term ends, its controller cancels the copies in flight and
// records nothing, because an ended term must not write. An operator's copy
// belongs to no deployment, so no reconcile ever asked for it again: the row
// stayed syncing. The next term takes it over under the row's own id, from
// the recorded source at the recorded rate. Here no receiver of it is left on
// the target, so it copies again, and the target's report finishes it.
func TestTheNextTermTakesOverAnOperatorsPeerSyncTheEndedTermLeftSyncing(t *testing.T) {
	st, model, src, dst, left := endedTermCopy(t)
	hub := newReceivingHub("", "src", "dst")
	runTerm(t, New(st, hub, nil))
	req := hub.firstRequest(t)
	if req.TransferID != left.TransferID || req.SourceNodeUUID != src.UUID || req.RateLimitKBs != 2 {
		t.Fatalf("takeover request = %+v, want %s from src at 2 KiB/s", req, left.TransferID)
	}
	close(hub.release)
	waitForHubSync(t, hub.modelSyncHub)
	key := testModelFileKey(t, st, model.ID, dst.ID)
	reportModelRow(t, st, dst, key, left.TransferID, proto.MFPresent, 12)
	waitModelRow(t, st, model.ID, dst.ID, "completion", func(r *store.ModelFile) bool { return r.State == proto.MFPresent })
}

// Agents run a peer transfer on their own, so an ended term's copy can still
// be going: the target's receiver of it answers the next term's listen. The
// term adopts it rather than stopping it and keeps its counters, and the
// target's verdict on it lands.
func TestTheNextTermAdoptsAReceiverThatOutlivedTheEndedTerm(t *testing.T) {
	st, model, _, dst, left := endedTermCopy(t)
	key := testModelFileKey(t, st, model.ID, dst.ID)
	reportModelRow(t, st, dst, key, left.TransferID, proto.MFSyncing, 6)
	hub := newReceivingHub(left.TransferID, "src", "dst")
	c := New(st, hub, nil)
	runTerm(t, c)
	hub.firstRequest(t)
	waitRun(t, c, key)
	row, _ := st.ModelFileByModelNode(model.ID, dst.ID)
	if row.State != proto.MFSyncing || row.TransferID != left.TransferID || row.TransferredBytes != 6 || len(hub.stops()) != 0 {
		t.Fatalf("row = %+v stops = %v, want the receiver adopted with its counters and nothing stopped", row, hub.stops())
	}
	reportModelRow(t, st, dst, key, left.TransferID, proto.MFPresent, 12)
	waitModelRow(t, st, model.ID, dst.ID, "verdict", func(r *store.ModelFile) bool { return r.State == proto.MFPresent })
	if stops := hub.stops(); len(stops) != 0 {
		t.Fatalf("stops = %v", stops)
	}
}

// GWKS-779 on a real cluster: once the target has reported on the copy, the row holds
// the absolute path the agent resolved, and the agent refuses an absolute
// target path. The next term asks for the relative one, so it adopts the
// receiver instead of ending the copy with the agent's refusal.
func TestATakeoverAsksForTheRelativePathAfterTheTargetReportedItsAbsolutePath(t *testing.T) {
	st, model, _, dst, left := endedTermCopy(t)
	key := testModelFileKey(t, st, model.ID, dst.ID)
	rel := relModelPath(model)
	if err := st.UpdateModelFileStatus(dst.ID, proto.ModelFileStatus{Key: key, State: proto.MFSyncing, TransferID: left.TransferID, Path: "/var/lib/gpuworks/models/" + rel, BytesTotal: 12, BytesDone: 6, TransferBytesDone: 6, Acquisition: proto.ModelAcquirePeer}); err != nil {
		t.Fatal(err)
	}
	if row, _ := st.ModelFileByModelNode(model.ID, dst.ID); !filepath.IsAbs(row.Path) {
		t.Fatalf("the target's report did not record its absolute path: %+v", row)
	}
	hub := newReceivingHub(left.TransferID, "src", "dst")
	c := New(st, hub, nil)
	runTerm(t, c)
	if req := hub.firstRequest(t); req.TargetPath != rel {
		t.Fatalf("takeover target path = %q, want %q", req.TargetPath, rel)
	}
	waitRun(t, c, key)
	row, _ := st.ModelFileByModelNode(model.ID, dst.ID)
	if row.State != proto.MFSyncing || row.TransferID != left.TransferID || row.TransferErrorCode != "" {
		t.Fatalf("row = %+v, want the receiver adopted", row)
	}
	reportModelRow(t, st, dst, key, left.TransferID, proto.MFPresent, 12)
	waitModelRow(t, st, model.ID, dst.ID, "verdict", func(r *store.ModelFile) bool { return r.State == proto.MFPresent })
}

// An adopted receiver whose sender is gone receives nothing more. Its wait
// starts again while its bytes move. Once they have not moved for a whole
// wait, the receiver is stopped and the row can be retried with
// PEER_TRANSFER_INTERRUPTED.
func TestAnAdoptedModelReceiverThatStopsReceivingBecomesRetryable(t *testing.T) {
	previous := modelSyncConfirmationTimeout
	modelSyncConfirmationTimeout = 200 * time.Millisecond
	t.Cleanup(func() { modelSyncConfirmationTimeout = previous })
	st, model, _, dst, left := endedTermCopy(t)
	key := testModelFileKey(t, st, model.ID, dst.ID)
	hub := newReceivingHub(left.TransferID, "src", "dst")
	c := New(st, hub, nil)
	runTerm(t, c)
	hub.firstRequest(t)
	waitRun(t, c, key)
	// Still receiving for three waits.
	for done := int64(1); done <= 12; done++ {
		reportModelRow(t, st, dst, key, left.TransferID, proto.MFSyncing, done)
		time.Sleep(modelSyncConfirmationTimeout / 4)
		if row, _ := st.ModelFileByModelNode(model.ID, dst.ID); row.State != proto.MFSyncing {
			t.Fatalf("a receiver still receiving was ended after %d bytes: %+v", done, row)
		}
	}
	row := waitModelRow(t, st, model.ID, dst.ID, "stalled receiver", func(r *store.ModelFile) bool { return r.State != proto.MFSyncing })
	if row.State != proto.MFDownloadRequired || row.TransferErrorCode != messages.ErrorPeerTransferInterrupted {
		t.Fatalf("row = %+v, want download_required with %s", row, messages.ErrorPeerTransferInterrupted)
	}
	if stops := hub.stops(); len(stops) != 1 || stops[0] != left.TransferID {
		t.Fatalf("stops = %v, want the stalled receiver stopped", stops)
	}
}

// GWKS-779: a manual retry of a copy that an ended term left syncing used to
// return the row as it was, so the copy could not be retried at all. A start
// on that row takes it over.
func TestARetryOfAPeerSyncAnEndedTermLeftSyncingStartsItAgain(t *testing.T) {
	st, model, src, dst, _ := setupModelSyncController(t)
	if err := st.BeginModelSync(store.FileRef{ModelID: model.ID, NodeID: dst.ID}, src.ID, "ended-term", 12, 2); err != nil {
		t.Fatal(err)
	}
	hub := newReceivingHub("", "src", "dst")
	c := New(st, hub, nil)
	if _, err := c.Transfers().Sync(context.Background(), model.ID, dst.UUID, "", -1); err != nil {
		t.Fatal(err)
	}
	if req := hub.firstRequest(t); req.TransferID != "ended-term" || req.RateLimitKBs != 2 {
		t.Fatalf("retry request = %+v", req)
	}
	close(hub.release)
}

// A copy whose recorded source does not come back makes the row
// download_required with a code the operator can act on, a grace after this
// term first saw it waiting. An operator's retry does not wait.
func TestATakenOverPeerSyncWhoseSourceStaysAwayBecomesRetryable(t *testing.T) {
	previous := modelSyncTakeoverGrace
	modelSyncTakeoverGrace = 150 * time.Millisecond
	t.Cleanup(func() { modelSyncTakeoverGrace = previous })
	st, model, src, dst, _ := setupModelSyncController(t)
	if err := st.BeginModelSync(store.FileRef{ModelID: model.ID, NodeID: dst.ID}, src.ID, "ended-term", 12, 2); err != nil {
		t.Fatal(err)
	}
	hub := newReceivingHub("", "dst")
	runTerm(t, New(st, hub, nil))
	time.Sleep(modelSyncTakeoverGrace / 3)
	if row, _ := st.ModelFileByModelNode(model.ID, dst.ID); row.State != proto.MFSyncing {
		t.Fatalf("ended before the grace: %+v", row)
	}
	row := waitModelRow(t, st, model.ID, dst.ID, "source stayed away", func(r *store.ModelFile) bool { return r.State != proto.MFSyncing })
	if row.State != proto.MFDownloadRequired || row.TransferErrorCode != messages.ErrorPeerTransferInterrupted || row.TransferSourceNodeID != src.ID || row.LastRateLimit != 2 {
		t.Fatalf("row = %+v, want download_required with %s, the source and rate kept for a retry", row, messages.ErrorPeerTransferInterrupted)
	}
	if hub.requestCount() != 0 {
		t.Fatalf("copied %d times without a source", hub.requestCount())
	}

	// An operator's retry of a row whose source is away does not wait.
	if err := st.BeginModelSync(store.FileRef{ModelID: model.ID, NodeID: dst.ID}, src.ID, "ended-again", 12, 2); err != nil {
		t.Fatal(err)
	}
	c := New(st, newReceivingHub("", "dst"), nil)
	got, err := c.Transfers().Sync(context.Background(), model.ID, dst.UUID, "", -1)
	if err != nil || got.State != proto.MFDownloadRequired || got.TransferErrorCode != messages.ErrorPeerTransferInterrupted {
		t.Fatalf("retry = %+v err=%v", got, err)
	}
}

// A recorded source that reconnects within the grace resumes the copy: the
// node coming online starts a pass.
func TestATakenOverPeerSyncResumesWhenItsSourceReconnects(t *testing.T) {
	st, model, src, dst, _ := setupModelSyncController(t)
	if err := st.BeginModelSync(store.FileRef{ModelID: model.ID, NodeID: dst.ID}, src.ID, "ended-term", 12, 2); err != nil {
		t.Fatal(err)
	}
	hub := newReceivingHub("", "dst")
	runTerm(t, New(st, hub, nil))
	time.Sleep(100 * time.Millisecond)
	if hub.requestCount() != 0 {
		t.Fatal("copied before the source was back")
	}
	hub.setOnline("src")
	if err := st.SetNodeState("src", store.NodeStateOnline); err != nil {
		t.Fatal(err)
	}
	if req := hub.firstRequest(t); req.TransferID != "ended-term" {
		t.Fatalf("resume request = %+v", req)
	}
	close(hub.release)
}

// A pass works from a list read before it acts. A target verdict that landed
// in between wins: the pass neither reopens the row nor copies again.
func TestATakeoverFromAStaleListLeavesAVerdictAlone(t *testing.T) {
	st, model, src, dst, _ := setupModelSyncController(t)
	if err := st.BeginModelSync(store.FileRef{ModelID: model.ID, NodeID: dst.ID}, src.ID, "ended-term", 12, 2); err != nil {
		t.Fatal(err)
	}
	stale, _ := st.ModelFileByModelNode(model.ID, dst.ID)
	key := testModelFileKey(t, st, model.ID, dst.ID)
	reportModelRow(t, st, dst, key, "ended-term", proto.MFPresent, 12)
	hub := newReceivingHub("", "src", "dst")
	c := New(st, hub, nil)
	_, _ = c.takeOverPeerCopy(context.Background(), stale, false)
	row, _ := st.ModelFileByModelNode(model.ID, dst.ID)
	if row.State != proto.MFPresent || row.TransferID != "ended-term" || hub.requestCount() != 0 {
		t.Fatalf("row = %+v requests = %d, want the verdict kept", row, hub.requestCount())
	}
}

// A run of the current term is not taken over: its copy is alive.
func TestATakeoverPassLeavesTheTermsOwnCopyAlone(t *testing.T) {
	st, model, _, dst, dstMF := setupModelSyncController(t)
	hub := &modelSyncHub{online: map[string]bool{"src": true, "dst": true}, called: make(chan struct{}), release: make(chan struct{})}
	c := New(st, hub, nil)
	if !c.trySyncModelFromPeer(context.Background(), dst, model, dstMF) {
		t.Fatal("expected a copy")
	}
	<-hub.called
	before, _ := st.ModelFileByModelNode(model.ID, dst.ID)
	c.takeOverPeerCopies(context.Background())
	after, _ := st.ModelFileByModelNode(model.ID, dst.ID)
	hub.mu.Lock()
	stops := hub.stops
	hub.mu.Unlock()
	if hub.requestCount() != 1 || after.TransferID != before.TransferID || stops != 0 {
		t.Fatalf("a live copy was taken over: requests=%d stops=%d %s -> %s", hub.requestCount(), stops, before.TransferID, after.TransferID)
	}
	close(hub.release)
}

// An ended term writes nothing about its copies. It forgets its runs, so a
// confirmation timer it left cannot fail a copy that the next term resumed
// under the same id, and it starts no new run.
func TestAnEndedTermWritesNothingAboutItsCopies(t *testing.T) {
	st, model, _, dst, dstMF := setupModelSyncController(t)
	hub := &modelSyncHub{online: map[string]bool{"src": true, "dst": true}, called: make(chan struct{})}
	c := New(st, hub, nil)
	if !c.trySyncModelFromPeer(context.Background(), dst, model, dstMF) {
		t.Fatal("expected a copy")
	}
	waitForHubSync(t, hub)
	key := testModelFileKey(t, st, model.ID, dst.ID)
	run := c.syncs.current(key)
	if run == nil {
		t.Fatal("the confirmed copy released its run before the target reported")
	}
	c.cancelAllModelSyncs()
	if c.syncs.current(key) != nil {
		t.Fatal("an ended term kept its runs")
	}
	row, _ := st.ModelFileByModelNode(model.ID, dst.ID)
	c.expireModelSyncConfirmation(key, run, row, peerSource{node: &store.Node{UUID: "src"}}, dst, netplan.StoragePath{}, 0)
	if after, _ := st.ModelFileByModelNode(model.ID, dst.ID); after.State != proto.MFSyncing || after.TransferID != row.TransferID {
		t.Fatalf("the ended term's timer wrote an outcome: %+v", after)
	}

	ended, cancel := context.WithCancel(context.Background())
	cancel()
	requests := hub.requestCount()
	c.trySyncModelFromPeer(ended, dst, model, row)
	if hub.requestCount() != requests || c.syncs.current(key) != nil {
		t.Fatal("an ended term started a run")
	}
	// An operator's start does not carry the term's context.
	c.trySyncModelFromPeer(context.Background(), dst, model, row)
	if hub.requestCount() != requests || c.syncs.current(key) != nil {
		t.Fatal("an operator's start registered a run in a term that has ended")
	}
	// The next term starts empty, and runs again.
	c.syncs.reset()
	if !c.trySyncModelFromPeer(context.Background(), dst, model, row) || c.syncs.current(key) == nil {
		t.Fatal("the next term could not run the copy")
	}
}

// A takeover pass runs again only when a node that a row it left waits for
// comes back, and the routing tick decides that from memory: an event about
// any other node queues no pass and reads nothing for it.
func TestOnlyANodeATakeoverWaitsForQueuesAPassAtTheTick(t *testing.T) {
	st, model, src, dst, _ := setupModelSyncController(t)
	if err := st.BeginModelSync(store.FileRef{ModelID: model.ID, NodeID: dst.ID}, src.ID, "ended-term", 12, 2); err != nil {
		t.Fatal(err)
	}
	c := New(st, newReceivingHub("", "src"), nil)
	c.takeOverPeerCopies(context.Background())
	drainQueue(c)

	c.onEvent(bus.Event{Topic: "node", Key: "unrelated", Reason: "state:" + store.NodeStateOnline})
	if got := pendingKeys(c); len(got) != 0 {
		t.Fatalf("a node event queued %v before the routing tick", got)
	}
	c.flushEventRoutes()
	for _, key := range pendingKeys(c) {
		if key == peerCopiesKey {
			t.Fatal("an event about a node no copy waits for queued a takeover pass")
		}
	}

	// The node comes back in the same tick as a change that sends every
	// deployment a pass: the takeover pass is still queued.
	c.onEvent(bus.Event{Topic: "node", Key: dst.UUID, Reason: "state:" + store.NodeStateOnline})
	c.routes.noteAll()
	c.flushEventRoutes()
	queued := false
	for _, key := range pendingKeys(c) {
		queued = queued || key == peerCopiesKey
	}
	if !queued {
		t.Fatal("the target a copy waits for came back, and no takeover pass was queued")
	}
}
