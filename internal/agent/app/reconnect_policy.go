package app

import (
	"math/rand/v2"
	"time"

	"gpuworks.ai/gpuworks/internal/agent/conn"
)

// backoff is a simple exponential backoff.
type backoff struct {
	base, max, cur time.Duration
}

func newBackoff(base, max time.Duration) *backoff {
	return &backoff{base: base, max: max, cur: base}
}

func (b *backoff) next() time.Duration {
	d := b.cur
	b.cur *= 2
	if b.cur > b.max {
		b.cur = b.max
	}
	return d
}

func (b *backoff) reset() { b.cur = b.base }

const (
	// servedBeforeFastReconnect is how long a ctrl session must have been
	// served, from the server's Registered, for its drop to be a loss rather
	// than a refusal: its agent redials at once and the sequence starts
	// again, while a server that accepts and drops at once (or within this)
	// still climbs the sequence, so an accept-then-drop server is not
	// redialled in a loop. It is well under the time between two leader
	// changes of a churning cluster (about 35 s in the soak), each of which
	// ends every session: measured from the dial, and at 60 s, no session
	// there ever counted as served, and one long outage left every later
	// leader change waiting out the 30 s maximum.
	servedBeforeFastReconnect = 10 * time.Second
	// fastReconnectWindow bounds the first reconnect delay after a served
	// session ended; the delay is drawn at random from it. The agent's data
	// lane already reconnects at once after a lane that served
	// (internal/agent/conn/datalane.go): this is the ctrl side of that. A
	// leader change ends every agent's session at once, so the window is
	// what spreads the fleet's registrations at the new leader: 1 s spreads
	// a thousand agents to about a thousand a second, for half a second of
	// extra wait on average.
	fastReconnectWindow = time.Second
	// recentLossWindow is how long after a served session ended the agent
	// treats a connect that gets no answer from the control plane (a reset,
	// a timeout, an entry layer's own bare 503) as the control plane coming
	// back rather than gone: it waits at most recentLossMax instead of
	// climbing to 30 s. An entry that takes members out of its pool by
	// readiness answers nothing of the members' own while every member is
	// down, so the agent cannot learn a Retry-After; without this it would
	// still be waiting out 30 s after the cluster opened. Ten minutes covers
	// a full stop and staggered restart, a rolling replacement of the
	// members and a cluster upgrade's closed window, with room; past it the
	// control plane is gone for longer than a restart takes (moved,
	// decommissioned), and the usual sequence keeps a fleet from probing it
	// every few seconds without end.
	recentLossWindow = 10 * time.Minute
	// recentLossMax caps the wait while the loss is recent: the sequence is
	// 1, 2, 4, 5, 5 … s, each drawn from its upper half.
	recentLossMax = 5 * time.Second
)

// reconnectPolicy is the ctrl connection's reconnect schedule.
type reconnectPolicy struct {
	backoff *backoff
	// lostAt is when the last session served for servedBeforeFastReconnect
	// ended; zero when none has.
	lostAt time.Time
	// random draws in [0, n); nil is math/rand.
	random func(int64) int64
}

func newReconnectPolicy() *reconnectPolicy {
	return &reconnectPolicy{backoff: newBackoff(time.Second, 30*time.Second)}
}

func (p *reconnectPolicy) draw(n time.Duration) time.Duration {
	if n <= 0 {
		return 0
	}
	if p.random != nil {
		return time.Duration(p.random(int64(n)))
	}
	return time.Duration(rand.Int64N(int64(n)))
}

// next is the wait before the next ctrl connect after a connection that
// ended at now with err. registered says the server accepted it (it sent
// Registered), served for how long. In this order:
//
//   - A connect the server refused to come back later (a 503 or 429 that
//     says so, conn.RetryLaterDelay) waits what the server said and starts
//     the sequence again: the control plane opens when it says.
//   - A session served for servedBeforeFastReconnect is a loss: the agent
//     redials within fastReconnectWindow and the sequence starts again,
//     however long the outage before it was.
//   - A session dropped sooner after the server accepted it climbs the
//     sequence, so a server that accepts and drops at once is not
//     redialled in a loop.
//   - A connect that got no answer from the control plane (no HTTP answer,
//     or a 5xx with neither Retry-After nor a refusal code), within
//     recentLossWindow of a loss, waits at most recentLossMax. Any other
//     failure climbs the usual 1, 2, 4 … 30 s: one the control plane
//     answered and refused (an authentication refusal, a state an operator
//     has to end, conn.ControlPlaneAnswered), or one long after a loss.
func (p *reconnectPolicy) next(now time.Time, registered bool, served time.Duration, err error) time.Duration {
	if d, ok := conn.RetryLaterDelay(err); ok {
		p.backoff.reset()
		return d
	}
	if registered && served >= servedBeforeFastReconnect {
		p.lostAt = now
		p.backoff.reset()
		return p.draw(fastReconnectWindow)
	}
	d := p.backoff.next()
	if registered || conn.ControlPlaneAnswered(err) || p.lostAt.IsZero() || now.Sub(p.lostAt) >= recentLossWindow {
		return d
	}
	d = min(d, recentLossMax)
	return d/2 + p.draw(d/2+1)
}
