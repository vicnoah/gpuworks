//go:build linux && dqlite

package app

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/coder/websocket"

	"gpuworks.ai/gpuworks/internal/server/bus"
	"gpuworks.ai/gpuworks/internal/server/cluster"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// Seen on the soak cluster at slow-storage@160ms (S17: a follower cut from
// both peers on the database and member route ports; S19: one member cut
// from the leader): the agents the cut member F relayed came back only when
// the cut healed, 64 s into a 60 s cut and 155 s into a 180 s one, and every
// chat to their nodes failed meanwhile. The leader ended the relayed sessions
// as relay_lost within 4 s (ADR 0110 decision 10.1); the agents' own
// connections stayed on F, which kept its relay retrying the leader, so their
// data lanes, redialled through the other members, were turned away as
// stale_session over and over.
//
// F is to end the sessions it relays once its route to the leader stays down
// (ADR 0106 decision 5, ADR 0110 decision 10.3). In the minority F also loses
// its view of the leader: its observation ages out about as soon as the
// route is judged down, and the probe loop took that for "no leader to
// forward to" and dropped the verdict, so the sessions were never ended. An
// observation that ages out is not a new leader: the verdict on the route to
// the leader last observed stands, and so does the drop.
//
// Three real database members at slow-storage@160ms. F is cut off on the
// database port: its database process is stopped, so its peers hear nothing
// from it, and F's own leader lookups, which dial the other members'
// database ports, go unanswered. Every route out of F drops its packets. The
// cut lands just after one of F's probes of the leader succeeded, the latest
// point for the verdict. The agent dials an entry that sends new connections
// to F until the cut and to the leader after it, as a load balancer that
// marks F down: the connection already on F stays there, as with HAProxy
// without on-marked-down shutdown-sessions.
//
//	GPUWORKS_DQLITE_BIN=<gpuworks-dqlite> GPUWORKS_TEST_STRICT=1 CGO_ENABLED=0 \
//	  go test -tags=dqlite,nosqlite3 ./internal/server/app -count=1 -run '^TestAMinorityMemberHandsItsRelayedAgentsBack$'
func TestAMinorityMemberHandsItsRelayedAgentsBack(t *testing.T) {
	requireChainDatabaseHelper(t)
	previous := cluster.ProcessStorageTier()
	t.Cleanup(func() { cluster.UseStorageTier(previous) })
	cluster.UseStorageTier("slow-storage@160ms")
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Minute)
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
	signer, _ := memberAdminSession(t, stores[first], "member-minority-relay")
	node, nodeToken, err := stores[first].CreateNodePending("minority-relay")
	if err != nil {
		t.Fatal(err)
	}
	lines := &hubLines{}
	c := newOpsCluster(t, ctx, databases, stores, signer, slog.New(lines))
	// F is a member that does not lead; every route out of it goes through a
	// proxy that can drop its packets.
	var f uint64
	for _, id := range c.order {
		if id != c.leader {
			f = id
			break
		}
	}
	follower := c.members[f].runtime.forward
	var majority []*cluster.Database
	var routes []*cutProxy
	for _, db := range databases {
		if db.ID == f {
			continue
		}
		majority = append(majority, db)
		p := newCutProxy(t, c.members[db.ID].route.Addr().String())
		follower.SetMemberRoute(db.ID, p.addr())
		routes = append(routes, p)
	}
	// leading is the member that leads now, as the majority's databases say;
	// the database may elect on its own under load, before or after the cut,
	// and the agent's session belongs on whichever member leads.
	leading := func() uint64 { return opsLeader(t, ctx, majority) }
	attached := func() bool {
		now := leading()
		return now != f && c.members[now].hub.Online(node.UUID) && c.members[now].hub.DataLaneState(node.UUID) == "attached"
	}
	entry := newSwitchingEntry(t, c.members[f].public.URL)
	agent := &opsAgentHandlers{}
	runOpsAgent(t, entry.server.URL, node.UUID, nodeToken, agent)
	leaderChangeEventually(t, "the agent's session on the member that leads, through F's relay", func() bool {
		if leading() == f {
			// An election gave F the lead: move it away, F must relay.
			leaderChangeTransfer(t, ctx, databases, 0, f, majority[0].ID)
			return false
		}
		return attached() && follower.agents.relay.Count() >= 1
	})

	// Cut just after a probe of the leader's route succeeded: the latest
	// point for the verdict.
	leader := leading()
	probed := follower.reach.Load()
	leaderChangeEventually(t, "a probe of the leader's route", func() bool {
		reach := follower.reach.Load()
		return reach != probed && reach != nil && reach.leader == leader && reach.failures == 0
	})
	entry.target.Store(c.members[leader].public.URL)
	helper := stopDatabaseProcess(t, databases, f)
	c.members[f].databaseCut.Store(true)
	for _, p := range routes {
		p.setCut(true)
	}
	cut := time.Now()
	connects := agent.connects.Load()

	// The leader's own check (ADR 0110 decision 10.1): a ping every 1 s, 3 s
	// without an answer.
	ended := lines.wait(t, 30*time.Second, func(l hubLine) bool {
		return l.member != f && l.message == "agent disconnected" && l.reason == "relay_lost"
	})
	if late := ended.Sub(cut); late > 6*time.Second {
		t.Errorf("the leader ended the relayed session %s after the cut, want at most 6 s", late.Round(time.Millisecond))
	}

	// F ends what it relays and the agent comes back through the entry. F
	// judges the route down on its second failed probe: the first starts at
	// most one interval after the last success and each waits out its
	// timeout. It ends the sessions on that verdict, but no earlier than one
	// leader freshness window after the first failed probe started (ADR 0110
	// decision 10.3). Then 2 s for the agent to dial the entry and register.
	tier := cluster.ProcessStorageTier()
	interval, timeout := tier.Stretch(memberReachInterval), tier.Stretch(memberReachTimeout)
	judged := interval + time.Duration(memberReachFailuresDown-1)*max(interval, timeout) + timeout
	bound := max(judged, interval+memberReachDropAfter()) + 2*time.Second
	back := waitUntil(cut.Add(bound+20*time.Second), func() bool {
		return attached() && agent.connects.Load() > connects && follower.agents.relay.Count() == 0
	})
	if !back {
		_, known := follower.observedLeader()
		t.Fatalf("the agent F relayed was not back on the leader %s after the cut (bound %s): F relays %d, F knows a leader %t, F's verdict %+v, agent connections %d -> %d; hub lines:\n%s",
			time.Since(cut).Round(time.Millisecond), bound, follower.agents.relay.Count(), known, follower.reach.Load(),
			connects, agent.connects.Load(), strings.Join(lines.strings(), "\n"))
	}
	if took := time.Since(cut); took > bound {
		t.Errorf("the agent F relayed was back on the leader %s after the cut, want at most %s; lines since the cut:\n%s", took.Round(time.Millisecond), bound, strings.Join(lines.since(cut), "\n"))
	}

	// While cut, F holds no new agent connection either: the entry may still
	// send one there before it marks F down.
	if status := dialAgentStatus(t, c.members[f].public.URL); status != http.StatusServiceUnavailable {
		t.Errorf("a new agent connection to the cut member was answered %d, want 503", status)
	}

	helper.resume()
	c.members[f].databaseCut.Store(false)
	for _, p := range routes {
		p.setCut(false)
	}
	leaderChangeEventually(t, "F observing the leader again after the cut", func() bool {
		observed, known := follower.observedLeader()
		return known && observed == leading()
	})
}

// switchingEntry is an entry layer in front of the members: it sends each new
// connection to target, and leaves the connections it already passed where
// they are.
type switchingEntry struct {
	server *httptest.Server
	target atomic.Value // string
}

func newSwitchingEntry(t *testing.T, target string) *switchingEntry {
	t.Helper()
	e := &switchingEntry{}
	e.target.Store(target)
	proxy := &httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) {
			to, _ := url.Parse(e.target.Load().(string))
			r.SetURL(to)
			r.Out.Host = r.In.Host
		},
	}
	e.server = httptest.NewServer(proxy)
	t.Cleanup(e.server.Close)
	return e
}

// stoppedDatabase is a member's database process stopped by SIGSTOP.
type stoppedDatabase struct {
	pid     int
	resumed sync.Once
}

// stopDatabaseProcess stops the database process of member id: it answers
// neither its peers nor its own server until resumed, as a member whose
// database port is cut off. It is resumed when the test ends, before the
// database is closed.
func stopDatabaseProcess(t *testing.T, databases []*cluster.Database, id uint64) *stoppedDatabase {
	t.Helper()
	var address string
	for _, db := range databases {
		if db.ID == id {
			address = db.Address
		}
	}
	pid := 0
	entries, _ := os.ReadDir("/proc")
	for _, e := range entries {
		cmdline, err := os.ReadFile(filepath.Join("/proc", e.Name(), "cmdline"))
		if err != nil {
			continue
		}
		args := strings.Split(string(bytes.TrimRight(cmdline, "\x00")), "\x00")
		if i := slices.Index(args, "--address"); i >= 0 && i+1 < len(args) && args[i+1] == address && slices.Contains(args, "--dir") {
			if pid != 0 {
				t.Fatalf("two database processes serve %s", address)
			}
			pid, _ = strconv.Atoi(e.Name())
		}
	}
	if pid == 0 {
		t.Fatalf("no database process serves member %d at %s", id, address)
	}
	if err := syscall.Kill(pid, syscall.SIGSTOP); err != nil {
		t.Fatal(err)
	}
	s := &stoppedDatabase{pid: pid}
	t.Cleanup(s.resume)
	return s
}

func (s *stoppedDatabase) resume() {
	s.resumed.Do(func() { _ = syscall.Kill(s.pid, syscall.SIGCONT) })
}

// dialAgentStatus is the status a new agent control connection to base gets.
func dialAgentStatus(t *testing.T, base string) int {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	//nolint:bodyclose // coder/websocket.Dial owns handshake bodies.
	ws, resp, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(base, "http")+agentConnectPath+"?lane=ctrl", nil)
	if err == nil {
		_ = ws.CloseNow()
		return http.StatusSwitchingProtocols
	}
	if resp != nil {
		return resp.StatusCode
	}
	t.Fatalf("agent dial to %s: %v", base, err)
	return 0
}

func waitUntil(deadline time.Time, done func() bool) bool {
	for !done() {
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(20 * time.Millisecond)
	}
	return true
}

// hubLines keeps every line the members log, with the member that logged it
// and when, for the test to wait on one and for a failure to show them.
type hubLines struct {
	mu    sync.Mutex
	all   []hubLine
	attrs []slog.Attr
	root  *hubLines
}

type hubLine struct {
	at              time.Time
	member          uint64
	message, reason string
	text            string
}

func (h *hubLines) Enabled(context.Context, slog.Level) bool { return true }
func (h *hubLines) Handle(_ context.Context, r slog.Record) error {
	root := h
	if h.root != nil {
		root = h.root
	}
	line := hubLine{at: time.Now(), message: r.Message}
	text := []string{r.Time.Format("15:04:05.000"), r.Level.String(), r.Message}
	add := func(a slog.Attr) bool {
		text = append(text, a.Key+"="+a.Value.String())
		switch a.Key {
		case "member":
			line.member, _ = strconv.ParseUint(a.Value.String(), 10, 64)
		case "reason":
			line.reason = a.Value.String()
		}
		return true
	}
	for _, a := range h.attrs {
		add(a)
	}
	r.Attrs(add)
	line.text = strings.Join(text, " ")
	root.mu.Lock()
	defer root.mu.Unlock()
	if len(root.all) < 20000 {
		root.all = append(root.all, line)
	}
	return nil
}
func (h *hubLines) WithAttrs(attrs []slog.Attr) slog.Handler {
	root := h
	if h.root != nil {
		root = h.root
	}
	return &hubLines{root: root, attrs: append(slices.Clone(h.attrs), attrs...)}
}
func (h *hubLines) WithGroup(string) slog.Handler { return h }

// wait returns when the first line that match accepts was logged.
func (h *hubLines) wait(t *testing.T, within time.Duration, match func(hubLine) bool) time.Time {
	t.Helper()
	deadline := time.Now().Add(within)
	for {
		h.mu.Lock()
		for _, l := range h.all {
			if match(l) {
				h.mu.Unlock()
				return l.at
			}
		}
		h.mu.Unlock()
		if time.Now().After(deadline) {
			t.Fatalf("no such line within %s; lines:\n%s", within, strings.Join(h.strings(), "\n"))
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// since is every line logged from at on, but the HTTP request lines.
func (h *hubLines) since(at time.Time) []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []string
	for _, l := range h.all {
		if !l.at.Before(at) && !strings.Contains(l.text, "http request") {
			out = append(out, fmt.Sprintf("+%s %s", l.at.Sub(at).Round(time.Millisecond), l.text))
		}
	}
	return out
}

func (h *hubLines) strings() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]string, 0, len(h.all))
	for _, l := range h.all {
		if strings.Contains(l.text, "http request") {
			continue
		}
		out = append(out, l.text)
	}
	return out
}
