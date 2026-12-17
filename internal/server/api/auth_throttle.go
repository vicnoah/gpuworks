package api

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"gpuworks.ai/gpuworks/internal/server/store"
)

const (
	loginFailureAllowance   = 5
	loginThrottleCapacity   = 8192
	loginThrottleRetention  = 30 * time.Minute
	loginThrottleMaxBackoff = 15 * time.Minute
)

type loginAttemptState struct {
	failures, inFlight    int
	blockedUntil, touched time.Time
}

// loginThrottle bounds password work, including concurrent attempts, by both
// client and account. Idle records expire; a full table fails closed rather
// than evicting a throttled account or growing with attacker-controlled
// names. Throttling is not an account state (ADR 0100 decision 3): it is
// never stored, never written as a lock, and a lock never passes through it.
// It is process-local: replicas require an upstream shared rate limiter.
//
// A login failure is a refused check (store.CheckRefused: rejected
// credentials or an account refusal), nothing else. An attempt the store
// could not judge (store.CheckUnchecked: the user row was not read, so no
// password was checked) only ends: it releases its in-flight slot and
// counts as neither a failure nor a success (ADR 0100 decision 3).
type loginThrottle struct {
	mu        sync.Mutex
	entries   map[string]*loginAttemptState
	nextSweep time.Time
}

// begin reserves an attempt for the client and the account, or says how long
// to wait. The returned func ends the attempt with its outcome, exactly once.
func (l *loginThrottle) begin(now time.Time, ip, username string) (func(store.CheckOutcome, time.Time), time.Duration) {
	sum := sha256.Sum256([]byte(strings.TrimSpace(username)))
	keys := [2]string{"ip:" + ip, "user:" + hex.EncodeToString(sum[:])}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.entries == nil {
		l.entries = make(map[string]*loginAttemptState)
	}
	if !now.Before(l.nextSweep) {
		for key, state := range l.entries {
			if state.inFlight == 0 && now.Sub(state.touched) >= loginThrottleRetention {
				delete(l.entries, key)
			}
		}
		l.nextSweep = now.Add(time.Minute)
	}
	var wait time.Duration
	missing := 0
	for _, key := range keys {
		state := l.entries[key]
		if state == nil {
			missing++
			continue
		}
		if state.inFlight == 0 && now.Sub(state.touched) >= loginThrottleRetention {
			*state = loginAttemptState{}
		}
		if delay := state.blockedUntil.Sub(now); delay > wait {
			wait = delay
		}
		if state.inFlight >= loginFailureAllowance ||
			(state.failures < loginFailureAllowance && state.inFlight+state.failures >= loginFailureAllowance) ||
			(state.failures >= loginFailureAllowance && state.inFlight > 0) {
			if wait < time.Second {
				wait = time.Second
			}
		}
	}
	if len(l.entries)+missing > loginThrottleCapacity && wait < time.Second {
		wait = time.Second
	}
	if wait > 0 {
		return nil, wait
	}
	states := [2]*loginAttemptState{}
	for i, key := range keys {
		state := l.entries[key]
		if state == nil {
			state = &loginAttemptState{}
			l.entries[key] = state
		}
		state.inFlight++
		state.touched = now
		states[i] = state
	}
	return func(outcome store.CheckOutcome, completed time.Time) {
		l.mu.Lock()
		defer l.mu.Unlock()
		for i, state := range states {
			state.inFlight--
			switch outcome {
			case store.CheckAccepted:
				// A known account must not erase this client's failures on
				// other accounts and enable password spraying.
				if i == 1 {
					state.failures = 0
					state.blockedUntil = time.Time{}
				}
			case store.CheckRefused:
				if state.failures < loginFailureAllowance+10 {
					state.failures++
				}
				if state.failures >= loginFailureAllowance {
					backoff := time.Second << uint(state.failures-loginFailureAllowance)
					if backoff > loginThrottleMaxBackoff {
						backoff = loginThrottleMaxBackoff
					}
					state.blockedUntil = completed.Add(backoff)
					state.touched = completed
				}
			default:
				// store.CheckUnchecked: nothing was judged, so neither a
				// failure nor a reset; only the in-flight slot ends.
			}
		}
	}, 0
}

// loginClientIP is the client of r as the trusted proxies say
// (auth.ProxyTrust.ClientAddr), the address the throttle and the access log
// share.
func (a *apiHandlers) loginClientIP(r *http.Request) string {
	return a.sessionPolicy.Proxies.ClientAddr(r)
}

func loginThrottled(w http.ResponseWriter, wait time.Duration) {
	seconds := int64((wait + time.Second - 1) / time.Second)
	if seconds < 1 {
		seconds = 1
	}
	w.Header().Set("Retry-After", strconv.FormatInt(seconds, 10))
	w.Header().Set("Cache-Control", "no-store")
	writeProductError(w, http.StatusTooManyRequests, ErrorLoginThrottled, "too many login attempts; try again later", nil)
}
