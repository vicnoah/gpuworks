package hub

import (
	"bytes"
	"net"
	"sync"
	"testing"
)

// spliceProxy is an L4 proxy entry in front of a server: it splices each TCP
// connection an agent opens to one of its own to the server. The test can
// cut the path between the proxy and the agent: the proxy then keeps reading
// both of its connections, so the server's kernel goes on seeing every byte
// it sends acknowledged, and delivers nothing either way, a close included,
// as a proxy whose far side stopped carrying does. Released, it delivers
// what it held in order, as TCP does once a cut heals.
type spliceProxy struct {
	ln     net.Listener
	target string
	mu     sync.Mutex
	pairs  []*splicePair
	// holdNew holds the connections accepted from now on as well.
	holdNew bool
}

// splicePair is one spliced connection: up carries the agent's bytes to the
// server, down the server's to the agent.
type splicePair struct {
	up, down *spliceDir
	// data: the agent opened it for its data lane (its upgrade asks for
	// lane=data); known once the first bytes arrived.
	mu   sync.Mutex
	data bool
}

func (p *splicePair) isData() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.data
}

// spliceDir is one direction of a pair: what was read and not yet written,
// written as soon as the direction is not held.
type spliceDir struct {
	mu     sync.Mutex
	cond   *sync.Cond
	held   bool
	chunks [][]byte
	eof    bool // the source ended: once what it sent is written, the destination is closed
	closed bool // the test ended
}

func newSpliceDir(held bool) *spliceDir {
	d := &spliceDir{held: held}
	d.cond = sync.NewCond(&d.mu)
	return d
}

func newSpliceProxy(t *testing.T, target string) *spliceProxy {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := &spliceProxy{ln: ln, target: target}
	var conns []net.Conn
	var connsMu sync.Mutex
	go func() {
		for {
			agent, err := ln.Accept()
			if err != nil {
				return
			}
			server, err := net.Dial("tcp", target)
			if err != nil {
				_ = agent.Close()
				continue
			}
			connsMu.Lock()
			conns = append(conns, agent, server)
			connsMu.Unlock()
			p.mu.Lock()
			pair := &splicePair{up: newSpliceDir(p.holdNew), down: newSpliceDir(p.holdNew)}
			p.pairs = append(p.pairs, pair)
			p.mu.Unlock()
			go pair.read(agent, pair.up, true)
			go pair.read(server, pair.down, false)
			go pair.up.write(server)
			go pair.down.write(agent)
		}
	}()
	t.Cleanup(func() {
		_ = ln.Close()
		p.mu.Lock()
		for _, pair := range p.pairs {
			pair.up.end()
			pair.down.end()
		}
		p.mu.Unlock()
		connsMu.Lock()
		for _, conn := range conns {
			_ = conn.Close()
		}
		connsMu.Unlock()
	})
	return p
}

// URL is the address an agent dials.
func (p *spliceProxy) URL() string { return "http://" + p.ln.Addr().String() }

func (pair *splicePair) read(src net.Conn, d *spliceDir, fromAgent bool) {
	first := fromAgent
	buf := make([]byte, 32<<10)
	for {
		n, err := src.Read(buf)
		if n > 0 {
			chunk := append([]byte(nil), buf[:n]...)
			if first {
				first = false
				pair.mu.Lock()
				pair.data = bytes.Contains(chunk, []byte("lane=data"))
				pair.mu.Unlock()
			}
			d.mu.Lock()
			d.chunks = append(d.chunks, chunk)
			d.cond.Broadcast()
			d.mu.Unlock()
		}
		if err != nil {
			d.mu.Lock()
			d.eof = true
			d.cond.Broadcast()
			d.mu.Unlock()
			return
		}
	}
}

func (d *spliceDir) write(dst net.Conn) {
	for {
		d.mu.Lock()
		for !d.closed && (d.held || (len(d.chunks) == 0 && !d.eof)) {
			d.cond.Wait()
		}
		if d.closed {
			d.mu.Unlock()
			return
		}
		if len(d.chunks) == 0 {
			// The source ended and everything it sent is written.
			d.mu.Unlock()
			_ = dst.Close()
			return
		}
		chunk := d.chunks[0]
		d.chunks = d.chunks[1:]
		d.mu.Unlock()
		if _, err := dst.Write(chunk); err != nil {
			return
		}
	}
}

func (d *spliceDir) setHeld(held bool) {
	d.mu.Lock()
	d.held = held
	d.cond.Broadcast()
	d.mu.Unlock()
}

func (d *spliceDir) end() {
	d.mu.Lock()
	d.closed = true
	d.cond.Broadcast()
	d.mu.Unlock()
}

// cutDataLanes cuts the agent's data lane connections open now, and no
// other: its control connection still carries, and so does a lane it opens
// later.
func (p *spliceProxy) cutDataLanes() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, pair := range p.pairs {
		if pair.isData() {
			pair.up.setHeld(true)
			pair.down.setHeld(true)
		}
	}
}

// cut cuts the path to the agent for every connection, open now or opened
// later, until release.
func (p *spliceProxy) cut() { p.setHeld(true) }

// release heals the cut: what was held is delivered.
func (p *spliceProxy) release() { p.setHeld(false) }

func (p *spliceProxy) setHeld(held bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.holdNew = held
	for _, pair := range p.pairs {
		pair.up.setHeld(held)
		pair.down.setHeld(held)
	}
}
