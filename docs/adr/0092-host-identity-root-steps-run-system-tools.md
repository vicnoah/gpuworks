# ADR 0092: 主机身份的 root 启动前步骤只运行系统工具，不执行 server 二进制

日期：2026-12-01 · 状态：已接受

## 背景

管理 server 的[主机身份](../dev/extensions.md#管理-server-的主机身份)要用系统 UUID 与主板序列号。Linux 内核只让 root 读它们（`/sys/class/dmi/id/product_uuid`、`board_serial` 都是 0400 root），而 server 以服务账户运行。此前核心安装钩子写的 systemd drop-in 让 systemd 每次启动前以 root（`ExecStartPre=-+`）执行放在 drop-in 旁边、只有 root 能改的 server 二进制副本 `host-identity-exec`，由它读出这两项，写进 `/run/gpuworks/host-identity.json`。这有两个问题：

- 每次启动 root 都执行整个 server 二进制，只为读两个短文件。要保证服务账户换不掉这个副本，安装时还得以 root 发布它，并检查整条路径的所有者、权限与 ACL；这些代码本身也以 root 运行，同样要审。
- 两项事实要经过一个自定义格式的结果文件转手。结果文件可不可信取决于写它的代码和所在目录的权限，格式还得跨版本保持兼容。

## 决策

1. **root 步骤只运行固定路径上的系统工具。** 主机身份 drop-in 只用 coreutils 的 `/usr/bin/install` 与 `/bin/rm`，依次是：`install -d -m 0755 -o root -g root /run/gpuworks`；`rm -rf /run/gpuworks/host-identity.gpuworks.service`；`install -d -m 0755 -o root -g root /run/gpuworks/host-identity.gpuworks.service`；之后每个 root 才能读的源文件一步，`install -m 0440 -o root -g <服务组> <源> /run/gpuworks/host-identity.gpuworks.service/<名>`。`/run/gpuworks/host-identity.gpuworks.service` 是 `gpuworks.service` 自己的副本目录（决策 8）。每一步都带 `-+`：`+` 只给这一步 root 权限，`-` 让它失败时 server 照常启动。完整内容见[控制面安装布局](../reference/install-layout.md#systemd-单元)。
2. **一个源文件一个副本，原样复制。** 只复制 server 读的两个文件，由读取方按读源文件的规则规范化。源路径与副本的文件名只写在 `hostidentity.RootOnlyFiles` 一处，drop-in 由它渲染。同目录里 `product_serial`、`chassis_serial` 也只有 root 能读，但 server 不读，所以不复制。
3. **服务账户能读副本，不能改。** 副本属 root、组为服务组、0440；`/run/gpuworks` 和单元的副本目录都属 root、0755。服务账户能进入目录、读副本，但改写、替换、删除不了副本，也放不进别的文件。每次启动时先把 `/run/gpuworks` 按这个属主和权限创建，已存在则改回来，从这一步起只有 root 能在里面增删改名；再删掉本单元副本目录处原有的东西，然后重新建这个目录。`/run/gpuworks` 若不是 gpuworks 建的（服务账户曾拥有它），里面可能有服务账户放的符号链接或它自己的目录和文件：`rm` 删掉符号链接本身、不跟随，删掉整个旧目录，所以 root 不会改动链接指向的目录，旧目录里伪造的副本（包括本机没有源文件、复制失败的那一项）也不会留下。两级目录都不受单元 `UMask=` 影响。`install` 先删掉目标再用 `O_EXCL` 新建，所以目标处原有的文件或符号链接都会被替换，不会被跟随。
4. **缺了就是未知。** 硬件没有某个源文件时，那一步失败并被忽略，这一项未知。
5. **读取顺序与可信条件。** `hostidentity.Load` 依次用直接读到的值、副本、旧版的 `host-identity.json`；直接读到的值永远优先，`MachineID` 与 `RootFSUUID` 只来自直接读取。副本和 `host-identity.json` 只在只有 root 能放到那里时才用：它是普通文件，它和从 `/run/gpuworks` 到它的每一级目录都属 root、组和其他人都不可写；不满足时当作不存在。新 drop-in 不再写 `host-identity.json`，也不删除它（见取舍），所以服务账户曾拥有 `/run/gpuworks` 时在那里伪造的文件由这条规则排除；旧版写入器写的文件属 root、0440，仍然可用。
6. **删除旧机制。** 删除 `gpuworks host-identity` 子命令、发布受保护副本的代码和写结果文件的代码。安装与升级钩子先写入新 drop-in，再删除旧的 `host-identity-exec`；卸载时删除 drop-in 和它。
7. **规则适用于所有安装钩子。** 钩子写进单元、由 systemd 以 root 执行的步骤只运行固定路径上的系统工具，不执行 `Layout.Binary()`，也不执行服务账户能改的其他程序或路径（`selfinstall.WriteDropIn`，[扩展点](../dev/extensions.md#组合方式)）。
8. **每个单元一个副本目录，server 启动时读一次。** 副本目录是 `/run/gpuworks/host-identity.<单元全名>`（`hostidentity.CopyDirOf`），直接放在 `/run/gpuworks` 里。核心只给自己的 `gpuworks.service` 渲染这个 drop-in（它不是模板单元），渲染时把单元名直接写进去，不用 systemd 的 specifier：副本目录是 `/run/gpuworks/host-identity.gpuworks.service`，同一个 drop-in 用 `Environment=GPUWORKS_HOST_IDENTITY_DIR=/run/gpuworks/host-identity.gpuworks.service` 告诉 server 读哪一个。drop-in 里没有任何要 systemd 展开、反转义或去引号的内容，所以步骤建的目录和 `Environment=` 说的目录不依赖各版本 systemd 展开 specifier 与还原转义的先后（麒麟 V10、UOS 20 这类系统带的 systemd 较旧），`rm -rf` 删的只是这一个目录。`hostidentity.CopyDirFrom` 只接受 `/run/gpuworks` 里这种形式的一级目录（单元名非空，不含 `/` 和 NUL），没有设置或不合规时用 `gpuworks.service` 的目录（例如运维在单元之外执行的命令）。目录仍按单元分开：以后另一个单元有了自己的 drop-in，就用自己的目录，单元之间除 `/run/gpuworks` 外不共用目录，`/run/gpuworks` 每个单元都按同样的属主和权限建，谁也不删、不重建别人的副本，服务组不同或同时启动都互不影响。server 在 `serve` 一开始就读一次主机身份（`hostidentity.Local`），之后整个进程都用这次读到的值，副本后来被删掉或重建也拿不走它。选哪个目录不决定副本可不可信，可信条件仍是决策 5。
9. **不再检查扩展 ACL，这是一项放宽。** 旧写入器拒收带扩展 ACL 的目录；读取方只查属主和权限位，不查 ACL。放宽的理由是这项检查现在挡不住任何东西：
   - 写：目录或文件有扩展 ACL 时，权限位里组的三位就是 ACL 的 mask，具名用户和组的写权限都要经过它。`install -d -m 0755` 把 mask 设成 `r-x`，所以 ACL 给不了写权限；就算给了，组位可写，读取方也会拒收。
   - 读：旧写入器先建 0600 的文件再 `chmod` 成 0440，`chmod` 重新打开 mask，目录的默认 ACL 继承来的具名读权限就会生效，所以它要查 ACL。`install` 复制时把副本的 ACL 设成恰好 0440，不留扩展项：`/run/gpuworks` 带着服务账户以前设的默认 ACL 时，新建的副本目录继承了它，副本本身却没有扩展项（coreutils 9.4 实测）。这种目录上的 ACL 至多让别人列出目录，读不了副本。
   - 随旧写入器一起删除的还有它拒收扩展 ACL 的用例（`TestWriteRefusesDirectoryACLsBeforePublishingRawFacts`，原先 CI 以 root 运行）；`TestHostIdentityDropInAsRoot` 不设 ACL，上面两点只在 coreutils 9.4 上以 root 手工核对过。
   - 收回条件：如果某个受支持系统上的 `install` 复制后在副本上留下扩展 ACL 项，或给副本目录的 mask 留下写权限，就在读取方恢复检查，拒收带扩展 ACL 的副本与目录。

## 扩展等级

本 ADR 不开放新东西：drop-in 的内容只由核心渲染，钩子的接口不变。

## 取舍

- **系统工具与受保护的 server 二进制副本：** 副本能在 root 下规范化数值、写一个带版本的文件、检查目录 ACL；代价是 root 每次启动都执行整个 server，还要维护发布与检查副本的代码。`install` 由发行版维护，只做一件事。规范化挪到读取方，读取方本来就要规范化直接读到的值。
- **`install` 与 `cp`、`chown`、`chmod` 组合：** `cp` 写到已有的符号链接上会跟随它，三条命令之间还存在属主或权限不对的中间状态。`install` 一步完成创建、属主与权限，并且先删掉目标。
- **每个源一个副本与一个汇总文件：** 汇总需要一个程序来写。一个源对应一个副本，用一条通用命令就行，缺了哪个就只少哪一项。
- **`install -d` 与 systemd 的 `RuntimeDirectory=`：** `RuntimeDirectory=` 建的目录属于服务账户，服务账户能在里面删除、改名、新建，副本就能被伪造。
- **读取方检查属主与新 drop-in 删除 `host-identity.json`：** 删除只在新 drop-in 运行过之后才起作用。新二进制配旧 drop-in（控制台升级之后）时，旧写入器遇到属主不对的 `/run/gpuworks` 会拒绝写入，伪造的文件原样留着；同机还没升级的另一个安装仍靠旧 drop-in 写这个文件、由旧 server 读取，新单元每次启动都删掉它，那边就读不到。`rm -rf` 与服务账户还在运行的进程竞争时也可能失败，旧目录里的文件留下来。读取方的检查对这几种情况都成立，不依赖哪一份 drop-in 运行过。
- **每个单元直接放在 `/run/gpuworks` 里的目录与共用目录下的子目录（`/run/gpuworks/host-identity/<单元>/`）：** 共用的上级目录谁也不能删掉重建，只能 `install -d`；但 `install -d` 遇到那里的符号链接会跟随它，把链接指向的目录改成 root、0755（实测），之后 `rm -rf <上级>/<单元>` 还会穿过链接删东西。要先删掉链接又不删目录，只能加一步 `rm -f`，它在每次正常启动时都失败，诊断时就看不出真正失败的那一步。直接放在 `/run/gpuworks` 里，单元之间除了它没有共用目录，步骤数也不变。
- **渲染时写入单元名与 systemd 的 `%n`：** `%n` 能让模板单元的每个实例各有一个目录，但 `Environment=` 与各步骤里先展开 specifier 还是先还原转义，各版本 systemd 未必一样，只在 systemd 255 上验证过；两处对不上时，server 读的目录不是步骤建的那个，这两项就静默变成未知。核心的 drop-in 只用于不是模板的 `gpuworks.service`，写入单元名没有代价。
- **systemd 的 `LoadCredential=`：** 它让 systemd 以 root 读文件、只交给这个服务，效果正合适，但 systemd 247 才有，麒麟 V10、UOS 20 这类系统带的版本更旧。

## 后果

- root 执行的只有 `/usr/bin/install` 与 `/bin/rm`。受支持的发行版都在这两个路径提供它们：`install` 在 `/usr/bin`（合并 `/usr` 的系统上 `/bin/install` 是同一个文件），单元自己的 `ExecStartPre=/usr/bin/test` 也依赖同一个目录；`rm` 在没有合并 `/usr` 的系统上（Debian 11 和更早装的 Ubuntu、Alpine 的 busybox）只在 `/bin`，合并 `/usr` 的系统上 `/bin` 链接到 `/usr/bin`，所以用 `/bin/rm`。主机上没有 `install` 时，这两项未知，journal 里只有 systemd 记下的步骤失败（"failed (ignored)"），诊断见[控制面安装布局](../reference/install-layout.md#systemd-单元)。
- sysfs 文件报告的大小是 4096，`install` 复制的是读到的实际内容（实测 `product_uuid` 37 字节）。
- 旧 drop-in 只在本版本或更新版本以 root 执行命令行 `install` 或 `upgrade` 时才会被换掉：控制台升级不执行钩子，命令行 `upgrade` 执行的是正在运行的那个二进制的钩子。在那之前 root 仍执行旧副本，server 仍从 `host-identity.json` 补这两项。
- 降级到本版本之前的版本后，旧 server 只读 `host-identity.json`，新 drop-in 不写这个文件；用那个版本以 root 再执行一次 `gpuworks install`，就能换回它自己的 drop-in。
- 副本目录按单元分开，副本的组就是这个单元的服务组；核心的 drop-in 只写 `gpuworks.service` 的目录，不碰同机其他单元的目录。原来共用 `host-identity.json` 时，组由最后启动的单元决定。
- server 只在启动时读一次副本：运维在 server 运行期间修好了缺失的副本（例如补装 coreutils），要重启服务才生效，而重启本来就会重新复制。
- 卸载不删除副本：只有 root 和该单元的服务组能读，`/run` 重启后清空，单元下次启动也会重建。
- 不再检查扩展 ACL，这是放宽，理由与收回条件见决策 9。

## 实施状态

已实施：drop-in 的渲染与安装钩子（`internal/server/cli/host_identity.go`）、读取（`internal/server/hostidentity`）、server 启动时读一次（`internal/server/cli/main.go`）、删除旧机制，以及以 root 执行这些步骤并检查服务账户权限的用例（`TestHostIdentityDropInAsRoot`，包括另一个单元、另一个服务组的副本目录不受影响；它按空白切分步骤来执行，不经过 systemd 自己的分词，也不在各版本 systemd 上运行）。两个 CI 都以 root、严格模式（`GPUWORKS_TEST_STRICT=1`，没有 root 就失败而不是跳过）运行它：GitLab 的 `core-test` 作业本身以 root 运行；GitHub 的 `test` 作业在第 1 个分片由 runner 账户编译测试二进制，再用 `sudo` 运行。
