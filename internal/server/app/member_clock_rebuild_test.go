//go:build linux && dqlite

package app

import (
	"bytes"
	"context"
	"crypto/tls"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"strings"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/proto"
)

// The forwarders of two business generations on one member (GWKS-958): the
// first judges the clock 300 s off leader 2 and closes; the second is what
// the member builds in its process when new member material is installed,
// lent the member's state as memberRuntime.handler lends it. Each has
// its own log, as each generation logs with its own App's logger.
type rebuiltClockMember struct {
	first, second *memberForward
	answers       *reachAnswers
	logs          bytes.Buffer
	ok            http.Handler
}

func newRebuiltClockMember(t *testing.T, secondLeader uint64) *rebuiltClockMember {
	t.Helper()
	leader := routedForward(t, 2, "")
	leader.id = 2
	m := &rebuiltClockMember{answers: &reachAnswers{leader: leader},
		ok: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })}
	slow := func() time.Time { return time.Now().Add(-300 * time.Second) }
	closed := &memberRuntime{refusals: newBusinessRefusals(), route: &memberRoute{}, clock: new(memberClockVerdict)}
	generation := func() *memberRuntime {
		return closed.generationRuntime(nil, nil, false, &proofGrace{}, newBusinessHandlerGate(), nil)
	}
	m.first = routedForward(t, 2, "leader.invalid:1")
	generation().lendMemberState(m.first)
	m.first.proxies[2] = &httputil.ReverseProxy{Transport: m.answers}
	m.first.now = slow
	for range memberClockMinSamples {
		m.first.probeLeaderOnce(context.Background(), 2)
	}
	if !m.first.clock.current().closed() {
		t.Fatalf("first generation's verdict %+v, want closed 300 s behind leader 2", m.first.clock.current())
	}

	m.second = routedForward(t, secondLeader, "leader.invalid:1")
	m.second.log = slog.New(slog.NewTextHandler(&m.logs, nil))
	m.second.proxies[2] = &httputil.ReverseProxy{Transport: m.answers}
	m.second.now = slow
	generation().lendMemberState(m.second)
	return m
}

func (m *rebuiltClockMember) serve(t *testing.T, path string) (int, string) {
	t.Helper()
	rec := httptest.NewRecorder()
	m.second.wrap(m.ok).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	return rec.Code, rec.Header().Get(proto.RefusalHeader)
}

// ADR 0109 decision 12: a business stack rebuilt in the process neither
// forgets the verdict nor starts its window again. The rebuilt generation
// refuses readiness, business and agent connects before its first probe,
// and its probes continue the window: the closing line is not written a
// second time.
func TestClockSkewVerdictOutlivesABusinessRebuild(t *testing.T) {
	m := newRebuiltClockMember(t, 2)
	for _, path := range []string{"/api/v1/readyz", "/api/v1/nodes", agentConnectPath + "?lane=ctrl"} {
		if code, refusal := m.serve(t, path); code != http.StatusServiceUnavailable || refusal != refusalClockSkew {
			t.Fatalf("%s on the rebuilt generation before any probe = %d %q, want 503 clock_skew", path, code, refusal)
		}
	}
	if answer := m.second.clockAnswer(); answer == nil || answer.State != memberClockClosed || answer.Leader != 2 {
		t.Fatalf("rebuilt generation's clock answer %+v, want closed against leader 2", answer)
	}

	before := len(m.first.clock.current().probes)
	m.second.probeLeaderOnce(context.Background(), 2)
	clock := m.second.clock.current()
	if !clock.closed() || len(clock.probes) != min(before+1, memberClockWindow) {
		t.Fatalf("after the rebuilt generation's first probe: %+v (window had %d probes), want closed with the window continued", clock, before)
	}
	if code, refusal := m.serve(t, "/api/v1/readyz"); code != http.StatusServiceUnavailable || refusal != refusalClockSkew {
		t.Fatalf("readyz after the rebuilt generation's first probe = %d %q, want 503 clock_skew", code, refusal)
	}
	if strings.Contains(m.logs.String(), "beyond the limit") || strings.Contains(m.logs.String(), "starts again") {
		t.Fatalf("the rebuilt generation logged a change of a verdict that did not change:\n%s", m.logs.String())
	}
}

// The incident's other half: once the rebuilt generation measures nothing,
// the verdict it carried is forgotten only by decision 12's threshold, three
// probes in a row without a sample, and forgetting it writes the warning
// that says why business is served again.
func TestClockSkewVerdictCarriedOverIsForgottenOnlyByTheThreshold(t *testing.T) {
	m := newRebuiltClockMember(t, 2)
	m.answers.noClock.Store(true)
	for i := 1; i < memberClockForgetAfter; i++ {
		m.second.probeLeaderOnce(context.Background(), 2)
		if code, refusal := m.serve(t, "/api/v1/readyz"); code != http.StatusServiceUnavailable || refusal != refusalClockSkew {
			t.Fatalf("readyz after %d probes without a sample on the rebuilt generation = %d %q, want 503 clock_skew", i, code, refusal)
		}
	}
	m.second.probeLeaderOnce(context.Background(), 2)
	if code, refusal := m.serve(t, "/api/v1/readyz"); code != http.StatusOK {
		t.Fatalf("readyz after %d probes without a sample = %d %q, want 200", memberClockForgetAfter, code, refusal)
	}
	if got := strings.Count(m.logs.String(), "can no longer be measured; it forgets its verdict"); got != 1 {
		t.Fatalf("%d warnings forgetting the verdict, want 1:\n%s", got, m.logs.String())
	}
}

// The reverse: a rebuilt generation that observes a new leader drops the
// verdict, which had the old leader as its reference, and says so.
func TestClockSkewVerdictCarriedOverIsDroppedForANewLeader(t *testing.T) {
	m := newRebuiltClockMember(t, 3)
	m.second.noteMemberClock(3, memberClockSample{})
	if clock := m.second.clock.current(); clock.closed() || clock.level != "" || clock.leader != 3 {
		t.Fatalf("verdict after the rebuilt generation probed leader 3: %+v, want none against leader 3", clock)
	}
	if code, refusal := m.serve(t, "/api/v1/readyz"); code == http.StatusServiceUnavailable && refusal == refusalClockSkew {
		t.Fatal("readyz still refuses for a verdict against the old leader")
	}
	if got := strings.Count(m.logs.String(), "verdict starts again against a new reference"); got != 1 {
		t.Fatalf("%d lines starting the verdict again, want 1:\n%s", got, m.logs.String())
	}
}

// A route whose listener closed before it was served (a generation withdrawn
// right after it started its member route) ends the loops it started: they
// write the member's shared verdicts, and a loop left running would probe
// beside the next generation's.
func TestARouteThatStopsServingEndsItsProbeLoops(t *testing.T) {
	f := newMemberForward(nil, newBusinessRefusals(), func(context.Context) (uint64, error) { return 2, nil }, nil, nil)
	f.id, f.serverTLS = 1, &tls.Config{MinVersion: tls.VersionTLS13}
	f.peerTLS = func(context.Context, uint64, string) (*tls.Config, error) {
		return &tls.Config{MinVersion: tls.VersionTLS13}, nil
	}
	f.routes[2] = closedPort(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	_ = ln.Close()
	if err := f.ServeMemberSessions(ln); err == nil {
		t.Fatal("serving a closed listener returned no error")
	}
	f.mu.Lock()
	done := f.done
	f.mu.Unlock()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the observation and probe loops still run after the route stopped serving")
	}
}
