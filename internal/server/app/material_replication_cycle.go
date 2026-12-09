//go:build linux && dqlite

package app

import (
	"context"
	"errors"
	"time"

	"gpuworks.ai/gpuworks/internal/server/store"
)

// replicateMaterialCycle verifies installed state anew only between mandatory
// installations. It restores no business authority and never shares a grant.
//
// carried is a verdict found before the cycle (the startup check), and the
// periodic check below may find another. Either is enforced against proofs
// that ran while the old publication was current: when the cycle commits a
// new publication of this member's material, eligibility is invalidated at
// that moment, and a proof started after it stands on its own. A cycle that
// commits no new publication, because it failed first or because its
// manifest is the one already published (the verdict was about something a
// publication does not change, such as a peer's installed copy), returns the
// verdict, so its pass closes and the next one forces an installation, as
// before.
func (a *App) replicateMaterialCycle(ctx context.Context, bundle *enrollmentBundle, sourceID uint64, sourceKey string, expected store.ClusterIdentity, members []store.ClusterTransportMember, installedDigest string, sameMembers, forceInstall bool, carried materialVeto) error {
	veto := carried
	if err := ctx.Err(); err != nil {
		return veto.result(err)
	}
	selfChecked := sameMembers && installedDigest != "" && !forceInstall
	if selfChecked {
		pointer, err := checkMaterialReplicationRestart(ctx, a.cfg.DataDir, a.store, bundle, sourceID, sourceKey, expected, members)
		a.logMaterialMembersPending(err)
		if canceled := ctx.Err(); canceled != nil {
			if materialCycleHasLiveCause(err) {
				if materialReplicationFailureInvalidates(err) {
					a.invalidateCandidateMaterialEligibility(closeMaterialCheck)
				}
				return veto.result(errors.Join(err, canceled))
			}
			return veto.result(canceled)
		}
		if err == nil && pointer.Digest == installedDigest {
			return veto.result(nil)
		}
		if err == nil {
			err = errors.New("periodic material check observed a different installed manifest")
		}
		if materialReplicationFailureInvalidates(err) {
			// Repairing the bytes cannot erase this failure or revive the
			// previous proof. A new readiness proof must establish authority.
			a.invalidateCandidateMaterialEligibility(closeMaterialCheck)
			veto = veto.with(err, closeMaterialCheck)
		}
	}
	if err := ctx.Err(); err != nil {
		return veto.result(err)
	}
	err := replicateRequiredMaterialsObserving(ctx, a.cfg.DataDir, a.store, bundle, installedDigest, forceInstall, a.log, a.yieldWarmMaterialBatch,
		func(inventory MaterialInventory) {
			now := time.Now()
			a.materialReferencesPendingObserved(now, inventory.Pending)
			a.unmanagedTokenizerRunsObserved(now, inventory.UnmanagedTokenizerRuns)
			// The periodic check judges this member's own material against
			// its publication; a pass it skipped judges the scan instead, so
			// such a difference is a verdict on every pass, enforced when
			// the pass publishes (ADR 0095 decision 3). New material alone
			// is not one.
			if !selfChecked && veto.err == nil {
				if err := checkOwnPublishedMaterial(ctx, a.cfg.DataDir, a.store, sourceID, sourceKey, expected, inventory); err != nil && materialReplicationFailureInvalidates(err) {
					a.invalidateCandidateMaterialEligibility(closeMaterialCheck)
					veto = veto.with(err, closeMaterialCheck)
				}
			}
		},
		func() { a.enforceAtPublication(&veto) })
	return veto.result(err)
}

// Context cancellation may coincide with an independently observed live failure.
// Only an error tree containing exclusively context leaves is pure cancellation.
func materialCycleHasLiveCause(err error) bool {
	if err == nil {
		return false
	}
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		for _, cause := range joined.Unwrap() {
			if materialCycleHasLiveCause(cause) {
				return true
			}
		}
		return false
	}
	if wrapped, ok := err.(interface{ Unwrap() error }); ok {
		return materialCycleHasLiveCause(wrapped.Unwrap())
	}
	return err != context.Canceled && err != context.DeadlineExceeded
}
