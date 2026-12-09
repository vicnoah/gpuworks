package planning

import (
	"strings"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/deploy"
	"gpuworks.ai/gpuworks/internal/server/scheduler"
	"gpuworks.ai/gpuworks/internal/server/store"
	"gpuworks.ai/gpuworks/internal/server/yieldpolicy"
)

// held is launchHeld for a newcomer of policy needing gpus cards, asserted to
// be a launch neither launchYield nor launchReserved explains, as the
// planner calls it.
func (c *yieldCards) held(t *testing.T, policy string, gpus int) *LaunchHeld {
	t.Helper()
	req := scheduler.Request{WeightBytes: int64(gpus) * 4 << 30, HeadCount: 8, GPUMemUtil: 0.6, AllowedTPs: []int{gpus}}
	view := ledgerView{reserved: reservedAgainst(c.st, policy)}
	insts := nodeInstances(t, c.st, c.node)
	if scheduler.Schedule(req, nodeSnapshot(c.st, c.node, true, "", view)).OK {
		t.Fatal("the cards are free with the holders awake")
	}
	if y := launchYield(c.st, c.node, insts, 0, policy, req, true, "", view); y != nil {
		t.Fatalf("a %q launch waits for holders: %+v", policy, y)
	}
	if r := launchReserved(c.st, c.node, insts, req, true, "", view); r != nil {
		t.Fatalf("a %q launch is kept off sleepers' cards: %+v", policy, r)
	}
	return launchHeld(c.st, c.node, insts, 0, policy, req, true, "", view)
}

func (c *yieldCards) heldRefusal(t *testing.T, policy string, gpus int) scheduler.Reason {
	t.Helper()
	held := c.held(t, policy, gpus)
	if held == nil {
		t.Fatalf("a %q launch of %d cards is not held by yield policy", policy, gpus)
	}
	p, _ := yieldpolicy.Parse(policy, yieldpolicy.Overrides{})
	return HeldRefusal(c.node, p, held)
}

// A launch that never yields waits for no holder, so cards held awake by a
// deployment that would yield to one that shares refuse it by that holder's
// name and policy; a newcomer that shares would wait for it instead.
func TestANeverLaunchOnASharersCardsNamesTheSharer(t *testing.T) {
	c := newYieldCards(t, 1)
	asr := c.deployment(t, "qwen3-asr", yieldpolicy.Idle)
	c.instance(t, asr, "asr-1", "[0]", 0)
	reason := c.heldRefusal(t, yieldpolicy.Never, 1)
	if reason.Code != scheduler.ReasonDoesNotWaitForYield || jsonText(t, reason.Params) !=
		`{"blockers":[],"gpus":[0],"holders":[{"deployment":"qwen3-asr","policy":"idle"}],"node":"cards-node"}` {
		t.Fatalf("refusal = %s %s", reason.Code, jsonText(t, reason.Params))
	}
	// An empty policy reads as never.
	if got := c.heldRefusal(t, "", 1); jsonText(t, got) != jsonText(t, reason) {
		t.Fatalf("an unset policy = %s, want %s", jsonText(t, got), jsonText(t, reason))
	}
	// A never launch beside a never holder is plain cards in use: no
	// policy of its own would make it wait.
	t.Run("never holder", func(t *testing.T) {
		c := newYieldCards(t, 1)
		batch := c.deployment(t, "batch", yieldpolicy.Never)
		c.instance(t, batch, "batch-1", "[0]", 0)
		if got := c.held(t, yieldpolicy.Never, 1); got != nil {
			t.Fatalf("a never launch beside a never holder = %+v", got)
		}
	})
}

// A launch that shares cards beside a holder that never yields is refused by
// the holder's name: it does not yield to the launch.
func TestASharingLaunchOnANeverHoldersCardsNamesTheHolder(t *testing.T) {
	c := newYieldCards(t, 1)
	batch := c.deployment(t, "batch", yieldpolicy.Never)
	c.instance(t, batch, "batch-1", "[0]", 0)
	reason := c.heldRefusal(t, yieldpolicy.Idle, 1)
	if reason.Code != scheduler.ReasonHeldByNonYielding || jsonText(t, reason.Params) !=
		`{"blockers":[{"deployment":"batch","policy":"never"}],"gpus":[0],"holders":[],"node":"cards-node"}` {
		t.Fatalf("refusal = %s %s", reason.Code, jsonText(t, reason.Params))
	}
}

// A two-card launch over a sharing holder on one card and a never holder on
// the other names both: for a launch that shares, the sharer with the terms
// it gives way on and the never holder as what keeps it off; for one that
// never yields, the sharer as what it would wait for and the never holder
// beside it.
func TestATwoCardLaunchOverMixedHoldersNamesEach(t *testing.T) {
	c := newYieldCards(t, 2)
	shared := c.deployment(t, "shared", yieldpolicy.TimeSlice)
	batch := c.deployment(t, "batch", yieldpolicy.Never)
	c.instance(t, shared, "shared-1", "[0]", 0)
	c.instance(t, batch, "batch-1", "[1]", 0)

	reason := c.heldRefusal(t, yieldpolicy.TimeSlice, 2)
	if reason.Code != scheduler.ReasonHeldByNonYielding || jsonText(t, reason.Params) !=
		`{"blockers":[{"deployment":"batch","policy":"never"}],"gpus":[0,1],"holders":[{"at_once":false,"deployment":"shared","idle_sec":30,"max_serve_sec":120,"policy":"timeslice"}],"node":"cards-node"}` {
		t.Fatalf("sharing launch = %s %s", reason.Code, jsonText(t, reason.Params))
	}
	reason = c.heldRefusal(t, yieldpolicy.Never, 2)
	if reason.Code != scheduler.ReasonDoesNotWaitForYield || jsonText(t, reason.Params) !=
		`{"blockers":[{"deployment":"batch","policy":"never"}],"gpus":[0,1],"holders":[{"deployment":"shared","policy":"timeslice"}],"node":"cards-node"}` {
		t.Fatalf("never launch = %s %s", reason.Code, jsonText(t, reason.Params))
	}
	// One card: the sharer's card would do for a launch that shares, so it
	// waits for it (launchYield) and is no held refusal.
	req := scheduler.Request{WeightBytes: 4 << 30, HeadCount: 8, GPUMemUtil: 0.6, AllowedTPs: []int{1}}
	view := ledgerView{reserved: reservedAgainst(c.st, yieldpolicy.Idle)}
	if launchYield(c.st, c.node, nodeInstances(t, c.st, c.node), 0, yieldpolicy.Idle, req, true, "", view) == nil {
		t.Fatal("a one-card launch that shares does not wait for the sharer")
	}
}

// Held names only what keeps the launch off: a launch that would not fit with
// every holder asleep, a holder already ordered to sleep, and the launching
// deployment's own replica are not named.
func TestAHeldLaunchNamesOnlyTheHoldersInItsWay(t *testing.T) {
	c := newYieldCards(t, 1)
	batch := c.deployment(t, "batch", yieldpolicy.Never)
	c.instance(t, batch, "batch-1", "[0]", 0)
	// Too big for the card even when it is free.
	req := scheduler.Request{WeightBytes: 32 << 30, HeadCount: 8, GPUMemUtil: 0.6, AllowedTPs: []int{1}}
	if got := launchHeld(c.st, c.node, nodeInstances(t, c.st, c.node), 0, yieldpolicy.Idle, req, true, "", ledgerView{}); got != nil {
		t.Fatalf("a launch that never fits = %+v", got)
	}
	// The launching deployment's own replica is no holder.
	req = scheduler.Request{WeightBytes: 4 << 30, HeadCount: 8, GPUMemUtil: 0.6, AllowedTPs: []int{1}}
	if got := launchHeld(c.st, c.node, nodeInstances(t, c.st, c.node), batch.ID, yieldpolicy.Idle, req, true, "", ledgerView{}); got != nil {
		t.Fatalf("a launch held by its own replica = %+v", got)
	}
	// Nor is an instance an edit preview leaves out.
	if got := launchHeld(c.st, c.node, nodeInstances(t, c.st, c.node), 0, yieldpolicy.Idle, req, true, "", ledgerView{excludeDeployment: batch.ID}); got != nil {
		t.Fatalf("a launch held by the deployment being edited = %+v", got)
	}
}

// Only an evaluation that asks (ExplainHolders) names the holders: the
// controller's plan of the same launch keeps the scheduler's own refusal and
// does not pay for the re-plan.
func TestOnlyAnEvaluationThatAsksNamesTheHolders(t *testing.T) {
	c := newYieldCards(t, 1)
	asr := c.deployment(t, "qwen3-asr", yieldpolicy.Idle)
	c.instance(t, asr, "asr-1", "[0]", 0)
	input := Input{
		Model: &store.Model{ID: 1, Name: "m", WeightBytes: 4 << 30}, Node: c.node, Engine: "vllm",
		Quick: deploy.LaunchConfig{GPUMemUtil: 0.6}, YieldPolicy: yieldpolicy.Never,
	}
	controller := input.Evaluate(c.st)
	if controller.Fits() || controller.Held != nil {
		t.Fatalf("controller plan = fits %v held %+v, want a refusal without holders", controller.Fits(), controller.Held)
	}
	if got := controller.Refusal(c.node, yieldpolicy.Policy{Yield: yieldpolicy.Never}); got.Code == scheduler.ReasonDoesNotWaitForYield {
		t.Fatalf("controller refusal = %+v", got)
	}
	input.ExplainHolders = true
	preview := input.Evaluate(c.st)
	if preview.Held == nil {
		t.Fatal("an evaluation that asks names no holder")
	}
	if got := preview.Refusal(c.node, yieldpolicy.Policy{Yield: yieldpolicy.Never}); got.Code != scheduler.ReasonDoesNotWaitForYield {
		t.Fatalf("evaluation refusal = %+v", got)
	}
}

// Cards are shared by every tenant, but a held refusal names only the
// holders of the launch's tenant: another tenant's are counted in
// other_tenants, never named (ADR 0099 decision 7). With every holder in the
// launch's tenant the params carry no other_tenants, as before tenants.
func TestAHeldRefusalNamesOnlyTheLaunchTenantsHolders(t *testing.T) {
	c := newYieldCards(t, 2)
	// The default tenant's deployment first: the fixture owns it by account
	// 1, which must not be the second tenant's account.
	mine := c.deployment(t, "mine-batch", yieldpolicy.Never)
	c.instance(t, mine, "mine-1", "[0]", 0)
	if err := c.st.DB().Create(&store.Tenant{ID: 2, Slug: "second", Name: "Second"}).Error; err != nil {
		t.Fatal(err)
	}
	carol, _, err := c.st.InTenant(2).CreateExternalUser("carol", "acme", "corp:9")
	if err != nil {
		t.Fatal(err)
	}
	theirs := &store.Deployment{TenantID: 2, OwnerAccountID: carol.ID, Name: "their-secret-batch", ModelID: 1, NodeID: c.node.ID, ServedName: "their-secret-batch", Engine: "vllm", State: "active", Replicas: 1}
	theirs.SetPolicy(yieldpolicy.Policy{Yield: yieldpolicy.Never})
	theirs, err = createDeployment(c.st, theirs)
	if err != nil {
		t.Fatal(err)
	}
	c.instance(t, theirs, "theirs-1", "[1]", 0)

	held := c.held(t, yieldpolicy.Idle, 2)
	if held == nil {
		t.Fatal("a two-card launch over two never holders is not held")
	}
	p, _ := yieldpolicy.Parse(yieldpolicy.Idle, yieldpolicy.Overrides{})
	for _, launch := range []store.TenantID{0, store.DefaultTenantID} {
		held.Tenant = launch
		got := jsonText(t, HeldRefusal(c.node, p, held).Params)
		if got != `{"blockers":[{"deployment":"mine-batch","policy":"never"}],"gpus":[0,1],"holders":[],"node":"cards-node","other_tenants":1}` {
			t.Fatalf("the default tenant's refusal = %s", got)
		}
	}
	held.Tenant = 2
	got := jsonText(t, HeldRefusal(c.node, p, held).Params)
	if got != `{"blockers":[{"deployment":"their-secret-batch","policy":"never"}],"gpus":[0,1],"holders":[],"node":"cards-node","other_tenants":1}` {
		t.Fatalf("tenant 2's refusal = %s", got)
	}
	// The planner carries the launch's tenant into the refusal.
	input := Input{
		Model: &store.Model{ID: 1, Name: "m", WeightBytes: 8 << 30}, Node: c.node, Engine: "vllm",
		Quick: deploy.LaunchConfig{GPUMemUtil: 0.6}, YieldPolicy: yieldpolicy.Idle, ExplainHolders: true, Tenant: 2,
		GPUIndexes: []int{0, 1},
	}
	preview := input.Evaluate(c.st)
	if preview.Held == nil || preview.Held.Tenant != 2 {
		t.Fatalf("the evaluation's held launch = %+v, want tenant 2's", preview.Held)
	}
	if text := jsonText(t, preview.Refusal(c.node, p).Params); strings.Contains(text, "mine-batch") || !strings.Contains(text, `"other_tenants":1`) {
		t.Fatalf("tenant 2's evaluation refusal = %s", text)
	}
}

// The controller's refusals follow the same rule (ADR 0099 decision 7): a
// launch waiting for holders to yield, or kept off sleepers' cards, names
// only the deployments and instances of its own tenant, and counts another
// tenant's deployments in other_tenants. With every holder in the launch's
// tenant the params carry no other_tenants, as before tenants.
func TestYieldAndReservedRefusalsNameOnlyTheLaunchTenantsDeployments(t *testing.T) {
	node := &store.Node{Name: "cards-node"}
	p, _ := yieldpolicy.Parse(yieldpolicy.Idle, yieldpolicy.Overrides{})
	anytime, _ := yieldpolicy.Parse(yieldpolicy.Anytime, yieldpolicy.Overrides{})
	yield := &LaunchYield{GPUIndexes: []int{0, 1}, Holders: []YieldHolder{
		{DeploymentID: 1, Deployment: "mine", Policy: anytime, Instance: "mine-1", Tenant: store.DefaultTenantID},
		{DeploymentID: 2, Deployment: "their-secret", Policy: anytime, Instance: "theirs-1", Tenant: 2},
		{DeploymentID: 2, Deployment: "their-secret", Policy: anytime, Instance: "theirs-2", Tenant: 2},
	}}
	for _, launch := range []store.TenantID{0, store.DefaultTenantID} {
		yield.Tenant = launch
		if got := jsonText(t, YieldRefusal(node, p, yield).Params); got != `{"holders":[{"at_once":true,"deployment":"mine"}],"instances":["mine-1"],"node":"cards-node","other_tenants":1}` {
			t.Fatalf("the default tenant's waiting_for_yield = %s", got)
		}
	}
	yield.Tenant = 2
	if got := jsonText(t, YieldRefusal(node, p, yield).Params); got != `{"holders":[{"at_once":true,"deployment":"their-secret"}],"instances":["theirs-1","theirs-2"],"node":"cards-node","other_tenants":1}` {
		t.Fatalf("tenant 2's waiting_for_yield = %s", got)
	}
	yield.Holders = yield.Holders[:1]
	yield.Tenant = store.DefaultTenantID
	if got := jsonText(t, YieldRefusal(node, p, yield).Params); strings.Contains(got, "other_tenants") {
		t.Fatalf("one tenant's waiting_for_yield = %s, want no other_tenants", got)
	}

	reserved := &LaunchReserved{GPUIndexes: []int{0}, Tenant: 2, Sleepers: []ReservedSleeper{
		{DeploymentID: 1, Deployment: "mine", Policy: p, Tenant: store.DefaultTenantID},
		{DeploymentID: 2, Deployment: "their-secret", Policy: p, Tenant: 2},
	}}
	if got := jsonText(t, ReservedRefusal(node, reserved).Params); got != `{"gpus":[0],"node":"cards-node","other_tenants":1,"sleepers":[{"deployment":"their-secret","policy":"idle"}]}` {
		t.Fatalf("tenant 2's reserved_for_sleepers = %s", got)
	}
	reserved.Tenant = 0
	reserved.Sleepers = reserved.Sleepers[:1]
	if got := jsonText(t, ReservedRefusal(node, reserved).Params); got != `{"gpus":[0],"node":"cards-node","sleepers":[{"deployment":"mine","policy":"idle"}]}` {
		t.Fatalf("one tenant's reserved_for_sleepers = %s", got)
	}

	// The controller plans a deployment's launch in the deployment's tenant.
	req, _, _, err := DeploymentLaunch(&store.Deployment{ID: 9, TenantID: 2, Engine: "vllm"}, nil, node, &store.Model{}, nil)
	if err != nil || req.Tenant != 2 {
		t.Fatalf("the controller's launch = tenant %d (%v), want the deployment's tenant 2", req.Tenant, err)
	}
}
