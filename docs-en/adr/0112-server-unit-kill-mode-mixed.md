# ADR 0112: The Server's systemd Unit Moves to `KillMode=mixed`, and the Server Stops Its Own Children in Order

Date: 2026-12-03 · Status: Proposed. On 2026-12-03 the product owner agreed to move to `KillMode=mixed` and asked that upgrades handle existing installations automatically, with no manual step for operators (decision 6). The stop bound of decision 4 (10 s for the business generation) was confirmed by the product owner on 2026-12-03. Decision 9 was added on 2026-12-04 (GWKS-710: a member's stop without a majority), with the end of the waits for a leader added on 2026-12-05 (GWKS-776), and is proposed: it changes a result of decision 4 the product owner confirmed (a stop without a majority ends `inactive` instead of `failed`, and up to the last minute of usage may be lost), so it needs the product owner's confirmation before it is merged. This ADR changes the rule in the `selfinstall/unit.go` comment and in [Install layout](../reference/install-layout.md#systemd-单元) that `KillMode` stays at its default.

## Background

In the journals of soak run 4 (build 85191693f, whose code is still on master), every graceful stop of a control-plane cluster member ends as a failure: `systemctl stop`, `systemctl restart`, and the stop that `cluster upgrade` performs when it replaces each member in turn. Within about 65 ms one stop logs, in order:

1. `Stopping gpuworks control plane...`
2. `msg="shutting down"`
3. the database role record FOLLOWER → UNAVAILABLE
4. `dqlite helper exited unexpectedly: <nil>`
5. `Main process exited, code=exited, status=1/FAILURE`

**Mechanism**

- The server's unit has no `KillMode` line, so it uses the default, control-group. That is deliberate: the comment at `selfinstall/unit.go:33-35` says "the server owns no containers, and its children must go away with it", and `unit_test.go:40-44` asserts that the unit has no `KillMode` line.
- On stop, systemd sends SIGTERM to every process in the unit's cgroup at once, including the server and its database helper `gpuworks-dqlite`.
- The helper exits cleanly on SIGTERM or SIGINT (`dqlite/cmd/gpuworks-dqlite/main.go:502-504`, `stopSignals`, in the enterprise repository at 4060602).
- The server's reaper (`cluster/database_supervisor_linux.go:110-124`) treats a helper exit as expected only once `stopping` is set. `stopping` is set in `helperProcess.stop` (`:332-351`), the last step of the server's close:
  - Cluster member: `App.Close` → `release` → `afterClose` → `ClusterRaftSession.Close` → `Database.Close` → `stop` (`app/lifetime.go:107-146`, `app/member_runtime_dqlite.go:200-205`, `app/cluster_join_raft_linux.go:61-88`, `cluster/database.go:120-132`, `database_process_linux.go:125-127`).
  - Single-member replica: through `release` → `store.Close` (`lifetime.go:139-140`), with no withdrawal. The helper is started by `store/runtime_dqlite.go:119,124`.
- So when the helper exits first, `helperDied` (`:59-67`) takes it for a crash and calls `os.Exit(1)` about 50 ms into the stop.

**Consequences**

- The graceful close is skipped: requests are not drained and the member does not withdraw (`withdrawMember`, `member_runtime_dqlite.go:207-232`). This happens on every stop and every upgrade swap.
- The unit ends `failed`, which raises an alarm. `Restart=always` does not start a unit that was stopped explicitly.

**The design has always assumed that the server stops the helper itself.**

- The comment on `helperStopWait` (`database_supervisor_linux.go:39-49`) splits the unit's 30 s in two: 15 s for the steps before the helper and 15 s for the helper to close its raft directory. That split only holds when nobody signals the helper first.
- The process-level tests signal only the server process (for example `test/l2/selfinstall_process_test.go:569`), which is exactly what mixed does. So no test has ever covered systemd terminating the helper first under control-group.

**Affected installations**: those whose unit runs a helper.

- Cluster members. Their unit is written by the same `selfinstall.RenderUnit`, called from `server/clustercli/cluster_install_node_wait.go:152` in the enterprise repository.
- Single servers on a single-member replica ([ADR 0093](0093-install-steps-with-the-service-stopped.md)). No release yet makes single servers use the replica by default; see the "Consequences" of ADR 0093 and [ADR 0108](0108-upgrade-snapshots-hold-the-replica.md) (`0108:119`). Today's single-member replicas exist only where someone explicitly ran `install` with a build that has the cluster runtime, that is, on test and soak hosts.
- Plain SQLite single servers have no helper and no symptom.

**When the unit is rewritten.** The comment at `unit.go:40-43` says that `upgrade` rewrites the unit only to move onto `server.yaml`. That is out of date:

- The core install hook (host identity, `cli/plugin_host_setup.go:250`) is always registered.
- So the command-line `upgrade` runs the install hooks again before every stop, rewrites the unit with `RenderUnit` and runs `daemon-reload` (`selfinstall/upgrade.go:266-275`, `hooks.go:99-110`, `service.go:43-46`).
- That step runs in the binary that runs `upgrade` (`hooks.go:23-28`), which is the installed, older release.
- A console upgrade runs as the service account and does not rewrite the unit.

## Decision

1. **`RenderUnit` writes `KillMode=mixed`.**
   - Placement: in `unit.go:62-67`, after `TimeoutStopSec=30` and before `Delegate=yes`.
   - Semantics (systemd.kill(5)):
     - `systemctl stop` sends SIGTERM to the main process (the server) only.
     - Once the main process has exited, or when `TimeoutStopSec` expires, systemd sends SIGKILL to the processes left in the unit's cgroup, including the whole subtree that `Delegate=yes` hands to the server.
   - "The children go away with the server" still holds. The server now stops them first, in its own order, and systemd only cleans up whatever is left.
   - The comment at `unit.go:33-43` is rewritten to state this rule and when the unit is rewritten.
   - `KillMode=mixed` has been supported since systemd 209, which every supported distribution meets.

2. **The server owns the order in which its children stop.** The table lists the children of the serve process; line numbers are at master 9a1f95b95.

   | Child | Where it runs | How the server's close stops it (today's code) | Today (control-group) | After (mixed) | Does it matter |
   |---|---|---|---|---|---|
   | Database helper `gpuworks-dqlite` (cluster members, single-member replicas; `linux && dqlite`) | The server's cgroup; `Pdeathsig=SIGKILL` (`database_supervisor_linux.go:184-185`) | Last step of the close, `stop(15 s)`: set `stopping`, send SIGINT, wait 15 s, SIGKILL on timeout (`:332-351`) | Gets systemd's SIGTERM at t=0 and exits within milliseconds; the server then exits 1 | systemd no longer signals it; the server stops it after draining and withdrawing. If the server exits without getting there (paths B and C of decision 4, or a hang until 30 s), `Pdeathsig` or systemd SIGKILLs it | **This is the problem this ADR fixes.** A SIGKILL equals `kill -9` of the helper: the raft log on disk is consistent, and the L2 of [ADR 0109](0109-member-serving-state.md) already covers the recovery |
   | Plugins ([ADR 0071](0071-installable-extensions.md)) and the processes they start | One child cgroup per plugin under `Delegate=yes` (`app/plugins.go:126-143`); `Setpgid` and `Pdeathsig=SIGKILL` (`pluginhost/spawn_linux.go:12`) | `stopAll` before the plugin bridge's `Run` returns, ahead of `Close` (`pluginbridge/bridge.go:286-315`). All plugins stop in parallel, each in turn: `POST /shutdown` → 10 s → SIGTERM to the process group → 5 s → SIGKILL (`pluginhost/run.go:314-334`), with at most 20 s of waiting per plugin (`pluginbridge/packages.go:23`). After a plugin exits, the server removes its cgroup and ends processes that escaped the group through `cgroup.kill` (`pluginexec/cgroup.go:66-90`) | systemd's SIGTERM and the server's `/shutdown` arrive together at t=0, so a plugin may exit before it ever sees `/shutdown` | Only the server's ordered stop | The ordered stop fits the plugin lifecycle contract better. With its own cgroup a plugin's escaped processes are already cleaned up by `cgroup.kill`; systemd's final SIGKILL mainly matters when the cgroup is not delegated (an older unit, `unit.go:38-43`). For a slow plugin on a member see decision 4 |
   | Experience environment `gpuworks experience` and the simulated node agents it starts | Started by the server once enabled in the console (`experiencelaunch/launcher.go:153-187`), in the unit's cgroup; checks its parent every 2 s (`cli/experience.go:40-43`, `parentwatch/parentwatch.go:14`) | `Close` does not stop it; it is stopped only when switched off or reset (`launcher.go:88,108,229-245`) | Gets SIGTERM at t=0 and exits gracefully | SIGKILLed, with the simulated agents, after the server exits | Does not matter: its data directory is a disposable demo, SQLite survives being killed, the simulated runtime starts no containers, and the kernel frees the port |
   | Short commands run per request (such as the `ping` in `provider/zstack/cloud/endpoint_diagnostics.go:92`) | The unit's cgroup | End with the request's context | Get SIGTERM if running | SIGKILLed after the server exits if running | Does not matter |

   **The server's own exits change too.** These are exits not caused by `systemctl stop`:
   - a console restart (`app/listener.go:210-219`, handed to the API by `app.go:276`);
   - a console upgrade (`selfinstall/inservice.go:20-24`);
   - `exit 1` from `helperDied`.

   Once the main process has exited:
   - control-group: systemd first sends SIGTERM to the remaining processes and waits up to `TimeoutStopSec`;
   - mixed: systemd sends SIGKILL at once.

   In the first two cases the server has already stopped its helper and plugins before it exits, so only the experience environment is left. With `helperDied` the helper is already gone and `Pdeathsig` ends the plugins. So in practice only the experience environment is affected, as in the table.

   **Not children of serve, and unaffected:**
   - the public entry point's connector: its own unit, or a daemon started with `Setsid` by the command-line `expose up` (`expose/daemon.go:96-103`; [ADR 0045](0045-expose-connector-service.md));
   - the detached mode's `serve --supervise` (`selfinstall/detach_unix.go:31`), which has no systemd;
   - the agent's own unit, which stays `KillMode=process` (`installscript/script.go:374`).

3. **Any long-lived child the server starts from now on is either stopped in the server's own close or tolerates SIGKILL.** The experience environment is of the second kind, so this ADR adds no step to `Close` to stop it.

4. **Stop bounds and the paths that exit non-zero.** `TimeoutStopSec` stays 30 s; launchd's `ExitTimeout` is also unchanged.

   **The steps and bounds of one cluster member stop:**
   - When the member's `Run` (`runClosedJoinedWithMaterialInterval`, `app/joined_material_lifecycle.go:15`) is cancelled, the outer HTTP `Shutdown` waits 5 s (`:81`).
   - At the same time the material lifecycle (`runJoinedMaterialLifecycle`) runs its deferred closes in turn, 5 s each:
     - the business generation (`:165`)
     - material eligibility (`:143`)
     - the prepared and initial enrollment listeners (`:131`, `:110`)
   - Then `Close`:
     - `withdrawMember` waits another 5 s each for the business generation, material requests and material eligibility (`member_runtime_dqlite.go:211,218,229`);
     - `ClusterRaftSession.Close` closes the material server in 5 s (`cluster_join_raft_linux.go:66-67`);
     - the helper stop comes last, 15 s.
   - These bounds add up to more than 30 s. Each step returns as soon as it is done, and an idle member gets through the steps before the helper in under a second.

   **Single-member replica:** HTTP 5 s, plugins up to 20 s, accounting 2 s, metrics 2 s (`shutdown.go:15,61,77`), then `store.Close` stops the helper in 15 s. When plugins really use their time, the bounds add up to 44 s, more than 30 s; see "The same is accepted for a single-member replica" below.

   **Plain SQLite single server:** 5 + 20 + 2 + 2 = 29 s, within 30 s.

   **The paths on which a member exits non-zero.** This ADR keeps these non-zero exits: they state truthfully that the stop did not finish within its bounds.
   - **A. A deferred close in `Run` times out.** `:113`, `:134`, `:146` and `:168` join the error into `resultErr`, which `Run` returns through `:75`. serve then exits non-zero even when the later `Close` succeeds (`cli/main.go:331`, `cli/serve_cleanup.go:10-15`). The server still stops the helper in this case.
   - **B. `withdrawMember` times out.** `Close` returns an error and releases nothing (`lifetime.go:64-68`). The helper is not stopped through `stop`; it is SIGKILLed when the server exits.
   - **C. Closing the material server times out.** `ClusterRaftSession.Close` returns an error before it stops the database (`cluster_join_raft_linux.go:66-73`), with the same result as B.
   - **D. The helper does not answer SIGINT within 15 s.** It is SIGKILLed and `stop` reports an error.
   - **E. 30 s is reached.** systemd SIGKILLs every process, and the result is `timeout`.

   **Deciding the business generation's bound.**
   - **The problem.** Today the business generation gets only 5 s at `:165`, and that 5 s starts at the same moment as the outer HTTP `Shutdown`'s 5 s. On a member with an inference stream in flight when the stop begins, the stream ends only when the outer HTTP server force-closes its connections at 5 s. So the first wait will most likely expire first, and the member takes path A and ends `failed`: the helper is still stopped normally in the second 5 s of `withdrawMember`, but the unit ends `failed`.
   - **The change.** The bound at `:165` becomes the outer HTTP close's 5 s plus `enrollmentShutdownTimeout`, that is 10 s. A member with requests in flight then still has 5 s to stop its business generation after the requests are cut off, and the later steps plus the helper's 15 s also fit in 30 s, but only when the other steps return as soon as they are done. Their bounds add up to 10 + 5 + 5 + 5 + 5 + 15 = 45 s: the business generation, material eligibility, the two enrollment listeners, the material server and the helper.
   - **Not covering the whole allowance of the plugin stop contract.** The contract lets a plugin use the full 10 s after `/shutdown` plus 5 s after SIGTERM (at most 20 s of waiting each). Covering that would need more than 20 s before the helper and a `TimeoutStopSec` of at least 40 s, and it would also pull in the installer's wait, the 20 s of an upgrade without a unit, and launchd.
   - **The accepted outcome.** A plugin on a member that really uses its stop allowance, or a request that ignores cancellation, makes the stop end `failed`, through path A or B. Under the contract a plugin should exit on `/shutdown`; the allowance is a ceiling, not the normal case.
   - **The same is accepted for a single-member replica.** Replicas will become the single-server default, so this is decided here as well: when plugins really use their stop allowance, the bounds add up to 5 + 20 + 2 + 2 + 15 = 44 s, more than 30 s. systemd SIGKILLs the stop at 30 s, the result is `timeout`, and the helper is killed (path E). This ADR accepts that outcome, for the same reasons as for members.
   - **Follow-up.** The measured stop time is part of "Verification". If, under normal load in the soak, most stops still end `failed`, a separate ADR adjusts these bounds together.

5. **The server logs when it stops the helper.** Today there is a record only when the helper dies unexpectedly (`database_supervisor_linux.go:61`). Before `stop` returns it logs `database node stopped` at Info level, the counterpart of `database node started` (`database_process_linux.go:78`), with the duration and whether the helper exited on the interrupt or was killed. Verification uses it to confirm that the close reached its last step.

6. **Upgrades handle existing installations automatically.** As the product owner asked on 2026-12-03, no manual step is needed.

   - **Cluster members: the enterprise `cluster upgrade` writes a drop-in before each member stops.**
     - The file is `/etc/systemd/system/<member unit>.d/kill-mode.conf` with the content `[Service]\nKillMode=mixed\n`. The content comes from an exported constant in the open-source `selfinstall`, and the enterprise repository writes it as given.
     - It is written in the same step as the host identity drop-in, right after it (`cluster_host_identity.go:83-113`, called at `cluster_upgrade_node_swap.go:97-101`). `daemon-reload` runs after the write and before the stop at `:150`.
     - The member side runs in the new server, as `cluster-upgrade-node` (`cluster_upgrade_node.go:28-31`). So **in the very upgrade that introduces this step, the stop of each swap is already mixed**, with no gap. The old server needs no change: given only SIGTERM, it already drains, withdraws and stops its helper last.
     - It is written even when the unit already has `KillMode=mixed`, so the write is unconditional and idempotent. A rollback keeps it, as it keeps the host identity drop-in.
     - One kind of member returns early and does not get the drop-in: one that already has the staged pair installed and is running (`cluster_upgrade_node_swap.go:88-93`). That is harmless: either an earlier swap in the same upgrade already wrote the drop-in before stopping it, or it was installed by a new `cluster install` and its unit is already mixed.
     - The enterprise repository has to move `OSS_REF` to an open-source commit that contains the `RenderUnit` change and the constant; members newly installed by `cluster install` then get mixed directly.
   - **Members without a unit (`--no-service`): `clusterUpgradeStop` stops the server first, then the other processes.**
     - The problem: today `clusterUpgradeStop` sends SIGTERM at once to every program in the install directory, including `gpuworks-dqlite` (`cluster_upgrade_node.go:453-470`, `clusterUpgradeProcesses(dir, false)`, in the enterprise repository at 4060602). That is the same race.
     - The change: send SIGTERM to the server only (`clusterUpgradeProcesses(dir, true)`) and wait up to 20 s for it to exit. The helper is then stopped by the server, or ended by `Pdeathsig` when the server exits. After that, whatever is left gets SIGTERM and then SIGKILL, in today's order.
     - That is the order mixed gives.
   - **Single servers (command-line `install` and `upgrade`): the unit line covers them.**
     - `install` writes the unit with `RenderUnit`; `upgrade` rewrites it before the stop with the `RenderUnit` of the binary that runs `upgrade` ("Background"). So every `install` and `upgrade` run by a release with this change makes the unit mixed before the stop.
     - **The remaining gap**: the first `upgrade` into a release with this change is run by the old binary. The unit it writes has no `KillMode`, that stop still runs under control-group, and the unit becomes mixed only at the next command-line `upgrade`, run by the new release. An installation upgraded only from the console does not rewrite its unit, and waits for the next command-line `upgrade` or `install`.
     - **This gap matters only for single-member replicas**; plain SQLite single servers have no symptom.
     - A single-member replica can only be made by `install` from the new package (ADR 0093 decision 3), and its unit is mixed from the conversion on. This ADR therefore makes a requirement of the same kind as ADR 0108 (`0108:119`): **the first release that makes single servers use the replica by default must contain this ADR.** Then every single-member replica in a release is mixed from its conversion, with no gap. The requirement is also written into the matching items of ADR 0093's "Consequences" and of ADR 0108.
     - The single-member replicas that exist today are only on test and soak hosts; their gap closes at their next command-line `upgrade`.
   - **No additional drop-in in the core install hook.** The design review suggested writing a KillMode drop-in in the core install hook. The hook does run as root on both `install` and `upgrade`, but:
     - the same `upgrade` already rewrites the whole unit with `RenderUnit` before the stop, so the unit line already covers every later upgrade;
     - the hook also belongs to the binary that runs `upgrade` (`hooks.go:27-28`), so it cannot close the first-upgrade gap;
     - the only thing it would add is keeping mixed after a downgrade to a release without this change. The cost is stating `KillMode` in two places, plus a file that an older release's `uninstall` does not remove.

     The enterprise repository still writes its drop-in, because `cluster upgrade` does not rewrite a member's unit.

7. **A test rule changes: the test stops pinning "no `KillMode`" and pins `KillMode=mixed`.**
   - `unit_test.go:40-44` pinned "the server owns no containers, its children die with it" by forbidding any `KillMode` line. This ADR changes that rule itself, so the assertion becomes: the unit has exactly one `KillMode=mixed` line, and the `Delegate=yes` assertion stays.
   - The test's comment states the reason: only the server gets SIGTERM; it drains, withdraws and stops its helper last; systemd SIGKILLs whatever is left once the server has exited.
   - This is a rule change, not a relaxation: "no child outlives the server" still holds, and the test now pins how it holds.

8. **Documentation.** The same change updates the matching `docs-en` pages and their hash markers:
   - in [Install layout](../reference/install-layout.md#systemd-单元), the `KillMode` item and the description of when `upgrade` rewrites the unit;
   - [Control-plane cluster behaviour and boundaries](../explanation/control-plane-cluster.md): a member's stop drains and withdraws first, then stops the helper, and the unit ends `inactive`; with work in flight that cannot finish within the bounds it ends `failed`;
   - the enterprise repository's cluster operations documentation: `cluster upgrade` writes this drop-in, and members without a unit stop in the new order.

9. **Once a stop begins, calls that wait for a leader have a deadline; without a majority they are given up and the stop still ends with 0 (added 2026-12-04, GWKS-710; proposed, awaiting the product owner's confirmation).**

   **Problem.** In a three-member cluster with two members already stopped, stopping the third (the leader) ended the unit `failed` after 15.5 s (`status=1`); systemd SIGKILLed the helper and the log had no `database node stopped`. In order:
   - The business generation's stop waits on some database calls: the last commit of plugin state (`shutdown` in `pushstate/tick.go`, with its own 10 s), the offline mark when an agent session ends (`deregister` in `hub/hub.go`, with no context), the last flush of usage (`finalFlush` in `opsstats.go`, with its own 30 s), and reads begun before the stop with no context (route table rebuild, automation, PD verifier).
   - Without a majority none of them can finish: with no leader the database client keeps looking for one until the context ends (go-dqlite's connect retry has no attempt limit), and the ones with no context never end.
   - So the generation's 10 s bound runs out first (path A), `withdrawMember`'s further 5 s runs out too (path B), `Close` releases nothing, the server exits 1 and the helper never reaches `stop`.

   Decision 4 counts as `failed` only in-flight work that cannot finish in time. Without a majority these calls are not unfinished work but work that cannot be done, however long the stop waits.

   **Change.**
   - **Only the waits for a leader are cut.** Without a majority a call is stuck in one of two places, and the deadline applies to those two only (`cluster.StopDeadline`, `transaction_connector_linux.go`):
     - the native pool's `Connect`, which looks for the leader;
     - the writer admission queue (`acquireWriter`), where the write ahead may be the one looking for the leader. The queue is cut only after a leader search has been given up (which shows the stop finds no leader). Until then the write ahead is either on a leader (one commit on slow storage, say, which may take longer than an election window) or in a leader search the deadline bounds, and the queue wait ends with it. A queue wait that is cut concludes nothing about the leader.

     A statement on a connection to a leader is never cut: with a majority, a write that starts however late in the stop still commits. Without a majority the leader steps down within an election timeout, a statement already on it gets leadership lost, which the client reports as a bad connection (`driverError` in go-dqlite's `driver.go`), and database/sql retries on a new connection, which lands in the cut `Connect`. Each wait is bounded, but a stop's drain makes its writes one after another and each write waits again; the end below bounds the sum of all the waits.
   - **The deadline and the leader search's grace.** When a member's stop begins (`Run`'s context ends), the member first sets the deadline (`Store.BoundForStop`, 5 s after the stop began, which is `enrollmentShutdownTimeout`) and only then stops its work (`joined_material_lifecycle.go`), so every call the stop causes starts with the deadline already set. A store that classification hands over only after the stop began gets the same deadline when it is handed over. When the lifecycle exits on its own failure (the enrollment listener stops), it also sets the deadline before its deferred stop steps run. A leader search is given up only when both hold: the deadline has passed, and it has searched a whole election window (the longest election timer of this process's tier: 300 ms on `standard`, 1.5 s on `slow-storage`). A search that spans an election (a stopping leader hands its leadership over) therefore still finds the new leader. Only a leader search given up shows that the stop finds no leader. Later searches still really ask, for the shortest election timer of the tier (150 ms on `standard`, 750 ms on `slow-storage`), before they are given up, and queue waits are cut after the same time. Any leader search that gets an answer puts waits back on the two conditions above. Waits that began before the stop are bound too (checked every 50 ms). Before the stop begins nothing is cut.
   - **The end of the waits for a leader (added 2026-12-05, GWKS-776).** 8 s after the stop began (`memberStopLeaderWaitEnd`: the generation's 10 s less the 2 s kept for the drain, `memberStopDrainReserve`) is the end of the waits for a leader:
     - A leader search still waiting at the end is given up there, whatever grace or retry it would still have, and records that this stop finds no leader; the queue waits behind it are cut with it, and later leader searches and queue waits are given up at once.
     - A leader search that begins after the end, while the no-leader mark is not set (the stop may still have a majority), still asks once, for at most `min(shortest election timer, 500 ms)` (`cluster.StopEndProbe`); if it is given up, it sets the mark in the same way. Once the mark is set, leader searches after the end do not ask. The replicated pool and the local scheduling pool each have their own deadline and mark, so there is at most one probe per pool.
     - The queue is still cut only after a leader search was given up; the end does not cut a queue wait on its own (the write ahead may be on a leader).
     - The end cuts only leader searches and queue waits, not statements already on a connection: a read or a write outside a transaction (which needs no writer), or a transaction that was not cut because the mark was not set, sent to a leader that has lost its majority but not stepped down yet waits until it steps down (about one E after the loss); if that leader's host has stopped answering, it waits for the connection's liveness limit (formerly `PeerLivenessLimit`, 9.6 s at `slow-storage@160ms`; since 2026-12-08 SQL connections do not grow with the tier, about 3–4 s, see [ADR 0109](0109-member-serving-state.md) decision 18). This was already so before this amendment; it is not new.
     - **Problem: each wait is bounded, their sum is not.** The grace is the longest election timer (two election timeouts, 2E) and the retry the shortest (E), both scaled with the tier, and the drain makes its calls (writes, and the replicated reads before writes) one after another, each waiting again. Without a majority a leader search is given up at `max(5 s, start + 2E)`, and each later call adds E:

       | Tier | E | Grace 2E | Retry E | Serial calls that still fit within 10 s after the first one given up |
       |---|---|---|---|---|
       | `standard` | 150 ms | 300 ms | 150 ms | about 30 |
       | `slow-storage` | 750 ms | 1.5 s | 750 ms | 4 to 6 |
       | `slow-storage@160ms` | 2.4 s | 4.8 s | 2.4 s | 0 to 2 (a search already running around the stop's start is first given up between T+5 s and T+8 s; one begun at T+5 s is given up only at T+9.8 s) |
       | `slow-storage@200ms` (the limit) | 3 s | 6 s | 3 s | 0 to 1; a leader search begun at T+5 s is given up only at T+11 s |

       The original "5 s plus one election window stays inside the 10 s bound" and "the total wait does not grow with the number of statements" hold only for a single wait at an installed tier. When three members at `slow-storage@160ms` were all stopped one after another on 2026-12-05 (on a build with GWKS-710), the leader stopped last: a commit of the agent status queue waited on the leader that had not stepped down yet until it did (T+3.1 s, outcome unknown), the plugins' last pushed-state commit then searched for a leader until it was given up at T+7.9 s, the final usage flush at T+8.5 s and the replicated reads before the scheduling activity flush at about T+11 s, so the business generation had not drained at 10 s (path A). `flushRequestSinks` and `opsStats.close` then made the same flushes again, `Close`'s 5 s ran out too, the server exited 1 and the helper was SIGKILLed. No worker ignored the stop; the waits added up write by write.
     - **With the end.** Whatever the tier and the number of calls, leader searches and queue waits last until T+8 s, plus at most one 500 ms probe per pool; calls that then still need a leader fail at once. Statements already on a connection are not bounded by the end (see above).
     - **What the 2 s reserve is for.** Once the business workers and the leadership term have ended, the drain's remaining steps are: stopping accounting (`stopProxyAccounting`; accounting's last batch goes into this member's metrics store), stopping metrics and log ingest (this member's own stores), `flushRequestSinks` (the usage flush is a replicated write and the scheduling activity flush first makes replicated reads, and both then fail at once; the statistics and the scheduling activity go to this member's `stats.db`; the request store's `Sync` is local), waiting for the enrollment handlers, and closing business writes and the generation's resources. None of them waits for a leader; they take milliseconds in local tests, and the full stop on `slow-storage` hosts is the evidence of how long they take there. The worst case is a local storage stall that makes these local writes take longer than 2 s (less a possible probe): the generation's 10 s bound then runs out and the stop ends `failed` by path A of decision 4. That truthfully reports a stalled local disk, not the missing majority.
     - **Every worker ends with the stop.** The end cuts only calls that wait for a leader; the workers themselves all end with the stop's context, held only by a replicated write in progress. The four loops of the node report queues check the context between items (between batches for the heartbeat queue) and stay only while they write one (a replicated write, bounded by the end). The peer transfer metrics only sample memory. In the leadership term the plugin bridge stops the plugins (decision 4's plugin budget, unrelated to the database and unchanged) and then commits the pushed state (a replicated write, bounded by the end). In the stall report taken 2.6 s into the stop, the node report queues and the leadership term still running were each waiting on one of those two replicated writes. Some workers of the leadership term read without a context (the PD verifier's `ListDeployments` and automation's `InstancesWakeWaiting`, for example), so the term's cancellation does not reach them: without a majority they wait in the connection pool until the leader searches holding its connections let one go, and then search for a leader themselves. During a stop the end ends both steps: the searches holding connections are given up at the end, and with the mark set their own searches are given up at once, so the term ends right after the end and the generation does not have to leave them behind. When the member only loses its leadership term without stopping, the end does not apply; these reads go through the store's term view, end with the term and return within the drain limit ([ADR 0109](0109-member-serving-state.md) decision 2, the 2026-12-07 amendment, GWKS-784). The `slow-storage@160ms` case above asserts an exit 0 within 15 s with no `stop joined business generation` in the log, which means every business worker and the leadership term ended in time.
     - **With a majority.** Decision 4's 10 s bound and paths A to E are unchanged. With a majority a leader search is usually answered at once and never reaches the end. Three cases differ from before; what they give up all belongs to the kinds the table below lists, and the next start recovers them as it says:
       - **An election spanning the end.** A leader search used to be given up at `max(5 s, start + 2E)`, and now at T+8 s at the latest. A search that began after T+(8 s − 2E) and still waits for a new leader at T+8 s used to find it and commit before T+10 s, and is now given up at T+8 s: after T+7.7 s on `standard`, after T+6.5 s on `slow-storage`, after T+3.2 s on `slow-storage@160ms`. Scaled tiers have the longest elections, and so the widest window. One that began after T+(10 s − 2E) already ran past 10 s and took path A before.
       - **A leader search that begins after the end.** It used to ask for the whole grace (2E), and now asks for at most 500 ms.
       - **After the end the mark no longer clears.** The mark clears only when a leader search gets an answer; after the end, with the mark set, searches do not ask, so every later transactional write of this stop (which always queues first) is given up at once, even if the cluster does have a majority. A search given up does not prove there is no majority: for example the leader's host stops answering during the stop (the client dials the cached leader address first, and with packets dropped that dial uses up the whole probe), or an election takes longer than 2E (a split vote). Before, the next search still asked for E and could find the new leader and clear the mark. Searches after the end do not each ask again because after the end the drain and `Close` still make several serial replicated calls (the usage flush, the scheduling activity reads, and each again in `opsStats.close`), and 500 ms each would exceed the 2 s reserve.
   - **Two outcomes, two errors.**
     - **Not sent** (`ErrStopWriteNotSent`, wrapping `cluster.ErrStopNotSent` and the client's own error): the call was given up while it looked for a leader or queued, never reached a leader and certainly made nothing. A write logs one Warn, `a write of the stopping member was not sent`; a read logs Debug, `a read of the stopping member was not sent`.
     - **Outcome unknown** (`ErrStopWriteOutcomeUnknown`): after the stop began, a COMMIT, or a write outside a transaction (which commits on its own), lost its connection or its leader on the round trip. The leader may have appended it, and it may commit now or when a later leader takes office. It logs one Warn, `the outcome of a write of the stopping member is unknown`.
     - The database's own answers (constraints, refusals) are neither, and are returned as they are. The caller's own cancellation is returned as it is when it ends a call before it is sent; when it ends a COMMIT or a write outside a transaction on its round trip, the outcome is just as unknown, and it is reported as an unknown outcome. A single-row read outside a transaction (`QueryRowContext`) shows its error only at `Scan`; it is neither counted nor logged, and its error still wraps `cluster.ErrStopNotSent`.
     - When the store closes it logs one summary Warn, `the stopping member gave up database calls it could not complete without a database leader`, with `writes_not_sent`, `writes_outcome_unknown` and `reads_not_sent`; nothing is logged when nothing was given up.
     - Callers handle both errors as they already do: log it and give up the write. **They neither take it as made nor make it again** (see "Not done").
   - **A requested stop ends with 0.** Calls given up are not a failed stop: the server finishes its own close, stops the helper in order (`database node stopped exit=interrupt`), exits 0, and the unit ends `inactive`. Paths A to E of decision 4 are unchanged: a request that ignores cancellation or a plugin that uses its full stop allowance still exits non-zero, and the `KillMode=mixed` expectations do not change.
   - **No second run in the same process.** The deadline is never lifted once set, so a second `Run` of a stopped member in the same process returns an error (`errStoppedMemberRun`) instead of serving on a store that finds no leader. `serve` runs once; to run again, start a new process.

   **What the next start recovers from.** Without a majority the stopping member can commit nothing, and the committed state in the cluster is the state at the moment the majority was lost. This is the same as the member being killed with kill -9 or losing power at that moment, which the next start already has to handle ([ADR 0109](0109-member-serving-state.md) decision 6: the database helper only crashes and is recovered by outside supervision). A write with an unknown outcome may still be stored later: in the Raft log it comes before any newer write, so storing it cannot overwrite state a new leader or the agent writes afterwards. One by one:

   | Write given up | How the next start (or the next leader) recovers |
   |---|---|
   | The offline mark when an agent session ends (`SetNodeState(offline)`) | The node row stays online. When the agent connects to any member again it is marked online again; one that does not is marked offline by `staleLoop` after `StaleAfter` (the 90 s heartbeat; `MarkStaleOffline`). An offline mark with an unknown outcome that is stored later comes before the online mark the reconnecting agent writes, which overwrites it. [ADR 0110](0110-session-migration.md) decision 9, which orders the late reports of ended sessions, does not conflict |
   | The last commit of plugin state: a plugin's `down` start and the extclock high-water mark | On load, plugin state without a `down` record counts as down from the load (the load in `pushstate/state.go`), so the next start never takes a plugin for having stayed up. The cost: the grace period starts at the next start, longer than from this stop by the downtime. The high-water mark is persisted every minute and the next start begins at `max(wall clock, persisted high-water mark)`, at most one minute behind. If this commit had an unknown outcome and is stored later, the record is only more complete |
   | The last flush of usage (`AddUsage` in `finalFlush`) | Not recovered when not sent: the usage delta since the last periodic flush (once a minute) is lost, as with kill -9, and the log has `final token usage flush failed`. Without a majority the member no longer admits new business requests, so what is lost is at most the last minute before the majority was lost. With an unknown outcome the delta may be counted once; it is never counted twice |
   | The other statements of a stop (sessions, leases, the end of material proofs) | They all record that this member no longer holds something. ADR 0109 decisions 1 and 3 (`ProofValidUntil`) and ADR 0110 decision 9 already define how such a row is judged stale once its holder is gone, from the proof's validity, the leader the session is on and the session's end record, without the row this stop would have written |
   | The card health records' last write at the end of a term (`cardHealth.run` in `card_health.go`: `Tracker.Flush(final, true)`, bounded by `termFinalWriteFor`, 3 s stretched by tier and on `slow-storage` never shorter than the 5 s membership grant timeout) | The next term starts with `Tracker.Reload`, which reloads the open episodes from the database instead of keeping those in memory. Changes not written are not written later; the following reports observe them again. A write whose outcome is unknown that commits later only makes the records more complete |
   | A batch's last checkpoint at the end of a term (`batch/executor.go`: `SaveProgress`, bounded by `FinalCheckpoint`, set to `termFinalWriteFor`) | The result lines are already in the partial file and fsynced. The batch resumes from the last checkpoint recorded in the database: `openPartial` cuts the partial file's results after that offset and those requests are sent again. A checkpoint is written every 5 s (`CheckpointEvery`), so at most about 5 s of completed requests are sent again, and the result file still holds one result per request. If a checkpoint whose outcome is unknown commits later, the batch resumes from it; every result it records is already in the partial file |

   **Not done.**
   - The stop does not first find out whether a majority exists and then decide whether to write. Finding out asks the cluster and waits the same way; with only the waits for a leader cut, a stop with a majority is not affected at all.
   - **Writes given up are not recorded locally to be written by the next start.** Two reasons: a write with an unknown outcome may already be committed, and writing it again would count an additive usage delta twice; and by the next start these writes are stale (the node, plugin and session state has been given again by the new leader or the agent), so writing them could overwrite newer state.
   - Neither the deadline nor the end is scaled by storage tier. They cut only the waits for a leader: with a majority a leader search finishes at once and never reaches them, and the queue is not cut at all (it is cut only after a leader search was given up). The leader search's grace takes the tier's election window, and the end keeps those graces and retries together inside the generation's 10 s bound, whatever the tier and the number of writes. A commit stuck with a majority (a storage stall, say) is not this decision's case and ends `failed` under decision 4.

## Out of scope

- **The rule "an unexpected helper exit → server `exit 1`" does not change.** When the helper dies while the server is serving, the connection pools cannot be repaired in place: the server must exit and leave it to `Restart=always` to start both processes again (`database_supervisor_linux.go:56-67`, and the kill -9 case in the verification of ADR 0109). This ADR changes who signals the helper first, not how a real crash is judged.
- **The reaper does not start treating a helper exit after the server got SIGTERM as expected.** When both processes get SIGTERM together, the helper has closed within milliseconds. That change would make the exit status 0, but draining and withdrawal would still run without a database, so the graceful close would still be lost.
- **The non-zero exits of decision 4 do not become 0.** Decision 9 only separates "no majority, no leader to wait for" from them; paths A to E themselves are unchanged. `TimeoutStopSec`, `helperStopWait` and the bounds of every step other than `:165` do not change (decision 4).
- No `ExecStop=` is added to the unit.
- No drop-in in the core install hook, and the console upgrade still does not rewrite the unit (decision 6).
- No step is added to `Close` to stop the experience environment (decision 3).
- The agent's unit, the launchd plist (`unit.go:77-93`; launchd has no KillMode, and the helper runs only on Linux), the detached mode and the connector's unit are left alone.

## Trade-offs

- **mixed vs fixing the reaper.** See the second item of "Out of scope": the problem is the order, not the exit status.
- **mixed vs `KillMode=process`.** With process, systemd no longer cleans up children after the server exits: the helper relies on `Pdeathsig` alone; in an older unit without a delegated cgroup, processes that a plugin started outside its group become orphans; and the next start can only wait out the lock and the port with 25 × 100 ms of retries (`database_supervisor_linux.go:33-37`). mixed keeps control-group's clean-up guarantee.
- **mixed vs an `ExecStop=` that signals only the main process.** The effect is the same, with one more command and one more thing to fail.
- **10 s for the business generation vs covering the whole plugin stop allowance.** See decision 4.
- **What it costs.**
  - A stop now takes as long as the server's graceful close: under a second when idle, up to 30 s. A rolling upgrade takes that much longer per member. Today's 65 ms is because no close happens at all.
  - Children the server does not stop itself used to get SIGTERM and now get SIGKILL. Today that is only the experience environment and the occasional short command.
  - If the server hangs in its close, the helper is SIGKILLed only at 30 s instead of closing on its own at t=0.
- **The gap for existing installations.** Cluster members have none (decision 6). Single servers have only one gap, "the first `upgrade` is run by the old binary", and the requirement that the first release defaulting to the replica contain this ADR keeps it out of releases.

## Verification

- **Unit tests** (open source, default build):
  - `RenderUnit` has exactly one `KillMode=mixed` line, and `Delegate=yes` and `TimeoutStopSec=30` are unchanged;
  - the exported drop-in constant is exactly `"[Service]\nKillMode=mixed\n"`;
  - the systemd case below runs `systemd-analyze verify` on the rendered unit with the drop-in.
- **A member's close order** (open source, the `app` package): hang a request that never ends in the business generation and cancel `Run`. Assert that:
  - after the outer HTTP server has closed its connections, the business generation finishes within its 10 s bound;
  - `Run` returns nil;
  - a request that ignores cancellation still makes `Run` return an error (path A).
- **A stop without a majority** (decision 9, open source, `linux && dqlite`, with the real helper; a missing helper fails under `GPUWORKS_TEST_STRICT=1`): start three `gpuworks serve` processes in the order a cluster installation does, find the database leader from each member's `cluster database leader changed` records, and wait for its leadership term to start. Of the other two, stop one in order (then assert the leader has not changed) and SIGKILL the other (as a failed host), and send SIGTERM to the leader at once: its leadership term is still running then, and the plugin bridge in it commits its high-water mark whenever it stops, so the stop has a replicated write to make. The same holds on a build that runs leader-only workers on the leader only. Had the last two stopped in order, the third's generation could close and drain while a majority still existed, its stop would have nothing to write and would prove nothing (on master about half of such stops exit 0 in tens of milliseconds). Assert that it exits 0 within 15 s and that its log has `database node stopped exit=interrupt`, the stop's summary, counting at least one write given up, not sent or with an unknown outcome (proving that the stop had writes to make and was ended by the deadline; in practice it is often pushed state's last commit, whose outcome is unknown when the leader steps down); and that the member stopped in order while a majority existed gave no call up. The case fails on code without decision 9 (`cli/serve_stop_without_majority_dqlite_test.go`).
  - The same case is run again on a cluster installed at `slow-storage@160ms` (the timing of the hosts where the problem was found): it asserts the same exit 0 within 15 s and the helper stopped on the interrupt, and that the log has neither `stop joined business generation` nor `close server resources`. On code without the end it exits 1 (GWKS-776).
- **The deadline itself** (decision 9, open source):
  - `cluster` package (default build): nothing is cut before the stop; a wait that began before the stop is cut at the deadline, with the stop as its cause; a leader search that begins after the deadline still gets an election window, and once one has been cut a later search still gets the shortest election timer; a queue wait is never cut before a leader search has been, and its cut concludes nothing about the leader; a wait that already ended and the caller's own cancellation are not counted as cut; the grace and the retry equal the tier's longest and shortest election timers; setting the deadline a second time does not change the first. A leader search still waiting at the end is cut there and records that there is no leader, and the queue waits behind it are cut with it; a leader search that begins after the end, while no search has been cut, asks for `min(retry, 500 ms)` and is then cut and records that there is no leader, and later leader searches and queue waits are cut at once; an end earlier than the deadline counts as the deadline; while no leader search has been cut, the end does not cut a queue wait on its own.
  - `cluster` package (`dqlite` tag): a read already stuck in the native pool's `Connect`, retrying as go-dqlite does, and a write queued behind the writer admission both end at the deadline with `ErrStopNotSent` (the queued write once the leader search of the write ahead was given up); the cut write neither took nor released the writer. With a leader and the deadline past, a write queued behind a slow one (which holds the admission longer than an election window) is not cut, none of 200 later acquisitions is cut, and a leader search reaches the leader; after an earlier search was given up, a search still really asks, and an answer clears the mark.
  - `store` package (default build, the production replicated pool with a member key's admission read): writes that find no leader, in a transaction or not, return `ErrStopWriteNotSent`, write no row and log one Warn each; a read that finds no leader keeps its error and logs only at Debug; closing the store logs the summary. A COMMIT or a write outside a transaction that loses its leader on the round trip (the fake connector commits and then drops the answer) returns `ErrStopWriteOutcomeUnknown`, not "not sent", and the row is in fact written; before the stop the same failure is returned as it is. With a leader and the deadline past, writes commit, a refusal by the database is returned as it is, nothing is logged as given up, and closing logs no summary.
  - `store` package (`dqlite` tag, real helper): on a real leading node, with the deadline a minute past and no idle connection kept (each call looks for the leader again), writes in a transaction, outside one and on the scheduling pool all commit and read back; with two concurrent writes, one holding the writer in its transaction longer than an election window, the write queued behind it and 20 writes after it all commit, and nothing is logged as given up.
  - `app` package: a second `Run` of a stopped member returns `errStoppedMemberRun` and binds no listener. The end of the waits for a leader plus the reserve kept for the drain equals the generation's bound, with a reserve longer than two probes after the end (one per pool); the deadline plus the election window of `standard` and of `slow-storage` is never later than the end.
- **Enterprise `clustercli`**, with a fake runner that records the order of calls, assert that:
  - the kill-mode drop-in is written before `daemon-reload`, and `daemon-reload` comes before the stop;
  - a second run is idempotent, and the drop-in is still there after a rollback;
  - when the write fails, the member is not stopped;
  - without a unit, SIGTERM goes to the server only, and the remaining processes are handled only after it has exited.
- **An automated case under a real systemd**: enterprise pipeline, `linux && dqlite`, in a container or VM with systemd as PID 1; under `GPUWORKS_TEST_STRICT=1` a missing systemd fails the case.
  - Setup: an idle single server on a single-member replica, whose unit is rendered by `RenderUnit`.
  - Run `systemctl stop` and assert that:
    - `systemctl show -p Result -p ExecMainStatus` reports `success` and `0`;
    - the log has `database node stopped`, with the helper having exited on the interrupt;
    - there is no `exited unexpectedly`;
    - the unit's cgroup has no processes after the stop.
  - Control run: add a `KillMode=control-group` drop-in and run again, asserting that it reproduces `Result=exit-code`, `ExecMainStatus=1` and `dqlite helper exited unexpectedly`. This proves the case can tell the two KillModes apart.
  - "Exits 0" is asserted only for an idle server. The outcome with work in flight is the one of decision 4, measured by the soak checks below.
- **Manual soak checks**: soak hosts, three members, not part of the offline suite, named after `l4-<pool>-<behaviour>-<topology>`.
  - `l4-ha-soak-member-stop-graceful-three-members`: run `systemctl stop` and `systemctl restart` on each member, once idle and once with an inference stream. Record `Result`, `ExecMainStatus`, the time from `Stopping` to `Stopped` (on the `standard` and `slow-storage` tiers), and the `database node stopped` record.
  - `l4-ha-soak-cluster-upgrade-swap-graceful-three-members`: start the members on the old unit without the drop-in and confirm that the failure reproduces. Then run a `cluster upgrade` that contains this change, and confirm that the swap's stop is already `success` and that the drop-in is in place.
  - `l4-ha-soak-unitless-upgrade-graceful-three-members`: install the members with `--no-service` and run `cluster upgrade`. Confirm that the server exits before the helper and that the log has no `exited unexpectedly`.
  - `l4-gpu3-sqlite-stop-children-cleaned-one-server`: a plain single server with one plugin and the experience environment enabled. Run `systemctl stop` and confirm `success`, that the plugin's log shows it received `/shutdown`, that the cgroup is empty and that the experience environment's port is free.

## Consequences

- Graceful stops, restarts and swaps of cluster members and single-member replicas drain first, then withdraw, and stop the helper last. When idle, or when requests can be cut off within the bounds, the unit ends `inactive` and no longer raises a failure alarm.
- A unit's stop now takes as long as the server's graceful close, instead of tens of milliseconds.
- Paths A to E of decision 4 still end with a non-zero exit or a SIGKILL, which truthfully reports that the stop was not graceful. These paths exist today as well, hidden by the 65 ms exit.
- Decision 3 becomes a convention: when the server gains a long-lived child, the review states which kind it is (stopped in the close path, or tolerates SIGKILL).
- A member stopped without a majority (for example the last of three members stopped one after another) also ends `inactive`, taking about the 5 s of decision 9 plus one election window, at most until the 8 s end (plus at most one 500 ms probe), plus the helper's stop; the log has one `a write of the stopping member was not sent` line for each write not sent, one `the outcome of a write of the stopping member is unknown` line for each write with an unknown outcome, and one summary when it closes (decision 9). With a majority, writes during a stop commit as before and decision 9 does not come into play.
- The time split in the `helperStopWait` comment now matches what actually happens. The comment in `unit.go` about when the unit is rewritten is corrected along with it.

<!-- translation-source-sha256: ed95e972747646218d180ef140977e1b928d433788659e4b72e12063efa58444 # ADR 0112: The Server's systemd Unit Moves to `KillMode=mixed`, and the Server Stops Its Own Children in Order -->
<!-- translation-source-sha256: c0dc3221285a466b8ad84d3a1461d7d177b050d2ccafc9ad769dc4aba36cc1fe ## Background -->
<!-- translation-source-sha256: 330169673de3c8ff261d46dd9e2866230813af6644a9662502947787fecaa313 ## Decision -->
<!-- translation-source-sha256: a187fbb85320aaed10d5890a51312800737e8022e6396447de0e0e4c8ea964c7 ## Out of scope -->
<!-- translation-source-sha256: 8c550338f67f18dbc4e0010b656e96e8c4498304af42902b60819e5e7b60cd5e ## Trade-offs -->
<!-- translation-source-sha256: 7558d7f84afe2067e5193f39d4ebfc85ca3e415c38b043d37d51c738546e7118 ## Verification -->
<!-- translation-source-sha256: 47396f7faab6c38d8c4c3102523cb09b75afc5fff562be916d31fc7757f4ba4a ## Consequences -->
