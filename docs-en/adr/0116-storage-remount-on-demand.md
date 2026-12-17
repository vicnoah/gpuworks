# ADR 0116: Outdated Mount Options of a Mounted Storage Are a Fact the Node Reports and a Check the Server Derives; a Remount Is Only Started by an Administrator, per Node

Date: 2026-12-03 · Status: proposed (GWKS-695; on 2026-12-03 the product owner chose option B: report that options are outdated, the server computes whether a remount is possible, and a manual one-shot remount follows, with no automatic remount); 2026-12-10 addition (decision 5: a peer model copy refused for a remount retries once, GWKS-1048), implemented with the fix

## Background

When the agent reconciles an NFS storage and finds the same export already mounted on the mount point, it adopts that mount (`reconcileNFS`) without comparing mount options. After an administrator changes a storage's `mount_options`, the new options apply only on nodes that had not mounted it yet. Nodes that are already mounted keep the old options, and the page still shows them as available, so nobody can tell that the new options did not take effect (found while investigating GWKS-514).

Unmounting and remounting automatically would cut off instances that are reading models, which the product owner does not accept. So three things are needed:

- show the administrator which nodes have outdated mount options;
- let the server decide, per node, whether it can be remounted;
- once the administrator confirms, remount on those nodes once.

## Decision

1. **The node reports the options it mounted with, an observed fact.**
   - There is one rule for adding defaults: `effectiveOptions` (today a private function of `storagemount` that adds `rw` and `noatime`) moves to `internal/storagerules` as `EffectiveMountOptions`. The agent's mount and the server's comparison both call it; neither keeps its own copy.
   - In its own mount record (`mountRecord` in the `storagemount` state file, one per path), the agent records the options it passed to `mount -o`, which is the result of `EffectiveMountOptions`.
   - The heartbeat's `proto.StorageStatus` gains `mount_options`, holding that record. The field is empty when the agent adopted a mount it did not make (one an operator made by hand, or one an older agent made).
   - The agent compares the options it passed, not the ones the kernel reports: the kernel adds defaults and rewrites aliases, so comparing those would report an unchanged storage as outdated.
2. **The server persists only this fact, and derives "outdated" from it.**
   - `storage_node_states` gains a typed column `mount_options`.
     - Its column comment names the source: the options the node reported passing to `mount -o` when the agent mounted it.
     - Its length comes from one constant: `storagerules` defines `MaxMountOptionsLen = 255` (the size of `storages.mount_options`), checked when a storage is saved, with the existing invalid-options code for anything longer. `EffectiveMountOptions` adds at most the default `rw,noatime`, so the new column's size is `MaxMountOptionsLen` plus the length of the defaults.
     - It is written only when the report changes, keeping the rule in `ApplyStorageStatus` that an unchanged report writes nothing.
   - The read model computes the wanted value from the storage's `mount_options` with `storagerules.EffectiveMountOptions`, compares it with the node's report character for character, and derives the check result, which is not stored. Both sides use the same function, so defaults cause no false reports: with empty storage options the wanted value is `rw,noatime`, and with `vers=4.1` it is `rw,vers=4.1,noatime`, exactly what the agent passes. The implementation has tests that both cases read `pass`.
   - Why the agent doesn't compare and report "outdated" itself:
     - the moment an administrator saves new options, the server can already derive that every node is outdated, without waiting for the next heartbeat;
     - if the administrator changes the options back, the conclusion disappears with it, and no stale "outdated" mark is left behind.
   - Why not keep it in server memory: in a cluster, a node's connection lands on one member only, and the read models other members compute would disagree.
   - This is the only new persisted fact in this ADR. Why it cannot be derived from existing data:
     - The current report carries no options: `StorageStatus` holds only the state, path, capacity and writability, and so does `storage_node_states`. The storage table holds only the wanted options, not the options a node actually mounted with.
     - The server cannot compute it from anything else either: the node's mountinfo is not reported, and even if it were, those are the kernel's options, which decision 1 already rules out for comparison.
     - Storing only a fingerprint (the agent reports a hash of the options it used, and the server compares it with a hash of the wanted options) still needs a column, so it saves no persistence. It also loses the `mounted` parameter, so the administrator cannot see what the node actually has mounted. And both sides would have to normalise byte for byte the same to avoid false reports, a constraint that is invisible and hard to test. The option string has a length limit (above), so storing it costs about as much as storing a fingerprint.
     - The problems with storing only the "outdated" conclusion are covered in the trade-offs below.
   - **Existing rows**: after the column is added, existing rows are empty and their check result is `skip` + `STORAGE_MOUNT_OPTIONS_UNKNOWN`.
     - An upgraded agent records the options of the storages it mounts itself from then on, so they can be compared at the next heartbeat.
     - For a storage already mounted before the upgrade, the agent's mount record has no options and the agent can only adopt the mount, so the result stays `skip` until the node mounts it again (a manual remount, the forced remount of a stuck mount, or a remount after the node restarts).
     - This `skip` allows a remount (decision 4), so an administrator can use one to make those nodes comparable.
3. **The check result is a code plus parameters (ADR 0067).** Each node row of a storage gains a check `mount_options`, whose status uses only the five `proto.Check*` values:
   - `pass`: the reported value equals the wanted value;
   - `warn` + `STORAGE_MOUNT_OPTIONS_OUTDATED`, with parameters `{mounted, wanted}`;
   - `skip`, with a code saying why it was not checked:
     - `STORAGE_MOUNT_OPTIONS_UNKNOWN`: the storage is ready, but the report is empty (the agent did not mount it) or the agent is too old to report it;
     - `STORAGE_MOUNT_OPTIONS_NOT_MOUNTED`: the storage is not ready on this node yet, so there is no mount to compare;
     - `STORAGE_MOUNT_OPTIONS_NODE_OFFLINE`: the node is offline and only its last report is known;
   - `na`: the check does not apply, because the storage is not an NFS mount the agent manages (a local storage, a shared directory, a node set to "use an existing mount").

   Outdated options don't change the node's storage state: the mount is still usable and stays `ready`, and scheduling goes on as before.
4. **Whether a node can be remounted is computed by the server, per node, and sent in the DTO**: a boolean `can_remount`, with a `remount_blocked` code when it is false. The front end only shows it and sends the request; it makes no judgement. It is true only when all of these hold:
   - the check result is `warn`, or `skip` with the code `STORAGE_MOUNT_OPTIONS_UNKNOWN` (a storage that is not mounted is mounted with the new options by normal reconciliation and needs no remount);
   - the node is online and its agent declares the capability `proto.CapStorageRemount` (`storage.remount`). The server checks it through `Deps.NodeCaps`, as the card checks' `canRecheck` does;
   - no unfinished instance on this node reads the storage.

   Query and scale:
   - reuse `store`'s `liveReads` (instances in an unfinished state, joined through `instance_model_files` to `model_files`), filtered on `model_files.storage_id = ?` and grouped by `instances.node_id`: one query per storage read model, never one per node;
   - a shared storage's files have a single row in `model_files`, with `node_id = 0` (ADR 0034), so the query adds `model_files.node_id = 0` and can use the partial index `idx_mf_shared_path(storage_id, path)`. `idx_mf` leads with `model_id` and cannot serve it;
   - the node cache rows of `nfs_cache` (`node_id ≠ 0`) are local copies that don't go through this mount, so they don't count;
   - the implementation posts `EXPLAIN QUERY PLAN` before and after the change. If it still scans the whole table, adding an index is decided separately and not presumed here;
   - the list page doesn't compute it; only the storage detail's node tab does.

   The server looks only at instances, to decide whether the button can be clicked; downloads, copies, receives and sends are judged by the agent in step 2 of decision 5.

   The codes when it is false:
   - `STORAGE_REMOUNT_NOT_NEEDED`: the check result is `pass`, `na`, or `skip` with the code `STORAGE_MOUNT_OPTIONS_NOT_MOUNTED`;
   - `STORAGE_REMOUNT_NODE_OFFLINE`;
   - `STORAGE_REMOUNT_AGENT_TOO_OLD`;
   - `STORAGE_REMOUNT_IN_USE`, with the instance count as a parameter.
5. **A one-shot remount.**
   - A new endpoint `POST /api/v1/storages/{id}/remount` requires administrator rights:
     - the body is `{node_uuids: [...]}`, decoded strictly per ADR 0114. An empty list, a duplicate entry or more than 256 entries is answered 400 `FIELD_INVALID` with its existing parameters `{field, detail}`: `field` is `node_uuids`, and `detail` says whether the list is empty, has a duplicate or has more than 256 entries;
     - a storage that doesn't exist is answered 404 `NOT_FOUND`. The listed nodes get one result each: a node that doesn't exist gets `NOT_FOUND`, and a node this storage doesn't apply to gets `STORAGE_REMOUNT_NOT_APPLICABLE` (`internal/server/messages`) and no RPC;
     - the route is added to the full route inventory;
     - the RPC goes out through the existing `CallNode`; in a cluster the member that holds the node's connection forwards it, the same path `storage.probe` takes.
   - For each node, the server recomputes decision 4 from the latest database data (not from a read-model snapshot), and sends the RPC `storage.remount {storage_id}` only to nodes that still qualify.
   - It returns one result per node: a code plus parameters, `remounted` on success.
   - **The agent's gate.** Existing users all register with the agent's `storageRuntime`, not through `storagemount`'s call key: instances through `engine.StorageUsers`, downloads through `dlMu`, receives through `modelSyncs`, sends through `pathUses`. So the gate lives in `storageRuntime`, one per mount point, with its own lock (ADR 0066), and adds no field to `NodeRuntime`.
     - Every user passes the gate before it registers: instance creation before it binds the model directory, and downloads, storage copies, and peer receives and sends before they start. Passing takes a shared hold, released once registration is done.
     - A user passes the gate before it takes its own registration lock (`dlMu`, `syncMu`, the engine's lock), and never waits at the gate while holding one. Step 2 calls `inUse` under the exclusive hold, which takes those locks; done the other way round, a download holding `dlMu` while it waits at the gate would stall the remount for the whole bound and then fail it for no reason.
     - The engine's seam is an injected function `EnterStorage(path) (release, error)`, called only before a new container is created (including a new container replacing an existing instance's). Containers that already exist are already counted in use by `StorageUsers` and don't pass the gate again.
     - A remount takes the exclusive hold and keeps it until the mount is done.
     - While the gate is closed, a new user waits for at most the remount's bound: once the gate is closed, steps 2 to 5 are each limited by one mount timeout (the trial mount and its unmount, the unmount of the original mount, the new mount), four mount timeouts in all (80 seconds when the agent passes 20), derived from the same `MountTimeout`. If it still can't pass, it fails at its entry point with the code `STORAGE_REMOUNTING` (`internal/proto`), which is retryable:
       - instance creation uses it as the `RuntimeFailure` code, and deployment reconciliation retries;
       - downloads, copies and receives use it as the transfer error code, and their own retries handle it. (Revised 2026-12-04: downloads and storage copies don't wait at the gate; see the `STORAGE_REMOUNTING` row in decision 7.)
       - The retry of a peer model copy (added 2026-12-10, GWKS-1048): when the source node's send or the target node's receive cannot pass the gate and refuses with `STORAGE_REMOUNTING`, the row stays `syncing` with the code `STORAGE_REMOUNTING`, and the copy tries once more from the same source, in the same retry loop as a busy relay. If the very next attempt is refused for a remount too, the row ends (`download_required`): `PEER_SOURCE_UNAVAILABLE` when the source refused, `PEER_TARGET_STORAGE_UNAVAILABLE` when the target did, with the reason parameter `reason=remounting`. Each attempt has already waited the remount's bound at the gate, so the total is bounded, and there is no setting for it. "In a row" is a count inside that loop: an attempt that ends any other way (a busy relay, for example) starts it again. Only model copies meet this refusal: a peer image copy reads and writes the runtime's local storage, which has no storage gate.
   - **Serialised with reconciliation and stuck recovery.** The remount is a method of `storagemount.Manager`, `Remount`, which holds `recMu` like `Reconcile` does, and then `forceMu` (the same order stuck recovery inside reconciliation uses: `recMu` before `forceMu`). Stuck recovery runs only inside `Reconcile`, so these two locks guarantee that between the unmount and the new mount, the 30-second reconciliation cannot mount the share itself and so stack a second mount or mark the storage failed.
     - Cost: during a remount, reconciliation of every storage on this node waits for it to finish, for at most the remount's bound (below). A remount is a rare manual action, so that is acceptable.
     - A lock per mount point is not used: reconciliation runs storages concurrently, so the lock would have to be threaded through `reconcileOne`, stuck recovery and the unmount of storages no longer listed, a large change whose only gain is not blocking other storages' reconciliation.
     - `Remount` takes these two locks before it closes the gate, so waiting for the locks doesn't count against users' wait. If it can't get them within one mount timeout, it answers `STORAGE_REMOUNT_BUSY` (`internal/proto`), leaves the gate open and the mount alone. `recMu` and `forceMu` are plain `sync.Mutex` today and can't time out, so they become locks that can (a channel with capacity 1, for example), which `Reconcile` and stuck recovery use as well. While a stuck recovery is running (it holds `forceMu`, for up to several mount timeouts), `STORAGE_REMOUNT_BUSY` is the expected answer, and the administrator retries later.
     - `storageRuntime` provides the gate through an injected function: `Remount(ctx, spec, hold)`, where `hold(path) (release, error)` closes the gate and checks in-use again, returning an error when in use. `storagemount` does not depend on `app`.
   - On receiving the RPC, the agent works in this order, and each step that fails leaves the original mount usable:
     1. It takes `recMu` and `forceMu`, then the mount point's gate exclusively. Users that registered before this are all counted in step 2; users after it wait.
     2. It checks "in use" again (`storageRuntime.inUse`: instances, downloads, copies, receives, sends; the agent's view is authoritative). If in use, it refuses with `STORAGE_REMOUNT_IN_USE` and leaves the mount alone. When the engine can't yet tell which instances this node has (`StorageUsers` not settled), that counts as in use, and the remount is refused too.
     3. It trial-mounts the new options on a temporary directory (reusing `Probe`). If the trial fails, it refuses with the trial's reason code and leaves the original mount alone.
     4. It unmounts the original mount. If that fails (busy, for example), it answers `STORAGE_REMOUNT_UMOUNT_FAILED` and the original mount stays.
     5. It mounts with the new options. If this step fails, the storage becomes `failed` on this node (with the mount failure's reason), and normal reconciliation retries with the new options every 30 seconds after that. It does not fall back to the old options: the configuration is the wanted state, and a fallback would only hide the drift. Step 3's trial mount already catches most such failures.
     6. It updates the mount record, opens the gate, and reports its status at once.
   - **Racing a new deployment.** A new instance may be scheduled onto the node after the server decided a remount is possible but before the agent runs it:
     - an instance registered before step 1 makes step 2 find the storage in use, and the remount is refused;
     - one that arrives after step 1 waits at the gate for the remount to finish, then starts as usual, by which time the mount point holds the new mount;
     - one that waits past the remount's bound fails with `STORAGE_REMOUNTING`, and deployment reconciliation retries it.
   - Scheduling does not avoid a node because its options are outdated (decision 3), nor while a remount is in progress: that window lasts one mount, and the wait at the gate absorbs it.
6. **No automatic remount**: when reconciliation finds outdated options, it only reports them and unmounts nothing. The forced remount of a stuck mount (`stuck.go`) is unaffected. It remounts with the currently configured options, so it clears outdated options as a side effect. It runs inside `Reconcile` and holds `recMu` and `forceMu`, so it excludes a manual remount (decision 5). The implementation has a test: a fake mount command inserts a concurrent `Reconcile` between the unmount and the mount, and exactly one mount is left at the end.
7. **Codes and where they live.** The same change adds the en/zh copy.

   | Code | Home | Use |
   |---|---|---|
   | `STORAGE_MOUNT_OPTIONS_OUTDATED`, `STORAGE_MOUNT_OPTIONS_UNKNOWN`, `STORAGE_MOUNT_OPTIONS_NOT_MOUNTED`, `STORAGE_MOUNT_OPTIONS_NODE_OFFLINE` | `internal/server/messages` | results of the `mount_options` check, derived by the server |
   | `STORAGE_REMOUNT_NOT_NEEDED`, `STORAGE_REMOUNT_NODE_OFFLINE`, `STORAGE_REMOUNT_AGENT_TOO_OLD` | `internal/server/messages` | why `can_remount` is false |
   | `STORAGE_REMOUNT_NOT_APPLICABLE` | `internal/server/messages` | a node in a remount request that this storage doesn't apply to |
   | `STORAGE_REMOUNT_IN_USE` | `internal/proto` | shared by the server's `can_remount` and the agent's refusal |
   | `STORAGE_REMOUNT_UMOUNT_FAILED`, `STORAGE_REMOUNT_BUSY`, `STORAGE_REMOUNTING` | `internal/proto` | produced by the agent |
   | `CapStorageRemount = "storage.remount"`, `RPCStorageRemount` | `internal/proto` | capability and RPC name |
   | `STORAGE_REMOUNT_PROBE_FAILED`, `STORAGE_REMOUNT_MOUNT_FAILED` | `internal/proto` | produced by the agent (added 2026-12-04): the trial mount of step 3 or the new mount of step 5 of item 5 failed. Params `{reason, detail}`; `reason` is a storage reason code (such as `unreachable` or `permission_denied`), shown with the existing storage-reason copy |
   | `STORAGE_REMOUNTING` for downloads and storage copies | `internal/proto` | added 2026-12-04: downloads and storage copies do not wait at a closed gate. The task goes into the queue of tasks waiting for a storage, reports `pending` with transfer error code `STORAGE_REMOUNTING`, and is retried by the storage check the remount asks for when it ends (after a failed remount it goes on on the old mount). Reason: these users register inside `OnStateSync`/`OnStateUpdate`, and state sync is synchronous; waiting up to four mount timeouts at the gate would hold up every other state update on the node. Instance creation and transfers in and out between nodes still wait as item 5 says |

## Trade-offs

- **Persist the reported value, or persist the conclusion**: persisting the conclusion saves a column and a comparison, but after a save it waits for the next heartbeat to update, and changing the options back leaves a stale conclusion. The reported value is a fact and the conclusion changes with the configuration at once, at the cost of one column.
- **Compare the options the agent passed, or the ones the kernel reports**: the kernel's options are more complete, but its defaults change between kernel versions, so they cannot be compared reliably. Comparing only what the agent passed gives no conclusion (`skip`) for mounts the agent did not make; such nodes can still be remounted.
- **The server's `can_remount` against the agent's "in use"**: the server looks only at instances; the agent also looks at downloads, copies, receives and sends, and decides under the gate's exclusive hold. The server's view decides whether the button can be clicked; the agent's view keeps the remount safe. When they disagree, the agent wins and the result carries its code.

## Consequences

- The storage detail's node tab shows a notice and a "Remount" action for nodes with outdated mount options; whether the action is available is computed by the server.
- Docs: [Storages](../how-to/storages.md) says that a mount-option change applies only to new mounts and that nodes already mounted need a remount; the [API reference](../reference/api.md) gains the remount endpoint and the node rows' check field.
- Migration: `storage_node_states.mount_options` is added as a column, with migration tests for idempotence and rollback. Existing rows are empty and read as `skip`.
- Older agents don't report `mount_options` and don't declare `storage.remount`: their check result is `skip`, and they cannot be remounted, with the reason `STORAGE_REMOUNT_AGENT_TOO_OLD`.

<!-- translation-source-sha256: fb826eb7ff5be68cd446e2ad0229517888924fd1adba51e6d22f3710457bace7 # ADR 0116: Outdated Mount Options of a Mounted Storage Are a Fact the Node Reports and a Check the Server Derives; a Remount Is Only Started by an Administrator, per Node -->

<!-- translation-source-sha256: c4732ec7d5b4de62f4cecb1f7bb013b793527331a47e68857d14b1255267b0b4 ## Background -->

<!-- translation-source-sha256: 2e68e91d7cf5a1d9f90089eece3fcc1ed605dc6664f00de99946847b30237f36 ## Decision -->

<!-- translation-source-sha256: fec9f6396e197fe0406f8214f7059af2a90f9909e7ce55d240f958c72fb4ebdc ## Trade-offs -->

<!-- translation-source-sha256: e7b05c358ab5be8e2b7dc3714edefe68ec56a9807325ac4336d72093e62fe421 ## Consequences -->
