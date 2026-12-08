package hub

import "gpuworks.ai/gpuworks/internal/proto"

// BenchmarkDetailSink stores the per-request detail chunks of agent-origin
// benchmark runs (ADR 0118). Every call for a session runs in the order its
// reports arrived: Handle and RunEnded on the session's report worker, and
// NodeLeft from deregister, which runs only after the read loop drained that
// worker (ctrlLoop's drainReports, then serveSession's cleanup).
type BenchmarkDetailSink interface {
	// Handle receives a detail chunk once its status applied. It must do
	// only bounded I/O.
	Handle(nodeUUID string, status proto.BenchmarkStatus)
	// RunEnded runs once a terminal status of run runID applied: no more of
	// its chunks follow on this session, so the run's staged detail on this
	// member can be settled.
	RunEnded(nodeUUID string, runID uint)
	// NodeLeft runs once a session of the node ended because this member
	// stopped leading, after every report of the session was applied: none
	// of the node's chunks reach this member's staging any more.
	NodeLeft(nodeUUID string)
}

// SetBenchmarkDetailSink wires bounded gzip JSONL chunks from agent-origin
// benchmark runs into the server artifact store.
func (h *Hub) SetBenchmarkDetailSink(sink BenchmarkDetailSink) {
	h.onBenchmarkDetail = sink
}
