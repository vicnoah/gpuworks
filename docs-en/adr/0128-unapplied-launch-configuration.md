# ADR 0128: Record When the Launch Configuration Changed, Derive "Instances Still Run an Earlier Configuration" from It, and Let an Edit with No Changes Restart Lagging Instances

Date: 2026-12-07 · Status: Accepted (GWKS-740; the product owner chose option A and merged it on 2026-12-07), implemented

> 2026-12-09: The rule of decision 2 counts a stopped instance as not lagging too; see the 2026-12-09 amendment at the end.

## Context

GWKS-740: a deployment was edited with `apply=none` to change `docker_args`. The configuration was written (the draft's `revision` changed) and the container was not restarted. Sending the new draft back unchanged with `apply=all` then answered 400 `DEPLOYMENT_EDIT_APPLY_INVALID` (`options` is `none`). The reporter ended up deleting and recreating the deployment.

- **The edit plan compares against the stored row.** `PUT /deployments/{id}` compares the request with the **current** stored row to find the changes (`deploymentChanges` in `api/deployments_edit_changes.go`). `editApply` allows only `none` when the plan has no `restart`-layer change (`api/deployments_edit_plan.go`).
- **`none` writes the configuration only.** `store.EditApplyNone` writes the configuration only: running instances keep the configuration they started with, and the next launch takes the new one (`store/deployment_edit.go`). The console labels it "Save only", described as "takes effect at the next restart; running instances keep the old parameters".
- **No fact records that instances lag the configuration.** Once saved, the same edit has no changes, so it no longer offers a restart. The only way to apply the configuration is `POST /deployments/{id}/restart`, which neither the 400 nor the console mentions.
- **An instance's launch configuration is fixed when it is created.** Its desired state (`instances.spec`) is resolved from the deployment row by the scheduling pass that creates it. Afterwards it only gets targeted rewrites (sleep intent, dGPU memory quota, device indexes following their cards); it is never resolved from the deployment again. So which configuration an instance runs is decided by when it was created. The rolling restart already works this way: `controller/rolling.go` uses `inst.CreatedAt.Before(restart_requested_at)` to decide whether a replica belongs to a generation from before the restart request.
- **A sleeping deployment lags too.** An edit of a deployment under a sleep order defaults to `none`. Both L1 and L2 wake resume the original process with the original desired state, so the configuration still does not take effect.
- **Omitting `apply` is not a defect.** An omitted `apply` runs the plan's `default_apply` (the reporter's first correction); the "Editing a deployment" section documents this, and `?dry_run=1` is the preview. But the route-table row for `PUT /deployments/{id}` in `docs/reference/api.md` does not say so and needs one more sentence (fixed with this ADR).

This is a definition problem: "saved but not applied" is a state the model allows but never records, so it can be neither shown nor acted on.

## Decision

1. **A new typed fact: `deployments.launch_config_changed_at` (a nullable time).**
   - **When it is written.** Every edit with a `restart`-layer change sets it to the current time in the same transaction that writes the configuration (`store.EditDeployment`), whatever the `apply` (`none`, `rolling` or `all`) and whether or not the deployment is stopped. An edit with no `restart`-layer change does not write it.
   - **Existing data cannot give this fact back.** Deriving it would require keeping every version of the configuration or a record of every edit, and the database keeps neither: `revision` is a fingerprint of the draft content, not a version number, so after the configuration is changed back an old revision matches the current one again.
   - **Writes that leave it alone.** Startup configuration normalization (`store.UpdateDeploymentLaunchConfig`, `app/launch_config_normalize.go`) changes nothing a launch produces and does not write it. `PUT /deployments/{id}/dgpu` rewrites running instances' memory quota in place and already lists the `pending` instances awaiting a restart in its own answer, so it does not write it either.
   - **Only the latest change.** The column records the latest change only, keeps no history, and is never cleared: whether instances lag is derived (decision 2), so no separate "applied" marker is needed.
   - **The revision is unchanged.** The draft's `revision` does not include this column, so an edit does not invalidate someone else's draft.

2. **"An instance still runs an earlier configuration" is derived, not stored.**
   - **The rule.** An instance lags when, and only when, the deployment's `launch_config_changed_at` is set, the instance's `created_at` is earlier, and the instance is not being retired (`draining`, `pending-removal` and `removing` do not count; they are already being replaced or removed).
   - **Where it lives.** The rule is a pure function in `planning` that reads no database. The deployment read model (`internal/server/deployment`) and the edit plan both call it.
   - **Cost.** It is computed only where instances are already read (deployment detail, the pass that summarizes state for the list, the edit plan): one time comparison per instance, no added query, no aggregation over history.
   - **Same measure as the rolling restart, same race window.** An instance the controller resolved from a row read before the edit committed, but wrote after it, counts as up to date while running the old configuration. The window is one scheduling pass long. The next `restart`-layer edit or a restart clears it. This ADR does not add a per-instance column for it. In a control-plane cluster the two times may be written by different members' clocks (the edit by the member serving the request, the instance by the member running the controller), so clock skew between members widens or narrows the window accordingly; the rolling restart's `restart_requested_at` and the instance's `created_at` are in the same position.
   - **A failed instance that has not been removed still counts as lagging.** An instance retried in place keeps the desired state it was created with and comes back on the old configuration.

3. **The DTOs carry this state; the frontend does not compare times.**
   - The deployment object in the detail and the list gains `outdated_instances` (an integer, omitted at 0) and `launch_config_changed_at` (a time, omitted when unset). Each instance in `instances[]` gains `launch_config_outdated` (a boolean, omitted when `false`).
   - **Console.** The deployment detail shows a notice when `outdated_instances > 0`, written to the UI copy rules with three parts: the problem (how many instances still run the configuration from before which time), the fix (it takes effect after a restart), and the action (the existing restart or rolling restart, placed in the notice). Lagging instances are marked in the instance list. The console only displays the count and markers the server gives.
   - Field names, values and omission rules are pinned in the API reference and in DTO contract tests (literal wire JSON).

4. **When instances lag, an edit with no `restart`-layer change also offers `rolling` and `all`.**
   - **Plan field.** The edit plan gains `outdated_instances` (the number of instances lagging before the edit). `restart` keeps its meaning: whether this edit has a `restart`-layer change.
   - **Which options.** With no `restart`-layer change but `outdated_instances > 0`, `apply_options` follow the deployment's current state, the same as a `restart`-layer edit would get:
     - running with at least two replicas and at least one serving: `rolling`, `all`, `none`;
     - one replica, or none serving: `all`, `none`;
     - under a sleep order: `none`, `all`, with `can_wake`.
     The partition-change row (`apply_note: partition_change`) cannot appear, because such an edit always has a `restart`-layer change.
   - **What a chosen option does: the existing semantics, every replica is replaced.** `rolling` is the existing rolling restart (`requestRollingRestartTx` in `store`) and `all` is the existing replace-all-now (`restartDeploymentNowTx`): replicas that are already up to date are replaced too, and `store` gains no per-instance replacement. The reason: both replacements already have a complete implementation and tests (one-at-a-time replacement, retiring failed attempts, resetting retry counts), and the lagging instances are usually all of them (no replacement has happened since the save). Replacing only lagging instances would need a new per-instance replacement path, and would only spare the replicas created after the save.
   - **`default_apply` stays `none`.** The reason is compatibility: an edit that omits `apply` runs `default_apply`, and an older caller that only changes the replica count or routing must not trigger a restart because instances happen to lag. A restart must be asked for explicitly with `rolling` or `all`.
   - **What `editApply` admits.** The condition widens from "`restart` is true" to "`restart` is true or `outdated_instances > 0`". When neither holds, the 400 `DEPLOYMENT_EDIT_APPLY_INVALID` is unchanged.
   - **The GWKS-740 case now goes through.** Save with `apply=none`, then send the same draft with `apply=all`: there are no changes, but instances lag, so every replica is replaced as `all` does.
   - **Where the rule lives.** The new rule follows the convention that new deployment business logic goes into `deployment`: the implementation moves the edit plan's option rules (`deploymentEditPlan` and `editApply`, in `api` today) into `internal/server/deployment`. `api` only decodes, calls, and maps `Kind` to an HTTP status.

5. **Sleep and wake.**
   - **Counted as lagging.** Sleeping instances count as lagging by decision 2: wake resumes the original process, and waking does not make the configuration take effect. The deployment detail shows the notice while asleep too.
   - **Edits.** For a deployment under a sleep order with lagging instances, an edit with no changes offers `none`, `all` and `can_wake`, defaulting to `none`. This is the same rule as today's `restart`-layer edit under a sleep order: replacing the instances wakes them, which has to be asked for, not defaulted to.
   - **The wake endpoint is unchanged.** `POST /deployments/{id}/wake` does not replace instances and does not refuse because they lag.
   - **Yielding (the yield policy).** Yield sleep and resume do not change an instance's desired state either, so the same rules apply.

6. **Migration.**
   - **Number and SQL.** One new migration: `ALTER TABLE deployments ADD COLUMN launch_config_changed_at datetime NULL`. The number starts at 266 and is rechecked against the latest master and the reservation list before the PR opens; 265 is reserved for another branch, and this repository's master currently ends at 264.
   - **Idempotent.** It skips when the column already exists, so running it again is not an error.
   - **No backfill.** A configuration saved with `none` before the upgrade and not yet applied cannot be recognized afterwards: nothing in the database records it. After the upgrade those deployments show no lag; it becomes accurate after their next `restart`-layer edit or a restart. The release notes say so.
   - **Downgrade.** An older binary does not read the column, and GORM ignores unknown columns. On the next upgrade the column already exists and the migration skips.
   - **Tests.** Per the testing rules: the schema after migration, the version marker, and idempotent reruns; an error injected midway rolls back the schema and the marker in one transaction; rows from old data read the column as empty and derive no lag.

## Consequences

- **API.** The deployment detail, the list and the edit plan gain the fields of decisions 3 and 4. With no lagging instances (including every deployment from before the upgrade) the wire JSON is the same as today, because each field is omitted at its zero value. One case that used to answer 400 (no changes, with `rolling`/`all`) is now accepted and replaces the instances when they lag.
- **Console.** The deployment detail gains a lag notice. The edit dialog offers restart options when nothing changed but instances lag.
- **`default_apply` does not change because instances lag, deliberately.** An API caller that omits `apply` never triggers a restart because instances lag; the cost is that the console and scripts must explicitly choose `rolling` or `all` to replace lagging instances.
- **The scope of a replacement is unchanged.** An edit with no changes that chooses `rolling` or `all` replaces every replica, as an edit with `restart`-layer changes does, so replicas already up to date are replaced once as well.
- **Persistence.** One nullable time column is added, meeting "cannot be derived from existing data". It is not JSON and does not repeat any other column's fact.
- **Scale.** It is written only inside the edit transaction. The derivation reuses instances already read and adds no per-instance or per-event query.
- **Not handled.** The race window of decision 2; unapplied configurations saved before the upgrade; the instances `PUT /deployments/{id}/dgpu` leaves awaiting a restart (still reported in its own answer).

## Options Not Taken

- **B: drop `none` for running deployments, keep it for stopped ones.** This does not cover sleeping deployments (wake resumes the old process) and takes away a choice the console offers today. The product owner did not choose it.
- **C: copy and docs only.** The 400 points to `POST /deployments/{id}/restart`, and the "Save only" description says so too. This is the smallest change, but the console still cannot tell which deployments lag. The product owner did not choose it.
- **Record on each instance the configuration version it started from** (a version number on the deployment and a matching column on the instance). This would close the race window of decision 2, but it adds a per-instance fact, and the rolling restart already accepts the same window.
- **Resolve the deployment's launch configuration again and compare it field by field with each instance's desired state.** Resolution depends on the node and cards (one configuration produces different arguments on different nodes), so the comparison would be noisy, and its cost grows with the number of instances.

## Verification

- **store.** An edit with a `restart`-layer change writes `launch_config_changed_at` under all three `apply` values; an edit with only `live`-layer changes or none does not; configuration normalization does not.
- **planning.** The derivation covers these cases: the column unset; an instance created before and after the change; instances being retired; failed instances; sleeping instances.
- **API.**
  - Reproduce GWKS-740: save with `apply=none`, then send the same draft with `apply=all`, and get 200 with the instances replaced. Before the fix this is 400 on master.
  - In the same scenario, a second replica created after the save, already up to date: `apply=all` replaces it too, and `outdated_instances` counts only the lagging one.
  - The plan's `apply_options` and `default_apply` are tested in each of the three states of decision 4; an omitted `apply` does not restart.
  - The deployment and instance DTOs are tested with literal wire JSON for their fields and omission rules.
- **Console.** RTL tests for the notice's display and action (with and without lagging instances) and for the edit dialog's options when nothing changed.
- **Migration.** Tests as in decision 6.

## Amendment (2026-12-09): A Stopped Retired Row Does Not Lag

GWKS-881: after a rolling restart has replaced its last old replica, `outdated_instances` briefly goes from 0 to 1. A retiring instance reports `stopped` once its agent confirms the container deleted, and the store accepts that report (`stopped` may overwrite both `draining` and `removing`). For the moment before the controller deletes the row (`settleRetiring`) it reads `stopped`, and the rule of decision 2 treated only `draining`, `pending-removal` and `removing` as retiring, so for that moment it counted as lagging again.

1. **The rule adds `stopped`.** The rule of decision 2 becomes: the instance is neither being retired nor stopped (`draining`, `pending-removal`, `removing` and `stopped` do not count). Grounds: in an active deployment a `stopped` row is always one whose deletion its agent confirmed and which the controller deletes next; a stopped deployment has no instances, and the ones a restart creates run the new configuration.
2. **The store is unchanged.** The store does not refuse `stopped` on `removing`: `settleRetiring` relies on that `stopped` to confirm the deletion.
3. **Verification.** The planning rule gains a case for a stopped instance.

<!-- translation-source-sha256: d9d93582039c61065bec99215e3bd0841346874789726df933851155660d8395 # ADR 0128: Record When the Launch Configuration Changed, Derive "Instances Still Run an Earlier Configuration" from It, and Let an Edit with No Changes Restart Lagging Instances -->

<!-- translation-source-sha256: 149ac7b883932affaa14395c0a6ac4c390a210d6303408caa3f23d216b4a097d ## Context -->

<!-- translation-source-sha256: 2ea2c02dfb5387df7961851054d294660c0769ee6bbeb496f0dcf35ee94dbb1f ## Decision -->

<!-- translation-source-sha256: 64a138266132a08e0e1ad04f32c2ff1e20c0316e1efab307b888269e5d9d9f18 ## Consequences -->

<!-- translation-source-sha256: 33f9913d16b1c1294fa9b38467b582e9cf5f7740c211417b7f553ebe20162c46 ## Options Not Taken -->

<!-- translation-source-sha256: 65d4641a963ec9f6b5148606360b9fa050dab14b367def523078e482fc251106 ## Verification -->

<!-- translation-source-sha256: 925e94662c4720e3b2f2e6b60b7b9601b2531baad3bcfb5805476189514a077c ## Amendment (2026-12-09): A Stopped Retired Row Does Not Lag -->
