package app

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/api/dto"
	"gpuworks.ai/gpuworks/internal/server/auth"
	"gpuworks.ai/gpuworks/internal/server/bus"
	"gpuworks.ai/gpuworks/internal/server/featuregate"
	"gpuworks.ai/gpuworks/internal/server/pushstate"
	"gpuworks.ai/gpuworks/internal/server/store"
	"gpuworks.ai/gpuworks/internal/server/store/pstate"
	"gpuworks.ai/gpuworks/internal/testenv/memdb"
	"gpuworks.ai/gpuworks/pkg/extapi"
)

func TestPushedStateHooksAdaptWithoutAllocating(t *testing.T) {
	st, err := store.Open(memdb.DSN(t, "pushed_state_hooks"), bus.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	ctx := context.Background()
	str := func(s string) *string { return &s }
	maxNodes := int64(1)

	// What a plugin pushed before the restart: a hold, a cap and a banner.
	holds := pstate.TableWrite{Record: pstate.Owner{Owner: "acme_authority", Kind: extapi.KindNodeHolds, Schema: 1, Generation: 1, Digest: "sha256:x"}}
	holds.Insert.NodeHolds = []pstate.NodeHold{{Owner: "acme_authority", NodeID: 9, Code: "ACME_MAINTENANCE"}}
	holds.Insert.Params = []pstate.NoticeParam{{Owner: "acme_authority", Kind: extapi.KindNodeHolds, Entry: "9", Slot: pstate.SlotNode, Key: "ticket", Str: str("OPS-1")}}
	capacity := pstate.TableWrite{Record: pstate.Owner{Owner: "acme_authority", Kind: extapi.KindFleetCapacity, Schema: 1, Generation: 1, Digest: "sha256:y"}}
	capacity.Insert.FleetCapacity = []pstate.FleetCapacity{{Owner: "acme_authority", Select: extapi.SelectEnrollmentOrder, RefuseNodeCode: "ACME_NODE_LIMIT", RefuseCardCode: "ACME_CARD_LIMIT", HoldCode: "ACME_OVER_CAPACITY"}}
	capacity.Insert.CapacitySteps = []pstate.CapacityStep{{Owner: "acme_authority", MaxNodesWithCards: &maxNodes}}
	banners := pstate.TableWrite{Record: pstate.Owner{Owner: "acme_authority", Kind: extapi.KindBanners, Schema: 1, Generation: 1, Digest: "sha256:z"}}
	banners.Insert.Banners = []pstate.Banner{{Owner: "acme_authority", BannerID: "grace", Audience: extapi.AudienceAdmin}}
	banners.Insert.BannerSteps = []pstate.BannerStep{{Owner: "acme_authority", BannerID: "grace", Severity: extapi.SeverityWarning, NoticeCode: "ACME_GRACE"}}
	if _, err := st.WritePushedState(ctx, &pstate.Batch{Tables: []pstate.TableWrite{holds, capacity, banners}}); err != nil {
		t.Fatal(err)
	}

	grants := extapi.CertGrants{IDPrefixes: []string{"acme_"}, FeatureNS: []string{"acme"}, AuthorityID: "acme_authority", Tables: []string{extapi.KindFleetCapacity}, MinIsolation: extapi.IsolationLandlock}
	state := pushstate.New(pushstate.Config{
		Store: st, Fleet: PushedStateFleet(st), Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Packages: []pushstate.Package{{ID: "acme_authority", Publisher: "acme", Grants: grants, Verified: true,
			Features: []extapi.FeatureDecl{{Key: "acme.backup", Presentation: extapi.PresentationPromote, Gate: extapi.GateAuthority}}}},
	})
	if err := state.Load(ctx); err != nil {
		t.Fatal(err)
	}
	hooks := NewPushedStateHooks(state)
	holder := hooks.Holder()
	if holder.Source() != pushstate.HoldSource {
		t.Fatalf("source = %q", holder.Source())
	}
	if err := st.AddSchedulingHolder(holder); err != nil {
		t.Fatalf("the store refuses the holder: %v", err)
	}
	st.AddNodeEnrollmentGuard(hooks.GuardNode)

	hold := holder.Hold(store.NodeHoldFacts{ID: 9, OwnedCards: 8})
	if !hold.Held() || hold.ProductError().Code() != "ACME_MAINTENANCE" || hold.Params["ticket"] != "OPS-1" {
		t.Fatalf("hold = %+v", hold)
	}
	if refusal := hooks.GuardNode(store.FleetCapacity{NodesWithCards: 1}); refusal == nil || refusal.Code() != "ACME_NODE_LIMIT" {
		t.Fatalf("guard = %v", refusal)
	}
	if a := hooks.Features().Availability("acme.backup"); a.Access != featuregate.Locked {
		t.Fatalf("availability = %+v", a)
	}
	admin, member := hooks.Banners().Banners(ctx, auth.Claims{Role: auth.RoleAdmin}), hooks.Banners().Banners(ctx, auth.Claims{Role: "user"})
	if len(admin) != 1 || admin[0].ID != "acme_authority.grace" || admin[0].Message.Code != "ACME_GRACE" || len(member) != 0 {
		t.Fatalf("banners: admin=%+v member=%+v", admin, member)
	}
	// Another tenant's administrator is no platform administrator: the
	// administrator banners are not theirs (ADR 0101 decision 3).
	if tenantAdmin := hooks.Banners().Banners(ctx, auth.Claims{Role: auth.RoleAdmin, TenantID: 2}); len(tenantAdmin) != 0 {
		t.Fatalf("banners: tenant administrator=%+v", tenantAdmin)
	}

	var (
		held    store.NodeHold
		refusal any
		av      featuregate.Availability
		shown   []dto.ConsoleBanner
	)
	bs := hooks.Banners()
	for name, fn := range map[string]func(){
		"hold":       func() { held = holder.Hold(store.NodeHoldFacts{ID: 9, OwnedCards: 8}) },
		"no hold":    func() { held = holder.Hold(store.NodeHoldFacts{ID: 3, OwnedCards: 0}) },
		"guard":      func() { refusal = hooks.GuardNode(store.FleetCapacity{}) },
		"feature":    func() { av = hooks.Features().Availability("acme.backup") },
		"banners":    func() { shown = bs.Banners(ctx, auth.Claims{Role: auth.RoleAdmin}) },
		"no banners": func() { shown = bs.Banners(ctx, auth.Claims{Role: "user"}) },
	} {
		if n := testing.AllocsPerRun(1000, fn); n != 0 {
			t.Errorf("%s: %v allocations per call", name, n)
		}
	}
	_, _, _, _ = held, refusal, av, shown

	// A new snapshot is converted afresh.
	runCtx, stop := context.WithCancel(ctx)
	ran := make(chan error, 1)
	go func() { ran <- state.Run(runCtx, nil) }()
	defer func() { stop(); <-ran }()
	state.OwnerUp("acme_authority", 1)
	pusher := pushstate.Pusher{ID: "acme_authority", Publisher: "acme", Grants: grants, Permissions: []string{"push:banners"}, Codes: []string{"ACME_EXPIRED", "ACME_GRACE"}, Generation: 1}
	body := `{"banners":[{"audience":"admin","id":"grace","steps":[{"notice":{"code":"ACME_EXPIRED"},"severity":"danger"}]}]}`
	if _, w := state.Push(ctx, pusher, &extapi.StatePush{Kind: extapi.KindBanners, Schema: 1, Generation: 2, Body: json.RawMessage(body)}); w != nil {
		t.Fatalf("push: %+v", w)
	}
	if got := bs.Banners(ctx, auth.Claims{Role: auth.RoleAdmin}); len(got) != 1 || got[0].Message.Code != "ACME_EXPIRED" || got[0].Severity != extapi.SeverityDanger {
		t.Fatalf("banners after a push: %+v", got)
	}

	// The fleet reader converts the store's fleet in enrollment order.
	for _, uuid := range []string{"n-1", "n-2"} {
		if _, err := st.RegisterNode(uuid, store.HashToken(uuid), uuid); err != nil {
			t.Fatal(err)
		}
	}
	fleet, err := PushedStateFleet(st)(ctx)
	if err != nil || len(fleet) != 2 || fleet[0].ID >= fleet[1].ID {
		t.Fatalf("fleet = %+v, %v", fleet, err)
	}
}
