package hub

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/libp2p/go-yamux/v5"

	"gpuworks.ai/gpuworks/internal/proto"
)

type retireLog struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *retireLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *retireLog) lines(msg string) []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []string
	for _, line := range strings.Split(l.b.String(), "\n") {
		if strings.Contains(line, `msg="`+msg+`"`) {
			out = append(out, line)
		}
	}
	return out
}

// laneAgent is the agent's end of one data lane, over real go-yamux: it
// counts lane.retire notices (closing each as the agent does) and hands the
// other streams the server opens to the test.
type laneAgent struct {
	lane    *yamux.Session
	notices atomic.Int32
	// held, when set, receives each lane.retire notice instead of the agent
	// closing it: the test decides when the agent has acted on it.
	held    chan *yamux.Stream
	tunnels chan *yamux.Stream
	others  chan *yamux.Stream
}

func serveLaneAgent(lane *yamux.Session) *laneAgent {
	a := &laneAgent{lane: lane, tunnels: make(chan *yamux.Stream, 4), others: make(chan *yamux.Stream, 4)}
	go a.serve()
	return a
}

func (a *laneAgent) serve() {
	for {
		stream, err := a.lane.AcceptStream()
		if err != nil {
			return
		}
		hdr, err := readStreamHeader(stream)
		switch {
		case err != nil:
			_ = stream.Reset()
		case hdr.Kind == proto.StreamLaneRetire:
			a.notices.Add(1)
			if a.held != nil {
				a.held <- stream
				continue
			}
			_ = stream.Close()
		case hdr.Kind == proto.StreamTunnel:
			a.tunnels <- stream
		default:
			a.others <- stream
		}
	}
}

// openTelemetry opens a telemetry stream from the agent's end, as the agent
// does on its data lane.
func (a *laneAgent) openTelemetry(t *testing.T) *yamux.Stream {
	t.Helper()
	stream, err := a.lane.OpenStream(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	hdr, _ := json.Marshal(proto.StreamHeader{Kind: proto.StreamTelemetry, Ref: proto.TMetrics})
	if _, err := stream.Write(append(hdr, '\n')); err != nil {
		t.Fatal(err)
	}
	return stream
}

// refusedTelemetry opens a telemetry stream from the agent's end and reports
// whether the server reset it: the reset may land before the header write
// finishes (the write fails) or after it (the next read fails).
func (a *laneAgent) refusedTelemetry(t *testing.T) bool {
	t.Helper()
	stream, err := a.lane.OpenStream(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	hdr, _ := json.Marshal(proto.StreamHeader{Kind: proto.StreamTelemetry, Ref: proto.TMetrics})
	if _, err := stream.Write(append(hdr, '\n')); err != nil {
		return true
	}
	return readFails(stream)
}

// retireFixture is a session with one data lane, the agent serving its end,
// a tunnel, a log tail and a telemetry stream open on it.
type retireFixture struct {
	h       *Hub
	log     *retireLog
	sess    *Session
	lane    *yamux.Session // the server's end
	agent   *laneAgent
	tunnel  net.Conn
	agentTn *yamux.Stream
	tail    net.Conn
	agentLT *yamux.Stream
	tel     *yamux.Stream
}

// shortRetirePoll looks at retired lanes often, and gives the lane.retire
// notice and the answer to a liveness ping budgets a loaded test machine
// cannot run out of on a healthy lane, so a notice is never skipped and a
// retiring lane never closed because the scheduler was slow. The knobs are
// package-wide and the tests using them run in parallel, so they are set by
// the first test that asks and restored when the last one using them ends;
// a test restoring its own snapshot would hand the others the production
// budget while they still run.
func shortRetirePoll(t *testing.T) {
	t.Helper()
	retireKnobs.Lock()
	if retireKnobs.users == 0 {
		retireKnobs.poll = laneRetirePoll.Swap(int64(20 * time.Millisecond))
		retireKnobs.notice = laneRetireNoticeTimeout.Swap(int64(time.Minute))
		retireKnobs.ping = livenessPingTimeout.Swap(int64(time.Minute))
	}
	retireKnobs.users++
	retireKnobs.Unlock()
	t.Cleanup(func() {
		retireKnobs.Lock()
		defer retireKnobs.Unlock()
		retireKnobs.users--
		if retireKnobs.users == 0 {
			laneRetirePoll.Store(retireKnobs.poll)
			laneRetireNoticeTimeout.Store(retireKnobs.notice)
			livenessPingTimeout.Store(retireKnobs.ping)
		}
	})
}

var retireKnobs struct {
	sync.Mutex
	users              int
	poll, notice, ping int64
}

func newRetireFixture(t *testing.T, retires bool) *retireFixture {
	t.Helper()
	shortRetirePoll(t)
	f := &retireFixture{h: newTestHub(t), log: &retireLog{}}
	f.h.log = slog.New(slog.NewTextHandler(f.log, nil))
	uuid, _ := newTestNode(t, f.h.store)
	f.sess = f.newSession(t, uuid, "sess-a", retires)
	f.lane, f.agent = f.attachLane(t, f.sess)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var err error
	if f.tunnel, err = f.sess.openStream(ctx, proto.StreamHeader{Kind: proto.StreamTunnel, Dst: "127.0.0.1:1"}); err != nil {
		t.Fatal(err)
	}
	f.agentTn = <-f.agent.tunnels
	if _, err := io.WriteString(f.agentTn, "part1\n"); err != nil {
		t.Fatal(err)
	}
	if line, err := bufio.NewReader(f.tunnel).ReadString('\n'); err != nil || line != "part1\n" {
		t.Fatalf("tunnel first part = %q, %v", line, err)
	}
	if f.tail, err = f.sess.openStream(ctx, proto.StreamHeader{Kind: proto.StreamLogtail, Ref: "inst"}); err != nil {
		t.Fatal(err)
	}
	f.agentLT = <-f.agent.others
	f.tel = f.agent.openTelemetry(t)
	waitFor(t, 5*time.Second, func() bool { return f.openOnLane(f.lane) == 2 }, "the log tail and the telemetry stream to be recorded")
	return f
}

func (f *retireFixture) newSession(t *testing.T, uuid, id string, retires bool) *Session {
	t.Helper()
	ctrl, _ := yamuxPairData(t)
	pa, pb := net.Pipe()
	t.Cleanup(func() { _ = pa.Close(); _ = pb.Close() })
	go func() { _, _ = io.Copy(io.Discard, pb) }()
	s := newSession(f.h, ctrl, pa)
	s.NodeUUID, s.sessionID = uuid, id
	if retires {
		s.caps = []string{proto.CapDataLaneRetire}
	}
	return s
}

func (f *retireFixture) attachLane(t *testing.T, s *Session) (*yamux.Session, *laneAgent) {
	t.Helper()
	server, client := yamuxPairData(t)
	agent := serveLaneAgent(client)
	s.attachData(server)
	return server, agent
}

func (f *retireFixture) openOnLane(lane *yamux.Session) int {
	f.sess.dataMu.Lock()
	defer f.sess.dataMu.Unlock()
	if rec := f.sess.lanes[lane]; rec != nil {
		return len(rec.open)
	}
	return -1
}

// readFails reports whether a read on r ends with an error within a few
// seconds: the stream was reset (or closed under it).
func readFails(r io.Reader) bool {
	done := make(chan error, 1)
	go func() {
		_, err := r.Read(make([]byte, 64))
		done <- err
	}()
	select {
	case err := <-done:
		return err != nil
	case <-time.After(3 * time.Second):
		return false
	}
}

// expectRetired asserts what a retirement does to the lane: one notice, the
// log tail and the telemetry stream reset, a new agent stream refused, the
// tunnel still carrying bytes both ways, and the lane closed once the tunnel
// ends, with a start and an end line naming reason.
func (f *retireFixture) expectRetired(t *testing.T, reason string) {
	t.Helper()
	waitFor(t, 5*time.Second, func() bool { return f.agent.notices.Load() == 1 }, "the lane.retire notice")
	if !readFails(f.tail) || !readFails(f.agentLT) {
		t.Fatal("the log tail on the retired lane was not reset")
	}
	if !readFails(f.tel) {
		t.Fatal("the telemetry stream on the retired lane was not reset")
	}
	if !f.agent.refusedTelemetry(t) {
		t.Fatal("a stream the agent opened on the retired lane was not reset")
	}
	f.sess.dataMu.Lock()
	routed := f.sess.data == f.lane
	f.sess.dataMu.Unlock()
	if routed {
		t.Fatal("the retired lane is still the session's data lane")
	}
	time.Sleep(5 * time.Duration(laneRetirePoll.Load()))
	if f.lane.IsClosed() {
		t.Fatal("the retired lane closed under an open tunnel")
	}
	// The tunnel goes on: the engine's next part arrives, the client's
	// bytes reach the agent, and then both ends finish.
	if _, err := io.WriteString(f.agentTn, "part2\n"); err != nil {
		t.Fatalf("agent write on the kept tunnel: %v", err)
	}
	if line, err := bufio.NewReader(f.tunnel).ReadString('\n'); err != nil || line != "part2\n" {
		t.Fatalf("tunnel second part = %q, %v", line, err)
	}
	if _, err := io.WriteString(f.tunnel, "more\n"); err != nil {
		t.Fatalf("server write on the kept tunnel: %v", err)
	}
	if line, err := bufio.NewReader(f.agentTn).ReadString('\n'); err != nil || line != "more\n" {
		t.Fatalf("agent read on the kept tunnel = %q, %v", line, err)
	}
	_ = f.agentTn.Close()
	_ = f.tunnel.Close()
	if !waitClosed(f.lane) {
		waitFor(t, 5*time.Second, f.lane.IsClosed, "the retired lane to close after its last stream")
	}
	waitFor(t, 5*time.Second, func() bool { return len(f.log.lines("data lane retired")) == 1 }, "the end line")
	start, end := f.log.lines("data lane retiring"), f.log.lines("data lane retired")
	if len(start) != 1 || !strings.Contains(start[0], "reason="+reason) || !strings.Contains(start[0], "tunnel_streams=1") ||
		!strings.Contains(start[0], "node="+f.sess.NodeUUID) || !strings.Contains(start[0], "session_id=sess-a") {
		t.Fatalf("start lines = %q", start)
	}
	if !strings.Contains(end[0], "reason="+reason) || !strings.Contains(end[0], "duration=") {
		t.Fatalf("end lines = %q", end)
	}
}

// expectClosed asserts today's close: the lane goes at once, its tunnel with
// it, and the agent is told nothing.
func (f *retireFixture) expectClosed(t *testing.T) {
	t.Helper()
	if !waitClosed(f.lane) {
		t.Fatal("the lane of a session without the capability was not closed")
	}
	if !readFails(f.tunnel) {
		t.Fatal("the tunnel survived the closed lane")
	}
	if n := f.agent.notices.Load(); n != 0 {
		t.Fatalf("an agent without the capability got %d lane.retire notices", n)
	}
	if lines := f.log.lines("data lane retiring"); len(lines) != 0 {
		t.Fatalf("a closed lane logged retirement: %q", lines)
	}
}

func TestRetireWhenTheMemberStopsLeading(t *testing.T) {
	for _, retires := range []bool{true, false} {
		t.Run(map[bool]string{true: "declared", false: "not_declared"}[retires], func(t *testing.T) {
			f := newRetireFixture(t, retires)
			f.h.mu.Lock()
			f.h.sessions[f.sess.NodeUUID] = f.sess
			f.h.mu.Unlock()
			f.h.DropSessions()
			// The member observes the leader every 500ms and drops again
			// while a session remains: a lane is retired once.
			f.h.DropSessions()
			select {
			case <-f.sess.closed:
			case <-time.After(5 * time.Second):
				t.Fatal("the session itself was not closed")
			}
			if retires {
				f.expectRetired(t, retireLeaderChanged)
			} else {
				f.expectClosed(t)
			}
		})
	}
}

func TestRetireWhenANewSessionReplacesTheNodes(t *testing.T) {
	for _, tc := range []struct {
		name    string
		retires bool
		newID   string
	}{
		{"declared", true, "sess-b"},
		{"declared_same_id_through_a_relay", true, "sess-a"},
		{"not_declared", false, "sess-b"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRetireFixture(t, tc.retires)
			f.h.mu.Lock()
			f.h.sessions[f.sess.NodeUUID] = f.sess
			f.h.mu.Unlock()
			next := f.newSession(t, f.sess.NodeUUID, tc.newID, tc.retires)
			f.h.register(next)
			t.Cleanup(func() { next.End(endRevoked) })
			if f.h.session(f.sess.NodeUUID) != next {
				t.Fatal("the new session did not take the node")
			}
			if tc.retires {
				f.expectRetired(t, retireSessionReplaced)
			} else {
				f.expectClosed(t)
			}
			if got := next.DataLaneState(); got != "none" {
				t.Fatalf("the new session's data lane = %q, want none until its agent dials one", got)
			}
		})
	}
}

func TestRetireWhenANewLaneReplacesTheSessions(t *testing.T) {
	for _, retires := range []bool{true, false} {
		t.Run(map[bool]string{true: "declared", false: "not_declared"}[retires], func(t *testing.T) {
			f := newRetireFixture(t, retires)
			next, _ := f.attachLane(t, f.sess)
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			ysess, usedData, err := f.sess.dataLaneRoute(ctx, proto.StreamTunnel)
			if err != nil || !usedData || ysess != next {
				t.Fatalf("a new tunnel routes to the new lane: %v %v %v", ysess == next, usedData, err)
			}
			if retires {
				f.expectRetired(t, retireLaneReplaced)
			} else {
				f.expectClosed(t)
			}
			if next.IsClosed() || f.sess.DataLaneState() != "attached" {
				t.Fatal("retiring the old lane disturbed the new one")
			}
		})
	}
}

// A stream that opens on a lane while it retires is not left on it: a tunnel
// would be kept like any other, any other kind is reset and reported
// unavailable as a lane gone before the open.
func TestRetiredLaneRefusesANonTunnelStreamOpenedDuringTheRetirement(t *testing.T) {
	f := newRetireFixture(t, true)
	f.sess.dataMu.Lock()
	f.sess.data = nil
	f.sess.dataMu.Unlock()
	f.sess.retireLane(f.lane, retireLaneReplaced)
	conn, _, err := writeStreamHeader(context.Background(), f.lane, proto.StreamHeader{Kind: proto.StreamLogtail})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.sess.newLaneStream(conn, f.lane, proto.StreamLogtail); !errors.Is(err, ErrDataLaneUnavailable) {
		t.Fatalf("a log tail opened on a retired lane: %v", err)
	}
	tconn, _, err := writeStreamHeader(context.Background(), f.lane, proto.StreamHeader{Kind: proto.StreamTunnel})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.sess.newLaneStream(tconn, f.lane, proto.StreamTunnel); err != nil {
		t.Fatalf("a tunnel racing the retirement was refused: %v", err)
	}
}

// A session that did not declare the capability keeps today's behaviour for
// a lane that is no longer its data lane (between a replacement taking the
// pointer and closing the old lane): a stream opened on it is handed out and
// fails with the lane, rather than being refused as unavailable, and a stream
// the agent opens on it is not reset at accept. A session that declared it
// refuses both.
func TestALaneOffTheSessionIsRefusedOnlyForTheCapability(t *testing.T) {
	for _, retires := range []bool{false, true} {
		f := &retireFixture{h: newTestHub(t), log: &retireLog{}}
		uuid, _ := newTestNode(t, f.h.store)
		sess := f.newSession(t, uuid, "sess-a", retires)
		lane, _ := f.attachLane(t, sess)
		sess.dataMu.Lock()
		sess.data = nil // off routing, not yet closed
		sess.dataMu.Unlock()
		conn, _, err := writeStreamHeader(context.Background(), lane, proto.StreamHeader{Kind: proto.StreamLogtail})
		if err != nil {
			t.Fatal(err)
		}
		_, err = sess.newLaneStream(conn, lane, proto.StreamLogtail)
		if refused := err != nil; refused != retires {
			t.Fatalf("declared=%v: stream on a lane off the session refused=%v (%v)", retires, refused, err)
		}
		if got := sess.laneRetired(lane); got != retires {
			t.Fatalf("declared=%v: laneRetired = %v", retires, got)
		}
	}
}

// StopSessions closes a retired lane from the drain itself, whether or not
// the lane's connection is bound to the session work elsewhere (here it is
// a bare pipe, not a ServeWS WebSocket).
func TestStopSessionsClosesARetiredLaneWithAnOpenTunnel(t *testing.T) {
	f := newRetireFixture(t, true)
	f.h.mu.Lock()
	f.h.sessions[f.sess.NodeUUID] = f.sess
	f.h.mu.Unlock()
	f.h.DropSessions()
	waitFor(t, 5*time.Second, func() bool { return f.agent.notices.Load() == 1 }, "the lane.retire notice")
	if f.lane.IsClosed() {
		t.Fatal("the retired lane closed under its open tunnel before StopSessions")
	}
	stopped := make(chan struct{})
	go func() { f.h.StopSessions(); close(stopped) }()
	if !waitClosed(f.lane) {
		t.Fatal("StopSessions left the retired lane open")
	}
	select {
	case <-stopped:
	case <-time.After(10 * time.Second):
		t.Fatal("StopSessions did not return after closing the retired lane")
	}
}

// A data-stream RPC whose stream a retirement resets returns at once, though
// the lane stays up for its tunnels and no reply comes over ctrl: the lane
// replaced case, where the session itself does not close.
func TestCallOnDataStreamEndsWhenARetirementResetsItsStream(t *testing.T) {
	f := newRetireFixture(t, true)
	result := make(chan error, 1)
	opened := make(chan struct{})
	go func() {
		_, err := f.sess.CallOnDataStream(context.Background(), proto.StreamPeerRelaySend, proto.RPCImageSyncSend, nil, func(net.Conn) error {
			close(opened)
			return nil
		})
		result <- err
	}()
	<-opened
	<-f.agent.others // the agent accepted the RPC stream and will not answer
	f.attachLane(t, f.sess)
	select {
	case err := <-result:
		if !errors.Is(err, ErrDataLaneUnavailable) {
			t.Fatalf("call ended with %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the call kept waiting after the retirement reset its stream")
	}
	if f.lane.IsClosed() {
		t.Fatal("the retired lane closed while its tunnel was open")
	}
}

// The server keeps a retired lane open until the agent has closed its end of
// the lane.retire notice, even when nothing else is left on the lane: the
// agent learns the lane retired from the notice, and a lane closed before it
// reads it looks to the agent like one that ended (GWKS-664).
func TestRetiredLaneStaysOpenUntilTheAgentClosesTheNotice(t *testing.T) {
	shortRetirePoll(t)
	f := &retireFixture{h: newTestHub(t), log: &retireLog{}}
	uuid, _ := newTestNode(t, f.h.store)
	sess := f.newSession(t, uuid, "sess-a", true)
	server, client := yamuxPairData(t)
	agent := &laneAgent{lane: client, held: make(chan *yamux.Stream, 1), tunnels: make(chan *yamux.Stream, 4), others: make(chan *yamux.Stream, 4)}
	go agent.serve()
	sess.attachData(server)

	sess.End(retireLeaderChanged)
	var notice *yamux.Stream
	select {
	case notice = <-agent.held:
	case <-time.After(5 * time.Second):
		t.Fatal("the agent got no lane.retire notice")
	}
	// The server's end of the notice is done writing once the agent reads
	// EOF after the header.
	if _, err := notice.Read(make([]byte, 1)); err != io.EOF {
		t.Fatalf("notice read after the header = %v, want io.EOF", err)
	}
	// The notice is the only stream left on the lane, and the agent has not
	// closed its end: the server still counts it, so the lane is open.
	if server.IsClosed() || server.NumStreams() != 1 {
		t.Fatalf("with the notice still open at the agent: lane closed=%v, streams=%d; want open with the notice counted", server.IsClosed(), server.NumStreams())
	}
	_ = notice.Close()
	select {
	case <-server.CloseChan():
	case <-time.After(5 * time.Second):
		t.Fatal("the server did not close the lane once the agent closed the notice")
	}
}
