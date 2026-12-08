//go:build linux && dqlite

package app

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/server/api"
	"gpuworks.ai/gpuworks/internal/server/bus"
	"gpuworks.ai/gpuworks/internal/server/store"
	"gpuworks.ai/gpuworks/internal/version"
)

// The public GET /healthz of a cluster member is answered by the handler its
// listener serves: the business gate. It is the process liveness probe, so it
// answers 200 in every state, and it is the same JSON document a single
// server gives. Open, the gate hands it to the business service, whose answer
// passes through as it is; closed (no generation yet, a proof that ran out,
// a cluster upgrade, a withdrawn generation) the gate answers from the build
// alone and leaves out the counts only the business service can give.
//
//	GPUWORKS_DQLITE_BIN=<gpuworks-dqlite> GPUWORKS_TEST_STRICT=1 CGO_ENABLED=0 \
//	  go test -tags=dqlite,nosqlite3 ./internal/server/app -count=1 -run '^TestPublicHealthzThroughTheMemberGate$'
func TestPublicHealthzThroughTheMemberGate(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "member.db"), bus.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := st.Close(); err != nil {
			t.Error(err)
		}
	})
	for _, name := range []string{"node-a", "node-b"} {
		if _, _, err := st.CreateNodePending(name); err != nil {
			t.Fatal(err)
		}
	}

	refusals, _ := newTestRefusals(time.Nanosecond)
	now := time.Now().UTC()
	eligibility := newMaterialEligibility(func() time.Time { return now }, func(context.Context) (bool, error) { return true, nil }, time.Hour)
	if ready, err := eligibility.Reprove(t.Context()); err != nil || !ready {
		t.Fatalf("material proof: ready=%t err=%v", ready, err)
	}
	// The listener's handler, as a waiting closed member is assembled.
	gate := newBusinessHandlerGate()
	gate.refusals = refusals
	gate.requireMaterialEligibility()
	gate.setMaterialEligibility(eligibility)
	server := httptest.NewServer(gate)
	t.Cleanup(server.Close)

	// The business service a generation installs: the member's own handler in
	// front of the API router, inside the generation's context.
	business := &App{store: st}
	business.ha = &memberRuntime{business: business, refusals: refusals}
	router := api.Router(api.Deps{Store: st, Health: api.HealthHooks{SessionCount: func() int { return 3 }}})
	generation, endGeneration := context.WithCancel(t.Context())
	t.Cleanup(endGeneration)
	installed := withinGeneration(generation, business.memberHandler(router))

	closedBody := `{"status":"ok","version":"` + version.Version + `","edition":"` + version.Edition + `"}` + "\n"
	get := func(t *testing.T, accept string) (*http.Response, string) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+"/healthz", nil)
		if err != nil {
			t.Fatal(err)
		}
		if accept != "" {
			req.Header.Set("Accept", accept)
		}
		resp, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return resp, string(body)
	}
	wantClosed := func(t *testing.T, accept string) {
		t.Helper()
		resp, body := get(t, accept)
		if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "application/json" || body != closedBody {
			t.Fatalf("closed member: %d %q %q, want 200 application/json %q", resp.StatusCode, resp.Header.Get("Content-Type"), body, closedBody)
		}
		if got := resp.Header.Get("Cache-Control"); got != "no-store" {
			t.Fatalf("closed member Cache-Control %q", got)
		}
		if got := resp.Header.Get(businessRefusalHeader); got != "" {
			t.Fatalf("liveness carried refusal %q", got)
		}
		var health map[string]any
		if err := json.Unmarshal([]byte(body), &health); err != nil {
			t.Fatal(err)
		}
		for _, key := range []string{"nodes", "sessions"} {
			if _, ok := health[key]; ok {
				t.Fatalf("closed member claimed %s: %s", key, body)
			}
		}
	}
	wantOpen := func(t *testing.T) {
		t.Helper()
		direct := httptest.NewRecorder()
		router.ServeHTTP(direct, httptest.NewRequest(http.MethodGet, "/healthz", nil))
		resp, body := get(t, "")
		if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "application/json" || body != direct.Body.String() {
			t.Fatalf("open member: %d %q %q, want the API's %q", resp.StatusCode, resp.Header.Get("Content-Type"), body, direct.Body.String())
		}
		want := `{"status":"ok","version":"` + version.Version + `","edition":"` + version.Edition + `","nodes":2,"sessions":3}` + "\n"
		if body != want {
			t.Fatalf("open member body %q, want %q", body, want)
		}
	}

	t.Run("closed before the first generation", func(t *testing.T) { wantClosed(t, "") })
	gate.setBusinessHandler(installed)
	t.Run("open", wantOpen)
	t.Run("closed when the proof runs out", func(t *testing.T) {
		now = now.Add(materialEligibilityWindow)
		wantClosed(t, "")
		if ready, err := eligibility.Reprove(t.Context()); err != nil || !ready {
			t.Fatalf("renewed material proof: ready=%t err=%v", ready, err)
		}
		wantOpen(t)
	})
	t.Run("closed for a cluster upgrade", func(t *testing.T) {
		if _, err := gate.withdrawBusinessHandler(t.Context()); err != nil {
			t.Fatal(err)
		}
		gate.clusterUpgrade.Store(true)
		// A browser asking for it gets the probe, not the upgrade page.
		wantClosed(t, "text/html")
		wantClosed(t, "")
		gate.clusterUpgrade.Store(false)
	})
	t.Run("open again", func(t *testing.T) {
		gate.setBusinessHandler(installed)
		wantOpen(t)
	})
	t.Run("closed after the generation is withdrawn", func(t *testing.T) {
		if _, err := gate.withdrawBusinessHandler(t.Context()); err != nil {
			t.Fatal(err)
		}
		wantClosed(t, "")
	})
	if counts := refusals.snapshot(); len(counts) != 0 {
		t.Fatalf("liveness probes were counted as refusals: %v", counts)
	}
}

// A probe the gate admits whose proof runs out before the business service
// takes it is refused by the generation's own recheck, with the same closed
// answer and no refusal counted. The clock is sampled once by the gate's
// entry check and once by the recheck; it runs out between the two.
func TestPublicHealthzRefusedAfterAdmissionAnswersAsClosed(t *testing.T) {
	base := time.Now().UTC()
	var samples, expireAfter atomic.Int32
	expireAfter.Store(-1)
	clock := func() time.Time {
		n := samples.Add(1)
		if after := expireAfter.Load(); after >= 0 && n > after {
			return base.Add(materialEligibilityWindow)
		}
		return base
	}
	eligibility := newMaterialEligibility(clock, func(context.Context) (bool, error) { return true, nil }, time.Hour)
	if ready, err := eligibility.Reprove(t.Context()); err != nil || !ready {
		t.Fatalf("material proof: ready=%t err=%v", ready, err)
	}
	refusals, _ := newTestRefusals(time.Nanosecond)
	gate := newBusinessHandlerGate()
	gate.refusals = refusals
	gate.requireMaterialEligibility()
	gate.setMaterialEligibility(eligibility)
	var served atomic.Int32
	gate.setBusinessHandler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		served.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"ok","nodes":1,"sessions":1}` + "\n"))
	}))

	before := samples.Load()
	expireAfter.Store(before + 1)
	rec := httptest.NewRecorder()
	gate.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	closedBody := `{"status":"ok","version":"` + version.Version + `","edition":"` + version.Edition + `"}` + "\n"
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "application/json" || rec.Body.String() != closedBody {
		t.Fatalf("refused after admission: %d %q %q, want 200 application/json %q", rec.Code, rec.Header().Get("Content-Type"), rec.Body.String(), closedBody)
	}
	if got := samples.Load() - before; got != 2 || served.Load() != 0 {
		t.Fatalf("clock sampled %d times and business served %d, want the entry admission and the recheck's refusal (2, 0)", got, served.Load())
	}
	if got := rec.Header().Get(businessRefusalHeader); got != "" {
		t.Fatalf("liveness carried refusal %q", got)
	}
	if counts := refusals.snapshot(); len(counts) != 0 {
		t.Fatalf("the probe was counted as a refusal: %v", counts)
	}
}
