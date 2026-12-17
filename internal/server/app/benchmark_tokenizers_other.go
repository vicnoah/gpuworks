//go:build !linux || !dqlite

package app

import "context"

// keepBenchmarkTokenizer has no other member to tell on a server without the
// cluster runtime.
func (a *App) keepBenchmarkTokenizer(context.Context, string, []byte) error { return nil }

// fetchBenchmarkTokenizer has no member to fetch from on a server without
// the cluster runtime.
func (a *App) fetchBenchmarkTokenizer(context.Context, string) ([]byte, error) {
	return nil, ErrNotClusterMember
}
