package api

import (
	"fmt"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/server/auth"
	"gpuworks.ai/gpuworks/internal/server/store"
)

func TestLoginThrottleBoundsAccountAndClientAndExpires(t *testing.T) {
	now := time.Date(2026, 10, 20, 1, 0, 0, 0, time.UTC)
	for _, kind := range []string{"account", "client"} {
		t.Run(kind, func(t *testing.T) {
			var limiter loginThrottle
			keys := func(i int) (string, string) {
				if kind == "account" {
					return fmt.Sprintf("192.0.2.%d", i), "admin"
				}
				return "192.0.2.1", fmt.Sprintf("name-%d", i)
			}
			for i := 0; i < loginFailureAllowance; i++ {
				ip, user := keys(i)
				finish, wait := limiter.begin(now, ip, user)
				if wait != 0 {
					t.Fatalf("attempt %d wait=%s", i, wait)
				}
				finish(store.CheckRefused, now)
			}
			ip, user := keys(20)
			if _, wait := limiter.begin(now, ip, user); wait != time.Second {
				t.Fatalf("initial lock wait=%s", wait)
			}
			// Rejected probes neither lengthen a lock nor create entries.
			before := len(limiter.entries)
			if _, wait := limiter.begin(now.Add(time.Second/2), ip, user); wait != time.Second/2 {
				t.Fatalf("rejected lock wait=%s", wait)
			}
			if len(limiter.entries) != before {
				t.Fatal("rejected attempt allocated records")
			}
			finish, wait := limiter.begin(now.Add(time.Second), ip, user)
			if wait != 0 {
				t.Fatalf("lock failed to expire: %s", wait)
			}
			finish(store.CheckRefused, now.Add(time.Second))
			if _, wait := limiter.begin(now.Add(time.Second), ip, user); wait != 2*time.Second {
				t.Fatalf("second lock wait=%s", wait)
			}
			// Successful authentication clears a previous failure history.
			finish, wait = limiter.begin(now.Add(3*time.Second), ip, user)
			if wait != 0 {
				t.Fatalf("second lock failed to expire: %s", wait)
			}
			finish(store.CheckAccepted, now.Add(3*time.Second))
			finish, wait = limiter.begin(now.Add(3*time.Second), ip, user)
			if wait != 0 {
				t.Fatalf("success did not reset lock: %s", wait)
			}
			finish(store.CheckRefused, now.Add(3*time.Second))
			// Idle histories recover automatically without extending permanent locks.
			finish, wait = limiter.begin(now.Add(loginThrottleRetention+time.Minute), ip, user)
			if wait != 0 {
				t.Fatalf("idle lock wait=%s", wait)
			}
			finish(store.CheckRefused, now.Add(loginThrottleRetention+time.Minute))
			if len(limiter.entries) != 2 {
				t.Fatalf("expired records remain: %d", len(limiter.entries))
			}
		})
	}
}

func TestLoginThrottleBoundsConcurrentPasswordWork(t *testing.T) {
	var limiter loginThrottle
	now := time.Now()
	var allowed atomic.Int32
	var wg sync.WaitGroup
	release := make(chan struct{})
	reserved := make(chan struct{}, 100)
	for i := 0; i < 100; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			finish, wait := limiter.begin(now, "192.0.2.1", "admin")
			reserved <- struct{}{}
			if wait == 0 {
				allowed.Add(1)
				<-release
				finish(store.CheckRefused, now)
			}
		}()
	}
	for i := 0; i < 100; i++ {
		<-reserved
	}
	close(release)
	wg.Wait()
	if allowed.Load() != loginFailureAllowance {
		t.Fatalf("concurrent password checks=%d", allowed.Load())
	}
	if _, wait := limiter.begin(now, "192.0.2.1", "admin"); wait <= 0 {
		t.Fatal("failed concurrent attempts did not lock")
	}
}

func TestLoginThrottleHasBoundedStorageAndBackoff(t *testing.T) {
	var limiter loginThrottle
	now := time.Date(2026, 10, 20, 1, 0, 0, 0, time.UTC)
	for i := 0; i < loginThrottleCapacity/2; i++ {
		finish, wait := limiter.begin(now, fmt.Sprint(i), fmt.Sprint(i))
		if wait != 0 {
			t.Fatalf("unexpected table exhaustion at %d", i)
		}
		finish(store.CheckRefused, now)
	}
	if len(limiter.entries) != loginThrottleCapacity {
		t.Fatalf("record count=%d", len(limiter.entries))
	}
	if _, wait := limiter.begin(now, "new", "new"); wait <= 0 {
		t.Fatal("full table accepted new identities")
	}
	finish, wait := limiter.begin(now.Add(loginThrottleRetention), "new", "new")
	if wait != 0 {
		t.Fatalf("full table failed to expire: %s", wait)
	}
	finish(store.CheckRefused, now.Add(loginThrottleRetention))
	var backoff loginThrottle
	for i := 0; i < 25; i++ {
		finish, wait := backoff.begin(now, "ip", "name")
		if wait != 0 {
			t.Fatalf("expired backoff wait=%s", wait)
		}
		finish(store.CheckRefused, now)
		if i < loginFailureAllowance-1 {
			continue
		}
		_, wait = backoff.begin(now, "ip", "name")
		if wait > loginThrottleMaxBackoff {
			t.Fatalf("unbounded backoff=%s", wait)
		}
		now = now.Add(wait)
	}
}

func TestLoginClientIPUsesTrustedProxyChain(t *testing.T) {
	proxies, _ := auth.NewProxyTrust("127.0.0.1,192.0.2.10", nil)
	a := apiHandlers{sessionPolicy: auth.SessionPolicy{Proxies: proxies}}
	for _, tc := range []struct{ peer, xff, want string }{
		{"198.51.100.7:4000", "203.0.113.1", "198.51.100.7"},
		{"127.0.0.1:4000", "203.0.113.1, 198.51.100.7", "198.51.100.7"},
		{"127.0.0.1:4000", "198.51.100.7, 192.0.2.10", "198.51.100.7"},
		{"127.0.0.1:4000", "198.51.100.7, bad", "127.0.0.1"},
		{"127.0.0.1:4000", "", "127.0.0.1"},
		{"[::ffff:198.51.100.7]:4000", "", "198.51.100.7"},
	} {
		req := httptest.NewRequest("POST", "/api/v1/auth/login", nil)
		req.RemoteAddr = tc.peer
		req.Header.Set("X-Forwarded-For", tc.xff)
		if got := a.loginClientIP(req); got != tc.want {
			t.Errorf("peer=%s xff=%q got=%s want=%s", tc.peer, tc.xff, got, tc.want)
		}
	}
}

func TestSuccessfulAccountCannotResetClientSprayHistory(t *testing.T) {
	var limiter loginThrottle
	now := time.Date(2026, 10, 20, 1, 0, 0, 0, time.UTC)
	for i := 0; i < loginFailureAllowance-1; i++ {
		finish, wait := limiter.begin(now, "attacker", fmt.Sprintf("victim-%d", i))
		if wait != 0 {
			t.Fatal(wait)
		}
		finish(store.CheckRefused, now)
		finish, wait = limiter.begin(now, "attacker", "known-account")
		if wait != 0 {
			t.Fatal(wait)
		}
		finish(store.CheckAccepted, now)
	}
	finish, wait := limiter.begin(now, "attacker", "last-victim")
	if wait != 0 {
		t.Fatal(wait)
	}
	finish(store.CheckRefused, now)
	if _, wait := limiter.begin(now, "attacker", "another-victim"); wait <= 0 {
		t.Fatal("known-account success erased shared client failures")
	}
}

// An attempt the store could not judge ends without counting: any number of
// them leaves no failure and no backoff, a wrong password afterwards counts
// from zero, and the in-flight bound still holds for them.
func TestLoginThrottleCountsNoUncheckedAttempt(t *testing.T) {
	var limiter loginThrottle
	now := time.Date(2026, 10, 20, 1, 0, 0, 0, time.UTC)
	for i := 0; i < 4*loginFailureAllowance; i++ {
		finish, wait := limiter.begin(now, "192.0.2.1", "admin")
		if wait != 0 {
			t.Fatalf("unchecked attempt %d throttled for %s", i+1, wait)
		}
		finish(store.CheckUnchecked, now)
	}
	for key, state := range limiter.entries {
		if state.failures != 0 || !state.blockedUntil.IsZero() || state.inFlight != 0 {
			t.Fatalf("%s after unchecked attempts: %+v", key, *state)
		}
	}
	for i := 0; i < loginFailureAllowance; i++ {
		finish, wait := limiter.begin(now, "192.0.2.1", "admin")
		if wait != 0 {
			t.Fatalf("refused attempt %d throttled for %s", i+1, wait)
		}
		finish(store.CheckRefused, now)
	}
	if _, wait := limiter.begin(now, "192.0.2.1", "admin"); wait != time.Second {
		t.Fatalf("after %d refusals wait=%s, want 1s", loginFailureAllowance, wait)
	}

	// Unchecked attempts still hold their in-flight slots while they run.
	var bounded loginThrottle
	var finishes []func(store.CheckOutcome, time.Time)
	for i := 0; i < loginFailureAllowance; i++ {
		finish, wait := bounded.begin(now, "192.0.2.2", "member")
		if wait != 0 {
			t.Fatalf("in-flight attempt %d throttled for %s", i+1, wait)
		}
		finishes = append(finishes, finish)
	}
	if _, wait := bounded.begin(now, "192.0.2.2", "member"); wait != time.Second {
		t.Fatalf("attempt past the in-flight bound wait=%s, want 1s", wait)
	}
	for _, finish := range finishes {
		finish(store.CheckUnchecked, now)
	}
	finish, wait := bounded.begin(now, "192.0.2.2", "member")
	if wait != 0 {
		t.Fatalf("after the unchecked attempts ended wait=%s", wait)
	}
	finish(store.CheckUnchecked, now)
	// Idle records still expire: nothing in flight, nothing counted.
	if _, wait := bounded.begin(now.Add(loginThrottleRetention+time.Minute), "192.0.2.3", "other"); wait != 0 {
		t.Fatalf("fresh client wait=%s", wait)
	}
	for _, key := range []string{"ip:192.0.2.2"} {
		if _, ok := bounded.entries[key]; ok {
			t.Fatalf("%s outlived the retention", key)
		}
	}
}

// A sweep of slugs no tenant has, from many clients, grows the throttle no
// further than its capacity: each guess is an account under its slug
// (unknownTenantAccount), like a guess at an unknown username, and a full
// table makes new names wait instead of adding them. One shared bucket for
// every unknown slug would bound it too, but a client could then fill that
// bucket and tell a slug no tenant has (throttled) from one a tenant has
// (answered), so the slugs keep their own accounts.
//
//	CGO_ENABLED=0 go test -tags tenantguard -run 'TestASweepOfUnknownSlugsStaysWithinTheThrottlesCapacity' ./internal/server/api/
func TestASweepOfUnknownSlugsStaysWithinTheThrottlesCapacity(t *testing.T) {
	var limiter loginThrottle
	now := time.Date(2026, 12, 10, 1, 0, 0, 0, time.UTC)
	refused := 0
	for i := 0; i < 2*loginThrottleCapacity; i++ {
		finish, wait := limiter.begin(now, fmt.Sprintf("client-%d", i/3), unknownTenantAccount(fmt.Sprintf("slug-%d", i), "admin"))
		if wait > 0 {
			refused++
		} else {
			finish(store.CheckRefused, now)
		}
		if n := len(limiter.entries); n > loginThrottleCapacity {
			t.Fatalf("after %d guesses the throttle holds %d entries, over its capacity %d", i+1, n, loginThrottleCapacity)
		}
	}
	if refused == 0 {
		t.Fatal("a sweep twice the capacity was never made to wait")
	}
	// The sweep's entries expire, and a sign-in is taken again.
	later := now.Add(loginThrottleRetention)
	finish, wait := limiter.begin(later, "192.0.2.9", tenantAccount(2, "boss"))
	if wait != 0 {
		t.Fatalf("after the retention a sign-in waits %s", wait)
	}
	finish(store.CheckAccepted, later)
	if n := len(limiter.entries); n != 2 {
		t.Fatalf("after the retention the throttle holds %d entries, want the one sign-in's 2", n)
	}
}
