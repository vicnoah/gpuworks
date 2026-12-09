package store

import (
	"database/sql/driver"
	"errors"
	"fmt"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	"gpuworks.ai/gpuworks/internal/server/auth"
)

// failReadsOf makes every query of table fail the way a replicated read does
// while the database changes leader: go-dqlite reports not-leader and
// leadership-lost as driver.ErrBadConn. hold keeps each failing read open for
// that long first, so concurrent callers overlap. It returns the switch that
// arms the failure and a count of the reads it failed.
func failReadsOf(t *testing.T, st *Store, table string, hold time.Duration) (*atomic.Bool, *atomic.Int64) {
	t.Helper()
	var armed atomic.Bool
	var failed atomic.Int64
	name := "test:fail_reads_of_" + table
	err := st.db.Callback().Query().Before("gorm:query").Register(name, func(tx *gorm.DB) {
		if tx.Statement.Table != table || !armed.Load() {
			return
		}
		failed.Add(1)
		time.Sleep(hold)
		tx.AddError(fmt.Errorf("injected leader change: %w", driver.ErrBadConn))
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.db.Callback().Query().Remove(name) })
	return &armed, &failed
}

// openAPIKeyOwnerStore is openAPIKeyStore with the administrator whose row
// insertUser copies.
func openAPIKeyOwnerStore(t *testing.T) *Store {
	t.Helper()
	st := openAPIKeyStore(t)
	if _, _, _, err := st.EnsureAdmin("admin", "gpuworks-test-password-2026"); err != nil {
		t.Fatal(err)
	}
	return st
}

// A refused credential, and only that, is ErrInvalidAPIKey: an unknown
// prefix, a revoked key, a secret that does not match and a disabled owner.
func TestResolveAPIKeyRefusedCredentialsAreErrInvalidAPIKey(t *testing.T) {
	st := openAPIKeyOwnerStore(t)
	owner := insertUser(t, st, "dora", "user", false)
	key, err := st.InTenant(DefaultTenantID).CreateAPIKey("dora-key", owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	revoked, err := st.InTenant(DefaultTenantID).CreateAPIKey("revoked", 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.InTenant(DefaultTenantID).RevokeAPIKey(auth.PrefixOf(revoked)); err != nil {
		t.Fatal(err)
	}
	for name, presented := range map[string]string{
		"unknown prefix": "gpw_unknownprefix_secret",
		"revoked key":    revoked,
		"wrong secret":   key + "x",
	} {
		if id, err := st.ResolveAPIKey(presented); !errors.Is(err, ErrInvalidAPIKey) || !reflect.DeepEqual(id, APIKeyIdentity{}) {
			t.Errorf("%s = %+v, %v; want ErrInvalidAPIKey", name, id, err)
		}
	}
	if _, err := st.ResolveAPIKey(key); err != nil {
		t.Fatalf("valid key before the disable: %v", err)
	}
	if _, err := st.DisableUser(owner.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.ResolveAPIKey(key); !errors.Is(err, ErrInvalidAPIKey) {
		t.Fatalf("disabled owner's key = %v, want ErrInvalidAPIKey", err)
	}
}

// A read that fails is the store's error, not a refused key, on each of the
// three reads a check makes; nothing is cached, so the same key resolves as
// soon as the store answers again.
func TestResolveAPIKeyStoreFailureIsNotARefusedKey(t *testing.T) {
	for _, table := range []string{"api_keys", "users", "api_key_deployments"} {
		t.Run(table, func(t *testing.T) {
			calls := countSlowChecks(t)
			st := openAPIKeyOwnerStore(t)
			owner := insertUser(t, st, "erin", "user", false)
			dep := scopeTestDeployment(t, st, "a")
			key, err := st.InTenant(DefaultTenantID).CreateScopedAPIKey("erin-key", owner.ID, APIKeyScope{Restricted: true, DeploymentIDs: []uint{dep}})
			if err != nil {
				t.Fatal(err)
			}
			armed, failed := failReadsOf(t, st, table, 0)
			armed.Store(true)
			id, err := st.ResolveAPIKey(key)
			if err == nil || errors.Is(err, ErrInvalidAPIKey) || !errors.Is(err, driver.ErrBadConn) {
				t.Fatalf("resolve during a failed %s read = %+v, %v; want the store's error, not ErrInvalidAPIKey", table, id, err)
			}
			if !reflect.DeepEqual(id, APIKeyIdentity{}) {
				t.Fatalf("a failed check named an identity: %+v", id)
			}
			if st.VerifyAPIKey(key) {
				t.Fatal("VerifyAPIKey accepted a key that could not be checked")
			}
			if failed.Load() == 0 {
				t.Fatalf("no %s read was failed; the fixture does not reach the check", table)
			}
			armed.Store(false)
			id, err = st.ResolveAPIKey(key)
			if err != nil || !id.Restricted || !id.Allows(dep) || id.UserID != owner.ID {
				t.Fatalf("resolve after the store recovered = %+v, %v", id, err)
			}
			// The success is cached: a second resolve pays no slow check.
			before := calls.Load()
			if _, err := st.ResolveAPIKey(key); err != nil {
				t.Fatal(err)
			}
			if calls.Load() != before {
				t.Fatalf("a successful check was not cached (%d -> %d slow checks)", before, calls.Load())
			}
		})
	}
}

// Concurrent first requests share one check, and so share its failure: every
// waiter gets the store's error, none is told its key is invalid.
func TestResolveAPIKeyWaitersShareTheStoreFailure(t *testing.T) {
	st := openAPIKeyStore(t)
	key, err := st.InTenant(DefaultTenantID).CreateAPIKey("gateway", 0)
	if err != nil {
		t.Fatal(err)
	}
	armed, failed := failReadsOf(t, st, "api_keys", 200*time.Millisecond)
	armed.Store(true)
	const callers = 12
	errs := make([]error, callers)
	var wg sync.WaitGroup
	for i := range errs {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, errs[i] = st.ResolveAPIKey(key)
		}(i)
	}
	wg.Wait()
	for i, err := range errs {
		if err == nil || errors.Is(err, ErrInvalidAPIKey) {
			t.Errorf("caller %d = %v, want the store's error", i, err)
		}
	}
	if n := failed.Load(); n == 0 || n >= callers {
		t.Fatalf("%d concurrent callers ran %d key reads; want them coalesced", callers, n)
	}
	armed.Store(false)
	if _, err := st.ResolveAPIKey(key); err != nil {
		t.Fatalf("the shared failure was cached: %v", err)
	}
}

// A check that panics answers its waiters with a failure: they never take
// the empty identity the check left behind for an accepted key.
func TestResolveAPIKeyWaitersOfAPanickedCheckAreNotAccepted(t *testing.T) {
	st := openAPIKeyStore(t)
	key, err := st.InTenant(DefaultTenantID).CreateAPIKey("gateway", 0)
	if err != nil {
		t.Fatal(err)
	}
	started, release := make(chan struct{}), make(chan struct{})
	var checks atomic.Int64
	original := verifyAPIKeyHash
	verifyAPIKeyHash = func(string, string) bool {
		if checks.Add(1) == 1 {
			close(started)
			<-release
			panic("injected panic in the key check")
		}
		return false
	}
	t.Cleanup(func() { verifyAPIKeyHash = original })
	leader := make(chan any, 1)
	go func() {
		defer func() { leader <- recover() }()
		_, _ = st.ResolveAPIKey(key)
	}()
	<-started
	const waiters = 4
	errs := make(chan error, waiters)
	for range waiters {
		go func() {
			_, err := st.ResolveAPIKey(key)
			errs <- err
		}()
	}
	time.Sleep(300 * time.Millisecond) // most waiters join the open check meanwhile
	close(release)
	if r := <-leader; r == nil {
		t.Fatal("the check did not panic")
	}
	// A waiter that joined the open check gets errAPIKeyCheckUnfinished; one
	// the scheduler held back past the panic runs its own check, which the
	// override answers as a wrong secret. Neither is ever accepted.
	joined, late := 0, 0
	for range waiters {
		switch err := <-errs; {
		case errors.Is(err, errAPIKeyCheckUnfinished):
			joined++
		case errors.Is(err, ErrInvalidAPIKey):
			late++
		default:
			t.Errorf("waiter of a panicked check = %v, want a failure", err)
		}
	}
	if joined == 0 {
		t.Fatal("no waiter joined the open check")
	}
	if n := checks.Load(); n != int64(1+late) {
		t.Fatalf("%d checks ran for 1 panicked check and %d late waiters", n, late)
	}
}
