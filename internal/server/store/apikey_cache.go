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
	// apiKeyUnconfirmedLimit is how long a cached key is served without a
	// read of its row that succeeded. A re-read that fails (the database does
	// not answer, as during an election) keeps the key this long, so a short
	// outage does not stop the gateway; past it the key is refused as
	// unavailable, not invalid, until a re-read succeeds again, which
	// restores it without the slow check. A key revoked through another
	// member while this one cannot read is therefore refused this late at
	// most.
	apiKeyUnconfirmedLimit = 30 * time.Second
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
	// confirmed is when the key's row, owner and scope were last read
	// successfully: by the slow check or a re-read.
	confirmed time.Time
	// rereading is the re-read in progress, which callers of a key that is
	// unconfirmed for apiKeyUnconfirmedLimit wait for.
	rereading *verifyCall
}

// cachedKeyUse is what lookup tells a caller to do with a cached key.
type cachedKeyUse int

const (
	// cachedKeyMissing: no fresh entry; run the slow check.
	cachedKeyMissing cachedKeyUse = iota
	// cachedKeyServe: use the entry as it is.
	cachedKeyServe
	// cachedKeyReread: this caller reads the key's row again; the entry's
	// rereading is its call, which it finishes (finishReread).
	cachedKeyReread
	// cachedKeyWait: the key is unconfirmed for apiKeyUnconfirmedLimit and a
	// re-read is in progress; use its answer.
	cachedKeyWait
	// cachedKeyRefuse: the key is unconfirmed for apiKeyUnconfirmedLimit, the
	// last re-read failed and the next is not due yet; refuse it as
	// unavailable until then.
	cachedKeyRefuse
)

// verifyCall is one slow check in progress, or one re-read of a cached key
// (verifiedAPIKey.rereading); concurrent requests presenting the same secret
// wait for it instead of each running their own. Without this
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

// lookup returns the cached key for a presented secret and what the caller
// does with it. The first caller past the recheck time reads the row again
// and claims the next recheck; callers meanwhile use the entry, unless it has
// not been read successfully for apiKeyUnconfirmedLimit: then they wait for
// the re-read in progress, or are refused while there is none.
func (c *apiKeyCache) lookup(digest [sha256.Size]byte) (verifiedAPIKey, cachedKeyUse) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.verified[digest]
	if !ok {
		return verifiedAPIKey{}, cachedKeyMissing
	}
	now := c.clock()
	if !now.Before(entry.expires) {
		delete(c.verified, digest)
		return verifiedAPIKey{}, cachedKeyMissing
	}
	if !now.Before(entry.recheck) {
		entry.recheck = now.Add(apiKeyRecheckEvery)
		entry.rereading = &verifyCall{done: make(chan struct{})}
		c.verified[digest] = entry
		return entry, cachedKeyReread
	}
	if now.Sub(entry.confirmed) < apiKeyUnconfirmedLimit {
		return entry, cachedKeyServe
	}
	if entry.rereading != nil {
		return entry, cachedKeyWait
	}
	return entry, cachedKeyRefuse
}

// finishReread ends a re-read lookup handed out: later callers no longer wait
// for it, and those waiting take its answer.
func (c *apiKeyCache) finishReread(digest [sha256.Size]byte, call *verifyCall) {
	c.mu.Lock()
	if entry, ok := c.verified[digest]; ok && entry.rereading == call {
		entry.rereading = nil
		c.verified[digest] = entry
	}
	c.mu.Unlock()
	close(call.done)
}

// refresh records a re-read of a cached key that succeeded: it confirms the
// entry, and replaces its identity with what the row read, unless a change
// through this store came in between. Such a change dropped this key's
// entries (forget, forgetUser) or did not touch them (a create), so an entry
// still cached is confirmed either way: the database answered for it now.
func (c *apiKeyCache) refresh(generation uint64, digest [sha256.Size]byte, identity APIKeyIdentity) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.verified[digest]
	if !ok {
		return
	}
	entry.confirmed = c.clock()
	if generation == c.generation {
		entry.identity = identity
	}
	c.verified[digest] = entry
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
	c.verified[digest] = verifiedAPIKey{identity: identity, prefix: prefix, expires: now.Add(apiKeyCacheTTL), recheck: now.Add(apiKeyRecheckEvery), confirmed: now}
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
