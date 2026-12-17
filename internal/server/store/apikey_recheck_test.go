package store

import (
	"database/sql/driver"
	"errors"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	"gpuworks.ai/gpuworks/internal/server/auth"
	"gpuworks.ai/gpuworks/internal/server/bus"
	"gpuworks.ai/gpuworks/internal/testenv/memdb"
)

// Two stores over one database stand for two members of a control plane
// cluster: B served a key while it led, then A revoked it, narrowed its scope
// or disabled its owner. B drops nothing when A commits, so B refuses or
// narrows the key once its cached row is apiKeyRecheckEvery old, without the
// slow check, and keeps serving a cached key while its database does not
// answer, for up to apiKeyUnconfirmedLimit. Before, B kept honouring the key as it was for apiKeyCacheTTL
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

	// A recheck that cannot read keeps serving the key it verified, while its
	// last successful read is under apiKeyUnconfirmedLimit old.
	armed, failed := failReadsOf(t, b, "api_keys", 0)
	now = now.Add(apiKeyRecheckEvery)
	armed.Store(true)
	id, err := b.ResolveAPIKey(scoped)
	armed.Store(false)
	if err != nil || !id.Allows(first) || failed.Load() == 0 {
		t.Fatalf("a recheck that could not read = %+v, %v (failed reads %d)", id, err, failed.Load())
	}
}

// Member B serves two keys while it cannot read the database (every re-read
// of api_keys fails the way a leader change does), and member A revokes one
// of them meanwhile. B keeps both while its last successful read is under
// apiKeyUnconfirmedLimit; from then on it refuses both as unavailable (the
// store's error, not ErrInvalidAPIKey: the key may be fine), without
// reading again before the next recheck. The first re-read that succeeds
// restores the kept key without the slow check and refuses the revoked one.
func TestAKeyThatCannotBeReReadIsRefusedAsUnavailablePastTheLimit(t *testing.T) {
	calls := countSlowChecks(t)
	dsn := memdb.DSN(t, "apikey-unconfirmed")
	a, err := Open(dsn, bus.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Close() })
	b, err := Open(dsn, bus.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = b.Close() })
	start := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	now := start
	b.apiKeys.now = func() time.Time { return now }
	kept, err := a.InTenant(DefaultTenantID).CreateAPIKey("kept", 0)
	if err != nil {
		t.Fatal(err)
	}
	revoked, err := a.InTenant(DefaultTenantID).CreateAPIKey("revoked", 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{kept, revoked} {
		if _, err := b.ResolveAPIKey(key); err != nil {
			t.Fatalf("member B verifies %s: %v", auth.PrefixOf(key), err)
		}
	}
	slow := calls.Load()

	armed, failed := failReadsOf(t, b, "api_keys", 0)
	armed.Store(true)
	if err := a.InTenant(DefaultTenantID).RevokeAPIKey(auth.PrefixOf(revoked)); err != nil {
		t.Fatal(err)
	}
	for elapsed := apiKeyRecheckEvery; elapsed < apiKeyUnconfirmedLimit; elapsed += apiKeyRecheckEvery {
		now = start.Add(elapsed)
		for _, key := range []string{kept, revoked} {
			if _, err := b.ResolveAPIKey(key); err != nil {
				t.Fatalf("%s at %s without a successful read = %v, want kept", auth.PrefixOf(key), elapsed, err)
			}
		}
	}
	if failed.Load() == 0 {
		t.Fatal("no api_keys read was failed; the fixture does not reach the re-read")
	}

	now = start.Add(apiKeyUnconfirmedLimit)
	for _, key := range []string{kept, revoked} {
		id, err := b.ResolveAPIKey(key)
		if !errors.Is(err, errAPIKeyUnconfirmed) || !errors.Is(err, driver.ErrBadConn) || errors.Is(err, ErrInvalidAPIKey) {
			t.Fatalf("%s unconfirmed for the limit = %v; want the read's error with errAPIKeyUnconfirmed, not ErrInvalidAPIKey", auth.PrefixOf(key), err)
		}
		if !reflect.DeepEqual(id, APIKeyIdentity{}) {
			t.Fatalf("a refused key named an identity: %+v", id)
		}
	}
	reads := failed.Load()
	now = now.Add(apiKeyRecheckEvery - time.Second)
	if b.VerifyAPIKey(kept) {
		t.Fatal("VerifyAPIKey accepted a key unconfirmed past the limit")
	}
	if _, err := b.ResolveAPIKey(kept); !errors.Is(err, errAPIKeyUnconfirmed) || errors.Is(err, ErrInvalidAPIKey) {
		t.Fatalf("unconfirmed key before the next recheck = %v, want errAPIKeyUnconfirmed", err)
	}
	if got := failed.Load(); got != reads {
		t.Fatalf("%d reads before the next recheck, want none: a refused key waits for its recheck", got-reads)
	}

	armed.Store(false)
	now = now.Add(time.Second)
	if _, err := b.ResolveAPIKey(kept); err != nil {
		t.Fatalf("kept key after a re-read succeeded = %v", err)
	}
	if _, err := b.ResolveAPIKey(revoked); !errors.Is(err, ErrInvalidAPIKey) {
		t.Fatalf("revoked key after a re-read succeeded = %v, want ErrInvalidAPIKey", err)
	}
	if got := calls.Load() - slow; got != 0 {
		t.Fatalf("%d slow checks to restore the kept key, want none", got)
	}
	// Restored: served again between rechecks.
	now = now.Add(time.Second)
	if _, err := b.ResolveAPIKey(kept); err != nil {
		t.Fatalf("restored key between rechecks = %v", err)
	}
}

// holdReadsOf holds every read of table until release is closed while armed,
// and counts them; the reads then succeed.
func holdReadsOf(t *testing.T, st *Store, table string) (armed *atomic.Bool, release chan struct{}, held *atomic.Int64) {
	t.Helper()
	armed, release, held = new(atomic.Bool), make(chan struct{}), new(atomic.Int64)
	name := "test:hold_reads_of_" + table
	err := st.db.Callback().Query().Before("gorm:query").Register(name, func(tx *gorm.DB) {
		if tx.Statement.Table != table || !armed.Load() {
			return
		}
		held.Add(1)
		<-release
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.db.Callback().Query().Remove(name) })
	return armed, release, held
}

// A key idle for longer than apiKeyUnconfirmedLimit is not refused while its
// re-read is in progress: the burst that wakes it waits for the one read and
// takes its answer, which is the key when the read succeeds and the store's
// error when it fails.
func TestAnUnconfirmedKeyWaitsForTheReReadInProgress(t *testing.T) {
	st := openAPIKeyStore(t)
	start := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	var now atomic.Pointer[time.Time]
	now.Store(&start)
	st.apiKeys.now = func() time.Time { return *now.Load() }
	key, err := st.InTenant(DefaultTenantID).CreateAPIKey("idle", 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.ResolveAPIKey(key); err != nil {
		t.Fatal(err)
	}
	const callers = 8
	burst := func(t *testing.T, started func() bool, release func()) []error {
		t.Helper()
		errs := make(chan error, callers)
		resolve := func() {
			_, err := st.ResolveAPIKey(key)
			errs <- err
		}
		go resolve()
		for deadline := time.Now().Add(10 * time.Second); !started(); {
			if time.Now().After(deadline) {
				t.Fatal("the re-read did not start")
			}
			time.Sleep(time.Millisecond)
		}
		for range callers - 1 {
			go resolve()
		}
		select {
		case err := <-errs:
			t.Fatalf("a caller answered (%v) while the re-read was in progress", err)
		case <-time.After(200 * time.Millisecond):
		}
		release()
		var got []error
		for range callers {
			got = append(got, <-errs)
		}
		return got
	}

	idle := start.Add(apiKeyUnconfirmedLimit + 10*time.Second)
	now.Store(&idle)
	armed, gate, held := holdReadsOf(t, st, "api_keys")
	armed.Store(true)
	for _, err := range burst(t, func() bool { return held.Load() > 0 }, func() { close(gate) }) {
		if err != nil {
			t.Fatalf("a caller of a key whose re-read succeeded = %v", err)
		}
	}
	armed.Store(false)
	if n := held.Load(); n != 1 {
		t.Fatalf("%d re-reads for %d callers, want one", n, callers)
	}

	idle = idle.Add(apiKeyUnconfirmedLimit + 10*time.Second)
	now.Store(&idle)
	failing, failed := failReadsOf(t, st, "api_keys", time.Second)
	failing.Store(true)
	read := 0
	for _, err := range burst(t, func() bool { return failed.Load() > 0 }, func() {}) {
		if !errors.Is(err, errAPIKeyUnconfirmed) || errors.Is(err, ErrInvalidAPIKey) {
			t.Fatalf("a caller of a key whose re-read failed = %v, want errAPIKeyUnconfirmed", err)
		}
		if errors.Is(err, driver.ErrBadConn) {
			read++
		}
	}
	// The re-read's own error reaches its caller and those that waited for
	// it; a caller the scheduler held back past it is refused without one.
	if read == 0 {
		t.Fatal("no caller got the failed re-read's error")
	}
	if n := failed.Load(); n != 1 {
		t.Fatalf("%d failed re-reads for %d callers, want one", n, callers)
	}
}
