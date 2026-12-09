package conn

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/libp2p/go-yamux/v5"

	"gpuworks.ai/gpuworks/internal/proto"
)

// slowEngine is a local inference engine whose answer comes in two parts: the
// first at once, the second once release is closed. It stands for a streamed
// completion that is still running when the lane it rides retires.
type slowEngine struct {
	addr    string
	release chan struct{}
}

func newSlowEngine(t *testing.T) *slowEngine {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	e := &slowEngine{addr: ln.Addr().String(), release: make(chan struct{})}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				if _, err := bufio.NewReader(c).ReadString('\n'); err != nil {
					return
				}
				_, _ = io.WriteString(c, "part1\n")
				<-e.release
				_, _ = io.WriteString(c, "part2\n")
			}()
		}
	}()
	return e
}

// openOn opens a server-side stream of kind on a data lane, as the hub does.
func openOn(t *testing.T, lane *yamux.Session, hdr proto.StreamHeader) *yamux.Stream {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	stream, err := lane.OpenStream(ctx)
	if err != nil {
		t.Fatalf("open %s: %v", hdr.Kind, err)
	}
	line, _ := json.Marshal(hdr)
	if _, err := stream.Write(append(line, '\n')); err != nil {
		t.Fatalf("write %s header: %v", hdr.Kind, err)
	}
	return stream
}

// retireLane sends the lane.retire notice on lane, as the hub does first when
// it retires it. Like the hub it only half-closes the notice: the stream
// stays counted until the agent closes its end after acting on it, so the
// close at zero cannot overtake the notice.
func retireLane(t *testing.T, lane *yamux.Session) {
	t.Helper()
	_ = openOn(t, lane, proto.StreamHeader{Kind: proto.StreamLaneRetire}).CloseWrite()
	go closeAtZeroStreams(lane)
}

// closeAtZeroStreams closes a retired lane once its server end has no stream
// left, as the hub does (hub/lane_retire.go drainRetiredLane): the agent
// waits for that close rather than closing the lane itself.
func closeAtZeroStreams(lane *yamux.Session) {
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	for {
		if lane.NumStreams() == 0 {
			_ = lane.Close()
			return
		}
		select {
		case <-lane.CloseChan():
			return
		case <-ticker.C:
		}
	}
}

// startTunnel opens a tunnel to the engine on lane and reads its first part.
func startTunnel(t *testing.T, lane *yamux.Session, engine *slowEngine) (*yamux.Stream, *bufio.Reader) {
	t.Helper()
	tun := openOn(t, lane, proto.StreamHeader{Kind: proto.StreamTunnel, Dst: engine.addr})
	if _, err := io.WriteString(tun, "request\n"); err != nil {
		t.Fatal(err)
	}
	r := bufio.NewReader(tun)
	_ = tun.SetReadDeadline(time.Now().Add(5 * time.Second))
	if line, err := r.ReadString('\n'); err != nil || line != "part1\n" {
		t.Fatalf("tunnel first part = %q, %v", line, err)
	}
	return tun, r
}

// finishTunnel reads the tunnel's second part and its end.
func finishTunnel(t *testing.T, tun *yamux.Stream, r *bufio.Reader) {
	t.Helper()
	_ = tun.SetReadDeadline(time.Now().Add(5 * time.Second))
	if line, err := r.ReadString('\n'); err != nil || line != "part2\n" {
		t.Fatalf("tunnel second part = %q, %v", line, err)
	}
	if _, err := r.ReadString('\n'); !errors.Is(err, io.EOF) {
		t.Fatalf("tunnel end = %v, want EOF", err)
	}
	_ = tun.Close()
}

func (s *laneTestServer) currentData() *yamux.Session {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.dataSess
}

// waitServerLane waits for the server's end of a live data lane other than
// not and returns it. The agent can see its lane attached before the server
// has recorded its own end, so a test that drives the server's end waits for
// it here rather than reading it at once.
func waitServerLane(t *testing.T, s *laneTestServer, not *yamux.Session) *yamux.Session {
	t.Helper()
	var lane *yamux.Session
	waitFor(t, "the server's end of the data lane", func() bool {
		lane = s.currentData()
		return lane != nil && lane != not && !lane.IsClosed()
	})
	return lane
}

func runRetiring(t *testing.T, s *laneTestServer) (*Conn, *RetiringLanes, func() error) {
	t.Helper()
	set := NewRetiringLanes(slog.Default())
	t.Cleanup(set.Close)
	c, run := runAgainstWith(t, s, true, func(c *Conn) { c.SetRetiringLanes(set) })
	stop := sync.OnceValue(run)
	t.Cleanup(func() { _ = stop() })
	return c, set, stop
}

// An agent that opens its own data lane says it handles retirement; one that
// does not, does not.
func TestDataLaneRetire_CapabilityFollowsTheDataLane(t *testing.T) {
	for _, dataLane := range []bool{true, false} {
		s := &laneTestServer{sessionID: "sess-1"}
		_, stop := runAgainst(t, s, dataLane)
		waitFor(t, "the agent hello", func() bool { s.mu.Lock(); defer s.mu.Unlock(); return len(s.agentHellos) > 0 })
		s.mu.Lock()
		caps := s.agentHellos[0].Caps
		s.mu.Unlock()
		if got := slices.Contains(caps, proto.CapDataLaneRetire); got != dataLane {
			t.Errorf("data lane %v: hello declares %s = %v", dataLane, proto.CapDataLaneRetire, got)
		}
		_ = stop()
	}
	c := New(Credentials{NodeToken: "t", ConnectMode: "server_dial", DataLane: true}, nil, nil, capabilityProber{}, slog.Default())
	if c.wantsDataLane() {
		t.Fatal("a server_dial connection would declare that it redials its data lane")
	}
}

// The notice retires the lane it arrives on: the agent dials a replacement
// with the same session id soon after, the tunnel already open on the retired
// lane runs to its end, and the server closes the retired lane once nothing
// is left on it.
func TestDataLaneRetire_NoticeRedialsWhileTheTunnelFinishes(t *testing.T) {
	s := &laneTestServer{sessionID: "sess-1"}
	c, set, _ := runRetiring(t, s)
	waitDataLane(t, c, true)
	old := waitServerLane(t, s, nil)
	engine := newSlowEngine(t)
	tun, r := startTunnel(t, old, engine)

	sent := time.Now()
	retireLane(t, old)
	hellos := waitHellos(s, 2, 5*time.Second)
	if len(hellos) != 2 || hellos[1] != (proto.DataHello{NodeToken: "secret", SessionID: "sess-1"}) {
		t.Fatalf("data hellos after the notice = %+v, want a second one for sess-1", hellos)
	}
	if gap := s.helloTimestamps()[1].Sub(sent); gap > time.Second {
		t.Fatalf("redial came %v after the notice, want within the 0-250ms jitter", gap)
	}
	fresh := waitServerLane(t, s, old)
	waitDataLane(t, c, true)
	c.dataMu.Lock()
	current := c.dataSess
	c.dataMu.Unlock()
	if current == nil || current.IsClosed() || set.count() != 1 {
		t.Fatalf("after the notice: current lane %v, retiring lanes %d; want a new current lane and one retiring", current, set.count())
	}

	time.Sleep(100 * time.Millisecond) // several looks at the retiring lane
	if old.IsClosed() {
		t.Fatal("the retired lane closed under an open tunnel")
	}
	close(engine.release)
	finishTunnel(t, tun, r)
	waitFor(t, "the retired lane to close", old.IsClosed)
	waitFor(t, "the set to forget it", func() bool { return set.count() == 0 })
	if fresh.IsClosed() {
		t.Fatal("closing the retired lane closed the new one")
	}
}

// With no stream on it, a retired lane is closed by the server at its first
// look, and the agent's end ends with it.
func TestDataLaneRetire_EmptyLaneClosesAtOnce(t *testing.T) {
	s := &laneTestServer{sessionID: "sess-1"}
	c, _, _ := runRetiring(t, s)
	waitDataLane(t, c, true)
	old := waitServerLane(t, s, nil)
	retireLane(t, old)
	waitFor(t, "the empty retired lane to close", old.IsClosed)
	waitHellos(s, 2, 5*time.Second)
	waitServerLane(t, s, old)
}

// The telemetry streams on the retired lane close with it, and the next batch
// opens its stream on the new lane.
func TestDataLaneRetire_TelemetryMovesToTheNewLane(t *testing.T) {
	s := &laneTestServer{sessionID: "sess-1", caps: []string{proto.CapTelemetryStream}}
	c, _, _ := runRetiring(t, s)
	waitDataLane(t, c, true)
	old := waitServerLane(t, s, nil)
	send := c.handlerSend(t.Context())
	if err := send(proto.TLogs, logBatch("before")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the first batch", func() bool { return slices.Equal(s.logLines(), []string{"before"}) })

	retireLane(t, old)
	waitServerLane(t, s, old)
	waitDataLane(t, c, true)
	// The agent closed its stream on the retired lane; with the server's end
	// closed too nothing is left on it, so it closes.
	waitFor(t, "the retired lane to close", old.IsClosed)
	waitFor(t, "a batch on the new lane", func() bool {
		return send(proto.TLogs, logBatch("after")) == nil
	})
	waitFor(t, "the second batch", func() bool { return slices.Contains(s.logLines(), "after") })
	if live := c.tel.logs.live.Load(); live == nil || live.Session() == nil || live.Session().IsClosed() {
		t.Fatal("the log stream is not on a live lane")
	}
}

// A redial the cluster refuses while it settles on its leader (503, or
// stale_session from the new leader's wait) is retried every 200-400ms for
// about three seconds. Past that window a 503 is retried with the usual
// backoff, and a stale_session ends the ctrl connection: the leader still
// holds no session under its id (ADR 0110 decision 10.9).
func TestDataLaneRetire_RefusedRedialRetriesQuicklyThenBacksOff(t *testing.T) {
	for _, refusal := range []string{"503", proto.RejectStaleSession} {
		t.Run(refusal, func(t *testing.T) {
			s := &laneTestServer{sessionID: "sess-1"}
			c, _, stop := runRetiring(t, s)
			waitDataLane(t, c, true)
			old := waitServerLane(t, s, nil)
			s.mu.Lock()
			if refusal == "503" {
				s.dataStatus = 503
			} else {
				s.holdData = true
			}
			s.mu.Unlock()
			retireLane(t, old)
			// Quick retries: six hellos within 5s is more than the usual
			// backoff from 1s allows (about three), so the count proves the
			// quick window without timing each gap from above, which a
			// loaded machine or -race would stretch. Each gap still keeps
			// the 200ms floor of the quick retry.
			waitHellos(s, 6, 5*time.Second)
			times := s.helloTimestamps()
			if len(times) < 6 {
				t.Fatalf("%d redials within 5s of the notice, want at least 6 (the quick window)", len(times))
			}
			for i := 2; i < 6; i++ {
				if gap := times[i].Sub(times[i-1]); gap < 150*time.Millisecond {
					t.Fatalf("retry %d came %v after the previous, want at least about 200ms", i, gap)
				}
			}
			if refusal == proto.RejectStaleSession {
				// Past the window the ctrl connection ends by itself.
				waitFor(t, "the ctrl connection to end", c.ysess.IsClosed)
				if err := stop(); !errors.Is(err, errServerEndedSession) {
					t.Fatalf("Run ended with %v, want the server-ended session", err)
				}
				times = s.helloTimestamps()
				if last := times[len(times)-1].Sub(times[0]); last < retireFastRetryWindow-500*time.Millisecond {
					t.Fatalf("the ctrl connection ended %v into the quick window, want past its %v", last, retireFastRetryWindow)
				}
				return
			}
			// Past the window the usual backoff takes over.
			time.Sleep(4 * time.Second)
			times = s.helloTimestamps()
			n := len(times)
			if gap := times[n-1].Sub(times[n-2]); gap < 450*time.Millisecond {
				t.Fatalf("retries still %v apart after the quick window", gap)
			}
			s.mu.Lock()
			s.dataStatus, s.holdData = 0, false
			s.mu.Unlock()
			waitFor(t, "the lane once the cluster accepts it", func() bool {
				c.dataMu.Lock()
				defer c.dataMu.Unlock()
				return c.dataSess != nil && !c.dataSess.IsClosed()
			})
		})
	}
}

func TestRetireRetryableIsOnlyTheClusterSettling(t *testing.T) {
	cases := map[error]bool{
		&connectionFailure{cause: &RejectError{Reason: proto.RejectStaleSession}}:        true,
		&connectionFailure{cause: &dataLaneDialError{status: 503, err: errors.New("x")}}: true,
		&connectionFailure{cause: &RejectError{Reason: proto.RejectBadToken}}:            false,
		&connectionFailure{cause: &dataLaneDialError{status: 502, err: errors.New("x")}}: false,
		errors.New("connection refused"):                                                 false,
	}
	for err, want := range cases {
		if got := retireRetryable(err); got != want {
			t.Errorf("retireRetryable(%v) = %v, want %v", err, got, want)
		}
	}
}

// The agent reconnecting its ctrl connection retires the old connection's
// data lane instead of closing it: a tunnel on it outlives Run.
func TestDataLaneRetire_CtrlReconnectRetiresTheLane(t *testing.T) {
	s := &laneTestServer{sessionID: "sess-1"}
	c, set, stop := runRetiring(t, s)
	waitDataLane(t, c, true)
	old := waitServerLane(t, s, nil)
	engine := newSlowEngine(t)
	tun, r := startTunnel(t, old, engine)
	if err := stop(); err != nil {
		t.Fatalf("Run: %v", err)
	}
	c.dataMu.Lock()
	current := c.dataSess
	c.dataMu.Unlock()
	if current != nil || set.count() != 1 || old.IsClosed() {
		t.Fatalf("after Run: current %v, retiring %d, lane closed %v; want none current and the lane retiring", current, set.count(), old.IsClosed())
	}
	close(engine.release)
	finishTunnel(t, tun, r)
	waitFor(t, "the retired lane to close", old.IsClosed)
}

// A notice on a lane the agent already left (it reconnected by itself) only
// keeps that lane retiring: nothing is redialed for it.
func TestDataLaneRetire_NoticeOnALaneAlreadyLeft(t *testing.T) {
	s := &laneTestServer{sessionID: "sess-1"}
	c, set, stop := runRetiring(t, s)
	waitDataLane(t, c, true)
	old := waitServerLane(t, s, nil)
	engine := newSlowEngine(t)
	tun, r := startTunnel(t, old, engine)
	_ = stop()
	retireLane(t, old)
	time.Sleep(300 * time.Millisecond)
	if _, hellos := s.snapshot(); len(hellos) != 1 || set.count() != 1 || old.IsClosed() {
		t.Fatalf("hellos %d, retiring %d, closed %v; want no redial and the lane still retiring", len(hellos), set.count(), old.IsClosed())
	}
	close(engine.release)
	finishTunnel(t, tun, r)
	waitFor(t, "the retired lane to close", old.IsClosed)
}

// yamuxLane is one data lane over real go-yamux: the server end, and the
// agent end with a stream open on it so that it stays retiring.
func yamuxLane(t *testing.T) (server, agent *yamux.Session) {
	t.Helper()
	server, agent = idleYamuxLane(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	stream, err := agent.OpenStream(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := stream.Write([]byte("x")); err != nil {
		t.Fatal(err)
	}
	return server, agent
}

// idleYamuxLane is a data lane with no stream on the agent's end, which the
// server has not closed: what a server stream that never ended leaves.
func idleYamuxLane(t *testing.T) (server, agent *yamux.Session) {
	t.Helper()
	a, b := net.Pipe()
	agent, err := yamux.Client(a, laneYamuxConfig(proto.LaneData, io.Discard), nil)
	if err != nil {
		t.Fatal(err)
	}
	server, err = yamux.Server(b, laneYamuxConfig(proto.LaneData, io.Discard), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = agent.Close(); _ = server.Close() })
	go func() {
		for {
			stream, err := server.AcceptStream()
			if err != nil {
				return
			}
			go func() { _, _ = io.Copy(io.Discard, stream) }()
		}
	}()
	return server, agent
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.String()
}

// At most four lanes retire at once: a fifth closes the oldest, ending its
// streams, with a warning.
func TestRetiringLanes_FifthClosesTheOldest(t *testing.T) {
	var logs syncBuffer
	set := NewRetiringLanes(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(set.Close)
	var lanes []*yamux.Session
	for range maxRetiringLanes + 1 {
		_, agent := yamuxLane(t)
		lanes = append(lanes, agent)
		set.add(agent)
	}
	waitFor(t, "the oldest lane to close", lanes[0].IsClosed)
	for i, lane := range lanes[1:] {
		if lane.IsClosed() {
			t.Fatalf("lane %d closed; only the oldest should", i+1)
		}
	}
	if set.count() != maxRetiringLanes {
		t.Fatalf("retiring lanes = %d, want %d", set.count(), maxRetiringLanes)
	}
	if out := logs.String(); !strings.Contains(out, "level=WARN") || !strings.Contains(out, "closing the oldest") || !strings.Contains(out, "limit=4") {
		t.Fatalf("log = %q, want a warning about closing the oldest", out)
	}
	set.add(lanes[4]) // already retiring: nothing changes
	if set.count() != maxRetiringLanes || lanes[1].IsClosed() {
		t.Fatal("adding a lane already retiring evicted another")
	}
}

// At the cap, a lane with no stream on the agent's end goes before the
// oldest: its streams are over and only the server's close is missing, while
// the oldest may still carry a tunnel. Closing it is logged as the server not
// having closed it, the sign of a server stream that never ended (ADR 0096,
// decision 4).
func TestRetiringLanes_AtTheCapALaneWithNoStreamGoesFirst(t *testing.T) {
	var logs syncBuffer
	set := NewRetiringLanes(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(set.Close)
	var lanes []*yamux.Session
	for i := range maxRetiringLanes {
		var agent *yamux.Session
		if i == 1 {
			_, agent = idleYamuxLane(t)
		} else {
			_, agent = yamuxLane(t)
		}
		lanes = append(lanes, agent)
		set.add(agent)
	}
	_, fifth := yamuxLane(t)
	set.add(fifth)
	waitFor(t, "the lane with no stream to close", lanes[1].IsClosed)
	for _, i := range []int{0, 2, 3} {
		if lanes[i].IsClosed() {
			t.Fatalf("lane %d, which carries a stream, closed before the one with none", i)
		}
	}
	if out := logs.String(); !strings.Contains(out, "level=WARN") || !strings.Contains(out, "the server has not closed yet") || strings.Contains(out, "closing the oldest") {
		t.Fatalf("log = %q, want a warning that the server has not closed the lane yet", out)
	}

	// With every lane carrying a stream, the oldest goes, as before.
	_, sixth := yamuxLane(t)
	set.add(sixth)
	waitFor(t, "the oldest lane to close", lanes[0].IsClosed)
	if out := logs.String(); !strings.Contains(out, "closing the oldest") {
		t.Fatalf("log = %q, want the oldest closed with its streams", out)
	}
	if set.count() != maxRetiringLanes {
		t.Fatalf("retiring lanes = %d, want %d", set.count(), maxRetiringLanes)
	}
}

// A retiring lane the server closes leaves the set.
func TestRetiringLanes_PeerCloseForgetsTheLane(t *testing.T) {
	set := NewRetiringLanes(slog.Default())
	t.Cleanup(set.Close)
	server, agent := yamuxLane(t)
	set.add(agent)
	if set.count() != 1 {
		t.Fatalf("retiring lanes = %d, want 1", set.count())
	}
	_ = server.Close()
	waitFor(t, "the agent end to see the close", agent.IsClosed)
	waitFor(t, "the set to forget the lane", func() bool { return set.count() == 0 })
}

// The process stopping closes every retiring lane, streams or not, and any
// lane retired after it.
func TestRetiringLanes_CloseEndsThemAll(t *testing.T) {
	set := NewRetiringLanes(slog.Default())
	_, a := yamuxLane(t)
	_, b := yamuxLane(t)
	set.add(a)
	set.add(b)
	set.Close()
	if !a.IsClosed() || !b.IsClosed() || set.count() != 0 {
		t.Fatal("closing the set left a retiring lane open")
	}
	_, late := yamuxLane(t)
	set.add(late)
	if !late.IsClosed() {
		t.Fatal("a lane retired after the process stopped stayed open")
	}
}

// An agent set to behave as one from before ADR 0096 opens its data lane but
// does not declare the capability, and closes the lane with its ctrl
// connection: a tunnel on it ends with it.
func TestDataLaneRetire_OlderAgentClosesItsLane(t *testing.T) {
	s := &laneTestServer{sessionID: "sess-1"}
	set := NewRetiringLanes(slog.Default())
	t.Cleanup(set.Close)
	c, run := runAgainstWith(t, s, true, func(c *Conn) {
		c.creds.NoLaneRetire = true
		c.SetRetiringLanes(set)
	})
	stop := sync.OnceValue(run)
	t.Cleanup(func() { _ = stop() })
	waitDataLane(t, c, true)
	old := waitServerLane(t, s, nil)
	s.mu.Lock()
	caps := s.agentHellos[0].Caps
	s.mu.Unlock()
	if slices.Contains(caps, proto.CapDataLaneRetire) {
		t.Fatal("an agent set to behave as an older one declared datalane.retire")
	}
	engine := newSlowEngine(t)
	tun, _ := startTunnel(t, old, engine)
	_ = stop()
	waitFor(t, "the lane to close with the ctrl connection", old.IsClosed)
	if set.count() != 0 {
		t.Fatal("an older agent kept a retiring lane")
	}
	_ = tun.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := tun.Read(make([]byte, 8)); err == nil {
		t.Fatal("the tunnel outlived the closed lane")
	}
	close(engine.release)
}
