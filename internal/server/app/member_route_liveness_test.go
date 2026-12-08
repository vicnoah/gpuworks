//go:build linux && dqlite

package app

import (
	"bufio"
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"gpuworks.ai/gpuworks/internal/server/cluster"
	"gpuworks.ai/gpuworks/internal/server/hub"
)

// peerSocketOptions asserts that conn carries the member route's keepalive
// (cluster.ConfigureMemberRouteSocket) and no TCP_USER_TIMEOUT.
func peerSocketOptions(t *testing.T, what string, conn net.Conn) {
	t.Helper()
	if secured, ok := conn.(*tls.Conn); ok {
		conn = secured.NetConn()
	}
	tcp, ok := conn.(*net.TCPConn)
	if !ok {
		t.Fatalf("%s: %T is not a TCP connection", what, conn)
	}
	raw, err := tcp.SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	limit := cluster.PeerLivenessLimit()
	for _, check := range []struct {
		name                string
		level, option, want int
	}{
		{"user_timeout_ms", unix.IPPROTO_TCP, unix.TCP_USER_TIMEOUT, 0},
		{"keepalive_enabled", unix.SOL_SOCKET, unix.SO_KEEPALIVE, 1},
		{"keepalive_idle_seconds", unix.IPPROTO_TCP, unix.TCP_KEEPIDLE, 1},
		{"keepalive_interval_seconds", unix.IPPROTO_TCP, unix.TCP_KEEPINTVL, 1},
		{"keepalive_count", unix.IPPROTO_TCP, unix.TCP_KEEPCNT, int(limit / time.Second)},
	} {
		var value int
		var socketErr error
		if err := raw.Control(func(fd uintptr) { value, socketErr = unix.GetsockoptInt(int(fd), check.level, check.option) }); err != nil {
			t.Fatal(err)
		}
		if socketErr != nil {
			t.Fatalf("%s %s: %v", what, check.name, socketErr)
		}
		if value != check.want {
			t.Fatalf("%s %s = %d, want %d", what, check.name, value, check.want)
		}
	}
}

// Both ends of the member route give their connections the database route's
// keepalive, without its TCP_USER_TIMEOUT: the connections the forward proxy dials (here, after a
// request forwarded to the leader) and the ones the route's listener accepts.
func TestMemberRouteConnectionsCarryTheRouteKeepalive(t *testing.T) {
	c := newForwardCluster(t, 1, 2)
	c.lead(1)
	if status, body, _ := forwardGet(t, c.members[2].public.URL+"/api/v1/nodes"); status != http.StatusOK || !strings.HasPrefix(body, "member=1 ") {
		t.Fatalf("forward = %d %q", status, body)
	}
	follower := c.members[2].forward
	follower.mu.Lock()
	dialed := follower.dialed[1]
	follower.mu.Unlock()
	dialed.mu.Lock()
	conns := make([]net.Conn, 0, len(dialed.conns))
	for conn := range dialed.conns {
		conns = append(conns, conn.Conn)
	}
	dialed.mu.Unlock()
	if len(conns) == 0 {
		t.Fatal("the forward proxy holds no connection it dialed")
	}
	for _, conn := range conns {
		peerSocketOptions(t, "dialed", conn)
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	route := memberRouteListener{Listener: ln}
	defer route.Close()
	client, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	accepted, err := route.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer accepted.Close()
	peerSocketOptions(t, "accepted", accepted)
}

// A request forwarded to the leader whose route then stops carrying (its
// packets dropped) is answered 503 leader_unreachable with Retry-After once
// the route is judged down, before the leader's answer started; it does not
// wait for its client to give up. The path here drops in user space, so the
// kernel bound never fires and the verdict closing the route's connections
// does it; on a real network the socket bound usually comes first.
func TestAForwardInFlightOnACutRouteGetsA503(t *testing.T) {
	c := newForwardCluster(t, 1, 2)
	proxy := newCutProxy(t, c.members[1].route.Addr().String())
	c.members[2].forward.SetMemberRoute(1, proxy.addr())
	c.lead(1)
	follower, leader := c.members[2], c.members[1]
	waitReadyz(t, follower, http.StatusOK, "", 5*time.Second)

	type answer struct {
		resp *http.Response
		err  error
	}
	answered := make(chan answer, 1)
	go func() {
		client := &http.Client{Timeout: 30 * time.Second}
		resp, err := client.Get(follower.public.URL + "/hold")
		answered <- answer{resp, err}
	}()
	for held := false; !held; {
		select {
		case r := <-leader.seen:
			held = r.URL.Path == "/hold"
		case <-time.After(10 * time.Second):
			t.Fatal("the leader never got the request")
		}
	}

	proxy.setCut(true)
	cut := time.Now()
	// Judged down after memberReachFailuresDown failed probes, each waiting
	// out its timeout, the first up to one interval after the cut.
	bound := memberReachInterval + memberReachFailuresDown*memberReachTimeout + memberReachInterval + 2*time.Second
	var a answer
	select {
	case a = <-answered:
	case <-time.After(bound):
		t.Fatalf("the forward in flight was not answered within %s of the cut", bound)
	}
	if a.err != nil {
		t.Fatalf("the forward in flight failed after %s: %v", time.Since(cut), a.err)
	}
	defer a.resp.Body.Close()
	if a.resp.StatusCode != http.StatusServiceUnavailable || a.resp.Header.Get(businessRefusalHeader) != refusalLeaderUnreachable || a.resp.Header.Get("Retry-After") == "" {
		t.Fatalf("the forward in flight got %d refusal=%q Retry-After=%q; want 503 %s with Retry-After",
			a.resp.StatusCode, a.resp.Header.Get(businessRefusalHeader), a.resp.Header.Get("Retry-After"), refusalLeaderUnreachable)
	}
	if status, refusal := readyz(t, follower); status != http.StatusServiceUnavailable || refusal != refusalLeaderUnreachable {
		t.Fatalf("follower readyz = %d %q after the forward was refused", status, refusal)
	}
}

// One failed probe closes only the idle connections: a stream from the leader
// through the follower goes on. The verdict that the route is down ends it:
// the connections to the leader are closed, so the stream ends for its client
// and for the leader instead of hanging on a path judged not to carry.
func TestRouteJudgedDownEndsTheStreamsOnIt(t *testing.T) {
	c := newForwardCluster(t, 1, 2)
	proxy := newCutProxy(t, c.members[1].route.Addr().String())
	c.members[2].forward.SetMemberRoute(1, proxy.addr())
	c.lead(1)
	follower, leader := c.members[2], c.members[1]
	resp, err := http.Get(follower.public.URL + "/stream")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	reader := bufio.NewReader(resp.Body)
	if line, err := reader.ReadString('\n'); err != nil || line != "first from 1\n" {
		t.Fatalf("stream = %q, %v", line, err)
	}
	var streamed *http.Request
	for streamed == nil {
		select {
		case r := <-leader.seen:
			if r.URL.Path == "/stream" {
				streamed = r
			}
		case <-time.After(5 * time.Second):
			t.Fatal("the leader never served the stream")
		}
	}
	// The route stops taking new connections and keeps the stream's. With
	// the idle ones closed, every probe has to dial, and fails.
	proxy.refuseNew.Store(true)
	if transport, ok := follower.forward.proxyTo(1).Transport.(*http.Transport); ok {
		transport.CloseIdleConnections()
	}
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if reach := follower.forward.reach.Load(); reach != nil && reach.failures >= 1 {
			if !reach.down && streamed.Context().Err() != nil {
				t.Fatalf("one failed probe ended the stream: %v", streamed.Context().Err())
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("no probe failed")
		}
	}
	waitReadyz(t, follower, http.StatusServiceUnavailable, refusalLeaderUnreachable, 20*time.Second)
	ended := make(chan error, 1)
	go func() {
		_, err := io.Copy(io.Discard, reader)
		ended <- err
	}()
	select {
	case <-ended:
	case <-time.After(5 * time.Second):
		t.Fatal("the stream through a route judged down did not end for its client")
	}
	select {
	case <-streamed.Context().Done():
	case <-time.After(5 * time.Second):
		t.Fatal("the stream through a route judged down did not end for the leader")
	}
}

// The member route marks every agent connection it carries to the leader,
// and nothing else: the control connection a relay opens (with the identity
// it gave the agent, or none for a single-lane agent) and the data lane
// another member forwards. The leader checks the first and pings the second
// while it retires (ADR 0110 decision 10); an agent connection that reaches
// the leader directly, or any other request, carries no mark.
func TestMemberRouteMarksTheAgentConnectionsItCarries(t *testing.T) {
	type mark struct {
		id     string
		marked bool
	}
	marks := make(chan mark, 16)
	c := newForwardClusterWith(t, func(m *forwardMember) {
		m.agentConnect = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			id, marked := hub.RelayedSession(r.Context())
			marks <- mark{id, marked}
			w.WriteHeader(http.StatusNoContent)
		})
	}, 1, 2)
	c.lead(1)
	follower, leader := c.members[2], c.members[1]
	next := func(what string) mark {
		t.Helper()
		select {
		case got := <-marks:
			return got
		case <-time.After(10 * time.Second):
			t.Fatalf("%s did not reach the leader's agent endpoint", what)
			return mark{}
		}
	}
	for _, query := range []string{"?lane=ctrl", "", "?lane=data"} {
		if status, _, _ := forwardGet(t, follower.public.URL+agentConnectPath+query); status != http.StatusNoContent {
			t.Fatalf("agent connect%s through the follower = %d", query, status)
		}
		if got := next("agent connect" + query); got != (mark{"", true}) {
			t.Fatalf("agent connect%s over the member route carries %+v, want marked with no identity", query, got)
		}
	}
	// A client cannot name a session identity: the follower drops the header.
	if status, _, _ := forwardGet(t, follower.public.URL+agentConnectPath+"?lane=ctrl", memberForwardSessionHeader, "chosen"); status != http.StatusNoContent {
		t.Fatalf("agent connect with a session header = %d", status)
	}
	if got := next("agent connect with a session header"); got != (mark{"", true}) {
		t.Fatalf("a client-chosen session identity reached the leader: %+v", got)
	}
	// A relay's control connection names the identity it gave the agent.
	config := &tls.Config{Certificates: []tls.Certificate{follower.cert}, RootCAs: c.pool, ServerName: "127.0.0.1", MinVersion: tls.VersionTLS13}
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: config}, Timeout: 10 * time.Second}
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "https://"+leader.route.Addr().String()+agentConnectPath+"?lane=ctrl", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set(memberForwardRemoteHeader, "198.51.100.7:4242")
	req.Header.Set(memberForwardSessionHeader, "relayed-session")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if got := next("the relay's control connection"); got != (mark{"relayed-session", true}) {
		t.Fatalf("the relay's control connection carries %+v", got)
	}
	// Directly at the leader: no member route, no mark.
	if status, _, _ := forwardGet(t, leader.public.URL+agentConnectPath+"?lane=data"); status != http.StatusNoContent {
		t.Fatalf("agent connect at the leader = %d", status)
	}
	if got := next("agent connect at the leader"); got.marked {
		t.Fatalf("an agent connection that reached the leader directly is marked: %+v", got)
	}
	// Business over the member route is not an agent connection.
	if status, _, _ := forwardGet(t, follower.public.URL+"/api/v1/nodes"); status != http.StatusOK {
		t.Fatalf("business through the follower = %d", status)
	}
	for {
		select {
		case r := <-leader.seen:
			if r.URL.Path != "/api/v1/nodes" {
				continue
			}
			if _, marked := hub.RelayedSession(r.Context()); marked {
				t.Fatal("business forwarded over the member route carries the agent mark")
			}
			return
		case <-time.After(10 * time.Second):
			t.Fatal("the leader never served the business request")
		}
	}
}

// memberRouteBulk is more than the socket buffers on both legs of a forward
// hold, so a reader that stops makes the writer's peer advertise a shut
// window.
const memberRouteBulk = 64 << 20

type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

// memberRoutePause is longer than the route's liveness limit: with
// TCP_USER_TIMEOUT at that limit, the kernel would cut a connection whose
// reader pauses this long.
func memberRoutePause() time.Duration { return cluster.PeerLivenessLimit() + 2*time.Second }

// A download through a follower whose client stops reading for longer than
// the route's liveness limit, then reads the rest, gets all of it: the
// leader's end of the route sees a shut window while the follower cannot
// write on, and that is backpressure, not a dead peer.
func TestAForwardedDownloadSurvivesAReaderThatPauses(t *testing.T) {
	c := newForwardCluster(t, 1, 2)
	c.lead(1)
	resp, err := http.Get(c.members[2].public.URL + "/big")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("download through the follower = %d", resp.StatusCode)
	}
	first := make([]byte, 64<<10)
	if _, err := io.ReadFull(resp.Body, first); err != nil {
		t.Fatal(err)
	}
	time.Sleep(memberRoutePause())
	rest, err := io.Copy(io.Discard, resp.Body)
	if got := int64(len(first)) + rest; err != nil || got != memberRouteBulk {
		t.Fatalf("download through the follower after the client paused: %d of %d bytes, %v", got, memberRouteBulk, err)
	}
}

// An upload through a follower to a leader that reads it only after a pause
// longer than the route's liveness limit arrives whole: the follower's end of
// the route sees a shut window, and that is backpressure, not a dead peer.
func TestAForwardedUploadSurvivesALeaderThatPausesReading(t *testing.T) {
	c := newForwardCluster(t, 1, 2)
	c.lead(1)
	url := c.members[2].public.URL + "/upload?pause=" + memberRoutePause().String()
	req, err := http.NewRequest(http.MethodPost, url, io.LimitReader(zeroReader{}, memberRouteBulk))
	if err != nil {
		t.Fatal(err)
	}
	req.ContentLength = memberRouteBulk
	resp, err := (&http.Client{Timeout: time.Minute}).Do(req)
	if err != nil {
		t.Fatalf("upload through the follower: %v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if want := fmt.Sprintf("read=%d err=<nil>", memberRouteBulk); resp.StatusCode != http.StatusOK || string(body) != want {
		t.Fatalf("upload through the follower after the leader paused = %d %q, want %q", resp.StatusCode, body, want)
	}
}
