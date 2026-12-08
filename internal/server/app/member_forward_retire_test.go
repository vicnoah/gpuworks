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
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	agentconn "gpuworks.ai/gpuworks/internal/agent/conn"
	"gpuworks.ai/gpuworks/internal/agent/gpu"
	"gpuworks.ai/gpuworks/internal/server/bus"
	"gpuworks.ai/gpuworks/internal/server/hub"
	"gpuworks.ai/gpuworks/internal/server/store"
	"gpuworks.ai/gpuworks/internal/testenv/memdb"
)

var retireStoreSeq atomic.Int64

// retireEngine answers each request with a first part at once and a second
// once release closes: a streamed completion still running when the member
// stops leading.
func retireEngine(t *testing.T) (string, chan struct{}) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	release := make(chan struct{})
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				if _, err := bufio.NewReader(conn).ReadString('\n'); err != nil {
					return
				}
				_, _ = io.WriteString(conn, "part1\n")
				<-release
				_, _ = io.WriteString(conn, "part2\n")
			}()
		}
	}()
	return ln.Addr().String(), release
}

// A member that stops leading drops its agent sessions on every observation
// while any remain. Through the real memberForward and a real hub with real
// agents, one of each kind: the agent that declared datalane.retire keeps
// its open inference stream to the end, however many observations drop its
// sessions again; an older agent with a data lane but without the
// capability, and an agent without a data lane, have it cut, as before.
func TestMemberThatDoesNotLeadRetiresTheDataLanesOfAgentsThatDeclareIt(t *testing.T) {
	st, err := store.Open(memdb.DSN(t, fmt.Sprintf("member_retire_%d", retireStoreSeq.Add(1))), bus.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	h := hub.New(st, slog.Default())
	server := httptest.NewServer(http.HandlerFunc(h.ServeWS))
	t.Cleanup(func() { server.Close(); h.StopSessions() })
	type agent struct {
		uuid string
	}
	start := func(name string, dataLane, noRetire bool) agent {
		n, token, err := st.CreateNodePending(name)
		if err != nil {
			t.Fatal(err)
		}
		set := agentconn.NewRetiringLanes(slog.Default())
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() {
			defer close(done)
			for ctx.Err() == nil {
				c := agentconn.New(agentconn.Credentials{ServerURL: server.URL, NodeUUID: n.UUID, NodeToken: token, DataLane: dataLane, NoLaneRetire: noRetire}, nil, nil, gpu.NoAccelerator{}, slog.Default())
				c.SetRetiringLanes(set)
				_ = c.Run(ctx)
				select {
				case <-ctx.Done():
				case <-time.After(100 * time.Millisecond):
				}
			}
		}()
		t.Cleanup(func() { cancel(); <-done; set.Close() })
		return agent{uuid: n.UUID}
	}
	declared := start("declared", true, false)
	legacy := start("no-data-lane", false, false)
	older := start("data-lane-without-the-capability", true, true)
	deadline := time.Now().Add(10 * time.Second)
	for h.DataLaneState(declared.uuid) != "attached" || h.DataLaneState(older.uuid) != "attached" || !h.Online(legacy.uuid) {
		if time.Now().After(deadline) {
			t.Fatalf("agents not connected: declared %s, older %s, legacy online %v", h.DataLaneState(declared.uuid), h.DataLaneState(older.uuid), h.Online(legacy.uuid))
		}
		time.Sleep(20 * time.Millisecond)
	}

	engine, release := retireEngine(t)
	open := func(uuid string) (net.Conn, *bufio.Reader) {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		conn, err := h.OpenTunnel(ctx, uuid, engine)
		if err != nil {
			t.Fatalf("tunnel to %s: %v", uuid, err)
		}
		if _, err := io.WriteString(conn, "request\n"); err != nil {
			t.Fatal(err)
		}
		r := bufio.NewReader(conn)
		_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
		if line, err := r.ReadString('\n'); err != nil || line != "part1\n" {
			t.Fatalf("first part from %s = %q, %v", uuid, line, err)
		}
		return conn, r
	}
	kept, keptIn := open(declared.uuid)
	cut, cutIn := open(legacy.uuid)
	closed, closedIn := open(older.uuid)

	// Another member leads: each observation drops what this hub holds.
	forward := newMemberForward(nil, nil, func(context.Context) (uint64, error) { return 2, nil }, h.SessionCount, h.DropSessions)
	forward.observeLeaderOnce(context.Background())
	// A dropped session leaves the hub's table when its own loop ends, a
	// moment after DropSessions returns; each agent waits at least 100 ms
	// before dialling again, so every node is seen offline in between.
	for _, uuid := range []string{declared.uuid, legacy.uuid, older.uuid} {
		deadline := time.Now().Add(2 * time.Second)
		for h.Online(uuid) {
			if time.Now().After(deadline) {
				t.Fatalf("the member that does not lead kept the session of %s", uuid)
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	for range 3 {
		// The agents dial this member again (nothing sends them elsewhere
		// here), and the next observations drop them again.
		time.Sleep(300 * time.Millisecond)
		forward.observeLeaderOnce(context.Background())
	}

	_ = cut.SetReadDeadline(time.Now().Add(10 * time.Second))
	if line, err := cutIn.ReadString('\n'); err == nil {
		t.Fatalf("the stream of the agent without a data lane survived: %q", line)
	}
	_ = closed.SetReadDeadline(time.Now().Add(10 * time.Second))
	if line, err := closedIn.ReadString('\n'); err == nil {
		t.Fatalf("the stream of the agent with a data lane but without the capability survived: %q", line)
	}
	close(release)
	_ = kept.SetReadDeadline(time.Now().Add(10 * time.Second))
	if line, err := keptIn.ReadString('\n'); err != nil || line != "part2\n" {
		t.Fatalf("the stream of the agent that declared retirement: second part = %q, %v", line, err)
	}
	if _, err := keptIn.ReadString('\n'); !errors.Is(err, io.EOF) {
		t.Fatalf("the kept stream ended with %v, want EOF", err)
	}
	_ = kept.Close()
	_ = cut.Close()
	_ = closed.Close()
}
