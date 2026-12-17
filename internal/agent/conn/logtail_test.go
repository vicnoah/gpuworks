package conn

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"testing"
	"time"

	"github.com/libp2p/go-yamux/v5"

	"gpuworks.ai/gpuworks/internal/proto"
)

// endingLogs writes its lines and returns end, as the node's follower does
// when the follow ends by itself; with hold it waits for the server to hang up.
type endingLogs struct {
	streamTestHandlers
	lines []string
	end   error
	hold  bool
}

func (h *endingLogs) StreamLogs(ctx context.Context, _ string, _ bool, w io.Writer) error {
	for _, line := range h.lines {
		if _, err := io.WriteString(w, line+"\n"); err != nil {
			return err
		}
	}
	if h.hold {
		<-ctx.Done()
	}
	return h.end
}

// openLogtail runs one logtail stream against c and returns what the server
// reads from it. leave hangs the server up right after the lines arrive.
func openLogtail(t *testing.T, c *Conn, leave bool, want int) string {
	t.Helper()
	clientConn, serverConn := net.Pipe()
	client, err := yamux.Client(clientConn, yamux.DefaultConfig(), nil)
	if err != nil {
		t.Fatal(err)
	}
	server, err := yamux.Server(serverConn, yamux.DefaultConfig(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	defer server.Close()
	done := make(chan struct{})
	go func() {
		defer close(done)
		if accepted, err := server.AcceptStream(); err == nil {
			c.handleStream(context.Background(), accepted)
		}
	}()
	stream, err := client.OpenStream(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	header, _ := json.Marshal(proto.StreamHeader{Kind: proto.StreamLogtail, Ref: "inst-1"})
	if _, err := stream.Write(append(header, '\n')); err != nil {
		t.Fatal(err)
	}
	_ = stream.SetReadDeadline(time.Now().Add(2 * time.Second))
	var got []byte
	if leave {
		got = make([]byte, want)
		if _, err := io.ReadFull(stream, got); err != nil {
			t.Fatal(err)
		}
		_ = stream.Close()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("logtail handler did not finish after the server left")
		}
		rest, _ := io.ReadAll(stream)
		return string(got) + string(rest)
	}
	got, err = io.ReadAll(stream)
	if err != nil {
		t.Fatal(err)
	}
	_ = stream.Close()
	<-done
	return string(got)
}

func connWithCaps(h Handlers, caps ...string) *Conn {
	c := &Conn{handlers: h, log: slog.Default()}
	c.tel.serverCaps.Store(&caps)
	return c
}

// A server that reads end frames gets the lines escaped and the reason the
// follow ended as the last line.
func TestLogtailEndsWithTheReasonOnAServerThatReadsIt(t *testing.T) {
	end := &proto.LogtailEnd{Code: proto.ErrorLogFollowBroken, Runtime: "docker", Restarts: 3}
	h := &endingLogs{lines: []string{"plain", "\x1e{\"code\":\"LOG_FOLLOW_CONTAINER_STOPPED\"}"}, end: end}
	got := openLogtail(t, connWithCaps(h, proto.CapLogtailEnd), false, 0)
	want := "plain\n\x1e\x1e{\"code\":\"LOG_FOLLOW_CONTAINER_STOPPED\"}\n\x1e{\"code\":\"LOG_FOLLOW_BROKEN\",\"runtime\":\"docker\",\"restarts\":3}\n"
	if got != want {
		t.Fatalf("stream = %q, want %q", got, want)
	}
}

// An older server gets the lines as they are and no frame.
func TestLogtailToAnOlderServerHasNoFrame(t *testing.T) {
	h := &endingLogs{lines: []string{"plain", "\x1eshaped"}, end: &proto.LogtailEnd{Code: proto.ErrorLogFollowContainerStopped}}
	if got := openLogtail(t, connWithCaps(h), false, 0); got != "plain\n\x1eshaped\n" {
		t.Fatalf("stream = %q", got)
	}
}

// A follow the server ended, or one that ended for no stated reason, gets no
// frame: the server knows why it left, and has no reason to read otherwise.
func TestLogtailWritesNoFrameWithoutAReason(t *testing.T) {
	h := &endingLogs{lines: []string{"a"}, end: &proto.LogtailEnd{Code: proto.ErrorLogFollowContainerStopped}, hold: true}
	if got := openLogtail(t, connWithCaps(h, proto.CapLogtailEnd), true, 2); got != "a\n" {
		t.Fatalf("after the server left: %q", got)
	}
	for _, end := range []error{nil, io.ErrUnexpectedEOF} {
		h := &endingLogs{lines: []string{"a"}, end: end}
		if got := openLogtail(t, connWithCaps(h, proto.CapLogtailEnd), false, 0); got != "a\n" {
			t.Fatalf("end %v: %q", end, got)
		}
	}
}
