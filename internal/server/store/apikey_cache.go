package store

import (
	"crypto/sha256"
	"sync"
	"time"

	"gpuworks.ai/gpuworks/internal/server/auth"
)

// API keys are 192-bit random secrets (auth.NewAPIKey). The argon2id hash
// protects the stored value if the database leaks; it is not there to slow down guessing a
// low-entropy input. Paying it on every /v1 request cost ~40ms of CPU and a
// 64 MiB allocation per call, which capped the whole gateway at a few hundred
// requests per second and let a burst of concurrent requests exhaust memory.
// A key that has passed the full check once is therefore remembered by the
// SHA-256 of what was presented, for a bounded time.
const (
	// apiKeyCacheTTL bounds how long a verified secret is trusted before the
	// slow check runs again. Deletions through this store invalidate
	// immediately.
	apiKeyCacheTTL = 5 * time.Minute
	// apiKeyRecheckEvery is how long a cached key is used before its row,
	// owner and scope are read again (no slow check: the hash a secret
	// verified against does not change). A revoke, scope change or disabled
	// owner committed by another process (another member of a control plane
	// cluster, which leads later) drops nothing here, so it is refused this
	// late at most. The same interval as the members' settings follow.
	apiKeyRecheckEvery = 5 * time.Second
	// apiKeyCacheMaxEntries bounds memory. Only keys that verified are
	// cached, so the set is at most the number of live keys in use; the cap
	// guards against a pathological key churn rather than normal traffic.
	apiKeyCacheMaxEntries = 4096
	// apiKeyLastUsedInterval is how often last_used is persisted per key. The
	// column is an operator hint ("is this key still used?"), so minute
	// resolution is plenty and saves one SQLite write per request.
	apiKeyLastUsedInterval = time.Minute
)

// verifyAPIKeyHash is the slow check; tests replace it to count calls.
var verifyAPIKeyHash = auth.VerifyPassword

type verifiedAPIKey struct {
	identity APIKeyIdentity
	prefix   string
	expires  time.Time
	// recheck is when the key's row is next read again (apiKeyRecheckEvery).
	recheck time.Time
}

// verifyCall is one slow check in progress; concurrent requests presenting
// the same secret wait for it instead of each running their own. Without this
// a restart in front of a busy client population would run one 64 MiB
// argon2id per in-flight request at once.
//
// Every waiter receives the check's outcome, the error included: a store
// failure is the store's for all of them, never a refused key.
type verifyCall struct {
	done     chan struct{}
	identity APIKeyIdentity
	err      error
}

type apiKeyCache struct {
	mu       sync.Mutex
	verified map[[sha256.Size]byte]verifiedAPIKey
	inflight map[[sha256.Size]byte]*verifyCall
	lastUsed map[uint]time.Time
	// scopes caches APIKeyScopeByID by key ID, for requests sent on a key's
	// behalf without its secret (a batch's).
	scopes map[uint]verifiedAPIKey
	// generation advances on every key create/delete. A reader samples it
	// before its database read and may only publish what it read if nothing
	// changed meanwhile; otherwise a read that raced a delete could cache the
	// deleted key.
	generation uint64
	now        func() time.Time
}

func (c *apiKeyCache) snapshot() uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.generation
}

func (c *apiKeyCache) clock() time.Time {
	if c.now != nil {
		return c.now()
	}
	return time.Now().UTC()
}

// lookup returns the cached key for a presented secret, if still fresh, and
// whether this caller reads its row again (due). The first caller past the
// recheck time claims the next one; callers meanwhile use the entry.
func (c *apiKeyCache) lookup(digest [sha256.Size]byte) (entry verifiedAPIKey, ok, due bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok = c.verified[digest]
	if !ok {
		return verifiedAPIKey{}, false, false
	}
	now := c.clock()
	if !now.Before(entry.expires) {
		delete(c.verified, digest)
		return verifiedAPIKey{}, false, false
	}
	if !now.Before(entry.recheck) {
		entry.recheck = now.Add(apiKeyRecheckEvery)
		c.verified[digest] = entry
		return entry, true, true
	}
	return entry, true, false
}

// refresh replaces a cached key's identity with what its row read again,
// unless a change through this store came in between.
func (c *apiKeyCache) refresh(generation uint64, digest [sha256.Size]byte, identity APIKeyIdentity) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if generation != c.generation {
		return
	}
	if entry, ok := c.verified[digest]; ok {
		entry.identity = identity
		c.verified[digest] = entry
	}
}

func (c *apiKeyCache) remember(generation uint64, digest [sha256.Size]byte, identity APIKeyIdentity, prefix string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if generation != c.generation {
		return
	}
	if c.verified == nil {
		c.verified = make(map[[sha256.Size]byte]verifiedAPIKey)
	}
	if len(c.verified) >= apiKeyCacheMaxEntries {
		now := c.clock()
		for key, entry := range c.verified {
			if !now.Before(entry.expires) {
				delete(c.verified, key)
			}
		}
		if len(c.verified) >= apiKeyCacheMaxEntries {
			// Still full of live entries: start over rather than grow. The
			// next request per key pays one slow check and repopulates.
			clear(c.verified)
		}
	}
	now := c.clock()
	c.verified[digest] = verifiedAPIKey{identity: identity, prefix: prefix, expires: now.Add(apiKeyCacheTTL), recheck: now.Add(apiKeyRecheckEvery)}
}

// join returns the in-progress check for digest, and whether the caller is
// the one that must run it (and then call finish).
func (c *apiKeyCache) join(digest [sha256.Size]byte) (*verifyCall, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if call, ok := c.inflight[digest]; ok {
		return call, false
	}
	if c.inflight == nil {
		c.inflight = make(map[[sha256.Size]byte]*verifyCall)
	}
	call := &verifyCall{done: make(chan struct{})}
	c.inflight[digest] = call
	return call, true
}

func (c *apiKeyCache) finish(digest [sha256.Size]byte, call *verifyCall) {
	c.mu.Lock()
	// Invalidation may have replaced this call while its slow check was
	// running. Only the current call may remove its entry.
	if c.inflight[digest] == call {
		delete(c.inflight, digest)
	}
	c.mu.Unlock()
	close(call.done)
}

// forget drops every cached secret for a key prefix (the key's identity).
func (c *apiKeyCache) forget(prefix string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for digest, entry := range c.verified {
		if entry.prefix == prefix {
			delete(c.verified, digest)
			delete(c.lastUsed, entry.identity.KeyID)
		}
	}
	for id, entry := range c.scopes {
		if entry.prefix == prefix {
			delete(c.scopes, id)
		}
	}
	c.generation++
	// Existing requests can finish, but later requests must not join a
	// verification that read permissions before this change. The generation
	// guard also prevents those old results from repopulating the cache.
	clear(c.inflight)
}

// forgetUser drops every cached secret of one user's keys, after the user was
// disabled or enabled (DisableUser). Later requests re-read the database and
// reach the user's current state; a verification in flight may not repopulate
// the cache.
func (c *apiKeyCache) forgetUser(userID uint) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for digest, entry := range c.verified {
		if entry.identity.UserID == userID {
			delete(c.verified, digest)
			delete(c.lastUsed, entry.identity.KeyID)
		}
	}
	for id, entry := range c.scopes {
		if entry.identity.UserID == userID {
			delete(c.scopes, id)
		}
	}
	c.generation++
	clear(c.inflight)
}

// dueLastUsed reports whether key id's last_used should be written now, and
// if so records the write time so concurrent callers skip it.
func (c *apiKeyCache) dueLastUsed(id uint) (time.Time, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.clock()
	if last, ok := c.lastUsed[id]; ok && now.Sub(last) < apiKeyLastUsedInterval {
		return now, false
	}
	if c.lastUsed == nil {
		c.lastUsed = make(map[uint]time.Time)
	}
	c.lastUsed[id] = now
	return now, true
}

// changed records a key create: any verification that started before it must
// not be published.
func (c *apiKeyCache) changed() {
	c.mu.Lock()
	c.generation++
	clear(c.inflight)
	c.mu.Unlock()
}

func (c *apiKeyCache) lookupScope(id uint) (APIKeyIdentity, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.scopes[id]
	if !ok || !c.clock().Before(entry.expires) {
		return APIKeyIdentity{}, false
	}
	return entry.identity, true
}

func (c *apiKeyCache) rememberScope(generation uint64, identity APIKeyIdentity, prefix string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if generation != c.generation {
		return
	}
	if c.scopes == nil || len(c.scopes) >= apiKeyCacheMaxEntries {
		c.scopes = make(map[uint]verifiedAPIKey)
	}
	// A scope is a few cheap reads: it is read again as often as a key's row.
	c.scopes[identity.KeyID] = verifiedAPIKey{identity: identity, prefix: prefix, expires: c.clock().Add(apiKeyRecheckEvery)}
}
