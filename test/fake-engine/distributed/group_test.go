package distributed

import (
	"context"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}

func testOptions() Options {
	return Options{JoinTimeout: 5 * time.Second, LossTimeout: 400 * time.Millisecond}
}

func vllmRank(port, nnodes, rank, world int) *Launch {
	return &Launch{Dialect: VLLM, NNodes: nnodes, NodeRank: rank, Headless: rank > 0, MasterAddr: "127.0.0.1", MasterPort: port, WorldSize: world}
}

type joined struct {
	group *Group
	err   error
}

func joinAsync(l *Launch, opts Options) chan joined {
	out := make(chan joined, 1)
	go func() {
		g, err := Join(context.Background(), l, opts)
		out <- joined{g, err}
	}()
	return out
}

func wait(t *testing.T, ch chan joined, what string) *Group {
	t.Helper()
	select {
	case j := <-ch:
		if j.err != nil {
			t.Fatalf("%s: %v", what, j.err)
		}
		t.Cleanup(j.group.Close)
		return j.group
	case <-time.After(10 * time.Second):
		t.Fatalf("%s did not return", what)
	}
	return nil
}

func lostWithin(t *testing.T, g *Group, within time.Duration, want string) {
	t.Helper()
	select {
	case err := <-g.Lost():
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("lost: %v, want it to mention %q", err, want)
		}
	case <-time.After(within):
		t.Fatalf("the group did not notice the loss within %s", within)
	}
}

func notLost(t *testing.T, g *Group, during time.Duration) {
	t.Helper()
	select {
	case err := <-g.Lost():
		t.Fatalf("a healthy group was lost: %v", err)
	case <-time.After(during):
	}
}

// The leader returns only once every rank has joined; a formed group stays
// formed while both sides are there, beyond several loss waits.
func TestLeaderWaitsForEveryRankAndTheGroupStays(t *testing.T) {
	port := freePort(t)
	opts := testOptions()
	head := joinAsync(vllmRank(port, 3, 0, 3), opts)
	one := joinAsync(vllmRank(port, 3, 1, 3), opts)
	select {
	case j := <-head:
		t.Fatalf("the leader returned with one of two workers: %+v", j)
	case <-time.After(300 * time.Millisecond):
	}
	two := joinAsync(vllmRank(port, 3, 2, 3), opts)
	leader := wait(t, head, "leader")
	w1, w2 := wait(t, one, "rank 1"), wait(t, two, "rank 2")
	for _, g := range []*Group{leader, w1, w2} {
		notLost(t, g, 3*opts.LossTimeout)
	}
}

// A worker that starts before its leader keeps dialing until the leader
// listens, as torch's store client retries.
func TestWorkerStartedFirstJoinsWhenTheLeaderListens(t *testing.T) {
	port := freePort(t)
	opts := testOptions()
	worker := joinAsync(vllmRank(port, 2, 1, 2), opts)
	time.Sleep(300 * time.Millisecond)
	leader := wait(t, joinAsync(vllmRank(port, 2, 0, 2), opts), "leader")
	wait(t, worker, "worker")
	notLost(t, leader, opts.LossTimeout)
}

// A rank whose process dies closes its connections; the other side loses the
// group at once, without waiting out the loss wait.
func TestADeadRankEndsTheGroupAtOnce(t *testing.T) {
	for _, dead := range []string{"worker", "leader"} {
		t.Run(dead, func(t *testing.T) {
			port := freePort(t)
			opts := Options{JoinTimeout: 5 * time.Second, LossTimeout: time.Minute}
			head := joinAsync(vllmRank(port, 2, 0, 2), opts)
			worker := wait(t, joinAsync(vllmRank(port, 2, 1, 2), opts), "worker")
			leader := wait(t, head, "leader")
			if dead == "worker" {
				worker.Close()
				lostWithin(t, leader, 2*time.Second, "lost node rank 1")
				return
			}
			leader.Close()
			lostWithin(t, worker, 2*time.Second, "lost the leader at 127.0.0.1")
		})
	}
}

// cutProxy forwards between a worker and its leader until cut, after which
// it holds both connections open and passes nothing: a network partition,
// not a dead process.
//
// It listens only once its target does, so a worker that dials before the
// leader listens is refused and retries, as it is when it dials the leader
// itself. A proxy that accepted at once and dropped the worker when the
// leader refused turned "connection refused" into "connected, then closed",
// which a worker rightly treats as the leader closing the rendezvous
// (GWKS-977).
type cutProxy struct {
	addr   string
	mu     sync.Mutex
	ln     net.Listener
	closed bool
	cut    bool
	conns  []net.Conn
}

func newCutProxy(t *testing.T, target string) *cutProxy {
	t.Helper()
	p := &cutProxy{addr: net.JoinHostPort("127.0.0.1", strconv.Itoa(freePort(t)))}
	listening := make(chan struct{})
	t.Cleanup(func() {
		p.mu.Lock()
		p.closed = true
		p.mu.Unlock()
		// The goroutine reports through t only until it listens, so the
		// test outlives every report.
		<-listening
		p.mu.Lock()
		defer p.mu.Unlock()
		if p.ln != nil {
			_ = p.ln.Close()
		}
		for _, c := range p.conns {
			_ = c.Close()
		}
	})
	go func() {
		ln := p.listenAfter(t, target)
		close(listening)
		if ln == nil {
			return
		}
		for {
			client, err := ln.Accept()
			if err != nil {
				return
			}
			server, err := net.Dial("tcp", target)
			if err != nil {
				_ = client.Close()
				continue
			}
			p.mu.Lock()
			p.conns = append(p.conns, client, server)
			p.mu.Unlock()
			go p.pipe(client, server)
			go p.pipe(server, client)
		}
	}()
	return p
}

// listenAfter waits for target to accept a connection, then listens on the
// proxy's address; nil when the test ended first or either step failed.
func (p *cutProxy) listenAfter(t *testing.T, target string) net.Listener {
	_, port, _ := net.SplitHostPort(target)
	n, _ := strconv.Atoi(port)
	// The probe is closed before it says anything; the leader drops a
	// connection that sends no join.
	probe, err := dialUntil(n, 5*time.Second)
	if err != nil {
		t.Errorf("cut proxy: the leader at %s never listened: %v", target, err)
		return nil
	}
	_ = probe.Close()
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return nil
	}
	ln, err := net.Listen("tcp", p.addr)
	if err != nil {
		t.Errorf("cut proxy: listen on %s: %v", p.addr, err)
		return nil
	}
	p.ln = ln
	return ln
}

func (p *cutProxy) pipe(from, to net.Conn) {
	buf := make([]byte, 4096)
	for {
		n, err := from.Read(buf)
		if err != nil {
			return
		}
		p.mu.Lock()
		cut := p.cut
		p.mu.Unlock()
		if cut {
			continue
		}
		if _, err := to.Write(buf[:n]); err != nil {
			return
		}
	}
}

func (p *cutProxy) port() int {
	_, port, _ := net.SplitHostPort(p.addr)
	n, _ := strconv.Atoi(port)
	return n
}

func (p *cutProxy) sever() {
	p.mu.Lock()
	p.cut = true
	p.mu.Unlock()
}

// A cut between nodes leaves both processes running and every connection
// open; each side loses the group once the other has been silent for the
// loss wait, and not before. The worker starts first, so it dials before
// the leader listens and joins once it does, as ranks start in any order.
func TestACutBetweenNodesEndsTheGroupAfterTheLossWait(t *testing.T) {
	port := freePort(t)
	opts := testOptions()
	proxy := newCutProxy(t, net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	joining := joinAsync(vllmRank(proxy.port(), 2, 1, 2), opts)
	time.Sleep(150 * time.Millisecond)
	head := joinAsync(vllmRank(port, 2, 0, 2), opts)
	worker := wait(t, joining, "worker")
	leader := wait(t, head, "leader")
	notLost(t, leader, 2*opts.LossTimeout)
	proxy.sever()
	start := time.Now()
	lostWithin(t, leader, 3*opts.LossTimeout, "no word from it for 400ms")
	lostWithin(t, worker, 3*opts.LossTimeout, "no word from it for 400ms")
	if elapsed := time.Since(start); elapsed < opts.LossTimeout/2 {
		t.Fatalf("lost after %s, before the loss wait", elapsed)
	}
}

// A join that does not belong to the group is refused and the worker fails to
// start; the leader keeps waiting for a rank that does.
func TestLeaderRefusesARankThatDoesNotBelong(t *testing.T) {
	port := freePort(t)
	opts := testOptions()
	head := joinAsync(vllmRank(port, 3, 0, 6), opts)
	refusals := []struct {
		launch *Launch
		want   string
	}{
		{vllmRank(port, 3, 1, 4), "world size 4, the group has 6"},
		{vllmRank(port, 2, 1, 6), "nnodes 2, the group has 3"},
		{&Launch{Dialect: SGLang, NNodes: 3, NodeRank: 1, MasterAddr: "127.0.0.1", MasterPort: port, WorldSize: 6}, "dialect sglang, the group runs vllm"},
	}
	for _, r := range refusals {
		_, err := Join(context.Background(), r.launch, opts)
		if err == nil || !strings.Contains(err.Error(), "refused node rank") || !strings.Contains(err.Error(), r.want) {
			t.Fatalf("join %+v: %v, want a refusal for %q", r.launch, err, r.want)
		}
	}
	one := joinAsync(vllmRank(port, 3, 1, 6), opts)
	time.Sleep(200 * time.Millisecond)
	if _, err := Join(context.Background(), vllmRank(port, 3, 1, 6), opts); err == nil || !strings.Contains(err.Error(), "node rank 1 has already joined") {
		t.Fatalf("a second rank 1: %v", err)
	}
	wait(t, joinAsync(vllmRank(port, 3, 2, 6), opts), "rank 2")
	wait(t, one, "rank 1")
	wait(t, head, "leader")
	if _, err := Join(context.Background(), vllmRank(port, 3, 2, 6), opts); err == nil || !strings.Contains(err.Error(), "already complete") {
		t.Fatalf("a rank after the group formed: %v", err)
	}
}

// A rank that leaves before the group forms gives its place back and can
// join again.
func TestARankThatLeftBeforeFormingCanRejoin(t *testing.T) {
	port := freePort(t)
	opts := testOptions()
	head := joinAsync(vllmRank(port, 3, 0, 3), opts)
	conn, err := dialUntil(port, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	early := newPeer(conn)
	if err := early.send(message{Type: msgJoin, Dialect: VLLM, NNodes: 3, NodeRank: 1, WorldSize: 3}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	_ = conn.Close()
	time.Sleep(200 * time.Millisecond)
	one := joinAsync(vllmRank(port, 3, 1, 3), opts)
	two := joinAsync(vllmRank(port, 3, 2, 3), opts)
	wait(t, one, "rank 1 again")
	wait(t, two, "rank 2")
	wait(t, head, "leader")
}

func dialUntil(port int, within time.Duration) (net.Conn, error) {
	deadline := time.Now().Add(within)
	for {
		conn, err := net.Dial("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
		if err == nil || time.Now().After(deadline) {
			return conn, err
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// Neither side waits for ever: a leader nobody joins and a worker whose
// leader never listens both fail after the join wait, in torch's words.
func TestJoinWaitEnds(t *testing.T) {
	opts := Options{JoinTimeout: 300 * time.Millisecond, LossTimeout: time.Second}
	_, err := Join(context.Background(), vllmRank(freePort(t), 2, 0, 2), opts)
	if err == nil || !strings.Contains(err.Error(), "waiting for clients. 1/2 clients joined.") {
		t.Fatalf("leader: %v", err)
	}
	_, err = Join(context.Background(), vllmRank(freePort(t), 2, 1, 2), opts)
	if err == nil || !strings.Contains(err.Error(), "The client socket has timed out") {
		t.Fatalf("worker: %v", err)
	}
}

// A leader whose rendezvous port is taken fails to start.
func TestLeaderPortInUse(t *testing.T) {
	ln, err := net.Listen("tcp", ":0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	port := ln.Addr().(*net.TCPAddr).Port
	_, err = Join(context.Background(), vllmRank(port, 2, 0, 2), testOptions())
	if err == nil || !strings.Contains(err.Error(), "failed to listen") {
		t.Fatalf("leader on a taken port: %v", err)
	}
}

// Garbage on the rendezvous port is not a rank: the leader drops it and
// still forms with a real one.
func TestLeaderIgnoresAConnectionThatIsNotAJoin(t *testing.T) {
	port := freePort(t)
	opts := testOptions()
	head := joinAsync(vllmRank(port, 2, 0, 2), opts)
	conn, err := dialUntil(port, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.WriteString(conn, "GET / HTTP/1.1\r\n\r\n")
	_ = conn.Close()
	wait(t, joinAsync(vllmRank(port, 2, 1, 2), opts), "worker")
	wait(t, head, "leader")
}
