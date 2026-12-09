//go:build linux && dqlite

package app

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"strings"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/proto"
)

// The route verdict, the same way: a generation rebuilt in the process
// while the route to the leader is cut keeps the down verdict, with its run
// of failures. Once it observes the leader, readiness and business are
// refused before its first probe; the probe extends the run without a second
// "is down" line, and a probe that reaches the leader ends it with the line
// that says so. Whether the old relay's sessions were ended is not carried:
// the new generation's relay has sessions of its own.
func TestRouteVerdictOutlivesABusinessRebuild(t *testing.T) {
	closed := &memberRuntime{refusals: newBusinessRefusals(), route: &memberRoute{}, clock: new(memberClockVerdict), reach: new(memberReachVerdict)}
	generation := func() *memberRuntime {
		return closed.generationRuntime(nil, nil, false, &proofGrace{}, newBusinessHandlerGate(), nil)
	}
	first := routedForward(t, 2, closedPort(t))
	generation().lendMemberState(first)
	cutSince := time.Now().Add(-10 * time.Second)
	first.reach.Store(&memberReach{leader: 2, failures: 5, down: true, unrefused: true, failingSince: cutSince, dropped: true})

	var logs bytes.Buffer
	second := routedForward(t, 2, closedPort(t))
	second.log = slog.New(slog.NewTextHandler(&logs, nil))
	generation().lendMemberState(second)
	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	serve := func(path string) (int, string) {
		rec := httptest.NewRecorder()
		second.wrap(ok).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		return rec.Code, rec.Header().Get(proto.RefusalHeader)
	}
	for _, path := range []string{"/api/v1/readyz", "/api/v1/nodes"} {
		if code, refusal := serve(path); code != http.StatusServiceUnavailable || refusal != refusalLeaderUnreachable {
			t.Fatalf("%s on the rebuilt generation before any probe = %d %q, want 503 %s", path, code, refusal, refusalLeaderUnreachable)
		}
	}

	second.probeLeaderOnce(context.Background(), 2)
	reach := second.reach.current()
	if reach == nil || !reach.down || reach.failures != 6 || !reach.failingSince.Equal(cutSince) || reach.dropped {
		t.Fatalf("verdict after the rebuilt generation's probe into the cut: %+v, want the same run, down, one failure longer, with the new relay's sessions not yet ended", reach)
	}
	if strings.Contains(logs.String(), "route to the database leader is down") {
		t.Fatalf("the rebuilt generation judged a route already judged down again:\n%s", logs.String())
	}

	leader := routedForward(t, 2, "")
	leader.id = 2
	second.mu.Lock()
	second.proxies[2] = &httputil.ReverseProxy{Transport: &reachAnswers{leader: leader}}
	second.mu.Unlock()
	second.probeLeaderOnce(context.Background(), 2)
	if second.leaderUnreachable(2) {
		t.Fatalf("a probe reached the leader and the route is still down: %+v", second.reach.current())
	}
	if got := strings.Count(logs.String(), "route to the database leader carries again"); got != 1 {
		t.Fatalf("%d lines saying the route carries again, want 1:\n%s", got, logs.String())
	}
}

// Before a rebuilt generation observes any leader, its probe loop has
// nothing to probe and leaves the member's route verdict as it is.
func TestRouteProbeBeforeTheFirstObservationKeepsTheVerdict(t *testing.T) {
	f := routedForward(t, 0, closedPort(t))
	down := &memberReach{leader: 2, failures: 3, down: true, unrefused: true, failingSince: time.Now()}
	f.reach.Store(down)
	ctx, cancel := context.WithTimeout(context.Background(), 3*memberLeaderObserveInterval)
	defer cancel()
	f.probeLeaderRoute(ctx)
	if got := f.reach.current(); got != down {
		t.Fatalf("the probe loop with no leader observed changed the verdict to %+v", got)
	}
}
