# ADR 0121: 推理容器的 CPU 与内存上限是带类型的启动事实：部署 > 模板 > 站点默认（按卡） > 不限，由运行时执行，执行不了的节点在调度时拒绝

日期：2026-12-04 · 状态：提议中（GWKS-291；产品负责人 2026-12-04 认可设计备忘中的全部建议）；决策 8、9 由文末「修订（2026-12-04）」补充：部署的模板快照同样带上限，并参与迁移；决策 4、11 的进程开销由「修订（2026-12-05）」补充：引擎档案给出之前按 0 计；决策 11 由「修订（2026-12-06）」补充：启动预热也是 L1 休眠，由 server 决定是否做，引擎在休眠指令期间死掉按真实原因上报，启动阶段在上限处被杀不再重试

## 背景

推理容器今天启动时不带 CPU 与内存上限。共用一台主机的站点（GWKS-291 的站点）要求每个服务的容器不能占满主机。

- agent 的容器描述 `runtime.WorkloadSpec`（`internal/agent/runtime/runtime.go`）里与主机资源有关的只有 `ShmBytes`，以及原样交给 `docker run` 的 `DockerArgs`。
- 用户今天可以把 `--cpus`、`--memory` 写进部署或模板的 `docker_args`：`managedDockerOptions`（`internal/server/deploy/docker_args.go`）不拦它们，docker 与 nerdctl 照样传下去。server 不知道这个值，预览、休眠检查、OOM 说明都看不到它；kube 驱动不认识这两个选项，整个启动被拒绝（`internal/agent/runtime/kube/podspec.go` 的 `translateDockerArgs`）。
- kube 驱动给每个 Pod 写死 `requests: cpu 500m, memory 1Gi`，不写 CPU 与内存的 `limits`。
- udocker（runveil，基于 ptrace 的 PRoot）与 macOS 的 host 运行时没有 cgroup，执行不了任何上限。
- server 已经在若干地方按主机内存做判断：CPU KV 层在 `/dev/shm` 里（`deploy.launchShmBytes`），L1 休眠把权重搬进主机内存并按节点可用内存拒绝（`planning.L1HostMemoryRefusal`），容器被 OOM 杀掉时上报 `CONTAINER_OOM_KILLED`。加了内存上限之后，这几处都要把上限算进去。
- 平台已有「启动用到 agent 才提供的能力，老 agent 就在调度时拒绝」的规则（`planning.launchAgentCapabilities`、`agentCapabilityRefusal`，原因码 `agent_capability_missing`）。
- 宿主机的 CPU 与内存预留（ZStack Cloud 一侧，GWKS-292）是另一张单。它需要知道 gpuworks 的服务用多少，本 ADR 给出这个数，但不决定预留怎么做。

## 决策

1. **CPU 与内存上限是两个独立的、带类型的启动事实。**
   - CPU 以毫核计（`cpu_millis`），落到 CFS 配额，不是绑核；内存以字节计（`memory_bytes`），是 cgroup 硬上限。
   - 两者各自解析：模板可以只写内存、不写 CPU。
2. **来源与优先级：部署 > 模板 > 站点默认 > 不限，先写了值的那一层生效。**
   - 部署：运维对这个服务的决定。
   - 模板规格：模板作者对引擎所需的说明，例如 CPU KV 层大的模板写 64 GiB。
   - 站点默认：**按卡**给出（每卡多少毫核、每卡多少字节），乘以实例的卡数。用 dGPU 分到半张卡的实例按一张卡计：这个默认值管的是宿主机一侧的进程，它们不随卡被切分而变少。不占卡的实例同样按一张卡计（卡数取 `max(卡数, 1)`），站点默认不会因为乘以零而变成「不限」。
   - 都没写：不限。容器创建时不带 `--cpus` 与 `--memory`，与今天相同。
   - 部署层与模板层用同一组取值：`0` 表示没写、沿用下一层，`-1` 表示**明确不限**、不再沿用下一层，正数是值。运维因此能让一个服务不受模板或站点默认的限制。控制台把它显示成「沿用 / 不限 / 指定值」三选一，不显示原始取值。
   - 站点值是**默认值，不是上限**：部署或模板写了更大的值照样生效。站点上限不在本 ADR 内；以后要加，单独作为一条设置，在解析之后检查，超过就以码拒绝，不悄悄压低。
   - 本 ADR 不设按节点的默认值。「这台主机有多少归 gpuworks」是 GWKS-292 宿主机预留要回答的问题，不在这里另开一个节点级的设置。
3. **解析只有一处，结果连同来源记在实例的启动快照里。**
   - 在 `deploy.ResolveLaunch` 里、与 `launchShmBytes` 并列解析，预览、创建、编辑与控制器都看同一个结果。
   - 解析结果与来源（`deployment` / `template` / `site_default` / `none`）写进 `proto.ResolvedLaunch`，随实例已有的启动快照（`instances.spec`）保存，不另开列。新字段零值不写出（`omitempty`），没有上限的实例的快照与今天逐字节相同，快照比较不因本 ADR 而变化。
   - 站点默认改了之后，正在运行的实例要等下次创建容器才用上新值。只有**实例详情**显示「当前以 X 运行，下次启动用 Y」：X 取自快照，Y 由 server 在这次详情请求里按部署、模板与站点设置各读一次、用纯函数乘该实例的卡数算出。实例列表只显示快照里的值，不逐实例重新解析。
4. **server 在解析时按已知的需求检查上限。**
   - **拒绝下限 = CPU KV 层 + `cpu_offload_gb`**。两者都由引擎整块写入：CPU KV 层在 `/dev/shm` 的 tmpfs 里，`cpu_offload_gb` 在进程的匿名内存里，都计入容器的内存 cgroup。内存上限低于它就**拒绝**，码 `CONTAINER_MEMORY_LIMIT_BELOW_LAUNCH_NEED`，参数是上限、下限与两个组成部分。容器若照常启动，会在加载阶段被 OOM 杀掉。
   - `/dev/shm` 大小（`launchShmBytes` 的结果）已经包含 CPU KV 层，下限里不再加它，免得把 KV 层算两次。`--ipc=host` 时 `launchShmBytes` 返回 0，但 KV 层写在主机的 `/dev/shm` 里，tmpfs 的页仍计入写它的进程所在的 cgroup，所以下限照样包含 KV 层。
   - 内存上限低于「下限 + `/dev/shm` 余量（`launchShmBytes` 结果减去 KV 层，给 NCCL 与 torch IPC 用，按实际写入计费）+ 引擎档案里的进程开销」时**警告**，码 `CONTAINER_MEMORY_LIMIT_TIGHT`。经页缓存加载权重可以回收，只会变慢，不计入。
   - CPU 上限低于引擎需要的核数（与现有 W10 同一个算法：API server 数 + DP + 卡数，有 DP 时再加一）时**警告**，码 `CONTAINER_CPU_LIMIT_BELOW_ENGINE_NEED`。核少了引擎照样能起，只是慢，所以不拒绝。
   - 容器被 OOM 杀掉而且实例快照里有内存上限时，server 渲染 `CONTAINER_OOM_KILLED` 的说明时从快照取上限，作为参数 `memory_limit_bytes`，说明写成「在内存上限 X 处被杀，请调高上限」。码不变，agent 不新增上报字段：快照就是这个容器启动时用的值。
5. **不给容器交换空间：`--memory-swap` 等于 `--memory`。** docker 的默认是给上限两倍的交换空间，推理引擎被换出时延迟会失控，而且这时的「上限」也不再是运维写的那个数。
6. **驱动按带类型的字段执行，server 不往 `DockerArgs` 里写选项。**
   - `runtime.WorkloadSpec` 增加 `Resources ResourceLimits{CPUMillis, MemoryBytes}`，零值表示不限；agent 在 `toWorkloadSpec` 里从 `ResolvedLaunch` 拷贝。
   - docker 与 nerdctl 写 `--cpus=<毫核/1000>`、`--memory=<字节>`、`--memory-swap=<字节>`。
   - kube 写 `resources.limits.cpu` 与 `resources.limits.memory`；`requests` 仍是今天的 `500m` / `1Gi`，但不超过上限。
   - udocker 与 host 什么都不写，也不会收到带上限的启动（决策 7）。
   - 驱动里没有厂商分支，也不比较驱动名（[接入一个新的加速卡厂商](../dev/add-accelerator-vendor.md)「评审规范」）。
7. **执行不了上限的节点，在调度时以 agent 能力拒绝。**
   - 静态的一半：`runtime.DriverInfo` 增加 `ResourceLimits bool`。docker、nerdctl、kube 为真，udocker 与 host 为假。
   - 运行时的一半：可选接口 `runtime.ResourceLimitProber`，由 docker 与 nerdctl 实现，读各自的 `info`，判断是否支持内存上限与 CFS 配额（rootless 需要 cgroup v2 并委派了 cpu 与 memory 控制器）。
   - 两半都成立时，agent 在 hello 里声明能力 `proto.CapLaunchResourceLimits = "launch.resource_limits"`；不成立时声明原因码，作为 hello 里与 `Caps` 并列的带类型字段：`RESOURCE_LIMITS_RUNTIME_UNSUPPORTED`（驱动本身不支持）或 `RESOURCE_LIMITS_CGROUP_UNAVAILABLE`（探测失败）。原因码跟能力一样只放在 hub 的会话里，不落库：离线节点不接受启动，下次 hello 会重新上报。
   - 启动的上限不为零时，`launchAgentCapabilities` 列出这个能力；节点没有声明它，就由现有的 `agentCapabilityRefusal` 以 `agent_capability_missing` 拒绝，原因码放进参数。老 agent 没有能力也没有原因码，按「agent 版本太老」拒绝。调度器不加新路径。
   - 不选「在执行不了的节点上去掉上限照常启动、只给警告」：那样跑起来的容器与预览里显示的不同，正是能力规则要防止的。
   - 节点 DTO 增加 `container_resource_limits: {status: supported | unsupported | unknown, code}`，由 server 算出。
8. **`docker_args` 不再能写这些选项；迁移后存量里一个都不留。**
   - `--cpus`、`--cpu-quota`、`--cpu-period`、`--memory`、`-m`、`--memory-swap`、`--memory-reservation` 加入 `managedDockerOptions`，码 `DOCKER_ARG_USE_RESOURCE_FIELD`。否则同一个上限会有两个来源。
   - `--cpuset-cpus` 照样允许：绑核（NUMA 放置）是另一回事，不是配额。
   - 存量必须清干净：部署的 `container_overrides` 在每次解析启动时都会重新校验（`ResolveEffectiveCommand` → `ContainerOverrides.Validate` → `ValidateDockerArgs`），模板规格的 `docker_args` 在目录校验里也过 `ValidateDockerArgs`。迁移若留下任何一个被管理的选项，这个部署升级后下一次解析启动（重启、滚动、扩副本）就会失败。所以迁移对部署的 `container_overrides.docker_args` 与模板规格的 `docker_args` 逐个处理：
     - `--cpus=<小数>`：`cpu_millis = round(值 × 1000)`。
     - `--memory`、`-m`：按 docker 接受的写法换算成 `memory_bytes`：纯数字为字节，后缀 `b`、`k`/`kb`、`m`/`mb`、`g`/`gb`、`t`/`tb` 不分大小写、按 1024 进位，允许小数（`1.5g`）。不引入 docker 的解析库；迁移测试的用例取自 docker 对这些写法的实际换算结果。
     - `--cpu-quota` 与 `--cpu-period`：`cpu_millis = quota × 1000 / period`；只有 quota 时 period 取 docker 默认的 100000；只有 period 时没有配额，删除。
     - 同一层既有 `--cpus` 又有 `--cpu-quota` / `--cpu-period`：docker 拒绝两者并用，这样的部署今天起不来；迁移取 `--cpus`，删掉其余并写日志。
     - `--memory-swap`：决策 5 定了不给交换空间，删除并写进迁移日志（部署或模板、名字、原参数）。
     - `--memory-reservation`：软预留只在主机内存紧张时起作用，没有对应字段，也不换算成上限（换算会把软值变成硬上限），删除并写进迁移日志。
     - 解析不了的值：删除并写进迁移日志。docker 本身拒绝这样的 `docker run`，这些部署今天本来就起不来。
     - 迁移只读写这两处的 JSON，不在启动路径上给存量放行，所以校验规则只有一条。
   - 升级不触发滚动：迁移直接改库，不经过编辑与滚动的路径；控制器也不拿启动字段与实例快照比较（它只比较分区字段：`VRAMLimitBytes` 是否大于零、`SMLimitPct`、`PartitionBackend`），启动字段的改动只经编辑后滚动生效。所以不需要给任何比较函数开例外。正在运行的容器保留它今天经 `docker_args` 拿到的同一个上限；被删除的 swap 与软预留在下次创建容器时消失。测试断言迁移之后的一轮对账不替换任何实例。
   - 目录导入（外部导入的模板文件、官方目录）里带这些选项时**拒绝**，码同上，说明里写应改用模板规格的 `cpu_limit_millis` 与 `memory_limit_bytes`；导入不做换算，导入的文件由它的作者改。内置模板里没有这些选项。
9. **持久化：四个带类型的列与一条站点设置，同一个迁移。**
   - `deployments.cpu_limit_millis`、`deployments.memory_limit_bytes`：`BIGINT NOT NULL DEFAULT 0`，取值按决策 2。与 `VRAMLimitBytes` 并列。
   - `inference_specs.cpu_limit_millis`、`inference_specs.memory_limit_bytes`：同上，与 `shm_bytes` 并列。
   - 站点设置键 `container_resources`，值是一个具名类型 `store.ContainerResourcePolicy{CPUPerCardMillis, MemoryPerCardBytes}`，整体读写。
   - 为什么不推导：这三者都是人的决定（运维、模板作者、站点），从任何现有数据都推不出来。
   - 为什么部署的值不放进 `container_overrides` 的 JSON：往已有 JSON 里加键与加列同等对待，省不了什么；而以后按节点汇总上限（GWKS-292，或节点容量准入）要在不解码 JSON 的情况下读它。
   - 迁移在一个事务里加列、加设置类型、执行决策 8 的 `docker_args` 搬移；测试覆盖 schema、版本标记、重复执行幂等、中途注入错误整体回滚，以及旧数据的搬移。
   - 不持久化：节点能否执行（hub 会话）、推出的需求下限、预览里按节点的汇总。
10. **v1 里上限不占节点容量。**
    - 上限是上限，不是预留。调度器不把它算进节点容量，`CPUCores` 与 `MemTotalKB` 不参与放置。
    - 只有请求**按节点身份点名了节点**时预览才算这个和：`node_requirements` 里有节点身份键 `nodelabel.KeyNode`（值是节点 UUID；手动放置就表达为它，多机时是各 rank 点名的节点）。算的节点就是点名的那几个，个数由请求写明，不由匹配结果决定。只用其他标签键的选择器从不算这个和，不论它匹配到几个节点，所以没有要调的上限。对每个点名的节点，节点上已有实例的上限之和加上这一个，与节点的核数、内存比较，超出时警告，码 `CONTAINER_LIMITS_OVERSUBSCRIBE_NODE`。也不对 `eligible_nodes` 逐个计算。
    - 这是**新增的读取**：今天的评估与预览路径不读实例。每个钉住的节点一次按 `node_id` 走索引的实例读取（只取 `spec` 列），从快照解出上限；读的行数等于这几个节点上的实例数，与集群规模无关（1000 节点 / 3000 实例规模约束）。
    - kube 的 `requests` 不随上限上调，kube 的调度行为不变。
    - 按容量准入（需要每个实例的上限成为带类型的列、在节点快照里增量维护每个节点的和、调度器新增原因码）与 GWKS-292 的宿主机预留一起另行设计。本 ADR 提供纯函数 `planning.InstanceResourceLimits(launch)`，给那个设计取数。
11. **多机、PD 与休眠。**
    - 多机：上限按容器计，每个 rank 各自一份；每个 rank 所在节点都要有能力，现有的按组拒绝照样适用；站点默认按该 rank 自己的卡数相乘。
    - PD：prefill 与 decode 从同一个部署和模板解析，上限相同；需求下限按角色各算一次（`/dev/shm` 已按角色解析）。按角色分别覆盖不在 v1。
    - L1 休眠把这个实例的权重份额搬进引擎进程的主机内存，计入内存 cgroup。实例有内存上限时，`ResolveSleepLevel` 增加一条检查：权重份额 + CPU KV 层 + 进程开销超过上限就拒绝 L1，码 `SLEEP_MEMORY_LIMIT_INSUFFICIENT`；自动休眠退回 L2，与 `SLEEP_HOST_MEMORY_INSUFFICIENT` 的处理相同。
    - L2 休眠与唤醒不重建容器，上限不变。改了上限要等下次创建容器才生效，走编辑后滚动的现有路径；不用 `docker update` 在线修改。
12. **API 与控制台只展示 server 算出的值。**
    - 部署创建与编辑请求增加 `container_resources: {cpu_millis, memory_bytes}`，取值按决策 2，在 `deployment` 包里校验，非法值回 `CONTAINER_LIMIT_INVALID`。
    - 预览 DTO 增加 `resources: {cpu_millis, memory_bytes, cpu_source, memory_source, enforced, unenforced_code, floors}`，警告走已有的 `warnings`。来源为 `site_default` 时，值是 server 按这次草稿的卡数算好的具体值。
    - 部署表单的「沿用」一栏显示预览 `resources` 里的值与来源（例如「沿用站点默认：8 核 / 64 GiB」），随每次预览刷新；前端不做「每卡 × 卡数」。部署字典不下发站点默认。
    - 站点默认经已有的设置接口在 `container_resources` 键下读写，设置页显示每卡值。
    - 模板规格 DTO 增加两个字段，目录校验码 `CATALOG_CPU_LIMIT_INVALID`、`CATALOG_MEMORY_LIMIT_INVALID`。
    - 实例 DTO 显示快照里的上限与来源；「下次启动用」只出现在实例详情（决策 3）。
    - 码的归属（ADR 0067）：`RESOURCE_LIMITS_RUNTIME_UNSUPPORTED`、`RESOURCE_LIMITS_CGROUP_UNAVAILABLE` 由 agent 产出、server 读取，放 `internal/proto`；`DOCKER_ARG_USE_RESOURCE_FIELD` 与同类码一起放 `internal/server/deploy/docker_args.go`；`SLEEP_MEMORY_LIMIT_INSUFFICIENT` 与 `SLEEP_HOST_MEMORY_INSUFFICIENT`、`SLEEP_HOST_BACKING_INSUFFICIENT` 一起放 `internal/server/messages/sleep.go`；其余 `CONTAINER_*`、`CATALOG_*` 放 `internal/server/messages`。
    - 每个新码在同一个改动里补 en/zh 文案，路由清单与 DTO 的字面 wire JSON 测试同步更新。
## 取舍

- **带类型的字段，还是认可 `docker_args` 里的 `--cpus` / `--memory`**：后者最便宜，但 server 永远不知道上限，做不了需求检查、休眠检查，也给不了 GWKS-292 数；kube 还要翻译这两个选项。前者多四个列、一个能力、四处驱动改动，换来上限是平台知道的事实。
- **执行不了时拒绝，还是去掉上限照常启动**：拒绝会让只有 udocker 或 macOS 节点的站点无法使用上限；去掉上限会让容器与预览不一致，而且运维以为限住了。选拒绝，原因码说明哪个节点为什么不行。
- **站点值是默认还是上限**：上限更符合「不能占满主机」的字面要求，但会挡住确实需要更多内存的模板。站点目前要的是有一个合理的默认，先做默认；上限以后作为单独的设置补上。
- **按卡还是绝对值的站点默认**：绝对值对 1 卡和 8 卡的实例一视同仁，8 卡实例的宿主进程明显更多。按卡更接近实际需要；模板与部署写绝对值。
- **现在就做容量准入，还是先不占容量**：准入是长期正确的做法，但要新增实例上的事实、节点快照里的增量和、新的调度原因码，还要与一份尚不存在的 GWKS-292 设计对齐。先只做执行与预览警告。

## 后果

- 部署表单的容器一节增加 CPU 与内存两栏（沿用 / 不限 / 指定值）；节点详情显示是否能执行上限及原因；实例时间线在 OOM 时说明是被上限杀掉。
- 文档：部署操作指南说明三层来源与「不限」；[API 参考](../reference/api.md) 增加请求字段与 DTO 字段；失败码参考补新码。
- 迁移：四个列、一条设置、`docker_args` 搬移，见决策 9。
- 老 agent 不声明 `launch.resource_limits`：写了上限的部署不会放到它们上，原因是 agent 版本太老；没写上限的部署不受影响。
- udocker 与 macOS 节点不能承载写了上限的部署；站点默认一旦设了值，这些节点上就只能放明确「不限」的部署。
- 用 `docker_args` 写过 `--cpus` / `--memory` 的存量部署，迁移后改由新字段表达，在 kube 节点上也能启动了；写过 `--memory-swap` 或 `--memory-reservation` 的部署，下次创建容器时不再有交换空间与软预留，迁移日志逐条列出。
- 测试：docker 与 nerdctl 的 `info` 夹具取自真实输出（rootful、rootless 有委派、rootless 无委派），断言驱动生成的完整 argv；kube 断言 Pod 的 `limits`；udocker 与 host 断言不声明能力；`planning` 用不开库的表格测试覆盖优先级（每一层的 `-1`）、按卡相乘、需求下限与老 agent 拒绝；迁移的旧数据测试：在迁移前的 schema 里写入带各种 `--cpus`、`--memory`/`-m`、`--cpu-quota`/`--cpu-period`、`--memory-swap`、`--memory-reservation` 与无法解析写法的部署和模板规格，断言迁移后新列的值、`docker_args` 里不再有任何被管理的选项、迁移日志逐条列出删除项，且之后解析启动不再报 `DOCKER_ARG_USE_RESOURCE_FIELD`；L3（docker）真跑一个 512 MiB 上限、分配 1 GiB 的容器，断言实例以带上限参数的 `CONTAINER_OOM_KILLED` 失败。

## 修订（2026-12-04）：部署的模板快照

决策 8、9 只点名了模板规格表 `inference_specs`。但正在运行的部署启动时不读这张表：它按自己的模板快照解析，即 `deployments.template_snapshot`，JSON 类型 `deploy.CatalogSelection`。快照在创建与编辑时从模板规格复制，已经带着模板的 `shm_bytes`、`memlock_unlimited` 与 `docker_args`；启动时快照里的 `docker_args` 原样传下去，不过 `ValidateDockerArgs`。漏掉快照有两个后果：

- 模板的 `docker_args` 里写过 `--memory` 的部署，迁移之后快照里还留着这个选项，等驱动按带类型的上限执行时，容器会拿到两个 `--memory`。
- 优先级里的模板这一层在启动时没有来源。

1. **快照增加两个键 `cpu_limit_millis`、`memory_limit_bytes`**，取值与模板规格的同名列相同（决策 2：`0` 沿用，`-1` 明确不限，正数是值）。
   - 创建与编辑时与 `shm_bytes` 一起从模板规格复制。
   - 启动时模板层取快照里的值，不读模板规格的当前行。这是快照已有的规则：正在运行的部署保留创建时的模板事实，改模板不会悄悄改变已有部署。
   - 往已有 JSON 里加键与加列同等对待。这两个值是模板作者的决定，推导不出来；快照整体读写，库里不按它们查询，所以不另开列。`template_snapshot` 的列注释同步写明它带这两个键。
   - 缺这两个键的快照（本修订之前写入的）读作 `0`，即沿用站点默认。迁移会把能换算的值写进去（见第 2 条）。
   - 把部署导出为模板时，导出的模板规格从快照取这两个键，写进它的 `cpu_limit_millis` 与 `memory_limit_bytes`，与 `shm_bytes` 一样（`templateSpecFromSnapshot`）。导出前的核对（`verifyTemplateLaunch` → `sameExecutable`）按导出规格重放出的启动与实际启动比较，比较项加上解析出的上限（`ResolvedLaunch.Resources`）；否则迁移把 `--memory` 搬进这两个键之后，导出会悄悄丢掉模板层的上限，而核对发现不了。
2. **第 2 部分的迁移同样改写每个部署快照的 `docker_args`**，换算规则与决策 8 相同：
   - `--cpus`、`--cpu-quota`/`--cpu-period`、`--memory`/`-m` 换算进快照的两个键；
   - `--memory-swap`、`--memory-reservation` 以及解析不了的值删除，并写进迁移日志；
   - 迁移之后快照的 `docker_args` 里不再有任何被管理的选项。
   - 与部署自己的 `container_overrides.docker_args` 在同一个事务里处理。
   - 升级同样不触发滚动：迁移直接改库，控制器不比较启动字段（决策 8）。
3. **旧数据测试补三种情况**：
   - 不带这两个键的快照，迁移后两个键读出 `0`；
   - `docker_args` 里仍带 `--memory` 的快照，迁移后 `memory_limit_bytes` 是换算值、`docker_args` 里不再有 `--memory`，之后解析出的启动只有一个内存上限，就是这个值；
   - 这样迁移过的部署导出为模板：导出规格带着换算后的 `memory_limit_bytes`，按它重放出的启动与实际启动的上限相同，导出核对通过；导出规格缺这个值时核对失败。

实施拆分：第 2 部分分成 2a（agent：驱动执行、能力与原因码；server 还不下发上限，所以运行时什么都不变）与 2b（server：接入 `ResolveLaunch`、能力拒绝、`docker_args` 迁移，包括本修订的快照，模板导出带上限，管理选项与目录导入的拒绝，以及评测的环境记录：它今天从容器参数里带出 `--memory`/`--cpus`，上限成为带类型的字段之后改从解析出的上限取 CPU 与内存上限，不再解析容器参数。按[评测信息与报告规范](../dev/benchmark-reporting-standard.md)这是观测事实，不能悄悄消失）。部署创建与编辑请求的 `container_resources` 字段（决策 12）随预览 DTO 放在第 3 部分。2a 与 2b 都在下一次切发布线之前合入。

## 修订（2026-12-05）：进程开销在引擎档案给出之前按 0 计

决策 4 的 `CONTAINER_MEMORY_LIMIT_TIGHT` 警告与决策 11 的 L1 检查都计入「引擎档案里的进程开销」，即引擎进程自身占的主机内存（CUDA 上下文、Python 运行时、分词器等）。但引擎档案里没有这一项：没有哪个引擎声明过它，这个数随引擎版本、并行方式与卡型变化，仓库里也没有有依据的值。

1. **在引擎档案给出之前，进程开销按 0 计**（产品负责人 2026-12-05 选定）。
   - 这个数只有一个出处 `deploy.EngineProcessHostBytes(engine)`，TIGHT 警告与 L1 检查都从它取，目前对所有引擎返回 `0`。多机时每个 rank 各算一份，不按 rank 摊分。
   - 不在这里填一个估计值：估大了会误报 TIGHT、误拒本来放得下的 L1；估小了与 0 一样漏算，还让人以为已经算过。
2. **后果：两项检查只覆盖已知部分。**
   - TIGHT 只看拒绝下限（CPU KV 层 + `cpu_offload_gb`）加 `/dev/shm` 余量；L1 检查只看权重份额 + CPU KV 层。
   - 内存上限只比这些已知部分略高时，不出 TIGHT 警告，L1 也会放行，但容器仍可能在加载或 L1 休眠时被 OOM 杀掉。这时实例以带 `memory_limit_bytes` 的 `CONTAINER_OOM_KILLED` 失败（决策 4），说明里写着被杀时的上限，运维按提示调高上限或改用 L2。
   - 「操作 sleep / wake」页的「L1 休眠前的主机内存检查」一节，与「排障指南」页「sleep / wake 失败」表里 `SLEEP_MEMORY_LIMIT_INSUFFICIENT` 一行写明引擎进程自身的内存暂按 0 计。
3. **收回条件。**
   - 引擎档案为某个引擎给出实测的进程主机内存（按引擎版本，必要时按并行方式与卡型，附测量方法与来源）之后，`EngineProcessHostBytes` 对这个引擎返回该值，两项检查随之计入，文档里对这个引擎的「按 0 计」同步改掉。
   - 所有内置引擎都有实测值后，本修订收回。实测由 GWKS-795 跟进。
4. **验证。** `planning` 的表格测试覆盖进程开销把需求推过上限、多机时每个 rank 各算一份进程开销；API 的字面 wire JSON 断言 L1 被拒时的码与参数。

## 修订（2026-12-06）：启动预热也是 L1 休眠，由 server 决定；引擎在休眠指令期间死掉按真实原因上报

GWKS-808 在真机上发现：一个可休眠部署，模型权重 7.5 GiB，内存上限 6 GiB。实例健康后，agent 照例做启动预热（[ADR 0059](0059-service-levels-and-the-residency-arbiter.md)：每个可休眠实例启动后做一次 L1 休眠再唤醒）。这次 L1 把权重搬进主机内存，容器的 cgroup 当即杀掉了引擎核心进程。vLLM 的 API 进程在退出前要等已打开的连接关闭，agent 的休眠请求就一直挂着，直到 10 分钟的指令超时，最后报 `SLEEP_PREWARM_FAILED`，而不是 `CONTAINER_OOM_KILLED`。控制器在同样的上限下重建，连续 3 次，每次约 12 分钟。

问题有两层：

- **定义。** 决策 11 只管 server 下达的 L1，漏了 agent 自己做的那一次 L1，也就是预热。预热成功后实例就占着主机缓冲（`L1HostBufferHeld`），决策 11 以后不会再拒绝它；而决策 11 本该拒绝的实例，在预热时引擎已经被杀了。所以在新实例上，决策 11 的拒绝走不到。
- **逻辑。** agent 发出休眠请求后只等引擎回答，不看引擎还在不在。

复现现场的端口探测（2026-12-06）证实了第 2 条的判据：OOM 之后，API 端口在约 12 ms 内就拒绝连接，已经没有监听；运行时此时报 `OOMKilled=true`，同时 `Running=true`；请求之所以挂住，是因为 uvicorn 在等 agent 自己那条已建立的 `POST /sleep` 连接关闭。

下面三点由产品负责人 2026-12-06 选定：快速失败同时覆盖启动预热和 server 下达的休眠、唤醒指令（第 2 条）；启动阶段在上限处被杀，一次就放弃，提示调高上限后手动重试，服务期间和没有上限时的 OOM 照旧重试（第 3 条）；L1 需求里的权重暂按 1 倍计，倍数另开单实测（第 1 条）。

1. **预热做不做由 server 决定，agent 不另写规则。**
   - 解析出的启动（`proto.ResolvedLaunch`）增加 `skip_sleep_prewarm`（布尔，`omitempty`；`true` 表示不做预热），在期望状态里是 `launch.skip_sleep_prewarm`，与 `api_port_unstated` 同类：server 判定、agent 照做。
   - 它随实例的启动快照（`instances.spec`）保存，与解析出的上限同处，不另开列；零值不写出，不跳过的实例的快照与今天逐字节相同。往已有 JSON 里加键与加列同等对待：它是这次启动的判定：agent 推导不出来（它不知道权重大小，也不该自己算），值随启动快照固定，下发期望状态时现算就要逐实例读模型，不可取；快照整体读写，库里不按它查询。
   - server 解析启动时设置它，条件同时满足三条：部署可休眠；解析出的启动带内存上限；按决策 11 的算法（权重份额 + CPU KV 层份额 + 进程开销），L1 的需求超过上限。
   - 需求只由一个函数计算，启动与决策 11 的检查都调它。模型权重大小未知时不跳过，与决策 11 不拒绝的条件一致。
   - 需求里的权重份额暂按 1 倍计，这会少算。真机上 vLLM 第一次 L1 钉住的主机内存约为权重的 1.44 到 1.9 倍（pinned 缓冲加分配器开销），以后的 L1 复用这块缓冲。所以上限只比 1 倍需求略高时，这里不跳过、决策 11 也不拒绝，引擎仍会在第一次 L1 时被杀。这时由第 2、3 条兜底：很快报 `CONTAINER_OOM_KILLED`（带 `memory_limit_bytes`），启动阶段只试一次，不再挂 10 分钟、重建 3 次。倍数由 GWKS-811 实测后写进引擎档案，届时收回这一条；进程开销的少算另见 GWKS-795（修订 2026-12-05）。
   - agent 不做判断：除非这个字段要求跳过，否则照常预热（前端与 agent 不做业务判断）。
   - 后果：这样的实例从不占主机缓冲，它的每一次 L1 都会被决策 11 拒绝。显式 L1 返回 409，自动休眠退回 L2，所以它只能睡在 L2。预热本来是为了摊掉首次 L1 的冷启动开销，L1 既然不会发生，省掉预热不损失什么。
   - 字段取否定的写法，零值就是今天的行为：不认识这个字段的 server 下发的启动，新 agent 照常预热。不认识这个字段的 agent 仍会预热，但这样的 agent 只有第 2a 部分合入之后、本修订实现之前的构建（能执行上限的 agent 从第 2a 部分开始才有），没有发布过。
   - 预热不看节点可用主机内存（`SLEEP_HOST_MEMORY_INSUFFICIENT` 那条检查），这一点不在本修订范围内，保持现状。
2. **引擎在休眠或唤醒指令期间死掉，按真实原因尽快上报。**
   - 适用范围：agent 等引擎回答休眠或唤醒请求的期间，包括启动预热和 server 下达的指令。
   - agent 每 5 秒查一次容器状态，同时尝试连接引擎的 API 端口，地址与健康检查用的同一个（`engineHealthRequest` 的主机与端口）。出现下面任一情况，就判定引擎已经死了：
     - 容器不在了，或已经停止；
     - 运行时报告 OOM 标志；
     - API 端口连续 3 次拒绝连接。vLLM 的 API 进程在引擎核心死后进入关闭流程，监听端口先关，所以会拒绝连接。不走这条关闭流程的引擎（如 SGLang），由容器状态与 OOM 标志兜底。
   - 每次探测都新建一条 TCP 连接，不复用挂着的那条请求连接，也不走 HTTP 客户端的 keep-alive 连接池。挂住的正是那条已建立的连接，复用它看不出监听端口已经关了。
   - 判定之后，agent 放弃这次请求，最多等 30 秒让容器退出，再按「容器自己停止」的方式上报。上报的阶段沿用今天各自的阶段：启动预热是 `health_check`，下达的指令是 `sleep`。码如下：
     - 运行时报告过 OOM 标志，报 `CONTAINER_OOM_KILLED`，带 `oom_killed`；容器 30 秒后仍未退出也这样报，只是没有退出码；
     - 容器已经退出而没有 OOM 标志，报 `CONTAINER_EXITED`，带输出里识别出的已知故障；
     - server 渲染时，从快照取出 `memory_limit_bytes` 一并给出（决策 4）。
   - 容器 30 秒后仍在运行、也没有 OOM 标志时，预热报 `SLEEP_PREWARM_FAILED`，指令报 `SLEEP_STATE_UNCERTAIN`，与今天相同，只是不必再等满 10 分钟。
   - nerdctl 没有 OOM 标志，这种被杀在 nerdctl 上按退出上报，带引擎的输出。这是已有的限制。
3. **启动阶段在内存上限处被杀，不再重试。**
   - 条件同时满足三条：码为 `CONTAINER_OOM_KILLED`；这次尝试的启动快照带内存上限；失败发生在启动期间，判据与控制器已有的 `failedStarting` 相同：阶段非空，且既不是 `serving` 也不是 `sleep`。启动预热上报 `health_check`，算启动；没有阶段的旧行不算。这个判据挪到 `planning`，控制器与重试预算共用一份。
   - 这样的尝试按整份重试预算计（`ChargedAttempts`），控制器当即放弃这个 unit。`UNIT_RETRY_EXHAUSTED` 带上这次失败，说明里写着在上限 X 处被杀、请调高上限。调高上限之后，运维对这个 unit 发起重试（`POST /api/v1/deployments/{id}/units/retry`）。
   - 理由：同一个模型、同一份启动、同一个上限，会在同一处再被杀一次。第 2 条之后每次失败只要一两分钟，但重试只会推迟提示的出现，期间还一直占着卡。
   - 不受影响的情况：服务期间的 OOM 与负载有关，仍按普通预算重试；下达的休眠指令期间的 OOM（阶段 `sleep`）只在那次休眠时发生，重建后的实例照常服务，仍按普通预算重试；没有内存上限时的 OOM 取决于主机上还跑着什么，也不变。
4. **验证。**
   - server：
     - `planning` 用不开库的表格测试覆盖「跳过预热」的判定：放得下、放不下、多机按 rank 分摊、没有上限、权重未知；
     - 启动的字面 wire JSON 带 `skip_sleep_prewarm`；
     - 重试预算覆盖启动阶段被杀（立即放弃）、服务期间被杀（照常重试）、下达的休眠时被杀（阶段 `sleep`，照常重试）、没有阶段的旧行（照常重试）、没有上限（照常重试）。
   - agent：
     - 用 fake runtime 和 fake 引擎覆盖跳过预热、预热成功；
     - 预热期间注入 OOM，要求很快报 `CONTAINER_OOM_KILLED`，不等指令超时；
     - 另外注入以下路径：端口拒绝连接、容器退出、30 秒后容器仍在、请求超时、上下文取消、状态查询出错。
   - agent 的端口探测测试要让监听端口关闭、挂着的请求连接保持打开，验证新建连接能判出死亡（对应上面的端口探测结果）。
   - 实现 PR 附上 GWKS-808 现场的时间线，证明引擎核心死后 vLLM 的 API 端口先关。
   - L2、L3 交给 CI 运行；修完之后在真机上复验同一个场景。
