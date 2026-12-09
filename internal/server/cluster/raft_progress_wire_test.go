package cluster

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"
)

// Literal protocol bytes, independent of the production decoder: a SERVERS
// answer with schema 3 and eight words, version 1, node 11, follower, term 7,
// leader 12, commit 21, stored 22, applied 20.
var progressFixtureSuccess = []byte{
	8, 0, 0, 0, 3, 3, 0, 0,
	1, 0, 0, 0, 0, 0, 0, 0,
	11, 0, 0, 0, 0, 0, 0, 0,
	1, 0, 0, 0, 0, 0, 0, 0,
	7, 0, 0, 0, 0, 0, 0, 0,
	12, 0, 0, 0, 0, 0, 0, 0,
	21, 0, 0, 0, 0, 0, 0, 0,
	22, 0, 0, 0, 0, 0, 0, 0,
	20, 0, 0, 0, 0, 0, 0, 0,
}

// progressFixtureDial is one member's database port that checks the literal
// request (handshake, CLUSTER, format 3) and writes packet back, a byte at a
// time when fragment is set.
func progressFixtureDial(t *testing.T, packet []byte, fragment bool) (func(context.Context, string) (net.Conn, error), <-chan error) {
	t.Helper()
	client, server := net.Pipe()
	done := make(chan error, 1)
	t.Cleanup(func() { _ = client.Close(); _ = server.Close() })
	go func() {
		defer server.Close()
		request := make([]byte, 24)
		if _, err := io.ReadFull(server, request); err != nil {
			done <- err
			return
		}
		want := []byte{1, 0, 0, 0, 0, 0, 0, 0, 1, 0, 0, 0, 16, 0, 0, 0, 3, 0, 0, 0, 0, 0, 0, 0}
		if !bytes.Equal(request, want) {
			done <- errors.New("wire request differs from literal handshake/CLUSTER format 3")
			return
		}
		if fragment {
			for _, value := range packet {
				if _, err := server.Write([]byte{value}); err != nil {
					done <- err
					return
				}
			}
			done <- nil
			return
		}
		_, err := server.Write(packet)
		done <- err
	}()
	used := false
	return func(ctx context.Context, address string) (net.Conn, error) {
		if used || address != "node.example:9001" {
			t.Errorf("unexpected dial: used=%t address=%q", used, address)
		}
		used = true
		return client, nil
	}, done
}

func TestReadRaftProgressLiteralWire(t *testing.T) {
	for _, fragment := range []bool{false, true} {
		dial, done := progressFixtureDial(t, progressFixtureSuccess, fragment)
		got, err := ReadRaftProgress(t.Context(), "node.example:9001", 11, dial)
		if err != nil {
			t.Fatal(err)
		}
		want := RaftProgress{ID: 11, State: "follower", Term: 7, Leader: 12, Commit: 21, Stored: 22, Applied: 20}
		if got != want {
			t.Fatalf("progress = %+v, want %+v", got, want)
		}
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	// Every state the node can be in, and a node that knows no leader and
	// has applied nothing yet: a measured zero.
	for state, name := range []string{"unavailable", "follower", "candidate", "leader"} {
		packet := append([]byte(nil), progressFixtureSuccess...)
		packet[24] = byte(state)
		for _, at := range []int{40, 48, 56, 64} {
			packet[at] = 0
		}
		dial, done := progressFixtureDial(t, packet, false)
		got, err := ReadRaftProgress(t.Context(), "node.example:9001", 11, dial)
		if err != nil || got != (RaftProgress{ID: 11, State: name, Term: 7}) {
			t.Fatalf("state %d: progress = %+v err=%v", state, got, err)
		}
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
}

func TestReadRaftProgressRefusesWhatIsNotTheMembersOwnAnswer(t *testing.T) {
	change := func(at int, value byte) []byte {
		packet := append([]byte(nil), progressFixtureSuccess...)
		packet[at] = value
		return packet
	}
	header := func(words, kind, schema, extra byte) []byte {
		packet := append([]byte(nil), progressFixtureSuccess...)
		packet[0], packet[4], packet[5], packet[6] = words, kind, schema, extra
		return packet
	}
	cases := map[string]struct {
		packet []byte
		want   string
	}{
		"wrong version":            {change(8, 2), "unusable raft progress answer: version 2"},
		"another node":             {change(16, 13), "unusable raft progress answer: answered by node 13, not 11"},
		"unknown state":            {change(24, 4), "unusable raft progress answer: unknown state 4"},
		"applied beyond commit":    {change(64, 22), "unusable raft progress answer: applied 22 beyond its commit index 21"},
		"one word short":           {header(7, 3, 3, 0), "unusable raft progress answer: 56 bytes, want 64"},
		"one word more":            {append(header(9, 3, 3, 0), 0, 0, 0, 0, 0, 0, 0, 0), "unusable raft progress answer: 72 bytes, want 64"},
		"the proof's schema":       {header(8, 3, 2, 0), "unsupported raft progress response type 3 schema 2"},
		"an ordinary server list":  {header(8, 3, 1, 0), "unsupported raft progress response type 3 schema 1"},
		"nonzero extra":            {header(8, 3, 3, 1), "extra 1"},
		"empty body":               {header(0, 3, 3, 0), "outside its size bound"},
		"over the size bound":      {append([]byte{0x01, 0x20, 0, 0, 3, 3, 0, 0}, progressFixtureSuccess[8:]...), "outside its size bound"},
		"truncated body":           {progressFixtureSuccess[:40], "read raft progress body"},
		"failure trailing data":    {[]byte{3, 0, 0, 0, 0, 0, 0, 0, 22, 0, 0, 0, 0, 0, 0, 0, 'x', 0, 0, 0, 0, 0, 0, 0, 1, 0, 0, 0, 0, 0, 0, 0}, "failure has trailing data"},
		"failure without its text": {[]byte{1, 0, 0, 0, 0, 0, 0, 0, 22, 0, 0, 0, 0, 0, 0, 0}, ""},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			dial, done := progressFixtureDial(t, c.packet, false)
			got, err := ReadRaftProgress(t.Context(), "node.example:9001", 11, dial)
			if err == nil || got != (RaftProgress{}) {
				t.Fatalf("progress = %+v err=%v", got, err)
			}
			if !strings.Contains(err.Error(), c.want) {
				t.Fatalf("error = %v, want it to say %q", err, c.want)
			}
			var failure *NodeFailure
			if errors.As(err, &failure) {
				t.Fatalf("a malformed answer is not the node's failure: %v", err)
			}
			var unusable *RaftProgressUnusable
			if want := strings.HasPrefix(c.want, "unusable"); errors.As(err, &unusable) != want {
				t.Fatalf("error = %v, unusable answer = %t", err, want)
			}
			if fixtureErr := <-done; fixtureErr != nil && !errors.Is(fixtureErr, io.ErrClosedPipe) {
				t.Fatalf("fixture did not consume the literal request: %v", fixtureErr)
			}
		})
	}
}

// A node that predates the question answers with the failure for an unknown
// cluster format; the caller tells it from a network error with errors.As.
func TestReadRaftProgressReturnsTheNodesFailure(t *testing.T) {
	// What an unpatched gateway answers: DQLITE_PARSE (1005) and its text.
	packet := []byte{4, 0, 0, 0, 0, 0, 0, 0, 0xed, 0x03, 0, 0, 0, 0, 0, 0}
	packet = append(packet, []byte("unrecognized cluster format")...)
	for len(packet)%8 != 0 {
		packet = append(packet, 0)
	}
	packet[0] = byte((len(packet) - 8) / 8)
	dial, done := progressFixtureDial(t, packet, false)
	_, err := ReadRaftProgress(t.Context(), "node.example:9001", 11, dial)
	var failure *NodeFailure
	if !errors.As(err, &failure) || failure.Code != 1005 || failure.Message != "unrecognized cluster format" || failure.Question != "raft progress" {
		t.Fatalf("err = %v (%#v)", err, failure)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestReadRaftProgressNeedsTheMemberAndADialer(t *testing.T) {
	dial := func(context.Context, string) (net.Conn, error) {
		t.Fatal("dialed without a member id")
		return nil, nil
	}
	if _, err := ReadRaftProgress(t.Context(), "node.example:9001", 0, dial); err == nil {
		t.Fatal("asked without the id of the member")
	}
	if _, err := ReadRaftProgress(t.Context(), "node.example:9001", 11, nil); err == nil {
		t.Fatal("asked without a dialer")
	}
	refused := errors.New("connection refused")
	_, err := ReadRaftProgress(t.Context(), "node.example:9001", 11, func(context.Context, string) (net.Conn, error) { return nil, refused })
	if !errors.Is(err, refused) {
		t.Fatalf("err = %v", err)
	}
}

// A node that never answers holds the caller no longer than its context, and
// the connection is closed before the call returns.
func TestReadRaftProgressStopsAtItsDeadline(t *testing.T) {
	client, server := net.Pipe()
	t.Cleanup(func() { _ = client.Close(); _ = server.Close() })
	go func() { _, _ = io.Copy(io.Discard, server) }()
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	began := time.Now()
	got, err := ReadRaftProgress(ctx, "node.example:9001", 11, func(context.Context, string) (net.Conn, error) { return client, nil })
	if !errors.Is(err, context.DeadlineExceeded) || !reflect.DeepEqual(got, RaftProgress{}) {
		t.Fatalf("progress = %+v err=%v", got, err)
	}
	if elapsed := time.Since(began); elapsed > 2*time.Second {
		t.Fatalf("returned after %s", elapsed)
	}
	if _, err := client.Write([]byte{0}); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("connection left open: %v", err)
	}
}

// A caller that gives up cancels the question and gets its own error back.
func TestReadRaftProgressStopsWhenCancelled(t *testing.T) {
	client, server := net.Pipe()
	t.Cleanup(func() { _ = client.Close(); _ = server.Close() })
	read := make(chan struct{})
	go func() {
		request := make([]byte, 24)
		if _, err := io.ReadFull(server, request); err == nil {
			close(read)
		}
		_, _ = io.Copy(io.Discard, server)
	}()
	ctx, cancel := context.WithCancel(t.Context())
	go func() {
		select {
		case <-read:
			cancel()
		case <-t.Context().Done():
		}
	}()
	got, err := ReadRaftProgress(ctx, "node.example:9001", 11, func(context.Context, string) (net.Conn, error) { return client, nil })
	if !errors.Is(err, context.Canceled) || got != (RaftProgress{}) {
		t.Fatalf("progress = %+v err=%v", got, err)
	}
	if _, err := client.Write([]byte{0}); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("connection left open: %v", err)
	}
}

// timedOutConn is a connection whose deadline fires before its caller's
// context does, as net.Pipe's timer can when both are set to one instant.
type timedOutConn struct{ net.Conn }

func (c timedOutConn) Read([]byte) (int, error) { return 0, os.ErrDeadlineExceeded }

// A read that times out on the connection's deadline is the question running
// out of its time, even when the context's own timer has not fired yet: the
// connection's deadline is the context's.
//
//	go test ./internal/server/cluster -count=1 -run '^TestReadRaftProgressTakesTheConnectionDeadlineAsItsOwn$'
func TestReadRaftProgressTakesTheConnectionDeadlineAsItsOwn(t *testing.T) {
	client, server := net.Pipe()
	t.Cleanup(func() { _ = client.Close(); _ = server.Close() })
	go func() { _, _ = io.Copy(io.Discard, server) }()
	_, err := ReadRaftProgress(t.Context(), "node.example:9001", 11, func(context.Context, string) (net.Conn, error) { return timedOutConn{client}, nil })
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want the deadline", err)
	}
}
