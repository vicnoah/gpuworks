package hub

import (
	"context"
	"errors"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/libp2p/go-yamux/v5"
)

// jamConn stops sending once jammed: a write blocks until the connection is
// closed, as a socket's does once the peer stops acknowledging and the send
// buffer is full.
type jamConn struct {
	net.Conn
	jammed atomic.Bool
	once   sync.Once
	closed chan struct{}
}

func (c *jamConn) Write(p []byte) (int, error) {
	if c.jammed.Load() {
		<-c.closed
		return 0, net.ErrClosed
	}
	return c.Conn.Write(p)
}

func (c *jamConn) Close() error {
	c.once.Do(func() { close(c.closed) })
	return c.Conn.Close()
}

// End is not held by a connection that no longer carries. With the yamux
// send queue full behind a write that never completes, closing the ctrl
// stream on its own waits for a slot in the queue without limit (go-yamux
// puts no deadline on a stream's FIN); End closes the yamux session first,
// which ends its streams with it.
//
//	go test ./internal/server/hub -count=1 -run '^TestEndIsNotHeldByAFullSendQueue$'
func TestEndIsNotHeldByAFullSendQueue(t *testing.T) {
	h := newTestHub(t)
	near, far := net.Pipe()
	jam := &jamConn{Conn: near, closed: make(chan struct{})}
	config := yamux.DefaultConfig()
	config.EnableKeepAlive = false
	config.LogOutput = io.Discard
	server, err := yamux.Server(jam, config, nil)
	if err != nil {
		t.Fatal(err)
	}
	client, err := yamux.Client(far, config, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = server.Close(); _ = client.Close() })
	go func() {
		for {
			stream, err := client.AcceptStream()
			if err != nil {
				return
			}
			go func() { _, _ = io.Copy(io.Discard, stream) }()
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), sessionEndWait)
	defer cancel()
	ctrl, err := server.OpenStream(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ctrl.Write([]byte("hello\n")); err != nil {
		t.Fatal(err)
	}
	s := newSession(h, server, ctrl)
	s.NodeUUID, s.sessionID = "jammed-node", "jammed-session"

	jam.jammed.Store(true)
	// Each write queues one frame; the first that cannot is the queue being
	// full, and gives up at its deadline.
	for queued := 0; ; queued++ {
		_ = ctrl.SetWriteDeadline(time.Now().Add(50 * time.Millisecond))
		_, err := ctrl.Write([]byte("x"))
		if errors.Is(err, yamux.ErrTimeout) {
			break
		}
		if err != nil || queued > 1000 {
			t.Fatalf("filling the send queue: %d frames, %v", queued, err)
		}
	}
	_ = ctrl.SetWriteDeadline(time.Time{})

	ended := make(chan struct{})
	go func() {
		s.End(endRelayLost)
		close(ended)
	}()
	select {
	case <-ended:
	case <-time.After(sessionEndWait):
		t.Fatal("End waited on the full send queue of a connection that no longer carries")
	}
	if !server.IsClosed() {
		t.Fatal("End left the yamux session open")
	}
}
