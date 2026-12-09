package store

import (
	"errors"
	"strings"
	"sync"
	"testing"
)

// A capped handle refuses the deployment past the cap with the figures,
// counts stopped deployments and not those being deleted, never counts
// another tenant's, and lets an uncapped handle of the same tenant insert.
//
//	CGO_ENABLED=0 go test -tags tenantguard -run 'TestADeploymentCap|TestConcurrentCreates|TestDeploymentCounts' ./internal/server/store/
func TestADeploymentCapCountsTheTenantsDeploymentsInTheInsert(t *testing.T) {
	st := newTestStore(t)
	first, second := st.InTenant(DefaultTenantID), secondTenant(t, st)
	dora, carol := capOwners(t, first, second)
	for _, name := range []string{"other-a", "other-b", "other-c"} {
		if _, err := second.CreateDeploymentWithRequirements(&Deployment{Name: name, OwnerAccountID: carol}, nil); err != nil {
			t.Fatal(err)
		}
	}
	capped := first.WithDeploymentCap(2)
	a, err := capped.CreateDeploymentWithRequirements(&Deployment{Name: "a", OwnerAccountID: dora}, nil)
	if err != nil {
		t.Fatalf("the first under a cap of 2 (tenant 2 holds 3): %v", err)
	}
	b, err := capped.CreateDeploymentWithRequirements(&Deployment{Name: "b", OwnerAccountID: dora}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetDeploymentState(b.ID, DeployStopped); err != nil {
		t.Fatal(err)
	}
	_, err = capped.CreateDeploymentFromTemplate(&Deployment{Name: "c", OwnerAccountID: dora}, nil, 0, "", "")
	var capErr *DeploymentCapError
	if !errors.As(err, &capErr) || *capErr != (DeploymentCapError{Max: 2, Held: 2}) {
		t.Fatalf("the third (one of two stopped) = %v, want the cap refused with 2 held", err)
	}
	if deps, _ := first.ListDeployments(); len(deps) != 2 {
		t.Fatalf("a refused insert wrote a row: %d deployments", len(deps))
	}
	if err := st.SetDeploymentState(a.ID, DeployDeleting); err != nil {
		t.Fatal(err)
	}
	if _, err := capped.CreateDeploymentWithRequirements(&Deployment{Name: "c", OwnerAccountID: dora}, nil); err != nil {
		t.Fatalf("after one is being deleted: %v", err)
	}
	if _, err := first.CreateDeploymentWithRequirements(&Deployment{Name: "d", OwnerAccountID: dora}, nil); err != nil {
		t.Fatalf("the handle without a cap: %v", err)
	}
	if _, err := first.WithDeploymentCap(0).CreateDeploymentWithRequirements(&Deployment{Name: "e", OwnerAccountID: dora}, nil); !errors.As(err, &capErr) || capErr.Max != 0 || capErr.Held != 3 {
		t.Fatalf("a cap of 0 = %v", err)
	}
}

// Concurrent creates under one cap never pass it together: the count is
// made in the inserting transaction.
func TestConcurrentCreatesNeverPassTheCapTogether(t *testing.T) {
	st := newTestStore(t)
	first := st.InTenant(DefaultTenantID)
	dora, _, err := first.CreateExternalUser("dora", "acme", "corp:1")
	if err != nil {
		t.Fatal(err)
	}
	capped := first.WithDeploymentCap(3)
	var (
		wg       sync.WaitGroup
		mu       sync.Mutex
		ok, capd int
		others   []error
	)
	for i := range 12 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := capped.CreateDeploymentWithRequirements(&Deployment{Name: "d" + string(rune('a'+i)), OwnerAccountID: dora.ID}, nil)
			mu.Lock()
			defer mu.Unlock()
			var capErr *DeploymentCapError
			switch {
			case err == nil:
				ok++
			case errors.As(err, &capErr):
				capd++
			default:
				others = append(others, err)
			}
		}()
	}
	wg.Wait()
	if ok != 3 || capd != 9 || len(others) != 0 {
		t.Fatalf("created %d, refused by the cap %d, other errors %v; want 3 and 9", ok, capd, others)
	}
}

// The usage read counts every tenant's deployments not being deleted in one
// grouped read over the tenant index, with no sort of its own.
func TestDeploymentCountsAcrossTenants(t *testing.T) {
	st := newTestStore(t)
	first, second := st.InTenant(DefaultTenantID), secondTenant(t, st)
	dora, carol := capOwners(t, first, second)
	if got, err := st.DeploymentCountsAcrossTenants(); err != nil || len(got) != 0 {
		t.Fatalf("no deployments = %v, %v", got, err)
	}
	var gone *Deployment
	for i, h := range []*TenantStore{first, first, first, second} {
		owner := dora
		if h == second {
			owner = carol
		}
		d, err := h.CreateDeploymentWithRequirements(&Deployment{Name: "d" + string(rune('a'+i)), OwnerAccountID: owner}, nil)
		if err != nil {
			t.Fatal(err)
		}
		gone = d
	}
	if err := st.SetDeploymentState(gone.ID, DeployDeleting); err != nil {
		t.Fatal(err)
	}
	got, err := st.DeploymentCountsAcrossTenants()
	if err != nil || len(got) != 1 || got[DefaultTenantID] != 3 {
		t.Fatalf("counts = %v, %v; want 3 in the default tenant and tenant 2's one being deleted absent", got, err)
	}
	plan := explainPlan(t, st, "SELECT tenant_id, COUNT(*) AS n FROM deployments WHERE desired_state <> 'deleting' GROUP BY tenant_id")
	if !strings.Contains(plan, "idx_deployments_tenant") || strings.Contains(plan, "TEMP B-TREE") {
		t.Fatalf("plan = %s; want the tenant index and no sort", plan)
	}
}

// capOwners are an account of each tenant, the owners its deployments are
// made for (ADR 0099 decision 3).
func capOwners(t *testing.T, first, second *TenantStore) (dora, carol uint) {
	t.Helper()
	d, _, err := first.CreateExternalUser("dora", "acme", "corp:1")
	if err != nil {
		t.Fatal(err)
	}
	c, _, err := second.CreateExternalUser("carol", "acme", "corp:9")
	if err != nil {
		t.Fatal(err)
	}
	return d.ID, c.ID
}
