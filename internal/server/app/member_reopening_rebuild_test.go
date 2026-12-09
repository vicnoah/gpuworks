//go:build linux && dqlite

package app

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/proto"
)

// rebuiltReopeningMember is a member reopening after a cluster upgrade whose
// business stack is rebuilt in the process: the previous generation's
// forwarder judged the route to leader 1 up with its own probe, and the
// rebuilt generation's forwarder borrows the member's verdict, as
// memberRuntime.handler lends it, with the business already open. carried
// is the verdict the previous generation left.
func rebuiltReopeningMember(t *testing.T, leader *reopeningLeader, carried *memberReach) *reopeningMember {
	t.Helper()
	member := &memberRuntime{refusals: newBusinessRefusals(), route: &memberRoute{}, clock: new(memberClockVerdict), reach: new(memberReachVerdict)}
	previous := newReopeningMember(t, leader, true)
	member.upgradeHold = previous.hold
	member.lendMemberState(previous.forward)
	previous.observe(t, reopeningL1)
	if carried == nil {
		previous.probe(t, reopeningL1)
	} else {
		member.reach.Store(carried)
	}

	rebuilt := newReopeningMember(t, leader, true)
	member.upgradeHold = rebuilt.hold
	member.lendMemberState(rebuilt.forward)
	rebuilt.prove(t)
	rebuilt.install()
	return rebuilt
}

// ADR 0109 decision 13 rule 3: a member that forwards reopens only on a
// counted answer through its route. A verdict carried over a rebuild of the
// business stack is the previous generation's answer, not the stack that
// reopens; it keeps the reopening until the rebuilt generation's own first
// counted probe (GWKS-969).
func TestReopeningWaitsForTheRebuiltGenerationsOwnProbe(t *testing.T) {
	t.Run("the carried up verdict does not end the reopening", func(t *testing.T) {
		m := rebuiltReopeningMember(t, newReopeningLeader(t), nil)
		if reach := m.forward.reach.current(); reach == nil || reach.leader != reopeningL1 || reach.failures != 0 || reach.down {
			t.Fatalf("the rebuilt generation did not carry the previous one's up verdict: %+v", reach)
		}
		m.observe(t, reopeningL1)
		if m.forward.routeReadyForReopening() {
			t.Fatal("the route half is ready on the carried verdict before the rebuilt generation's first probe")
		}
		if !m.hold.reopening() {
			t.Fatal("the reopening ended on a verdict the rebuilt generation carried over")
		}
	})
	t.Run("the rebuilt generation's first counted success ends it", func(t *testing.T) {
		m := rebuiltReopeningMember(t, newReopeningLeader(t), nil)
		m.observe(t, reopeningL1)
		m.probe(t, reopeningL1)
		if m.hold.reopening() {
			t.Fatal("the rebuilt generation's own counted answer did not end the reopening")
		}
		if code, refusal := m.business(t); code != http.StatusOK || refusal != "" {
			t.Fatalf("business after the first counted answer: %d %q", code, refusal)
		}
	})
	t.Run("a route cut before the first probe keeps the reopening", func(t *testing.T) {
		leader := newReopeningLeader(t)
		m := rebuiltReopeningMember(t, leader, nil)
		m.observe(t, reopeningL1)
		// The route is cut between the rebuild and the first probe.
		leader.server.Listener.Close()
		m.probe(t, reopeningL1)
		if !m.hold.reopening() {
			t.Fatal("a failed first probe after the rebuild ended the reopening")
		}
		m.probe(t, reopeningL1)
		// Judged down while still reopening: the upgrade's code, as rule 3
		// has it for a stack with no counted answer yet; a reopening ended
		// on the carried verdict would answer leader_unreachable here.
		if code, refusal := m.business(t); code != http.StatusServiceUnavailable || refusal != refusalClusterUpgrade {
			t.Fatalf("business with the route judged down after the rebuild: %d %q, want 503 %s", code, refusal, refusalClusterUpgrade)
		}
	})
}

// The reverse: a carried verdict that the route is down still closes, before
// the rebuilt generation probes anything (GWKS-959). Only opening waits for
// the rebuilt generation's own answer.
func TestACarriedDownVerdictStillRefusesReadinessBeforeTheFirstProbe(t *testing.T) {
	m := rebuiltReopeningMember(t, newReopeningLeader(t), &memberReach{leader: reopeningL1, failures: 3, down: true, unrefused: true, failingSince: time.Now()})
	m.observe(t, reopeningL1)
	if m.forward.routeReadyForReopening() || !m.hold.reopening() {
		t.Fatal("a carried down verdict let the reopening end")
	}
	rec := httptest.NewRecorder()
	m.forward.wrap(http.NotFoundHandler()).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/readyz", nil))
	if rec.Code != http.StatusServiceUnavailable || rec.Header().Get(proto.RefusalHeader) == "" {
		t.Fatalf("readyz on a carried down verdict before any probe: %d %q, want a 503 refusal", rec.Code, rec.Header().Get(proto.RefusalHeader))
	}
	if !m.forward.leaderUnreachable(reopeningL1) {
		t.Fatal("the rebuilt generation does not count the carried down verdict as unreachable")
	}
}
