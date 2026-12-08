package pushstate

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/server/featuregate"
	"gpuworks.ai/gpuworks/internal/server/messages"
	"gpuworks.ai/gpuworks/internal/testenv/memdb"
	"gpuworks.ai/gpuworks/pkg/extapi"
)

// holdMod is a compiled module that pushes node holds and the availability
// of its own key.
var holdMod = Module{Name: "holdmod", Tables: []string{extapi.KindNodeHolds, extapi.KindAvailability},
	Features: []extapi.FeatureDecl{{Key: "holdmod.reports", Presentation: extapi.PresentationPromote, Gate: extapi.GateSelf}},
	Codes:    []string{"HOLDMOD_HELD"}}

// holdsOnly declares node holds alone.
var holdsOnly = Module{Name: "holdsonly", Tables: []string{extapi.KindNodeHolds}, Codes: []string{"HOLDMOD_HELD"}}

func withModules(mods ...Module) func(*Config) {
	return func(c *Config) { c.Modules = mods }
}

// A module pushes with the identity its declaration builds, checked exactly
// as a plugin's push is: the kinds it declared, its own key and codes, and
// nothing else.
func TestAModulePushesOnlyWhatItDeclared(t *testing.T) {
	h := newHarness(t, openStore(t, ""), newFakeClock("2026-12-01T00:00:00Z"), withModules(holdMod, holdsOnly)).load().run()
	m := holdMod.Pusher()
	h.push(m, extapi.KindNodeHolds, 1, `{"nodes":{"7":{"code":"HOLDMOD_HELD","params":{"ticket":"OPS-7"}}}}`)
	if hold := h.s.Hold(7, 8); hold.Code != "HOLDMOD_HELD" || hold.Params["ticket"] != "OPS-7" {
		t.Fatalf("module hold = %+v", hold)
	}
	if a := h.s.Availability("holdmod.reports"); a.Access != featuregate.Locked || a.Notice.Code() != messages.ErrorFeatureProviderAbsent {
		t.Fatalf("its key before it answers = %+v", a)
	}
	h.push(m, extapi.KindAvailability, 1, `{"rows":[{"feature":"holdmod.reports","down_access":"locked","steps":[{"access":"read_only"}]}]}`)
	if a := h.s.Availability("holdmod.reports"); a.Access != featuregate.ReadOnly {
		t.Fatalf("its key after it answers = %+v", a)
	}
	if owner := h.s.FeatureOwner("holdmod.reports"); owner != "holdmod" {
		t.Fatalf("owner of its key = %q", owner)
	}

	for _, c := range []struct {
		kind, body, code, field, want string
	}{
		{extapi.KindFleetCapacity, capacityBody(2, 16), messages.ErrorPluginStateNotPermitted, "needs", "grants.tables:fleet_capacity"},
		{extapi.KindBanners, `{"banners":[]}`, messages.ErrorPluginStateNotPermitted, "needs", "push:banners"},
		{extapi.KindAttestations, `{"attestations":[]}`, messages.ErrorPluginStateNotPermitted, "needs", "grants.authority_id"},
		{extapi.KindAvailability, `{"rows":[{"feature":"acme.tools","down_access":"locked","steps":[{"access":"full"}]}]}`, messages.ErrorPluginStateNotOwner, "row", "acme.tools"},
		{extapi.KindNodeHolds, `{"nodes":{"7":{"code":"ACME_MAINTENANCE"}}}`, messages.ErrorPluginStateNotOwner, "row", "7"},
	} {
		_, w := h.try(m, c.kind, 9, c.body)
		if w == nil || w.Code != c.code || w.Params[c.field] != c.want {
			t.Fatalf("module push of %s = %+v, want %s with %s=%s", c.kind, w, c.code, c.field, c.want)
		}
	}

	// Availability is checked row by row for a plugin, but a module that
	// did not declare it may not push or withdraw it at all, even for a
	// row with no key it does not own.
	only := holdsOnly.Pusher()
	if _, w := h.try(only, extapi.KindAvailability, 1, `{"rows":[]}`); w == nil || w.Code != messages.ErrorPluginStateNotPermitted || w.Params["needs"] != "push:availability" {
		t.Fatalf("an undeclared availability push = %+v", w)
	}
	var pe *messages.ProductError
	if err := h.s.Withdraw(context.Background(), only, extapi.KindAvailability); !errors.As(err, &pe) || pe.Code() != messages.ErrorPluginStateNotPermitted || pe.Params()["needs"] != "push:availability" {
		t.Fatalf("an undeclared availability withdraw = %v", err)
	}
	h.push(only, extapi.KindNodeHolds, 1, `{"nodes":{"8":{"code":"HOLDMOD_HELD"}}}`)

	// A module that declares attestations answers for its own keys only,
	// and what it attests is not relayed to the project publisher's
	// packages.
	attest := Module{Name: "attest", Tables: []string{extapi.KindAttestations},
		Features: []extapi.FeatureDecl{{Key: "attest.audit", Presentation: extapi.PresentationPromote, Gate: extapi.GateSelf}}}
	ha := newHarness(t, openStore(t, memdb.DSN(t, t.Name()+"_attest")), newFakeClock("2026-12-01T00:00:00Z"), withModules(attest)).load().run()
	ha.push(attest.Pusher(), extapi.KindAttestations, 1, `{"attestations":[{"name":"own","feature":"attest.audit","format":"attest.v1","blob":"eA=="}]}`)
	if _, w := ha.try(attest.Pusher(), extapi.KindAttestations, 2, `{"attestations":[{"name":"other","feature":"audit","format":"attest.v1","blob":"eA=="}]}`); w == nil || w.Code != messages.ErrorPluginStateNotOwner {
		t.Fatalf("a module attesting the namespace's key = %+v", w)
	}
	if got := ha.s.Attestations(extapi.ProjectPublisher); len(got) != 0 {
		t.Fatalf("a module's attestations were relayed: %+v", got)
	}
}

// A module's rows merge with a plugin's by the kind's rule (node holds: a
// union, the owner first by id keeping its notice on a node both hold), and
// a withdrawn table stops counting while the other owner's stays.
func TestAModuleTableMergesWithAPluginsAndIsWithdrawn(t *testing.T) {
	h := newHarness(t, openStore(t, ""), newFakeClock("2026-12-01T00:00:00Z"), withModules(holdMod)).load().run()
	m := holdMod.Pusher()
	h.push(m, extapi.KindNodeHolds, 1, `{"nodes":{"7":{"code":"HOLDMOD_HELD"},"9":{"code":"HOLDMOD_HELD"}}}`)
	h.push(pusherOf(acmeOps, "push:node_holds"), extapi.KindNodeHolds, 1, `{"nodes":{"7":{"code":"ACME_MAINTENANCE"},"8":{"code":"ACME_MAINTENANCE"}}}`)
	for id, want := range map[uint]string{7: "ACME_MAINTENANCE", 8: "ACME_MAINTENANCE", 9: "HOLDMOD_HELD"} {
		if got := h.s.Hold(id, 8).Code; got != want {
			t.Fatalf("node %d held with %q, want %q", id, got, want)
		}
	}

	ctx := context.Background()
	before := h.reapply.Load()
	if err := h.s.Withdraw(ctx, m, extapi.KindNodeHolds); err != nil {
		t.Fatal(err)
	}
	if h.s.Hold(9, 8).Code != "" || h.s.Hold(7, 8).Code != "ACME_MAINTENANCE" || h.s.Hold(8, 8).Code != "ACME_MAINTENANCE" {
		t.Fatal("withdrawing the module's holds must release its own node and keep the plugin's")
	}
	if h.reapply.Load() == before || !equalNodes(h.lastScope(), []uint{9}) {
		t.Fatalf("the release asked for a pass over %v", h.lastScope())
	}
	if held := h.s.Held("holdmod"); len(held) != 0 {
		t.Fatalf("a withdrawn table is still held: %+v", held)
	}
	// Withdrawing again commits nothing new; a kind it may not push is
	// refused as its push is, and a kind that does not exist too.
	if err := h.s.Withdraw(ctx, m, extapi.KindNodeHolds); err != nil {
		t.Fatal(err)
	}
	var pe *messages.ProductError
	if err := h.s.Withdraw(ctx, m, extapi.KindBanners); !errors.As(err, &pe) || pe.Code() != messages.ErrorPluginStateNotPermitted || pe.Params()["needs"] != "push:banners" {
		t.Fatalf("withdrawing an undeclared kind = %v", err)
	}
	if err := h.s.Withdraw(ctx, m, "quotas"); !errors.As(err, &pe) || pe.Code() != messages.ErrorPluginStateNotPermitted {
		t.Fatalf("withdrawing an unknown kind = %v", err)
	}
	// A fresh table starts at any generation.
	h.push(m, extapi.KindNodeHolds, 1, `{"nodes":{"9":{"code":"HOLDMOD_HELD"}}}`)
	if h.s.Hold(9, 8).Code != "HOLDMOD_HELD" {
		t.Fatal("a push after withdrawing did not hold")
	}
}

func equalNodes(a, b []uint) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// A module runs in the server's process: after a restart what it pushed is
// enforced at once, it is never recorded down, and its grants never narrow
// however long it does not push. A package that declares its key, or takes
// its id, does not take either from it.
func TestAModuleIsNeverDownAndKeepsItsKey(t *testing.T) {
	dsn := durableDSN(t)
	clk := newFakeClock("2026-12-01T00:00:00Z")
	{
		st := openStore(t, dsn)
		h := newHarness(t, st, clk, withModules(holdMod)).load().run()
		h.push(holdMod.Pusher(), extapi.KindAvailability, 1, `{"down_grace_s":60,"rows":[{"feature":"holdmod.reports","down_access":"locked","steps":[{"access":"full"}]}]}`)
		h.push(holdMod.Pusher(), extapi.KindNodeHolds, 1, `{"nodes":{"9":{"code":"HOLDMOD_HELD"}}}`)
		h.stop()
	}
	rival := Package{ID: "a_rival", Publisher: extapi.ProjectPublisher, Grants: projGrants, Verified: true,
		Features: []extapi.FeatureDecl{{Key: "holdmod.reports", Presentation: extapi.PresentationPromote, Gate: extapi.GateSelf}}}
	squatter := Package{ID: "holdmod", Publisher: "acme", Grants: acmeGrants}
	h := newHarness(t, openStore(t, dsn), clk, withModules(holdMod), func(c *Config) {
		c.Packages = append([]Package{rival, squatter}, allPackages...)
	}).load()
	clk.advance(24 * time.Hour)
	h.recombine()
	if a := h.s.Availability("holdmod.reports"); a.Access != featuregate.Full {
		t.Fatalf("a day after the restart the module's key = %+v", a)
	}
	if hold := h.s.Hold(9, 8); hold.Code != "HOLDMOD_HELD" {
		t.Fatalf("hold after the restart = %+v", hold)
	}
	r := h.s.OwnerReport("holdmod")
	if !r.DownSince.IsZero() || !r.Installed || !r.Verified || len(r.Tables) != 2 {
		t.Fatalf("module report = %+v", r)
	}
	if owner := h.s.FeatureOwner("holdmod.reports"); owner != "holdmod" {
		t.Fatalf("the key went to %q", owner)
	}
	// The package that took its id is marked down and uninstalled: the
	// module is neither.
	h.run()
	h.s.OwnerDown("holdmod")
	if err := h.s.Uninstall(context.Background(), "holdmod"); err != nil {
		t.Fatal(err)
	}
	if r := h.s.OwnerReport("holdmod"); !r.DownSince.IsZero() || len(r.Tables) != 2 || h.s.Hold(9, 8).Code != "HOLDMOD_HELD" {
		t.Fatalf("after the squatter's down and uninstall the module = %+v", r)
	}
	// A new set of installed packages keeps the module.
	h.s.SetPackages(allPackages)
	if installed, verified := h.s.reg.installed("holdmod"); !installed || !verified {
		t.Fatal("SetPackages dropped the module")
	}
	if snap, err := h.st.LoadPushedState(context.Background()); err != nil || len(snap.Down) != 0 {
		t.Fatalf("down records = %+v, %v", snap.Down, err)
	}
}

// What a module declares is checked before it can push by it, and the
// identity it pushes as is exactly its declaration.
func TestAModuleDeclarationAndIdentity(t *testing.T) {
	ok := Module{Name: "attest", Tables: []string{extapi.KindAttestations, extapi.KindFleetCapacity}}
	if err := ok.Check(); err != nil {
		t.Fatal(err)
	}
	p := ok.Pusher()
	if p.ID != "attest" || p.Publisher != extapi.ProjectPublisher || p.Generation != moduleGeneration ||
		strings.Join(p.Permissions, ",") != "push:attestations,push:fleet_capacity" ||
		strings.Join(p.Grants.Tables, ",") != "attestations,fleet_capacity" || p.Grants.AuthorityID != "attest" {
		t.Fatalf("pusher = %+v", p)
	}
	if holdMod.Pusher().Grants.AuthorityID != "" {
		t.Fatal("a module that does not push an authority's kind is no authority")
	}
	if pkg := holdMod.Package(); pkg.ID != "holdmod" || !pkg.Verified || len(pkg.Features) != 1 {
		t.Fatalf("package = %+v", pkg)
	}
	key := func(k, gate, presentation string) []extapi.FeatureDecl {
		return []extapi.FeatureDecl{{Key: k, Gate: gate, Presentation: presentation}}
	}
	for name, m := range map[string]Module{
		"unknown kind":   {Tables: []string{"quotas"}},
		"kind twice":     {Tables: []string{extapi.KindNodeHolds, extapi.KindNodeHolds}},
		"invalid key":    {Features: key("Holdmod Reports", extapi.GateSelf, extapi.PresentationPromote)},
		"authority gate": {Features: key("holdmod.reports", extapi.GateAuthority, extapi.PresentationPromote)},
		"presentation":   {Features: key("holdmod.reports", extapi.GateSelf, "flash")},
		"key twice":      {Features: append(key("holdmod.reports", extapi.GateSelf, extapi.PresentationPromote), key("holdmod.reports", extapi.GateNone, extapi.PresentationPromote)...)},
		"code twice":     {Codes: []string{"HOLDMOD_HELD", "HOLDMOD_HELD"}},
		"empty code":     {Codes: []string{""}},
		"not a code":     {Codes: []string{"holdmod-held"}},
		"one word":       {Codes: []string{"HELD"}},
	} {
		m.Name = "holdmod"
		if err := m.Check(); err == nil {
			t.Errorf("%s: the declaration was accepted", name)
		}
	}
}

// A package that held a module's id before the module took it
// (PLUGIN_ID_TAKEN) left tables under that name. The module adopts only
// the kinds it declares; the others are left out at boot, still stored, and
// deleted when the package is uninstalled, with its down record.
func TestAModuleLeavesOutWhatThePackageBeforeItPushed(t *testing.T) {
	dsn := durableDSN(t)
	clk := newFakeClock("2026-12-01T00:00:00Z")
	squatter := Package{ID: "holdmod", Publisher: "acme", Grants: acmeGrants, Verified: true}
	{
		h := newHarness(t, openStore(t, dsn), clk, func(c *Config) { c.Packages = append([]Package{squatter}, allPackages...) }).load().run()
		p := pusherOf(squatter, "push:node_holds", "push:banners")
		h.push(p, extapi.KindNodeHolds, 1, `{"nodes":{"7":{"code":"ACME_MAINTENANCE"}}}`)
		h.push(p, extapi.KindBanners, 1, `{"banners":[{"id":"left","audience":"all","steps":[{"severity":"warning","notice":{"code":"ACME_GRACE"}}]}]}`)
		h.s.OwnerDown("holdmod")
		h.stop()
	}
	owners := func(h *harness) []string {
		snap, err := h.st.LoadPushedState(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, o := range snap.Owners {
			if o.Owner == "holdmod" {
				out = append(out, o.Kind)
			}
		}
		for _, d := range snap.Down {
			if d.Owner == "holdmod" {
				out = append(out, "down")
			}
		}
		return out
	}

	h := newHarness(t, openStore(t, dsn), clk, withModules(holdMod), func(c *Config) {
		c.Packages = append([]Package{squatter}, allPackages...)
	}).load().run()
	for _, b := range h.s.Banners(true) {
		if strings.HasPrefix(b.ID, "holdmod.") {
			t.Fatalf("the package's banner is shown as the module's: %+v", b)
		}
	}
	if hold := h.s.Hold(7, 8); hold.Code != "ACME_MAINTENANCE" {
		t.Fatalf("a kind the module declares is its own, held as pushed: %+v", hold)
	}
	if r := h.s.OwnerReport("holdmod"); len(r.Tables) != 1 || r.Tables[0].Kind != extapi.KindNodeHolds || !r.DownSince.IsZero() {
		t.Fatalf("module report = %+v", r)
	}
	if got := strings.Join(owners(h), ","); got != "banners,node_holds,down" {
		t.Fatalf("stored before the uninstall: %s", got)
	}
	// The module's own push replaces what it adopted.
	h.push(holdMod.Pusher(), extapi.KindNodeHolds, 2, `{"nodes":{"9":{"code":"HOLDMOD_HELD"}}}`)
	if h.s.Hold(7, 8).Code != "" || h.s.Hold(9, 8).Code != "HOLDMOD_HELD" {
		t.Fatal("the module's push did not replace the adopted holds")
	}

	if err := h.s.Uninstall(context.Background(), "holdmod"); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(owners(h), ","); got != "node_holds" {
		t.Fatalf("stored after the uninstall: %s", got)
	}
	if h.s.Hold(9, 8).Code != "HOLDMOD_HELD" {
		t.Fatal("uninstalling the package released the module's hold")
	}
}

// A withdraw takes a push of the kind still waiting for its commit with
// it: a waiter still waiting is answered superseded, and one whose wait
// ended (its context) does not commit after the withdraw.
func TestAWithdrawCancelsAPendingPush(t *testing.T) {
	h := newHarness(t, openStore(t, ""), newFakeClock("2026-12-01T00:00:00Z"), withModules(holdMod)).load()
	m := holdMod.Pusher()
	pending := func() bool {
		h.s.mu.Lock()
		defer h.s.mu.Unlock()
		return h.s.pending[ownerKind{"holdmod", extapi.KindNodeHolds}] != nil
	}
	withdrawn := make(chan error, 1)

	// A waiter still waiting: the tick does not run until the withdraw has
	// taken the push.
	acks := make(chan *extapi.StateAck, 1)
	go func() {
		ack, w := h.try(m, extapi.KindNodeHolds, 1, `{"nodes":{"7":{"code":"HOLDMOD_HELD"}}}`)
		if w != nil {
			t.Errorf("push = %+v", w)
		}
		acks <- ack
	}()
	h.waitFor("the push to queue", pending)
	go func() { withdrawn <- h.s.Withdraw(context.Background(), m, extapi.KindNodeHolds) }()
	ack := <-acks
	if ack == nil || ack.Generation != 1 || ack.SupersededBy != 2 || ack.AppliedAt != nil || ack.Validate() != nil {
		t.Fatalf("the withdrawn push's ack = %+v", ack)
	}

	// A push whose caller stopped waiting is withdrawn too.
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, w := h.s.Push(ctx, m, &extapi.StatePush{Kind: extapi.KindNodeHolds, Schema: 1, Generation: 2,
		Body: []byte(`{"nodes":{"8":{"code":"HOLDMOD_HELD"}}}`)}); w == nil || w.Reason != extapi.ReasonCancelled {
		t.Fatalf("the abandoned push = %+v", w)
	}
	if !pending() {
		t.Fatal("the abandoned push is not pending")
	}
	go func() { withdrawn <- h.s.Withdraw(context.Background(), m, extapi.KindNodeHolds) }()
	h.waitFor("the withdraw to take the push", func() bool { return !pending() })

	h.run()
	for range 2 {
		if err := <-withdrawn; err != nil {
			t.Fatal(err)
		}
	}
	if h.s.Hold(7, 8).Code != "" || h.s.Hold(8, 8).Code != "" || len(h.s.Held("holdmod")) != 0 {
		t.Fatal("a withdrawn push committed")
	}
}
