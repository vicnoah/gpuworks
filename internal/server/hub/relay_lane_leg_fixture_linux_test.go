//go:build linux

package hub

import (
	"context"
	"fmt"
	"io"
	"net"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/libp2p/go-yamux/v5"

	"gpuworks.ai/gpuworks/internal/proto"
)

// The forwarded lane of relay_lane_leg_netns_linux_test.go: three real TCP
// legs, the agent's reader stallable.

// stallableConn reads only while stalled is false, and while slow is true
// reads at most slowChunk bytes every slowEvery (a congested agent link). A
// read already waiting on the socket when the stall begins hands nothing on
// until the stall ends, so a stalled agent answers no frame that arrives
// after the stall, whenever its reader last asked for one.
type stallableConn struct {
	net.Conn
	stalled *atomic.Bool
	slow    *atomic.Bool
	got     *atomic.Int64 // bytes read
}

const (
	slowChunk = 256
	slowEvery = 100 * time.Millisecond
)

func (c stallableConn) Read(p []byte) (int, error) {
	for c.stalled.Load() {
		time.Sleep(10 * time.Millisecond)
	}
	if c.slow.Load() {
		time.Sleep(slowEvery)
		if len(p) > slowChunk {
			p = p[:slowChunk]
		}
	}
	n, err := c.Conn.Read(p)
	for c.stalled.Load() {
		time.Sleep(10 * time.Millisecond)
	}
	c.got.Add(int64(n))
	return n, err
}

// legLane is a forwarded current lane over three real legs.
type legLane struct {
	s        *Session
	lane     *yamux.Session
	activity *laneActivity
	fPort    int          // the leader's port F connects to: the leg the test cuts
	stalled  *atomic.Bool // the agent's reader
	slow     *atomic.Bool // the agent's reader, throttled
	got      *atomic.Int64
	notices  *atomic.Int32 // data.lane_lost notices sent on the session's ctrl
	agent    *yamux.Session
	push     func() // starts the leader pushing on one stream for as long as the lane is open
}

func listenTCP(t *testing.T) (net.Listener, int) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	return ln, ln.Addr().(*net.TCPAddr).Port
}

func acceptOne(t *testing.T, ln net.Listener) <-chan net.Conn {
	t.Helper()
	out := make(chan net.Conn, 1)
	go func() {
		c, err := ln.Accept()
		if err == nil {
			t.Cleanup(func() { _ = c.Close() })
			out <- c
		}
	}()
	return out
}

func dialTCP(t *testing.T, port int, control func(string, string, syscall.RawConn) error) net.Conn {
	t.Helper()
	c, err := (&net.Dialer{Control: control}).Dial("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

// smallBuffers gives a socket small kernel buffers, so a stalled reader shuts
// the window within a second instead of after megabytes.
func smallBuffers(_, _ string, raw syscall.RawConn) error {
	var setErr error
	if err := raw.Control(func(fd uintptr) {
		for _, opt := range []int{syscall.SO_RCVBUF, syscall.SO_SNDBUF} {
			if err := syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, opt, 4096); err != nil {
				setErr = err
			}
		}
	}); err != nil {
		return err
	}
	return setErr
}

func newLegLane(t *testing.T, clock *livenessClock) *legLane {
	t.Helper()
	return newLegLaneKeepAlive(t, clock, productionKeepAliveCount, false)
}

// newStalledLegLane is newLegLane whose agent's reader is stalled from the
// start (see newLegLaneKeepAlive).
func newStalledLegLane(t *testing.T, clock *livenessClock) *legLane {
	t.Helper()
	return newLegLaneKeepAlive(t, clock, productionKeepAliveCount, true)
}

// productionKeepAliveCount is the member route's keepalive probe count at
// the standard tier (cluster.ConfigureMemberRouteSocket: the peer liveness
// limit, 3 s, over a 1 s interval).
const productionKeepAliveCount = 3

// newLegLaneKeepAlive is newLegLane with count keepalive probes on the
// leader's end before the kernel aborts the connection. With stalled, the
// agent's reader is stalled before its yamux session starts, so the agent
// reads nothing until the test lets it: the only frame it sends on its own is
// its RTT ping, which then stays unanswered, and its keepalive joins that
// ping instead of sending another (go-yamux Session.Ping). Stalling it
// later lets it answer the leader's RTT ping first, and then its keepalive
// pings on its own within a test's hold.
func newLegLaneKeepAlive(t *testing.T, clock *livenessClock, count int, stalled bool) *legLane {
	t.Helper()
	h := newTestHub(t)
	if clock != nil {
		h.livenessTimer = clock.after
	}
	ctrl, _ := yamuxPairData(t)
	pa, pb := net.Pipe()
	t.Cleanup(func() { _ = pa.Close(); _ = pb.Close() })
	go func() { _, _ = io.Copy(io.Discard, pb) }()
	s := newSession(h, ctrl, pa)
	s.NodeUUID, s.sessionID = "node-770", "sess-770"
	notices := &atomic.Int32{}
	s.sendFn = func(typ string, _ uint64, _ any) error {
		if typ == proto.TDataLaneLost {
			notices.Add(1)
		}
		return nil
	}

	// The leader ↔ F leg, with the member route's keepalive on the
	// leader's end as production sets it at the standard tier
	// (cluster.ConfigureMemberRouteSocket: 1 s idle, 1 s interval, a count of
	// the peer liveness limit, 3 s): the kernel's own abort must not be what
	// closes a cut lane before the check does.
	leaderLn, fPort := listenTCP(t)
	leaderAccepted := acceptOne(t, leaderLn)
	fToLeader := dialTCP(t, fPort, smallBuffers)
	leaderEnd := (<-leaderAccepted).(*net.TCPConn)
	if err := leaderEnd.SetKeepAliveConfig(net.KeepAliveConfig{Enable: true, Idle: time.Second, Interval: time.Second, Count: count}); err != nil {
		t.Fatal(err)
	}
	// F ↔ the agent.
	fLn, agentPort := listenTCP(t)
	fAccepted := acceptOne(t, fLn)
	agentEnd := dialTCP(t, agentPort, smallBuffers)
	fToAgent := <-fAccepted
	// Small buffers on F's side towards the agent too, so that what is held
	// between the leader and a stalled agent stays well under the lane's
	// stream window: the leader's leg, not its yamux window, is what stops.
	if err := fToAgent.(*net.TCPConn).SetWriteBuffer(4096); err != nil {
		t.Fatal(err)
	}
	// F's relay.
	go func() { _, _ = io.Copy(fToAgent, fToLeader) }()
	go func() { _, _ = io.Copy(fToLeader, fToAgent) }()

	leg := tcpLegOf(leaderEnd)
	if leg == nil {
		t.Fatal("no reader for a TCP connection")
	}
	if _, ok := leg(); !ok {
		t.Fatal("TCP_INFO could not be read")
	}
	activity := &laneActivity{leg: leg}
	lane, err := yamux.Server(activityConn{Conn: leaderEnd, activity: activity}, laneYamuxConfig(proto.LaneData, io.Discard), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = lane.Close() })

	stall, slow, got := &atomic.Bool{}, &atomic.Bool{}, &atomic.Int64{}
	stall.Store(stalled)
	agent, err := yamux.Client(stallableConn{Conn: agentEnd, stalled: stall, slow: slow, got: got}, laneYamuxConfig(proto.LaneData, io.Discard), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = agent.Close() })
	t.Cleanup(func() { stall.Store(false); slow.Store(false) }) // runs first: a stalled reader never lets the agent close
	go func() {
		for {
			stream, err := agent.AcceptStream()
			if err != nil {
				return
			}
			go func() { _, _ = io.Copy(io.Discard, stream) }()
		}
	}()
	l := &legLane{s: s, lane: lane, activity: activity, fPort: fPort, stalled: stall, slow: slow, got: got, notices: notices, agent: agent}
	l.push = func() {
		stream, err := lane.OpenStream(context.Background())
		if err != nil {
			t.Error(err)
			return
		}
		go func() {
			chunk := make([]byte, 32<<10)
			for {
				if _, err := stream.Write(chunk); err != nil {
					return
				}
			}
		}()
	}
	return l
}

// settle waits, on a lane whose agent was stalled from the start
// (newStalledLegLane), until the one frame such an agent sends on its own,
// its RTT ping, has reached the leader: bytes the leader reads after it are
// the agent's answer to the test, not its start arriving late on a loaded
// machine. It waits 5 s at most: about 30 s after the lane is built the
// leader's unanswered RTT ping times out (laneConnWriteTimeout) and closes
// the lane, and the tests need the rest.
func (l *legLane) settle(t *testing.T) {
	t.Helper()
	if l.got.Load() != 0 {
		t.Fatal("the agent read before the test let it: it was not stalled from the start")
	}
	waitFor(t, 5*time.Second, func() bool { return l.activity.read.Load() >= 12 }, "the agent's RTT ping to reach the leader")
}

func (l *legLane) attach() {
	l.s.attachDataVia(l.lane, laneVia{memberRoute: true, id: "lane-770", activity: l.activity})
}
