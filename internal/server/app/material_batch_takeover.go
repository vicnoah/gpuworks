//go:build linux && dqlite

package app

import (
	"context"
	"path/filepath"
	"time"

	"gpuworks.ai/gpuworks/internal/server/batch"
	"gpuworks.ai/gpuworks/internal/server/memberdata"
)

// takeOverBatchFiles gives the batch files on this member's disk whose rows
// have no digest yet (written before the cluster recorded digests) their
// digest, once a majority of the members holds their bytes (ADR 0120
// decision 1, existing rows). Every member that has such a file does the
// same; the conditional write lets one of them record it, and the others'
// copies stay with their receipts. A file no member has keeps no digest: a
// batch that needs it is held and a download answers BATCH_FILE_LOST. It is
// done once per process; a pass that leaves a file over tries again on the
// next cycle. One cycle spends at most batchTakeOverSlice on it, so the
// material pass that follows is not held up by a disk of old files.
func (a *App) takeOverBatchFiles(ctx context.Context, bundle *enrollmentBundle) {
	if a.batchFilesTakenOver.Load() {
		return
	}
	dir := filepath.Join(a.cfg.DataDir, batchFileDirectory)
	ids, err := batch.LocalFileIDs(dir)
	if err == nil && len(ids) > 0 {
		ids, err = a.store.BatchFilesWithoutDigest(ctx, ids)
	}
	if err != nil {
		if ctx.Err() == nil {
			a.log.WarnContext(ctx, "batch files written before digests were recorded could not be listed", "err", err)
		}
		return
	}
	left := 0
	until := time.Now().Add(batchTakeOverSlice)
	for i, id := range ids {
		if ctx.Err() != nil {
			return
		}
		if time.Now().After(until) {
			left += len(ids) - i
			break
		}
		if !a.takeOverBatchFile(ctx, bundle, dir, id) {
			left++
		}
	}
	if left == 0 {
		a.batchFilesTakenOver.Store(true)
		return
	}
	a.log.WarnContext(ctx, "batch files written before digests were recorded are not all taken over; trying again", "left", left, "of", len(ids))
}

// batchTakeOverSlice bounds the time one material cycle spends taking over
// batch files; a file started within it is finished.
const batchTakeOverSlice = 20 * time.Second

// takeOverBatchFile takes over the one file id in dir and reports whether it
// is done with: recorded by this member or another, or empty.
func (a *App) takeOverBatchFile(ctx context.Context, bundle *enrollmentBundle, dir, id string) bool {
	digest, size, err := batch.LocalFileDigest(dir, id)
	if err != nil {
		a.log.WarnContext(ctx, "batch file could not be read for its digest", "file", id, "err", err)
		return false
	}
	if size == 0 {
		return true // no bytes to hold; nothing is lost without them
	}
	hold, cancel := context.WithTimeout(ctx, batch.HoldBudget(size))
	defer cancel()
	materials := memberdata.NewMaterials(clusterMaterialHolder{a: a, bundle: bundle})
	if _, err := materials.Put(hold, memberdata.ClassBatchFile, memberdata.Content{Path: filepath.Join(dir, id), SHA256: digest, Size: size}); err != nil {
		if ctx.Err() == nil {
			a.log.WarnContext(ctx, "batch file did not reach a majority of the members", "file", id, "err", err)
		}
		return false
	}
	won, err := a.store.TakeOverBatchFileDigest(ctx, id, digest)
	if err != nil {
		a.log.WarnContext(ctx, "batch file digest could not be recorded", "file", id, "err", err)
		return false
	}
	if won {
		a.log.InfoContext(ctx, "batch file written before digests were recorded is taken over", "file", id, "digest", digest, "bytes", size)
	}
	return true
}
