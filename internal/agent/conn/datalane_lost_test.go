package conn

import (
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"testing"
	"time"

	"github.com/libp2p/go-yamux/v5"

	"gpuworks.ai/gpuworks/internal/agent/gpu"
	"gpuworks.ai/gpuworks/internal/proto"
)

// lanePair returns the agent's end of a data lane and the server's, over an
// in-memory pipe.
func lanePair(t *testing.T) (agent, server *yamux.Session) {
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
	return agent, server
}

func laneLostEnvelope(t *testing.T, body string) proto.Envelope {
	t.Helper()
	return proto.Envelope{T: proto.TDataLaneLost, D: json.RawMessage(body)}
}

// A data.lane_lost naming the current lane closes it, so the attempt serving
// it returns and a new lane is dialed; one naming another lane (replaced
// meanwhile), none, or a body that does not parse leaves the lane alone. The
// notice is the connection's own business: a connection without handlers
// acts on it too.
//
//	go test ./internal/agent/conn -count=1 -run '^TestDataLaneLostClosesOnlyTheLaneItNames$'
func TestDataLaneLostClosesOnlyTheLaneItNames(t *testing.T) {
	c := New(Credentials{NodeToken: "secret"}, nil, nil, gpu.NoAccelerator{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	lane, _ := lanePair(t)
	c.setDataSess(lane, "lane-1")

	for name, body := range map[string]string{
		"another lane":  `{"lane_id":"lane-0"}`,
		"no lane named": `{}`,
		"empty id":      `{"lane_id":""}`,
		"not json":      `"lane-1"`,
	} {
		c.handleInbound(laneLostEnvelope(t, body))
		if lane.IsClosed() {
			t.Fatalf("%s: the notice closed the current lane", name)
		}
	}

	c.handleInbound(laneLostEnvelope(t, `{"lane_id":"lane-1"}`))
	select {
	case <-lane.CloseChan():
	case <-time.After(5 * time.Second):
		t.Fatal("the notice naming the current lane did not close it")
	}
	c.dataMu.Lock()
	cur, id := c.dataSess, c.dataLaneID
	c.dataMu.Unlock()
	if cur != nil || id != "" {
		t.Fatalf("the closed lane is still current: %v %q", cur, id)
	}

	// A notice repeated after the lane was replaced does not close the new
	// one.
	next, _ := lanePair(t)
	c.setDataSess(next, "lane-2")
	c.handleInbound(laneLostEnvelope(t, `{"lane_id":"lane-1"}`))
	if next.IsClosed() {
		t.Fatal("a late notice for the replaced lane closed the new one")
	}
}

// A lane without an id (an older server's bare ack, or a lane the server
// dialed) is never closed by a notice: there is nothing to match it.
//
//	go test ./internal/agent/conn -count=1 -run '^TestDataLaneLostLeavesALaneWithoutAnID$'
func TestDataLaneLostLeavesALaneWithoutAnID(t *testing.T) {
	c := New(Credentials{NodeToken: "secret"}, nil, nil, gpu.NoAccelerator{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	lane, _ := lanePair(t)
	c.setDataSess(lane, "")
	c.handleInbound(laneLostEnvelope(t, `{"lane_id":""}`))
	c.handleInbound(laneLostEnvelope(t, `{"lane_id":"lane-1"}`))
	if lane.IsClosed() {
		t.Fatal("a notice closed a lane that has no id")
	}
}

// Over the real dial path: the agent keeps the id the server's ack gave its
// data lane, and a data.lane_lost naming it on the ctrl stream closes the
// agent's end, which the server's close never reached (the server here does
// not close its end, as on a cut path), and the agent dials a new lane at
// once, for the same session. An older server's bare ack leaves the lane
// without an id, and such a notice closes nothing.
//
//	go test ./internal/agent/conn -count=1 -run '^TestDataLaneLostRedialsOverTheRealDialPath$'
func TestDataLaneLostRedialsOverTheRealDialPath(t *testing.T) {
	s := &laneTestServer{sessionID: "sess-1"}
	c, stop := runAgainst(t, s, true)
	defer func() { _ = stop() }()
	first := waitServerLane(t, s, nil)
	waitFor(t, "the agent to hold the lane the ack named", func() bool {
		c.dataMu.Lock()
		defer c.dataMu.Unlock()
		return c.dataSess != nil && c.dataLaneID == "lane-1"
	})
	s.mu.Lock()
	write := s.ctrlWrite
	s.mu.Unlock()

	write(proto.TDataLaneLost, proto.DataLaneLost{LaneID: "lane-1"})
	second := waitServerLane(t, s, first)
	hellos := waitHellos(s, 2, 5*time.Second)
	if len(hellos) != 2 || hellos[1].SessionID != "sess-1" {
		t.Fatalf("data hellos = %+v, want a second one for the same session", hellos)
	}
	waitFor(t, "the agent to hold the new lane", func() bool {
		c.dataMu.Lock()
		defer c.dataMu.Unlock()
		return c.dataLaneID == "lane-2"
	})
	// The server did not close the first lane; the agent's close reached it.
	waitFor(t, "the agent to close its end of the dead lane", first.IsClosed)
	if second.IsClosed() {
		t.Fatal("the new lane closed")
	}
}

// An older server's ack has no body: the lane has no id and the agent works
// as before.
//
//	go test ./internal/agent/conn -count=1 -run '^TestDataLaneFromAnOlderServerHasNoID$'
func TestDataLaneFromAnOlderServerHasNoID(t *testing.T) {
	s := &laneTestServer{sessionID: "sess-1", bareAck: true}
	c, stop := runAgainst(t, s, true)
	defer func() { _ = stop() }()
	lane := waitServerLane(t, s, nil)
	waitFor(t, "the agent to hold the lane", func() bool {
		c.dataMu.Lock()
		defer c.dataMu.Unlock()
		return c.dataSess != nil
	})
	c.dataMu.Lock()
	id := c.dataLaneID
	c.dataMu.Unlock()
	if id != "" {
		t.Fatalf("a bare ack gave the lane id %q", id)
	}
	s.mu.Lock()
	write := s.ctrlWrite
	s.mu.Unlock()
	write(proto.TDataLaneLost, proto.DataLaneLost{LaneID: "lane-1"})
	time.Sleep(200 * time.Millisecond) // the notice is handled on the read loop
	if lane.IsClosed() {
		t.Fatal("a notice closed a lane without an id")
	}
}
