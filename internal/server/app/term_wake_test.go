package app

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// sleepingDeployment is a deployment whose only replica sleeps at L1 by the
// platform's order, so a request wakes it, on a node with a free card for
// it; with an API key to ask it with.
func sleepingDeployment(t *testing.T, a *App) (depID uint, key string) {
	t.Helper()
	st := a.store
	model, err := st.UpsertModel(&store.Model{Source: "huggingface", SourceID: "org/omni", Revision: "main", Name: "omni"})
	if err != nil {
		t.Fatal(err)
	}
	node, err := st.RegisterNode("node-omni", store.HashToken("node"), "node-omni")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.DB().Create(&store.GPU{NodeID: node.ID, Ident: "GPU-omni", Index: 0, Name: "A100", MemoryTotal: 80 << 30}).Error; err != nil {
		t.Fatal(err)
	}
	dep, err := createDeployment(st, &store.Deployment{Name: "omni", ModelID: model.ID, NodeID: node.ID, ServedName: "omni", Engine: "vllm", Sleepable: true, State: store.DeployActive})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateInstance(&store.Instance{UUID: "omni-instance", DeploymentID: dep.ID, NodeID: node.ID, State: proto.InstRunning,
		APIPort: 30000, Ports: "[30000]", GPUIndexes: "[0]", GPUIdents: `["GPU-omni"]`, SleepLevel: 1,
		DesiredStateJSON: `{"uuid":"omni-instance"}`}); err != nil {
		t.Fatal(err)
	}
	// The platform's own sleep order, not held: what an automatic sleep
	// leaves on the instance (a create stamps the deployment's order).
	if err := st.DB().Model(&store.Instance{}).Where("uuid = ?", "omni-instance").
		Updates(map[string]any{"spec": `{"uuid":"omni-instance","desired_sleep":1}`, "sleep_held": false}).Error; err != nil {
		t.Fatal(err)
	}
	key, err = st.InTenant(store.DefaultTenantID).CreateAPIKey("term-wake", 0)
	if err != nil {
		t.Fatal(err)
	}
	return dep.ID, key
}

// waitFor waits for cond, polling the state the code under test writes.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// Between two leadership terms (a new leader whose first term has not
// begun, or a term restarted) no automation runs. A request for a deployment
// asleep by the platform's order is still held, as at any other time, and
// not refused as asleep; the next term's first pass finds it among the held
// requests and wakes its deployment.
func TestARequestBetweenTermsIsHeldAndTheNextTermWakesIt(t *testing.T) {
	a, _ := newTestApp(t, "gpuworks-test-password-2026")
	depID, key := sleepingDeployment(t, a)
	front := httptest.NewServer(a.proxy.Handler())
	t.Cleanup(front.Close)

	// A term came and went: its automation is gone again.
	ended, endTerm := context.WithCancel(context.Background())
	termDone := make(chan struct{})
	go func() { defer close(termDone); a.runAutomation(ended) }()
	waitFor(t, "the first term's automation", func() bool { return a.wake.current.Load() != nil })
	endTerm()
	<-termDone
	if a.wake.current.Load() != nil {
		t.Fatal("an ended term's automation still takes the wake demand")
	}

	reqCtx, cancelReq := context.WithCancel(context.Background())
	t.Cleanup(cancelReq)
	answered := make(chan string, 1)
	go func() {
		req, _ := http.NewRequestWithContext(reqCtx, http.MethodPost, front.URL+"/v1/chat/completions", strings.NewReader(`{"model":"omni"}`))
		req.Header.Set("Authorization", "Bearer "+key)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			answered <- "error: " + err.Error()
			return
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		answered <- resp.Status + " " + string(body)
	}()
	waitFor(t, "the request to be held", func() bool {
		select {
		case got := <-answered:
			t.Fatalf("a request between terms was answered at once: %s", got)
		default:
		}
		n, _ := a.proxy.HeldRequests(depID)
		return n == 1
	})
	inst, err := a.store.InstanceByUUID("omni-instance")
	if err != nil || inst.SleepIntent() != 1 {
		t.Fatalf("woken with no term running: %+v, %v", inst, err)
	}

	// The next term.
	next, endNext := context.WithCancel(context.Background())
	nextDone := make(chan struct{})
	go func() { defer close(nextDone); a.runAutomation(next) }()
	t.Cleanup(func() { endNext(); <-nextDone })
	// The wake is ordered, then recorded on the timeline as one a request
	// drove.
	waitFor(t, "the next term to wake the deployment for the request", func() bool {
		in, err := a.store.InstanceByUUID("omni-instance")
		if err != nil || in.SleepIntent() != 0 {
			return false
		}
		events, err := a.store.DeploymentEventsByCode(depID, []string{"AUTO_WAKE"}, 10)
		return err == nil && slices.ContainsFunc(events, func(e store.InstanceEvent) bool { return strings.Contains(e.Data, `"trigger":"request"`) })
	})
	select {
	case got := <-answered:
		t.Fatalf("the held request was answered before the engine woke: %s", got)
	default:
	}
}
