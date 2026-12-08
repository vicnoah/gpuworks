//go:build linux && dqlite

package app

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"testing"
	"time"

	agentconn "gpuworks.ai/gpuworks/internal/agent/conn"
	"gpuworks.ai/gpuworks/internal/agent/gpu"
	"gpuworks.ai/gpuworks/internal/server/bus"
	"gpuworks.ai/gpuworks/internal/server/hub"
	"gpuworks.ai/gpuworks/internal/server/store"
	"gpuworks.ai/gpuworks/internal/testenv/memdb"
)

// The chain ADR 0096 changes, through the real components: an agent's own
// connection code dials a member that does not lead. That member's
// memberAgentRelay keeps the ctrl lane and attaches it to the leader over
// the mutual-TLS member route; its memberForward hands the data lane to the
// leader through proxyTo over the same route. Each member serves a hub of
// its own (over one store, as the members share one database), and its
// leader observation drops that hub's sessions when another member leads.
//
// What stands in for production: the leader each member observes is set by
// the test (forwardCluster.lead) instead of read from the database, and the
// store is SQLite opened once for both hubs rather than the replicated one.
func TestLeaderChangeThroughTheMemberRouteKeepsTheOpenInferenceStream(t *testing.T) {
	st, err := store.Open(memdb.DSN(t, fmt.Sprintf("member_retire_chain_%d", retireStoreSeq.Add(1))), bus.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	hubs := map[uint64]*hub.Hub{1: hub.New(st, slog.Default()), 2: hub.New(st, slog.Default())}
	c := newForwardClusterWith(t, func(m *forwardMember) {
		h := hubs[m.id]
		m.agentConnect = http.HandlerFunc(h.ServeWS)
		m.forward.sessions, m.forward.drop = h.SessionCount, h.DropSessions
		m.forward.agents = newMemberAgentRelay(m.forward, h)
	}, 1, 2)
	t.Cleanup(func() {
		for _, h := range hubs {
			h.StopSessions()
		}
	})
	c.lead(2)

	node, token, err := st.CreateNodePending("chain")
	if err != nil {
		t.Fatal(err)
	}
	set := agentconn.NewRetiringLanes(slog.Default())
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		for ctx.Err() == nil {
			// The agent's address is the member that does not lead.
			a := agentconn.New(agentconn.Credentials{ServerURL: c.members[1].public.URL, NodeUUID: node.UUID, NodeToken: token, DataLane: true}, nil, nil, gpu.NoAccelerator{}, slog.Default())
			a.SetRetiringLanes(set)
			_ = a.Run(ctx)
			select {
			case <-ctx.Done():
			case <-time.After(100 * time.Millisecond):
			}
		}
	}()
	t.Cleanup(func() { cancel(); <-done; set.Close() })
	waitAttached := func(id uint64) {
		t.Helper()
		deadline := time.Now().Add(15 * time.Second)
		for hubs[id].DataLaneState(node.UUID) != "attached" {
			if time.Now().After(deadline) {
				t.Fatalf("no data lane on member %d's hub (state %s)", id, hubs[id].DataLaneState(node.UUID))
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	waitAttached(2)
	if hubs[1].Online(node.UUID) {
		t.Fatal("the member that does not lead holds the agent's session")
	}

	engine, release := retireEngine(t)
	open := func(id uint64) (net.Conn, *bufio.Reader) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		conn, err := hubs[id].OpenTunnel(ctx, node.UUID, engine)
		if err != nil {
			t.Fatalf("tunnel through member %d: %v", id, err)
		}
		if _, err := io.WriteString(conn, "request\n"); err != nil {
			t.Fatal(err)
		}
		r := bufio.NewReader(conn)
		_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
		if line, err := r.ReadString('\n'); err != nil || line != "part1\n" {
			t.Fatalf("first part through member %d = %q, %v", id, line, err)
		}
		return conn, r
	}
	finish := func(conn net.Conn, r *bufio.Reader, what string) {
		t.Helper()
		_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
		if line, err := r.ReadString('\n'); err != nil || line != "part2\n" {
			t.Fatalf("%s: second part = %q, %v", what, line, err)
		}
		if _, err := r.ReadString('\n'); !errors.Is(err, io.EOF) {
			t.Fatalf("%s: end = %v, want EOF", what, err)
		}
		_ = conn.Close()
	}
	slow, slowIn := open(2)

	// The lead moves to the member the agent dials: member 2 drops its
	// sessions, the relay attaches the ctrl lane to member 1's hub with the
	// same session id, and the agent's next data lane is served there.
	c.lead(1)
	waitAttached(1)
	if n := hubs[1].CtrlDataPlaneStreamCount(node.UUID); n != 0 {
		t.Fatalf("the new leader carried %d data-plane streams on ctrl", n)
	}
	next, nextIn := open(1)

	close(release)
	finish(slow, slowIn, "the stream open across the leader change")
	finish(next, nextIn, "the request after the change")
	if hubs[2].Online(node.UUID) {
		t.Fatal("the former leader still holds the agent's session")
	}
}
