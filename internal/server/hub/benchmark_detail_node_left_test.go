package hub

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/libp2p/go-yamux/v5"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// recordingDetailSink records every call in the order it arrives. Handle can
// be held to keep a report on the worker while the session ends.
type recordingDetailSink struct {
	mu     sync.Mutex
	events []string
	hold   chan struct{}
}

func (r *recordingDetailSink) record(event string) {
	r.mu.Lock()
	r.events = append(r.events, event)
	r.mu.Unlock()
}

func (r *recordingDetailSink) Handle(_ string, st proto.BenchmarkStatus) {
	if r.hold != nil {
		<-r.hold
	}
	r.record(fmt.Sprintf("handle:%d", st.DetailSeq))
}

func (r *recordingDetailSink) RunEnded(_ string, runID uint) {
	r.record(fmt.Sprintf("ended:%d", runID))
}

func (r *recordingDetailSink) NodeLeft(uuid string) { r.record("left:" + uuid) }

func (r *recordingDetailSink) calls() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.events...)
}

func (r *recordingDetailSink) count(prefix string) int {
	n := 0
	for _, event := range r.calls() {
		if len(event) >= len(prefix) && event[:len(prefix)] == prefix {
			n++
		}
	}
	return n
}

func waitForCalls(t *testing.T, sink *recordingDetailSink, prefix string, want int) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) && sink.count(prefix) < want {
		time.Sleep(10 * time.Millisecond)
	}
	if got := sink.count(prefix); got < want {
		t.Fatalf("%d %q calls, want %d; calls %v", got, prefix, want, sink.calls())
	}
}

// The detail sink is told a node left only when its session ended because
// this member stopped leading, and only after the session left the table:
// then none of the node's detail chunks reach this member any more (ADR 0118
// decision 5). A closed connection or a replacement keeps the staging, since
// the agent may resume on this member.
func TestBenchmarkDetailSinkLearnsOnlyOfLeadershipEnds(t *testing.T) {
	for _, tc := range []struct {
		name string
		end  func(h *Hub, srv *httptest.Server, token string, s *Session)
		want int
	}{
		{"leader_changed", func(h *Hub, _ *httptest.Server, _ string, _ *Session) { h.DropSessions() }, 1},
		{"session_closed", func(_ *Hub, _ *httptest.Server, _ string, s *Session) { s.End(retireSessionClosed) }, 0},
		{"session_replaced", func(_ *Hub, srv *httptest.Server, token string, _ *Session) { dialCtrlLane(t, srv, token) }, 0},
		{"revoked", func(h *Hub, _ *httptest.Server, _ string, s *Session) { h.Kick(s.NodeUUID) }, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newTestHub(t)
			sink := &recordingDetailSink{}
			h.SetBenchmarkDetailSink(sink)
			uuid, token := newTestNode(t, h.store)
			srv := httptest.NewServer(http.HandlerFunc(h.ServeWS))
			t.Cleanup(srv.Close)
			dialCtrlLane(t, srv, token)
			first := h.session(uuid)
			if first == nil {
				t.Fatal("no session registered")
			}
			tc.end(h, srv, token, first)
			if tc.want == 1 {
				waitForCalls(t, sink, "left:", 1)
			} else {
				// Give a wrong call time to show up.
				time.Sleep(200 * time.Millisecond)
			}
			got := sink.calls()
			if len(got) != tc.want || (tc.want == 1 && got[0] != "left:"+uuid) {
				t.Fatalf("calls %v, want %d departure of %s", got, tc.want, uuid)
			}
			if tc.want == 1 && h.session(uuid) == first {
				t.Fatal("NodeLeft ran while the session was still in the table")
			}
		})
	}
}

// sendBenchmarkStatus writes a status.benchmark envelope on the agent's ctrl
// stream.
func sendBenchmarkStatus(t *testing.T, enc *json.Encoder, st proto.BenchmarkStatus) {
	t.Helper()
	if err := enc.Encode(proto.Envelope{T: proto.TStatusBenchmark, D: mustJSON(t, st)}); err != nil {
		t.Fatalf("send status.benchmark: %v", err)
	}
}

// agentCtrl completes an agent's ctrl handshake, keeps reading what the
// server sends, and returns the encoder the agent reports on.
func agentCtrl(t *testing.T, srv *httptest.Server, token string) *json.Encoder {
	t.Helper()
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/api/v1/agent/connect?lane=ctrl"
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ws, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		t.Fatalf("dial ctrl: %v", err)
	}
	netConn := websocket.NetConn(context.Background(), ws, websocket.MessageBinary)
	ysess, err := yamux.Client(netConn, laneYamuxConfig(proto.LaneCtrl, io.Discard), nil)
	if err != nil {
		t.Fatalf("yamux: %v", err)
	}
	t.Cleanup(func() { _ = ysess.Close() })
	ctrl, err := ysess.OpenStream(context.Background())
	if err != nil {
		t.Fatalf("open ctrl: %v", err)
	}
	hdr, _ := json.Marshal(proto.StreamHeader{Kind: proto.StreamCtrl})
	_, _ = ctrl.Write(append(hdr, '\n'))
	enc := json.NewEncoder(ctrl)
	_ = enc.Encode(proto.Envelope{T: proto.THello, D: mustJSON(t, proto.Hello{ProtoMin: 1, ProtoMax: 1, NodeToken: token})})
	dec := json.NewDecoder(ctrl)
	readEnvelopeInto(t, dec, proto.TRegistered, nil)
	readEnvelopeInto(t, dec, proto.THello, nil)
	go func() {
		for {
			var env proto.Envelope
			if dec.Decode(&env) != nil {
				return
			}
		}
	}()
	return enc
}

// A detail chunk the worker still holds when the member stops leading is
// handed to the sink before NodeLeft: the session's reports drain before its
// cleanup deregisters it. A terminal status tells the sink the run ended,
// after the chunks before it.
func TestBenchmarkDetailSinkCallsFollowTheSessionsReports(t *testing.T) {
	h := newTestHub(t)
	uuid, token := newTestNode(t, h.store)
	run, err := h.store.InTenant(store.DefaultTenantID).CreateBenchmarkRun(&store.BenchmarkRun{Name: "order", LoadOrigin: uuid, KeepDetail: true}, store.BenchmarkConflictStart)
	if err != nil {
		t.Fatal(err)
	}
	sink := &recordingDetailSink{hold: make(chan struct{})}
	h.SetBenchmarkDetailSink(sink)
	srv := httptest.NewServer(http.HandlerFunc(h.ServeWS))
	t.Cleanup(srv.Close)
	enc := agentCtrl(t, srv, token)
	sendBenchmarkStatus(t, enc, proto.BenchmarkStatus{ID: run.ID, State: "running"})
	sendBenchmarkStatus(t, enc, proto.BenchmarkStatus{ID: run.ID, State: "running", PointIndex: 1, DetailSeq: 0, DetailChunk: []byte("first")})
	sendBenchmarkStatus(t, enc, proto.BenchmarkStatus{ID: run.ID, State: "running", PointIndex: 1, DetailSeq: 1, DetailChunk: []byte("last"), DetailFinal: true})
	sendBenchmarkStatus(t, enc, proto.BenchmarkStatus{ID: run.ID, State: "done"})
	// Let the read loop queue them while the worker is held in Handle.
	time.Sleep(200 * time.Millisecond)
	h.DropSessions()
	time.Sleep(100 * time.Millisecond)
	close(sink.hold)
	waitForCalls(t, sink, "left:", 1)
	want := []string{"handle:0", "handle:1", fmt.Sprintf("ended:%d", run.ID), "left:" + uuid}
	if got := sink.calls(); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("sink calls %v, want %v", got, want)
	}
}
