//go:build linux && dqlite && hamatrix

package cli

import (
	"bufio"
	"context"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/server/cluster/storagetier"
)

// handoverEntry forwards each TCP connection to a member, as the load
// balancer the deployment requirement describes
// (docs/explanation/control-plane-cluster.md, the entry's health check and
// how fast agents reconnect behind a load balancer that removes members by
// readyz). It checks every member's GET /api/v1/readyz on its own timer with
// the reference check (entryCheck) and keeps a health count per member as
// HAProxy does: a member out of the pool joins it after rise checks in a row
// answer 200, a member in it leaves after fall checks in a row do not, and a
// member starts fully in the pool, so fall failed checks take it out
// (HAProxy's default starting state: neither the real-host entries nor the
// reference configuration set init-state). A new connection goes to the first
// member in order that is in the pool and accepts it. With no such member the
// entry has removed them all, so it closes the connection without a byte: the
// client gets a reset, never a member's 503 and Retry-After. Every change of a
// member's readyz answer and of the entry's verdict is logged with its time,
// so a run shows what the entry saw.
type handoverEntry struct {
	listener net.Listener
	check    entryCheck
	logf     func(format string, args ...any)
	names    map[string]string
	order    atomic.Pointer[[]string]
	mu       sync.Mutex
	// up is the entry's verdict per member address: in the pool or not.
	up    map[string]bool
	conns map[net.Conn]*entryConn
	// members are the addresses the entry checks; history is what it saw
	// of them, in order: each change of a member's readyz answer and of
	// its verdict, as logged.
	members []string
	history []entryEvent
}

// entryEvent is one line of the entry's log: a member's readyz answer
// changed (status, 0 for no answer) or its verdict did (pool says which).
type entryEvent struct {
	at      time.Time
	address string
	verdict bool
	status  int
	pool    bool
}

// entryConn is one side of a forwarded connection.
type entryConn struct {
	// target is the member address the connection goes to.
	target string
	// path is the request target of the connection's first request, once
	// the entry has read it.
	path string
	// upgraded is set once the member answered the first request with 101
	// Switching Protocols: an agent connection it took.
	upgraded bool
}

// entryCheck is the entry's health check: one check every inter, a check
// without an answer within timeout fails, fall failures in a row take a
// member out of the pool and rise successes in a row put it back.
type entryCheck struct {
	inter, timeout time.Duration
	fall, rise     int
}

// entryCheckFor is the reference check for tier
// (docs/explanation/control-plane-cluster.md): inter 2 s, fall 2, rise 2,
// timeout 2 s, with fall 3 on slow-storage.
func entryCheckFor(tier storagetier.Tier) entryCheck {
	c := entryCheck{inter: 2 * time.Second, timeout: 2 * time.Second, fall: 2, rise: 2}
	if tier.Base() == storagetier.SlowStorage {
		c.fall = 3
	}
	return c
}

// newHandoverEntry is an entry in front of addresses with check; names says
// which member an address is, for the log. The entry logs through t and
// stops before the test ends.
func newHandoverEntry(t *testing.T, addresses []string, names map[string]string, check entryCheck) *handoverEntry {
	t.Helper()
	e, stop := startHandoverEntry(t, addresses, names, check, t.Logf)
	t.Cleanup(stop)
	return e
}

// startHandoverEntry starts an entry that logs through logf; stop ends its
// checks, waits for them, and closes the entry and every connection it
// forwards.
func startHandoverEntry(t *testing.T, addresses []string, names map[string]string, check entryCheck, logf func(string, ...any)) (*handoverEntry, func()) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	e := &handoverEntry{listener: listener, check: check, logf: logf, names: names, up: map[string]bool{}, conns: map[net.Conn]*entryConn{}, members: append([]string(nil), addresses...)}
	e.prefer(addresses)
	for _, address := range addresses {
		e.up[address] = true
	}
	ctx, cancel := context.WithCancel(context.Background())
	var checks sync.WaitGroup
	for _, address := range addresses {
		checks.Add(1)
		go func() {
			defer checks.Done()
			e.watch(ctx, address)
		}()
	}
	go e.serve()
	return e, func() {
		cancel()
		checks.Wait()
		_ = listener.Close()
		e.mu.Lock()
		for c := range e.conns {
			_ = c.Close()
		}
		e.mu.Unlock()
	}
}

func (e *handoverEntry) url() string { return "http://" + e.listener.Addr().String() }

// prefer sets the order in which the entry tries the members.
func (e *handoverEntry) prefer(addresses []string) {
	order := append([]string(nil), addresses...)
	e.order.Store(&order)
}

func (e *handoverEntry) name(address string) string {
	if name := e.names[address]; name != "" {
		return name
	}
	return address
}

func (e *handoverEntry) serve() {
	for {
		client, err := e.listener.Accept()
		if err != nil {
			return
		}
		go e.forward(client)
	}
}

// watch checks address's readyz every inter until ctx ends, keeps the
// entry's verdict on it, and logs each change of the answer (a failed check
// is one answer whatever its error, so a member that stays gone logs once)
// and of the verdict. A check opens its own connection, as HAProxy's does.
func (e *handoverEntry) watch(ctx context.Context, address string) {
	client := &http.Client{Timeout: e.check.timeout, Transport: &http.Transport{DisableKeepAlives: true}}
	defer client.CloseIdleConnections()
	ticker := time.NewTicker(e.check.inter)
	defer ticker.Stop()
	// health is HAProxy's count: in the pool while it is at least rise, at
	// most rise+fall-1; a member starts in the pool at the top.
	top := e.check.rise + e.check.fall - 1
	last, health := "", top
	for {
		status, err := readyzOf(ctx, client, address)
		if ctx.Err() != nil {
			return
		}
		answer := strconv.Itoa(status)
		if err != nil {
			answer = "no answer"
		}
		if answer != last {
			last = answer
			at := time.Now()
			e.record(entryEvent{at: at, address: address, status: status})
			if err != nil {
				e.logf("entry: readyz of %s at %s: no answer (%v)", e.name(address), entryStamp(at), err)
			} else {
				e.logf("entry: readyz of %s at %s: %d", e.name(address), entryStamp(at), status)
			}
		}
		e.mu.Lock()
		was := e.up[address]
		if status == http.StatusOK {
			health = min(health+1, top)
			if !was && health >= e.check.rise {
				e.up[address], health = true, top
			}
		} else {
			health = max(health-1, 0)
			if was && health < e.check.rise {
				e.up[address], health = false, 0
			}
		}
		now := e.up[address]
		at := time.Now()
		if now != was {
			e.history = append(e.history, entryEvent{at: at, address: address, verdict: true, pool: now})
		}
		e.mu.Unlock()
		if now != was {
			verdict := "out of the pool"
			if now {
				verdict = "in the pool"
			}
			e.logf("entry: %s %s at %s", e.name(address), verdict, entryStamp(at))
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// readyzOf is one check: the status of address's readyz, or err when it gave
// none within the client's timeout.
func readyzOf(ctx context.Context, client *http.Client, address string) (int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+address+"/api/v1/readyz", nil)
	if err != nil {
		return 0, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	return resp.StatusCode, nil
}

func clock() string { return entryStamp(time.Now()) }

func entryStamp(at time.Time) string { return at.Format("15:04:05.000") }

func (e *handoverEntry) record(ev entryEvent) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.history = append(e.history, ev)
}

// seen is a copy of the entry's history.
func (e *handoverEntry) seen() []entryEvent {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]entryEvent(nil), e.history...)
}

// isUp is the entry's verdict on address.
func (e *handoverEntry) isUp(address string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.up[address]
}

// pick is the member a new connection goes to: the first in order that is in
// the pool and accepts it, or none.
func (e *handoverEntry) pick() (net.Conn, string) {
	for _, address := range *e.order.Load() {
		if !e.isUp(address) {
			continue
		}
		if conn, err := net.DialTimeout("tcp", address, time.Second); err == nil {
			return conn, address
		}
	}
	return nil, ""
}

func (e *handoverEntry) forward(client net.Conn) {
	upstream, target := e.pick()
	if upstream == nil {
		e.logf("entry: no member in the pool at %s: closed a connection", clock())
		_ = client.Close()
		return
	}
	side := &entryConn{target: target}
	e.mu.Lock()
	e.conns[client], e.conns[upstream] = side, side
	e.mu.Unlock()
	done := make(chan struct{}, 2)
	go func() {
		// The first line names the request; the rest is copied as it comes.
		in := bufio.NewReader(client)
		if line, err := in.ReadSlice('\n'); err == nil {
			if fields := strings.Fields(string(line)); len(fields) == 3 {
				e.mu.Lock()
				side.path = fields[1]
				e.mu.Unlock()
			}
			if _, err := upstream.Write(line); err == nil {
				_, _ = io.Copy(upstream, in)
			}
		}
		done <- struct{}{}
	}()
	go func() {
		// The answer's status line says whether the member took an agent
		// connection.
		out := bufio.NewReader(upstream)
		if line, err := out.ReadSlice('\n'); err == nil {
			if strings.HasPrefix(string(line), "HTTP/1.1 101 ") {
				e.mu.Lock()
				side.upgraded = true
				e.mu.Unlock()
			}
			if _, err := client.Write(line); err == nil {
				_, _ = io.Copy(client, out)
			}
		}
		done <- struct{}{}
	}()
	<-done
	_ = client.Close()
	_ = upstream.Close()
	e.mu.Lock()
	delete(e.conns, client)
	delete(e.conns, upstream)
	e.mu.Unlock()
}

// controlConnections counts, per member address, the agents' control
// connections the entry forwards that the member took (101): an agent holds
// one, to the member its session is on. A connect the member refused and
// the client keeps idle is not one.
func (e *handoverEntry) controlConnections() map[string]int {
	e.mu.Lock()
	defer e.mu.Unlock()
	seen := map[*entryConn]bool{}
	out := map[string]int{}
	for _, side := range e.conns {
		if seen[side] {
			continue
		}
		seen[side] = true
		u, err := url.Parse(side.path)
		if err != nil || !side.upgraded || u.Path != "/api/v1/agent/connect" || u.Query().Get("lane") == "data" {
			continue
		}
		out[side.target]++
	}
	return out
}

// cut closes every connection the entry forwards to address, as a member
// whose process is gone ends them; a frozen process keeps its sockets open.
// The entry's verdict on the member does not change.
func (e *handoverEntry) cut(address string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	for c, side := range e.conns {
		if side.target == address {
			_ = c.Close()
		}
	}
}
