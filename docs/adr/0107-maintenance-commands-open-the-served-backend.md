# ADR 0107: serve 之外打开主库的命令都按本构建的服务后端打开；副本库同一时刻只属于一个进程，数据库进程只以属主运行

日期：2026-12-02 · 状态：提议（GWKS-603、GWKS-604；落实 [ADR 0093](0093-install-steps-with-the-service-stopped.md)「后果」第 1 条；与 [ADR 0080](0080-cluster-engine-behind-a-runtime-seam.md) 的方向一致）

## 背景

带集群运行时（`linux && dqlite`）的构建，单机的主库是单成员副本库 `gpuworks.db.dqlite`，没有 `gpuworks.db`。`serve` 经 `app` 里按标签成对的 `openServeStore` 选后端：带集群运行时时是 `store.ReplicatedBackend()`，否则是 SQLite。`serve` 之外的命令不走这里，全部按 SQLite 处理：

| 命令 | 现在怎么打开 | 在单成员副本库上 |
|---|---|---|
| `reset-password` | `resetPasswordDB` 要求 `gpuworks.db` 存在，再用 `store.OpenWith`（SQLite） | 报「数据库不存在」，无法重置（GWKS-603） |
| `migrate` | `store.OpenWith(<data>/gpuworks.db)` | 新建一个空的 SQLite 库并迁移；下一次启动以 `SQLiteConversionRequiredError` 拒绝（GWKS-604） |
| `plugin` 的各子命令（`openHost`），含 `host-setup`、`clock reset`、`pstate clear` 与 `install`/`upgrade` 里的主机步骤钩子 | 同上 | 同上 |
| `plugin compat` | `store.ReadPluginMarkers`；文件不存在时当作没有标记 | 不报错，直接报「兼容」：检查没有做，结果却是通过 |
| 追加子命令 `cli.Env.OpenMaintenanceStore` | 同 `migrate` | 同上 |
| `uninstall` 的资源清单 | `store.ReadUninstallInventory` 只读快照 `gpuworks.db` | 清单永远是 `unknown`，不带 `--keep-resources` 就卸载不了 |
| `support-bundle` | 与 `reset-password` 共用 `resetPasswordDB`，再经 `app.CollectDiagnosticsOffline` → `store.OpenWith` | 报「数据库不存在」。一旦为 GWKS-603 放宽 `resetPasswordDB`，就会在副本库旁边新建 `gpuworks.db` |

副本库与 SQLite 文件有三点不同，决定了这些命令该怎么改：

- **同一时刻只属于一个进程。** 打开副本库要启动数据库进程 `gpuworks-dqlite` 并持有运行时租约（`<db>.runtime.lock`），`serve` 运行期间一直持有。SQLite 允许维护命令在运行中的 server 旁边打开同一个文件，副本库不允许。
- **数据库进程写的文件只给属主访问。** 副本库目录只有属主可访问（ADR 0093 决策 6）。以别的账户（包括 root）运行数据库进程，会留下属主读不了的文件，所以 `store` 在属主不是当前有效用户时拒绝打开。
- **集群成员不是单机。** 加入中的成员、已登记的种子成员与多成员集群的成员由集群命令维护，不能当单成员打开。

## 决策

1. **服务后端由 `app` 给出，命令行只经一处取用。**
   - `app.ServingBackend() store.RuntimeBackend` 放在已有的那一对文件里：`serve_store_dqlite.go` 返回 `store.ReplicatedBackend()`，`serve_store_sqlite.go` 返回零值（SQLite）。`openServeStore` 也改用它，`serve` 与维护命令不会选到不同的后端。
   - `cli` 里所有维护路径（含 `Env`）只经未导出的 `Options.servingBackend()` 取后端，它今天返回 `app.ServingBackend()`。ADR 0080 第 5 步把后端改成经 `cli.Options` 传入的值时，只改这一个方法。
   - 不放在 `store`：`store` 不在编译期选择后端，也没有 `!dqlite` 的桩文件，加一个就多一对按标签切分的文件。
   - `cli` 不加构建标签。

2. **维护命令只有一个打开入口：`store.OpenMaintenance(ctx, path, bus, OpenOptions)`，由 `OpenOptions.Backend` 决定怎么打开。** `cli` 的 `migrate`、`reset-password`、`plugin`（`openHost`）与 `Env.OpenMaintenanceStore` 都经它。
   - **SQLite**：与今天的 `store.OpenWith` 相同。
   - **副本库**：复用已有的部件（`openRuntimeWith` 的租约与加入、维护、恢复标记检查，`openRuntimeDatabaseMode` 的 SQLite 拒绝、属主检查与已落盘 Raft 文件检查）。新加的只有带类型的拒绝、租约前的只读判定、租约下的成员复查，以及「已有库 + `InitializeSchema`，但不关闭遗留终端会话」这一种打开方式。顺序如下：
     1. **租约前只读判定，什么都不创建。** 数据目录不存在、或没有 `gpuworks.db.dqlite` 目录时，返回 `*store.NoDatabaseError`。维护命令从不新建副本库，`migrate` 也不新建：库由 `serve` 第一次启动时建。有 `gpuworks.db` 时返回 `*store.SQLiteConversionRequiredError`，与 `serve` 相同。副本库属主不是当前有效用户、当前用户也不是 root 时，返回 `*store.DatabaseOwnerError`（带目录与属主 uid）。
     2. **取运行时租约。** 不创建数据目录。租约文件已存在就打开它；不存在时新建，root 执行时把它的属主交给数据目录的属主，与 `server.lock` 的 `ownLikeDataDir` 相同。租约被占时返回 `*store.DatabaseInUseError`。
     3. **租约下复查**第 1 步，并拒绝没做完的加入、维护（`.maintenance`）与恢复，以及多成员或带传输身份（`.transport-required`、`.transport`）的目录，返回 `*store.ClusterMemberDatabaseError`。
     4. **打开**：数据库进程以副本库的属主运行（决策 4），检查已落盘的 Raft 元数据与日志。之后执行核心迁移与默认数据（`InitializeSchema`），再执行扩展迁移，与 `serve` 启动时相同。不做启动时的业务写入（关闭遗留的终端会话）。

   **只读的两处**（`plugin compat` 的版本标记、`uninstall` 的资源清单）改为 `store.ReadPluginMarkersWith` 与 `store.ReadUninstallInventoryWith`，同样按 `Backend` 打开，经过上面第 1 到 3 步，不迁移、不检查结构版本：`compat` 正是要用旧二进制读较新的库。副本库上的「只读」指不写业务数据。启动数据库进程本身会写 Raft 的任期与投票记录，成为 leader 时还可能追加日志条目，命令行参考按这个意思写。

   **`store.OpenWith` 自己拒绝在副本库旁新建 SQLite 文件**：目标是文件路径、文件不存在、`<path>.dqlite` 存在时，返回 `*store.ReplicatedDatabaseError`，什么都不创建。这一条对所有 SQLite 打开者都生效（`support-bundle`、`seeddemo` 与以后新加的），不只维护命令。`support-bundle` 继续要求 `gpuworks.db` 存在：`reset-password` 改用自己的解析函数，按服务后端判断数据库是否存在，不再与 `support-bundle` 共用 `resetPasswordDB`。

3. **成员只有一种判定，在 `server.lock` 下做。**
   - 判定沿用 `install` 与 `support-bundle` 已在用的 `selfinstall.ClusterMember`：已登记（`cluster-enrollment/config.json`）、加入中、多成员都算成员。成员一律由集群命令维护，包括只有一个成员的已登记种子。
   - 副本库路径的顺序：先做决策 2 第 1 步的只读判定，再取 `server.lock`（`requireServerStopped`，插件生命周期命令已在用），再判定成员，最后交给决策 2 取租约。没有副本库的目录在第 1 步就被拒绝，所以连 `server.lock` 都不会出现。集群命令并不都取 `server.lock`，所以成员判定可能与它们并发；决策 2 第 3 步在租约下的复查，才是挡住成员目录的那一道。
   - **锁文件不是通往别的文件的路。** 数据目录属于服务账户，root 却在里面取锁。所以 `server.lock` 与 `<db>.runtime.lock` 都以 `O_NOFOLLOW` 打开，打开后核对是只有一个名字的普通文件（不是符号链接，也不是硬链接），否则拒绝。root 只把自己刚建、属于 root 的锁文件交给数据目录的属主，已属于别的账户的文件一律不再 chown。
   - 顺序与 `serve` 相同：先 `server.lock`，后租约。维护命令执行期间重启的 `serve` 会等 `server.lock`（最多 10 秒），不会立即因租约失败退出。两把锁都由 `Store.Close` 释放：`OpenOptions` 增加一个释放函数，`cli` 用它挂上 `server.lock`。

4. **数据库进程只以副本库的属主运行：root 执行时，只给数据库进程降权。**
   - 当前有效用户是 root、副本库属主不是 root 时，`cluster` 启动 `gpuworks-dqlite` 时把 `SysProcAttr.Credential` 设为副本库目录的属主与属组，补充组为空。`gpuworks` 进程自己仍是 root。
   - **放宽与降权是同一个值。** `store` 不另设开关：维护入口在租约下算出「以 uid X、gid Y 运行数据库进程」，属主检查只对这一次打开接受「当前是 root，且数据库进程以属主运行」。这个值只由 `store.OpenMaintenance` 与两个只读入口算出，显式传给 `cluster`。`serve`、集群命令与其余调用者不传它，`openRuntimeDatabaseMode` 的严格属主检查对它们不变，数据库进程的凭据为空。
   - **降权的目标在租约下取，不跟随符号链接。** uid 与 gid 取自租约下对规范路径 `<db>.dqlite` 的 `Lstat`。它是符号链接或不是目录时拒绝。传给数据库进程的也是这个规范路径。`<db>.dqlite` 的属主必须与数据目录的属主相同，否则以 `DatabaseOwnerError` 拒绝。所以只有数据目录本身属于 root 时，数据库进程才会以 root 运行：数据目录的属主不能把 `.dqlite` 换成属于 root 或别的账户的目录，借 root 以那个身份启动数据库进程。
   - **降权后的数据库进程只拿固定的最小环境**：`PATH`、`HOME=/`、`LANG=C`，以及角色记录的开关变量 `GPUWORKS_RAFT_RECORDS=1`（数据库进程只读这一个），不继承 `os.Environ()`。同一 uid 能读 `/proc/<pid>/environ`，root shell 里导出的密钥不能这样交给服务账户。不降权时（`serve`、集群命令）环境不变。
   - `gpuworks` 进程在副本库目录里自己不写任何文件，所以降权只涉及数据库进程。审计范围限于单成员、无传输身份的目录（成员已被决策 3 拒绝）：
     - `StartDatabase` 只 `MkdirAll` 已存在的目录；
     - `writeHelperTLS`、`transportWrite`、传输策略的发布只在有传输身份时发生；
     - Unix 套接字是抽象命名空间，不落盘；
     - `<db>.dqlite.helper.lock` 由数据库进程自己创建。
   - 所以 `sudo gpuworks reset-password`、`migrate`、各 `plugin` 子命令、`uninstall`、`host-setup` 与追加子命令都在一个进程里完成。
     - 参数、工作目录、环境变量（`SUDO_USER`、`GPUWORKS_DATA_DIR`）都不变。
     - `clock reset`、`pstate clear` 仍要求 root，并照常从 `SUDO_USER` 记执行者。
     - `host-setup` 仍在 root 进程里，按编进构建的根密钥校验清单。
   - 当前用户既不是属主也不是 root（例如服务组里的操作员）时，返回 `*store.DatabaseOwnerError`。文字说明用 `sudo` 执行，或以属主账户执行。这种情况不自动经 `sudo` 提权。
   - 数据库进程以属主身份启动失败时，拒绝的文字点名所用的数据库进程路径，并指出要用已安装的二进制执行。典型原因是操作员执行的二进制在属主进不去的目录里（如 `/root` 下解开的包），数据库进程就在它旁边。
   - SQLite 不变：不降权，按文件自己的权限成败。

5. **服务运行时，打开副本库的命令一律拒绝。**
   - 包括 SQLite 下可以在运行中的 server 旁边执行的只读命令：`plugin list`、`verify`、`state`、`compat`、`host-setup`。
   - 拒绝来自决策 3 的 `server.lock`，就是已有的 `serverRunningError`：`the server (pid N) is running; stop it first`。锁文件里没有存活的 pid 时，点名锁文件。
   - 拿到 `server.lock` 之后租约仍被占（例如不遵守 `server.lock` 的旧进程）时，返回 `*store.DatabaseInUseError`。是否「在运行」以租约为准，命令行里事先的检查只用来选措辞。
   - 例外是 `install` 与 `upgrade` 里的主机步骤钩子：它在服务还在跑时执行。有包声明主机步骤、副本库读不了时，它完全跳过应用（不做 prune），保留已应用的主机配置不动，打印一行告警，让操作员停服后执行 `sudo gpuworks plugin host-setup`。拒绝会让整个 `install` 或 `upgrade` 失败；按空集应用并 prune 又会删掉全部主机配置。
   - 不经运行中的服务代办：`reset-password` 用在登不进去的时候，没有凭据去调接口。
   - SQLite 不变。

6. **`uninstall` 的资源清单读服务后端。**
   - SQLite：不变。
   - 副本库：在 root 进程里按决策 4 打开，查询与 SQLite 相同的白名单。数据库进程的启动另给 1 分钟，查询仍是 10 秒。
   - 服务在跑时，`server.database` 为 `unknown`，处理办法是先 `gpuworks stop --dir <安装目录>` 再执行 `uninstall`，或者明确带 `--keep-resources`。`uninstall` 不为了读清单而自己先停服：`--dry-run` 承诺不停服务，正式卸载在确认之前也不停。
   - 不带集群运行时的构建遇到副本库目录时，`server.database` 为 `unknown`，说明要用已安装的（带集群运行时的）二进制执行。
   - `server.database` 为 `unknown` 有几种原因，`--json` 的脚本不该靠解析文字区分。所以 `uninstallcheck.Item` 增加可选的 `code` 字段。取值是 `internal/server/messages` 里声明的码，按 ADR 0067 在同一个改动里补 en/zh 文案，由与 `messages/plugin_hostsetup_test.go` 同样的覆盖测试检查：
     - `UNINSTALL_DATABASE_IN_USE`：服务在跑；
     - `UNINSTALL_DATABASE_NEEDS_CLUSTER_RUNTIME`：这个构建打不开副本库；
     - `UNINSTALL_DATABASE_NOT_READ`：其他读不了的情况，原因写在 `details` 里。
   - 三个码都只在 server 侧产生（agent 的卸载也用 `uninstallcheck`，但不产生它们），所以放 `messages`，不放 `proto`。`store` 本来就依赖 `messages`。英文 `summary` 照旧作 fallback。

7. **维护命令的拒绝不新增产品码；清单的三个原因码按 ADR 0067 在 `messages` 声明，并补 en/zh 文案。**
   - 维护命令的拒绝只进命令行输出与日志，命令行没有 locale（同 ADR 0093 决策 7），所以核心只给带类型的错误：`NoDatabaseError`、`DatabaseOwnerError`、`DatabaseInUseError`、`ClusterMemberDatabaseError`、`ReplicatedDatabaseError`，加上已有的 `SQLiteConversionRequiredError`。调用方用 `errors.As` 区分，追加子命令需要码时映射成自己的码（ADR 0067）。
   - 决策 6 的清单码不同：`uninstall --json` 是脚本读取的检查结果。按 ADR 0067 和仓库的码规则，这些码在 `messages` 声明，带 en/zh 文案，写进命令行参考。

8. **`plugin compat` 不再把读不到当作通过。**
   - 按服务后端读版本标记。社区构建遇到副本库目录时拒绝，返回 `ReplicatedDatabaseError`。
   - 没有本 ADR 之前的旧二进制仍会报「兼容」：它们把副本库当作没有数据库。命令行参考写明，在副本库上降级前，`compat` 要用含本 ADR 的版本执行。

9. **安装匹配按数据目录。** `maintenanceDatabasePolicy` 今天靠 `<data>/gpuworks.db` 这个文件把维护命令认作某个安装的，副本库上它永远认不出来，只能退回只给属主的策略。改为按数据目录匹配：`--db` 指向某个安装的数据目录下的 `gpuworks.db` 时，不论这个文件在不在，都用这个安装的权限策略。

## 测试计划

需要的接缝：
- `store` 里的有效用户判定（属主检查与是否降权）是可注入的函数，测试不用 root 就能走「属主不符」「root 降权」两条路；
- `cluster` 构造数据库进程命令的函数可以单独调用，测试检查它给出的 `SysProcAttr.Credential`；
- `cli.Options.servingBackend()` 在测试里可替换，不带标签的 `cli` 测试也能走副本库分支的命令行部分；
- 降权目标的选择（`Lstat` 结果、数据目录属主、有效用户 → uid/gid 或拒绝）是一个不带标签、只用于 unix 的纯函数，返回 uid 与 gid，不返回 `syscall.Credential`。

| 层 | 内容 | 在哪里跑 |
|---|---|---|
| 不带标签、封闭 | `store.OpenWith` 遇到副本库目录时拒绝，什么都不创建；`support-bundle` 在副本库目录上不创建任何文件；社区构建的 `compat` 拒绝而不是通过；租约前判定按顺序（第 1 步只读判定 → `server.lock` → 成员判定 → 租约）执行，缺数据目录、缺副本库目录时什么都不创建（没有目录，没有 `server.lock`，也没有租约文件）；`reset-password` 的解析函数按后端判断；主机步骤钩子在读取被拒时不调用 `Apply`；`clock reset`、`pstate clear` 仍要求 root 并记 `SUDO_USER`；`uninstall --json` 的 `code` 按原因取值，三个码在 `messages` 里各有 en/zh 文案（覆盖测试）；`server.lock` 与租约文件是符号链接或硬链接时拒绝且目标文件不变，root 只交出自己属主的锁文件；降权目标的选择：符号链接或非目录时拒绝，`.dqlite` 与数据目录属主不同时拒绝（数据目录不属于 root 时绝不以 root 启动），非 root 非属主时拒绝；降权时的数据库进程环境只有固定的几个变量；`maintenanceDatabasePolicy` 按数据目录匹配；SQLite 下各命令的已有用例不变 | `make test`，开源 CI |
| 带标签、真实数据库进程 | `OpenMaintenance` 的正常路径（核心与扩展迁移，不关闭遗留终端会话）；各种拒绝：租约被占、有 `gpuworks.db`、加入、维护、恢复标记、两成员的 `cluster.yaml`、空的副本库目录、属主不符（经注入的有效用户）；`migrate` 与 `reset-password` 在副本库上端到端成功，且在 master 上失败（`reset-password` 报库不存在，`migrate` 新建 `gpuworks.db`）；两个只读入口；维护命令持锁期间 `serve` 等待而不是失败；放宽只随降权生效：以注入的 root 有效用户执行 `serve` 打开属于别人的副本库仍被拒绝，`serve` 与集群命令构造的数据库进程命令凭据为空，非 root 非属主在取任何租约、启动数据库进程之前就被拒绝 | 本地 `GPUWORKS_DQLITE_BIN=<数据库进程> GPUWORKS_TEST_STRICT=1`，按用例名 `-run`；开源 CI 只编译（`make check-tagged-build`），完整运行在带数据库进程的构建的 CI 里，对着钉住的开源提交执行 `make test-dqlite-engine` |
| 手工（Linux 主机，跨账户） | 以 root 执行 `gpuworks reset-password`，副本库属于另一个无特权账户：数据库进程以属主运行（`/proc/<pid>/status`）；之后副本库下所有文件都属于属主，以属主重新打开数据完整；对父进程 `kill -9` 后数据库进程随之退出；`/proc/<pid>/environ` 里只有固定的几个变量；服务组里的操作员不带 `sudo` 执行时得到 `DatabaseOwnerError` | 合并请求里写明执行的主机型号、内核、日期与结果 |

## 扩展等级

不新增扩展点。`Env.OpenMaintenanceStore` 是已有的 L1 接口（ADR 0084 决策 1），签名不变，只是按服务后端打开，并多了决策 2 的几种带类型的拒绝。构建会用 `errors.As` 匹配的导出名（`app.ServingBackend`、`store.OpenMaintenance` 与决策 7 的错误类型）由一个面测试钉住。

## 取舍

- **服务运行时拒绝 vs 经服务代办。** 代办要一条本机特权通道（套接字与鉴权），而 `reset-password` 恰恰用在没有凭据的时候。拒绝的代价：副本库上改密码、迁移、装插件、看插件状态都要短暂停服。单机本来就只有一个 server，停服时间是秒级。用户 2026-12-02 选择拒绝。
- **root 执行时如何以属主访问副本库：只给数据库进程降权 vs 以属主重新执行整条命令。** 用户 2026-12-02 定的结果是 `sudo gpuworks reset-password` 这类命令在副本库单机上直接可用，做法由实现选择。
  - 重新执行整条命令需要：防递归的参数；把 `--data`、`--db`、`--config` 解析成绝对路径；可进入的工作目录；密码经标准输入传递（经 `sudo` 的命令行会进系统日志）；退出码透传；只记一次日志；属主能执行的二进制。它还会丢掉 `SUDO_USER`。
  - 本身需要 root 的命令（`uninstall`、`host-setup`、`clock reset`、`pstate clear`）还得另起一个以属主运行、输出 JSON 的读取子命令。`host-setup` 的这份输出会跨过权限边界，所以 root 一侧还得重新校验清单。
  - 只给数据库进程降权时，上面这些都不需要：一个进程，参数与环境不变。代价是要确认 `gpuworks` 进程自己不在副本库目录里写文件（决策 4 的审计），以及降权后父进程退出时数据库进程仍会被杀掉。
  - 2026-12-02 在一台 Linux 构建机（Ubuntu 24.04，内核 7.0，Go 1.26）上用真实的数据库进程验证了这一做法：
    - 以无特权账户建一个单成员副本库并写入一行；
    - 以 root、不降权打开，被现有的属主检查拒绝；
    - 以 root、给数据库进程设属主凭据打开，成功写入第二行；之后副本库目录与数据目录下的 11 个文件（含 root 这次写出的新日志段）全部属于原账户；
    - 以原账户重新打开，两行都在；
    - 以 root 打开后对父进程 `kill -9`，属主身份运行的数据库进程随即退出。Go 的 `forkAndExecInChild` 在设置凭据之后才执行 `PR_SET_PDEATHSIG`，所以 `Pdeathsig` 在降权后仍然有效；
    - 之后目录里没有属于 root 的文件，数据完整。
  - 所以选降权：更小，也更安全。服务组里的非 root 操作员两种做法都要 `sudo`，这里直接给出带类型的拒绝。
- **`migrate` 在空目录上新建副本库 vs 拒绝。** 新建等于替 `serve` 做第一次启动的事（集群身份、数据库进程的目录布局），而 `migrate` 的用途是升级已有的库。SQLite 下新建空库的行为保留。
- **在 `store` 给出服务后端（工单的建议）vs 在 `app`。** 见决策 1。
- **清单原因用码 vs 只写文字。** `uninstallcheck.Item` 原来没有码字段；`--json` 是脚本读的面，三种原因只靠文字区分，就逼着脚本去解析文字。

## 后果

- 副本库单机上，`reset-password`、`migrate`、`plugin` 各子命令、追加子命令都要求 server 停着，并以 root（`sudo`）或副本库的属主执行。`uninstall` 要么先停服，要么带 `--keep-resources`。命令行参考（含 `cli.md` 里「reset-password 不需要 sudo」的说法）与英文译本随之更新。
- 用不在安装目录里的二进制（比如下载的包里的那个）对副本库执行这些命令时，旁边没有数据库进程，报 `gpuworks-dqlite is not installed beside the server executable`。命令行参考写明要用已安装的二进制。
- 以 root 执行插件命令时，`<data>/plugins/` 下新文件的属主与后端无关，本 ADR 不改。
- `store.OpenWith` 对所有调用者都拒绝在副本库旁新建 SQLite 文件。社区构建遇到副本库目录时同样拒绝。
- `support-bundle` 不在本 ADR 内。在单成员副本库上它仍按 SQLite 找 `gpuworks.db` 并报库不存在，不会新建文件。用户 2026-12-02 决定另开工单，即 GWKS-653。
- 体验环境在带集群运行时的构建里会先用 SQLite 建库，然后被 `serve` 以 `SQLiteConversionRequiredError` 拒绝，起不来。它的数据目录里起初没有副本库，决策 2 的拒绝管不到它，本 ADR 不改变它的表现，另开工单 GWKS-654。
- ADR 0093「后果」第 1 条列出的缺口（维护命令只按 SQLite 打开数据库）由本 ADR 关闭；第 2、3 条（两种升级快照）另行处理。在它们都解决之前，普通单机的发行构建仍不能换成带集群运行时的构建。

## 实施状态

已实施：`app.ServingBackend`、`store.OpenMaintenance`、`store.CheckMaintenanceDatabase`、`store.ReadPluginMarkersWith`、`store.ReadUninstallInventoryWith`、`store.OpenWith` 里的拒绝、决策 7 的错误类型、数据库进程的降权（`cluster.HelperAccount`、`DatabaseConfig.RunAs`）、`uninstallcheck.Item` 的 `code` 字段与 `messages` 里的三个码，以及决策 1 到 9 的命令行路径。

此后（GWKS-653）`support-bundle` 也经决策 2 的入口按服务后端打开主库，「后果」里说它仍报库不存在的那一条不再成立：副本库打不开（服务在跑、属主不符等）时，它只收集文件与日志，`db/` 标为读取失败并写明原因，不在副本库旁新建任何文件。
