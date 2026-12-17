# ADR 0124: Benchmark Runs Can Queue on a Resource Conflict: a `queued` State, Admission in a Store Transaction, and Admission and Server-Origin Execution Only in the Leader's Term

Date: 2026-12-04 · Status: Accepted, implemented (GWKS-473; the product owner adopted every recommendation of the design memo on 2026-12-04); refines [ADR 0105](0105-held-actions.md) decision 8 and adds one row to the placement table in the "background worker placement" part at the end of [ADR 0109](0109-member-serving-state.md) decision 2

2026-12-04: a queued run that loads through the gateway has the gateway credential stored at creation checked at admission, and ends as failed with `BENCHMARK_CREDENTIAL_EXPIRED` when it is no longer valid; see the 2026-12-04 amendment at the end. Implemented.

## Background

GWKS-473 asks for "queueing tasks by resource conflict". When two benchmark runs contend for the same load origin, the same deployment or the same node, the later one should be able to wait for the earlier one to finish. Today it can only be refused or forced to run at the same time.

- **Today a conflict only refuses.** There are four conflict kinds (`internal/server/api/benchmark_conflict.go`):
  - the same load origin (`load_origin`);
  - the same deployment (`deployment`);
  - different deployments on the same target node (`target_node`);
  - a server-origin execution running in this process (`server_active`).

  A create with a conflict gets a 409 `BENCHMARK_RUN_CONFLICT` or `BENCHMARK_SERVER_ACTIVE`. When the request carries `allow_conflict`, the run is created anyway and records the warning `BENCHMARK_CONFLICT_OVERRIDDEN`. The console asks the user to confirm in a dialog, then resends with `allow_conflict`. ADR 0105 decision 8 classes `allow_conflict` as a synchronous re-confirmation: it is not persisted and does not span time.
- **The check and the create are not one transaction.** `benchmarkConflicts` reads first and `CreateBenchmarkRun` writes afterwards, so two creates that arrive together can both see "no conflict". The in-process register of server-origin executions (`benchmarkExecutions`) covers only its own process.

  GWKS-718 already fixed the history read in the conflict check. `store.ActiveBenchmarkRuns` (`store/benchmark_active.go`) reads only unfinished runs over the state index and looks up their target nodes in batches, so its cost follows the number of unfinished runs, not the history. This ADR keeps it.
- **Lifecycle.**
  - The states are `pending → running → done | failed | canceled` (`validBenchmarkTransition` in `store/benchmark.go`), and `benchmark_runs.state` is indexed.
  - An agent-origin run reaches its node through desired state, which lists only `pending` and `running` (`store/deploy.go`).
  - A server-origin run is executed by a goroutine that the create request's handler starts (`api/benchmarks.go`, `api/benchmark_execution.go`). It is registered in the memory of the process that ran the handler.
- **Server-origin execution belongs to no term.** In a control-plane cluster the leader answers every business request (`app/member_forward.go`), so the goroutine starts on whichever member was leader at create time. It is not part of that leader's term, so after a leader change it keeps generating load on the old leader.
  - A cancel answered by the new leader finds no execution in its own process. It writes the run `canceled` and reports success while the load keeps running.
  - `RecoverServerBenchmarkRuns` fails every `pending` and `running` server-origin run (`BENCHMARK_SERVER_RESTARTED`). It is called at every member's startup (`app/startup_state.go`), so a follower restart also fails a run the leader is executing. This is inferred from the code and not reproduced. It is the same class of error as the batch misjudgement GWKS-705 fixed.
- **Background worker placement (GWKS-705, on master).**
  - Every background loop declares its placement in `businessWorkerPlan` (`app/business_workers.go`) with `leaderterm.Leader(name, run)` or `leaderterm.Every(name, reason, run)`.
  - `leaderterm.RunTerm` runs the leader-only workers in one leadership term. At term end it cancels them and waits for them to return, up to the drain limit `termDrainLimitFor` (5 s stretched by the storage tier, and never shorter than the final-write limit plus 2 s: 7 s on `slow-storage`), before it records the loss of leadership.
  - Every term starts from fresh state. `beginTerm` clears the controller's term memories, and `TestEveryControllerFieldIsTermClassified` requires every field to be classified. Node failover's term state is cleared at term end by the `end` that `nodeFailover.lead()` returns (`controller/node_failover_term.go`).
  - A worker with external side effects **claims before it acts** in the replicated database: a conditional update, with `RowsAffected` deciding whether the claim succeeded.

## Decision

1. **A new state, `queued`, comes before `pending`.**

   ```
   queued ──准入──> pending ──执行体开始──> running ──> done | failed | canceled
     │  └──准入时目标已不存在──> failed（BENCHMARK_TARGET_GONE）
     └──用户取消 / 等待超过上限──> canceled（用户取消 | BENCHMARK_QUEUE_EXPIRED）
   ```

   (Labels: 准入 = admission; 执行体开始 = the executor starts it; 准入时目标已不存在 = the target is gone at admission; 用户取消 / 等待超过上限 = user cancel / waited past the maximum; 用户取消 = canceled by the user.)

   - `validBenchmarkTransition` gains only `queued → pending | failed | canceled`.
   - `ApplyBenchmarkStatus` never moves a queued run. No executor has seen it yet, so any status for it can only be a stale report, and the existing transition check drops it.
   - A queued run never reaches an executor:
     - desired state lists only `pending` and `running`, so neither the agent nor the protocol changes;
     - the server-origin executor claims only `pending` runs (decision 6).
   - A queued run counts as unfinished: it must be cancelled before it can be deleted (`ErrBenchmarkActive`), as today.
   - Held actions (ADR 0105): a held benchmark create runs its create only after approval, and that create then enters admission. Approval comes first and queueing second. The two mechanisms are not nested.

2. **A conflict policy `conflict_policy`: `refuse` | `queue` | `start`. The API default stays `refuse` (409); the console defaults to queueing.**
   - `refuse`: a conflict gets a 409 with today's code and params, plus a new param `queue_position`, the position the run would take if queued. The dialog uses it to say "Queue (position n)".
   - `queue`: a run with no conflict goes straight to `pending`. A run with a conflict is created `queued`, and the response is 202.
   - `start`: the run is created `pending` and records `BENCHMARK_CONFLICT_OVERRIDDEN`, the same as today's `allow_conflict`.
   - `allow_conflict: true` is still accepted and means `start`. A request that states both with different meanings gets 400 `BENCHMARK_CONFLICT_POLICY_AMBIGUOUS`.
   - Scripts that rely on the 409 are unaffected. Only callers that state `queue` get the new behaviour.
   - The console's conflict dialog has three actions:
     - "Queue (position n)", the primary action;
     - "Start now anyway", the secondary action: today's forced start, with its warning about distorted measurements;
     - Cancel.
   - The policy itself is not persisted. A run that is `queued`, or that carries `BENCHMARK_CONFLICT_OVERRIDDEN`, already shows which choice was made.
   - **Refines ADR 0105 decision 8.** `allow_conflict` (that is, `start`) stays a synchronous re-confirmation and is not persisted. `queue` is a new choice that spans time: it becomes the run's state and is carried out by decision 4's admission loop.

3. **Admission rule: first come, first served among conflicting runs. v1 has no priority.**
   - The rule is a pure function in a new leaf package, `internal/server/benchqueue`. It does not depend on `store`; `store` and the executor both call it.
   - A queued run R is **admissible** if and only if:
     - no `pending` or `running` run conflicts with R; **and**
     - no queued run with a smaller id conflicts with R.
   - The conflict kinds and their meanings do not change (`load_origin`, `deployment`, `target_node`).
   - `server_active` folds into `load_origin = server`. Both admission and create are decided in a store transaction (decision 4), and a `pending` run already counts as occupying its origin. The in-process register is no longer needed to cover the window before the executor writes its first status.
   - The external code does not change: a conflict between server-origin runs is still refused with `BENCHMARK_SERVER_ACTIVE`.
   - Arrival order is the auto-increment id, which is already persisted, so no column is added.
   - A run waiting earlier in line blocks later runs that conflict with it, even while it is itself still blocked, so conflicting runs cannot starve each other. A run that conflicts with nobody starts at once and waits for nobody.
   - Evaluation is linear:
     1. Build three maps from the unfinished runs: "load origin → first holder", "deployment → first holder" and "node → first holder".
     2. Walk the queued runs in id order and extend the same maps.

     Each pass is O(unfinished + queued), not a pairwise comparison.
   - Priorities and manual reordering are not in v1. They need a new persisted rank.

4. **Admission has exactly two entry points, each one write transaction in `store`.**
   - **At create.** `CreateBenchmarkRun(run, policy)` does the following in one transaction:
     1. It reads the `queued`, `pending` and `running` runs over the state index (the same read as `ActiveBenchmarkRuns`, plus `queued`) and looks up their target nodes in batches.
     2. It applies decision 3's rule.
     3. It inserts the run as `pending` (admissible, or `start`) or as `queued` (`queue`). Under `refuse` it inserts nothing and returns the conflicts.

     Write transactions are serialized, so two creates that arrive together cannot both see "no conflict". This closes today's race between the check and the create, with no in-process lock:
     - on a single server, the store has one write connection (`SetMaxOpenConns(1)` in `database_open.go`, the same ground `AIConfig`'s read-then-write rests on);
     - on a cluster, write transactions are serialized on the dqlite leader, and create and admission both happen only in the leader's process.

     A transaction that meets busy when it writes after its reads is retried as a whole, not returned to the user as an error. A run created directly as `pending` has `admitted_at` equal to `created_at`.
   - **The admission loop.** It runs only on the leader (decision 6). Each pass:
     1. It reads the `queued`, `pending` and `running` runs and applies the rule to find this pass's candidates.
     2. It re-checks each candidate's target and takes its target snapshot (decision 5).
     3. It runs one write transaction, `AdmitBenchmarkRuns`:
        - Queued runs past the maximum wait are written `canceled`.
        - Candidates whose target is gone are written `failed`.
        - The transaction **re-reads the runs and applies the rule again**. Each candidate that is still admissible is moved with the conditional update `SET state='pending', admitted_at=?, target_snapshot=? … WHERE id=? AND state='queued'`, and its change warning is written in the same transaction.
        - A candidate that became inadmissible after step 2 stays `queued`, and its snapshot is discarded.
     4. After the commit, one `benchmark` change is published for each run admitted, expired or failed.
        - For an agent-origin run, the loop calls `NodeSync.SyncNode` once for its load-origin node, and the existing desired-state path delivers the run.
        - A server-origin run is claimed by the executor (decision 6).
   - **Wake-ups.** The loop wakes on `benchmark` changes on the bus (a run ending, a cancel, a new queued run) and on an `instance` moving or being deleted, because target nodes change. Wake-ups are coalesced into at most one pass per 500 ms. A separate 30 s timer runs a pass for expiry only. When no run is queued (one count over the state index), the pass is skipped, so the churn of 3000 instances causes no admission reads while the queue is empty.
   - The update is conditional, so even two loops running at once during a leader-change overlap cannot admit the same run twice ("claim before acting").

5. **Admission re-checks the target and retakes the snapshot, and warns when the snapshot changed.**
   - **Target gone.** The run is written `failed` with the code `BENCHMARK_TARGET_GONE` and params `{what, id}` (`what` is `deployment`, `instance` or `node`) when any of these is true:
     - the deployment has been deleted;
     - the instance named by `instance_uuid` no longer exists;
     - the load-origin node has been deleted.
   - **Leader instance moved.** When the deployment's leader instance moved to another node, the target node is re-resolved from the current placement before the rule is applied. A run is never admitted onto a node another run is measuring.
   - **Load-origin node offline.** This is not a failure. The run is admitted to `pending` as usual and waits for the node to come back, as today.
   - **Snapshot.** The target snapshot taken at admission replaces the one taken at create. It is written to the existing `target_snapshot`, so it records what the run actually measured.
     - When the image digest, launch arguments or replica set differ from the create-time snapshot, the run records the warning `BENCHMARK_TARGET_CHANGED_WHILE_QUEUED`, in the existing `warnings` list.
     - The tokenizer and dataset resolved at create are part of the plan and do not change at admission.
   - The snapshot code moves from `api`'s `benchmarkTargetSnapshot` into the executor's package (decision 6), so create and admission use the same code.

6. **The admission loop and the server-origin executor move out of `api` and run only in the leader's term. Their state belongs to that term and is discarded with it.**
   - **Owner.** A new package, `internal/server/benchexec`, owns:
     - the admission loop;
     - the server-origin executor, moved from `api/benchmark_execution.go` and the goroutine in `api/benchmarks.go`;
     - the target snapshot, moved from `api/benchmark_snapshot.go`.

     `api` only decodes, calls the narrow interfaces of `store` and `benchexec`, and maps `Kind` to an HTTP status. `app` only assembles: it constructs `benchexec` and registers one row in `businessWorkerPlan`. It adds no goroutine to `Run`.
   - **Placement.** This ADR adds one row to the placement table at the end of ADR 0109 decision 2 (written into 0109 with this ADR, marked not yet implemented): `benchmarks` (benchmark admission and server-origin execution), leader-only. The problems it had on followers:
     - the execution goroutine belonged to no term, so after a leader change it kept generating load on the old leader, and the new leader could not cancel it;
     - `RecoverServerBenchmarkRuns` ran at every member's startup, so a follower restart failed runs the leader was executing.

     It is registered as `leaderterm.Leader("benchmarks", exec.RunTerm)`, and `TestBusinessWorkerPlacements` asserts the row.
   - **Term state.** This ADR has only two pieces of in-memory state:
     - the server-origin runs executing in this term (run id → cancel function and done signal);
     - the admission loop's coalesced wake-up.

     Both are local values created by each `RunTerm` call. They are not fields of a long-lived `benchexec` object and are not on `Controller`. `TestEveryControllerFieldIsTermClassified` is therefore unaffected, and no `beginTerm`-style reset is needed: the state starts empty at term start and is discarded when `RunTerm` returns.

     A cancel request reaches this term's executions through a lock-protected "current term" pointer on `benchexec`, which `RunTerm` sets when it starts and clears before it returns. A nil pointer means this member has no term right now, and so no execution.
   - **Term start.** In order:
     1. Every `running` server-origin run is written `failed` with the code `BENCHMARK_SERVER_RESTARTED`. The term has just started and has executed nothing yet, so any `running` run was left by an earlier term, in this process or on another member.

        Server-origin runs with `state = 'pending' AND admitted_at IS NULL` are failed the same way. These rows were left by the binary from before the upgrade. There, the handler started the execution goroutine as soon as it created the row, and the row became `running` only with the first status. Before that, the probe, the dataset and tokenizer loading and the warmup may already have sent load, so they are handled by today's rule. Every `pending` row written after this ADR carries `admitted_at` (decisions 4 and 8).
     2. The executor claims the `pending` server-origin runs and starts executing them.
     3. The admission loop runs its first pass.

     `pending` server-origin runs with `admitted_at` are not failed. In this ADR such a run means "admitted, but no executor has started it yet": no load has been sent, so the new term can safely execute it. This also avoids misjudging runs created after the member became leader but before its term started.

     A single server's whole `Run` is one term. On a single server the behaviour therefore matches today's startup recovery, except that `pending` runs written after this ADR are now executed instead of failed. `RecoverServerBenchmarkRuns` is no longer called at every member's startup.
   - **Claim before acting.** Before the executor starts a run, it claims the run with the conditional update `pending → running`, writing `started_at` too (`WHERE id=? AND state='pending'`). It generates load only when `RowsAffected` is 1.

     So during a leader-change overlap the old term and the new term cannot both execute the same run. When the new term's step 1 has failed a run, the old term's later status writes for it are rejected by the terminal-state guard.

     The old term may still claim a `pending` run during the overlap and then stop with its term, leaving nobody to write its outcome. So once the overlap window has passed after term start (`leaderTermOverlap`: `leaderFreshness` stretched by the tier plus the drain limit `termDrainLimitFor`), the executor repeats step 1, for the `running` runs this term is not executing only.
   - **Every write of the executor is made under the term's context.**
     - The claim and the status, sample, warning and detail-reference writes all use the term's context (`db.WithContext(termCtx)`). The executor checks `ctx.Err()` before it claims, and each execution's context derives from the term's context.
     - Under ADR 0109, a worker stuck past the drain limit still has the loss recorded, but its goroutine may still be alive. A dqlite member that is not the leader can still write, too: its writes are forwarded to the leader.
     - The term's context is cancelled once leadership is lost. So an abandoned old executor can neither claim a run nor write anything afterwards.
     - The old term can claim only before its context ends, that is, within the overlap window. The one sweep after the overlap window is therefore enough, and no periodic re-sweep is needed.
   - **Term end.**
     - When `RunTerm`'s context is cancelled, every execution's context is cancelled with it (executions derive from the term's context), and the load stops.
     - `RunTerm` returns only after every execution has returned, within the drain limit (`termDrainLimitFor`).
     - An execution uses `context.Cause` to tell "term ended" from "user cancelled". At term end it writes neither `canceled` nor a failure, because an isolated old leader may be unable to write. The next term's step 1 writes `BENCHMARK_SERVER_RESTARTED` instead.
     - The points and samples the execution had collected by term end are kept as usual.
     - Samples and warnings the old term wrote during the overlap, after the new term's step 1, are kept too. They are not bound by the state guard, and they span at most one overlap window. They measure load that really happened, and their times are later than the run's `ended_at`, the same class as the late samples ADR 0110 records. The report draws them by sample time. The run's verdict stays `failed` + `BENCHMARK_SERVER_RESTARTED`, so they are not presented as a complete measurement.
   - **Cancel.**
     - `CancelBenchmarkRun` accepts `queued`. A queued run becomes `canceled` at once, with no RPC and no executor to stop, and the response is 200.
     - A server-origin cancel writes `canceled` first. It then asks this member's current term to stop that execution and waits, with the same bound as today's `benchmarkCancelTimeout`; a timeout is still reported as unconfirmed.
     - The executor also subscribes to `benchmark` changes and stops a run it is executing when that run becomes `canceled`.
     - An execution never outlives its term, so "the leader finds no execution" means this member is not generating load. During a leader-change overlap, the old leader's execution runs for at most the overlap `leaderTermOverlap` more (`leaderFreshness` stretched by the tier plus the drain limit `termDrainLimitFor`).
     - Agent-origin cancel does not change.
   - **Benchmark artifacts are member-local.** Server-origin detail is written to the `BenchmarkArtifactDir` of the member that executes the run. With execution moved into the term, it is still written only on the leader of the time. How artifacts become available across members belongs to [ADR 0120](0120-member-local-data-in-a-cluster.md) and step 2 of [ADR 0095](0095-material-references-bind-through-publication.md); this ADR does not change it.

7. **Maximum wait: a site setting, 24 h by default.**
   - The setting key is `benchmark_queue`. Its value is one named type, `store.BenchmarkQueuePolicy{MaxWaitSeconds}`, stored as whole JSON like the other policy settings. It ranges from 60 s to 7 days, with a default of 86400.
   - Expiry is judged on the leader's clock against `created_at`. A queued run with `created_at + max_wait <= now` is written `canceled` in the admission loop's transaction, with the code `BENCHMARK_QUEUE_EXPIRED` and the param `waited_s`.
   - No retry: an expired or failed queued run is not queued again. The console offers "run again" on every finished run, which creates a new run from the same plan.
   - When the setting is lowered, runs already queued are judged by the new value. A change affects only runs not yet admitted.

8. **The only new persisted fact: `benchmark_runs.admitted_at` (a nullable time, observed).**
   - The admission transaction writes it, on the leader's clock.
   - `started_at` cannot stand in for it. `started_at` is when the executor started. For an agent-origin run it also includes the node receiving desired state and loading the dataset and tokenizer. "Timing, throughput and statistical interpretation" in the [benchmark reporting standard](../dev/benchmark-reporting-standard.md) requires queueing to be kept apart from processing time.
   - Two durations are derived and not persisted:
     - queue wait = `admitted_at − created_at`;
     - dispatch delay = `started_at − admitted_at`.

     When `admitted_at` is null (a run from before the migration, or one never admitted), the wait is **unknown**, not 0. A run admitted at once has a wait of 0 s, which is an observed 0, not an assumption.
   - Not recorded:
     - the conflict policy, because the state and the warning already show it;
     - what the run waited behind. While it is queued, the server derives that and sends it in the DTO. After admission, the runs that released it can be read off their `ended_at`. The blocker set is a fact the report does not need to judge the measurement.
   - **Measurement windows do not change.** Throughput and wall-clock windows start at the first point's start, never at `created_at`.
     - The report's timing section shows "queued X (observed, server admission clock)" next to the measurement window, with its source.
     - On a cluster, `created_at` and `admitted_at` may come from different members' clocks. The report names the source of both, as ADR 0110 already notes for curve samples.
   - **Migration.**
     - It adds `benchmark_runs.admitted_at`. The schema and the version marker are written in one transaction, with tests for idempotence and an injected mid-way failure.
     - Existing rows stay null and read as unknown. There is no backfill, because no truthful value exists.
     - If `EXPLAIN QUERY PLAN` shows a temporary B-tree for `state IN (…)` with the id ordering, the same migration adds a composite `(state, id)` index.

9. **API, DTO and console: the server computes every number and sends it down; the console makes no decisions.**
   - `POST /api/v1/benchmarks` gains `conflict_policy` (decision 2). `queue` gets a 202 with `state: "queued"`.
   - The benchmark DTO:
     - `state` can be `queued`;
     - `queue: {position, blockers: [{run_id, run_name, kind}], expires_at}`, present only while queued;
     - `admitted_at`;
     - `queue_wait_ms`, null when unknown;
     - `can_cancel` and `can_delete`.

     Position and blockers are computed once per list request from the same small set of runs (`queued`, `pending`, `running`), never per row against history.
   - `POST /api/v1/benchmarks/{id}/cancel`: a queued run becomes `canceled` at once with a 200, and does not take the unconfirmed-stop path.
   - `GET /api/v1/benchmarks/meta` gains `queue_max_wait_s` and the conflict-kind dictionary, so the wizard's text comes from the server.
   - New codes, each with en/zh text in the same change:
     - errors `BENCHMARK_QUEUE_EXPIRED`, `BENCHMARK_TARGET_GONE` and `BENCHMARK_CONFLICT_POLICY_AMBIGUOUS`;
     - the warning `BENCHMARK_TARGET_CHANGED_WHILE_QUEUED`.

     The text of `BENCHMARK_SERVER_RESTARTED` is changed to cover a leader change as well ("the server executing this run stopped: a restart or a leader change"). The code stays the same.
   - The dashboard shows the queued and running counts separately, both computed by the server. `CountActiveBenchmarkRuns` counts only `pending` and `running`, and `queued` is counted separately.
   - Console:
     - the list shows "Queued · position n · waiting for <run name>";
     - the detail timeline shows queued → admitted → started → ended, with the observed wait;
     - the report's environment section shows the queue wait and its source.

## Options Not Taken

- **Queue only in `store`, run the admission loop on every member, and leave server-origin execution in `api`.**
  - The change is smaller. But a server-origin run admitted by the loop has no HTTP handler to start it, so every member would have to scan for unstarted `pending` runs and claim them with a conditional update.
  - Execution would stay spread across members, and cancel would still miss executions.
  - This builds the queue on the problem GWKS-705 closes.
- **No queue on the server; the console retries.** Closing the browser loses the run, other users cannot see the queue, and the report records nothing.
- **Queue by default in the API.** This matches the ticket literally, but today's 409 would become a 202 `queued`, and scripts that rely on the 409 would change behaviour. The product owner chose to keep the 409 and make queueing the console's default.
- **Take the snapshot at create and not again at admission.** The record would then not describe what the run actually measured. The deployment may have been upgraded during hours in the queue.
- **Derive the queue wait from `started_at` instead of adding `admitted_at`.** That would count the node receiving desired state and loading the dataset and tokenizer as queueing, which breaks the reporting standard's rule that queueing and processing time are kept apart.

## Trade-offs

- **First come, first served among conflicting runs, with no priority.**
  - Gain: simple, explainable, and nothing starves.
  - Cost: an urgent run has to wait. The user can choose "Start now anyway" (with the distortion warning) or cancel the runs ahead of it.
- **One site-wide maximum wait, not one per run.**
  - Gain: no new column.
  - Cost: a single run cannot be given a longer wait.
- **A `pending` server-origin run is executed in the new term instead of being failed at startup as today.**
  - Reason: in this ADR, a `pending` run with `admitted_at` means no load has been sent yet. Rows left from before the upgrade, without `admitted_at`, are still failed by today's rule.
  - Cost: a run admitted just before a leader change may start a few seconds later on the new leader, with its snapshot taken at admission.
- **The executor writes no final status at term end; the next term writes the failure.**
  - Gain: an isolated old leader cannot write to the replicated database, so leaving the failure to the next term's start means no execution needs its own `termFinalWriteFor` bound.
  - Cost: between the old term's end and the new term's start, the run still shows `running` in the database.
- **Admission in two steps: the snapshot outside the transaction, the decision again inside it.**
  - Reason: the snapshot reads the deployment and instances and may be slow, so it stays out of the write transaction. Applying the rule again inside the transaction keeps the result correct.
  - Cost: a candidate that changed after step 2 just waits for the next pass.

## Consequences

- A conflict now offers three choices instead of "refuse or force a start". The API's default behaviour is unchanged.
- This change closes four problems:
  - the race between the check and the create;
  - server-origin execution outliving the term;
  - cancel not finding the execution;
  - follower restarts misjudging runs.
- Added: one state, one nullable column, one setting, one leader-only worker and four codes. The text of `BENCHMARK_SERVER_RESTARTED` changes.
- `api` loses about 400 lines (conflicts, execution, snapshot), `benchexec` is new, and `app` gains only one registration row.
- Dependency direction:
  - `benchqueue` is a leaf package, and `store` and `benchexec` depend on it;
  - `api` depends on `benchexec`'s narrow interface;
  - `benchexec` does not depend on `api`.

## Verification

- **`benchqueue` rule**, as pure table tests:
  - first come, first served among conflicting runs;
  - runs that do not conflict run in parallel;
  - a run waiting earlier in line that is itself blocked still blocks later runs;
  - after the leader instance moves, the rule judges by the new node.
- **`store`:**
  - a concurrent-create test proves two creates cannot both enter as `pending`, run on both stores, single-server SQLite and dqlite (the real helper);
  - two admission loops each run one pass against one database, and every run is admitted once;
  - the transition table includes `queued`;
  - the migration's schema, marker, idempotence and mid-way failure rollback.
- **Admission transaction:**
  - expiry writes `canceled` + `BENCHMARK_QUEUE_EXPIRED`;
  - a missing target writes `failed` + `BENCHMARK_TARGET_GONE`;
  - a changed snapshot records the warning;
  - a candidate found outside the transaction that became inadmissible inside it stays `queued`.
- **Term**, driven through the production `RunTerm`:
  - at term end every server-origin execution has returned, the run is still `running`, and no `canceled` was written;
  - the next term's start writes it `BENCHMARK_SERVER_RESTARTED`, then claims and executes the `pending` runs;
  - a run the old term claimed after the new term started is written `BENCHMARK_SERVER_RESTARTED` once the overlap window has passed, and the runs this term is executing are not touched by that check;
  - after the term's context ends, neither the executor's claim nor its writes succeed;
  - a `pending` server-origin run left from before the migration (`admitted_at` null) is written `BENCHMARK_SERVER_RESTARTED` in the first term after the upgrade, not executed;
  - a follower does not start `benchmarks`, and a follower restart changes no run's state. These tests fail on master first.
- **Cancel:**
  - a queued run becomes `canceled` at once;
  - this term's server-origin run is stopped and waited for until it returns;
  - on a member with no current term, cancel does not wait.
- **API**, with literal wire JSON and round-trip checks:
  - the three `conflict_policy` values and the `allow_conflict` mapping;
  - the 400 when the two contradict;
  - `refuse`'s 409 with `queue_position`, and `queue`'s 202;
  - the DTO's `queue`, `admitted_at` and `queue_wait_ms` (null when unknown).
- **Scale.** A new process-level fleet test: 1000 queued agent-origin runs across 200 nodes drain as runs finish. It asserts the server CPU-seconds of the admission passes, and that no pass reads `benchmark_runs` rows outside `queued`, `pending` and `running`. It also covers instance churn with an empty queue, asserting that the admission loop makes no admission reads.
- **Console**, with RTL:
  - the conflict dialog's three actions;
  - the list's queued text;
  - queueing and admission in the detail timeline;
  - the loading, empty and error states.

## Implementation

1. This ADR merges.
2. One PR covers the server side, after GWKS-291 part 2b merges (2b adds `container_limits` in `api/benchmark_snapshot.go`, which moves to `benchexec` with the snapshot):
   - `benchqueue`;
   - `store`: the state, transactional admission, the migration and the setting;
   - `benchexec`: the admission loop, the executor and the snapshot, moved from `api`;
   - the row in `businessWorkerPlan`;
   - the API and the codes;
   - the `benchmarks` row in ADR 0109's placement table turned from not yet implemented to implemented.
3. One PR: the console (dialog, list, detail, dashboard) and the report's timing section.

## Amendment (2026-12-04): Admission Checks the Credential Stored for a Run That Loads Through the Gateway

The GWKS-473 implementation review found this gap. A run that loads through the gateway (a managed instance with the server as load origin) stores a gateway credential at creation, and the executor uses it to call `/api/v1/playground/v1` over loopback. The credential is the create request's own sign-in. A request that carried a platform token stores that token. Otherwise the server signs a new session token for the request's signed-in identity; it carries the sign-in session's id and lives as long as signed tokens do (`auth.NewTokenSigner`, 24 h by default). Before queueing, a run was executed right after it was created, so its credential was always fresh. With queueing, a run can wait up to the longest wait (24 h by default, up to 7 days, decision 7) before admission. By then the session token may have expired, the sign-in session may have ended, a platform token may have expired or been deleted, and the account may have been disabled or locked ([ADR 0100](0100-account-and-tenant-states.md)). The gateway refuses every request, and the run ends with every request failed (for example, all warmup requests failed). Nothing in its verdict says why or what to do. A run against an external endpoint stores the key of the user's own endpoint, whose validity the platform cannot judge, and a run that reaches an instance directly from an agent carries no credential. Neither is affected by this amendment.

1. **Admission checks the credential, and the check is the gateway's authentication.** Decision 5's recheck takes one more step for a candidate that loads through the gateway: with its target still present, it asks the gateway's authentication whether the credential would be accepted now. The rule is not written a second time in `benchexec`. `benchexec` declares a narrow interface in its own `Deps`, `GatewayCredential func(bearer string) error`, and `app` wires it at assembly to `api`'s `GatewayCredentialCheck`. That function runs `authenticateIdentity`, the step the gateway's route also takes, on a request carrying only the credential. For a session token this covers the signature and expiry, the sign-in session existing and unexpired, the session's account being the token's account, and the account's state. For a platform token it covers the token existing and unexpired, and the account's state. The dependency direction does not change: `benchexec` does not depend on `api`, and `app` depends on both. A later change to the gateway's authentication changes admission's check too.
2. **Two kinds of error separate "refused" from "cannot be checked".** The interface returns `nil` when the gateway would accept the credential. It returns `*benchexec.CredentialRefused{Reason}` when the gateway would refuse it, with `Reason` one of the reasons below. Any other error means the credential cannot be checked now, for example when reading the session or token returns a store error. `api` turns only authentication's definite answers into `CredentialRefused`: `auth.ErrExpiredToken`, `auth.ErrInvalidToken`, `store.ErrNotFound` (the session is gone), `store.ErrUserDisabled` and a platform token's disabled owner, `store.ErrAccountLocked`, and an invalid platform token (`store.ErrInvalidPlatformToken`, which authentication turns into `auth.ErrInvalidToken`). Everything else is returned as it is and counts as not checked.
3. **A refused credential ends the run as failed, with its reason.** A refused candidate is written as `failed` in the admission transaction, with code `BENCHMARK_CREDENTIAL_EXPIRED` and the param `reason`. It takes the same path as a target that is gone (`BENCHMARK_TARGET_GONE`): conditional on still being `queued`, one `benchmark` change after the commit, no admission, and no request sent. Decision 1's state diagram gains `queued ──credential refused at admission──> failed (BENCHMARK_CREDENTIAL_EXPIRED)`; the transition table does not change (`queued → failed` is already allowed). `reason` is a closed set, one value per answer of authentication:

   | `reason` | Authentication's answer | What the user does |
   |---|---|---|
   | `token_expired` | The session token is past its signed lifetime | Sign in again and run it again |
   | `token_invalid` | The session token's signature or content no longer verifies (for example, the server's key changed) | Sign in again and run it again |
   | `session_ended` | The sign-in session the token carries no longer exists: signed out, idle or absolute timeout, or deleted with the rest when the account was disabled or locked (so a session-token run reads this reason in those two cases) | Sign in again and run it again; if sign-in fails, ask an administrator to enable or unlock the account |
   | `platform_token_invalid` | The platform token expired or was deleted (authentication does not tell the two apart) | Run it again with a valid platform token |
   | `account_disabled` | The account is disabled | Ask an administrator to enable the account, then run it again |
   | `account_locked` | The account is locked | Run it again once the account is unlocked |

   A locked account fails the run at once, without waiting for the lock to lift. A lock may last long or never lift by itself; a run left in the queue would only wait until it expires, and the user would not see why.
4. **A check that cannot be made is not a refusal.** When the credential cannot be checked, this round makes no decision. The candidate stays `queued` and is checked again next round, as when rechecking the target hits a read error. A run that can never be checked eventually expires at the longest wait (`BENCHMARK_QUEUE_EXPIRED`). One failed read never fails the user's run.
5. **Identity only, not permission again.** Admission only asks whether the credential still proves the identity. It deliberately does not recheck the gateway route's authorization (`playground.use`, member level): that was checked at creation. Whether a run may go on after a role change belongs to execution itself, as with a credential that expires while the run executes; this amendment does not change it.
6. **Only admission checks.** A run created directly as `pending` (no conflict, or `start`) uses a credential that has just passed authentication and is not checked. The time between admission and the executor's claim is short and is not checked again.
7. **Code and copy.** The new error code `BENCHMARK_CREDENTIAL_EXPIRED` gets en/zh copy in the same change, one line per `reason`, stating the next step in the table above; the server generates the English fallback from `reason`. The console renders it by code and `reason`, and "Run again" stays available.
8. **No new persisted fact.** The check reads the existing sessions, platform tokens and accounts, and the credential is still the one stored at creation. `reason` is written in the failed progress record, as other codes' params are.

Not taken: issuing the run a credential of its own at admission, independent of the user's sign-in, so that it can execute however long it queued. That needs decisions on whose identity and which permissions the run calls the gateway with, how long the credential is kept and how it is revoked, and whether the run may still execute once the user is disabled or loses permissions. Those need an ADR of their own, tracked in a separate ticket. This amendment first gives an invalid credential a definite outcome and a hint the user can act on.

Consequences:
- A queued run has one more outcome (`failed` + `BENCHMARK_CREDENTIAL_EXPIRED`), and the new codes go from four to five.
- A gateway run created with a sign-in session (not a platform token) stores a signed token that expires after 24 h, whether or not the sign-in session is renewed. So when a site sets `max_wait_s` above 24 h, such a run fails with `token_expired` once it has queued for more than 24 h; a run meant to queue longer should be created with a platform token.
- Signing out makes every gateway run the user created with that sign-in and that is still queued fail at admission with `session_ended`.
- Each admission candidate that loads through the gateway costs one more read of a session or token by primary key. It happens only when there are candidates; an empty queue still makes no admission read.

Verification: an expired session token, a bad signature, a signed-out or timed-out session, an expired or deleted platform token, a disabled account and a locked account each turn a queued run that loads through the gateway into `failed` + `BENCHMARK_CREDENTIAL_EXPIRED` with the matching `reason` at admission, with no request reaching the endpoint. In each case the check's answer matches the gateway route's answer for the same credential. A credential that is still valid is admitted as usual. A read error on the credential leaves the run `queued`. Runs against an external endpoint, direct agent runs and runs created directly as `pending` are not checked. The DTO's `failure` is checked with literal wire JSON, and the console's en/zh copy is rendered for every `reason`.

<!-- translation-source-sha256: 12c0947b01acd9f5a3e2256ed789ec6a4e36f52c6c798a827d831b78f0dfc781 # ADR 0124: Benchmark Runs Can Queue on a Resource Conflict: a `queued` State, Admission in a Store Transaction, and Admission and Server-Origin Execution Only in the Leader's Term -->

<!-- translation-source-sha256: b20c6f7ad59f9d4ca0b03c8589d6c959287b9eee98b858e11cdcbbd7722e2ea6 ## Background -->

<!-- translation-source-sha256: bafde1e78ff2f182d42036e2a7d336cb85ebf6bead2fd46a088875a4efcb1f73 ## Decision -->

<!-- translation-source-sha256: 56ebbd401ff02bd04cd6f253bcf4142e6640273a0fb9012d6080b5c5d5ee9a63 ## Options Not Taken -->

<!-- translation-source-sha256: 565efe201557546a2a2449ec4c8f1caa2aabf0b32a2c5ffde6a948e7d14bc15f ## Trade-offs -->

<!-- translation-source-sha256: 767b928a06fd146c8c5b170c6c306139f52049d6dd6abcf8b1ee522d6d76e941 ## Consequences -->

<!-- translation-source-sha256: b5461af5abdf3bbb4049b1912127cd30e02c9ba0f69adb53ca1f3718a15cb052 ## Verification -->

<!-- translation-source-sha256: cdf5e53ff1b2ca9baf4f8fa2610755d2b71700eb31e2e9d252927dfd2b71c19e ## Implementation -->

<!-- translation-source-sha256: 34d3e89828f7fc2364faa8ed611f5d00b6466d7469641ae9a7b7ca4042cb48f3 ## Amendment (2026-12-04): Admission Checks the Credential Stored for a Run That Loads Through the Gateway -->
