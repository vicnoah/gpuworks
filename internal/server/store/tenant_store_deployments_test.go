package store

import (
	"errors"
	"strings"
	"testing"

	"gorm.io/gorm"

	"gpuworks.ai/gpuworks/internal/server/nodelabel"
)

// Run with the tag that compiles the dynamic check in, as make test does:
//
//	CGO_ENABLED=0 go test -tags tenantguard -run 'TestTenantHandle|TestServedName|TestDeploymentEvents' ./internal/server/store/

// twoTenantDeployments is a store with a deployment and an instance in the
// default tenant and in tenant 2, both serving "chat", each with an event.
func twoTenantDeployments(t *testing.T) (st *Store, first, second *TenantStore, mine, theirs *Deployment) {
	t.Helper()
	st = newTestStore(t)
	first = st.InTenant(DefaultTenantID)
	second = secondTenant(t, st)
	dora, _, err := first.CreateExternalUser("dora", "acme", "corp:1")
	if err != nil {
		t.Fatal(err)
	}
	carol, _, err := second.CreateExternalUser("carol", "acme", "corp:9")
	if err != nil {
		t.Fatal(err)
	}
	if mine, err = first.CreateDeploymentWithRequirements(&Deployment{Name: "chat", ServedName: "chat", OwnerAccountID: dora.ID}, nodelabel.Requirements{"zone": {"a"}}); err != nil {
		t.Fatal(err)
	}
	if theirs, err = second.CreateDeploymentWithRequirements(&Deployment{Name: "chat", ServedName: "chat", OwnerAccountID: carol.ID}, nil); err != nil {
		t.Fatalf("the same served name in tenant 2: %v", err)
	}
	for _, inst := range []*Instance{{UUID: "mine-1", DeploymentID: mine.ID}, {UUID: "theirs-1", DeploymentID: theirs.ID}} {
		if _, err := st.CreateInstance(inst); err != nil {
			t.Fatal(err)
		}
	}
	return st, first, second, mine, theirs
}

// A tenant handle lists and reaches only its tenant's deployments and
// instances: another tenant's read by id or uuid read as missing.
func TestTenantHandleListsAndReachesOnlyItsTenantsDeploymentsAndInstances(t *testing.T) {
	_, first, second, mine, theirs := twoTenantDeployments(t)
	if mine.TenantID != DefaultTenantID || theirs.TenantID != 2 {
		t.Fatalf("deployments' tenants = %d, %d; want 1 and 2", mine.TenantID, theirs.TenantID)
	}
	for _, c := range []struct {
		h    *TenantStore
		own  *Deployment
		uuid string
	}{{first, mine, "mine-1"}, {second, theirs, "theirs-1"}} {
		deps, err := c.h.ListDeployments()
		if err != nil || len(deps) != 1 || deps[0].ID != c.own.ID {
			t.Fatalf("tenant %d lists %+v (%v), want its deployment %d only", c.h.Tenant(), deps, err, c.own.ID)
		}
		insts, err := c.h.ListInstances()
		if err != nil || len(insts) != 1 || insts[0].UUID != c.uuid || insts[0].TenantID != c.h.Tenant() {
			t.Fatalf("tenant %d lists instances %+v (%v), want %s in its tenant", c.h.Tenant(), insts, err, c.uuid)
		}
	}
	if _, err := first.Deployment(theirs.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("the default tenant reading tenant 2's deployment = %v, want ErrNotFound", err)
	}
	if _, err := second.Deployment(mine.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("tenant 2 reading the default tenant's deployment = %v, want ErrNotFound", err)
	}
	if _, err := first.InstanceByUUID("theirs-1"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("the default tenant reading tenant 2's instance = %v, want ErrNotFound", err)
	}
	if insts, err := first.InstancesForDeployment(theirs.ID); err != nil || len(insts) != 0 {
		t.Fatalf("the default tenant's instances of tenant 2's deployment = %+v (%v), want none", insts, err)
	}
	if insts, err := first.InstancesForDeployments([]uint{mine.ID, theirs.ID}); err != nil || len(insts) != 1 || insts[0].UUID != "mine-1" {
		t.Fatalf("the default tenant's instances of both deployments = %+v (%v), want mine-1 only", insts, err)
	}
	if got, err := second.Deployment(theirs.ID); err != nil || got.Name != "chat" {
		t.Fatalf("tenant 2 reading its own deployment = %+v, %v", got, err)
	}
}

// A served name is free per tenant (ADR 0099 decision 3): a second
// deployment in the same tenant is refused, and the refusal names that
// tenant's holder, never another tenant's.
func TestServedNameIsFreePerTenantAndTheRefusalNamesOnlyTheTenantsHolder(t *testing.T) {
	_, first, second, mine, theirs := twoTenantDeployments(t)
	for _, c := range []struct {
		h      *TenantStore
		holder *Deployment
	}{{first, mine}, {second, theirs}} {
		_, err := c.h.CreateDeploymentWithRequirements(&Deployment{Name: "again", ServedName: "chat", OwnerAccountID: c.holder.OwnerAccountID}, nil)
		var inUse *ServedNameInUseError
		if !errors.As(err, &inUse) || inUse.HolderID != c.holder.ID {
			t.Fatalf("tenant %d: a second chat = %v, want SERVED_NAME_IN_USE naming its own deployment %d", c.h.Tenant(), err, c.holder.ID)
		}
	}
	// A third tenant has no chat yet: the other two do not hold it there.
	if err := first.s.DB().Create(&Tenant{ID: 3, Slug: "third", Name: "Third"}).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := first.s.InTenant(3).CreateDeploymentWithRequirements(&Deployment{Name: "chat", ServedName: "chat", OwnerAccountID: 99}, nil); err != nil {
		t.Fatalf("chat in a tenant that has none: %v", err)
	}
}

// A deployment's events take its tenant (ADR 0099 decision 2): its
// timeline reads in its tenant, also after the deployment is deleted
// (through its deleted_deployments row), and another tenant reads none of
// it, by deployment or by instance.
func TestDeploymentEventsStayInTheirTenantAfterTheDeploymentIsDeleted(t *testing.T) {
	st, first, second, mine, theirs := twoTenantDeployments(t)
	st.AddDeploymentEventCode(theirs.TenantID, theirs.ID, EventKindSchedule, EventDeploymentUnschedulable, map[string]any{"reason": "no_gpu"})
	if evs, err := second.DeploymentTimeline(theirs.ID, 0, 0); err != nil || len(evs) < 2 {
		t.Fatalf("tenant 2's timeline of its deployment = %d events (%v), want its create and schedule events", len(evs), err)
	}
	if evs, err := first.DeploymentTimeline(theirs.ID, 0, 0); err != nil || len(evs) != 0 {
		t.Fatalf("the default tenant's timeline of tenant 2's deployment = %+v (%v), want none", evs, err)
	}
	if evs, err := first.InstanceTimeline("theirs-1", 0, 0); err != nil || len(evs) != 0 {
		t.Fatalf("the default tenant's timeline of tenant 2's instance = %+v (%v), want none", evs, err)
	}
	if evs, err := first.InstanceTimeline("mine-1", 0, 0); err != nil || len(evs) == 0 {
		t.Fatalf("the default tenant's timeline of its instance = %+v (%v)", evs, err)
	}

	if err := st.DeleteDeployment(theirs.ID); err != nil {
		t.Fatal(err)
	}
	var gone DeletedDeployment
	if err := st.DB().First(&gone, theirs.ID).Error; err != nil || gone.TenantID != 2 {
		t.Fatalf("tenant 2's deleted deployment = %+v (%v), want it in tenant 2", gone, err)
	}
	if evs, err := second.InstanceTimeline("theirs-1", 0, 0); err != nil || len(evs) == 0 {
		t.Fatalf("tenant 2's timeline of its deleted instance = %+v (%v), want its events", evs, err)
	}
	if evs, err := second.DeploymentTimeline(theirs.ID, 0, 0); err != nil || len(evs) < 2 {
		t.Fatalf("tenant 2's timeline of its deleted deployment = %d (%v)", len(evs), err)
	}
	if evs, err := first.DeploymentTimeline(theirs.ID, 0, 0); err != nil || len(evs) != 0 {
		t.Fatalf("the default tenant's timeline of tenant 2's deleted deployment = %+v (%v), want none", evs, err)
	}
	if deps, err := first.ListDeployments(); err != nil || len(deps) != 1 || deps[0].ID != mine.ID {
		t.Fatalf("the default tenant's deployments after tenant 2's deletion = %+v (%v)", deps, err)
	}
}

// A platform flow writes a deployment's rows in the deployment's tenant: an
// instance created by the scheduler copies it, and so do its node
// requirements, schedules and events, whoever creates them.
func TestPlatformWritesUnderADeploymentLandInItsTenant(t *testing.T) {
	st, _, second, _, theirs := twoTenantDeployments(t)
	inst, err := second.InstanceByUUID("theirs-1")
	if err != nil || inst.TenantID != 2 {
		t.Fatalf("an instance the platform created for tenant 2's deployment = %+v (%v), want it in tenant 2", inst, err)
	}
	if err := st.SetDeploymentRequirements(theirs.ID, nodelabel.Requirements{"zone": {"b"}}, PlacementSpread); err != nil {
		t.Fatalf("replacing tenant 2's requirements: %v", err)
	}
	if reqs, err := st.DeploymentRequirements(theirs.ID); err != nil || len(reqs["zone"]) != 1 || reqs["zone"][0] != "b" {
		t.Fatalf("tenant 2's requirements = %v (%v)", reqs, err)
	}
	sc := &LifecycleSchedule{DeploymentID: theirs.ID, Action: "sleep", Weekdays: 1, Minute: 60, Enabled: true}
	if err := st.CreateLifecycleSchedule(sc); err != nil {
		t.Fatalf("a schedule for tenant 2's deployment: %v", err)
	}
	if got, err := second.LifecycleSchedules(theirs.ID); err != nil || len(got) != 1 {
		t.Fatalf("tenant 2's schedules = %+v (%v)", got, err)
	}
	if err := st.CreateLifecycleSchedule(&LifecycleSchedule{DeploymentID: 999, Action: "sleep", Weekdays: 1}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a schedule for no deployment = %v, want ErrNotFound", err)
	}
}

// A tenant handle reads the node requirements and the schedule of its own
// deployments only: another tenant's deployment has none of either, and one
// order of its schedule reads as missing. Each read searches the child
// table's index by the deployment, with no sort.
func TestTenantHandleReadsRequirementsAndSchedulesOnlyOfItsDeployments(t *testing.T) {
	st, first, second, mine, theirs := twoTenantDeployments(t)
	if err := st.SetDeploymentRequirements(theirs.ID, nodelabel.Requirements{"zone": {"b", "c"}}, PlacementSpread); err != nil {
		t.Fatal(err)
	}
	sc := &LifecycleSchedule{DeploymentID: theirs.ID, Action: "sleep", Weekdays: 1, Minute: 60, Enabled: true}
	if err := st.CreateLifecycleSchedule(sc); err != nil {
		t.Fatal(err)
	}
	if reqs, err := second.DeploymentRequirements(theirs.ID); err != nil || len(reqs) != 1 || len(reqs["zone"]) != 2 || reqs["zone"][0] != "b" || reqs["zone"][1] != "c" {
		t.Fatalf("tenant 2's requirements = %v (%v), want zone b and c", reqs, err)
	}
	if reqs, err := first.DeploymentRequirements(mine.ID); err != nil || len(reqs) != 1 || reqs["zone"][0] != "a" {
		t.Fatalf("the default tenant's requirements = %v (%v), want zone a", reqs, err)
	}
	if reqs, err := first.DeploymentRequirements(theirs.ID); err != nil || reqs != nil {
		t.Fatalf("the default tenant reads tenant 2's requirements: %v (%v)", reqs, err)
	}
	if got, err := second.LifecycleSchedules(theirs.ID); err != nil || len(got) != 1 || got[0].ID != sc.ID {
		t.Fatalf("tenant 2's schedule = %+v (%v), want order %d", got, err, sc.ID)
	}
	if got, err := second.LifecycleSchedule(theirs.ID, sc.ID); err != nil || got.ID != sc.ID {
		t.Fatalf("tenant 2's order = %+v (%v)", got, err)
	}
	if got, err := first.LifecycleSchedules(theirs.ID); err != nil || len(got) != 0 {
		t.Fatalf("the default tenant reads tenant 2's schedule: %+v (%v)", got, err)
	}
	if got, err := first.LifecycleSchedule(theirs.ID, sc.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("the default tenant reads tenant 2's order: %+v (%v), want ErrNotFound", got, err)
	}
	if got, err := second.LifecycleSchedule(theirs.ID, sc.ID+1); !errors.Is(err, ErrNotFound) {
		t.Fatalf("an order that does not exist = %+v (%v), want ErrNotFound", got, err)
	}

	// The plans are read on the cross-tenant handle: the dynamic check reads
	// the parent rows, which a dry run cannot.
	for name, q := range map[string]struct {
		db   *gorm.DB
		dest any
	}{
		"requirements": {requirementsOf(acrossTenants(st.DB()).db, mine.ID).Order("key, value"), &[]DeploymentNodeRequirement{}},
		"schedule":     {schedulesOf(acrossTenants(st.DB()).db, mine.ID).Order("id"), &[]LifecycleSchedule{}},
	} {
		stmt := q.db.Session(&gorm.Session{DryRun: true}).Find(q.dest).Statement
		plan := queryPlan(t, st.DB(), stmt.SQL.String(), stmt.Vars)
		if strings.Contains(plan, "TEMP B-TREE") || strings.Contains(plan, "SCAN ") {
			t.Errorf("the %s read scans or sorts: %s", name, plan)
		}
	}
}
