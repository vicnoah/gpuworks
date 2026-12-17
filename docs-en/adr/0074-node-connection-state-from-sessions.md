# ADR 0074: Authenticated sessions determine displayed connection state; display does not drive recovery grace

Date: 2026-11-18 · Status: accepted; amended 2026-12-04: while a node awaits reconnection (leader changes and control-plane restarts, single server included), its running instances do not make the deployment read offline (product owner decision, 2026-12-04)

## Background

A persisted online node survives a control-plane process restart even when the new Hub has no session for it. Displaying that row directly in nodes, GPUs, images, diagnostics and statistics conflicts with actual routing availability. Writing every node as offline or connecting at startup could instead change scheduling facts and trigger unnecessary replacement.

## Decision

1. **Online requires a live authenticated session.** Hub supplies the connection fact. An unverified hello or claimed UUID cannot change another node's state. Data-lane reconnection does not replace control-lane identity or accept invalid tokens.
2. **Display uses a derived projection, not a scheduling-state write.** A live session displays online. Without one, a persisted online node displays connecting until existing disconnect and stale rules settle it. Explicitly offline nodes keep the existing recovery-phase fold; old offline nodes are not all claimed to be reconnecting.
3. **Public read models share one rule.** Node lists, details, filters, counts, associated GPU/image states, diagnostics and online statistics use this projection. Do not fix only one page or inject Hub callbacks into Store to hide network state inside persistence reads. Load required facts in batches rather than querying per node.
4. **Scheduling and failover keep existing recovery grace.** The controller's per-Run watchingSince/sighted rules continue to allow reconnection. Displaying connecting does not order a running instance deleted or moved. Do not create duplicate instances during grace; a node still missing afterward follows the existing loss policy.
5. **No new stored state or credential self-healing.** Reuse states, recovery phases and authentication facts without adding tables or persisted epochs. Actual token invalidation needs separate evidence; accepting or resetting credentials or trusting a UUID must not masquerade as recovery.

## Trade-offs

- Treating persisted online as current availability invents a fact; writing it differently solely to fix the UI affects scheduling. A derived read model expresses waiting for authentication while preserving control rules.
- A page-specific fix leaves lists, counts and associated views inconsistent. A shared connection projection keeps consumers aligned.
- This is not a new global state machine or multi-control-plane lease design. If connection authority changes, replace the fact provider rather than making each read model guess.

## Verification

Real HTTP read models show a persisted-online node with no session in a new Hub as connecting, with consistent filters and counts. Authentication changes it to online; disconnect follows offline/recovery semantics. Cover invalid tokens, forged UUIDs, GPU/image/diagnostic views and bounded batch reads. Retain short disconnect, long downtime, startup and reconnect controller regressions proving no replacement or duplicate container during grace and normal loss handling afterward.

## Amendment (2026-12-04): a node awaiting reconnection does not make its deployment read offline

The product owner decided on 2026-12-04 to accept this, with a scope that includes control-plane restarts ("Accept, incl. restarts").

**Background.** Decision 2 shows a node that is online in the database but has no session in this process as connecting, yet a deployment's `runtime_state` treats such a node as offline: `deployment.runtimeStateAt` returns `offline` when a running instance's node is not online (`internal/server/deployment/runtime_state.go`). This happens in two ways:

- **Leader changes.** On every leader change in a control-plane cluster, the session ends as `leader_changed`, which writes no offline under [ADR 0110](0110-session-migration.md) decision 2, and the relay then registers the session again on the new leader. For those few seconds the member answering a read (the new leader, or the old leader still answering forwarded requests) holds no session for the node, and the deployment reads `offline` while its container keeps running. A controller handover churn scenario on real hosts read it twice; a three-member test read it 3–18 times per three leader changes.
- **Control-plane restarts.** This is this ADR's original background: a persisted online row survives a process restart, and the new process has no session yet. It happens on a single server and on cluster members alike, after every upgrade or restart, until the agents reconnect.

By the product rule that complexity belongs to the system, a routine leader change or restart must not show the user a deployment offline.

1. **The reconnection window.** A node is in decision 2's wait exactly when it displays connecting, it has been seen before (`last_seen_at` is set), and it is not an offline node that recovery is bringing back (`store.RecoveryUnderway` is false). All three are existing facts; no stored state is added. The window starts when this process holds no session for the node and ends at whichever comes first:
   - the node's session registers in this process and it displays online;
   - existing rules write the node offline. In the current code those writes are:
     - a session end whose reason writes offline: `session_closed`, `ctrl_write_failed`, `ctrl_write_timeout` and `revoked` (the rows of ADR 0110 decision 2 whose "writes the node offline" column is not "no");
     - the handshake that registered and then failed to send `Registered` (the `deregister` on a handshake error in `hub/hub.go`). It ends as `handshake_failed`, which does not keep the node. The "no (never registered)" in that cell of the 0110 table is the behaviour once decision 3.5 is implemented. (Corrected 2026-12-05, ADR 0110 decision 11.2: when the write fails, `writeCtrl` has already ended the session as `ctrl_write_failed`, so that is the reason, not `handshake_failed`; a session that arrived over the member route therefore writes no offline.)
     - the stale sweep: `StaleAfter`, by default 90 s after the last heartbeat, checked every `StaleCheckInterval` (30 s).

   With the defaults the window therefore lasts at most about 120 s after the last heartbeat.
2. **Within the window an instance keeps its last state.** A running instance whose node is in the window does not make the deployment read `offline`: the deployment's `runtime_state`, and the `state` derived from it, take the state the instances last reported (`running` for a running one). An instance's own `state` already is its last report and does not depend on the node's connection; this decision leaves it alone. Only a node that has really gone offline (written offline in the database, including an offline node that recovery is bringing back and that displays connecting) makes the running instances on it turn the deployment `offline`, as before.
3. **After the window.** Once existing rules write the node offline, it displays offline (connecting while recovery brings it back) and the deployment reads `offline` under the existing rule. A real outage therefore reads offline by the stale sweep at the latest, about 120 s. This amendment lengthens and shortens no scheduling or recovery bound: decision 4's controller grace, the stale sweep and SSH recovery are unchanged.
4. **Relation to ADR 0110.** `leader_changed` writes no offline (0110 decision 2), so while a session moves from the old leader to the new one the node stays online in the database, is in the window on every member that does not hold its session yet, and the deployment stays `running`. A session end that writes offline ends the window at once.
   - **The limit until 0110 decision 3.5 is implemented.** The relay may observe the leader change before the old leader does (0110 decision 3.3). The old leader's session then ends as `session_closed`, which in the current code writes the node offline (`deregister` in `hub/hub.go`). That write can land after the new leader's online write, because `deregister` first waits for in-flight report writes (`fenceReports`):
     - the display shows offline until the new leader registers the session; after that the projection reads online;
     - when the offline write lands after the online write, the database holds offline until the node's next status report writes online again. Until then scheduling, and any read that does not project sessions, see offline.

     An offline row cannot be told apart from a real disconnect, so this amendment does not mask it in the display. 0110 decision 3.5 removes both.
   - Once 0110 decision 3.5 is implemented the offline write may come up to about 3 s later (scaled on slower tiers), and the window grows by the same amount; after that the node reads offline as usual.

**Scope.**

- **It applies to both cases:** cluster leader changes, and control-plane process restarts (including a single server's upgrades and restarts). After a restart, deployments keep their last state, not offline, until the agents reconnect.
  - **A graceful stop writes no offline (2026-12-04 amendment, GWKS-744).** The first implementation covered only leader changes: on a graceful stop (systemd stop, an upgrade) sessions ended as `session_closed` and wrote offline, so the nodes turned offline in the database at the instant of the stop and deployments read `offline` after the restart until the agents reconnected. Now sessions end as `stopping` when the process stops, which writes no offline ([ADR 0110](0110-session-migration.md) decision 2), and the nodes are in the window in the new process. A killed process never wrote anything. A member that keeps running and stops only its business generation is unchanged. Agents relayed through a stopping non-leader member were not covered at first, and their sessions on the leader still wrote offline; ADR 0110 decision 11 (2026-12-05 amendment, GWKS-746) makes a session that arrived over the member route write no offline when it ends because its connection ended, and the leader's in-process relay end its local session as `leader_changed` when it moves the agent. The window of such nodes then ends only by the stale sweep, with the bound still the roughly 120 s of item 1 above.
- **Fields changed:** only a deployment's `runtime_state` and `state`. Everything that reads that state follows, such as the monitor inventory's deployment state and the batch model availability (`deployment.EffectiveState`).
- **Unchanged:**
  - `ready_replicas` and `asleep_replicas` still count the way the gateway judges a replica (`deployment.standingOf`: the replica leader's node must have a session in this process), so a replica in the window does not count as ready;
  - the node itself still displays connecting under decision 2.

**Trade-offs.**

- When an agent really disappears together with the control-plane process and no member writes it offline, the deployment keeps reading `running` within the window, for up to about 120 s. That covers two cases: the leader holding the session and the agent are lost together, or the agent is already gone when the control plane restarts. ADR 0110 decision 11 (2026-12-05 amendment) adds a third: an agent joined through a non-leader member vanishes (alone, or together with that entry member). The gateway only waits for a session for a node heard from within the last 30 s (`hub.Reconnecting`) and answers 503 for it after that, which is when batches see a failure. In return, a routine leader change, upgrade or restart no longer flashes offline. The window's length comes from the existing stale rule; no display-only bound is added.
- A deployment could instead show a new state such as connecting within the window. That needs a new deployment state, copy and filter value, for something that only says the control plane is changing leaders or has just restarted and asks nothing of the user, so it is not taken.
- Judging by the node's displayed connecting alone is not enough: an offline node that recovery brings back also displays connecting, and its instances really are not serving. Hence the conditions that it is not under recovery and that it has been seen.

**Verification.**

- Unit test (`internal/server/deployment`): a running instance on a node that is online in the database but has no session in this process makes the deployment read `running`, which is also the case after a restart; after the stale sweep writes the node offline it reads `offline`; an offline node that recovery is bringing back, and a node written offline, read `offline`.
- Three-member database test (`-tags dqlite`, the real database helper): three leader changes in a row, with the agent attached through each kind of member, while the test watches every member's store for an offline write of the node. Without one, no deployment read and no node read on any member says `offline`. With one it is only logged (the 0110 decision 3.5 limit above); the implementation of 0110 decision 3.5 makes the assertion unconditional.

<!-- translation-source-sha256: a02549e2eef26ef7a0fe42ae7f02395d19588b0765fa3fc5724e781e1e0ee93c # ADR 0074: Authenticated sessions determine displayed connection state; display does not drive recovery grace -->

<!-- translation-source-sha256: d5fca545d832dce19d9775a32e9e78758a1a1ce03cee10ce219648fbf9cd0c1f ## Background -->

<!-- translation-source-sha256: d7c789e9bd666af0010836fda02dac36d1e4bae595afee33526187d542ec5007 ## Decision -->

<!-- translation-source-sha256: 61296fa38fea0612f717ee7a843e716de7e20f6053e8a178d0ce9d475a6e35fc ## Trade-offs -->

<!-- translation-source-sha256: 8f3124f5f9f2e50a35f1844b4b29f6713afad6b85013574782427cb78fc4a195 ## Verification -->

<!-- translation-source-sha256: a35dd6d266caa23fa1ebc5e0993e0b210b6987abdf1bd7543428ee6fded3fd4a ## Amendment (2026-12-04): a node awaiting reconnection does not make its deployment read offline -->
