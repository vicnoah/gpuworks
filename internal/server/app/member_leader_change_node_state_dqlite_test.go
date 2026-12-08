//go:build linux && dqlite

package app

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/server/bus"
	"gpuworks.ai/gpuworks/internal/server/cluster"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// A leader change moves every agent session to the new leader while the
// agent stays connected (the relay re-attaches it). When no member writes
// the node offline, its state must not read offline meanwhile: not through
// any member's API, and not in the stored state placement reads once the
// session is on the new leader.
//
// The test also samples the deployment of a running instance on the node. A
// member that serves a read without the agent's session in its hub shows the
// node connecting (ADR 0074 decision 2); the deployment keeps running there
// (the ADR 0074 amendment of 2026-12-04), so under the same condition as the
// node it must never read offline either.
//
// The leader moves by the database's own transfer, three times in a row, for
// each member the agent may dial: the leader, the follower the lead moves to,
// and a follower the lead never reaches. While it moves, every member's node
// read is sampled.
//
// No member writes the node offline during the moves (ADR 0110 decision 11,
// GWKS-746). The old leader's session ends in one of three ways, none of
// which writes: leader_changed when the old leader observes the new one
// first (decision 2); leader_changed too when its own relay, which runs the
// session in-process, moves the agent first (decision 11, the in-process
// relay); and for an agent that dialled another member, a member-route
// session whose connection ended (decision 11). Before decision 11 the relay
// moving first ended the session as session_closed, which wrote the node
// offline. The test watches every member's store for an offline write.
//
// A session ended during its handshake (the lead moves again while the relay
// re-attaches: the hub registers it, then fails to send Registered) leaves
// its hub through the same deregister but logs no "agent disconnected" line,
// so the test counts sessions by their leaving the table (the hub's
// session-gone sink), not by that line. Counting that line is what made an
// earlier version wait forever. Under load the database may also elect on
// its own between moves; the test follows the member that leads.
//
//	GPUWORKS_DQLITE_BIN=<gpuworks-dqlite> GPUWORKS_TEST_STRICT=1 CGO_ENABLED=0 \
//	  go test -tags=dqlite,nosqlite3 ./internal/server/app -count=1 -run '^TestALeaderChangeNeverShowsTheRelayedNodeOffline$'
func TestALeaderChangeNeverShowsTheRelayedNodeOffline(t *testing.T) {
	requireChainDatabaseHelper(t)
	for _, dials := range []string{"leader", "next leader", "other follower"} {
		t.Run("agent dials the "+dials, func(t *testing.T) { leaderChangeNodeState(t, dials) })
	}
}

func leaderChangeNodeState(t *testing.T, dials string) {
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	databases := removalDatabases(t, ctx)
	stores := map[uint64]*store.Store{}
	for _, db := range databases {
		st, err := store.OpenReplicated(ctx, db.SQL, db.Scheduling, bus.New(), store.ReplicatedBackend())
		if err != nil {
			t.Fatal(err)
		}
		stores[db.ID] = st
	}
	first := leaderChangeSchema(t, ctx, databases, stores)
	signer, token := memberAdminSession(t, stores[first], "member-leader-change")
	node, nodeToken, err := stores[first].CreateNodePending("gwks-460-move")
	if err != nil {
		t.Fatal(err)
	}
	dep, _, _ := opsDeployment(t, stores[first], node.ID, 1)
	ends := &sessionEnds{}
	c := newOpsCluster(t, ctx, databases, stores, signer, slog.New(ends))
	// gone counts, per member, the agent sessions its hub took out of its
	// table, through the hub's own sink for a session's end.
	gone := map[uint64]*atomic.Int64{}
	for id, m := range c.members {
		gone[id] = new(atomic.Int64)
		m.hub.SetCardCheckSinks(nil, func(string) { gone[id].Add(1) })
	}
	writes := watchOfflineWrites(t, stores, node.UUID)
	var next, other uint64
	for _, id := range c.order {
		switch {
		case id == first:
		case next == 0:
			next = id
		default:
			other = id
		}
	}
	dialed := map[string]uint64{"leader": first, "next leader": next, "other follower": other}[dials]
	agent := &opsAgentHandlers{}
	runOpsAgent(t, c.members[dialed].public.URL, node.UUID, nodeToken, agent)
	holds := func(id uint64) bool {
		return c.members[id].hub.Online(node.UUID) && c.members[id].hub.DataLaneState(node.UUID) == "attached"
	}
	// An election under load may move the lead before the agent attaches.
	leaderChangeEventually(t, "the agent's session on the member that leads", func() bool {
		if now := opsLeader(t, ctx, databases); holds(now) {
			first = now
			return true
		}
		return false
	})
	if next == first {
		// The lead went to the member the moves were to start with: move it
		// to one of the other two instead.
		next = c.order[slices.IndexFunc(c.order, func(id uint64) bool { return id != first })]
	}

	var reads sync.Map // "node <state>" or "deployment <runtime_state>", with the answering member -> *atomic.Int64
	var offline, deploymentOffline atomic.Pointer[string]
	var leader, previous atomic.Uint64
	leader.Store(first)
	answeredBy := func(id uint64) string {
		switch id {
		case 0:
			return "no member"
		case leader.Load():
			return "the leader"
		case previous.Load():
			return "the old leader"
		}
		return "a follower"
	}
	sample, stop := context.WithCancel(ctx)
	var samplers sync.WaitGroup
	count := func(what string) {
		n, _ := reads.LoadOrStore(what, new(atomic.Int64))
		n.(*atomic.Int64).Add(1)
	}
	for _, id := range c.order {
		url := c.members[id].public.URL + "/api/v1/nodes/" + node.UUID
		deployment := c.members[id].public.URL + fmt.Sprintf("/api/v1/deployments/%d", dep)
		samplers.Go(func() {
			for sample.Err() == nil {
				if state, servedBy := leaderChangeRead(sample, deployment, token, "runtime_state"); state != "" {
					count(fmt.Sprintf("deployment %s from %s", state, answeredBy(servedBy)))
					if state == "offline" {
						what := fmt.Sprintf("a deployment read through member %d, answered by member %d, said offline at %s", id, servedBy, time.Now().Format("15:04:05.000"))
						deploymentOffline.CompareAndSwap(nil, &what)
					}
				}
				if state, servedBy := leaderChangeRead(sample, url, token, "state"); state != "" {
					count(fmt.Sprintf("node %s from %s", state, answeredBy(servedBy)))
					if state == store.NodeStateOffline {
						what := fmt.Sprintf("a read through member %d, answered by member %d, said offline at %s", id, servedBy, time.Now().Format("15:04:05.000"))
						offline.CompareAndSwap(nil, &what)
					}
				}
				time.Sleep(10 * time.Millisecond)
			}
		})
	}
	defer func() { stop(); samplers.Wait() }()

	// left counts the sessions each member's hub took out of its table, as of
	// when the agent's session was last seen there: a session ended in its
	// handshake (a leader change while the relay re-attaches) leaves through
	// the same deregister, but logs no "agent disconnected" line.
	left := map[uint64]int64{first: gone[first].Load()}
	for move, to := range []uint64{next, first, next} {
		from := leader.Load()
		logged := len(ends.list())
		from = leaderChangeTransfer(t, ctx, databases, move, from, to)
		previous.Store(from)
		leader.Store(to)
		// Under load the database may elect again on its own; the session
		// follows whichever member leads, and so does the test.
		leaderChangeEventually(t, fmt.Sprintf("move %d: the agent's session on the member that leads (asked for %d)", move, to), func() bool {
			now := opsLeader(t, ctx, databases)
			if holds(now) {
				to = now
				return true
			}
			return false
		})
		leader.Store(to)
		if to == from {
			t.Logf("move %d: an election gave the lead back to %d; no session moved", move, from)
			continue
		}
		left[to] = gone[to].Load()
		// The old leader's session has ended and left its hub's table, and
		// what its end writes is written: the session-gone sink runs last in
		// deregister, after any offline write.
		if !leaderChangeWithin(90*time.Second, func() bool {
			return gone[from].Load() > left[from] && !c.members[from].hub.Online(node.UUID)
		}) {
			observed := map[uint64]string{}
			for id, m := range c.members {
				l, known := m.runtime.forward.observedLeader()
				observed[id] = fmt.Sprintf("leader=%d known=%t held=%t sessions=%d gone=%d relays=%d", l, known, m.hub.Online(node.UUID), m.hub.SessionCount(), gone[id].Load(), m.runtime.forward.agents.relay.Count())
			}
			t.Fatalf("move %d from %d to %d: the old leader's session did not leave its table within 90 s (%v); hub lines:\n%s", move, from, to, observed, strings.Join(ends.lines(), "\n"))
		}
		if len(ends.list()) == logged {
			t.Logf("move %d: the session on member %d left its table without an \"agent disconnected\" line: it ended in its handshake, before serveSession", move, from)
		}
		stored, err := stores[to].NodeByUUID(node.UUID)
		if err != nil {
			t.Fatal(err)
		}
		if stored.State != store.NodeStateOnline {
			t.Errorf("move %d to member %d: the stored state is %q while member %d holds the agent's session (offline writes: %s)", move, to, stored.State, to, writes)
		}
	}
	stop()
	samplers.Wait()
	counts := map[string]int64{}
	// Keys name who answered: the member the test last moved the lead to, the
	// one it moved it from, or another.
	reads.Range(func(k, v any) bool { counts[k.(string)] = v.(*atomic.Int64).Load(); return true })
	t.Logf("node reads during the moves: %v; sessions that logged an end: %s; offline writes: %s; agent connections: %d", counts, ends.String(), writes, agent.connects.Load())
	if n := writes.coalesced(); n != 0 {
		t.Errorf("%d node events were coalesced on a member's bus: whether a session end wrote offline is not known", n)
	}
	if n := writes.count(); n != 0 {
		t.Errorf("a member wrote the node offline during the moves: %s; the session ends were %s", writes, ends.String())
	}
	for _, what := range []*string{deploymentOffline.Load(), offline.Load()} {
		if what != nil {
			t.Errorf("%s (offline writes: %s, reads %v)", *what, writes, counts)
		}
	}
	if n := agent.connects.Load(); n != 1 {
		t.Errorf("the agent connected %d times; a leader change must not make it reconnect", n)
	}
}

// leaderChangeRead is one GET of url: the value of the field named key in the
// answer (or the status, when it is not 200) and the member that answered.
// leaderChangeSchema creates the schema through the member that leads and
// returns it. A leader change while the migrations run ends the statement
// with "bad connection", or leaves the store looking for a leader it no longer
// finds; the migrations are versioned, so each attempt gets 20 s and they are
// run again on the member that leads then, for up to two minutes.
func leaderChangeSchema(t *testing.T, ctx context.Context, databases []*cluster.Database, stores map[uint64]*store.Store) uint64 {
	t.Helper()
	deadline := time.Now().Add(2 * time.Minute)
	for {
		leader := opsLeader(t, ctx, databases)
		attempt, cancel := context.WithTimeout(ctx, 20*time.Second)
		err := stores[leader].InitializeSchema(attempt)
		cancel()
		if err == nil {
			if now := opsLeader(t, ctx, databases); now != leader {
				continue
			}
			return leader
		}
		if time.Now().After(deadline) {
			t.Fatalf("create the schema on member %d: %v", leader, err)
		}
		t.Logf("create the schema on member %d: %v; again on the member that leads", leader, err)
		time.Sleep(500 * time.Millisecond)
	}
}

// leaderChangeTransfer moves the lead from from to to with the database's own
// transfer and returns the member it moved it from. The helper refuses a
// transfer it cannot make now ("leadership transfer failed"), as when the
// target's log lags or an election is under way; that is retried for up to 10
// s, from whichever member leads at the time.
func leaderChangeTransfer(t *testing.T, ctx context.Context, databases []*cluster.Database, move int, from, to uint64) uint64 {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		db := databases[slices.IndexFunc(databases, func(d *cluster.Database) bool { return d.ID == from })]
		err := db.Transfer(ctx, to)
		if err == nil {
			return from
		}
		if time.Now().After(deadline) {
			t.Fatalf("move %d: transfer the lead from %d to %d: %v", move, from, to, err)
		}
		time.Sleep(500 * time.Millisecond)
		if now := opsLeader(t, ctx, databases); now == to {
			return from
		} else if now != from {
			from = now
		}
	}
}

// leaderChangeWithin reports whether done holds within d.
func leaderChangeWithin(d time.Duration, done func() bool) bool {
	deadline := time.Now().Add(d)
	for !done() {
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(20 * time.Millisecond)
	}
	return true
}

// leaderChangeEventually is opsEventually with room for a loaded machine: a
// session's end drains its reports before it leaves the table.
func leaderChangeEventually(t *testing.T, what string, done func() bool) {
	t.Helper()
	deadline := time.Now().Add(90 * time.Second)
	for !done() {
		if time.Now().After(deadline) {
			t.Fatalf("never: %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func leaderChangeRead(ctx context.Context, url, token, key string) (string, uint64) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", 0
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := chainClient.Do(req)
	if err != nil {
		return "", 0
	}
	defer resp.Body.Close()
	servedBy, _ := strconv.ParseUint(resp.Header.Get(chainServedByHeader), 10, 64)
	if resp.StatusCode != http.StatusOK {
		return fmt.Sprintf("http %d", resp.StatusCode), servedBy
	}
	var view map[string]any
	if json.NewDecoder(resp.Body).Decode(&view) != nil {
		return "undecodable", servedBy
	}
	value, _ := view[key].(string)
	return value, servedBy
}

// sessionEnds records the reason of each "agent disconnected" line the hubs
// log, to say which end the old leader's session took, and keeps every hub
// line about the agent's sessions, with the member that logged it, for a
// failure to show.
type sessionEnds struct {
	mu      sync.Mutex
	reasons []string
	trace   []string
	attrs   []slog.Attr
	root    *sessionEnds
}

func (e *sessionEnds) Enabled(context.Context, slog.Level) bool { return true }
func (e *sessionEnds) Handle(_ context.Context, r slog.Record) error {
	root := e
	if e.root != nil {
		root = e.root
	}
	line := []string{r.Time.Format("15:04:05.000"), r.Level.String(), r.Message}
	reason := ""
	add := func(a slog.Attr) bool {
		line = append(line, a.Key+"="+a.Value.String())
		if a.Key == "reason" {
			reason = a.Value.String()
		}
		return true
	}
	for _, a := range e.attrs {
		add(a)
	}
	r.Attrs(add)
	root.mu.Lock()
	defer root.mu.Unlock()
	if r.Message == "agent disconnected" {
		root.reasons = append(root.reasons, reason)
	}
	if len(root.trace) < 5000 {
		root.trace = append(root.trace, strings.Join(line, " "))
	}
	return nil
}
func (e *sessionEnds) WithAttrs(attrs []slog.Attr) slog.Handler {
	root := e
	if e.root != nil {
		root = e.root
	}
	return &sessionEnds{root: root, attrs: append(slices.Clone(e.attrs), attrs...)}
}
func (e *sessionEnds) WithGroup(string) slog.Handler { return e }

// lines is every hub line kept so far.
func (e *sessionEnds) lines() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.trace)
}

func (e *sessionEnds) String() string { return "[" + strings.Join(e.list(), " ") + "]" }

func (e *sessionEnds) list() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.reasons)
}

// offlineWrites watches every member's store for a write of the node's state
// as offline: what ADR 0110 decision 2 forbids for leader_changed and decision
// 3.5 (not implemented) for an end where the agent's session no longer is.
type offlineWrites struct {
	mu   sync.Mutex
	seen []string
	subs []*bus.Subscription
}

// watchOfflineWrites subscribes to each store's node events, with room for
// every event a run publishes, and stops at the end of the test.
func watchOfflineWrites(t *testing.T, stores map[uint64]*store.Store, nodeUUID string) *offlineWrites {
	t.Helper()
	w := &offlineWrites{}
	var drains sync.WaitGroup
	done := make(chan struct{})
	for id, st := range stores {
		sub := st.Bus.Subscribe(1<<14, "node")
		w.subs = append(w.subs, sub)
		drains.Go(func() {
			for {
				select {
				case <-done:
					return
				case e := <-sub.C():
					if e.Key == nodeUUID && e.Reason == "state:"+store.NodeStateOffline {
						w.mu.Lock()
						w.seen = append(w.seen, fmt.Sprintf("member %d at %s", id, time.Now().Format("15:04:05.000")))
						w.mu.Unlock()
					}
				}
			}
		})
	}
	t.Cleanup(func() {
		close(done)
		drains.Wait()
		for _, sub := range w.subs {
			sub.Close()
		}
	})
	return w
}

func (w *offlineWrites) count() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.seen)
}

// coalesced is how many events the subscriptions merged so far.
func (w *offlineWrites) coalesced() int64 {
	var n int64
	for _, sub := range w.subs {
		n += sub.CoalescedCount()
	}
	return n
}

func (w *offlineWrites) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.seen) == 0 {
		return "none"
	}
	return "offline writes by " + strings.Join(w.seen, ", ")
}
