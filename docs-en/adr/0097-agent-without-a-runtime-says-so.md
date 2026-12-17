# ADR 0097: When the Selected Runtime Does Not Come Up, the Agent Keeps Retrying and Says It Has No Runtime

Date: 2026-12-02 · Status: Accepted, implemented

## Background

An agent run with `--driver=kube` reads its own Kubernetes node, pod and DaemonSet at startup (`kube.Driver.Detect`). When the cluster API is down, detection fails, the agent builds no engine, and it keeps running that way. In a test environment, the API of one kube node was down for more than ten hours, which exposed three gaps:

1. **No retry.** When the kube runtime is selected, a failed detection returns an empty selection. The minute-level recheck needs an existing engine and returns early on kube nodes (`recheckRuntimeFallback`, `applyAutoRuntime`). After the API comes back, the agent still has no runtime until someone restarts it.
2. **Silent drop.** Without an engine, `OnStateSync` and `OnStateUpdate` drop the instances' desired state and `RemovedInstances` together, with no report and no log.
3. **The server cannot tell.** The agent reports an empty `runtime_driver`. The server treats an empty value as "unknown": it keeps the stored `kube` and neither stops nor resumes scheduling (`runtimeKnown` in `store/node_status.go`). So evaluate says the deployment can go there, a new deployment stays pending with no event, and a deletion stays at `deployment removal pending` with no reason shown.

An empty `runtime_driver` cannot be the signal by itself: old agents also report an empty value in the ordinary gap while they start, and reading it as "no runtime" would stop scheduling on the node at every restart.

## Decision

1. **When the selected kube runtime does not come up, the agent keeps retrying, and restarts itself to install it once it does** (`internal/agent/app/runtime_missing.go`).
   - The retry interval starts at 5 seconds and doubles up to 1 minute, and each wait is moved randomly by up to ±20%: agents that came up together during the same API outage do not detect in step, and when the API returns they do not restart and reconnect to the server in the same second. Each detection gets at most 30 seconds, the one at startup included: when the API accepts connections and never answers, startup detection ends as `runtime_unreachable` and the agent connects to the server and reports it as usual. It ends with the agent's context: when the context ends while waiting or while detecting, there is no further detection and no restart.
   - It retries whatever the cause class, as long as the selected kube runtime has not come up: most causes under `runtime_setup_failed` (such as an RBAC 403) recover on their own once fixed. Only missing Pod environment variables need the manifest reapplied, because a running process's environment does not change.
   - After a detection succeeds, the agent restarts itself with `reexecAgent`, as it does when an accelerator tool shows up late (`accelerator_reprobe.go`). The engine, the kube driver's background loops, the card release and Slurm are all built once at startup for the runtime. Installing an engine in place would mean making `NodeRuntime.engine` replaceable and moving background goroutines that only start at startup to start while running; that is a wide change and prone to races. Without an engine no instance runs, so there is no need to wait for the node to be idle.
   - It cannot loop: one successful detection triggers exactly one restart. When the restart fails (`exec` returns an error), the agent stays as it is, keeps retrying with backoff, and restarts once more on the next successful detection. The new process finishes detection synchronously before it connects to the server; if detection fails again, it continues from the interval the previous process had backed off to, not from 5 seconds: the restart puts that interval in the environment variable `GPUWORKS_FORCED_RUNTIME_RETRY` for the new process, which reads it once and unsets it at once, so nothing it starts inherits it. So with a flapping API (one detection passes, the next fails again), restarts and reconnects still back off to 1 minute instead of cycling every 5 seconds.
   - It logs one line each when it starts waiting, when the cause class changes, when detection succeeds and when a restart fails, and nothing on each retry.
   - Only kube retries. docker, nerdctl and udocker are built without detection when selected; a driver that is unavailable on this OS and an invalid driver name do not change with time.

2. **Without a runtime, the agent reports a code in `SysInfo.RuntimeGPUBlocked`; no new field.**
   - Two new codes, defined in `internal/proto` (`runtime_unavailable.go`) beside `RuntimeFallback*`:
     - `runtime_unreachable`: the runtime's control endpoint did not answer, or answered that it is unavailable, and the agent is retrying. On kube: reading the node, pod or DaemonSet failed to connect or timed out, or the API server returned 5xx or 429.
     - `runtime_setup_failed`: the control endpoint answered but refused, or the host does not meet the conditions. On kube: the API server returned another error status (such as 403), the pod's environment variables are missing, the kubelet does not run containerd, or preparing the host tools failed; it also covers a driver that is unavailable on this OS and an invalid driver name.
   - The class is decided by error type (`kubeapi.Unreachable`: `errors.As` for `*kubeapi.APIError`, certificate and TLS handshake errors, and `*url.Error`), never by parsing error text. A failed certificate verification (an untrusted CA, a name mismatch, an invalid certificate) and a TLS alert are `runtime_setup_failed`: they do not pass with time.
   - `RuntimeDriver` stays empty: the node has no runtime in use. The driver name comes from the `runtime_driver` the server has stored.
   - It is reported only when the agent was told a runtime (not `none`) and that runtime did not come up. Auto-detection finding no runtime at all is outside this ADR; its behaviour does not change.
   - **The field's meaning widens.** `runtime_gpu_blocked` used to mean "the selected runtime cannot hand the cards to containers"; it now means "this node's runtime cannot run instances": the two existing codes are a runtime that is there but cannot hand over the cards, the two new codes are a runtime that never came up. Every reader of it was reworded for the new meaning: the comments in proto, the store entity, the DTO and the API docs, the console's scheduling-stopped notice (the title becomes "This node's container runtime cannot run instances", and the text no longer says "fails when the container starts"), the AI assistant's node summary, and the troubleshooting docs.
   - Why reuse `runtime_gpu_blocked` instead of a new field and column:
     - Having no runtime is the most direct case of "cannot run instances".
     - It is already persisted (`nodes.runtime_gpu_blocked`, 64 characters), and the platform's reason for stopping scheduling is derived from it (`PlatformCordonReason`).
     - `runtimeKnown` already treats "empty driver but a blocking code" as known.
     - Old servers stop scheduling on a non-empty code as well.

   A new field would need a new column and a parallel stop-scheduling reason, exactly the new persisted fact CLAUDE.md asks us to avoid.

3. **The server uses the existing platform stop-scheduling mechanism, not a second one.**
   - `PlatformCordonReason` does not change: with a non-empty code the reason is `runtime_gpu_blocked`. The node detail's `runtime_gpu_blocked` carries the new code, and the client renders its text by code.
   - Evaluate already answers `node_cordoned` for a node whose scheduling is stopped; a deployment that names the node waits for the same reason and records a scheduling event.
   - Once the runtime is up, the new process reports `runtime_driver: kube` with no blocking code, and the next status report resumes scheduling (`decideScheduling`). A node an operator stopped by hand is not affected.

4. **An agent without an engine gives a reason for deletions and does not report them done.**
   - For each instance in `RemovedInstances` it reports `removing` with `RuntimeFailure{Code: CONTAINER_RUNTIME_UNAVAILABLE, Runtime, Detail}` (an existing code with existing text), and never reports `stopped`: a kube pod may be running right behind the unreachable API.
   - The server keeps the deletion waiting as before, with no timeout, and force-delete is still the way out. The instance's `message` and `runtime_failure` give the reason instead of a bare `deployment removal pending`.
   - The controller pushes the removal again on every retry round (about every 15 seconds), and the agent reports each time, as the engine's teardown-pending report does.

5. **An agent without an engine does not report desired instances as failed; it logs once, and the reason comes from a note derived when the instance is read.**
   - The agent cannot tell an instance being started for the first time from one that may already be running: the full sync on connect carries both, and incremental updates also push sleep and dGPU limits for running instances. The engine's own rule is "not found is not proof of absence": when a check fails it keeps the claim and retries locally (`reconcile.go`).
   - Decision 3 keeps new instances away: once scheduling on the node is stopped, placement no longer picks it.
   - Each instance still on the node (pending, running or being removed) carries a note (`notes`) when read: `INSTANCE_NODE_RUNTIME_UNREACHABLE` or `INSTANCE_NODE_RUNTIME_SETUP_FAILED`, with the node's name as the parameter. `deployment.InstanceNotes` derives it from the node's `runtime_gpu_blocked` in one read covering all the nodes, with no per-instance read and nothing persisted; it goes away once the runtime is back.

## Mixed versions

| agent | server | Behaviour |
|---|---|---|
| old | new | Old agents never send the new codes. An empty `runtime_driver` is still "unknown": scheduling is neither stopped nor resumed, as today. |
| new | old | An old server stops scheduling on a non-empty `runtime_gpu_blocked`, recording the reason as `runtime_gpu_blocked`, and resumes once the code is gone. An old console does not know the new codes and shows the code itself. An old console already has text for the `CONTAINER_RUNTIME_UNAVAILABLE` of the deletion report. An old server derives no instance note. |
| new | new | As decided above. |

A new agent sets the code only once detection has reached a conclusion, and detection finishes synchronously before it connects to the server. So the ordinary startup gap never reports it, and scheduling is never stopped by mistake.

## Persistence

No new column, table or JSON key. `nodes.runtime_gpu_blocked` gains two values; the instance's `runtime_failure` uses the existing `CONTAINER_RUNTIME_UNAVAILABLE`; instance notes are derived on read.

## Trade-offs

- **Restart instead of installing the engine in place.** The cost is one process restart; in return the engine's lifecycle does not change. When the runtime comes back no instance runs on the node, so the restart interrupts nothing.
- **Not reporting desired instances as failed.**
  - Reporting `failed` would release the instance's claim on its cards (`InstanceClaimsCards`) and make the controller replace an instance that may still be serving. An API that is briefly unreachable while the agent restarts would then fail every instance on the node.
  - The cost is a residual window: an instance placed after the runtime was lost and before the first status report. It stays pending; it neither fails nor moves elsewhere. Its reason is visible in two places: the node's stop-scheduling reason, and the instance's `INSTANCE_NODE_RUNTIME_*` note in the deployment detail. Once the runtime is back and the agent has restarted, it starts as usual.
  - The alternative is reporting `failed` for every desired instance: a pending new instance would get a failure reason at once, at the cost of the misjudgement above.
- **Reusing `runtime_gpu_blocked`.** The node's stop-scheduling reason reads "the runtime cannot run instances", and the code says which. The name is not a perfect fit; in return there is no new persisted fact, and old servers stop scheduling too.

## Consequences

- Once a kube node's API comes back, the agent restarts and installs the runtime within a minute, with no manual step.
- A node without a runtime has its scheduling stopped by the platform, and evaluate, a waiting deployment, the node's instances and deletions all show the reason.
- A node where auto-detection finds no runtime at all is still silent. Whether to stop scheduling on it too needs a separate decision: some nodes have no runtime on purpose, such as nodes used only for monitoring.

<!-- translation-source-sha256: 0767783affb9fc73f16e59530a0e58e3476d7110572a975830aa76a1d4bee853 # ADR 0097: When the Selected Runtime Does Not Come Up, the Agent Keeps Retrying and Says It Has No Runtime -->

<!-- translation-source-sha256: b610d0235e84e5c75909c05cbed3fd85977920359853a2e1458e71379c62529e ## Background -->

<!-- translation-source-sha256: 2c3ce4f3fa58427e77c75fea536a3f961cf80e32da99064a0fb12a3954d49e9c ## Decision -->

<!-- translation-source-sha256: 33c568e5d573c4875579225410daeabcff3e16c0900645d4d1bb55213a7b0c54 ## Mixed versions -->

<!-- translation-source-sha256: ce84f455820e0bca90c95d3c09c1413a54ba15b6d54fd2999dbd7ec86f765ef8 ## Persistence -->

<!-- translation-source-sha256: 5345cfe782287b39f618efe7fde543cc40d95825ad78da10a1f27b82e665c5f9 ## Trade-offs -->

<!-- translation-source-sha256: e30ada3b2289c1a923a942acec14d5334d42ce0818a8e74ba780b78f5bbff259 ## Consequences -->
