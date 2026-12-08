package benchexec

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/bus"
	"gpuworks.ai/gpuworks/internal/server/outbound"
	"gpuworks.ai/gpuworks/internal/server/store"
	"gpuworks.ai/gpuworks/internal/testenv/memdb"
	benchmeta "gpuworks.ai/gpuworks/pkg/bench"
	"gpuworks.ai/gpuworks/pkg/bench/loadgen"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// newClientFixture is a store holding a deployment named name with its
// running leader name+"-leader", and an executor whose own gateway is at
// loopback and whose outbound transport allows no private host.
func newClientFixture(t *testing.T, name, loopback string) (*Executor, *store.Deployment) {
	t.Helper()
	st, err := store.Open(memdb.DSN(t, ""), bus.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	node, err := st.RegisterNode(name, store.HashToken("token-"+name), name)
	if err != nil {
		t.Fatal(err)
	}
	dep, err := createDeployment(st, &store.Deployment{Name: name, ServedName: name + "-served", State: "active"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateInstance(&store.Instance{UUID: name + "-leader", DeploymentID: dep.ID, NodeID: node.ID, State: proto.InstRunning, APIPort: 31000, GPUIndexes: `[0]`}); err != nil {
		t.Fatal(err)
	}
	e := New(Deps{
		Store: st,
		Transport: func() http.RoundTripper {
			return outbound.TransportWithPrivateHosts(func() (proto.NetworkConfig, error) { return proto.NetworkConfig{}, nil }, func() []string { return nil })
		},
		LoopbackURL: func() string { return loopback },
	})
	return e, dep
}

func TestBenchmarkHTTPClientsKeepPerRequestDeadline(t *testing.T) {
	e, dep := newClientFixture(t, "deadline", "http://127.0.0.1:8800")
	for _, run := range []*store.BenchmarkRun{
		{TargetKind: "external", BaseURL: "https://example.com", LoadOrigin: "server"},
		{TargetKind: "instance", DeploymentID: dep.ID, InstanceUUID: "deadline-leader", Model: dep.ServedName, LoadOrigin: "server", BaseURL: "http://127.0.0.1:8800/api/v1/playground"},
	} {
		t.Run(run.TargetKind, func(t *testing.T) {
			client, _ := e.httpClient(run)
			defer client.CloseIdleConnections()
			client.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
				deadline, ok := req.Context().Deadline()
				remaining := time.Until(deadline)
				if !ok || remaining < benchmeta.DefaultRequestTimeoutSeconds*time.Second-time.Minute || remaining > benchmeta.DefaultRequestTimeoutSeconds*time.Second {
					t.Fatalf("default per-request deadline missing: present=%v remaining=%s", ok, remaining)
				}
				return &http.Response{StatusCode: 204, Header: make(http.Header), Body: http.NoBody}, nil
			})
			response, err := client.Get(run.BaseURL)
			if err != nil {
				t.Fatal(err)
			}
			response.Body.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
			defer cancel()
			client.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
				deadline, ok := req.Context().Deadline()
				if !ok || time.Until(deadline) > 20*time.Millisecond {
					t.Fatal("client ignored shorter caller deadline")
				}
				<-req.Context().Done()
				return nil, req.Context().Err()
			})
			request, _ := http.NewRequestWithContext(ctx, http.MethodGet, run.BaseURL, nil)
			if _, err := client.Do(request); !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("caller cancellation was lost: %v", err)
			}
		})
	}
}

func TestManagedBenchmarkHTTPTrustRequiresPersistedTargetAndRejectsRedirects(t *testing.T) {
	var gatewayHits, redirectHits atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { redirectHits.Add(1) }))
	defer other.Close()
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gatewayHits.Add(1)
		http.Redirect(w, r, other.URL+"/v1/models", http.StatusFound)
	}))
	defer gateway.Close()
	e, dep := newClientFixture(t, "managed-http", gateway.URL)
	run := &store.BenchmarkRun{TargetKind: "instance", DeploymentID: dep.ID, InstanceUUID: "managed-http-leader", Model: dep.ServedName, LoadOrigin: "server", BaseURL: gateway.URL + "/api/v1/playground"}
	client, _ := e.httpClient(run)
	defer client.CloseIdleConnections()
	_, err := (loadgen.Client{HTTP: client, BaseURL: run.BaseURL}).Models(context.Background())
	if err == nil || gatewayHits.Load() != 1 || redirectHits.Load() != 0 {
		t.Fatalf("managed redirect: error=%v gateway=%d redirected=%d", err, gatewayHits.Load(), redirectHits.Load())
	}
	for _, mutate := range []func(*store.BenchmarkRun){
		func(r *store.BenchmarkRun) { r.TargetKind = "external" },
		func(r *store.BenchmarkRun) { r.InstanceUUID = "missing-instance" },
		func(r *store.BenchmarkRun) { r.BaseURL = other.URL },
		func(r *store.BenchmarkRun) { r.DeploymentID++ },
	} {
		changed := *run
		mutate(&changed)
		guarded, own := e.httpClient(&changed)
		_, err := (loadgen.Client{HTTP: guarded, BaseURL: changed.BaseURL}).Models(context.Background())
		guarded.CloseIdleConnections()
		if own || err == nil || gatewayHits.Load() != 1 || redirectHits.Load() != 0 {
			t.Fatalf("untrusted managed metadata reached network: error=%v", err)
		}
	}
}

func TestBenchmarkRequestHeader(t *testing.T) {
	h := RequestHeader(12, "", true)
	if h.Get(loadgen.BenchmarkRunHeader) != "12" || h.Get(loadgen.PriorityClassHeader) != "" {
		t.Fatalf("no class = %v", h)
	}
	if h := RequestHeader(12, "high", true); h.Get(loadgen.PriorityClassHeader) != "high" || h.Get(loadgen.BenchmarkRunHeader) != "12" {
		t.Fatalf("class = %v", h)
	}
	// An external endpoint is not told the run.
	if h := RequestHeader(12, "high", false); h.Get(loadgen.BenchmarkRunHeader) != "" || h.Get(loadgen.PriorityClassHeader) != "high" {
		t.Fatalf("external with class = %v", h)
	}
	if h := RequestHeader(12, "", false); h != nil {
		t.Fatalf("external = %v, want none", h)
	}
}
