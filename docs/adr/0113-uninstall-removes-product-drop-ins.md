# ADR 0113: 卸载认得产品自己写的 drop-in：按声明的文件名删掉，其余 `.conf` 照旧拒绝

日期：2026-12-03 · 状态：已接受，已实施。补充 [ADR 0070](0070-extension-tiers-and-edition-boundary.md) 决策 2 的安装钩子（`cli.Options` 传入、`selfinstall.InstallHook`）与 [ADR 0092](0092-host-identity-root-steps-run-system-tools.md) 决策 7 的钩子写 drop-in 规则；与 [ADR 0112](0112-server-unit-kill-mode-mixed.md) 的 `kill-mode.conf` 一起生效。修复 GWKS-610。产品负责人 2026-12-03 确定四点：被改过的产品 drop-in 卸载时删除并在计划里列出（决策 5）；开源 v26.12.0 同样受影响，工单范围扩大，修复回合到 26.12.1（后果）；`uninstall` 从此拒绝集群成员，加入失败留下 `.join` 标记的主机只给手工步骤，移除成员的命令归 GWKS-453（决策 8）；不涉及身份的操作者覆盖（如 `LimitNOFILE=`）照旧挡住卸载，拒绝时逐个列出文件（不做的事第一条）。

## 背景

`gpuworks uninstall` 要先确认 `gpuworks.service` 属于本安装才删它：基础单元只有一行 `ExecStart=<dir>/gpuworks serve --config <dir>/server.yaml`，服务账户取自它的 `User=`（`selfinstall/uninstall_paths.go` 的 `validateUninstallUnit`，`installation.go` 的 `unitUser`）。drop-in 能改掉这些设置，所以 `CheckUninstallServiceOverrides`（`selfinstall/uninstall_service.go:14-58`）在 systemd 的所有搜索路径与前缀目录里只要见到一个不以 `.` 开头的 `.conf` 就拒绝：`cannot establish service ownership with systemd overrides in …; inspect them before uninstalling`。它分不出 drop-in 是谁写的。

产品自己就写 drop-in：

| drop-in | 谁写 | 写在哪个单元旁 | 从哪个版本起 |
|---|---|---|---|
| `host-identity.conf` | 开源核心安装钩子 `hostIdentityHook`（`internal/server/cli/host_identity.go`），命令行 `install`、`upgrade` | `gpuworks.service.d/` | 2026-11-19（8c73eac04），v26.12.0 已带；内容在 ADR 0092 改过一次。v26.12.0 的 drop-in 执行同目录里的 `host-identity-exec` |
| `license-host-identity.conf` | 企业版 `license.HostIdentityHook`（`install`、`upgrade`）；`cluster install`、`cluster upgrade` 给每个成员写同一份 | 单机 `gpuworks.service.d/`；成员 `gpuworks-cluster-<hash>.service.d/` | 企业版已发布 |
| `kill-mode.conf`（`selfinstall.KillModeDropIn`） | 企业版 `cluster upgrade`，每台成员停服之前（ADR 0112 决策 6） | `gpuworks-cluster-<hash>.service.d/` | 企业版进行中，单机不写 |

两个仓库里再没有别的代码往 server 单元旁写 drop-in（agent 写的是 `docker.service.d/zz-gpuworks-proxy.conf`，与 server 单元无关）。

于是 systemd 方式安装的 server 都卸载不掉：

- 工单写的是企业版，但开源版同样如此。核心钩子写的 `host-identity.conf` 就在 `gpuworks.service.d/` 里，`CheckUninstallServiceOverrides` 照样拒绝（本 ADR 起草时用临时目录核对过）。v26.12.0 以来，systemd 方式的开源安装都受影响。
- 现有用例没发现它：`hooks_test.go` 的卸载夹具只记录 `tee`、`rm` 命令，drop-in 从未真正出现在磁盘上，检查自然通过。这正是开发规约里「宽松的 stub」。另外，`validateUninstall` 扫描的是真实的 `/etc`、`/run`（`uninstall_paths.go:53`），用例无法往里面放文件。
- 安装布局文档写着「卸载只删除 `host-identity.conf` 与旧版的 `host-identity-exec`，保留其他 drop-in」，与实际行为不符。
- 企业版 `scripts/check_server_unit_kill_mode.sh`（ADR 0112 的真实 systemd 用例）在清理时手工删 drop-in 目录，原因正是 `uninstall` 会拒绝。

集群成员另有一个缺口：`install`（停服步骤）、`upgrade`、`restart`、`stop` 都调用 `refuseClusterMember`（`selfinstall/cluster_member.go`），`uninstall` 不调用。成员的单元是 `gpuworks-cluster-<hash>.service`，不是 `gpuworks.service`，所以对成员目录执行 `uninstall` 时，`readInstallation` 找不到单元，把它当作独立运行（nohup）的安装往下走。企业版也没有移除成员的命令。

根因是架构上的：核心不知道哪些 drop-in 是产品写的。工单提议两种办法，钩子声明文件名，或者把文件名记进安装记录。

## 决策

1. **产品的 drop-in 名在代码里声明，不另做记录；单机与成员各一个集合。**
   - `selfinstall` 新增接口 `DropInOwner`，方法是 `DropIns() []string`，与 `ServiceGroups` 同一种写法。写 drop-in 的一方列出自己为 server 单元写过的每一个名字（不带 `.conf`）。
   - 名字一旦写过就一直声明，包括以后不再写的名字，这样后来的版本仍然认得前面版本留下的文件。
   - **单机集合**用于 `gpuworks.service.d/`：核心钩子的 `host-identity`，加上本构建各安装钩子声明的名字（企业版 `license-host-identity`）。
   - **成员集合**用于 `gpuworks-cluster-<hash>.service.d/`：`kill-mode`（新增常量 `selfinstall.KillModeDropInName`，与 `KillModeDropIn` 放在一起），加上企业版 `clustercli` 声明的名字（`license-host-identity`）。成员单元旁只有企业版的集群命令写，所以由它定义这个集合；核心只提供常量与检查函数。`kill-mode` 不在单机集合里：单机从不写它。
   - **写入时就核对名字。** `selfinstall.WriteDropIn` 改为接受写入方（`DropInOwner`），名字不在写入方的 `DropIns()` 里时报错，不执行任何命令。忘了声明的钩子在 `install` 时就失败，不会拖到卸载时才发现。企业版 `clusterWriteDropIn` 改为接受名字而不是路径，路径由成员目录与名字拼出，名字同样核对成员集合。
   - 不写进安装记录：`installation` 的约定是「安装状态从机器上读，不重复记录」（`selfinstall/installation.go:27-29`），而且单机没有可以加字段的安装记录。另外，`cluster upgrade` 在成员上写的 drop-in 并不经过单机的安装流程。
2. **产品 drop-in 的内容只能用一份封闭的允许清单（`selfinstall.CheckDropInContent`）。**
   - 解析按 systemd 的语法：去掉注释行（`#`、`;` 开头）与空行，等号两侧可以有空白，行尾反斜杠续行先接起来，键名整个比较。
   - 只允许：
     - 节头 `[Service]`，其他节一律不允许；
     - `ExecStartPre=`（产品的启动前步骤；`ExecStart=`、`ExecStartPost=` 都不在清单里）；
     - `KillMode=`；
     - `Environment=`：按 systemd 的引号规则拆成单词，一行可以有多个赋值，每个单词都必须是 `名=值`，名字不能是 `GPUWORKS_DATA_DIR`、`GPUWORKS_ADDR`、`GPUWORKS_TRUSTED_PROXIES`。这三个是 `serve` 在没有 `server.yaml` 时从环境读的设置（`cli/server_config.go` 的 `applyLegacyEnv`），旧版单元靠它们指明数据目录；以后 `serve` 再从环境读别的设置，就把它加进来。
   - 其余一律拒绝，包括 `User=`、`Group=`、`DynamicUser=`、`EnvironmentFile=`、`PassEnvironment=`、`RootDirectory=`、`RootImage=`、`BindPaths=`、`BindReadOnlyPaths=`，以及引号不配对等解析不了的行。清单之外的东西都当作可能改变单元运行什么、以谁运行、读哪份数据。
   - 产品写过的内容都在清单内：ADR 0092 之前（含 v26.12.0）的核心 drop-in 只有 `ExecStartPre=`；ADR 0092 之后的核心与企业版 drop-in 多一行 `Environment=…_HOST_IDENTITY_DIR=…`；`kill-mode.conf` 只有 `KillMode=mixed`。企业版更早的版本执行 `license-host-identity --write` 的那一份，也只有 `ExecStartPre=`。
   - 实施说明（2026-12-03）：
     - `Environment=` 的值里允许 `%n`，其他 `%`（包括 `%%`）与反斜杠一律拒绝。企业版自 2026-12-02 起写的 `license-host-identity.conf` 用 `%n` 指明单元自己的副本目录（`Environment=GPUWORKS_EE_HOST_IDENTITY_DIR=/run/gpuworks-ee/host-identity.%n`），拒绝它就违反决策 6。`%n` 展开成单元名，不含空白、引号或 `=`，改变不了拆词结果；变量名仍只能是字母、数字和下划线，`%n` 进不了名字。
     - 行的读法与 systemd 255 不同的写法一律拒绝，不去模仿：含 NUL、不属于 `\r\n` 的单独 `\r`（systemd 在这两处结束一行），行尾两个或更多反斜杠（systemd 把偶数个读成转义，不算续行），以及行尾反斜杠后面还有空格或制表符（systemd 只在最后一个字符是反斜杠时续行）。这四种都在 systemd 255.4 上核对过，产品不写。
   - `WriteDropIn` 与企业版 `clusterWriteDropIn` 写入前都调用它。这是钩子写 drop-in 的第二条规则，排在 ADR 0092 决策 7「root 步骤只运行系统工具」之后。
3. **卸载怎样认 `.conf`。** `CheckUninstallServiceOverrides` 增加参数，传入单机集合，按下面的规则逐个判断 `.conf`（以 `.` 开头的文件照旧忽略）：
   - **单元自己的 drop-in 目录**按清理后的路径定义：`filepath.Clean(<单元文件所在目录>/<单元名>.d)`。搜索路径与它清理后相同的，只算这一个目录：默认搜索清单里的 `/etc/systemd/system` 就是单元所在目录，今天被扫了两遍（`uninstall_service.go:25`），去掉重复。
   - 在这个目录里，名字属于单机集合、内容通过决策 2 的清单的，是产品的 drop-in，不算覆盖。
   - 名字属于集合、内容不在清单里的：拒绝。错误写明文件名和第一个不允许的行。
   - 其余每个 `.conf` 照旧拒绝：这个目录里不在集合中的名字，以及其他搜索路径（`/run/systemd/system`、`/usr/lib/systemd/system` 等）和前缀目录（`service.d`）里的任何 `.conf`，同名也一样。产品只往单元旁边的那个目录写。
   - 错误逐个列出被拒的文件，不再只给目录。
   - 搜索路径改为由 `Installer` 注入，默认是 systemd 的标准路径，用例传入临时目录。
   - 公网入口单元（`uninstallExposeUnitOwned`）传入空集合，行为不变。
4. **删除的时机与顺序。**
   - `RemoveUnit`（`disable` → 删除单元文件 → `daemon-reload`，`service.go:55-66`）**成功之后**，才逐个删除单元自己目录里属于产品的 drop-in。`RemoveUnit` 失败时，卸载按今天的做法只写回单元文件（`uninstall.go:183-192`），drop-in 一个都没动，写回的单元下次启动时仍带着它们，企业版的指纹不会缺 DMI 两项。
   - 然后执行钩子的 `Uninstall`（`runUninstallHooks`）。核心钩子在这里删除 v26.12.0 留在同一目录里的 `host-identity-exec`。
   - 最后，目录空了就删除目录；还有别的文件时保留目录，写进报告的 `kept`。`rmdir` 放在钩子之后，是因为 v26.12.0 的安装在钩子运行之前目录里还有 `host-identity-exec`。
   - 预览（`--dry-run`）与确认前的计划逐个列出这些 drop-in，归在 `remove:` 下。
   - 钩子对这些文件的 `RemoveDropIn` 变成空操作，但不必改动。
5. **内容被改过也删，不与预期内容比对。**
   - 不比对的原因有三：内容随版本变（ADR 0092 改过一次）；内容随主机事实变（服务组、成员 SSH 用户的主组）；控制台升级不执行钩子，磁盘上常常还是更早版本写的那份。比对会正好把 GWKS-610 涉及的存量安装挡住。
   - 被改过的产品 drop-in 也删：命令行 `install` 与 `upgrade` 每次都会整份覆盖它，安装布局文档本来就要求「自己的改动请另写 drop-in」。卸载时保留一份升级都不保留的改动，没有意义。
   - 影响归属判断的改动由决策 2 的清单拦下：改动只要超出清单，卸载就拒绝。
6. **存量安装不需要迁移。**
   - 两个集合覆盖了产品写过的全部 drop-in，内容也都在决策 2 的清单内（见决策 2 倒数第二项）。
   - 所以已安装的系统换用含本 ADR 的二进制执行 `uninstall` 就能卸载，不需要先升级、重装或手工删除文件。
7. **降级。**
   - 早于本 ADR 的二进制仍按旧规则拒绝。补救办法：用含本 ADR 的二进制卸载，或者按错误提示自己检查后手工删掉那几个文件。
   - 含本 ADR、但不认识更新版本所加名字的二进制，只拒绝那个文件，并在错误里写明它的路径。
   - 拒绝始终是安全的方向：不认识的名字一律当作覆盖。
8. **`uninstall` 拒绝集群成员，错误里给出手工步骤。**
   - 位置与 `upgrade`（`upgrade.go:89-96`）、`restart`（`restart.go:30-35`）相同：`readInstallation` 与 `adoptLayout` 之后、`uninstallPaths` 与 `validateUninstall` 之前调用 `refuseClusterMember("uninstall")`。`refuseClusterMember` 读 `i.layout.DataDir`，`server.yaml` 把数据目录放在安装目录之外时，只有 `adoptLayout` 之后它才是对的。
   - 移除成员是改变集群成员关系的操作，不是单机卸载能做的事，本 ADR 不提供它。
   - `ClusterMember` 也把未完成的加入（`gpuworks.db.join`）和加入配置（`cluster-enrollment/config.json`）当作成员。加入失败留下标记的主机，从此就再也不能用 `uninstall` 卸载了，所以拒绝信息与[命令行参考](../reference/cli.md#gpuworks-uninstall)写明手工步骤：
     1. 停掉并禁用运行这个安装目录的单元：成员是 `gpuworks-cluster-<安装目录绝对路径 SHA-256 的前 16 个十六进制字符>.service`；加入失败的单机可能仍是 `gpuworks.service`。
     2. 删除单元文件和它的 `.d` 目录，执行 `systemctl daemon-reload`。
     3. 手工删除安装目录，以及 `server.yaml` 指向的、在安装目录之外的数据与日志目录。
     - 这台主机仍是集群里有投票权的成员时，删掉它之后，三成员集群仍有多数，但在成员关系改过来之前，再坏一台就失去多数。移除成员的产品命令归 GWKS-453。
   - 以后的移除成员命令对 `gpuworks-cluster-<hash>.service.d/` 用同一个检查函数和成员集合。
9. **中断后重试：只在单元文件不存在时清理。**
   - 情形：上一次卸载已经删了 `gpuworks.service`，但还没删完 drop-in。
   - 条件有两个，缺一不可：`os.Lstat(UnitPath())` 返回「不存在」，并且 `systemctl show -p LoadState gpuworks` 答 `not-found`。满足时，删除 `<单元目录>/gpuworks.service.d/` 里属于单机集合、内容在清单内的 drop-in，目录空了也删除；不属于产品的 `.conf` 留着，写进 `kept`。
   - `systemctl` 答不出、答别的状态、或主机上没有 systemd 时，什么都不动。
   - 不能按「安装被当作独立运行」来判断。`readInstallation` 在单元不存在时，和在 `gpuworks.service` 运行的是另一个安装目录的二进制时（`installation.go:69-71` 的 `unitRuns`），都把安装算作 nohup。按后者清理，会删掉另一个安装（例如 `/opt/gpuworks` 下正在运行的那个）的 `host-identity.conf` 与 `license-host-identity.conf`。
10. **企业版改动。**
    - `license.HostIdentityHook` 实现 `DropIns()`，返回 `license-host-identity`，并按新签名调用 `WriteDropIn`。
    - `clustercli` 声明成员集合；`clusterWriteDropIn(ctx, dir, name, content)` 核对名字与内容（决策 1、2）。`cluster_upgrade_drop_ins.go` 用 `selfinstall.KillModeDropInName`，不再写字面量 `"kill-mode.conf"`。
    - 后续：`scripts/check_server_unit_kill_mode.sh` 的清理里手工删 drop-in 目录的兜底，只是因为 `uninstall` 会拒绝才存在；本 ADR 实施后去掉它，让这个真实 systemd 用例经 `uninstall` 清理。

## 不做的事

- 不改操作者覆盖的保护：任何不是产品写的 `.conf` 仍然拒绝卸载，即使它只设了 `LimitNOFILE=` 这类与归属无关的项，拒绝时逐个列出文件。产品负责人 2026-12-03 确定保持这条保护，不放宽到「只拒绝改变归属设置的覆盖」。
- 不在 drop-in 里加签名或哈希标记，也不写安装记录（见取舍）。
- 不提供移除集群成员的命令（决策 8），它归 GWKS-453。
- 不改 agent 卸载对 `gpuworks-agent.service.d/` 的同类检查：agent 不往自己的单元旁写 drop-in，那里的 `.conf` 都是操作者的。
- 不删 `/run/gpuworks*/host-identity.*` 里的副本，照旧留到重启（ADR 0092 后果）。
- 不改 launchd 与独立运行模式：这两种模式没有单元目录，钩子本来就不写 drop-in。

## 取舍

- **代码声明与安装记录。** 写进记录要多一份数据，还要处理「记录与磁盘不一致」。成员上的 drop-in 由 `cluster upgrade` 经 SSH 写，记录得跟着写到每台成员；存量安装也没有记录，仍然要一条按名字认定的迁移规则。代码声明不需要迁移：二进制里本来就有这些名字。代价是降级到不认识某个名字的二进制时会拒绝（决策 7），而这是安全方向。
- **文件自带标记（首行注释写名字与内容的 sha256）与按名字认定。** 标记能识别内容是否被改过，但对存量的无标记文件仍需要按名字认定的迁移规则。命令行升级执行的是旧二进制的钩子，控制台升级不执行钩子，所以无标记文件会长期存在。识别改动本身也没有用处：升级本来就覆盖改动（决策 5）。
- **与预期内容逐字比对与允许清单。** 比对挡住的恰好是控制台升级过、内容来自更早版本的存量安装。允许清单只看内容能做什么。
- **允许清单与禁止清单。** 禁止清单要列全所有能改变运行内容、运行账户与数据位置的设置（`EnvironmentFile=`、`RootDirectory=`、`BindPaths=` 等），漏一个就会放过一个；允许清单漏掉的只会多拒绝一次，而产品写的内容只用到四种行。
- **被改过的产品 drop-in：删除与拒绝。** 拒绝会让操作者面对一个产品自己写的文件，却不知道该怎么处理；而下一次升级照样会覆盖它。删除之前，计划里逐个列出这些路径，交互卸载要确认后才执行。
- **只认单元旁边的目录与认所有搜索路径。** 产品只写 `<单元目录>/<单元>.service.d/`。出现在 `/run/systemd/system` 等处的同名文件不是产品写的，可能是从产品文件复制来、准备修改的，按覆盖处理。
- **在写入时核对名字与只在卸载时核对。** 只在卸载时核对，一个忘了声明的钩子要等到有人卸载才暴露，那时已经装出去了；写入时核对，第一次 `install` 的用例就会失败。

## 验证

- **开源单元用例**（默认构建，`selfinstall` 与 `cli`）：
  - 夹具要真的落盘：卸载用例的执行器对临时单元目录真正执行 `mkdir`、`tee`、`rm`、`rmdir`，drop-in 出现在磁盘上；搜索路径注入临时目录，不读真实的 `/etc`、`/run`。先用改动前的代码跑一次，确认它复现 `cannot establish service ownership`。
  - 用例经 `cli` 的 `Options.installHooks`（`plugin_host_setup.go:250`）装配钩子，用真实的 `hostIdentityHook`，不另写假钩子。
  - 带核心 `host-identity.conf` 的 systemd 安装能卸载：一份现行内容；一份 v26.12.0 内容，同目录里还有 `host-identity-exec`。两种情况下单元、drop-in、`host-identity-exec` 与目录都被删除，`removed` 里逐个列出。
  - 声明了 `license-host-identity` 的钩子：它的文件被删除；用未声明的名字调用 `WriteDropIn` 时报错，不执行任何命令。
  - `kill-mode.conf` 出现在 `gpuworks.service.d/` 里：拒绝（不在单机集合里）。
  - 同目录里另有 `override.conf`：拒绝，什么都没删，单元还在。
  - 允许清单：产品名字的文件里出现 `ExecStart=`、带空白的 `User =`、续行写法的 `Group=`、`Environment="GPUWORKS_DATA_DIR=/x"`、`Environment=A=1 GPUWORKS_ADDR=:1`、`EnvironmentFile=`、`PassEnvironment=`、`BindPaths=`、`[Unit]` 节、引号不配对的行，都拒绝，错误写出那一行。现行与历史上的四种产品内容都通过。
  - 同名文件放在其他搜索路径：拒绝；单元所在目录在搜索清单里重复出现时只扫一遍。
  - 产品 drop-in 被追加了一行 `Environment=FOO=1`：删除，并在计划里列出。
  - `daemon-reload` 失败：单元文件被写回，所有 drop-in 原样还在，`host-identity-exec` 也在。
  - 中断重试：单元文件不存在且 `LoadState=not-found` 时，产品 drop-in 被删除，外来 `.conf` 留下并写进 `kept`；`systemctl` 失败或答 `loaded` 时什么都不动；`gpuworks.service` 运行的是另一个目录的二进制时，它的 drop-in 原样还在。
  - `--dry-run` 不改动任何东西，报告里列出将要删除的 drop-in。
  - 集群成员：数据目录经 `server.yaml` 放在安装目录之外，对这个安装执行 `uninstall` 返回 `ErrClusterMember`；只有 `gpuworks.db.join` 标记的安装也一样。两种情况都什么都没改，错误里有手工步骤。
- **`systemctl` 夹具要还原真实行为**（上面的单元用例都用它）：
  - 单元文件不存在、只剩 `<单元>.service.d/` 时，`systemctl show -p LoadState gpuworks` 答 `not-found`（真实 systemd 也是这样，drop-in 目录本身不让单元变成 `loaded`）；
  - `disable` 对不存在的单元报错；
  - `daemon-reload` 可以注入失败，失败时磁盘上的文件保持原样；
  - 没有注入的命令一律报错，不默认成功。
  - 夹具的这些答案由下面真实 systemd 用例里的同一组断言对照：两边答案不一致时，以真实 systemd 为准改夹具。
- **企业仓库**：
  - 卸载往返用 `cmd/gpuworks-ee/options.go:40` 真实装配出来的钩子，断言 `license-host-identity.conf` 与 `host-identity.conf` 都被删除。
  - `clustercli` 断言写入的 drop-in 名都属于成员集合，并且写入之前先执行 `CheckDropInContent`。
  - GWKS-583 的真机场景脚本去掉「先手工删 drop-in」那一步。
- **真实 systemd，开源 CI 自动运行，不新增作业。**
  - 用例 `TestUninstallProductDropInsOnRealSystemd`（`internal/server/cli`），与 `TestHostIdentityDropInAsRoot` 同包。它加入 GitHub 工作流 `test` 作业第 1 分片已有的「Host identity drop-in as root」一步（`.github/workflows/ci.yml:138-143`）：`-test.run` 的正则加上这个用例名，用同一个已编译的 `cli.test`，不新增作业，也不新增步骤。这个作业跑在 `ubuntu-24.04` 虚拟机上，不在容器里，以 `sudo` 执行，1 号进程就是 systemd；虚拟机用完即弃，所以可以直接写 `/etc/systemd/system`。
  - 只在 `GPUWORKS_TEST_REAL_SYSTEMD=1` 时运行，这个变量只在那一步设置。GitLab 的 `core-test` 也以 root 运行，但在容器里，没有 systemd，不设这个变量，用例跳过。设了变量而不是 root、1 号进程不是 systemd（`/run/systemd/system` 不存在）、或者 `gpuworks.service` 已经存在时，用例失败，不跳过。
  - 主用例：用测试编译出的 server 二进制，以真实的 `install --dir <临时目录> --service-user <临时账户> --yes` 在 systemd 下安装，钩子是 `Options.installHooks` 装配的真实钩子；再加一个声明了 `license-host-identity` 的测试钩子，写出第二个产品 drop-in。安装后先断言 `systemctl show -p LoadState -p ActiveState gpuworks` 为 `loaded`、`active`，`gpuworks.service.d/` 里有两个 drop-in。然后执行 `uninstall --dir <临时目录> --purge --yes`。断言：
    - 退出成功；
    - `/etc/systemd/system/gpuworks.service`、`host-identity.conf`、`license-host-identity.conf` 与 `gpuworks.service.d/` 目录都不存在；
    - `systemctl show -p LoadState gpuworks` 为 `not-found`。
  - 对照用例：同样安装，再在 `gpuworks.service.d/` 里放一个只有 `[Service]` 与 `LimitNOFILE=65536` 的 `zz-operator.conf`，执行 `daemon-reload`。`uninstall --purge --yes` 必须失败，错误里有 `zz-operator.conf` 的路径。断言单元仍是 `loaded`，两个产品 drop-in 和操作者的文件都还在，安装目录没被删。这证明用例分得清产品的 drop-in 和操作者的覆盖。对照用例最后由测试自己删掉 `zz-operator.conf`，再卸载一次，留下干净的虚拟机。
  - 对照夹具：安装之前，测试先只建 `/etc/systemd/system/gpuworks.service.d/`、放进一个产品 drop-in，`daemon-reload` 后取 `LoadState`，确认是 `not-found`（夹具在这种状态下的答案，也是决策 9 重试清理的前提），再删掉它、`daemon-reload`。
  - 失败时：`GPUWORKS_KEEP_ON_FAILURE=1` 保留安装与单元，便于登录虚拟机查看；默认在 `t.Cleanup` 里停服、删除单元与目录。
- **企业版**：ADR 0112 的 `check_server_unit_kill_mode.sh` 需要以 systemd 为 1 号进程的主机；企业版流水线的作业都在不带 systemd 的容器里运行（脚本开头第 20-23 行写明），所以它是手工运行的，CI 不调用它。去掉决策 10 说的兜底以后，它的清理经由 `uninstall --purge`，每次手工运行顺带核对企业版的真实卸载。企业版自动覆盖的真实 systemd 用例要等有了带 systemd 的 runner，另立工单。
- **实施 PR 要写明**：哪些用例在真实 systemd 上跑过（GitHub 那一步的作业链接，或手工运行的主机与 systemd 版本），哪些只在夹具上跑过。

## 后果

- systemd 方式安装的开源版与企业版单机都能卸载，存量安装也一样，不需要手工步骤。
- 发布（产品负责人 2026-12-03 确定）：
  - GWKS-610 的范围从企业版扩大到开源版：v26.12.0 起，systemd 方式的开源安装同样卸载不掉。
  - 修复回合到 26.12.1。
  - 在那之前，发行说明给出手工绕过步骤：以 root 删掉 `/etc/systemd/system/gpuworks.service.d/` 里的 `host-identity.conf`（企业版还有 `license-host-identity.conf`），执行 `systemctl daemon-reload`，再执行 `uninstall`。目录里有别的 `.conf` 时，那些是操作者自己的覆盖，先检查再决定是否删除。
- 安装钩子多两条契约：
  - 给 server 单元写 drop-in 的一方要声明名字，否则写入就失败；
  - 内容只能用决策 2 的清单。
  - `hooks.go` 的接口注释与[扩展点](../dev/extensions.md#组合方式)写明这两条。
- 操作者自己的覆盖仍会挡住卸载。错误改为逐个列出文件，便于检查。
- 产品 drop-in 里的手工改动在卸载时被删除，与升级时被覆盖一致。
- `uninstall` 不再对集群成员和加入失败留下标记的主机往下执行，要按手工步骤清理，直到有了移除成员的命令。
- 需要同步修改的文档：
  - [安装布局](../reference/install-layout.md#systemd-单元)的卸载说明；
  - [命令行参考](../reference/cli.md#gpuworks-uninstall)，写明拒绝成员、手工步骤与 drop-in 的处理；
  - 企业版 `install-upgrade-rollback.md`「卸载」一节与 `control-plane-cluster.md`。
