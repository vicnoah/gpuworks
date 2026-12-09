# ADR 0112: server 的 systemd 单元改用 `KillMode=mixed`，子进程由 server 自己按顺序停

日期：2026-12-03 · 状态：提议中。产品负责人 2026-12-03 同意改用 `KillMode=mixed`，并要求存量安装由升级自动处理，操作者不需要手工步骤（决策 6）。决策 4 的停止时限（业务代际 10 s）由产品负责人 2026-12-03 确认。决策 9 是 2026-12-04 的补充（GWKS-710：没有多数派时成员的停止），2026-12-05 再补充等 leader 的终点（GWKS-776），提议中：它改变了决策 4 由产品负责人确认过的结果（无多数派的停止由 `failed` 变为 `inactive`，最后不到一分钟的用量增量可能丢失），合入前需产品负责人确认。本 ADR 改变 `selfinstall/unit.go` 注释与[安装布局](../reference/install-layout.md#systemd-单元)中「`KillMode` 保持默认」的规定。

## 背景

soak 第 4 轮（构建 85191693f，代码仍在 master 上）的日志里，控制面集群成员每次正常停止都以失败结束：`systemctl stop`、`systemctl restart`，以及 `cluster upgrade` 逐台替换成员时的停止。一次停止的日志在约 65 ms 内依次是：

1. `Stopping gpuworks control plane...`
2. `msg="shutting down"`
3. 数据库角色记录 FOLLOWER → UNAVAILABLE
4. `dqlite helper exited unexpectedly: <nil>`
5. `Main process exited, code=exited, status=1/FAILURE`

**机制**

- server 的单元没有写 `KillMode`，用的是默认值 control-group。这是有意的：`selfinstall/unit.go:33-35` 的注释说「server 不拥有容器，子进程应随它一起退出」，`unit_test.go:40-44` 断言单元里没有 `KillMode` 这一行。
- 停止时，systemd 把 SIGTERM 同时发给单元 cgroup 里的每个进程，其中包括 server 和它的数据库辅助程序 `gpuworks-dqlite`。
- 辅助程序收到 SIGTERM 或 SIGINT 就干净退出（企业仓库 4060602 的 `dqlite/cmd/gpuworks-dqlite/main.go:502-504`，`stopSignals`）。
- server 的收尸协程（`cluster/database_supervisor_linux.go:110-124`）只在 `stopping` 已置位时，才把辅助程序的退出当作预期。置位在 `helperProcess.stop`（`:332-351`）里，而这是 server 关闭的最后一步：
  - 集群成员：`App.Close` → `release` → `afterClose` → `ClusterRaftSession.Close` → `Database.Close` → `stop`（`app/lifetime.go:107-146`、`app/member_runtime_dqlite.go:200-205`、`app/cluster_join_raft_linux.go:61-88`、`cluster/database.go:120-132`、`database_process_linux.go:125-127`）。
  - 单成员副本库：经 `release` → `store.Close`（`lifetime.go:139-140`），不撤出。辅助程序由 `store/runtime_dqlite.go:119,124` 启动。
- 所以辅助程序先退出时，`helperDied`（`:59-67`）判定它意外死亡，在停止开始后约 50 ms 执行 `os.Exit(1)`。

**后果**

- 优雅关闭被跳过：请求不排空，成员不撤出（`withdrawMember`，`member_runtime_dqlite.go:207-232`）。每次停止和每次升级换台都是这样。
- 单元停在 `failed`，触发告警。`Restart=always` 不会拉起一次显式停止的单元。

**这个设计一直假定由 server 自己停辅助程序。**

- `helperStopWait` 的注释（`database_supervisor_linux.go:39-49`）把单元的 30 s 分成两段：辅助程序之前的步骤 15 s，辅助程序关闭 raft 目录 15 s。只有在没有别人先给辅助程序发信号时，这个分法才成立。
- 进程级测试只给 server 一个进程发信号（例如 `test/l2/selfinstall_process_test.go:569`），这正是 mixed 的语义。所以 control-group 下辅助程序先被 systemd 终止的情形，测试从未覆盖。

**受影响的安装**：单元下跑着辅助程序的安装。

- 集群成员。单元由企业仓库 `server/clustercli/cluster_install_node_wait.go:152` 调用同一个 `selfinstall.RenderUnit` 写出。
- 单成员副本库的单机（[ADR 0093](0093-install-steps-with-the-service-stopped.md)）。还没有发行版本让单机默认使用副本库，见 ADR 0093「后果」与 [ADR 0108](0108-upgrade-snapshots-hold-the-replica.md)（`0108:119`）。今天的单成员副本库只来自有人显式用带集群运行时的构建执行 `install` 的安装，即测试与 soak 主机。
- 普通 SQLite 单机没有辅助程序，没有这个症状。

**单元何时被重写。** `unit.go:40-43` 的注释说 `upgrade` 只在迁到 `server.yaml` 时重写单元，这已经过时。

- 核心安装钩子（主机身份，`cli/plugin_host_setup.go:250`）始终注册。
- 所以命令行 `upgrade` 每次都在停服之前重新执行安装钩子，并用 `RenderUnit` 重写单元，再 `daemon-reload`（`selfinstall/upgrade.go:266-275`、`hooks.go:99-110`、`service.go:43-46`）。
- 执行这一步的是运行 `upgrade` 的那个二进制（`hooks.go:23-28`），也就是已安装的旧版本。
- 控制台升级以服务账户运行，不重写单元。

## 决策

1. **`RenderUnit` 写 `KillMode=mixed`。**
   - 位置：`unit.go:62-67` 中 `TimeoutStopSec=30` 之后、`Delegate=yes` 之前。
   - 语义（systemd.kill(5)）：
     - `systemctl stop` 只给主进程（server）发 SIGTERM。
     - 主进程退出后，或 `TimeoutStopSec` 到期时，systemd 给单元 cgroup 里剩下的进程发 SIGKILL，范围包括 `Delegate=yes` 交给 server 的整棵子树。
   - 「子进程随 server 一起走」仍然成立，只是改由 server 先按自己的顺序停它们，systemd 只清理剩下的进程。
   - 改写 `unit.go:33-43` 的注释，写明这条规则与单元的重写时机。
   - systemd 209 起支持 `KillMode=mixed`，受支持的发行版都满足。

2. **子进程的停止顺序由 server 负责。** 下表列出 serve 进程的子进程，行号见 master 9a1f95b95。

   | 子进程 | 在哪里 | server 关闭时怎么停（今天的代码） | 今天（control-group） | 改后（mixed） | 要不要紧 |
   |---|---|---|---|---|---|
   | 数据库辅助程序 `gpuworks-dqlite`（集群成员、单成员副本库；`linux && dqlite`） | server 所在的 cgroup；`Pdeathsig=SIGKILL`（`database_supervisor_linux.go:184-185`） | 关闭的最后一步 `stop(15 s)`：先置 `stopping`，再 SIGINT，等 15 s，超时 SIGKILL（`:332-351`） | t=0 就收到 systemd 的 SIGTERM，几毫秒内退出，server 随即 `exit 1` | systemd 不再给它发信号，它在排空、撤出之后由 server 停下。server 没走到这一步就退出时（决策 4 的路径 B、C，或卡到 30 s），被 `Pdeathsig` 或 systemd SIGKILL | **这就是本 ADR 要修的问题**。被 SIGKILL 等于 `kill -9` 辅助程序：raft 日志在磁盘上是一致的，[ADR 0109](0109-member-serving-state.md) 的 L2 已覆盖它的恢复 |
   | 插件（[ADR 0071](0071-installable-extensions.md)），以及插件自己起的进程 | `Delegate=yes` 下每个插件一个子 cgroup（`app/plugins.go:126-143`）；`Setpgid` 加 `Pdeathsig=SIGKILL`（`pluginhost/spawn_linux.go:12`） | 插件桥 `Run` 返回前执行 `stopAll`，在 `Close` 之前（`pluginbridge/bridge.go:286-315`）。所有插件并行停，每个依次：`POST /shutdown` → 10 s → 对进程组发 SIGTERM → 5 s → SIGKILL（`pluginhost/run.go:314-334`），每个最多等 20 s（`pluginbridge/packages.go:23`）。插件退出后，server 删它的 cgroup，用 `cgroup.kill` 结束跑出进程组的进程（`pluginexec/cgroup.go:66-90`） | t=0 时 systemd 的 SIGTERM 与 server 的 `/shutdown` 同时到，插件可能来不及收到 `/shutdown` 就退出 | 只走 server 的有序停止 | 有序停止更符合插件的生命周期约定。插件有自己的 cgroup 时，跑出的进程本来就由 `cgroup.kill` 清掉；systemd 最后的 SIGKILL 主要在 cgroup 没有委派时起作用（旧单元，`unit.go:38-43`）。成员上停得慢的插件见决策 4 |
   | 体验环境 `gpuworks experience`，以及它起的模拟节点 agent | 控制台开启后由 server 启动（`experiencelaunch/launcher.go:153-187`），在单元 cgroup 里；每 2 s 检查一次父进程（`cli/experience.go:40-43`、`parentwatch/parentwatch.go:14`） | `Close` 不停它；只有关闭开关或重置时才停（`launcher.go:88,108,229-245`） | t=0 收到 SIGTERM，优雅退出 | server 退出后连同模拟 agent 一起被 SIGKILL | 不要紧：数据目录是演示用、可丢弃的，SQLite 能承受被杀，模拟运行时不起容器，端口由内核释放 |
   | 按请求执行的短命令（如 `provider/zstack/cloud/endpoint_diagnostics.go:92` 的 `ping`） | 单元 cgroup | 随请求的 context 结束 | 正在跑时收到 SIGTERM | 正在跑时，server 退出后被 SIGKILL | 不要紧 |

   **server 自己退出时也有变化。** 这里指不是由 `systemctl stop` 引起的退出：
   - 控制台重启（`app/listener.go:210-219`，经 `app.go:276` 交给 API）；
   - 控制台升级（`selfinstall/inservice.go:20-24`）；
   - `helperDied` 的 `exit 1`。

   主进程一退出：
   - control-group：systemd 先给剩下的进程发 SIGTERM，最多等 `TimeoutStopSec`；
   - mixed：systemd 立即发 SIGKILL。

   前两种情况下，server 退出前已经自己停掉了辅助程序和插件，只剩体验环境。`helperDied` 时辅助程序已经不在，插件由 `Pdeathsig` 结束。所以实际受影响的只有体验环境，同上表。

   **不是 serve 的子进程、不受影响的：**
   - 公网入口的连接器：它自己的单元，或由命令行 `expose up` 以 `Setsid` 启动的守护进程（`expose/daemon.go:96-103`；[ADR 0045](0045-expose-connector-service.md)）；
   - 独立运行模式的 `serve --supervise`（`selfinstall/detach_unix.go:31`），没有 systemd；
   - agent 自己的单元，仍是 `KillMode=process`（`installscript/script.go:374`）。

3. **今后 server 启动的长期子进程，要么在 server 自己的关闭路径里停掉，要么能承受 SIGKILL。** 体验环境属于后者，所以本 ADR 不给 `Close` 加停止它的步骤。

4. **停止时限与以非零退出的路径。** `TimeoutStopSec` 保持 30 s，launchd 的 `ExitTimeout` 同样不变。

   **集群成员一次停止的步骤与时限：**
   - 成员的 `Run`（`runClosedJoinedWithMaterialInterval`，`app/joined_material_lifecycle.go:15`）收到取消后，外层 HTTP `Shutdown` 等 5 s（`:81`）。
   - 与此同时，资格生命周期（`runJoinedMaterialLifecycle`）依次执行它的延迟关闭，每项 5 s：
     - 业务代际（`:165`）
     - 资格确认（`:143`）
     - 预备与初始接入监听（`:131`、`:110`）
   - 然后是 `Close`：
     - `withdrawMember` 对业务代际、资格请求、资格确认各再等 5 s（`member_runtime_dqlite.go:211,218,229`）；
     - `ClusterRaftSession.Close` 关资格服务 5 s（`cluster_join_raft_linux.go:66-67`）；
     - 最后停辅助程序 15 s。
   - 这些上限串行相加超过 30 s。每一步做完就返回，空闲的成员在一秒内就能走完辅助程序之前的步骤。

   **单成员副本库：** HTTP 5 s，插件最多 20 s，计费 2 s，指标 2 s（`shutdown.go:15,61,77`），然后 `store.Close` 停辅助程序 15 s。插件真用满时间时，上限相加是 44 s，超过 30 s，见下文「单成员副本库同样接受」。

   **普通 SQLite 单机：** 5 + 20 + 2 + 2 = 29 s，在 30 s 以内。

   **成员以非零退出的路径。** 本 ADR 保留这些非零退出：它们如实说明这次停止没能在时限内完成。
   - **A. `Run` 的延迟关闭超时。** `:113`、`:134`、`:146`、`:168` 把错误并进 `resultErr`，经 `:75` 由 `Run` 返回。即使随后的 `Close` 成功，serve 也以非零退出（`cli/main.go:331`、`cli/serve_cleanup.go:10-15`）。这时辅助程序仍由 server 停下。
   - **B. `withdrawMember` 超时。** `Close` 返回错误、不释放（`lifetime.go:64-68`）。辅助程序不经 `stop`，随 server 退出被 SIGKILL。
   - **C. 资格服务关闭超时。** `ClusterRaftSession.Close` 在停数据库之前返回错误（`cluster_join_raft_linux.go:66-73`），结果同 B。
   - **D. 辅助程序 15 s 内没响应 SIGINT。** 被 SIGKILL，`stop` 报错。
   - **E. 到 30 s。** systemd SIGKILL 所有进程，结果是 `timeout`。

   **决定业务代际的时限。**
   - **问题。** 今天业务代际在 `:165` 只有 5 s，而且与外层 HTTP `Shutdown` 的 5 s 同时开始计时。停服那一刻还有推理流的成员，流要到外层 HTTP 在 5 s 时强制关闭连接后才结束。所以第一次等待大概率先到期，成员走路径 A，以 `failed` 结束：辅助程序虽然在 `withdrawMember` 的第二个 5 s 里被正常停下，单元仍是 `failed`。
   - **改法。** 把 `:165` 的时限改为「外层 HTTP 关闭的 5 s 加 `enrollmentShutdownTimeout`」，即 10 s。这样有进行中请求的成员，在请求被切断后仍有 5 s 停完业务代际，此后的步骤与辅助程序的 15 s 也在 30 s 以内，但这只在其余各步做完就立即返回时成立。按上限相加是 10 + 5 + 5 + 5 + 5 + 15 = 45 s：业务代际、资格确认、两个接入监听、资格服务、辅助程序。
   - **不覆盖插件停止约定的全部余量。** 约定允许插件在 `/shutdown` 后用满 10 s、再加 5 s 的 SIGTERM（每个最多等 20 s）。覆盖它需要辅助程序之前有 20 s 以上、`TimeoutStopSec` 至少 40 s，还会连带安装程序的等待、无单元升级的 20 s 与 launchd。
   - **接受的结果。** 成员上真用满停止余量的插件，或不理会取消的请求，会使这次停止以 `failed` 结束，按路径 A 或 B。按约定，插件收到 `/shutdown` 就应退出，这个余量是上限，不是常态。
   - **单成员副本库同样接受。** 副本库会成为单机的默认，所以这里同样作出决定：插件真用满停止余量时，上限相加是 5 + 20 + 2 + 2 + 15 = 44 s，超过 30 s。这次停止在 30 s 时由 systemd SIGKILL 结束，结果是 `timeout`，辅助程序被杀（路径 E）。本 ADR 接受这个结果，理由与成员相同。
   - **后续。** 实测停止时长是「验证」的一项。soak 中正常负载下的停止若多数仍以 `failed` 结束，再另开 ADR 一并调整这些时限。

5. **辅助程序被 server 停下时记一条日志。** 今天只有它意外死亡时有记录（`database_supervisor_linux.go:61`）。`stop` 返回前记一条 Info 级的 `database node stopped`，是 `database node started`（`database_process_linux.go:78`）的对应。记录带耗时，以及辅助程序是响应中断退出的还是被杀的。验证用它确认关闭走到了最后一步。

6. **存量安装由升级自动处理。** 按产品负责人 2026-12-03 的要求，不需要任何手工步骤。

   - **集群成员：企业仓库 `cluster upgrade` 在每台停服之前写 drop-in。**
     - 文件是 `/etc/systemd/system/<成员单元>.d/kill-mode.conf`，内容 `[Service]\nKillMode=mixed\n`。内容由开源仓库 `selfinstall` 的一个导出常量给出，企业仓库照写。
     - 与主机身份 drop-in 同一步写，紧挨在它之后（`cluster_host_identity.go:83-113`，在 `cluster_upgrade_node_swap.go:97-101` 被调用）。写完执行 `daemon-reload`，早于 `:150` 的停止。
     - 成员侧的动作由新版本的 server 以 `cluster-upgrade-node` 执行（`cluster_upgrade_node.go:28-31`），所以**引入这一步的那次升级，换台时的停止就已经是 mixed**，没有空档。旧 server 不需要改动：只收到 SIGTERM 时，它本来就先排空、再撤出、最后停辅助程序。
     - 单元里已有 `KillMode=mixed` 时照写，这样无条件、幂等。回滚时保留，与主机身份 drop-in 一样。
     - 有一种成员会提前返回、不写这个 drop-in：已经装着暂存的这一对程序、并且在运行（`cluster_upgrade_node_swap.go:88-93`）。这无害：它要么是同一次升级里此前换过台的（那次换台已在停服前写过 drop-in），要么是用新版本 `cluster install` 装的，单元里已经是 mixed。
     - 企业仓库要把 `OSS_REF` 提到含 `RenderUnit` 改动与该常量的开源提交，`cluster install` 新装的成员由此直接得到 mixed。
   - **没有单元的成员（`--no-service`）：`clusterUpgradeStop` 改为先停 server、再停其他进程。**
     - 问题：`clusterUpgradeStop` 今天对安装目录里的每个程序同时发 SIGTERM，其中包括 `gpuworks-dqlite`（企业仓库 4060602 的 `cluster_upgrade_node.go:453-470`，`clusterUpgradeProcesses(dir, false)`），这是同一个竞争。
     - 改为：先只给 server 发 SIGTERM（`clusterUpgradeProcesses(dir, true)`），等它退出，最多 20 s。辅助程序这时由 server 停下，或随 server 退出被 `Pdeathsig` 结束。之后对仍在的进程按今天的顺序发 SIGTERM、再 SIGKILL。
     - 这就是 mixed 给出的顺序。
   - **单机（命令行 `install` 与 `upgrade`）：靠单元里的这一行。**
     - `install` 用 `RenderUnit` 写单元；`upgrade` 在停服之前用运行 `upgrade` 的那个二进制的 `RenderUnit` 重写单元（「背景」）。所以由含本改动的版本执行的每一次 `install` 和 `upgrade`，都在停服之前把单元改成 mixed。
     - **剩下的空档**：升到含本改动的版本的第一次 `upgrade`，由旧二进制执行。它写出的单元没有 `KillMode`，那次停服仍按 control-group 进行，单元在下一次命令行 `upgrade`（由新版本执行）时才改成 mixed。只用控制台升级的安装不重写单元，要到下一次命令行 `upgrade` 或 `install`。
     - **这个空档只对单成员副本库要紧**，普通 SQLite 单机没有症状。
     - 单成员副本库只能由新包的 `install` 转换得到（ADR 0093 决策 3），转换时单元就是 mixed。因此本 ADR 提出一条与 ADR 0108（`0108:119`）同类的要求：**第一个让单机默认使用副本库的发行版本必须包含本 ADR。** 这样发行版本里的每个单成员副本库从转换起就是 mixed，没有空档。这条要求也写进了 ADR 0093「后果」与 ADR 0108 的对应条目。
     - 今天已有的单成员副本库只在测试与 soak 主机上，它们的空档在下一次命令行 `upgrade` 时关闭。
   - **不在核心安装钩子里另写 drop-in。** 设计评审建议在核心安装钩子里写一个 KillMode drop-in。钩子确实在 `install` 与 `upgrade` 时以 root 运行，但：
     - 同一个 `upgrade` 已经在停服前用 `RenderUnit` 重写整个单元，单元里的这一行就覆盖了之后的每次升级；
     - 钩子同样是运行 `upgrade` 的那个二进制的（`hooks.go:27-28`），关不上第一次升级的空档；
     - 它额外带来的只有一点：降级到不含本改动的版本后仍保留 mixed。代价是 `KillMode` 写在两处，旧版本的 `uninstall` 也不会删这个文件。

     企业仓库仍要写 drop-in，因为 `cluster upgrade` 不重写成员的单元。

7. **测试规则的改变：不再钉「没有 `KillMode`」，改为钉 `KillMode=mixed`。**
   - `unit_test.go:40-44` 原来钉的是「server 不拥有容器，子进程随它一起死」，手段是禁止出现 `KillMode` 这一行。这条规则本身被本 ADR 改掉，所以换成断言单元里恰好有一行 `KillMode=mixed`，并保留 `Delegate=yes` 的断言。
   - 测试注释写明理由：只给 server 发 SIGTERM，server 先排空、撤出，最后停辅助程序，剩下的进程由 systemd 在 server 退出后以 SIGKILL 清理。
   - 这是规则改变，不是放宽：「子进程不比 server 活得久」仍然成立，测试改为钉它现在的实现。

8. **文档。** 同一改动中同步修改对应的 `docs-en` 页面并更新哈希标记：
   - [安装布局](../reference/install-layout.md#systemd-单元)中的 `KillMode` 条目，以及「`upgrade` 何时重写单元」的说明；
   - [控制面集群的行为与边界](../explanation/control-plane-cluster.md)：成员停止时先排空、撤出，再停辅助程序，单元以 `inactive` 结束；有进行中的工作、并在时限内停不完时，单元以 `failed` 结束；
   - 企业仓库的集群操作文档：`cluster upgrade` 会写这个 drop-in，没有单元的成员按新顺序停止。

9. **停止开始后，等 leader 的调用有一个截止时间；没有多数派时这些调用被放弃，停止照常以 0 结束（2026-12-04 补充，GWKS-710；提议中，待产品负责人确认）。**

   **问题。** 三成员集群里两个成员已经停了，再停第三个（leader）时，单元在 15.5 s 后以 `failed` 结束（`status=1`），辅助程序被 systemd SIGKILL，日志里没有 `database node stopped`。顺序是：
   - 业务代际的停止要等一些数据库调用：插件状态的最后一次提交（`pushstate/tick.go` 的 `shutdown`，自带 10 s）、agent 会话结束时的离线标记（`hub/hub.go` 的 `deregister`，不带 context）、用量的最后一次落库（`opsstats.go` 的 `finalFlush`，自带 30 s），以及停止之前就开始、不带 context 的读取（路由表重建、自动化、PD 校验）。
   - 没有多数派，这些调用不可能完成：数据库客户端在没有 leader 时一直找 leader，直到 context 结束（go-dqlite 的连接重试没有次数上限）；不带 context 的那几条永远不会结束。
   - 于是业务代际的 10 s 时限先到（路径 A），`withdrawMember` 再等 5 s 也到（路径 B），`Close` 不释放，server 以 1 退出，辅助程序没走到 `stop`。

   决策 4 只把「进行中的工作在时限内停不完」算作 `failed`。没有多数派时，这些调用不是没做完的工作，而是做不成的工作，等多久都一样。

   **改法。**
   - **只截等 leader 的那几步。** 没有多数派时调用卡住的地方只有两处，截止时间只施加在这两处（`cluster.StopDeadline`，`transaction_connector_linux.go`）：
     - 原生连接池的 `Connect`，即找 leader；
     - writer 准入的排队（`acquireWriter`），排在前面的写入可能正在找 leader。排队只在已有一次找 leader 被放弃（证明这次停止找不到 leader）之后才截；在那之前，排在前面的写入要么连在 leader 上（例如慢存储上的一次提交，可能长于选举窗口），要么正在一次受截止时间约束的找 leader 里，排队的等待随它结束。排队被截不推断「没有 leader」。

     已经连到 leader 的连接上的语句从不被截：有多数派时，停止中再晚开始的写入也照常提交。没有多数派时，leader 在一个选举超时内让位，已连上的语句收到 leadership lost，客户端把它报成坏连接（go-dqlite `driver.go` 的 `driverError`），database/sql 换连接重试，就落到被截的 `Connect`。每一次等待都有上限，但停止的排空是一条接一条地写，每条写都要重新等一次；所有等待的总和由下面的终点限定。
   - **截止时间与找 leader 的余量。** 成员的停止开始时（`Run` 的 context 结束），先设截止时间（`Store.BoundForStop`，停止开始后 5 s，即 `enrollmentShutdownTimeout`），再停成员的工作（`joined_material_lifecycle.go`），所以停止引起的每次调用开始时截止时间都已在。classification 在停止之后才交出的 store，交出时同样设上。生命周期因自身错误（接入监听停止）退出时也先设截止时间，再执行延迟的停止步骤。一次找 leader，要同时满足两个条件才被放弃：已过截止时间；已经找了一个完整的选举窗口（本进程档位的最长选举计时，`standard` 300 ms，`slow-storage` 1.5 s）。这样跨越一次选举的找 leader（停止中的 leader 交出 leader 身份）仍能找到新 leader。只有找 leader 被放弃，才说明这次停止找不到 leader；之后的找 leader 仍真的问一次，问满本档位的最短选举计时（`standard` 150 ms，`slow-storage` 750 ms）才放弃，排队的等待也按这个时长截；任何一次找 leader 得到回答，就恢复为只按上面两个条件放弃。截止时间已在的调用从停止开始时就受它约束，停止开始之前开始的也一样（每 50 ms 检查一次）。停止开始之前什么都不截。
   - **等 leader 的终点（2026-12-05 补充，GWKS-776）。** 停止开始后 8 s（`memberStopLeaderWaitEnd`，业务代际的 10 s 减去留给排空的 2 s，`memberStopDrainReserve`）是等 leader 的终点：
     - 到终点时还在找 leader 的，不管还剩多少余量或重试，在终点放弃，并记下这次停止找不到 leader；排在它后面的排队随之被截，之后开始的找 leader 与排队立即放弃。
     - 终点之后开始的找 leader，若「找不到 leader」的标记没有设上（停止可能仍有多数派），仍问一次，最多 `min(最短选举计时, 500 ms)`（`cluster.StopEndProbe`）；被放弃就同样设上标记。标记设上之后，终点之后的找 leader 不再问。复制连接池与本地调度池各有自己的截止时间与标记，所以每个池最多一次探问。
     - 排队仍只在有一次找 leader 被放弃之后才截；终点不单独截排队（排在前面的写入可能连在 leader 上）。
     - 终点只截找 leader 与排队，不截已经在连接上的语句：不需要 writer 的读取与事务外写入、标记没设上时没被截的事务，若发到一个已失去多数派但还没让位的 leader，要等到它让位（失去多数派之后约一个 E）；若那个 leader 的主机已经停止响应，要等到连接的存活上限（原为 `PeerLivenessLimit`，`slow-storage@160ms` 下 9.6 s；2026-12-08 起 SQL 连接不随档位放大，约 3–4 s，见 [ADR 0109](0109-member-serving-state.md) 决策 18）。这一点在本补充之前就是这样，不是新引入的。
     - **问题：每次等待有上限，总和没有。** 余量是最长选举计时（两个选举超时 E），重试是最短选举计时（E），都按档位放大；排空里的调用（写入，以及写入之前的复制读取）一条接一条，每条都重新等。没有多数派时，一次找 leader 在 `max(5 s, 开始 + 2E)` 被放弃，之后每条调用再加 E：

       | 档位 | E | 余量 2E | 重试 E | 第一次放弃之后，10 s 之内还容得下几条串行调用 |
       |---|---|---|---|---|
       | `standard` | 150 ms | 300 ms | 150 ms | 约 30 条 |
       | `slow-storage` | 750 ms | 1.5 s | 750 ms | 4 到 6 条 |
       | `slow-storage@160ms` | 2.4 s | 4.8 s | 2.4 s | 0 到 2 条（停止开始前后就在找的，第一次放弃在 T+5 s 到 T+8 s 之间；T+5 s 才开始的到 T+9.8 s 才放弃） |
       | `slow-storage@200ms`（上限） | 3 s | 6 s | 3 s | 0 到 1 条；T+5 s 开始的一次找 leader 到 T+11 s 才放弃 |

       原文「5 s 加一个选举窗口仍在 10 s 之内」与「总等待不随语句条数累加」只对按安装档位的单条等待成立。2026-12-05 在三台 `slow-storage@160ms` 的成员上依次全部停止（用的是含 GWKS-710 的构建），最后停的 leader：agent 状态队列的一次提交在尚未让位的 leader 上等到让位（T+3.1 s，结果未知），插件状态的最后一次提交从那时找 leader，到 T+7.9 s 放弃，用量的最后一次落库 T+8.5 s，调度活动落库之前的复制读取约 T+11 s，业务代际 10 s 时还没排空（路径 A）；`flushRequestSinks` 与 `opsStats.close` 再各做一次同样的落库，`Close` 的 5 s 也用完，server 以 1 退出，辅助程序被 SIGKILL。没有哪个工作者不理会停止，是等待逐条累加。
     - **有终点之后。** 不论档位与调用条数，找 leader 与排队最晚到 T+8 s，再加每个池最多一次 500 ms 的探问，之后再要找 leader 的调用立即失败。已经在连接上的语句不受终点约束（见上）。
     - **2 s 余量留给什么。** 业务工作者与领导任期都结束之后，排空剩下的步骤：停计费（`stopProxyAccounting`，计费的最后一批写进本成员的指标库）、停指标与日志入库（本成员自己的库）、`flushRequestSinks`（用量的落库是复制写入，调度活动落库之前要做复制读取，此时都立即失败；统计与调度活动写本成员的 `stats.db`；请求库 `Sync` 是本地的）、等接入 handler、关闭业务写入与本代际的资源。这些都不等 leader；本机测试里是毫秒级，慢存储主机上的实际用时以 `slow-storage` 主机上的全停验证为准。最坏情况是本机存储停顿让这些本地写入超出 2 s（减去可能的探问）：业务代际的 10 s 时限到期，按决策 4 的路径 A 以 `failed` 结束。这是本机存储停住的如实结果，不是没有多数派造成的。
     - **工作者都跟随停止结束。** 终点只截等 leader 的调用；工作者本身都跟随停止的 context 结束，只有正在做的复制写入让它们停留：节点报告队列的四个循环在两条（心跳队列是两批）之间检查 context，只有在写一条或一批时（复制写入，受终点约束）才不返回；对端传输指标只采内存；领导任期里的插件桥停插件（决策 4 的插件余量，与数据库无关，不变），再提交插件状态（复制写入，受终点约束）。停止开始 2.6 s 时的 stall 报告里还在运行的节点报告队列与领导任期，正分别等在这两次复制写入上。领导任期里有些工作者的读取不带 context（例如 PD 校验的 `ListDeployments`、自动化的 `InstancesWakeWaiting`），任期取消到不了它们：没有多数派时它们等在连接池里，等占着连接的找 leader 让出连接，然后自己去找 leader。停止中这两步都由终点结束：占着连接的找 leader 在终点放弃，标记设上之后它们自己的找 leader 立即放弃，所以任期在终点之后随之结束，业务代际不必放下它们不等。不在停止中、只是失去领导任期时（成员仍在运行），终点不起作用；这些读取经 store 的任期视图随任期结束，在排空期限内返回（[ADR 0109](0109-member-serving-state.md) 决策 2 的 2026-12-07 补充，GWKS-784）。上面的 `slow-storage@160ms` 用例断言 15 s 内以 0 退出、日志里没有 `stop joined business generation`，即每个业务工作者与领导任期都在时限内结束。
     - **有多数派时。** 决策 4 的 10 s 时限与路径 A 到 E 都不变。有多数派时找 leader 通常立即得到回答，终点碰不到。与以前不同的有三种情况，放弃的都是下表已列出的几类写入，下一次启动照表恢复：
       - **跨越终点的一次选举。** 一次找 leader 以前在 `max(5 s, 开始 + 2E)` 才放弃，现在最晚在 T+8 s。开始于 T+(8 s − 2E) 之后、到 T+8 s 还在等新 leader 的找 leader，以前能在 T+10 s 之前找到并提交，现在在 T+8 s 放弃：`standard` 下是 T+7.7 s 之后开始的，`slow-storage` 下是 T+6.5 s 之后，`slow-storage@160ms` 下是 T+3.2 s 之后。放大的档位选举最长，这个窗口也最宽。开始于 T+(10 s − 2E) 之后的，以前就会超出 10 s 而走路径 A。
       - **终点之后开始的找 leader。** 以前问满余量（2E），现在最多问 500 ms。
       - **终点之后的标记不再清除。** 标记只在一次找 leader 得到回答时清除；终点之后、标记设上时，找 leader 不再问，所以本次停止之后的事务写入（总要先排队）都立即放弃，即使集群其实有多数派。一次找 leader 被放弃并不证明没有多数派，例如 leader 的主机在停止中途失联（客户端先拨缓存的 leader 地址，丢包时这一拨会用完整个探问），或一次选举长于 2E（选票分裂）。以前下一次找 leader 仍问 E，可能找到新 leader 并清除标记。不让终点之后的找 leader 每次都再问，是因为终点之后排空与 `Close` 还有多次串行的复制调用（用量落库、调度活动的读取，`opsStats.close` 再各一次），每次都问 500 ms 就超出 2 s 余量。
   - **两种结果，两个错误。**
     - **没有发出**（`ErrStopWriteNotSent`，包着 `cluster.ErrStopNotSent` 与客户端自己的错误）：调用在找 leader 或排队时被放弃，从未到达 leader，一定没有做成。写入记一行 Warn `a write of the stopping member was not sent`，读取记 Debug `a read of the stopping member was not sent`。
     - **结果未知**（`ErrStopWriteOutcomeUnknown`）：停止开始之后，COMMIT，或事务外的写入（它自己提交），在往返途中失去了连接或 leader。leader 可能已经追加了这一条，它可能现在提交，也可能在之后的 leader 上任时提交。记一行 Warn `the outcome of a write of the stopping member is unknown`。
     - 数据库自己的回答（约束、拒绝）不属于以上两种，原样返回。调用方自己的取消：在发出之前就结束的原样返回；COMMIT 或事务外写入在往返途中结束的，结果同样未知，按结果未知报告。事务外的单行读取（`QueryRowContext`）的错误要到 `Scan` 才出现，不计数、不记日志，错误里仍带 `cluster.ErrStopNotSent`。
     - store 关闭时记一行汇总 Warn：`the stopping member gave up database calls it could not complete without a database leader`，带 `writes_not_sent`、`writes_outcome_unknown`、`reads_not_sent`；什么都没放弃时不记。
     - 调用方照常处理这两个错误：记日志、放弃这次写入。**既不当作已做成，也不重做**（见「不做的事」）。
   - **要求的停止以 0 结束。** 被放弃的调用不是停止失败：server 走完自己的关闭，按顺序停下辅助程序（`database node stopped exit=interrupt`），以 0 退出，单元以 `inactive` 结束。决策 4 的路径 A 到 E 不变：不理会取消的请求、用满余量的插件仍以非零退出，`KillMode=mixed` 的预期也不变。
   - **同一进程里不再运行。** 截止时间设下之后不再撤销，所以停止过的成员在同一进程里第二次 `Run` 直接返回错误（`errStoppedMemberRun`），不在一个找不到 leader 的 store 上服务。`serve` 只运行一次；要再运行就起一个新进程。

   **下一次启动从哪里恢复。** 没有多数派时，停止中的成员什么都提交不了，集群里已提交的状态就是失去多数派那一刻的状态。这与成员在同一时刻被 kill -9 或断电时一样，下一次启动已经要处理这种情况（[ADR 0109](0109-member-serving-state.md) 决策 6：数据库辅助程序只崩溃、靠外部监督恢复）。结果未知的写入可能在之后落库：它在 Raft 日志里排在任何更新的写入之前，所以落库也不会盖掉新 leader 或 agent 之后写下的状态。逐条：

   | 被放弃的写入 | 下一次启动（或下一个 leader）怎样恢复 |
   |---|---|
   | agent 会话结束时的离线标记（`SetNodeState(offline)`） | 节点行停在 online。agent 重新连上任一成员时重新标为 online；连不上的由 `staleLoop` 在 `StaleAfter`（90 s 心跳）之后标为 offline（`MarkStaleOffline`）。结果未知的离线标记若之后落库，排在 agent 重新连上时写的 online 之前，被它覆盖。[ADR 0110](0110-session-migration.md) 决策 9 规定已结束会话迟到的报告怎样排序，与这里不冲突 |
   | 插件状态的最后一次提交：插件的 `down` 起始时间与 extclock 的高水位 | 载入时，没有 `down` 记录的插件状态一律从载入时刻算作 down（`pushstate/state.go` 的载入），所以下一次启动不会把插件当作一直在线。代价：宽限期从下一次启动算起，比从这次停止算起长出停机的那段时间。高水位每分钟持久化一次，下一次启动按 `max(墙上时钟, 已持久化的高水位)` 起算，最多少前进一分钟。结果未知的这次提交若之后落库，只会让记录更完整 |
   | 用量的最后一次落库（`finalFlush` 的 `AddUsage`） | 没有发出时不恢复：最近一次周期落库（每分钟一次）之后的用量增量丢失，与 kill -9 相同，日志里有 `final token usage flush failed`。没有多数派时成员的业务已不再接纳新请求，丢的是失去多数派之前最后不到一分钟的增量。结果未知时，这笔增量可能恰好算进去一次，绝不会算两次 |
   | 其余停止时的语句（会话、租约、资格确认的收尾） | 都是「本成员不再持有某物」的记录。ADR 0109 决策 1 与决策 3（`ProofValidUntil`）与 ADR 0110 决策 9 已经规定了这类行在持有者消失之后怎样判为过期：按资格确认的有效期、会话所在的 leader 与会话的结束记录判断，不需要这次停止写下的那一行 |
   | 卡健康记录在任期结束时的最后一次写入（`card_health.go` 的 `cardHealth.run`：`Tracker.Flush(final, true)`，限时 `termFinalWriteFor`，3 s 随档位放大，`slow-storage` 不短于成员资格授予超时 5 s） | 下一个任期开始时 `Tracker.Reload` 从库里重新载入未结的 episode，不沿用内存里的。没写下的变化不再补写，之后的上报会重新观察到它们。结果未知的这次写入若之后落库，只会让记录更完整 |
   | 批处理任务在任期结束时的最后一次 checkpoint（`batch/executor.go`：`SaveProgress`，限时 `FinalCheckpoint`，取 `termFinalWriteFor`） | 结果行已写进 partial 文件并 fsync。续跑从库里记下的上一次 checkpoint 开始：`openPartial` 截掉 partial 文件里这个偏移之后的结果，这些请求重新发送。checkpoint 每 5 s 写一次（`CheckpointEvery`），重新发送的最多是约 5 s 内完成的请求，结果文件里每条请求仍只有一条结果。结果未知的这次 checkpoint 若之后落库，续跑从它开始，它记下的结果都已在 partial 文件里 |

   **不做的事。**
   - 不先判断有没有多数派再决定写不写。判断本身要问集群，同样会等；只截等 leader 的那几步，有多数派的停止什么都不受影响。
   - **不把被放弃的写入记到本地、下次启动再补写。** 两个理由：一是结果未知的写入可能已经提交，补写对累加型的用量增量会重复计数；二是下次启动时这些写入已经过时（节点、插件、会话的状态在那之后由新的 leader 或 agent 重新给出），补写可能盖掉更新的状态。
   - 截止时间与终点都不按存储档位放大。它们只截等 leader 的那几步；有多数派时找 leader 立即完成，碰不到它们，排队则不会被截（只有找 leader 被放弃之后排队才截）。找 leader 的余量按档位取选举窗口，终点限定这些余量与重试加起来不超出业务代际的 10 s 时限，不论档位与写入条数。有多数派时一条提交卡住（例如存储停顿），不归本决策处理，按决策 4 以 `failed` 结束。

## 不做的事

- **不改「辅助程序意外退出 → server `exit 1`」的规则。** server 正在服务时辅助程序死掉，连接池无法就地修复，server 必须退出，交给 `Restart=always` 把两个进程一起拉起来（`database_supervisor_linux.go:56-67`，以及 ADR 0109 验证中的 kill -9 用例）。本 ADR 改的是谁先给辅助程序发信号，不改真正崩溃时的判定。
- **不让收尸协程把「server 收到 SIGTERM 之后辅助程序的退出」当作预期。** 两个进程同时收到 SIGTERM 时，辅助程序几毫秒内就关掉了。这样改，退出码变成 0，但排空与撤出仍然在没有数据库的情况下进行，优雅关闭照样失效。
- **不把决策 4 的非零退出改为 0。** 决策 9 只把「没有多数派、等不到 leader」从中区分出来，路径 A 到 E 本身不变。不改 `TimeoutStopSec`、`helperStopWait`，也不改 `:165` 以外的各步时限（决策 4）。
- 不给单元加 `ExecStop=`。
- 不在核心安装钩子里写 drop-in；控制台升级也不重写单元（决策 6）。
- 不给 `Close` 加停止体验环境的步骤（决策 3）。
- 不动 agent 的单元、launchd 的 plist（`unit.go:77-93`；launchd 没有 KillMode，辅助程序只在 Linux 上运行）、独立运行模式和连接器的单元。

## 取舍

- **mixed vs 修收尸协程。** 理由见「不做的事」第二条：问题在于顺序，不在于退出码。
- **mixed vs `KillMode=process`。** 用 process，server 退出后 systemd 不再清理子进程：辅助程序只能靠 `Pdeathsig`；没有委派 cgroup 的旧单元里，插件跑出进程组的进程会成为孤儿；下一次启动只能靠 25 × 100 ms 的重试去等锁与端口（`database_supervisor_linux.go:33-37`）。mixed 保留了 control-group 的清理保证。
- **mixed vs `ExecStop=` 只给主进程发信号。** 效果相同，但多一条命令、多一个出错点。
- **业务代际 10 s vs 覆盖插件的全部停止余量。** 见决策 4。
- **改后的代价。**
  - 一次停止的时间等于 server 优雅关闭所用的时间：空闲时一秒内，最长 30 s。逐台升级每台会多出这段时间。今天的 65 ms 是因为关闭根本没有进行。
  - server 自己不停的子进程，以前得到 SIGTERM，现在得到 SIGKILL。目前只有体验环境与偶发的短命令。
  - server 在关闭中卡住时，辅助程序要到 30 s 才被 SIGKILL，不再在 t=0 就自己关闭。
- **存量安装的空档。** 集群成员没有空档（决策 6）。单机只有「第一次 `upgrade` 由旧二进制执行」这一个空档，由「第一个默认使用副本库的发行版本必须包含本 ADR」的要求挡在发行版本之外。

## 验证

- **单元测试**（开源，默认构建）：
  - `RenderUnit` 恰好含一行 `KillMode=mixed`，`Delegate=yes`、`TimeoutStopSec=30` 不变；
  - 导出的 drop-in 常量逐字等于 `"[Service]\nKillMode=mixed\n"`；
  - 带 systemd 的用例（见下）对渲染出的单元加 drop-in 跑 `systemd-analyze verify`。
- **成员的关闭顺序**（开源，`app` 包）：在业务代际里挂一个不结束的请求，取消 `Run`。断言：
  - 外层 HTTP 关闭连接之后，业务代际在 10 s 时限内停完；
  - `Run` 返回 nil；
  - 一个不理会取消的请求仍使 `Run` 返回错误（路径 A）。
- **没有多数派时的停止**（决策 9，开源，`linux && dqlite`，用真实辅助程序，`GPUWORKS_TEST_STRICT=1` 下缺辅助程序即失败）：以安装集群的顺序起三个 `gpuworks serve` 进程，从各成员的 `cluster database leader changed` 记录找出数据库 leader，并等它的领导任期开始。另外两个成员一个按顺序停止（之后断言 leader 未变），另一个被 SIGKILL（如同主机故障），随即给 leader 发 SIGTERM：这时它的领导任期仍在运行，任期里的插件桥每次停止都提交高水位，所以停止有一条复制写入要做；只在 leader 上跑 leader 专属工作者的构建也一样。若后两个都按顺序停，第三个的业务代际可能在多数派还在时就关闭并排空，停止没有要写的东西，证明不了什么（在 master 上约一半这样的停止几十毫秒就以 0 退出）。断言它在 15 s 内以 0 退出，日志里有 `database node stopped exit=interrupt`、停止的汇总，且其中放弃的写入（没有发出或结果未知）至少一条（证明这次停止确实有写入，并由截止时间结束；实测常见的是插件状态的最后一次提交在 leader 让位时结果未知）；有多数派时按顺序停下的那个成员的日志里没有任何被放弃的调用。在不含决策 9 的代码上这个用例失败（`cli/serve_stop_without_majority_dqlite_test.go`）。
  - 同一用例在按 `slow-storage@160ms` 安装的集群上再跑一次（发现这个问题的主机的时序）：同样断言 15 s 内以 0 退出、按中断停下辅助程序，且日志里没有 `stop joined business generation`、`close server resources`。在不含终点的代码上它以 1 退出（GWKS-776）。
- **截止时间本身**（决策 9，开源）：
  - `cluster` 包（默认构建）：停止之前不截；停止之前就开始的等待在截止时间被截，原因是停止；截止时间之后才开始的找 leader 仍有一个选举窗口，有一次被截之后的找 leader 仍有最短选举计时；排队在没有找 leader 被截之前从不截、被截也不推断没有 leader；已经结束的等待与调用方自己的取消不算被截；余量与重试分别等于本档位的最长与最短选举计时；第二次设截止时间不改变第一次的。到终点时还在等的找 leader 在终点被截、记下没有 leader，排在后面的排队随之被截；终点之后开始的找 leader，没有找 leader 被截过时问 `min(重试, 500 ms)` 后被截并记下没有 leader，之后的找 leader 与排队立即被截；早于截止时间的终点按截止时间算；没有找 leader 被截过时，终点不单独截排队。
  - `cluster` 包（`dqlite` 标签）：一个已经卡在原生池 `Connect`、照 go-dqlite 重试的读取，与一个排在 writer 准入后面的写入，都在截止时间结束并带 `ErrStopNotSent`（排队的写入在前面那条写入找 leader 被放弃之后）；被截的写入没有拿到也没有释放 writer。有 leader 时，截止时间已过，排在一条慢写入（持有准入超过选举窗口）后面的写入不被截，之后 200 次取准入一次都不被截，找 leader 照常到达 leader；之前有一次找 leader 被放弃时，找 leader 仍真的问一次，得到回答就恢复。
  - `store` 包（默认构建，生产的复制池加上带成员 key 的准入读取）：找不到 leader 的写入，事务内外都带 `ErrStopWriteNotSent`，没有写进任何行，各记一行 Warn；找不到 leader 的读取保留错误、只记 Debug；store 关闭时记汇总。COMMIT 与事务外写入在往返途中失去 leader（假连接器先提交、再丢掉回答）时带 `ErrStopWriteOutcomeUnknown`，不带「没有发出」，行确实写进去了；停止之前同样的失败原样返回。有 leader 时，截止时间已过，写入照常提交，数据库的拒绝原样返回，不记任何放弃，关闭时不记汇总。
  - `store` 包（`dqlite` 标签，真实辅助程序）：一个领导中的真实节点，截止时间已过一分钟、连接不留空闲（每次调用都重新找 leader），事务内、事务外与调度池上的写入都提交并能读回；两条并发写入，一条在事务里持有 writer 超过选举窗口，排在它后面的写入与之后的 20 条写入都提交，日志里没有任何放弃。
  - `app` 包：停止过的成员第二次 `Run` 返回 `errStoppedMemberRun`，不绑定监听器。等 leader 的终点加上留给排空的余量等于业务代际的时限，余量大于两次终点后的探问（每个池一次）；截止时间加上 `standard` 与 `slow-storage` 的选举窗口都不晚于终点。
- **企业仓库 `clustercli`**，用记录调用顺序的假执行器断言：
  - kill-mode drop-in 在 `daemon-reload` 之前写入，`daemon-reload` 在停止之前；
  - 第二次执行幂等；回滚之后 drop-in 仍在；
  - 写入失败时成员没有被停止；
  - 没有单元时，先只给 server 发 SIGTERM，等它退出后才处理剩下的进程。
- **真实 systemd 的自动用例**：企业仓库流水线，`linux && dqlite`，需要以 systemd 为 1 号进程的容器或虚拟机；`GPUWORKS_TEST_STRICT=1` 下缺 systemd 即失败。
  - 准备：一个空闲的单成员副本库单机，单元由 `RenderUnit` 渲染。
  - 执行 `systemctl stop`，断言：
    - `systemctl show -p Result -p ExecMainStatus` 为 `success`、`0`；
    - 日志里有 `database node stopped`，且辅助程序是响应中断退出的；
    - 没有 `exited unexpectedly`；
    - 单元的 cgroup 停止后没有进程。
  - 对照组：加一个 `KillMode=control-group` 的 drop-in 再跑一次，断言复现 `Result=exit-code`、`ExecMainStatus=1` 与 `dqlite helper exited unexpectedly`。这证明用例能分辨两种 KillMode。
  - 这里的「以 0 退出」只对空闲的服务断言。有进行中工作时的结果见决策 4，由下面的 soak 检查测量。
- **soak 手工检查**：soak 主机，三成员，不进离线测试集，按 `l4-<资源池>-<行为>-<拓扑>` 命名。
  - `l4-ha-soak-member-stop-graceful-three-members`：对每个成员执行 `systemctl stop` 与 `systemctl restart`，空闲时与有推理流时各一次。记录 `Result`、`ExecMainStatus`、从 `Stopping` 到 `Stopped` 的时长（`standard` 与 `slow-storage` 两个档位），以及 `database node stopped` 记录。
  - `l4-ha-soak-cluster-upgrade-swap-graceful-three-members`：成员先用没有 drop-in 的旧单元，确认复现失败。然后执行含本改动的 `cluster upgrade`，确认换台的那次停止已经是 `success`，drop-in 在位。
  - `l4-ha-soak-unitless-upgrade-graceful-three-members`：成员以 `--no-service` 安装，执行 `cluster upgrade`。确认 server 先于辅助程序退出，日志里没有 `exited unexpectedly`。
  - `l4-gpu3-sqlite-stop-children-cleaned-one-server`：普通单机，装一个插件并开启体验环境。执行 `systemctl stop`，确认 `success`、插件日志里收到了 `/shutdown`、cgroup 为空、体验环境的端口已释放。

## 后果

- 集群成员与单成员副本库的正常停止、重启、换台都会先排空、再撤出，最后停辅助程序。空闲或请求能在时限内切断时，单元以 `inactive` 结束，不再触发失败告警。
- 单元的停止时间从几十毫秒变为 server 优雅关闭实际所用的时间。
- 决策 4 的路径 A 到 E 仍以非零退出或 SIGKILL 结束，如实反映那次停止并不优雅。今天这些路径同样存在，被 65 ms 的退出掩盖了。
- 决策 3 成为一条约定：server 新增长期子进程时，在评审中说明它属于哪一类（在关闭路径里停，或能承受 SIGKILL）。
- 没有多数派时停止成员（例如三个成员依次全部停止的最后一个）同样以 `inactive` 结束，用时约为决策 9 的 5 s 加一个选举窗口，最多到 8 s 的终点（再加最多一次 500 ms 的探问），再加上辅助程序的停止；日志里每条没有发出的写入一行 `a write of the stopping member was not sent`，结果未知的写入一行 `the outcome of a write of the stopping member is unknown`，关闭时一行汇总（决策 9）。有多数派时，停止中的写入照常提交，决策 9 不起作用。
- `helperStopWait` 注释里的时间分配从此与实际一致。`unit.go` 里关于单元何时重写的注释也随之更正。
