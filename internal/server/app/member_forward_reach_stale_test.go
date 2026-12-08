//go:build linux && dqlite

package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/proto"
)

// An observation that ages out is not a new leader (ADR 0106 decision 5):
// while a member observes no leader, the verdict on its route to the leader
// it last observed stands, and so does what follows from it. These tests
// pin the three ways a stale observation meets the route: the route cut
// (the minority member), the route carrying (this member's own database
// stalled), and a new leader observed before the relayed sessions are due to
// end (an election after a leader kill).

// staleObservation makes m stop observing any leader and waits until its
// last observation has aged out.
func staleObservation(t *testing.T, m *forwardMember) {
	t.Helper()
	m.leader.Store(0)
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if _, known := m.forward.observedLeader(); !known {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the leader observation did not age out")
		}
	}
}

func waitVerdict(t *testing.T, m *forwardMember, leader uint64, verdict string, within time.Duration) {
	t.Helper()
	for deadline := time.Now().Add(within); probedVerdict(m, leader) != verdict; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("the verdict on the route to %d is %s after %s, want %s", leader, probedVerdict(m, leader), within, verdict)
		}
	}
}

// A follower cut into the minority loses its view of the leader about as
// soon as its route to the leader is judged down. The verdict on the route
// to the leader last observed is still made, the agent sessions relayed to
// it are still ended, and a new agent connection is refused (503
// no_known_leader, the code business gets without a known leader) rather
// than held until the cut heals. Readiness without a known leader stays as
// it is (ADR 0106 decision 2).
func TestAStaleLeaderObservationKeepsTheRouteVerdict(t *testing.T) {
	c := newForwardCluster(t, 1, 2)
	proxy := newCutProxy(t, c.members[1].route.Addr().String())
	c.members[2].forward.SetMemberRoute(1, proxy.addr())
	follower := c.members[2]
	relayAgentsThrough(follower, &fakeLeaderSessions{})
	c.lead(1)
	agent, _ := dialAgent(t, follower)
	if !agent.connected(memberReachInterval) {
		t.Fatal("a relayed agent session was ended while the route to the leader carried")
	}

	// The observation ages out first, then the route is judged down.
	staleObservation(t, follower)
	proxy.setCut(true)
	if verdict := probedVerdict(follower, 1); verdict == "down" {
		t.Fatal("the route was judged down before the observation aged out; the test needs the other order")
	}
	waitVerdict(t, follower, 1, "down", 20*time.Second)
	if agent.connected(memberReachDropAfter() + 2*time.Second) {
		t.Fatal("the relayed agent session stayed open on a member with no known leader and its route to the last one down")
	}
	// The agent sees its connection close before the relay leaves the table.
	for deadline := time.Now().Add(10 * time.Second); follower.forward.agents.relay.Count() != 0; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("the follower still relays %d agent sessions", follower.forward.agents.relay.Count())
		}
	}
	if status := dialAgentStatus(t, follower.public.URL); status != http.StatusServiceUnavailable {
		t.Fatalf("a new agent connection with no known leader and the route to the last one down was answered %d, want 503", status)
	}
	rec := httptest.NewRecorder()
	follower.forward.wrap(http.NotFoundHandler()).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, agentConnectPath+"?lane=ctrl", nil))
	if got := rec.Header().Get(businessRefusalHeader); rec.Code != http.StatusServiceUnavailable || got != refusalNoKnownLeader {
		t.Fatalf("the refused agent connection = %d %q, want 503 %s", rec.Code, got, refusalNoKnownLeader)
	}
	if status, refusal := readyz(t, follower); status != http.StatusOK {
		t.Fatalf("readyz without a known leader = %d %q; it stays as it is", status, refusal)
	}

	// The same leader observed again with the route carrying: ready, and
	// agents relayed again.
	proxy.setCut(false)
	follower.leader.Store(1)
	waitReadyz(t, follower, http.StatusOK, "", 20*time.Second)
	waitVerdict(t, follower, 1, "up", 20*time.Second)
	again, _ := dialAgent(t, follower)
	if !again.connected(memberReachInterval) {
		t.Fatal("an agent relayed after the route came back was ended")
	}
}

// A member whose own database stalls stops observing the leader while its
// route to the leader carries on. That is not a reason to end what it
// relays: the verdict stays up, and the relayed session stays open past the
// window in which a down route would have ended it (ADR 0109 decision 2:
// staleness alone does not move a relay).
func TestAStaleObservationWithACarryingRouteKeepsTheRelayedSessions(t *testing.T) {
	c := newForwardCluster(t, 1, 2)
	follower := c.members[2]
	relayAgentsThrough(follower, &fakeLeaderSessions{})
	c.lead(1)
	agent, _ := dialAgent(t, follower)
	staleObservation(t, follower)
	if !agent.connected(2*memberReachInterval + memberReachDropAfter()) {
		t.Fatal("a relayed agent session was ended while the route to the leader last observed carried")
	}
	if verdict := probedVerdict(follower, 1); verdict != "up" {
		t.Fatalf("the verdict on a carrying route to the leader last observed is %s, want up", verdict)
	}
	if n := follower.forward.agents.relay.Count(); n != 1 {
		t.Fatalf("the follower relays %d agent sessions, want 1", n)
	}
}

// A leader is killed and the follower's observation ages out before the
// election ends. A new leader observed before the relayed sessions are due
// to end starts a new verdict: the relay moves the session to it, and the
// session is never ended (ADR 0106 decision 5).
func TestANewLeaderAfterAStaleObservationKeepsTheRelayedSessions(t *testing.T) {
	c := newForwardCluster(t, 2, 3)
	follower := c.members[2]
	old := newFakeLeaderRoute(t, c, 9, http.StatusNoContent, "")
	follower.forward.SetMemberRoute(9, old.addr)
	relayAgentsThrough(follower, &fakeLeaderSessions{})
	c.lead(9)
	agent, _ := dialAgent(t, follower)
	old.waitProbes(t, 1)

	staleObservation(t, follower)
	old.kill()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if reach := follower.forward.reach.Load(); reach != nil && reach.leader == 9 && reach.failures > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the follower did not probe the leader it last observed once that leader was killed")
		}
	}
	follower.leader.Store(3)
	c.members[3].leader.Store(3)
	if !agent.connected(memberReachDropAfter() + 2*time.Second) {
		t.Fatal("the relayed agent session was ended although a new leader was observed in time; the relay should have moved it")
	}
	if n := follower.forward.agents.relay.Count(); n != 1 {
		t.Fatalf("the follower relays %d agent sessions after the election, want 1", n)
	}
}

// A clock verdict stands while no leader is observed (ADR 0109 decision 12):
// probing the leader last observed does not move the window, so a member
// closed for its clock and then cut into the minority does not forget the
// verdict and reopen readiness on probes that get no sample.
func TestAStaleObservationDoesNotAgeTheClockVerdict(t *testing.T) {
	f := routedForward(t, 2, closedPort(t))
	f.observed.Store(&memberLeaderObservation{leader: 2, at: time.Now().Add(-time.Hour)})
	before := feedMemberClock(t, nil, 2, repeatOffset(40*time.Second, 3)...)
	f.clock.Store(before)
	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	readyz := func() (int, string) {
		rec := httptest.NewRecorder()
		f.wrap(ok).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/readyz", nil))
		return rec.Code, rec.Header().Get(proto.RefusalHeader)
	}
	if code, refusal := readyz(); code != http.StatusServiceUnavailable || refusal != refusalClockSkew {
		t.Fatalf("readyz with a closed clock verdict = %d %q, want 503 clock_skew", code, refusal)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); f.probeLeaderRoute(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if reach := f.reach.Load(); reach != nil && reach.leader == 2 && reach.failures >= 4 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the leader last observed was not probed four times: %+v", f.reach.Load())
		}
	}
	if got := f.clock.Load(); got != before {
		t.Fatalf("probes while no leader is observed moved the clock window: %+v -> %+v", before, got)
	}
	if code, refusal := readyz(); code != http.StatusServiceUnavailable || refusal != refusalClockSkew {
		t.Fatalf("readyz after probes while no leader is observed = %d %q, want 503 clock_skew", code, refusal)
	}
}
