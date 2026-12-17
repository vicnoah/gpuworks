# ADR 0116: 已挂载存储的挂载选项过期由节点上报事实、server 推出检查结果，重新挂载只由管理员逐节点触发

日期：2026-12-03 · 状态：提议中（GWKS-695；产品负责人 2026-12-03 选定方案 B：上报过期 + server 计算能否重新挂载 + 手动一次性重新挂载，不自动重挂）；2026-12-10 补充（决策 5：节点间模型复制遇到重新挂载只重试一次，GWKS-1048），随修复实施

## 背景

agent 对账 NFS 存储时，挂载点上已有同一导出的挂载就直接沿用（`reconcileNFS`），不比较挂载选项。管理员改了存储的 `mount_options` 之后，新选项只在没挂过的节点上生效；已挂着的节点一直用旧选项，页面却照旧显示「可用」，看不出新选项没有生效（GWKS-514 排查中发现）。

自动卸载后重挂会切断正在读模型的实例，产品负责人不接受。所以这里要解决三件事：

- 让管理员看到哪些节点的挂载选项已经过期；
- 由 server 判断每个节点能不能重新挂载；
- 管理员确认后，在这些节点上做一次重新挂载。

## 决策

1. **节点上报它挂载时用的选项，这是观测到的事实。**
   - 补默认值的规则只有一份：`effectiveOptions`（今天是 `storagemount` 的私有函数，补 `rw` 与 `noatime`）移到 `internal/storagerules`，成为 `EffectiveMountOptions`。agent 挂载、server 比较都调用它，不各写一份。
   - agent 在自己的挂载记录（`storagemount` 的状态文件 `mountRecord`，同一路径一条）里记下挂载时传给 `mount -o` 的选项，即 `EffectiveMountOptions` 的结果。
   - 心跳的 `proto.StorageStatus` 增加 `mount_options`，取值就是这条记录。agent 沿用的不是自己挂的挂载（运维手工挂的、旧版 agent 挂的）时，这个字段为空。
   - 比较的是 agent 自己传的选项，不是内核报告的选项：内核会补默认值、改写别名，拿它来比较会把没改过的存储误报成过期。
2. **server 只持久化这个事实，「过期」由它推出。**
   - `storage_node_states` 增加带类型的列 `mount_options`。
     - 列注释写明来源：节点上报的、agent 挂载时传给 `mount -o` 的选项。
     - 长度由同一个常量推出：`storagerules` 定义 `MaxMountOptionsLen = 255`（与 `storages.mount_options` 的 size 相同），保存存储时校验，超长回现有的选项非法码；`EffectiveMountOptions` 至多再补默认的 `rw,noatime`，所以新列的 size 取 `MaxMountOptionsLen` 加上默认值的长度。
     - 只在上报变化时写入，沿用 `ApplyStorageStatus` 不变不写的规则。
   - 读模型时把存储的 `mount_options` 经 `storagerules.EffectiveMountOptions` 算出期望值，与节点上报值逐字比较，推出检查结果，不另存。两边用同一个函数，所以不会因为默认值而误报：存储选项为空时期望值是 `rw,noatime`，为 `vers=4.1` 时期望值是 `rw,vers=4.1,noatime`，与 agent 实际传的完全相同。实现要有这两种情况判为 `pass` 的测试。
   - 为什么不让 agent 自己比较、上报一个「已过期」：
     - 管理员保存新选项的那一刻，server 已经能推出所有节点都过期了，不必等下一次心跳；
     - 管理员把选项改回去，结论随之消失，不会留下一个过时的「过期」标记。
   - 为什么不放在 server 内存里：集群里节点的连接只落在一个成员上，其他成员算出的读模型会不一致。
   - 这是本 ADR 唯一新增的持久化事实。下面说明为什么它无法由现有数据推出：
     - 现有上报里没有选项：`StorageStatus` 只带状态、路径、容量与可写性，`storage_node_states` 同样没有。存储表里只有期望的选项，没有节点实际挂载时用的选项。
     - server 也没法从别处算出来：节点的 mountinfo 不上报；就算上报，那也是内核的选项，第 1 条已经说明它不能拿来比较。
     - 只存一个指纹（agent 上报所用选项的哈希，server 与期望选项的哈希比较）同样要加一列，省不了持久化；还会丢掉 `mounted` 参数，管理员看不到节点实际挂着什么；两端的规范化又必须逐字节一致才不会误报，这条约束看不见、也难测。选项串有长度上限（见上），存原文的代价与存指纹相当。
     - 只存「已过期」这个结论的问题见下面的取舍。
   - **存量行**：加列后存量行为空，检查结果是 `skip` + `STORAGE_MOUNT_OPTIONS_UNKNOWN`。
     - 升级后的 agent 对它自己新挂的存储会记录选项，下一次心跳就能比较。
     - 升级前已经挂着的存储，agent 的挂载记录里没有选项，只能沿用，所以一直是 `skip`，直到这个节点重新挂载一次（手动重新挂载、卡死后的强制重挂，或节点重启后重新挂载）。
     - 这种 `skip` 允许重新挂载（第 4 条），管理员可以借此把这些节点变成可比较的状态。
3. **检查结果用码加参数（ADR 0067）。** 存储的每个节点行增加一项检查 `mount_options`，状态只用 `proto.Check*` 的五个值：
   - `pass`：上报值与期望值相同；
   - `warn` + `STORAGE_MOUNT_OPTIONS_OUTDATED`，参数为 `{mounted, wanted}`；
   - `skip`，带说明没查的码：
     - `STORAGE_MOUNT_OPTIONS_UNKNOWN`：存储已就绪，但上报为空（不是这个 agent 挂的）或 agent 太旧不上报；
     - `STORAGE_MOUNT_OPTIONS_NOT_MOUNTED`：存储在这个节点上还没就绪，没有挂载可比；
     - `STORAGE_MOUNT_OPTIONS_NODE_OFFLINE`：节点离线，只有它最后一次上报；
   - `na`：这项检查不适用，即存储不是 agent 管理的 NFS 挂载（本地存储、共享目录、选择了「使用已有挂载」的节点）。

   过期不改变节点的存储状态：挂载仍然可用，仍是 `ready`，调度照常。
4. **能否重新挂载由 server 逐节点计算并随 DTO 下发**：`can_remount` 布尔值，不能时带 `remount_blocked` 码。前端只负责显示和发请求，不判断。只有下面几条都满足时才为 true：
   - 检查结果是 `warn`，或 `skip` 且码为 `STORAGE_MOUNT_OPTIONS_UNKNOWN`（没挂上的存储由正常对账用新选项挂，不需要重新挂载）；
   - 节点在线，且 agent 声明了能力 `proto.CapStorageRemount`（`storage.remount`）。server 经 `Deps.NodeCaps` 判断，与卡检查的 `canRecheck` 相同；
   - 这个节点上没有读取该存储的未结束实例。

   查询与规模：
   - 复用 `store` 的 `liveReads`（实例处于未结束状态、经 `instance_model_files` 关联到 `model_files`），条件为 `model_files.storage_id = ?`，按 `instances.node_id` 分组，一个存储的读模型只查一次，不逐节点查；
   - 共享存储的文件在 `model_files` 里只有一行，`node_id = 0`（ADR 0034），所以查询加上 `model_files.node_id = 0`，用上部分索引 `idx_mf_shared_path(storage_id, path)`。`idx_mf` 以 `model_id` 开头，用不上；
   - `nfs_cache` 的节点缓存行（`node_id ≠ 0`）是本地副本，不经过这个挂载，不算；
   - 实现时贴改动前后的 `EXPLAIN QUERY PLAN`。仍然全表扫描时，加索引另行决定，不在这里预设；
   - 列表页不算这一项，只在存储详情的节点页算。

   server 只看实例，是为了决定按钮能不能点；下载、复制、接收与发送由 agent 在第 5 条第 2 步判断。

   不能时的码：
   - `STORAGE_REMOUNT_NOT_NEEDED`：检查结果是 `pass`、`na`，或 `skip` 且码为 `STORAGE_MOUNT_OPTIONS_NOT_MOUNTED`；
   - `STORAGE_REMOUNT_NODE_OFFLINE`；
   - `STORAGE_REMOUNT_AGENT_TOO_OLD`；
   - `STORAGE_REMOUNT_IN_USE`，参数带实例数。
5. **一次性重新挂载。**
   - 新接口 `POST /api/v1/storages/{id}/remount`，需要管理员权限：
     - 请求体为 `{node_uuids: [...]}`，按 ADR 0114 严格解码。列表为空、有重复项或超过 256 个时，回 400 `FIELD_INVALID`，参数沿用现有的 `{field, detail}`：`field` 为 `node_uuids`，`detail` 说明是空、重复还是超过 256 项；
     - 存储不存在回 404 `NOT_FOUND`。列表里的节点逐个给结果：不存在的节点为 `NOT_FOUND`；这个存储不适用的节点为 `STORAGE_REMOUNT_NOT_APPLICABLE`（`internal/server/messages`），不发 RPC；
     - 路由加入全量路由清单（route inventory）；
     - RPC 经现有的 `CallNode` 发出，集群里由持有该节点连接的成员转发，与 `storage.probe` 走同一条路径。
   - server 用库里的最新数据（不用读模型快照）对每个节点重算第 4 条，只给仍然可以的节点发 RPC `storage.remount {storage_id}`。
   - 返回每个节点的结果：码加参数，成功为 `remounted`。
   - **agent 侧的闸门。** 现有的使用者都向 agent 的 `storageRuntime` 登记，不经过 `storagemount` 的调用键：实例经 `engine.StorageUsers`，下载经 `dlMu`，接收经 `modelSyncs`，发送经 `pathUses`。所以闸门放在 `storageRuntime` 里，按挂载点各一个，由它自带锁（ADR 0066），不往 `NodeRuntime` 加字段。
     - 每个使用者在登记之前先过闸门：实例创建在绑定模型目录之前，下载、存储复制、节点间接收与发送在开始之前。过闸门时拿共享位，登记完成后放开。
     - 使用者先过闸门，再拿自己的登记锁（`dlMu`、`syncMu`、引擎的锁），持有这些锁时不在闸门前等待。第 2 步在独占位之下调用 `inUse`，要拿这些锁；反过来做的话，一个拿着 `dlMu` 等闸门的下载会让重新挂载卡满等待上限，然后无故失败。
     - 引擎的接口是一个注入的函数 `EnterStorage(path) (release, error)`，只在创建新容器之前调用（包括替换已有实例的新容器）。已经存在的容器已由 `StorageUsers` 计入在用，不再过闸门。
     - 重新挂载拿独占位，一直持有到挂载完成。
     - 闸门关着时，新使用者最多等重新挂载的时限：闸门关上之后的第 2 至 5 步各受一个挂载超时限制（试挂的挂载与卸载、卸载原挂载、新挂载），共四个挂载超时（agent 传 20 秒时为 80 秒），由同一个 `MountTimeout` 推出。等不到就在入口处失败，码为 `STORAGE_REMOUNTING`（`internal/proto`），可重试：
       - 实例创建把它作为 `RuntimeFailure` 的码，由部署对账重试；
       - 下载、复制、接收把它作为传输错误码，由各自的重试处理。（2026-12-04 修订：下载与存储复制不在闸门前等待，见决策 7 的 `STORAGE_REMOUNTING` 一行。）
       - 节点间模型复制的重试（2026-12-10 补充，GWKS-1048）：源节点的发送或目标节点的接收在闸门前等不到、以 `STORAGE_REMOUNTING` 拒绝时，这一行保持 `syncing`、码记 `STORAGE_REMOUNTING`，在中继忙的同一个重试循环里从原源再试一次；紧接着的下一次尝试又被重新挂载拒绝，就结束这一行（`download_required`）：源节点拒绝记 `PEER_SOURCE_UNAVAILABLE`，目标节点拒绝记 `PEER_TARGET_STORAGE_UNAVAILABLE`，原因参数 `reason=remounting`。每次尝试在闸门前已经等过重新挂载的时限，所以总时长有界，不另设可配置项。「连续」是这个循环里的计数，一次以别的方式结束的尝试（例如中继忙）会让它重新开始。只有模型复制会遇到这种拒绝：节点间镜像复制读写的是运行时的本地存储，不过存储闸门。
   - **与对账、卡死恢复串行。** 重新挂载是 `storagemount.Manager` 的方法 `Remount`，与 `Reconcile` 一样持有 `recMu`，再持有 `forceMu`（与对账中卡死恢复的加锁顺序相同：先 `recMu` 后 `forceMu`）。卡死恢复只在 `Reconcile` 里运行，所以这两把锁足以保证：在卸载与重新挂载之间，30 秒一次的对账不会自己把共享挂上，从而叠加第二层挂载或把存储判为失败。
     - 代价：重新挂载期间，这个节点上所有存储的对账都要等它完成，最多等重新挂载的时限（见下）。重新挂载是管理员手动的低频动作，可以接受。
     - 不采用每挂载点一把锁：对账在各存储间并发进行，要把锁穿过 `reconcileOne`、卡死恢复和卸载不再列出的挂载这几条路径，改动面大，收益只是不阻塞其他存储的对账。
     - `Remount` 先拿这两把锁，再关闸门，所以等锁的时间不算进使用者的等待。拿锁超过一个挂载超时，就回 `STORAGE_REMOUNT_BUSY`（`internal/proto`），闸门不关，挂载不动。`recMu` 与 `forceMu` 今天是普通的 `sync.Mutex`，不能带超时，所以要换成能带超时的锁（例如容量为 1 的 channel），`Reconcile` 与卡死恢复也改用它。卡死恢复正在进行时（它持有 `forceMu`，最长可达几个挂载超时），回 `STORAGE_REMOUNT_BUSY` 是预期结果，管理员稍后重试即可。
     - 闸门由 `storageRuntime` 经注入的函数提供：`Remount(ctx, spec, hold)`，其中 `hold(path) (release, error)` 关闸门并重查在用，在用时返回错误。`storagemount` 不依赖 `app`。
   - agent 收到 RPC 后按下面的顺序执行，每一步失败都停在原挂载可用的状态：
     1. 拿 `recMu`、`forceMu`，再拿这个挂载点的闸门独占位。之前已经登记的使用者都已计入第 2 步，之后的使用者都在等待；
     2. 重查「在用」（`storageRuntime.inUse`：实例、下载、复制、接收、发送；agent 的判断是权威）。在用就拒绝，回 `STORAGE_REMOUNT_IN_USE`，不动挂载。引擎还说不清本节点有哪些实例时（`StorageUsers` 未就绪），按在用处理，同样拒绝；
     3. 用新选项在临时目录试挂（复用 `Probe`）；试挂失败就拒绝，回试挂的原因码，不动原挂载；
     4. 卸载原挂载；卸载失败（busy 等）就回 `STORAGE_REMOUNT_UMOUNT_FAILED`，原挂载仍在；
     5. 用新选项挂载。这一步失败时，存储在这个节点上变为 `failed`（带挂载失败的原因），之后由正常对账每 30 秒用新选项重试。不回退旧选项：配置就是期望状态，回退只会把过期藏起来；第 3 步的试挂已经挡掉了绝大多数这种情况；
     6. 更新挂载记录，放开闸门，立刻上报一次状态。
   - **与新部署的竞争。** server 判断可以之后、agent 执行之前，有新实例被调度到这个节点：
     - 在第 1 步之前登记的实例，会让第 2 步判定为在用而拒绝；
     - 在第 1 步之后到达的，在闸门前等待重新挂载完成，然后照常启动，挂载点上已经是新挂载；
     - 等待超过重新挂载时限的，以 `STORAGE_REMOUNTING` 失败，由部署对账重试。
   - 调度不因「过期」避开节点（决策 3），也不因重新挂载进行中而避开节点：这个时间窗只有一次挂载的时长，由闸门的等待吸收。
6. **不自动重新挂载**：对账遇到过期只上报，不卸载。卡死挂载的强制重挂（`stuck.go`）不受影响。它重挂时用的是当前配置的选项，所以顺带消除过期。它在 `Reconcile` 里运行，持有 `recMu` 与 `forceMu`，与手动重新挂载互斥（决策 5）。实现要有一个测试：用假的 mount 命令在卸载与挂载之间插入一次并发的 `Reconcile`，断言最终只有一次挂载。
7. **码与产地。** 同一改动补齐 en/zh 文案。

   | 码 | 产地 | 用途 |
   |---|---|---|
   | `STORAGE_MOUNT_OPTIONS_OUTDATED`、`STORAGE_MOUNT_OPTIONS_UNKNOWN`、`STORAGE_MOUNT_OPTIONS_NOT_MOUNTED`、`STORAGE_MOUNT_OPTIONS_NODE_OFFLINE` | `internal/server/messages` | 检查 `mount_options` 的结果，由 server 推出 |
   | `STORAGE_REMOUNT_NOT_NEEDED`、`STORAGE_REMOUNT_NODE_OFFLINE`、`STORAGE_REMOUNT_AGENT_TOO_OLD` | `internal/server/messages` | `can_remount` 为 false 的原因 |
   | `STORAGE_REMOUNT_NOT_APPLICABLE` | `internal/server/messages` | 重新挂载请求里这个存储不适用的节点 |
   | `STORAGE_REMOUNT_IN_USE` | `internal/proto` | server 的 `can_remount` 与 agent 的拒绝共用 |
   | `STORAGE_REMOUNT_UMOUNT_FAILED`、`STORAGE_REMOUNT_BUSY`、`STORAGE_REMOUNTING` | `internal/proto` | agent 产生 |
   | `CapStorageRemount = "storage.remount"`、`RPCStorageRemount` | `internal/proto` | 能力与 RPC 名 |
   | `STORAGE_REMOUNT_PROBE_FAILED`、`STORAGE_REMOUNT_MOUNT_FAILED` | `internal/proto` | agent 产生（2026-12-04 补充）：第 5 条第 3 步试挂失败、第 5 步新挂载失败。参数 `{reason, detail}`，`reason` 是存储的原因码（如 `unreachable`、`permission_denied`），按现有的存储原因文案显示 |
   | `STORAGE_REMOUNTING` 用于下载与存储复制 | `internal/proto` | 2026-12-04 补充：下载与存储复制在闸门关着时不等待，任务停进等存储的队列，以 `pending` 上报并带传输错误码 `STORAGE_REMOUNTING`，重新挂载结束后由它请求的存储检查重试（失败的重新挂载则在原挂载上继续）。原因：这两种使用者在 `OnStateSync`/`OnStateUpdate` 里同步登记，状态同步是同步执行的，在闸门前等最多四个挂载超时会让这个节点的其他状态更新都停住。实例创建与节点间接收、发送仍按第 5 条等待 |

## 取舍

- **持久化上报值，还是持久化结论**：持久化结论少一列比较逻辑，但保存配置后要等下一次心跳才更新，改回去时也会留下过时的结论。上报值是事实，结论随配置立即变化，代价是多一列。
- **比较 agent 传的选项，还是内核报告的选项**：内核报告的选项含义更完整，但默认值随内核版本变化，无法可靠比较。只比较 agent 自己传的选项，对不是 agent 挂的挂载就给不出结论（`skip`），这类节点仍然可以重新挂载。
- **server 的 `can_remount` 与 agent 的在用判断**：server 只看实例；agent 还看下载、复制、接收与发送，并且是在闸门的独占位之下做判断。server 的判断用来决定按钮能不能点，agent 的判断用来保证安全。两者不一致时以 agent 为准，并在结果里给出码。

## 后果

- 存储详情的节点页对挂载选项过期的节点显示提示与「重新挂载」，按钮是否可用由 server 计算。
- 文档：[存储](../how-to/storages.md)说明修改挂载选项只对新挂载生效，已挂载的节点需要重新挂载；[API 参考](../reference/api.md)增加 remount 接口与节点行的检查字段。
- 迁移：`storage_node_states.mount_options` 加列，迁移测试覆盖幂等与回滚。存量行为空，读出来是 `skip`。
- 旧 agent 不上报 `mount_options`，也不声明 `storage.remount`：检查结果为 `skip`，不能重新挂载，原因是 `STORAGE_REMOUNT_AGENT_TOO_OLD`。
