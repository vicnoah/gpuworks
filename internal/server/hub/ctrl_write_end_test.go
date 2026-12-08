package hub

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/libp2p/go-yamux/v5"
)

// An inference stream on the data lane survives a leader change that finds
// the old leader writing ctrl (GWKS-655). The relay in front of the agent
// moves to the new leader and tears down its end of the ctrl connection while
// the old leader is writing to it: the write fails first, and then the read
// loop sees the connection gone. A failed write used to close the session
// with Close, which closed the data lane under the open tunnel; it now ends
// the session as ctrl_write_failed, which retires the lane like every other
// end of the connection, so the tunnel runs to its end.
//
// A write that times out (the agent read nothing for 30 s) still closes the
// lane: the agent is in an unknown state, and the gateway retries a request
// that has no answer yet on another replica (ADR 0110 T1).
//
// Real WebSocket and go-yamux on both lanes; the stream is opened the way the
// /v1 gateway opens one (Hub.OpenTunnel). The failing write is the error
// go-yamux returns on a stream of a session whose connection closed
// (failingCtrlWrites), fed through the production writeCtrl.
//
//	go test ./internal/server/hub -count=1 -run '^TestATunnelOnTheLaneOutlivesALeaderChangeThatFailsACtrlWrite$'
func TestATunnelOnTheLaneOutlivesALeaderChangeThatFailsACtrlWrite(t *testing.T) {
	relayGone := fmt.Errorf("%w: connection closed: %w", yamux.ErrStreamReset, io.EOF)
	for _, tc := range []struct {
		name     string
		err      error
		declared bool
		survives bool
		reason   string
	}{
		{"declared, ctrl stream gone", relayGone, true, true, "ctrl_write_failed"},
		{"declared, ctrl write timed out", yamux.ErrTimeout, true, false, ""},
		{"not declared, ctrl stream gone", relayGone, false, false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newSessionEndFixture(t, tc.declared, lanesAttached)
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
			exchange := func(part string) error {
				if _, err := io.WriteString(engine, part+"\n"); err != nil {
					return fmt.Errorf("agent write: %w", err)
				}
				_ = client.SetReadDeadline(time.Now().Add(2 * time.Second))
				line, err := bufio.NewReader(client).ReadString('\n')
				if err != nil || line != part+"\n" {
					return fmt.Errorf("client read = %q, %v", line, err)
				}
				return nil
			}
			if err := exchange("first token"); err != nil {
				t.Fatal(err)
			}

			// The leader changes while the old leader writes ctrl: the write
			// fails, then the relay's end of the connection is gone.
			failCtrlWrite(t, old, tc.err)
			_ = f.ctrl.Close()
			select {
			case <-old.closed:
			case <-time.After(sessionEndWait):
				t.Fatal("the session did not end")
			}

			if !tc.survives {
				if !waitClosed(f.lane) {
					t.Fatal("the lane stayed open")
				}
				if exchange("after the end") == nil {
					t.Fatal("the tunnel carried bytes after its lane closed")
				}
				if n := f.agent.notices.Load(); n != 0 {
					t.Fatalf("a closed lane got %d lane.retire notices", n)
				}
				return
			}
			waitFor(t, sessionEndWait, func() bool { return f.agent.notices.Load() == 1 }, "the lane.retire notice")
			if lines := f.log.lines("data lane retiring"); len(lines) != 1 || !strings.Contains(lines[0], "reason="+tc.reason) {
				t.Fatalf("retirement lines = %q, want one for %s", lines, tc.reason)
			}
			for _, part := range []string{"second token", "third token"} {
				if err := exchange(part); err != nil {
					t.Fatalf("the tunnel broke after the leader change: %v", err)
				}
			}
			if _, err := io.WriteString(client, "client bytes\n"); err != nil {
				t.Fatalf("client write after the leader change: %v", err)
			}
			if line, err := bufio.NewReader(engine).ReadString('\n'); err != nil || line != "client bytes\n" {
				t.Fatalf("agent read after the leader change = %q, %v", line, err)
			}
			if f.lane.IsClosed() {
				t.Fatal("the retired lane closed under its open tunnel")
			}
			_ = engine.Close()
			_ = client.Close()
			waitFor(t, sessionEndWait, f.lane.IsClosed, "the retired lane to close once its tunnel ended")
		})
	}
}
