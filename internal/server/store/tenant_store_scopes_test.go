package store

import (
	"slices"
	"testing"
)

// Run with the tag that compiles the dynamic check in, as make test does:
//
//	CGO_ENABLED=0 go test -tags tenantguard -run 'TestTenantScopes' ./internal/server/store/

// A tenant's scope of the independent stores (ADR 0099 decision 5) holds
// its deployments, a deleted one included, and its keys, a revoked one
// included, and none of another tenant's; only the default tenant takes
// keyless requests.
func TestTenantScopesHoldOnlyTheTenantsDeploymentsAndKeys(t *testing.T) {
	st, first, second, mine, theirs := twoTenantDeployments(t)
	gone, err := first.CreateDeploymentWithRequirements(&Deployment{Name: "gone", ServedName: "gone", OwnerAccountID: mine.OwnerAccountID}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.DeleteDeployment(gone.ID); err != nil {
		t.Fatal(err)
	}
	mineKey, err := first.CreateAPIKey("mine", mine.OwnerAccountID)
	if err != nil {
		t.Fatal(err)
	}
	theirKey, err := second.CreateAPIKey("theirs", theirs.OwnerAccountID)
	if err != nil {
		t.Fatal(err)
	}
	keyID := func(key string) uint {
		identity, err := st.ResolveAPIKey(key)
		if err != nil {
			t.Fatal(err)
		}
		return identity.KeyID
	}
	// A revoked key stays in its tenant's scope: the stores keep its
	// history.
	revokedKey, err := first.CreateAPIKey("revoked", mine.OwnerAccountID)
	if err != nil {
		t.Fatal(err)
	}
	revokedID := keyID(revokedKey)
	keys, err := first.ListAPIKeys()
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range keys {
		if k.ID == revokedID {
			if err := first.RevokeAPIKey(k.Prefix); err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, err := st.ResolveAPIKey(revokedKey); err == nil {
		t.Fatal("the revoked key still resolves")
	}
	for _, c := range []struct {
		h                  *TenantStore
		own, other         []uint
		ownKeys, otherKeys []uint
		keyless            bool
	}{
		{first, []uint{mine.ID, gone.ID}, []uint{theirs.ID}, []uint{keyID(mineKey), revokedID}, []uint{keyID(theirKey)}, true},
		{second, []uint{theirs.ID}, []uint{mine.ID, gone.ID}, []uint{keyID(theirKey)}, []uint{keyID(mineKey), revokedID}, false},
	} {
		deployments, err := c.h.DeploymentScope()
		if err != nil {
			t.Fatal(err)
		}
		for _, id := range c.own {
			if !slices.Contains(deployments.IDs(), id) {
				t.Fatalf("tenant %d's scope %v lacks its deployment %d", c.h.Tenant(), deployments.IDs(), id)
			}
		}
		for _, id := range c.other {
			if slices.Contains(deployments.IDs(), id) {
				t.Fatalf("tenant %d's scope %v holds the other tenant's deployment %d", c.h.Tenant(), deployments.IDs(), id)
			}
		}
		keys, err := c.h.KeyScope()
		if err != nil {
			t.Fatal(err)
		}
		for _, id := range c.ownKeys {
			if !slices.Contains(keys.IDs(), id) {
				t.Fatalf("tenant %d's keys %v lack its key %d", c.h.Tenant(), keys.IDs(), id)
			}
		}
		for _, id := range c.otherKeys {
			if slices.Contains(keys.IDs(), id) {
				t.Fatalf("tenant %d's keys %v hold the other tenant's key %d", c.h.Tenant(), keys.IDs(), id)
			}
		}
		if keys.Keyless() != c.keyless {
			t.Fatalf("tenant %d's keys keyless = %v", c.h.Tenant(), keys.Keyless())
		}
	}
}
