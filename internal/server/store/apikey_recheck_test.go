package store

import (
	"errors"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/server/auth"
	"gpuworks.ai/gpuworks/internal/server/bus"
	"gpuworks.ai/gpuworks/internal/testenv/memdb"
)

// Two stores over one database stand for two members of a control plane
// cluster: B served a key while it led, then A revoked it, narrowed its scope
// or disabled its owner. B drops nothing when A commits, so B refuses or
// narrows the key once its cached row is apiKeyRecheckEvery old, without the
// slow check, and keeps serving a cached key while its database does not
// answer. Before, B kept honouring the key as it was for apiKeyCacheTTL
// (5 minutes) after the change.
func TestAKeyChangedThroughAnotherMemberIsFollowedWithinTheRecheck(t *testing.T) {
	calls := countSlowChecks(t)
	dsn := memdb.DSN(t, "apikey-recheck")
	a, err := Open(dsn, bus.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Close() })
	if _, _, _, err := a.EnsureAdmin("admin", "gpuworks-test-password-2026"); err != nil {
		t.Fatal(err)
	}
	b, err := Open(dsn, bus.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = b.Close() })
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	b.apiKeys.now = func() time.Time { return now }

	owner := insertUser(t, a, "erin", "user", false)
	first := scopeTestDeployment(t, a, "first")
	second := scopeTestDeployment(t, a, "second")
	revoked, err := a.InTenant(DefaultTenantID).CreateAPIKey("revoked", 0)
	if err != nil {
		t.Fatal(err)
	}
	scoped, err := a.InTenant(DefaultTenantID).CreateScopedAPIKey("scoped", 0, APIKeyScope{Restricted: true, DeploymentIDs: []uint{first, second}})
	if err != nil {
		t.Fatal(err)
	}
	owned, err := a.InTenant(DefaultTenantID).CreateAPIKey("owned", owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{revoked, scoped, owned} {
		if _, err := b.ResolveAPIKey(key); err != nil {
			t.Fatalf("member B verifies %s: %v", auth.PrefixOf(key), err)
		}
	}
	slow := calls.Load()

	if err := a.InTenant(DefaultTenantID).RevokeAPIKey(auth.PrefixOf(revoked)); err != nil {
		t.Fatal(err)
	}
	if err := a.InTenant(DefaultTenantID).SetAPIKeyScope(auth.PrefixOf(scoped), APIKeyScope{Restricted: true, DeploymentIDs: []uint{first}}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.DisableUser(owner.ID); err != nil {
		t.Fatal(err)
	}
	// Inside the recheck interval B still serves what it verified.
	now = now.Add(apiKeyRecheckEvery - time.Second)
	if _, err := b.ResolveAPIKey(revoked); err != nil {
		t.Fatalf("inside the recheck interval the revoked key = %v", err)
	}
	now = now.Add(2 * time.Second)
	if _, err := b.ResolveAPIKey(revoked); !errors.Is(err, ErrInvalidAPIKey) {
		t.Errorf("revoked key past the recheck = %v, want ErrInvalidAPIKey", err)
	}
	if id, err := b.ResolveAPIKey(scoped); err != nil || !id.Allows(first) || id.Allows(second) {
		t.Errorf("narrowed key past the recheck = %+v, %v; want only the first deployment", id, err)
	}
	if _, err := b.ResolveAPIKey(owned); !errors.Is(err, ErrUserDisabled) {
		t.Errorf("disabled owner's key past the recheck = %v, want ErrUserDisabled", err)
	}
	// A refused key stays refused; the slow check ran only for the keys the
	// recheck dropped, never for one it kept.
	if _, err := b.ResolveAPIKey(revoked); !errors.Is(err, ErrInvalidAPIKey) {
		t.Errorf("revoked key on the next request = %v", err)
	}
	if got := calls.Load() - slow; got > 2 {
		t.Errorf("%d slow checks after the recheck, want at most one per dropped key", got)
	}

	// A recheck that cannot read keeps serving the key it verified.
	armed, failed := failReadsOf(t, b, "api_keys", 0)
	now = now.Add(apiKeyRecheckEvery)
	armed.Store(true)
	id, err := b.ResolveAPIKey(scoped)
	armed.Store(false)
	if err != nil || !id.Allows(first) || failed.Load() == 0 {
		t.Fatalf("a recheck that could not read = %+v, %v (failed reads %d)", id, err, failed.Load())
	}
}
