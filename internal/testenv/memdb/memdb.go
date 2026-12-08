// Package memdb names the in-memory SQLite databases tests open.
//
// A test store is an in-memory database with a shared cache, so the store's
// connections all see one database: "file:<name>?mode=memory&cache=shared".
// Such a database lives as long as any connection to it is open, and test
// stores are rarely closed. With a fixed name, or one made from t.Name()
// alone, a second run of the same test in the same process (go test
// -count=2, which is how a flaky test is stressed) opens the first run's
// database, tables and rows included, and fails on what it finds there.
//
// DSN gives each test its own name: the name the test chose, made unique to
// this run of the test. Within one test (one testing.TB) the same name gives
// the same database, so a test that reopens its store to look at it after a
// restart still sees what it wrote; a subtest is a test of its own and gets
// its own.
package memdb

import (
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

var (
	seq   atomic.Uint64
	mu    sync.Mutex
	names = map[key]string{}
)

type key struct {
	tb   testing.TB
	name string
}

// DSN returns the shared-cache in-memory DSN for name in this run of tb.
// An empty name stands for the test's own.
func DSN(tb testing.TB, name string) string {
	tb.Helper()
	k := key{tb: tb, name: name}
	mu.Lock()
	defer mu.Unlock()
	if dsn, ok := names[k]; ok {
		return dsn
	}
	base := name
	if base == "" {
		base = tb.Name()
	}
	base = strings.NewReplacer("/", "_", " ", "_", "?", "_", "&", "_", "#", "_").Replace(base)
	dsn := fmt.Sprintf("file:%s~%d?mode=memory&cache=shared", base, seq.Add(1))
	names[k] = dsn
	tb.Cleanup(func() {
		mu.Lock()
		delete(names, k)
		mu.Unlock()
	})
	return dsn
}
