# ADR 0121: Inference Container CPU and Memory Limits Are a Typed Launch Fact: Deployment > Template > Site Default (per Card) > None, Enforced by the Runtime, and Nodes That Cannot Enforce Them Are Refused at Scheduling

Date: 2026-12-04 · Status: Proposed (GWKS-291; the product owner accepted every recommendation of the design memo on 2026-12-04); decisions 8 and 9 are supplemented by "Amendment (2026-12-04)" at the end: a deployment's template snapshot carries the limits too and is migrated; the process overhead of decisions 4 and 11 is supplemented by "Amendment (2026-12-05)": it counts as 0 until the engine profile states it; decision 11 is supplemented by "Amendment (2026-12-06)": the startup prewarm is an L1 sleep the server decides on, an engine that dies during a sleep order is reported by its real cause, and a kill at the limit during startup is not retried

## Background

Inference containers start today with no CPU or memory limit. A site that shares a host (the site of GWKS-291) requires that no service's container can take the whole host.

- The only host-resource field in the agent's container description `runtime.WorkloadSpec` (`internal/agent/runtime/runtime.go`) is `ShmBytes`, plus `DockerArgs`, handed to `docker run` as they are.
- A user can write `--cpus` and `--memory` into a deployment's or template's `docker_args` today: `managedDockerOptions` (`internal/server/deploy/docker_args.go`) does not refuse them, and docker and nerdctl pass them on. The server does not know the value, so the preview, the sleep checks and the OOM explanation cannot see it; the kube driver does not know the two options and refuses the whole launch (`translateDockerArgs` in `internal/agent/runtime/kube/podspec.go`).
- The kube driver hard-codes `requests: cpu 500m, memory 1Gi` on every pod and writes no CPU or memory `limits`.
- udocker (runveil, PRoot on ptrace) and the macOS host runtime have no cgroup and cannot enforce any limit.
- The server already reasons about host memory in several places: the CPU KV tier lives in `/dev/shm` (`deploy.launchShmBytes`), an L1 sleep moves weights into host memory and is refused against the node's available memory (`planning.L1HostMemoryRefusal`), and a container killed for memory is reported as `CONTAINER_OOM_KILLED`. With a memory limit, each of these has to take the limit into account.
- The platform already has the rule "a launch that uses something only the agent provides is refused at scheduling on an older agent" (`planning.launchAgentCapabilities`, `agentCapabilityRefusal`, reason code `agent_capability_missing`).
- The host's CPU and memory reservation (on the ZStack Cloud side, GWKS-292) is a separate ticket. It needs to know how much gpuworks services use; this ADR provides that number but does not decide how the reservation is made.

## Decision

1. **The CPU and memory limits are two independent, typed launch facts.**
   - CPU is in millicores (`cpu_millis`) and becomes a CFS quota, not pinning; memory is in bytes (`memory_bytes`) and is a hard cgroup limit.
   - Each is resolved on its own: a template may state memory and leave CPU unstated.
2. **Sources and precedence: deployment > template > site default > none; the first layer that states a value wins.**
   - Deployment: the operator's decision for this service.
   - Template spec: the template author's statement of what the engine needs, for example 64 GiB for a template with a large CPU KV tier.
   - Site default: given **per card** (millicores per card, bytes per card) and multiplied by the instance's card count. An instance with half a card through dGPU counts as one card: the default is about the host-side processes, which do not shrink when the card is split. An instance with no card also counts as one (the count is `max(cards, 1)`), so the site default never becomes "none" by multiplying by zero.
   - None stated: no limit. The container is created without `--cpus` and `--memory`, as today.
   - The deployment and template layers use one set of values: `0` means not stated and inherits the next layer, `-1` means **explicitly none** and stops inheriting, and a positive number is the value. An operator can therefore keep a service free of a template's or the site's limit. The console shows a three-way choice, "inherit / none / value", never the raw value.
   - The site value is a **default, not a ceiling**: a larger value stated by a deployment or template applies. A site ceiling is outside this ADR; if it is added later, it is a separate setting checked after resolution, and a value above it is refused with a code, never quietly lowered.
   - This ADR sets no per-node default. "How much of this host belongs to gpuworks" is the question GWKS-292's host reservation answers, and no second node-level setting is opened here.
3. **Resolution happens in one place, and the result and its source are kept in the instance's launch snapshot.**
   - It is resolved in `deploy.ResolveLaunch`, next to `launchShmBytes`, so preview, create, edit and the controller all see one result.
   - The resolved value and its source (`deployment` / `template` / `site_default` / `none`) go into `proto.ResolvedLaunch` and are kept with the instance's existing launch snapshot (`instances.spec`), with no new column. The new fields are not written when zero (`omitempty`), so the snapshot of an instance without limits is byte-for-byte what it is today, and snapshot comparisons do not change because of this ADR.
   - After the site default changes, a running instance gets the new value only when its container is next created. Only the **instance detail** shows "running with X, next start uses Y": X comes from the snapshot, and Y is computed by the server for that detail request, reading the deployment, the template and the site setting once each and multiplying by the instance's card count with a pure function. Instance lists show only the snapshot's value and do not re-resolve per instance.
4. **The server checks the limits against known needs at resolution.**
   - **The refusal floor is CPU KV tier + `cpu_offload_gb`**. The engine writes both in full: the CPU KV tier lives in the `/dev/shm` tmpfs and `cpu_offload_gb` in the process's anonymous memory, and both are charged to the container's memory cgroup. A memory limit below it is **refused** with `CONTAINER_MEMORY_LIMIT_BELOW_LAUNCH_NEED`, whose params are the limit, the floor and its two parts. A container started anyway would be OOM-killed while loading.
   - The `/dev/shm` size (the result of `launchShmBytes`) already includes the CPU KV tier, so the floor does not add it again and the tier is never counted twice. With `--ipc=host`, `launchShmBytes` returns 0, but the tier is written into the host's `/dev/shm` and tmpfs pages are still charged to the cgroup of the process that writes them, so the floor still includes the tier.
   - A memory limit below "floor + `/dev/shm` headroom (the `launchShmBytes` result minus the tier, used by NCCL and torch IPC and charged only as written) + the engine profile's process overhead" gets the **warning** `CONTAINER_MEMORY_LIMIT_TIGHT`. Loading weights through the page cache is reclaimable and only slows down, so it is not counted.
   - A CPU limit below the cores the engine needs (the same calculation as the existing W10: API servers + DP + cards, plus one with DP) gets the **warning** `CONTAINER_CPU_LIMIT_BELOW_ENGINE_NEED`. An engine with fewer cores still starts, only slower, so it is not refused.
   - When a container is OOM-killed and the instance's snapshot has a memory limit, the server takes the limit from the snapshot as the param `memory_limit_bytes` when it renders `CONTAINER_OOM_KILLED`, and the message reads "killed at its memory limit X; raise the limit". The code is unchanged and the agent reports no new field: the snapshot is the value this container was started with.
5. **No swap for the container: `--memory-swap` equals `--memory`.** Docker's default gives twice the limit in swap; an inference engine swapped out has unbounded latency, and the "limit" is then no longer the number the operator wrote.
6. **Drivers enforce typed fields; the server writes no options into `DockerArgs`.**
   - `runtime.WorkloadSpec` gains `Resources ResourceLimits{CPUMillis, MemoryBytes}`, whose zero value is none; the agent copies it from `ResolvedLaunch` in `toWorkloadSpec`.
   - docker and nerdctl write `--cpus=<millicores/1000>`, `--memory=<bytes>` and `--memory-swap=<bytes>`.
   - kube writes `resources.limits.cpu` and `resources.limits.memory`; `requests` stay at today's `500m` / `1Gi`, capped at the limit.
   - udocker and host write nothing, and never receive a launch with a limit (decision 7).
   - Drivers have no vendor branches and do not compare driver names ([Adding an accelerator vendor](../dev/add-accelerator-vendor.md), "Review Standard").
7. **A node that cannot enforce a limit is refused at scheduling through an agent capability.**
   - Static half: `runtime.DriverInfo` gains `ResourceLimits bool`. It is true for docker, nerdctl and kube, false for udocker and host.
   - Runtime half: an optional interface `runtime.ResourceLimitProber`, implemented by docker and nerdctl, reads their `info` to tell whether memory limits and CFS quotas are supported (rootless needs cgroup v2 with the cpu and memory controllers delegated).
   - When both halves hold, the agent declares the capability `proto.CapLaunchResourceLimits = "launch.resource_limits"` in its hello; when they do not, it declares a reason code as a typed field next to `Caps` in the hello: `RESOURCE_LIMITS_RUNTIME_UNSUPPORTED` (the driver does not support it) or `RESOURCE_LIMITS_CGROUP_UNAVAILABLE` (the probe failed). Like the capabilities, the reason code is kept only in the hub's session and not persisted: an offline node takes no launches, and the next hello reports it again.
   - When a launch's limit is non-zero, `launchAgentCapabilities` lists the capability; a node that does not declare it is refused by the existing `agentCapabilityRefusal` with `agent_capability_missing`, with the reason code in the params. An older agent declares neither the capability nor a reason code and is refused as "agent too old". The scheduler gains no new path.
   - The alternative, "drop the limit on a node that cannot enforce it and start anyway, with a warning", is not chosen: the running container would differ from what the preview showed, which is exactly what the capability rule exists to prevent.
   - The node DTO gains `container_resource_limits: {status: supported | unsupported | unknown, code}`, computed by the server.
8. **`docker_args` can no longer state these options, and the migration leaves none of them behind.**
   - `--cpus`, `--cpu-quota`, `--cpu-period`, `--memory`, `-m`, `--memory-swap` and `--memory-reservation` join `managedDockerOptions` with the code `DOCKER_ARG_USE_RESOURCE_FIELD`. Otherwise one limit would have two sources.
   - `--cpuset-cpus` stays allowed: pinning (NUMA placement) is a different matter, not a quota.
   - Existing data has to be cleaned completely: a deployment's `container_overrides` is validated again every time a launch is resolved (`ResolveEffectiveCommand` → `ContainerOverrides.Validate` → `ValidateDockerArgs`), and a template spec's `docker_args` also goes through `ValidateDockerArgs` in catalog validation. Any managed option the migration left behind would make the deployment fail the next time its launch is resolved after the upgrade (a restart, a roll, a scale-up). So the migration handles each option in a deployment's `container_overrides.docker_args` and a template spec's `docker_args`:
     - `--cpus=<decimal>`: `cpu_millis = round(value × 1000)`.
     - `--memory`, `-m`: converted to `memory_bytes` with the spellings docker accepts: a plain number is bytes, and the suffixes `b`, `k`/`kb`, `m`/`mb`, `g`/`gb`, `t`/`tb` are case-insensitive powers of 1024, with decimals allowed (`1.5g`). Docker's parsing library is not added; the migration tests take their cases from docker's actual conversion of these spellings.
     - `--cpu-quota` and `--cpu-period`: `cpu_millis = quota × 1000 / period`; with only a quota, the period is docker's default 100000; with only a period there is no quota, and it is removed.
     - A layer with both `--cpus` and `--cpu-quota` / `--cpu-period`: docker refuses the combination, so such a deployment cannot start today; the migration keeps `--cpus`, removes the rest and logs it.
     - `--memory-swap`: decision 5 gives no swap, so it is removed and written to the migration log (deployment or template, name, original argument).
     - `--memory-reservation`: a soft reservation only acts when host memory is short; there is no field for it, and it is not converted into a limit (that would turn a soft value into a hard limit), so it is removed and written to the migration log.
     - Values that cannot be parsed: removed and written to the migration log. Docker itself refuses such a `docker run`, so these deployments cannot start today anyway.
     - The migration only rewrites the JSON in these two places; the launch path does not let existing values through, so there is one validation rule.
   - The upgrade does not trigger a roll: the migration changes the database directly and does not go through the edit-and-roll path, and the controller does not compare launch fields with the instance snapshot (it compares only the partition fields: whether `VRAMLimitBytes` is above zero, `SMLimitPct`, `PartitionBackend`); a launch-field change takes effect only through edit-and-roll. So no comparison function needs an exception. A running container keeps the same limit it gets through `docker_args` today; the removed swap and soft reservation disappear when the container is next created. A test asserts that the reconcile after the migration replaces no instance.
   - A catalog import (an imported template file, an official catalog) that has these options is **refused** with the same code, and the message says to use the template spec's `cpu_limit_millis` and `memory_limit_bytes` instead; the import does not convert, and the file is fixed by its author. The built-in templates have none of these options.
9. **Persistence: four typed columns and one site setting, in one migration.**
   - `deployments.cpu_limit_millis`, `deployments.memory_limit_bytes`: `BIGINT NOT NULL DEFAULT 0`, with the values of decision 2, next to `VRAMLimitBytes`.
   - `inference_specs.cpu_limit_millis`, `inference_specs.memory_limit_bytes`: the same, next to `shm_bytes`.
   - The site setting key `container_resources`, whose value is one named type `store.ContainerResourcePolicy{CPUPerCardMillis, MemoryPerCardBytes}`, read and written whole.
   - Why they are not derived: all three are people's decisions (operator, template author, site) and cannot be derived from any existing data.
   - Why the deployment's value does not go into the `container_overrides` JSON: a new key in existing JSON counts the same as a new column, so nothing is saved; and summing limits per node later (GWKS-292, or node capacity admission) needs to read it without decoding JSON.
   - The migration adds the columns, adds the setting type and performs the `docker_args` move of decision 8 in one transaction; its tests cover the schema, the version marker, idempotent reruns, a whole rollback on an error injected midway, and the move of old data.
   - Not persisted: whether a node can enforce limits (hub session), the derived need floors, and the per-node sums in the preview.
10. **In v1, limits do not take node capacity.**
    - A limit is a limit, not a reservation. The scheduler does not count it against node capacity, and `CPUCores` and `MemTotalKB` take no part in placement.
    - The preview computes this sum only when the request **names its nodes by identity**: its `node_requirements` hold the node identity key `nodelabel.KeyNode` (whose values are node UUIDs; a manual placement is expressed this way, and for multi-node each rank's named node). The nodes summed are exactly the named ones, and their number is what the request states, not what a match returns. A selector using only other label keys never gets a sum, however few nodes it matches, so there is no cap to tune. For each named node, the sum of the limits of the instances already on the node plus this one is compared with the node's cores and memory, with the warning `CONTAINER_LIMITS_OVERSUBSCRIBE_NODE` when it exceeds them. Nothing is computed per entry of `eligible_nodes` either.
    - This is a **new read**: today's evaluation and preview paths read no instances. Each pinned node gets one instance read through the `node_id` index (only the `spec` column), and the limits come from the snapshots; the rows read equal the instances on those few nodes, independent of the cluster's size (the 1000-node / 3000-instance scale rule).
    - kube `requests` are not raised with the limits, so kube scheduling does not change.
    - Capacity admission (which needs each instance's limit as a typed column, an incrementally maintained per-node sum in the node snapshot, and a new scheduler reason code) is designed separately together with GWKS-292's host reservation. This ADR provides the pure function `planning.InstanceResourceLimits(launch)` for that design to draw on.
11. **Multi-node, PD and sleep.**
    - Multi-node: a limit applies per container, so each rank gets its own; every rank's node needs the capability, and the existing group-wide refusal applies; the site default is multiplied by that rank's own card count.
    - PD: prefill and decode resolve from the same deployment and template and get the same limits; the need floors are computed once per role (`/dev/shm` is already resolved per role). Per-role overrides are not in v1.
    - An L1 sleep moves this instance's share of the weights into the engine process's host memory, which the memory cgroup counts. When the instance has a memory limit, `ResolveSleepLevel` gains a check: weight share + CPU KV tier + process overhead above the limit refuses L1 with `SLEEP_MEMORY_LIMIT_INSUFFICIENT`, and an automatic sleep falls back to L2, as `SLEEP_HOST_MEMORY_INSUFFICIENT` does.
    - An L2 sleep and a wake do not recreate the container, so the limits stay. A changed limit applies when the container is next created, through the existing edit-and-roll path; `docker update` is not used to change it live.
12. **The API and console only show values the server computed.**
    - Deployment create and edit requests gain `container_resources: {cpu_millis, memory_bytes}`, with the values of decision 2, validated in the `deployment` package; an invalid value returns `CONTAINER_LIMIT_INVALID`.
    - The preview DTO gains `resources: {cpu_millis, memory_bytes, cpu_source, memory_source, enforced, unenforced_code, floors}`; warnings go into the existing `warnings`. When the source is `site_default`, the value is the concrete one the server computed for this draft's card count.
    - The deployment form's "inherit" field shows the value and source from the preview's `resources` (for example "inherits the site default: 8 cores / 64 GiB"), refreshed with every preview; the console never computes "per card × cards". The deployment dictionary does not carry the site default.
    - The site default is read and written through the existing settings API under the `container_resources` key, and the settings page shows the per-card values.
    - The template spec DTO gains the two fields, with catalog validation codes `CATALOG_CPU_LIMIT_INVALID` and `CATALOG_MEMORY_LIMIT_INVALID`.
    - The instance DTO shows the snapshot's limits and sources; "next start uses" appears only in the instance detail (decision 3).
    - Where the codes live (ADR 0067): `RESOURCE_LIMITS_RUNTIME_UNSUPPORTED` and `RESOURCE_LIMITS_CGROUP_UNAVAILABLE` are produced by the agent and read by the server, so they go in `internal/proto`; `DOCKER_ARG_USE_RESOURCE_FIELD` goes with its siblings in `internal/server/deploy/docker_args.go`; `SLEEP_MEMORY_LIMIT_INSUFFICIENT` goes with `SLEEP_HOST_MEMORY_INSUFFICIENT` and `SLEEP_HOST_BACKING_INSUFFICIENT` in `internal/server/messages/sleep.go`; the other `CONTAINER_*` and `CATALOG_*` codes go in `internal/server/messages`.
    - Every new code gets en/zh text in the same change, and the route inventory and the DTOs' literal wire-JSON tests are updated with it.
## Trade-offs

- **Typed fields, or bless `--cpus` / `--memory` in `docker_args`**: the latter is cheapest, but the server never knows the limit, can check neither the needs nor sleep, and has no number to give GWKS-292; kube would also have to translate the two options. The former costs four columns, one capability and four driver changes, and in exchange the limit is a fact the platform knows.
- **Refuse where a limit cannot be enforced, or drop it and start anyway**: refusing means a site with only udocker or macOS nodes cannot use limits; dropping makes the container differ from the preview, and the operator believes it is limited. Refusing is chosen, and the reason code says which node and why.
- **Site value as a default or a ceiling**: a ceiling matches the literal "must not take the host" more closely, but blocks templates that really need more memory. The site needs a reasonable default now, so the default comes first; a ceiling can be added later as a separate setting.
- **Per-card or absolute site default**: an absolute value treats a one-card and an eight-card instance alike, while the eight-card instance clearly has more host-side processes. Per card is closer to the real need; templates and deployments state absolute values.
- **Capacity admission now, or no capacity in v1**: admission is right in the long run, but it needs a new fact on instances, an incremental per-node sum in the node snapshot, a new scheduler reason code, and alignment with a GWKS-292 design that does not exist yet. Only enforcement and the preview warning come first.

## Consequences

- The deployment form's container section gains CPU and memory fields (inherit / none / value); node detail shows whether limits can be enforced and why not; the instance timeline says when the container was killed at its limit.
- Docs: the deployment how-to describes the three sources and "none"; the [API reference](../reference/api.md) gains the request and DTO fields; the failure code reference gains the new codes.
- Migration: four columns, one setting and the `docker_args` move, see decision 9.
- Older agents do not declare `launch.resource_limits`: deployments with a limit are not placed on them, with "agent too old" as the reason; deployments without a limit are not affected.
- udocker and macOS nodes cannot host deployments with a limit; once the site default is set, only deployments that state "none" explicitly can go there.
- Existing deployments that stated `--cpus` / `--memory` in `docker_args` are expressed through the new fields after the migration, and can then start on kube nodes too; deployments that stated `--memory-swap` or `--memory-reservation` have no swap and no soft reservation once their container is next created, and the migration log lists each of them.
- Tests: docker and nerdctl `info` fixtures are taken from real output (rootful, rootless with delegation, rootless without), and the full argv the drivers produce is asserted; kube asserts the pod's `limits`; udocker and host assert that the capability is not declared; `planning` covers precedence (`-1` at every layer), per-card multiplication, the need floors and the older-agent refusal with table tests that open no database; the migration's old-data test writes deployments and template specs with every kind of `--cpus`, `--memory`/`-m`, `--cpu-quota`/`--cpu-period`, `--memory-swap`, `--memory-reservation` and an unparseable spelling into the pre-migration schema, and asserts the new columns' values, that no managed option remains in `docker_args`, that the migration log lists each removal, and that resolving a launch afterwards no longer reports `DOCKER_ARG_USE_RESOURCE_FIELD`; L3 (docker) really runs a container with a 512 MiB limit that allocates 1 GiB and asserts that the instance fails with `CONTAINER_OOM_KILLED` carrying the limit param.

## Amendment (2026-12-04): The Deployment's Template Snapshot

Decisions 8 and 9 named only the template spec table `inference_specs`. A running deployment does not read that table at launch, though: it resolves against its own template snapshot, `deployments.template_snapshot`, a JSON `deploy.CatalogSelection`. The snapshot is copied from the template spec at create and edit and already carries the template's `shm_bytes`, `memlock_unlimited` and `docker_args`; at launch the snapshot's `docker_args` are passed on as they are, without `ValidateDockerArgs`. Leaving the snapshot out has two consequences:

- A deployment whose template's `docker_args` had `--memory` keeps that option in its snapshot after the migration, and once the drivers enforce the typed limits its container would get two `--memory` options.
- The template layer of the precedence has no source at launch.

1. **The snapshot gains two keys, `cpu_limit_millis` and `memory_limit_bytes`**, with the same values as the template spec's columns of the same name (decision 2: `0` inherits, `-1` is explicitly none, a positive number is the value).
   - They are copied from the template spec at create and edit, together with `shm_bytes`.
   - At launch the template layer takes the snapshot's values and does not read the template spec's current row. This is the snapshot's existing rule: a running deployment keeps the template facts it was created with, and editing a template does not silently change existing deployments.
   - Adding keys to an existing JSON counts the same as adding columns. The two values are the template author's decisions and cannot be derived; the snapshot is read and written whole and the database never queries by them, so they get no columns of their own. The column comment of `template_snapshot` is updated to say it carries these two keys.
   - A snapshot without the keys (written before this amendment) reads as `0`, that is, it inherits the site default. The migration writes in the values it can convert (item 2).
   - Exporting a deployment as a template copies the two keys from the snapshot into the exported spec's `cpu_limit_millis` and `memory_limit_bytes`, as it does `shm_bytes` (`templateSpecFromSnapshot`). The check before export (`verifyTemplateLaunch` → `sameExecutable`) compares the launch replayed from the exported spec with the actual one, and also compares the resolved limits (`ResolvedLaunch.Resources`). Otherwise, once the migration moves `--memory` into the two keys, an export would silently drop the template-layer limits and the check would not notice.
2. **The part 2 migration also rewrites each deployment snapshot's `docker_args`**, with the same conversion rules as decision 8:
   - `--cpus`, `--cpu-quota`/`--cpu-period` and `--memory`/`-m` are converted into the snapshot's two keys;
   - `--memory-swap`, `--memory-reservation` and values that cannot be parsed are removed and written to the migration log;
   - after the migration no managed option is left in the snapshot's `docker_args`.
   - It runs in the same transaction as the deployment's own `container_overrides.docker_args`.
   - The upgrade does not roll anything either: the migration writes the database directly, and the controller does not compare launch fields (decision 8).
3. **The old-data test adds three cases**:
   - a snapshot without the two keys, whose keys read `0` after the migration;
   - a snapshot whose `docker_args` still carry `--memory`, whose `memory_limit_bytes` is the converted value after the migration with no `--memory` left in `docker_args`, so that the launch resolved afterwards has exactly one memory limit, that value;
   - such a migrated deployment exported as a template: the exported spec carries the converted `memory_limit_bytes`, the launch replayed from it has the same limits as the actual one, and the export check passes; an exported spec without the value fails the check.

Implementation split: part 2 is split into 2a (agent: driver enforcement, the capability and the reason codes; the server does not send limits yet, so nothing changes at runtime) and 2b (server: wiring into `ResolveLaunch`, the capability refusal, the `docker_args` migration including this amendment's snapshots, template export carrying the limits, the refusal of the managed options and of catalog import, and the benchmark environment record: today it carries `--memory`/`--cpus` out of the container args; once the limits are typed fields it takes the CPU and memory limits from the resolved limits instead of parsing container args. Under the [benchmark reporting standard](../dev/benchmark-reporting-standard.md) this is an observed fact and must not silently disappear). The `container_resources` field of the deployment create and edit requests (decision 12) goes in part 3 with the preview DTO. Both 2a and 2b merge before the next release cut.

## Amendment (2026-12-05): Process Overhead Counts as 0 Until the Engine Profile States It

The `CONTAINER_MEMORY_LIMIT_TIGHT` warning of decision 4 and the L1 check of decision 11 both count "the process overhead from the engine profile", the engine process's own host memory (CUDA context, Python runtime, tokenizer and so on). The engine profiles have no such entry: no engine states it, the figure varies with engine version, parallelism and card model, and the repository has no figure with a stated basis.

1. **Until the engine profile states it, the process overhead counts as 0** (chosen by the product owner on 2026-12-05).
   - The figure has one source, `deploy.EngineProcessHostBytes(engine)`; the TIGHT warning and the L1 check both take it from there, and it currently returns `0` for every engine. On multiple nodes each rank counts a whole copy; it is not split across ranks.
   - No estimate is filled in here: an estimate that is too high raises false TIGHT warnings and refuses L1 sleeps that would fit; one that is too low misses memory just as 0 does, while suggesting it was counted.
2. **Consequence: both checks cover only the known parts.**
   - TIGHT looks only at the refusal floor (CPU KV tier + `cpu_offload_gb`) plus the `/dev/shm` headroom; the L1 check looks only at the weight share + CPU KV tier.
   - When the memory limit is only slightly above these known parts, there is no TIGHT warning and L1 is allowed, yet the container may still be OOM-killed while loading or in an L1 sleep. The instance then fails with `CONTAINER_OOM_KILLED` carrying `memory_limit_bytes` (decision 4); the explanation names the limit it was killed at, and the operator raises the limit or uses L2, as it says.
   - The "Host Memory Check Before L1 Sleep" section of the "Sleep and Wake Operations" page and the `SLEEP_MEMORY_LIMIT_INSUFFICIENT` row of the "Sleep / Wake Failure" table on the "Troubleshooting Guide" page state that the engine process's own memory counts as 0 for now.
3. **Withdrawal condition.**
   - Once the engine profile gives a measured process host memory for an engine (per engine version, and per parallelism and card model where needed, with the method and source of the measurement), `EngineProcessHostBytes` returns that figure for the engine, both checks count it, and the docs drop "counts as 0" for that engine.
   - When every built-in engine has a measured figure, this amendment is withdrawn. The measurement is tracked by GWKS-795.
4. **Verification.** The `planning` table tests cover the process overhead pushing the need over the limit and each rank counting a whole process overhead on multiple nodes; the API's literal wire JSON asserts the code and parameters when L1 is refused.

## Amendment (2026-12-06): The Startup Prewarm Is an L1 Sleep the Server Decides On; an Engine That Dies During a Sleep Order Is Reported by Its Real Cause

GWKS-808 found this on real hardware: a sleepable deployment with 7.5 GiB of model weights and a 6 GiB memory limit. Once the instance was healthy, the agent ran its usual startup prewarm ([ADR 0059](0059-service-levels-and-the-residency-arbiter.md): every sleepable instance does one L1 sleep and wake after it starts). That L1 moved the weights into host memory, and the container's cgroup killed the engine core process at once. vLLM's API process waits for open connections to close before it exits, so the agent's sleep request hung until the 10-minute order timeout and was then reported as `SLEEP_PREWARM_FAILED` rather than `CONTAINER_OOM_KILLED`. The controller rebuilt the instance under the same limit three times, about 12 minutes each.

There are two problems:

- **Definition.** Decision 11 covers only the L1 sleeps the server orders and misses the one the agent makes itself, the prewarm. After a successful prewarm the instance holds the host buffer (`L1HostBufferHeld`), and decision 11 never refuses it again; an instance decision 11 should refuse has already had its engine killed by the prewarm. So on a fresh instance, decision 11's refusal cannot be reached.
- **Logic.** After sending a sleep request the agent only waits for the engine's answer; it does not check whether the engine is still there.

A port probe on the reproduced scene (2026-12-06) confirmed item 2's test: after the OOM, the API port refused connections within about 12 ms, with nothing listening; the runtime then reported `OOMKilled=true` while `Running=true`; the request hung because uvicorn was waiting for the agent's own established `POST /sleep` connection to close.

The product owner chose the following three points on 2026-12-06: failing fast covers both the startup prewarm and the sleep and wake orders the server sends (item 2); a kill at the limit while starting is given up after one attempt, telling the operator to raise the limit and retry by hand, while an OOM while serving or without a limit is retried as before (item 3); the weights in the L1 need count once for now, and the multiplier gets its own ticket to be measured (item 1).

1. **The server decides whether the prewarm runs; the agent has no rule of its own.**
   - The resolved launch (`proto.ResolvedLaunch`) gains `skip_sleep_prewarm` (a boolean, `omitempty`; `true` means no prewarm), which is `launch.skip_sleep_prewarm` in the desired state, of the same kind as `api_port_unstated`: the server decides and the agent follows.
   - It is saved with the instance's launch snapshot (`instances.spec`), alongside the resolved limits, with no new column; its zero value is not written, so the snapshot of an instance that does not skip is byte-for-byte what it is today. Adding a key to existing JSON counts the same as adding a column: it is this launch's decision: the agent cannot derive it (it does not know the weight size and must not compute the rule itself), the value is fixed with the launch snapshot, and computing it whenever the desired state is sent would read the model per instance, which is not acceptable; the snapshot is read and written whole, and nothing queries by it.
   - The server sets it when it resolves the launch, when all three hold: the deployment is sleepable; the resolved launch has a memory limit; and by decision 11's arithmetic (weight share + CPU KV tier share + process overhead) the L1 need exceeds the limit.
   - One function computes the need, and both the launch and decision 11's check call it. When the model's weight size is unknown, the prewarm is not skipped, matching the case where decision 11 does not refuse.
   - The weight share in the need counts once for now, which undercounts. On real hardware, vLLM's first L1 pins about 1.44 to 1.9 times the weights in host memory (the pinned buffer plus allocator overhead), and later L1 sleeps reuse that buffer. So when the limit is only a little above the once-counted need, the prewarm is not skipped here and decision 11 does not refuse, and the engine is still killed at its first L1. Items 2 and 3 cover that case: `CONTAINER_OOM_KILLED` (with `memory_limit_bytes`) is reported quickly, and a start is tried only once, instead of hanging for 10 minutes and rebuilding three times. GWKS-811 measures the multiplier and writes it into the engine profile, and this point is withdrawn then; for the undercounted process overhead see GWKS-795 (amendment of 2026-12-05).
   - The agent makes no judgement: it prewarms as usual unless this field says to skip (the console and the agent make no business decisions).
   - Consequence: such an instance never holds the host buffer, so decision 11 refuses every L1 for it. An explicit L1 returns 409 and an automatic sleep falls back to L2, so it can only sleep at L2. The prewarm exists to absorb the cold cost of the first L1; since L1 never happens, nothing is lost by skipping it.
   - The field is phrased negatively, so its zero value is today's behavior: a launch from a server that does not know the field still prewarms on a new agent. An agent that does not know the field still prewarms, but the only such agents are builds after part 2a merged and before this amendment is implemented (agents enforce limits only from part 2a on), and none of them was released.
   - The prewarm does not look at the node's available host memory (the `SLEEP_HOST_MEMORY_INSUFFICIENT` check); that is outside this amendment and stays as it is.
2. **An engine that dies during a sleep or wake order is reported by its real cause, promptly.**
   - Scope: while the agent waits for the engine to answer a sleep or wake request, both for the startup prewarm and for orders the server sends.
   - Every 5 seconds the agent checks the container's status and tries to connect to the engine's API port, at the same address the health check uses (the host and port of `engineHealthRequest`). The engine counts as dead on any of these:
     - the container is gone or has stopped;
     - the runtime reports the OOM flag;
     - the API port refuses connections 3 times in a row. After the engine core dies, vLLM's API process starts shutting down and closes its listening port first, so connections are refused. For an engine that does not shut down this way (SGLang, for one), the container status and the OOM flag cover it.
   - Each probe opens a new TCP connection. It does not reuse the hung request's connection or the HTTP client's keep-alive pool: the hung connection is exactly the established one, and reusing it cannot show that the listening port has closed.
   - The agent then abandons the request, waits up to 30 seconds for the container to exit, and reports the failure the way a container that stopped on its own is reported. Each keeps the phase it reports today: `health_check` for the startup prewarm, `sleep` for an ordered sleep or wake. The codes are:
     - if the runtime ever reported the OOM flag, `CONTAINER_OOM_KILLED` with `oom_killed`; also when the container still has not exited after 30 seconds, just without an exit code;
     - if the container exited without the OOM flag, `CONTAINER_EXITED` with the known failures found in its output;
     - when the server renders it, it adds `memory_limit_bytes` from the snapshot (decision 4).
   - When the container is still running after 30 seconds and there is no OOM flag, a prewarm reports `SLEEP_PREWARM_FAILED` and an order reports `SLEEP_STATE_UNCERTAIN`, as today, but without waiting out the 10 minutes.
   - nerdctl has no OOM flag, so on nerdctl such a kill is reported as an exit, with the engine's output. This is an existing limitation.
3. **A kill at the memory limit during startup is not retried.**
   - All three must hold: the code is `CONTAINER_OOM_KILLED`; the attempt's launch snapshot has a memory limit; and it failed while starting, by the same test as the controller's existing `failedStarting`: the phase is set and is neither `serving` nor `sleep`. The startup prewarm reports `health_check` and counts as starting; an old row without a phase does not. The test moves to `planning` so that the controller and the retry budget share one copy.
   - Such an attempt is charged the whole retry budget (`ChargedAttempts`), and the controller gives the unit up at once. `UNIT_RETRY_EXHAUSTED` carries the failure, whose explanation says it was killed at limit X and to raise the limit. After raising the limit, the operator retries the unit (`POST /api/v1/deployments/{id}/units/retry`).
   - Reason: the same model, the same launch and the same limit get killed at the same point again. After item 2 each failure takes only a minute or two, but retrying only delays the message, and the card stays held meanwhile.
   - Unaffected: an OOM while serving depends on load and keeps the normal budget; an OOM during an ordered sleep (phase `sleep`) happens only at that sleep, and the rebuilt instance serves as usual, so it keeps the normal budget too; an OOM without a memory limit depends on what else runs on the host and is unchanged.
4. **Verification.**
   - Server:
     - `planning` table tests without a store cover the skip decision: fits, does not fit, split per rank on multiple nodes, no limit, unknown weights;
     - the launch's literal wire JSON carries `skip_sleep_prewarm`;
     - the retry budget covers a kill during startup (given up at once), a kill while serving (retried as usual), a kill during an ordered sleep (phase `sleep`, retried as usual), an old row without a phase (retried as usual), and no limit (retried as usual).
   - Agent:
     - fake runtime and fake engine cover a skipped prewarm and a successful prewarm;
     - an OOM injected during the prewarm must be reported as `CONTAINER_OOM_KILLED` quickly, without waiting for the order timeout;
     - these paths are injected as well: the port refusing connections, the container exiting, the container still there after 30 seconds, a request timeout, a cancelled context, and a status query error.
   - The agent's port probe test closes the listening port while the hung request's connection stays open, and checks that a new connection detects the death (matching the port probe above).
   - The implementation PR includes the timeline from the GWKS-808 scene showing that vLLM's API port closes first after the engine core dies.
   - L2 and L3 are left to CI; after the fix, the same scenario is verified again on real hardware.

<!-- translation-source-sha256: 0903a2b604f0fb884d236bf3dc26860ff1dbd76747b7bc50391b6b27e114d2bb # ADR 0121: Inference Container CPU and Memory Limits Are a Typed Launch Fact: Deployment > Template > Site Default (per Card) > None, Enforced by the Runtime, and Nodes That Cannot Enforce Them Are Refused at Scheduling -->

<!-- translation-source-sha256: 4f8200a7578fe221a27e835b056136fec10f2adef305dcdd7e324a320048d123 ## Background -->

<!-- translation-source-sha256: a83aba28bf2643b73951142bbaef41a45417e61375bd57a42734c3d8f4f090bf ## Decision -->

<!-- translation-source-sha256: 27b27b66f9d9403471128bc3d845ff47adbc088be780b498789ea26335aeefbc ## Trade-offs -->

<!-- translation-source-sha256: 043c5932cf5517775a4b8ec4ce95d22ddb3043f484685cae64e7b3597ff1047a ## Consequences -->

<!-- translation-source-sha256: 4b8bc69b5b2a4a9bc4021e48a737e94d0b724bd3ac5e62ff2578a4f8e01c3a42 ## Amendment (2026-12-04): The Deployment's Template Snapshot -->

<!-- translation-source-sha256: 53f949ff64b66f8ce1bb1e56af1076fa9b84e5b5539a9c136254570a0b2f1d80 ## Amendment (2026-12-05): Process Overhead Counts as 0 Until the Engine Profile States It -->

<!-- translation-source-sha256: 6d7c60b0b6698e201db8e353811e3cb6e571e77e7f87fd472d7113f7e4167c1d ## Amendment (2026-12-06): The Startup Prewarm Is an L1 Sleep the Server Decides On; an Engine That Dies During a Sleep Order Is Reported by Its Real Cause -->
