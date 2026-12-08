# ADR 0097: 指定的运行时起不来时，agent 一直重试并明说没有运行时

日期：2026-12-02 · 状态：已接受，已实施

## 背景

以 `--driver=kube` 运行的 agent 在启动时要读自己的 Kubernetes 节点、pod 与 DaemonSet（`kube.Driver.Detect`）。集群 API 不通时，探测失败，agent 不建 engine，就这样一直运行下去。在测试环境里，一台 kube 节点的 API 宕了十几个小时，暴露出三处缺口：

1. **不重试。** 指定 kube 运行时时，探测失败就返回空选择。分钟级复查要求已有 engine，并且对 kube 节点直接返回（`recheckRuntimeFallback`、`applyAutoRuntime`）。API 恢复之后，agent 仍然没有运行时，直到有人重启它。
2. **静默丢弃。** 没有 engine 时，`OnStateSync` 与 `OnStateUpdate` 把实例的期望状态和 `RemovedInstances` 一并丢掉，既不上报，也不记日志。
3. **server 看不出来。** agent 上报的 `runtime_driver` 为空。server 把空值当作「不知道」：保留存着的 `kube`，既不停止调度，也不恢复调度（`store/node_status.go` 的 `runtimeKnown`）。结果评估说可以部署，新部署一直 pending、没有事件，删除停在 `deployment removal pending`，看不到原因。

空的 `runtime_driver` 本身不能当作信号：老 agent 在正常启动的间隙也会上报空值，把它当成「没有运行时」会让节点在每次重启时被停止调度。

## 决策

1. **指定的 kube 运行时起不来时，agent 一直重试，起来后重启自己装上它**（`internal/agent/app/runtime_missing.go`）。
   - 重试间隔从 5 秒起翻倍，最长 1 分钟，每次等待随机偏移至多 ±20%：同一次 API 故障里一起起来的 agent 不会按同一节奏探测，API 恢复时也不会在同一秒一起重启、一起重连 server。每次探测最多 30 秒，启动时那一次也是：API 接受连接却不应答时，启动探测按 `runtime_unreachable` 结束，agent 照常连接 server 并上报。随 agent 的 context 结束：等待中或探测中 context 结束，都不再探测、不重启。
   - 不论原因类别，只要指定的 kube 运行时没起来就重试：`runtime_setup_failed` 里多数原因（如 RBAC 的 403）修好之后同样会自行恢复。只有 Pod 环境变量缺失要重新应用 manifest，因为进程的环境变量在运行中不会变。
   - 探测成功后，agent 用 `reexecAgent` 重启自己，与加速卡工具晚到时的做法相同（`accelerator_reprobe.go`）。engine、kube 驱动的后台循环、卡的归还、Slurm 都是启动时按运行时建一次的。原地换上 engine 要把 `NodeRuntime.engine` 改成可替换，并把只在启动时开的后台协程挪到运行中再开，改动面大，也容易出竞态。没有 engine 就没有实例在跑，所以不用等节点空闲。
   - 不会循环重启：一次探测成功只触发一次重启。重启失败时（`exec` 返回错误），agent 保持原样，继续按退避重试，下一次探测成功再重启一次。新进程在连接 server 之前同步完成探测；探测又失败时，它接着上一个进程已经退避到的间隔等待，而不是从 5 秒重新开始：重启时把当时的间隔写进环境变量 `GPUWORKS_FORCED_RUNTIME_RETRY` 交给新进程，新进程读一次后立即删除，不传给它启动的任何东西。所以 API 抖动（一次探测通过、下一次又不通）时，重启和重连的间隔照样退避到 1 分钟，不会每 5 秒循环一次。
   - 日志只在开始等待、原因类别变化、探测成功和重启失败时各写一条，每次重试不写。
   - 只有 kube 重试。docker、nerdctl、udocker 被指定时不探测、直接构建；在本系统上不可用的驱动与无效的驱动名不会随时间变化。

2. **没有运行时，agent 在 `SysInfo.RuntimeGPUBlocked` 上报一个码，不新增字段。**
   - 新增两个码，定义在 `internal/proto`（`runtime_unavailable.go`），与 `RuntimeFallback*` 并列：
     - `runtime_unreachable`：运行时的控制端没有应答，或应答说自己不可用，agent 在重试。kube 上指读节点、pod、DaemonSet 时连接失败或超时，或 API server 返回 5xx、429。
     - `runtime_setup_failed`：控制端应答了但拒绝，或者本机条件不满足。kube 上指 API server 返回其他错误状态（如 403）、pod 环境变量缺失、kubelet 用的不是 containerd、准备主机工具失败；也包括在本系统上不可用的驱动与无效的驱动名。
   - 类别按错误类型判定（`kubeapi.Unreachable`：`errors.As` 取 `*kubeapi.APIError`、证书与 TLS 握手错误、`*url.Error`），不解析错误文本。证书校验失败（CA 不受信任、名字不符、证书无效）与 TLS 告警属于 `runtime_setup_failed`：它们不会随时间消失。
   - `RuntimeDriver` 仍为空：节点没有在用的运行时。驱动名由 server 存着的 `runtime_driver` 给出。
   - 只在 agent 被指定了运行时（不是 `none`）、而运行时没起来时上报。自动探测一个也没找到的情况不在本 ADR 范围内，行为不变。
   - **字段的含义因此放宽。** `runtime_gpu_blocked` 原来是「选中的运行时没法把卡交给容器」，现在是「这台节点的运行时无法运行实例」：原有的两个码是运行时在、但给不了卡，新的两个码是运行时根本没起来。所有读它的地方都按新含义改了措辞：proto、store 实体、DTO 与 API 文档的注释，控制台的停止调度提示（标题改为「该节点的容器运行时无法运行实例」，正文不再说「在容器启动时失败」），AI 助手的节点摘要，以及排障文档。
   - 为什么复用 `runtime_gpu_blocked`，而不是新开字段和列：
     - 没有运行时，是「无法运行实例」最直接的一种。
     - 它已经落库（`nodes.runtime_gpu_blocked`，64 字符），平台停止调度的原因就是从它推导的（`PlatformCordonReason`）。
     - `runtimeKnown` 已经把「驱动为空、但有阻断码」当作已知。
     - 老 server 收到非空的码同样会停止调度。

   新开字段的话要加一列，再加一条并行的停止调度原因，这正是 CLAUDE.md 要避免的新持久化事实。

3. **server 用已有的平台停止调度机制，不另起一套。**
   - `PlatformCordonReason` 不改：码非空时原因是 `runtime_gpu_blocked`。节点详情里的 `runtime_gpu_blocked` 是新码，客户端按码渲染文案。
   - 评估对停止调度的节点已经回 `node_cordoned`；指定该节点的部署按同一个原因等待，并记录调度事件。
   - 运行时起来之后，新进程上报 `runtime_driver: kube` 且没有阻断码，下一次状态上报就恢复调度（`decideScheduling`）。运维手动停止调度的节点不受影响。

4. **没有 engine 的 agent 对删除给出原因，不报完成。**
   - 对 `RemovedInstances` 里的每个实例上报 `removing`，带 `RuntimeFailure{Code: CONTAINER_RUNTIME_UNAVAILABLE, Runtime, Detail}`（已有的码与文案），永远不报 `stopped`：kube 的 pod 可能就在不通的 API 后面运行着。
   - server 照旧让删除等待，没有超时，强制删除仍是出口。实例的 `message` 与 `runtime_failure` 给出原因，不再是空泛的 `deployment removal pending`。
   - controller 每轮重试都会重推删除（约 15 秒一次），agent 每次都再报一次，与 engine 的 teardown pending 上报相同。

5. **没有 engine 的 agent 不对实例期望状态报失败，只记一次日志；原因由读实例时推导的提示给出。**
   - agent 分不清新启动的实例和可能已经在跑的实例：连接时的全量同步两种都带，增量更新也会为在跑的实例下发睡眠、dGPU 限额。engine 自己的规则是「查不到不等于不存在」，检查失败时保留占用并在本地重试（`reconcile.go`）。
   - 新实例由决策 3 挡住：节点停止调度后，调度不会再选它。
   - 节点上每个仍在的实例（不论 pending、running 还是正在删除）在读取时带一条提示（`notes`）：`INSTANCE_NODE_RUNTIME_UNREACHABLE` 或 `INSTANCE_NODE_RUNTIME_SETUP_FAILED`，参数是节点名。提示由 `deployment.InstanceNotes` 从节点的 `runtime_gpu_blocked` 推导，一次读取涵盖所有节点，不按实例读、不落库，运行时恢复后随之消失。

## 新旧版本混跑

| agent | server | 行为 |
|---|---|---|
| 老 | 新 | 老 agent 从不发新码。空的 `runtime_driver` 仍按「不知道」处理，不停止调度、不恢复调度，与现在相同。 |
| 新 | 老 | 老 server 看到非空的 `runtime_gpu_blocked` 就停止调度，原因记为 `runtime_gpu_blocked`；码消失后恢复调度。老控制台不认识新码，原样显示码本身。删除上报的 `CONTAINER_RUNTIME_UNAVAILABLE` 老控制台已有文案。老 server 不推导实例提示。 |
| 新 | 新 | 如上述决策。 |

新 agent 只在探测得出结论之后才设这个码，探测在连接 server 之前同步完成。所以正常启动的间隙不会上报它，不会误停调度。

## 持久化

不新增列、表或 JSON 键。`nodes.runtime_gpu_blocked` 多了两个取值；实例的 `runtime_failure` 用已有的 `CONTAINER_RUNTIME_UNAVAILABLE`；实例提示在读取时推导。

## 取舍

- **重启，而不是原地装上 engine。** 代价是一次进程重启，换来不改 engine 的生命周期。运行时恢复时节点上没有实例在跑，重启没有可打断的东西。
- **不对实例期望状态报失败。**
  - 报 `failed` 会释放该实例对卡的占用（`InstanceClaimsCards`），并让 controller 去替换一个可能还在服务的实例。API 只要在 agent 重启时短暂不通，节点上的全部实例就会被判失败。
  - 代价是一个剩余窗口：运行时刚失去、第一次状态上报之前排上的实例。它停在 pending，不会失败，也不会被换到别处。它看得到的原因有两处：节点上的停止调度原因，和部署详情里该实例的 `INSTANCE_NODE_RUNTIME_*` 提示。运行时恢复、agent 重启之后，它照常启动。
  - 另一种做法是对每个期望状态都报 `failed`：pending 的新实例能马上得到失败原因，代价是上面说的误判。
- **复用 `runtime_gpu_blocked`。** 节点的停止调度原因显示为「运行时无法运行实例」，具体原因看码。名字不完全贴切，换来的是不新增持久化事实，老 server 也能停止调度。

## 后果

- kube 节点的 API 恢复后，agent 在一分钟内重启并装上运行时，不需要人工。
- 没有运行时的节点被平台停止调度，评估、部署等待、节点上的实例与删除都看得到原因。
- 自动探测一个运行时也没找到的节点仍然静默。要不要也让它停止调度，需要另做决定：有的节点是故意不装运行时的，比如只做监控的节点。
