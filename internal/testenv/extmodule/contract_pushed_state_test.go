package extmodule

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/app"
	"gpuworks.ai/gpuworks/internal/server/featuregate"
	"gpuworks.ai/gpuworks/internal/server/messages"
	"gpuworks.ai/gpuworks/internal/server/pushstate"
	"gpuworks.ai/gpuworks/internal/server/store"
	"gpuworks.ai/gpuworks/internal/testenv"
	"gpuworks.ai/gpuworks/pkg/extapi"
)

// pushModule pushes tables in process: it declares node_holds and
// availability for its key pusher.reports, with its code PUSHER_HELD.
type pushModule struct {
	name string
	host *app.Host
	// early is what a push during Init answered.
	early error
}

func (m *pushModule) Name() string { return m.name }

func (m *pushModule) Init(_ context.Context, h *app.Host) error {
	m.host = h
	_, m.early = h.PushState(context.Background(), &extapi.NodeHoldsV1{})
	return h.DeclarePushedState(app.PushedStateDecl{
		Tables:   []string{extapi.KindNodeHolds, extapi.KindAvailability},
		Features: []extapi.FeatureDecl{{Key: "pusher.reports", Presentation: extapi.PresentationPromote, Gate: extapi.GateSelf}},
		Codes:    []string{"PUSHER_HELD"},
	})
}

// pushSite is one installation booted again and again over the same data
// directory and database, as a restart of the real server.
type pushSite struct {
	t       *testing.T
	dir, db string
	mod     *pushModule
}

type pushServer struct {
	a     *app.App
	url   string
	token string
	stop  func()
}

func (s *pushSite) boot() *pushServer {
	s.t.Helper()
	s.mod.host = nil
	a, err := app.New(app.Config{Addr: "127.0.0.1:0", DataDir: s.dir, DBPath: s.db, AdminUser: "admin", AdminPassword: testenv.AdminPassword,
		Extensions:    app.Extensions{Modules: []app.Module{s.mod}},
		PluginRuntime: app.PluginRuntime{TickInterval: 20 * time.Millisecond}}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		s.t.Fatalf("server: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- a.Run(ctx) }()
	var once sync.Once
	sv := &pushServer{a: a, stop: func() {
		once.Do(func() {
			cancel()
			select {
			case err := <-done:
				if err != nil {
					s.t.Errorf("server stopped with %v", err)
				}
			case <-time.After(60 * time.Second):
				s.t.Error("the server did not stop")
			}
			if err := a.Close(); err != nil {
				s.t.Errorf("close: %v", err)
			}
		})
	}}
	s.t.Cleanup(sv.stop)
	deadline := time.Now().Add(10 * time.Second)
	for a.Addr() == "127.0.0.1:0" && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	sv.url = "http://" + a.Addr()
	resp, err := http.Post(sv.url+"/api/v1/auth/login", "application/json",
		strings.NewReader(`{"username":"admin","password":"`+testenv.AdminPassword+`"}`))
	if err != nil {
		s.t.Fatal(err)
	}
	defer resp.Body.Close()
	var login struct {
		Token string `json:"token"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&login); err != nil || login.Token == "" {
		s.t.Fatalf("login = %d, %v", resp.StatusCode, err)
	}
	sv.token = login.Token
	return sv
}

// access is the console manifest's access of feature key, "" when the
// manifest does not list it.
func (sv *pushServer) access(t *testing.T, key string) string {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, sv.url+"/api/v1/console/manifest", nil)
	req.Header.Set("Authorization", "Bearer "+sv.token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var m struct {
		Features []struct {
			Key    string `json:"key"`
			Access string `json:"access"`
		} `json:"features"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&m); err != nil {
		t.Fatal(err)
	}
	for _, f := range m.Features {
		if f.Key == key {
			return f.Access
		}
	}
	return ""
}

// hold is what the scheduling holders answer for node uuid, as the node's
// page shows it.
func (sv *pushServer) hold(t *testing.T, uuid string) store.NodeHold {
	t.Helper()
	n, err := sv.a.Store().NodeByUUID(uuid)
	if err != nil {
		t.Fatal(err)
	}
	return sv.a.Store().HoldOf(n)
}

func (sv *pushServer) held(t *testing.T, uuid string) bool {
	t.Helper()
	n, err := sv.a.Store().NodeByUUID(uuid)
	if err != nil {
		t.Fatal(err)
	}
	return n.Scheduling == store.NodeCordoned && n.SchedulingBy == pushstate.HoldSource
}

func reportOn(t *testing.T, st *store.Store, uuid string, n int) {
	t.Helper()
	ok := true
	cards := make([]proto.GPUInfo, n)
	for i := range cards {
		cards[i] = proto.GPUInfo{Index: i, UUID: fmt.Sprintf("GPU-%s-%d", uuid, i), Vendor: "nvidia",
			PCIeBDF: fmt.Sprintf("0000:%02x:00.0", 0x30+i), MemoryTotalBytes: 24 << 30, Healthy: true}
	}
	if err := st.UpdateNodeStatus(uuid, proto.NodeStatus{GPUProbeOK: &ok, GPUs: cards, Sys: proto.SysInfo{RuntimeDriver: "docker"}}); err != nil {
		t.Fatal(err)
	}
}

func refusal(t *testing.T, err error) (code string, params map[string]any) {
	t.Helper()
	var pe *messages.ProductError
	if !errors.As(err, &pe) {
		t.Fatalf("refusal = %v, want a product error", err)
	}
	return pe.Code(), pe.Params()
}

func waitUntil(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// A compiled module pushes node_holds and availability in process: the
// rows take effect through the same hooks as a plugin's, every check of a
// plugin's push applies to it (a kind it did not declare, a key or code
// that is not its own, a body that does not decode), what it pushed is
// enforced after a restart before it pushes again, and withdrawing a table
// removes its effect.
//
//	go test -tags tenantguard -run TestAModulePushesTablesLikeAPlugin ./internal/testenv/extmodule/
func TestAModulePushesTablesLikeAPlugin(t *testing.T) {
	dir := t.TempDir()
	s := &pushSite{t: t, dir: dir, db: filepath.Join(dir, "gpuworks.db"), mod: &pushModule{name: "pusher"}}
	sv := s.boot()
	if !errors.Is(s.mod.early, app.ErrStateNotOpen) {
		t.Fatalf("a push during Init = %v, want ErrStateNotOpen", s.mod.early)
	}
	ctx := context.Background()
	st := sv.a.Store()
	a, _, err := st.CreateNodePending("a")
	if err != nil {
		t.Fatal(err)
	}
	b, _, err := st.CreateNodePending("b")
	if err != nil {
		t.Fatal(err)
	}
	reportOn(t, st, a.UUID, 2)
	reportOn(t, st, b.UUID, 2)
	if got := sv.access(t, "pusher.reports"); got != "locked" {
		t.Fatalf("a declared key nothing answers for yet = %q, want locked", got)
	}

	h := s.mod.host
	for _, c := range []struct {
		table extapi.Table
		code  string
		param string
		value any
	}{
		// A privileged kind it did not declare, and an approved one.
		{&extapi.FleetCapacityV1{Select: extapi.SelectEnrollmentOrder, RefuseNode: extapi.Notice{Code: "PUSHER_HELD"}, RefuseCard: extapi.Notice{Code: "PUSHER_HELD"}, Hold: extapi.Notice{Code: "PUSHER_HELD"}},
			messages.ErrorPluginStateNotPermitted, "needs", "grants.tables:fleet_capacity"},
		{&extapi.BannersV1{}, messages.ErrorPluginStateNotPermitted, "needs", "push:banners"},
		// A key it did not declare, and a code it did not list.
		{&extapi.AvailabilityV1{Rows: []extapi.AvailabilityRow{{Feature: "acme.tools", DownAccess: extapi.AccessLocked, Steps: []extapi.AvailabilityStep{{Access: extapi.AccessFull}}}}},
			messages.ErrorPluginStateNotOwner, "row", "acme.tools"},
		{&extapi.NodeHoldsV1{Nodes: map[string]extapi.Notice{fmt.Sprint(a.ID): {Code: "ACME_MAINTENANCE"}}},
			messages.ErrorPluginStateNotOwner, "row", fmt.Sprint(a.ID)},
		// A body that does not decode at the kind's schema.
		{&extapi.NodeHoldsV1{Nodes: map[string]extapi.Notice{"x": {Code: "PUSHER_HELD"}}}, extapi.ErrorStateRejected, "row", "x"},
	} {
		_, err := h.PushState(ctx, c.table)
		code, params := refusal(t, err)
		if code != c.code || params[c.param] != c.value {
			t.Fatalf("push of %s = %s %v, want %s with %s=%v", c.table.TableKind(), code, params, c.code, c.param, c.value)
		}
	}
	if sv.held(t, a.UUID) || sv.held(t, b.UUID) {
		t.Fatal("a refused push held a node")
	}

	ack, err := h.PushState(ctx, &extapi.NodeHoldsV1{Nodes: map[string]extapi.Notice{fmt.Sprint(a.ID): {Code: "PUSHER_HELD", Params: extapi.Params{"ticket": "OPS-7"}}}})
	if err != nil || ack.Kind != extapi.KindNodeHolds || ack.Generation == 0 || ack.AppliedAt == nil || ack.Digest == "" {
		t.Fatalf("node holds push = %+v, %v", ack, err)
	}
	first := ack.Generation
	waitUntil(t, "node a held", func() bool { return sv.held(t, a.UUID) })
	if sv.held(t, b.UUID) {
		t.Fatal("node b is held, but only a was pushed")
	}
	avail := &extapi.AvailabilityV1{Rows: []extapi.AvailabilityRow{{Feature: "pusher.reports", DownAccess: extapi.AccessLocked,
		Steps: []extapi.AvailabilityStep{{Access: extapi.AccessReadOnly}}}}}
	if _, err := h.PushState(ctx, avail); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "pusher.reports read-only", func() bool { return sv.access(t, "pusher.reports") == "read_only" })

	// Booted again, what it pushed is enforced before it pushes anything:
	// the hold answers a status report, the key keeps its access. Its next
	// push takes the generation after the one held.
	sv.stop()
	sv = s.boot()
	st, h = sv.a.Store(), s.mod.host
	reportOn(t, st, a.UUID, 2)
	reportOn(t, st, b.UUID, 2)
	if !sv.held(t, a.UUID) || sv.held(t, b.UUID) {
		t.Fatal("after the restart, a must stay held and b not")
	}
	// The status report reached the module's hold through the scheduling
	// holder hook, with its code and parameters.
	if h := sv.hold(t, a.UUID); h.Code != "PUSHER_HELD" || h.Params["ticket"] != "OPS-7" {
		t.Fatalf("node a's hold after the restart = %+v", h)
	}
	if got := sv.access(t, "pusher.reports"); got != "read_only" {
		t.Fatalf("after the restart pusher.reports = %q", got)
	}
	ack, err = h.PushState(ctx, &extapi.NodeHoldsV1{Nodes: map[string]extapi.Notice{
		fmt.Sprint(a.ID): {Code: "PUSHER_HELD", Params: extapi.Params{"ticket": "OPS-7"}}, fmt.Sprint(b.ID): {Code: "PUSHER_HELD"}}})
	if err != nil || ack.Generation <= first {
		t.Fatalf("push after the restart = %+v, %v; the generation held was %d", ack, err, first)
	}
	waitUntil(t, "node b held", func() bool { return sv.held(t, b.UUID) })

	// Withdrawn, a table stops counting: both nodes are released, the key
	// has no answer; withdrawing again changes nothing, and a kind it did
	// not declare is refused as a push of it is.
	if err := h.WithdrawState(ctx, extapi.KindNodeHolds); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "both nodes released", func() bool { return !sv.held(t, a.UUID) && !sv.held(t, b.UUID) })
	if err := h.WithdrawState(ctx, extapi.KindAvailability); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "pusher.reports without an answer", func() bool { return sv.access(t, "pusher.reports") == "locked" })
	if err := h.WithdrawState(ctx, extapi.KindNodeHolds); err != nil {
		t.Fatalf("withdrawing a table it no longer holds = %v", err)
	}
	if code, params := refusal(t, h.WithdrawState(ctx, extapi.KindFleetCapacity)); code != messages.ErrorPluginStateNotPermitted || params["needs"] != "grants.tables:fleet_capacity" {
		t.Fatalf("withdrawing an undeclared kind = %s %v", code, params)
	}
	snap, err := st.LoadPushedState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, o := range snap.Owners {
		if o.Owner == "pusher" {
			t.Fatalf("a withdrawn table is still stored: %+v", o)
		}
	}
	// It starts afresh at any generation.
	if ack, err := h.PushState(ctx, &extapi.NodeHoldsV1{Nodes: map[string]extapi.Notice{fmt.Sprint(b.ID): {Code: "PUSHER_HELD"}}}); err != nil || ack.AppliedAt == nil {
		t.Fatalf("push after withdrawing = %+v, %v", ack, err)
	}
	waitUntil(t, "node b held again", func() bool { return sv.held(t, b.UUID) })
}

// A declaration the module could not push by stops the server from
// starting, and so does a key declared both ways or a second declaration.
func TestABadPushedStateDeclarationStopsTheServer(t *testing.T) {
	reports := []extapi.FeatureDecl{{Key: "pusher.reports", Presentation: extapi.PresentationPromote, Gate: extapi.GateSelf}}
	for name, m := range map[string]*declModule{
		"unknown kind":   {decl: app.PushedStateDecl{Tables: []string{"quotas"}}},
		"authority gate": {decl: app.PushedStateDecl{Features: []extapi.FeatureDecl{{Key: "pusher.reports", Presentation: extapi.PresentationPromote, Gate: extapi.GateAuthority}}}},
		"invalid key":    {decl: app.PushedStateDecl{Features: []extapi.FeatureDecl{{Key: "Pusher Reports", Presentation: extapi.PresentationPromote, Gate: extapi.GateSelf}}}},
		"declared twice": {decl: app.PushedStateDecl{Features: reports}, twice: true},
		"also static":    {decl: app.PushedStateDecl{Features: reports}, static: true},
	} {
		t.Run(name, func(t *testing.T) {
			m.name = "pusher"
			dir := t.TempDir()
			_, err := app.New(app.Config{Addr: "127.0.0.1:0", DataDir: dir, DBPath: filepath.Join(dir, "gpuworks.db"), AdminUser: "admin", AdminPassword: testenv.AdminPassword,
				Extensions: app.Extensions{Modules: []app.Module{m}}}, slog.New(slog.NewTextHandler(io.Discard, nil)))
			if err == nil || !strings.Contains(err.Error(), "extension pusher") {
				t.Fatalf("New = %v, want the declaration refused", err)
			}
		})
	}
}

// declModule declares pushed state as told; static also declares its keys
// with DeclareFeatures, twice declares twice.
type declModule struct {
	name          string
	decl          app.PushedStateDecl
	static, twice bool
}

func (m *declModule) Name() string { return m.name }
func (m *declModule) Init(_ context.Context, h *app.Host) error {
	if m.static {
		for _, f := range m.decl.Features {
			h.DeclareFeatures(featuregate.Feature{Key: featuregate.Key(f.Key), Presentation: featuregate.Promote})
		}
	}
	if m.twice {
		if err := h.DeclarePushedState(m.decl); err != nil {
			return err
		}
	}
	return h.DeclarePushedState(m.decl)
}
