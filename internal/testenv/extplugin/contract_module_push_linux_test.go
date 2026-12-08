//go:build linux

package extplugin

import (
	"context"
	"fmt"
	"strconv"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/app"
	"gpuworks.ai/gpuworks/pkg/extapi"
)

// holdModule is a compiled module that pushes node holds in process, beside
// the plugin host.
type holdModule struct{ host *app.Host }

func (*holdModule) Name() string { return "holdmod" }

func (m *holdModule) Init(_ context.Context, h *app.Host) error {
	m.host = h
	return h.DeclarePushedState(app.PushedStateDecl{Tables: []string{extapi.KindNodeHolds}, Codes: []string{"HOLDMOD_HELD"}})
}

func holdsOn(code string, ids ...uint) *extapi.NodeHoldsV1 {
	t := &extapi.NodeHoldsV1{Nodes: map[string]extapi.Notice{}}
	for _, id := range ids {
		t.Nodes[strconv.FormatUint(uint64(id), 10)] = extapi.Notice{Code: code}
	}
	return t
}

// A compiled module's node holds and a plugin process's merge by the
// kind's rule, a union: a node either holds is held, and one both hold
// stays held when either withdraws.
//
//	go test -tags tenantguard -run TestContractModuleAndPluginHoldsMerge ./internal/testenv/extplugin/
func TestContractModuleAndPluginHoldsMerge(t *testing.T) {
	s := newSite(t)
	mod := &holdModule{}
	s.modules = []app.Module{mod}
	sv := s.boot()
	st := sv.a.Store()
	a, b, c := node(t, st, "a", 2), node(t, st, "b", 2), node(t, st, "c", 2)
	ctx := context.Background()

	if _, err := mod.host.PushState(ctx, holdsOn("HOLDMOD_HELD", a.ID, b.ID)); err != nil {
		t.Fatal(err)
	}
	s.args("acme_fake", "--requires", requiresAll(),
		"--push", fmt.Sprintf(`node_holds={"nodes":{"%d":{"code":"ACME_MAINTENANCE"},"%d":{"code":"ACME_MAINTENANCE"}}}`, b.ID, c.ID))
	sv.install(s.fakePackage("acme_fake", "1.0.0"), true)
	if r := s.waitResults("acme_fake", 1)[0]; r.Kind != extapi.KindNodeHolds || !r.OK {
		t.Fatalf("plugin push = %+v", r)
	}
	waitFor(t, "every node held", func() bool {
		return heldByPlugins(t, st, a.UUID) && heldByPlugins(t, st, b.UUID) && heldByPlugins(t, st, c.UUID)
	})
	// A node both hold shows the notice of the owner first by id.
	for uuid, want := range map[string]string{a.UUID: "HOLDMOD_HELD", b.UUID: "ACME_MAINTENANCE", c.UUID: "ACME_MAINTENANCE"} {
		n, err := st.NodeByUUID(uuid)
		if err != nil {
			t.Fatal(err)
		}
		if got := st.HoldOf(n).Code; got != want {
			t.Fatalf("node %s held with %q, want %q", n.Name, got, want)
		}
	}

	// The module withdraws: only the node it alone held is released.
	if err := mod.host.WithdrawState(ctx, extapi.KindNodeHolds); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "node a released", func() bool { return !heldByPlugins(t, st, a.UUID) })
	if !heldByPlugins(t, st, b.UUID) || !heldByPlugins(t, st, c.UUID) {
		t.Fatal("the plugin's holds went with the module's")
	}

	// The plugin is uninstalled: its holds go, the module's new one stays.
	if _, err := mod.host.PushState(ctx, holdsOn("HOLDMOD_HELD", b.ID)); err != nil {
		t.Fatal(err)
	}
	sv.uninstall("acme_fake", false)
	waitFor(t, "node c released", func() bool { return !heldByPlugins(t, st, c.UUID) })
	if !heldByPlugins(t, st, b.UUID) || heldByPlugins(t, st, a.UUID) {
		t.Fatal("after the uninstall only the module's node b stays held")
	}
}
