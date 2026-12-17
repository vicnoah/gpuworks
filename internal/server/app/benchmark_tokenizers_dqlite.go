//go:build linux && dqlite

package app

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/benchexec"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// benchmarkTokenizerFetchLimit bounds the tokenizer a member fetches from
// another: the largest one a server stores, which is a node file read
// (proto.LargeFileReadMaxBytes) and larger than an upload.
const benchmarkTokenizerFetchLimit = proto.LargeFileReadMaxBytes

// clusterMaterialBundle is this member's enrollment identity when it is a
// member of a control-plane cluster, and false on a single server.
func (a *App) clusterMaterialBundle() (*enrollmentBundle, bool) {
	runtime, ok := a.ha.(*memberRuntime)
	if !ok || runtime.bundle == nil || a.store == nil {
		return nil, false
	}
	bundle, err := readEnrollmentBundle(a.cfg.DataDir, false)
	if err != nil {
		return nil, false
	}
	return bundle, true
}

// keepBenchmarkTokenizer puts a tokenizer this member just stored into its
// canonical material copies and indexes it, so another member that needs it
// before this member's next material pass finds this member as its holder
// (ADR 0120 decision 2.3). The upload does not wait for any other member
// (product decision 7): the others bring the file once a run names it, and
// the copy is held from before it is written (ADR 0148 decision 1).
func (a *App) keepBenchmarkTokenizer(ctx context.Context, digest string, raw []byte) error {
	if _, ok := a.clusterMaterialBundle(); !ok {
		return nil
	}
	a.holdOwnMaterialCopy(digest)
	return keepClusterBenchmarkTokenizer(ctx, a.cfg.DataDir, a.store, digest, raw)
}

// keepClusterBenchmarkTokenizer is keepBenchmarkTokenizer on a member whose
// data directory is dataDir.
func keepClusterBenchmarkTokenizer(ctx context.Context, dataDir string, st *store.Store, digest string, raw []byte) error {
	route, ok := st.ClusterSessionRoute()
	if !ok {
		return errors.New("this member has no live cluster route")
	}
	if err := os.Mkdir(filepath.Join(dataDir, "material-replicas"), 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	_, err := persistLocalMaterialBytes(ctx, dataDir, st, route.ID, digest, raw)
	return err
}

// fetchBenchmarkTokenizer reads the bytes of the content-named tokenizer
// name from a member that holds them (ADR 0120 decision 2.3).
func (a *App) fetchBenchmarkTokenizer(ctx context.Context, name string) ([]byte, error) {
	bundle, ok := a.clusterMaterialBundle()
	if !ok {
		return nil, ErrNotClusterMember
	}
	return fetchClusterBenchmarkTokenizer(ctx, a.store, bundle, name, a.log)
}

// fetchClusterBenchmarkTokenizer is fetchBenchmarkTokenizer for a member's
// store and enrollment identity. Only the members found through the
// replicated receipts and local replicas are asked; when none answers with
// the bytes, the run that needs the file fails to load its tokenizer, and
// the log names each member tried.
func fetchClusterBenchmarkTokenizer(ctx context.Context, st *store.Store, bundle *enrollmentBundle, name string, log *slog.Logger) ([]byte, error) {
	prefix, ok := benchexec.TokenizerDigestPrefix(name)
	if !ok {
		return nil, errMaterialNotHeld
	}
	holders, err := st.MaterialHoldersWithPrefix(ctx, prefix)
	if err != nil {
		return nil, err
	}
	raw, digest, tried, err := fetchMaterialFromHolders(ctx, st, bundle, holders, benchmarkTokenizerFetchLimit)
	if err != nil {
		if log != nil && ctx.Err() == nil {
			log.WarnContext(ctx, "benchmark tokenizer is held by no reachable member", "name", name, "holders", len(holders), "tried", strings.Join(tried, "; "), "err", err)
		}
		return nil, err
	}
	if log != nil {
		log.InfoContext(ctx, "benchmark tokenizer fetched from another member", "name", name, "digest", digest)
	}
	return raw, nil
}
