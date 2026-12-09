package distributed

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
	"sync"
	"time"
)

// Defaults for the two waits. The join wait stands for torch.distributed's
// rendezvous timeout (ten minutes for NCCL); the loss wait stands for the
// collective watchdog that ends a group whose peer went silent. The real
// watchdog takes minutes; the fixture's is short so a cut is seen within a
// test, and both can be set (FAKE_ENGINE_DIST_JOIN_TIMEOUT,
// FAKE_ENGINE_DIST_LOSS_TIMEOUT, Go durations).
const (
	DefaultJoinTimeout = 10 * time.Minute
	DefaultLossTimeout = 30 * time.Second
)

// Options are the group's waits and where it logs.
type Options struct {
	// JoinTimeout bounds how long a rank waits for the whole group.
	JoinTimeout time.Duration
	// LossTimeout is how long a formed group tolerates silence from a peer.
	// A peer that closes its connection (its process died) is lost at once.
	LossTimeout time.Duration
	Logf        func(format string, args ...any)
}

// OptionsFromEnv reads the waits from the environment, falling back to the
// defaults for unset or unparsable values.
func OptionsFromEnv(logf func(string, ...any)) Options {
	return Options{
		JoinTimeout: envDuration("FAKE_ENGINE_DIST_JOIN_TIMEOUT", DefaultJoinTimeout),
		LossTimeout: envDuration("FAKE_ENGINE_DIST_LOSS_TIMEOUT", DefaultLossTimeout),
		Logf:        logf,
	}
}

func envDuration(key string, fallback time.Duration) time.Duration {
	if d, err := time.ParseDuration(os.Getenv(key)); err == nil && d > 0 {
		return d
	}
	return fallback
}

func (o Options) withDefaults() Options {
	if o.JoinTimeout <= 0 {
		o.JoinTimeout = DefaultJoinTimeout
	}
	if o.LossTimeout <= 0 {
		o.LossTimeout = DefaultLossTimeout
	}
	if o.Logf == nil {
		o.Logf = func(string, ...any) {}
	}
	return o
}

// heartbeat is how often a formed group's ranks tell each other they are
// there: often enough that a healthy peer is never mistaken for a lost one.
func (o Options) heartbeat() time.Duration {
	beat := o.LossTimeout / 4
	if beat < 10*time.Millisecond {
		beat = 10 * time.Millisecond
	}
	return beat
}

// message is one line of the fixture's rendezvous protocol. The protocol is
// the fixture's own; what it reproduces is the engines' observable behavior:
// the leader waits for every rank before it serves, a rank refused by the
// group fails to start, and a lost rank ends the group.
type message struct {
	Type      string `json:"type"`
	Dialect   string `json:"dialect,omitempty"`
	NNodes    int    `json:"nnodes,omitempty"`
	NodeRank  int    `json:"node_rank"`
	WorldSize int    `json:"world_size,omitempty"`
	Reason    string `json:"reason,omitempty"`
}

const (
	msgJoin   = "join"
	msgRefuse = "refuse"
	msgReady  = "ready"
	msgBeat   = "beat"
)

// Group is a formed group as one rank sees it.
type Group struct {
	opts   Options
	lost   chan error
	failed sync.Once
	closed chan struct{}
	close  sync.Once

	mu      sync.Mutex
	closers []interface{ Close() error }
}

func newGroup(opts Options) *Group {
	return &Group{opts: opts, lost: make(chan error, 1), closed: make(chan struct{})}
}

// Lost delivers, once, why the group ended: a peer's connection closed or it
// went silent for the loss wait.
func (g *Group) Lost() <-chan error { return g.lost }

// Close leaves the group without reporting a loss.
func (g *Group) Close() {
	g.close.Do(func() {
		close(g.closed)
		g.mu.Lock()
		closers := g.closers
		g.closers = nil
		g.mu.Unlock()
		for _, c := range closers {
			_ = c.Close()
		}
	})
}

func (g *Group) track(c interface{ Close() error }) {
	g.mu.Lock()
	defer g.mu.Unlock()
	select {
	case <-g.closed:
		_ = c.Close()
	default:
		g.closers = append(g.closers, c)
	}
}

func (g *Group) fail(err error) {
	select {
	case <-g.closed:
		return
	default:
	}
	g.failed.Do(func() {
		g.lost <- err
		g.Close()
	})
}

// Join forms the group: rank 0 listens on the rendezvous port and returns
// once every other rank has joined; any other rank dials it and returns once
// the leader says the group is complete. The returned group watches its
// peers until Close.
func Join(ctx context.Context, l *Launch, opts Options) (*Group, error) {
	opts = opts.withDefaults()
	if l.Leader() {
		return lead(ctx, l, opts)
	}
	return follow(ctx, l, opts)
}

// peer is one connection of a formed group.
type peer struct {
	rank int
	conn net.Conn
	enc  *json.Encoder
	dec  *bufio.Reader
	wmu  sync.Mutex
}

func newPeer(conn net.Conn) *peer {
	return &peer{rank: -1, conn: conn, enc: json.NewEncoder(conn), dec: bufio.NewReader(conn)}
}

func (p *peer) send(m message) error {
	p.wmu.Lock()
	defer p.wmu.Unlock()
	return p.enc.Encode(m)
}

// expire sets when the next read gives up; zero waits for ever.
func (p *peer) expire(after time.Duration) {
	if after > 0 {
		_ = p.conn.SetReadDeadline(time.Now().Add(after))
		return
	}
	_ = p.conn.SetReadDeadline(time.Time{})
}

func (p *peer) read() (message, error) {
	line, err := p.dec.ReadBytes('\n')
	if err != nil {
		return message{}, err
	}
	var m message
	if err := json.Unmarshal(line, &m); err != nil {
		return message{}, fmt.Errorf("malformed rendezvous message: %w", err)
	}
	return m, nil
}

// lostError words why a formed group's peer counts as lost.
func lostError(describe string, loss time.Duration, err error) error {
	var timeout net.Error
	if errors.As(err, &timeout) && timeout.Timeout() {
		return fmt.Errorf("lost %s: no word from it for %s", describe, loss)
	}
	return fmt.Errorf("lost %s: %w", describe, err)
}

// beat tells a formed group's peer, every heartbeat, that this rank is
// still there; a write that fails ends the group.
func (g *Group) beat(p *peer, describe string) {
	go func() {
		ticker := time.NewTicker(g.opts.heartbeat())
		defer ticker.Stop()
		for {
			select {
			case <-g.closed:
				return
			case <-ticker.C:
				if err := p.send(message{Type: msgBeat}); err != nil {
					g.fail(lostError(describe, g.opts.LossTimeout, err))
					return
				}
			}
		}
	}()
}

// listen fails the group when a read from its peer fails: a closed
// connection at once, silence after the loss wait.
func (g *Group) listen(p *peer, describe string) {
	for {
		p.expire(g.opts.LossTimeout)
		if _, err := p.read(); err != nil {
			g.fail(lostError(describe, g.opts.LossTimeout, err))
			return
		}
	}
}

// leader is rank 0's rendezvous while the group forms.
type leader struct {
	launch *Launch
	opts   Options
	group  *Group

	mu       sync.Mutex
	members  map[int]*peer
	formed   bool
	complete chan struct{}
}

func lead(ctx context.Context, l *Launch, opts Options) (*Group, error) {
	ln, err := net.Listen("tcp", net.JoinHostPort("", strconv.Itoa(l.MasterPort)))
	if err != nil {
		return nil, fmt.Errorf("torch.distributed.DistNetworkError: The server socket has failed to listen on any local network address. port: %d: %w", l.MasterPort, err)
	}
	opts.Logf("Rendezvous for %d nodes (world size %d) listening on port %d; waiting for %d node(s) to join", l.NNodes, l.WorldSize, l.MasterPort, l.NNodes-1)
	ld := &leader{launch: l, opts: opts, group: newGroup(opts), members: map[int]*peer{}, complete: make(chan struct{})}
	ld.group.track(ln)
	go ld.accept(ln)
	timer := time.NewTimer(opts.JoinTimeout)
	defer timer.Stop()
	select {
	case <-ld.complete:
		opts.Logf("All %d nodes joined; world size %d", l.NNodes, l.WorldSize)
		return ld.group, nil
	case <-timer.C:
		joined := ld.joined()
		ld.group.Close()
		return nil, fmt.Errorf("torch.distributed.DistStoreError: Timed out after %d seconds waiting for clients. %d/%d clients joined.", int(opts.JoinTimeout.Seconds()), joined+1, l.NNodes)
	case <-ctx.Done():
		ld.group.Close()
		return nil, ctx.Err()
	}
}

func (ld *leader) joined() int {
	ld.mu.Lock()
	defer ld.mu.Unlock()
	return len(ld.members)
}

func (ld *leader) accept(ln net.Listener) {
	for {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		go ld.admit(newPeer(conn))
	}
}

// admit reads a rank's join and either refuses it, or holds it until the
// group is complete and then watches it.
func (ld *leader) admit(p *peer) {
	p.expire(ld.opts.LossTimeout)
	m, err := p.read()
	if err != nil || m.Type != msgJoin {
		_ = p.conn.Close()
		return
	}
	if reason := ld.register(p, m); reason != "" {
		ld.opts.Logf("Refused node rank %d from %s: %s", m.NodeRank, p.conn.RemoteAddr(), reason)
		_ = p.send(message{Type: msgRefuse, Reason: reason})
		_ = p.conn.Close()
		return
	}
	ld.group.track(p.conn)
	ld.opts.Logf("Node rank %d joined from %s", m.NodeRank, p.conn.RemoteAddr())
	describe := fmt.Sprintf("node rank %d (%s)", p.rank, p.conn.RemoteAddr())
	ld.mu.Lock()
	if len(ld.members) == ld.launch.NNodes-1 && !ld.formed {
		ld.formed = true
		for _, member := range ld.members {
			// The read deadline is set under the lock that decides formed,
			// so a member's reader waiting without one is moved onto the
			// loss wait here.
			member.expire(ld.opts.LossTimeout)
			_ = member.send(message{Type: msgReady, NodeRank: member.rank})
			ld.group.beat(member, fmt.Sprintf("node rank %d (%s)", member.rank, member.conn.RemoteAddr()))
		}
		close(ld.complete)
	}
	ld.mu.Unlock()
	for {
		ld.mu.Lock()
		formed := ld.formed
		if formed {
			p.expire(ld.opts.LossTimeout)
		} else {
			p.expire(0)
		}
		ld.mu.Unlock()
		if _, err := p.read(); err == nil {
			continue
		} else if formed {
			ld.group.fail(lostError(describe, ld.opts.LossTimeout, err))
			return
		}
		ld.mu.Lock()
		if ld.formed {
			// Formed while this read was failing: the deadline it failed on
			// is the group's.
			ld.mu.Unlock()
			ld.group.fail(lostError(describe, ld.opts.LossTimeout, err))
			return
		}
		// A rank that leaves before the group forms gives its place back;
		// the leader keeps waiting for it to come back.
		delete(ld.members, p.rank)
		ld.mu.Unlock()
		ld.opts.Logf("Node rank %d left before the group formed: %v", p.rank, err)
		_ = p.conn.Close()
		return
	}
}

// register checks a join against the leader's own launch, the agreement
// every rank of one torch.distributed group needs.
func (ld *leader) register(p *peer, m message) string {
	l := ld.launch
	switch {
	case m.Dialect != l.Dialect:
		return fmt.Sprintf("dialect %s, the group runs %s", m.Dialect, l.Dialect)
	case m.NNodes != l.NNodes:
		return fmt.Sprintf("nnodes %d, the group has %d", m.NNodes, l.NNodes)
	case m.WorldSize != l.WorldSize:
		return fmt.Sprintf("world size %d, the group has %d", m.WorldSize, l.WorldSize)
	case m.NodeRank <= 0 || m.NodeRank >= l.NNodes:
		return fmt.Sprintf("node rank %d is not a worker rank of %d nodes", m.NodeRank, l.NNodes)
	}
	ld.mu.Lock()
	defer ld.mu.Unlock()
	if ld.formed {
		return "the group is already complete"
	}
	if _, taken := ld.members[m.NodeRank]; taken {
		return fmt.Sprintf("node rank %d has already joined", m.NodeRank)
	}
	p.rank = m.NodeRank
	ld.members[m.NodeRank] = p
	return ""
}

// follow dials the leader until it answers or the join wait ends, then waits
// for the group to be complete.
func follow(ctx context.Context, l *Launch, opts Options) (*Group, error) {
	deadline := time.Now().Add(opts.JoinTimeout)
	ctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	addr := l.Rendezvous()
	opts.Logf("Node rank %d joining the group at %s", l.NodeRank, addr)
	var dialer net.Dialer
	backoff := 50 * time.Millisecond
	lastLog := time.Time{}
	for {
		conn, err := dialer.DialContext(ctx, "tcp", addr)
		if err == nil {
			return handshake(ctx, l, opts, newPeer(conn))
		}
		if ctx.Err() != nil {
			return nil, fmt.Errorf("torch.distributed.DistNetworkError: The client socket has timed out after %d seconds while trying to connect to (%s). %w", int(opts.JoinTimeout.Seconds()), addr, err)
		}
		if time.Since(lastLog) > 5*time.Second {
			opts.Logf("The client socket has failed to connect to %s: %v; retrying", addr, err)
			lastLog = time.Now()
		}
		select {
		case <-ctx.Done():
		case <-time.After(backoff):
		}
		if backoff < time.Second {
			backoff *= 2
		}
	}
}

func handshake(ctx context.Context, l *Launch, opts Options, p *peer) (*Group, error) {
	stop := context.AfterFunc(ctx, func() { _ = p.conn.Close() })
	defer stop()
	if err := p.send(message{Type: msgJoin, Dialect: l.Dialect, NNodes: l.NNodes, NodeRank: l.NodeRank, WorldSize: l.WorldSize}); err != nil {
		_ = p.conn.Close()
		return nil, fmt.Errorf("join the group at %s: %w", l.Rendezvous(), err)
	}
	p.expire(0)
	m, err := p.read()
	if err != nil {
		_ = p.conn.Close()
		if ctx.Err() != nil {
			return nil, fmt.Errorf("torch.distributed.DistStoreError: timed out waiting for the group at %s to form", l.Rendezvous())
		}
		return nil, fmt.Errorf("the leader at %s closed the rendezvous before the group formed: %w", l.Rendezvous(), err)
	}
	switch m.Type {
	case msgReady:
	case msgRefuse:
		_ = p.conn.Close()
		return nil, fmt.Errorf("the leader at %s refused node rank %d: %s", l.Rendezvous(), l.NodeRank, m.Reason)
	default:
		_ = p.conn.Close()
		return nil, fmt.Errorf("unexpected rendezvous message %q from %s", m.Type, l.Rendezvous())
	}
	opts.Logf("Node rank %d joined the group at %s; world size %d", l.NodeRank, l.Rendezvous(), l.WorldSize)
	g := newGroup(opts)
	g.track(p.conn)
	describe := "the leader at " + l.Rendezvous()
	g.beat(p, describe)
	go g.listen(p, describe)
	return g, nil
}
