# ADR 0115: Material Replication Takes One Membership Grant per Group of Files, Committed in the Same Transaction as That Group's Receipts

Date: 2026-12-03 · Status: Accepted, implemented (GWKS-455). On 2026-12-03 the product owner accepted the direction "material replication grants per group, no longer once per file", and decided that this ADR is implemented before the enterprise installer's per-step progress design (ADR 0043 in the enterprise repository), which depends on decisions 1 and 5 of this ADR. This ADR gives the concrete design; it was implemented after review, and the few places where the implementation differs are listed under "Implementation status".

## Background

**What material replication does**

Each member of a control-plane cluster copies its material inventory (the files outside the database that `InspectRequiredMaterials` lists; see "Material Proof" in `CONTEXT.md`) to the other members, verifies it byte for byte, then publishes its manifest (`internal/server/app/material_replication.go`, `replicateRequiredMaterialsObserving`). For each other member, `replicateMaterialInventoryToPeerWithYield` (`material_replication_batch.go`) handles files in groups:

- Group bounds: at most 32 files (`materialBatchLegacyCount`) and at most 8 MiB (`maxMaterialBatchBytes`).
- Files the peer does not have are uploaded one by one (`POST` of a replica); once a group is uploaded, one batch read (`POST .../batch`) reads back all its bytes for verification (`flush`).
- Files the peer already has (a local receipt, or a replica the peer registered) are verified a group at a time with one batch read (`flushMaterialReceiptHintsWithYield`).
- Once verified, the (file, holder) pairs of the group that have no receipt yet are written to `material_remote_receipts`, one transaction per group (`RecordMaterialRemoteReceipts`).

**One grant per file**

On both paths above, after the bytes are verified and before receipts are written, `requireCurrentMaterialPeer` is called once per file (`material_replication_batch.go:46` in `flush`, `:103` in `checkPeer`). It is a complete `GrantClusterMembership` (`store/cluster_membership.go`, `store/zz_ha_dqlite_only.go`):

1. observe the database's member list once;
2. one replicated write transaction: read the maintenance phase and this member's admission, increment this member's `material_grant_sequence`, read every admission;
3. observe the member list again; it succeeds only if the two observations agree.

It then checks that the target member's (ID, key fingerprint, enrollment origin) tuple is still in the list. A file that already has a receipt is granted just the same; no row is written afterwards.

**Measured numbers** (three-member container install, 96 CPU busy loops, load 92–131)

- One joining member completed 822 membership grants in about 10 minutes. 92 came from candidate material proofs (one per proof, already the multi-source `GrantClusterMembershipKeys`); the other ~730 were the per-file grants of material replication.
- Each grant took 0.30 s (p10), 0.49 s (p50), 0.91 s (p90), 1.83 s at most; 457 s in total.
- The database main loop was up to 7.8 s late.
- In the same run, the two members with logs made only 0 and 15 receiver-side grants for private material requests (`private_material_grant`, one per HTTP request); another run of the same batch made 13 and 24.
- Step 5 of the enterprise installer waits for this round of replication, so under load it ran past the installer's 15-minute total (step 5 took 5:24–10:59 at load 43).

**Where the design came from**

Per-file grants have no ADR. They come from commits of cluster material replication on a development line (10249c9b1, 77f3475a6, and 20003e24c for the merged receipt transaction), later squashed into bc95d5caf on the mainline ("Serve a cluster member: enrollment, material proof and business generations"); the reasons are written only in their commit messages:

- "Full byte verification and current member authority precede every receipt" (when readback moved to the batch protocol);
- when receipt writes were merged into one transaction, "do not coalesce membership grants, that would weaken business admission evidence", keeping "every original per-file fresh grant";
- so that consecutive grants in a group do not starve the renewal of the material proof, each file's grant yields first (`beforeWarmBatch`, sharing the original 2-second wait allowance across the group).

A development line of the same period had another implementation that never reached the mainline (2026-10, `RecordVerifiedMaterialRemoteReceipts`): one grant per group, with the grant, the exact peer check and the receipt writes in one write transaction. It rejected "grant first, then write the receipts in another transaction", because a revocation of the peer could fall between the two. The mainline's cluster material replication was taken from a development line without that change, so it still grants per file. Decision 1 of this ADR is that implementation's design.

**What is already grouped or combined**

- Byte verification is already per group: one batch read covers up to 32 files (up to 128 on the proof side after negotiation).
- Receipt writes are already per group: one transaction per group (`RecordMaterialRemoteReceipts`, at most 32 rows).
- The candidate proof's source grants are already combined: one `GrantClusterMembershipKeys` covers every source.
- The receiver grants once per HTTP request (`authorizeEnrollmentMember` → `GrantClusterMaterials`), and one batch read is one request.
- Only the sender's membership check before writing receipts is still once per file.

## What the per-file grant guarantees

Taken apart, here is what happens to each guarantee with one grant per group:

1. **Receipts are written only for current members.** A (file, holder) receipt is written only while the sender is still admitted, its writes reach a majority, the maintenance phase is `serving`, and the holder's tuple is still in the list. Today: the last grant of a group and the receipt transaction are two transactions, and a holder revoked between them still gets its receipts written; the 31 earlier grants of the group do nothing for this, as they all come after the same byte verification and before the same receipt transaction.
2. **Byte verification precedes receipts.** A group's bytes are read back at once, and only then are the grants taken and receipts written. This does not depend on the number of grants.
3. **When a revoked peer is noticed.** Uploads happen before `flush`, and `flush` runs only once a group is full; so today, when a peer is revoked in the middle of a group, the rest of the group's uploads still go out, and the revocation is noticed at the first grant of `flush`. Per-file grants never narrowed the window for sending private bytes to a revoked member to one file; it has always been one group.
4. **The receiver's gate.** Private bytes are answered only after the receiver has made a fresh majority write for the requester (the comment on `GrantClusterMaterials`: a read-only admission check can succeed while the majority is lost, and a same-value UPDATE can be optimized away by SQLite). This is on the receiver and does not depend on how many grants the sender takes.
5. **The final check before publication.** Publishing a manifest (`PublishMaterialManifest`) takes its own grant and checks that every verified member is still current. This does not depend on the number of grants within a group.

So within one group, the 2nd to 32nd grants add nothing beyond item 1, and item 1 itself has a gap.

## Decision

1. **One grant per group, committed in the same replicated write transaction as the group's receipts.**
   - A new store method `RecordVerifiedMaterialRemoteReceipts(ctx, expected, localKey, peer, receipts)` replaces `requireCurrentMaterialPeer` and the `RecordMaterialRemoteReceipts` that follows it in `material_replication_batch.go`. `peer` is the exact `ClusterTransportMember`. In order:
     1. observe the member list once (`observeLiveClusterMembers`, with the existing per-observation bound `clusterMembershipObserveTimeout`, 1.5 s);
     2. one replicated write transaction (`servingClusterWriteTransaction`, see the last item of this decision):
        - read the maintenance phase, the cluster identity and this member's admission (`readClusterMaterialGrantInput`); refuse if the identity differs;
        - increment this member's `material_grant_sequence` (`grantClusterMaterials`, the same increment and readback as today's grant);
        - read every admission (`readClusterTransportGrantSnapshot`), bind them to the list from step 1 (`bindLiveClusterAdmissions`), and require exactly `peer`'s tuple in the result;
        - write the group's receipt rows that do not exist yet, read back all of the group's receipts, and refuse if a size differs from the one recorded before;
        - read the admissions again; the authorization revision and `peer`'s admission must not have changed;
        - this member's admission and the maintenance phase must still be the values of the grant (`requireClusterMaterialGrantRecordedAndPhase`);
     3. after the commit, observe the member list again (same bound); it succeeds only if it agrees with step 1.
   - If any step fails, the whole transaction rolls back: no receipts, and no increment.
   - **Membership cache.** Today every successful `GrantClusterMembership` calls `rememberConfirmedMembership`, keeping the confirmed list in memory; the member channel's `memberRouteKey` (`cluster_session_route.go`) reads it between grants (`ConfirmedClusterMembership`). The new method does not go through `GrantClusterMembership`, so after step 3 succeeds it also calls `rememberConfirmedMembership` with the list bound in step 2 (the same `[]ClusterTransportMember` that `GrantClusterMembership` returns); on failure it does not, as today. The cache is therefore refreshed as often as before even though there are fewer grants.
   - It is called even when every file of the group already has a receipt, writing no rows: membership is confirmed per group, whether or not there are new receipts.
   - The transaction goes through `servingClusterWriteTransaction`, which the writer guard checks, like today's receipt transaction, and not through the exempt `membershipWriteTransaction`. Reasons:
     - The comment on `withoutWriterGuard` says that the material facts a member records while serving (replicas, receipts, manifests) are all checked, and the exemption is kept for writes that decide membership; receipts are still the former.
     - The exemption exists so that a member can ask through a grant whether it is itself still admitted and get a refusal as the answer. That is not needed here: if this member has been revoked, the guard refuses the write and closes this member along the same path as a refused receipt write today, with the same outcome as a refused grant.
     - Incrementing this member's `material_grant_sequence` is a real replicated write inside a checked transaction too, so the layer that proves majority confirmation is unchanged.
     - So the inventory of `TestStoreHasNoUnreviewedWayAroundTheGuardedPool` (`store/replicated_writer_test.go`) does not change: there is no new exempt caller.

2. **Group bounds stay as they are.** Still 32 files and 8 MiB, the same as the batch read and today's receipt transaction. A single file over 8 MiB is a group of its own, as today. The 128 negotiated on the proof side is not used here: how long one transaction writing 128 receipt rows takes on slow storage has not been measured.

3. **Failures and retries: the same rule as `GrantClusterMembership`.**
   - When an attempt gets no answer (`GrantInterrupted.Unanswered`: no leader found, a lost connection, an observation timeout, two observations that disagree; that is, every case in which the commit outcome is unknown), steps 1–3 are redone as a whole until they succeed, a conclusive answer arrives, or `ClusterMembershipGrantTimeout` (5 s) is used up. This is the same redo rule as today's per-file grant (`observeAndGrantClusterMembership`).
   - Redoing is safe because the sequence only increases, so one extra increment of a commit that did happen is harmless (the same reason as in the comment on `observeAndGrantClusterMembership`), and a receipt insert does nothing on a primary-key conflict, with sizes checked on readback.
   - A conclusive answer (this member or the peer refused, the maintenance phase changed, the caller canceled) is not redone and is returned as is. If the 5 s pass without success, the last error is returned. In both cases this round of replication fails and the manifest is not published; receipts already committed may remain. Receipts are only planning hints (the comment in `store/material_receipt.go`); the next round still verifies byte for byte, and the check in item 5 of "What the per-file grant guarantees" still runs before publication.
   - The 2026-10 development-line implementation (see Background) did not redo after an unknown commit outcome. This ADR does not keep that: the mainline has since set the redo rule above for membership grants, there is no reason for two rules on the same transaction, and under load leader changes are frequent, so not redoing would fail the whole round and start it over.
   - Error classes: a peer missing from the list or with a changed admission returns "material member changed", as `requireCurrentMaterialPeer` does today; a maintenance phase other than `serving` is `ErrMaintenanceNotServing`; this member having been revoked is the writer guard's refusal (last item of decision 1). Handling above is unchanged.

4. **Yielding to renewal.**
   - A group whose batch read succeeds: `beforeWarmBatch` is called twice, before the batch read (as today) and before the group's grant; no longer once per file within the group. The two calls share the original wait allowance (`materialReproofInterval`).
   - A group whose batch read fails and falls back to probing or uploading file by file (`recheck`): keeps today's yield before each file. Each fallback file has its own probe or upload request, and each request is a fresh majority write on the receiver (the comment above `flushMaterialReceiptHintsWithYield`, `TestMaterialWarmBatchYieldFailedHintsYieldBeforeEachFallback`); how those writes contend with renewal is not changed by this ADR. Files verified on the fallback path are still collected, and their receipts are written by one group grant at the end of the group.

5. **The cluster-wide receipt count can be read remotely.**
   - A new exported function `ReadRemoteMaterialProgress(ctx, expected, provider, providerKey, requesterKey, databaseName, dial)` runs in the same remote read-only snapshot as `ReadRemoteClusterMaterials` (`cluster.ReadRemoteExistingReadSnapshot`), with the same member discovery and admission check (`readClosedClusterDiscovery`), and returns two numbers: the number of source members with a published manifest (bound members with a row in `material_manifest_records`, at most the number of members) and the total number of rows in `material_remote_receipts`.
   - It does not reuse `readClosedClusterMaterials`: that one requires exactly three voters, each with an enrollment origin, and all three manifests, and refuses otherwise (`store/remote_cluster_materials.go`); during the install's start step the manifests are not complete yet, and members may not be voters yet. The new function only requires the requester to be among the bound members and the maintenance phase to be `serving`; incomplete manifests and any member role are accepted.
   - Each read takes two barriers on the leader (one `ReadQuorumProof` before and one after the snapshot). How often to read is the caller's choice; the enterprise installer reads every 30 s (ADR 0043 in the enterprise repository).
   - The signature of `ReadRemoteClusterMaterials` does not change: the enterprise repository compiles against a pinned open-source version, and changing the signature would force both sides to change at once.
   - It is a count over an existing table; no table, column or persisted value is added. The enterprise installer uses it to tell whether material replication is moving (ADR 0043 in the enterprise repository).

6. **Grant diagnostics label this kind separately.** The purpose label in `clusterBeginDiagnosticTimings` gains `material_receipt_grant`, alongside `transport_admissions` and `private_material_grant`, so this kind of grant can be counted on its own in the `cluster grant diagnostic` log.

## Out of scope

- **The receiver granting once per connection**: HTTP connections between members use keep-alive and can outlive a revocation; the receiver's fresh majority write per request is the gate for private bytes (item 4 of "What the per-file grant guarantees"). Receiver-side grants measured only 0–24 per member and are not the bottleneck.
- **Grants of candidate proofs and of manifest publication**: already one per proof and one per publication.
- **Changing what a receipt means**: a receipt is still a planning hint, not proof that the holder has the bytes, and it authorizes nothing later.

## Trade-offs

- **Grant once, then write the receipts in another transaction**: keeps today's gap (item 1 of "What the per-file grant guarantees"); a revocation of the peer can fall between the two transactions.
- **Cache a grant's result briefly and reuse it across groups** (as the member channel's `memberRouteKey` in `cluster_session_route.go` does with `ConfirmedClusterMembership`): when the majority is lost, the cached result would still let receipts be written, and writing them is itself a replicated write that would then fail; reuse saves only this one observation, which is not worth a second "how old is acceptable" rule.
- **One grant per peer** (one grant per other member per round): a peer revoked midway is noticed only at the end of the round, and one grant could cover thousands of receipt rows, with no bound on the transaction's size or duration.
- **Raise the group to 128**: see decision 2. Decide separately if, once implemented, a group's transaction is measured fast enough.

## Consequences

- The number of grants in one round falls from "number of files" to "number of groups". Estimated from the run above, about 730 becomes about 25 (an estimate, not measured).
- Receipts get one more guarantee than today: they are committed in the same transaction as the check that the peer is still a current member.
- A peer revoked in the middle of a group is noticed at the end of that group, as today (item 3 of "What the per-file grant guarantees"); after that, none of its receipts are written and nothing is published.
- Each group's transaction is larger than one grant today: up to 32 more receipt rows written, two more reads of the admissions and one of the receipts. It is still bound by the 5-second cap on every write transaction (`clusterTransaction`). That cap does not vary with the storage tier; how long one group's transaction takes on `slow-storage@200ms` has not been measured, see the last item of "Tests".
- Tests that rely on per-file grant counts or per-file yields change their expectations. These are rule changes; the implementing merge request states, one by one, what changed and why:
  - `material_warm_hint_before_proof_test.go` ("seed+proof+hint+2 per-file grants");
  - `material_warm_hint_contract_test.go:131` ("real seed/hint+2 perfile grants", sequence 4) and the other sequences in the same test that count per-file grants;
  - `material_warm_batch_yield_test.go`: `TestMaterialWarmBatchYieldChecksBeforeEveryFreshGrant` and the other cases with per-file yields on the success path become two yields per group; `TestMaterialWarmBatchYieldFailedHintsYieldBeforeEachFallback` stays unchanged (decision 4);
  - `material_warm_wait_budget_test.go` (the number of yields sharing the wait allowance);
  - `material_receipt_hints_dqlite_test.go`.
  - The inventory in `store/replicated_writer_test.go` does not change (decision 1).
- Code comments to change at the same time: `material_replication_batch.go:16-18` ("each receipt still follows its own fresh check of the exact admitted peer") and `store/material_receipt.go:13` ("callers must retain each file's fresh authorization before this transaction").

## Tests

All deterministic, with no wall clock; dqlite cases carry the `linux && dqlite` tag and use the in-process real-cluster fixtures (`newCandidateRemoteSetFixture` and others), with no stand-in for the replicated writes.

- **Grant counts**: 33 cold files (two groups) → the sender's `material_grant_sequence` rises by exactly 2 and there are 33 receipts; 32 warm files that all have receipts → rises by 1, no rows written; 32 warm files, half without receipts → rises by 1, 16 rows written. Assertions are on the final values of the admission and the receipt table, not on call counts.
- **Revocation within a group**: revoke the peer after the batch readback and before the group grant (the fixture commits a real revocation) → no receipts for the group, the sequence is unchanged, replication returns "peer changed", nothing is published.
- **Sender revoked** → no receipts for the group and the sequence is unchanged; the error is the writer guard's refusal (`errors.Join(ErrBusinessWritesClosed, ErrClusterAdmissionRejected)`) rather than only the grant's `ErrClusterAdmissionRejected`; the guard's `refused` callback runs once (the test injects and counts it), and the member closes, as when a receipt write is refused today.
- **Maintenance phase not `serving`** → as above, `ErrMaintenanceNotServing`.
- **Membership cache**: after a successful group grant, `ConfirmedClusterMembership` returns the list it bound; after a failed one the cache keeps its previous value.
- **List changed across the commit** (the fixture changes a member's role after the commit) → error, nothing published, receipts may remain; the next round verifies again.
- **Interrupted commit**: with the existing commit fault injection (as in `material_manifest_commit_fault_dqlite_test.go`), assert one complete redo, no duplicate receipt rows, and at most one extra increment.
- **Size contradiction**: an existing receipt whose size differs from the group's → the whole transaction rolls back.
- **Yielding**: a proof renewal that starts after a group's batch read → the group grant yields to it first; the two yields share one allowance and do not add up to two.
- **Remote count**: read the total receipt count and the published manifests back through a real remote read-only snapshot; a requester that is not admitted → refused, as with `ReadRemoteClusterMaterials`.
- **Diagnostic label**: with debug logging on, the group grant's transaction carries `purpose=material_receipt_grant`.
- **Fallback yields**: `TestMaterialWarmBatchYieldFailedHintsYieldBeforeEachFallback` is not changed and must still pass.
- **Remote count with partial manifests**: only one source has published a manifest and one member is not a voter → `ReadRemoteMaterialProgress` answers normally (1 source); in the same situation `ReadRemoteClusterMaterials` still refuses.
- **Regression**: a three-member install under load (with the enterprise installer), comparing per-purpose counts in `cluster grant diagnostic` and the duration of one round of replication, before and after.
- **Transaction duration on a slow tier**: on a three-member install at `slow-storage@200ms`, take each group transaction's duration from the diagnostic log with `purpose=material_receipt_grant`. If p99 exceeds 2.5 s (half of the 5 s cap), come back to this ADR to decide the group bound for that tier, rather than quietly shrinking it in code.

## Doc changes

- `docs/adr/README.md` and `docs-en/adr/README.md`: one row for this ADR.
- `docs-en/adr/0115-material-receipts-share-one-grant-per-group.md`: this page's translation, with the source hash recorded.
- [Control-plane cluster](../explanation/control-plane-cluster.md) needs no change: it describes how members behave when replication fails and does not state grant counts; the behaviour is unchanged. If the implementation changes any behaviour stated there, that page and its translation change in the same merge request.

## Implementation status

Implemented; the implementation and its tests are one merge request. The enterprise installer (ADR 0043 in the enterprise repository) is implemented only after the enterprise repository follows the pinned open-source version.

- The group grant is `store.RecordVerifiedMaterialRemoteReceipts`, which shares one redo loop (`repeatInterruptedClusterGrant`) with `GrantClusterMembership`. `requireCurrentMaterialPeer` in `material_replication_batch.go` is removed; `RecordMaterialRemoteReceipts` had no other caller and is removed as well, its validation moved into the new method.
- Grant count (deterministic test `TestNativeMaterialReceiptsShareOneGrantPerGroup`, three real voters): for an inventory of 344 files sent to one member, the sender's own grants in the inventory part (`replicateMaterialInventoryToPeer`) fall from 344 to 11, cold and warm alike. In a round of replication, the `GrantClusterMembership` after each peer and the grant at publication are unchanged, so a round makes 11 plus one per peer plus one at publication (previously 344 plus the same). Sent to two peers, the inventory part makes 22; that is extrapolated by the same arithmetic, not measured separately. The before/after comparison of a three-member installation under load (the regression item under "Tests") and the transaction duration on `slow-storage@200ms` are not measured in this merge request.
- Three differences from how "Tests" is written:
  - The sender's `material_grant_sequence` is also incremented by the receiver's grant for each request (the receiver increments the requester's admission), so "exactly +2" is measured on the sender's own grants: the sequence's advance less the number of requests the receiver received.
  - A membership list that changes across the commit is "no answer" under decision 3 and is redone whole: when the change settles quickly the redo succeeds and the sequence advances once more; when it never settles the call is redone until the caller cancels or the 5 seconds run out, returns the membership-changed error, and the committed receipts remain. Both are tested.
  - `ReadRemoteMaterialProgress` counts a manifest pointer as published only when its source key matches that member's current key and the cluster ID; a pointer left under the same ID by an earlier holder does not count.
- Yields: for a group whose batch read succeeds, the second yield comes after the batch read and before the files are accepted one by one; the group grant follows right after the files are accepted. When uploads are still waiting for their readback, that readback and its grant come before the group grant, the same order as before.
- Existing tests whose expectations changed (rule changes): warm33 in `material_receipt_hints_dqlite_test.go` goes from 35 grants to 4 (2 receiver reads + 2 groups); `material_warm_hint_before_proof_test.go` from 5 to 4; in `material_warm_hint_contract_test.go` the shared-budget, partial-bytes and no-yield sequences each lose the per-file grants for one group grant, and shared-budget goes from 3 yields to 2; in `material_warm_batch_yield_test.go`, `TestMaterialWarmBatchYieldChecksBeforeEveryFreshGrant` goes from 35 yields to 4, the successful group of `TestMaterialWarmBatchYieldAtFullByteLimit` from 3 to 2, and `TestMaterialWarmBatchYieldRenewalStartingAfterFirstCheck` is rewritten as `TestMaterialWarmBatchYieldRenewalStartingDuringBatchRead` (a renewal that starts during the batch read is yielded to before the group grant); in `material_warm_wait_budget_test.go`, `TestMaterialWarmWaitBudgetRepeatedValidRenewalsAndNextGroup` now starts the second renewal after the batch read, with both yields sharing the allowance, and goes from 6 hooks to 4. `TestMaterialWarmBatchYieldFailedHintsYieldBeforeEachFallback` and the inventory in `store/replicated_writer_test.go` are unchanged.

<!-- translation-source-sha256: f8a2086c650f0d524d1b79b68a6030dae4ac472a95b436860fd4531916dda093 # ADR 0115: Material Replication Takes One Membership Grant per Group of Files, Committed in the Same Transaction as That Group's Receipts -->
<!-- translation-source-sha256: e816d19dd24c65ce354b3bb0caa4f2904300a04689a357340dcb1ec4a2163278 ## Background -->
<!-- translation-source-sha256: e2075f324cc9ccd0183e60b49c4579275d6ca83e19375eebcbb158dad258a913 ## What the per-file grant guarantees -->
<!-- translation-source-sha256: c512ae9071ac818ef1cee73cb7fac76ee2014ac98bda2ff4f82601c33795a5e3 ## Decision -->
<!-- translation-source-sha256: 6923441d0bf81a1c50e3264f9cc9afabf689f2892f74544f66a144ddb29cddd4 ## Out of scope -->
<!-- translation-source-sha256: 778a1b95dfa63b8de2b17abf95b56bdea9943b5ae225dcbd0b8cabce0563dd22 ## Trade-offs -->
<!-- translation-source-sha256: 3008417c712578cb27ad958a4ec3638dee8740079a5268376abb3fc2b4e033d5 ## Consequences -->
<!-- translation-source-sha256: 021c3a2bf31f4965ed56da3e08eb9b6456667690b64437bb90ec4da725a91e0c ## Tests -->
<!-- translation-source-sha256: 172def2c9677ff093533e2afa99dc23a0fd8f83e6153bb4bdf640b606d59f41a ## Doc changes -->
<!-- translation-source-sha256: 9b3aa93700e79418250d31fddb57a6e7b51ae692e71d0a35c83fa5bfecad2655 ## Implementation status -->
