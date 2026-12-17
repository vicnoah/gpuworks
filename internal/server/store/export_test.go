package store

import "time"

// SetAPIKeyClock replaces the API key cache's clock, for the tests of package
// store_test that drive the gateway over a real store. Set it before the
// store serves a request: the cache reads it without a lock.
func (s *Store) SetAPIKeyClock(now func() time.Time) {
	s.apiKeys.now = now
}
