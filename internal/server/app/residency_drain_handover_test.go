package app

import (
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/server/automation"
	"gpuworks.ai/gpuworks/internal/server/proxy"
	"gpuworks.ai/gpuworks/internal/server/proxy/storeplane"
	"gpuworks.ai/gpuworks/internal/server/store"
	"gpuworks.ai/gpuworks/internal/server/yieldpolicy"
)

// tunnelTo is an agent hub whose every node is online and whose tunnel
// reaches one upstream: the engine of every replica.
type tunnelTo struct{ addr string }

func (h tunnelTo) OpenTunnel(ctx context.Context, _, _ string) (net.Conn, error) {
	var d net.Dialer
	return d.DialContext(ctx, "tcp", h.addr)
}
func (tunnelTo) Online(string) bool       { return true }
func (tunnelTo) Reconnecting(string) bool { return false }

// drainSeen is the arbiter's world of heldFor that also tells when the
// arbiter starts a drain on the gateway (the production Drain runs).
type drainSeen struct {
	*heldFor
	started chan struct{}
}

func (d *drainSeen) Drain(id uint, instances []string, on bool) {
	d.heldFor.Drain(id, instances, on)
	if on {
		select {
		case d.started <- struct{}{}:
		default:
		}
	}
}

// GWKS-998: a drain the residency arbiter set on this member's gateway ends
// with the leadership term that set it.
//
// batch holds the card auto's request waits for and has a request running,
// so it drains: this gateway routes it no new request while the one running
// finishes. The term ends mid-drain (the member steps down) before batch is
// put to sleep. Only the term that started the drain would have ended it,
// and the next term - on another member, or a later one here - knows
// nothing of it. Left on, the flag would hold every request for batch that
// reaches this member as if batch slept, though its replica is awake and
// nothing will ever wake it. The term's end lifts it: the request held for
// the drain goes to the replica, and so does one sent in the next term.
//
// go test ./internal/server/app -run TestAGatewayDrainEndsWithTheTermThatStartedIt -count=1
func TestAGatewayDrainEndsWithTheTermThatStartedIt(t *testing.T) {
	res, auto, st, dep, batch := residencyFixture(t)
	res.now = time.Now
	auto.log = slog.New(slog.NewTextHandler(io.Discard, nil))

	// batch gives its card up by its policy and lets running requests finish.
	waitSec := 600
	policy, violation := yieldpolicy.Parse(yieldpolicy.Anytime, yieldpolicy.Overrides{Unfinished: yieldpolicy.UnfinishedWait, UnfinishedWaitSec: &waitSec})
	if violation != nil {
		t.Fatal(violation)
	}
	if err := st.SetDeploymentYieldPolicy(batch.ID, policy); err != nil {
		t.Fatal(err)
	}
	if err := st.DB().Model(&store.Instance{}).Where("uuid = ?", "batch-1").Updates(map[string]any{"api_port": 30000, "ports": "[30000]"}).Error; err != nil {
		t.Fatal(err)
	}

	// batch's engine: it answers each request once the test releases them.
	var served atomic.Int32
	release := make(chan struct{})
	engine := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		served.Add(1)
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	t.Cleanup(engine.Close)
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
	})

	// This member's gateway, its accountant, and the arbiter's adapter on it.
	px := proxy.New(storeplane.New(st), noServingNetworks{}, tunnelTo{addr: strings.TrimPrefix(engine.URL, "http://")}, nil, 0)
	t.Cleanup(px.Close)
	acct := proxy.NewAccountant(nil, nil)
	px.SetAccountant(acct)
	// The gateway holds a request for a deployment it cannot route to only
	// with a wake demand wired (app wires the evaluator's); what the demand
	// does is not this case's, so it is counted and nothing more.
	var demanded atomic.Int32
	px.SetWakeDemand(func(uint) { demanded.Add(1) })
	res.proxy, res.acct = px, acct
	front := httptest.NewServer(px.Handler())
	t.Cleanup(front.Close)
	key, err := st.InTenant(store.DefaultTenantID).CreateAPIKey("drain-handover", 0)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	var refused atomic.Int32 // answered other than 200
	send := func() {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, front.URL+"/v1/chat/completions", strings.NewReader(`{"model":"batch"}`))
		if err != nil {
			t.Error(err)
			return
		}
		req.Header.Set("Authorization", "Bearer "+key)
		go func() {
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				return // cut by the test's end
			}
			if resp.StatusCode != http.StatusOK {
				refused.Add(1)
			}
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
		}()
	}
	eventually := func(what string, limit time.Duration, ok func() bool) {
		t.Helper()
		deadline := time.Now().Add(limit)
		for !ok() {
			if time.Now().After(deadline) {
				t.Fatalf("%s: not within %s (engine served %d, held for batch %d, refused %d)", what, limit, served.Load(), heldCount(px, batch.ID), refused.Load())
			}
			time.Sleep(10 * time.Millisecond)
		}
	}

	// A request runs on batch.
	send()
	eventually("the first request reaches batch's engine", 10*time.Second, func() bool { return served.Load() == 1 })

	// A request for auto waits for batch's card: the arbiter of this term
	// starts batch's drain.
	world := &drainSeen{heldFor: &heldFor{residencyAdapter: res, held: []uint{dep.ID}, since: time.Now()}, started: make(chan struct{}, 1)}
	termCtx, endTerm := context.WithCancel(context.Background())
	termDone := make(chan struct{})
	go func() {
		automation.New(auto, auto, auto.log).WithResidency(world, world).Run(termCtx)
		close(termDone)
	}()
	select {
	case <-world.started:
	case <-time.After(10 * time.Second):
		endTerm()
		t.Fatal("the arbiter did not drain batch")
	}

	// While batch drains, a new request for it is held on this gateway.
	send()
	eventually("the second request is held for the drain", 10*time.Second, func() bool { return heldCount(px, batch.ID) == 1 })
	if served.Load() != 1 || demanded.Load() == 0 {
		t.Fatalf("while batch drained: served %d, wake demands %d; want the request held, not served", served.Load(), demanded.Load())
	}

	// The term ends mid-drain, before batch is put to sleep.
	endTerm()
	<-termDone
	if got := intentOf(t, st, "batch-1"); got != 0 {
		t.Fatalf("batch was put to sleep (intent %d) before its drain ended; the case needs it awake", got)
	}

	// The request held for the drain goes to batch's awake replica.
	eventually("the request held for the drain reaches batch once the term ended", 5*time.Second, func() bool { return served.Load() == 2 })

	// The next term (another member leads; this gateway still serves) has
	// no waiter for the card and nothing of the old drain: a request sent
	// now goes to batch's replica too.
	world.held = nil
	automation.New(auto, auto, auto.log).WithResidency(world, world).Tick()
	send()
	eventually("a request in the next term reaches batch", 5*time.Second, func() bool { return served.Load() == 3 })
	if n := heldCount(px, batch.ID); n != 0 || refused.Load() != 0 {
		t.Fatalf("%d requests for batch still held, %d refused", n, refused.Load())
	}
}

func heldCount(px *proxy.Proxy, id uint) int {
	n, _ := px.HeldRequests(id)
	return n
}
