package hub

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"testing"
	"time"

	"github.com/libp2p/go-yamux/v5"
)

// A revoked end (Kick: a new node token, the node deleted or gone from its
// cluster) closes every data lane retiring for the node, the tunnels on them
// with them, whichever of the node's sessions retired the lane, and with no
// session of the node in the table at all (ADR 0110 decisions 2 and 7). Any
// other end leaves a retiring lane to run its tunnels out. Real WebSocket and
// go-yamux on both lanes; the tunnel is opened as the /v1 gateway opens one.
//
//	go test ./internal/server/hub -count=1 -run '^TestRevokedClosesEveryRetiringLaneOfTheNode$'
func TestRevokedClosesEveryRetiringLaneOfTheNode(t *testing.T) {
	for _, tc := range []struct {
		name string
		// retire ends the session holding the lane, which retires it.
		retire func(t *testing.T, f *sessionEndFixture, old *Session)
		// then is what happens to the node afterwards.
		then   func(t *testing.T, f *sessionEndFixture)
		closes bool
	}{
		{
			name:   "an earlier session's retiring lane, then the token is renewed",
			retire: endReplaced.end,
			then:   func(_ *testing.T, f *sessionEndFixture) { f.h.Kick(f.uuid) },
			closes: true,
		},
		{
			name:   "a retiring lane with no session in the table, then the node is deleted",
			retire: endAgentGone.end,
			then: func(t *testing.T, f *sessionEndFixture) {
				waitFor(t, sessionEndWait, func() bool { return f.h.session(f.uuid) == nil }, "the session to leave the table")
				node, err := f.h.store.NodeByUUID(f.uuid)
				if err != nil {
					t.Fatal(err)
				}
				if err := f.h.store.DeleteNode(f.uuid); err != nil {
					t.Fatal(err)
				}
				// As the subscriber that forgets deleted nodes does, by the
				// id the deletion announces (app/node_forget.go).
				f.h.KickNodes([]uint{node.ID + 1000, node.ID})
			},
			closes: true,
		},
		{
			name:   "an earlier session's retiring lane, then the node is deleted",
			retire: endReplaced.end,
			then: func(t *testing.T, f *sessionEndFixture) {
				live := f.h.session(f.uuid)
				if live == nil {
					t.Fatal("no live session to kick")
				}
				f.h.KickNodes([]uint{live.nodeID})
				waitFor(t, sessionEndWait, func() bool { return live.endedFor() == endRevoked }, "the live session to end as revoked")
			},
			closes: true,
		},
		{
			name:   "an earlier session's retiring lane, then the member stops leading",
			retire: endReplaced.end,
			then:   func(_ *testing.T, f *sessionEndFixture) { f.h.DropSessions() },
			closes: false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newSessionEndFixture(t, true, lanesAttached)
			old := f.h.session(f.uuid)
			ctx, cancel := context.WithTimeout(context.Background(), sessionEndWait)
			defer cancel()
			client, err := f.h.OpenTunnel(ctx, f.uuid, "127.0.0.1:30000")
			if err != nil {
				t.Fatalf("open the tunnel: %v", err)
			}
			defer client.Close()
			var engine *yamux.Stream
			select {
			case engine = <-f.agent.tunnels:
			case <-time.After(sessionEndWait):
				t.Fatal("the tunnel did not reach the agent")
			}
			reader := bufio.NewReader(client)
			exchange := func(part string) error {
				if _, err := io.WriteString(engine, part+"\n"); err != nil {
					return fmt.Errorf("agent write: %w", err)
				}
				_ = client.SetReadDeadline(time.Now().Add(2 * time.Second))
				line, err := reader.ReadString('\n')
				if err != nil || line != part+"\n" {
					return fmt.Errorf("client read = %q, %v", line, err)
				}
				return nil
			}

			tc.retire(t, f, old)
			waitFor(t, sessionEndWait, func() bool { return f.agent.notices.Load() == 1 }, "the lane.retire notice")
			waitFor(t, sessionEndWait, func() bool { return f.h.retiring.count(f.uuid) == 1 }, "the hub to index the retiring lane")
			if err := exchange("before"); err != nil {
				t.Fatalf("the retiring lane's tunnel: %v", err)
			}

			tc.then(t, f)

			if !tc.closes {
				if err := exchange("after"); err != nil {
					t.Fatalf("the retiring lane's tunnel broke: %v", err)
				}
				if f.lane.IsClosed() {
					t.Fatal("the retiring lane closed under its open tunnel")
				}
				_ = engine.Close()
				_ = client.Close()
			} else {
				waitFor(t, sessionEndWait, f.lane.IsClosed, "the retiring lane to close")
				if exchange("after") == nil {
					t.Fatal("the tunnel carried bytes after its node was revoked")
				}
				if !readFails(engine) {
					t.Fatal("the agent's end of the tunnel survived the revoked lane")
				}
			}
			// The index forgets the lane once its retirement returned.
			waitFor(t, sessionEndWait, f.lane.IsClosed, "the retiring lane to close")
			waitFor(t, sessionEndWait, func() bool {
				f.h.retiring.mu.Lock()
				defer f.h.retiring.mu.Unlock()
				_, kept := f.h.retiring.byNode[f.uuid]
				return !kept
			}, "the hub to forget the node's retiring lanes")
		})
	}
}

// The index holds a lane while its retirement runs and nothing of the node
// after it returned, by itself or at StopSessions.
//
//	go test ./internal/server/hub -count=1 -run '^TestRetiringLanesLeaveNoMemory$'
func TestRetiringLanesLeaveNoMemory(t *testing.T) {
	var r retiringLanes
	a, _ := yamuxPairData(t)
	b, _ := yamuxPairData(t)
	r.add("n1", 1, a)
	r.add("n1", 1, b)
	r.add("n2", 2, a)
	if got := r.count("n1"); got != 2 {
		t.Fatalf("n1 retiring = %d, want 2", got)
	}
	if got := r.nodesOf(map[uint]bool{1: true, 3: true}); len(got) != 1 || got[0] != "n1" {
		t.Fatalf("nodes of ids 1 and 3 = %v, want n1", got)
	}
	r.remove("n1", 1, a)
	r.remove("n1", 1, b)
	r.remove("n1", 1, b) // twice is harmless
	r.remove("n2", 2, a)
	if len(r.byNode) != 0 || len(r.ids) != 0 {
		t.Fatalf("the index kept %d nodes and %d ids after their lanes left", len(r.byNode), len(r.ids))
	}
	r.closeNode("n3") // a node with nothing retiring
	c, _ := yamuxPairData(t)
	r.add("n4", 4, c)
	r.closeNode("n4")
	if !waitClosed(c) {
		t.Fatal("closeNode left the node's lane open")
	}
}
