# ADR 0129: 部署自己写的容器参数默认不能取得宿主访问，平台管理员可以在安全设置里放行

日期：2026-12-07 · 状态：已接受（GWKS-578；产品负责人 2026-12-07 决定：默认拒绝，平台管理员可以放行，并合入），已实施

## 背景

部署的 `container_overrides` 有两处由写部署的人直接决定容器怎么跑：`docker_args`（原样追加到 `docker run` / `nerdctl run`）和 `extra_mounts[].host_path`（把宿主机目录挂进容器）。2026-11-23 起 `--privileged` 和 `--pid` 不再被拒绝，只在评估时给出警告（`DOCKER_ARG_PRIVILEGED`、`DOCKER_ARG_SHARED_PID`），v26.12.0 包含这次改动。当时的理由是「部署和模板只由管理员写」。

这个前提不成立：

- 创建、编辑、克隆部署要的是 `deployments.create` / `deployments.update`，成员级别（`internal/server/auth/action_vocabulary.go`），不是管理员。只有模板（`templates.manage`）和设置（`settings.manage`）要求平台管理员。
- [ADR 0085](0085-external-identity-connectors.md) 规定外部身份首次登录时自动建的账号角色是 `user`。外部身份登录启用后，能登录的人都能创建部署。

能创建部署的人因此可以让推理容器以特权运行、进入宿主机的 PID 命名空间，或把 `/etc`、`/var/run/docker.sock` 挂进来。这等于拿到 GPU 节点的 root：读写宿主机磁盘，读同节点其他部署的容器、模型权重和环境变量，读节点上 agent 的凭据。11-23 之前被拒绝的也只有五种字面写法，`--cap-add SYS_ADMIN`、`--security-opt seccomp=unconfined`、`--device /dev/sda`、`--userns=host`、`--volumes-from`，以及 `extra_mounts` 挂 `/etc` 或 docker socket（挂载校验只拦 `/` 和 `..`），一直都能写进来。

## 决策

1. **只判断部署自己写的那一层，按作者判断，不按选项判断。**
   - 判断的是请求里部署自己的 `container_overrides.docker_args` 和 `container_overrides.extra_mounts[].host_path`。这两处的作者是有 `deployments.create` / `deployments.update` 的人，成员就可以。
   - 不判断模板层的 `docker_args`。模板只能由平台管理员导入、克隆、删除（`templates.manage`），内置模板随发布评审。内置模板确实需要其中几项：DeepSeek V4.1 Flash 的档位用 `--security-opt seccomp=unconfined`（引擎用 io_uring 读 Engram 分片，docker 默认的 seccomp 拒绝 `io_uring_setup`），另一个档位用 `--ipc=host`。
   - 不判断平台自己加的参数：计算网络的 RDMA 选项（`--cap-add IPC_LOCK`、RDMA 设备）、Engram 共享内存的 `IPC_LOCK`、`memlock_unlimited`，以及厂商驱动以带类型的 `runtime.DeviceGrant` 授予的加速卡（[接入一个新的加速卡厂商](../dev/add-accelerator-vendor.md)）。它们来自平台的带类型字段，不是谁在字符串里写的。
   - 模板层写了下面任何一项、或者设置已经放行时，评估照样对每一项给出警告（决策 5），只是不拒绝。
   - 因此在默认设置（开关关闭）下，内置的 DeepSeek V4.1 Flash 档位仍能部署，评估只给警告；部署自己写同样的参数则被拒绝。实现用一条测试同时钉住这两点，参数取自内置模板实际发布的 `docker_args`。

2. **`docker_args` 里拒绝的选项是一个封闭集合。** 分类参照 Kubernetes Pod Security Standards 的 Baseline 档，加上 docker 独有的几个等价写法和 nerdctl 独有的选项。值可以写在 `=` 后、同一行空格后或下一项；`--privileged`、`--rootfs` 是开关，只看写在同一项里的值：

   | 选项 | 什么时候拒绝 | 为什么（Baseline 类别） |
   |---|---|---|
   | `--privileged` | 除了 `--privileged=false` | 全部设备、全部能力，不受 seccomp/AppArmor 约束（特权容器） |
   | `--pid` | 任何值（`host`、`container:<名字>`） | 能看到并给宿主机或另一个容器的进程发信号，能读它们的 `/proc/<pid>/environ`（宿主命名空间） |
   | `--ipc` | `host`、`container:<名字>` | 共用宿主机或另一个容器的共享内存与信号量，包括其他部署的 `/dev/shm`（宿主命名空间）。`private`、`shareable`、`none` 不受限；要更大的 `/dev/shm` 用 `shm_bytes` |
   | `--uts`、`--userns`、`--cgroupns` | `host` | 加入宿主机的 UTS、用户、cgroup 命名空间；`--userns=host` 让容器绕过 daemon 的 userns-remap，容器里的 root 就是宿主机 root（宿主命名空间）。推理引擎都用不到 |
   | `--cap-add` | docker 默认能力集合之外的任何能力，以及 `ALL`；大小写和 `CAP_` 前缀不影响判断 | Baseline 只允许 docker 默认的那 13 项（`AUDIT_WRITE`、`CHOWN`、`DAC_OVERRIDE`、`FOWNER`、`FSETID`、`KILL`、`MKNOD`、`NET_BIND_SERVICE`、`SETFCAP`、`SETGID`、`SETPCAP`、`SETUID`、`SYS_CHROOT`）。`SYS_ADMIN` 近于 root，`DAC_READ_SEARCH` 可以用 `open_by_handle_at` 逃出容器，`SYS_PTRACE`、`SYS_MODULE`、`NET_ADMIN` 同理（能力） |
   | `--security-opt` | 除了 `no-new-privileges`（`=true`、`:true` 或不带值） | `seccomp=`、`apparmor=`、`label=`、`systempaths=unconfined` 都会换掉或去掉平台依赖的约束，自定义 profile 还是节点上的文件（seccomp、AppArmor、SELinux、`/proc` 挂载类型） |
   | `--device`、`--device-cgroup-rule` | 任何值 | 把宿主机设备直接交给容器，如 `/dev/sda` 就是宿主机整盘。加速卡由平台按设备授予（宿主路径、特权） |
   | `--sysctl` | Baseline 安全集合之外的键 | Baseline 只允许 `kernel.shm_rmid_forced`、`net.ipv4.ip_local_port_range`、`net.ipv4.ip_unprivileged_port_start`、`net.ipv4.tcp_syncookies`、`net.ipv4.ping_group_range`、`net.ipv4.ip_local_reserved_ports`、`net.ipv4.tcp_keepalive_time`、`net.ipv4.tcp_fin_timeout`、`net.ipv4.tcp_keepalive_intvl`、`net.ipv4.tcp_keepalive_probes`（sysctl） |
   | `--volumes-from` | 任何值 | 挂上另一个容器的全部卷，即同节点其他部署的数据（宿主路径与卷隔离） |
   | `--cgroup-parent` | 任何值 | 容器放到平台的 cgroup 层级之外，绕过 [ADR 0121](0121-container-cpu-and-memory-limits.md) 的上限和计量（隔离） |
   | `--cidfile`、`--label-file`、`--pidfile`（nerdctl） | 任何值 | agent 以 root 调用 docker / nerdctl CLI，这几个选项让它在宿主机上写或读任意路径的文件 |
   | `--rootfs`（nerdctl） | 除了 `--rootfs=false` | 第一个参数不再是镜像，而是宿主机上的目录，直接作为容器的根文件系统；写 `/` 容器的根就是宿主机的根（宿主路径） |
   | `--init-binary`（nerdctl） | 任何值 | 把宿主机上任意路径的文件挂进容器作为 init 进程（宿主路径） |
   | `--log-driver`（nerdctl） | `binary://` 开头的值 | nerdctl 以 root 在宿主机上执行这个路径的程序作为日志驱动（宿主路径） |
   | `--log-opt`（nerdctl） | `log-path=` | json-file 日志驱动在宿主机上的这个路径创建、轮转文件（宿主路径） |

   - 已经被拒绝的不变：`--network`/`--net`、`-v`/`--mount`、`--env-file` 等平台已管的选项，仍按原来的码拒绝，不论设置怎么放。
   - 不在集合里的选项照常接受，例如 `--ulimit`、`--oom-*`、`--cpuset-cpus`、`--user`、`--group-add`、`--tmpfs`、`--add-host`、`--dns*`、`--init`、`--read-only`、`--cap-drop`、`--device-read-bps` 一类只限速的选项。它们不把宿主机或别的部署交给容器；资源压力归 ADR 0121 与宿主机预留（GWKS-292）。
   - nerdctl `run` 的选项逐个核对过，核对结果写在实现 PR 里。以后发现 docker 或 nerdctl 有新的选项能取得宿主访问，就加进同一个分类器和本表，并修订本 ADR。

3. **`extra_mounts` 的宿主路径受保护的目录。** `host_path` 按字面清理后（`path.Clean`，节点上的符号链接不解析），等于、在里面，或者是下面某个目录的上级（比如 `/var`、`/opt`），就拒绝：

   | 目录 | 为什么 |
   |---|---|
   | `/etc` | 宿主机配置：`passwd`/`shadow`、`sudoers`、cron、systemd unit |
   | `/root` | root 的家目录，包括 `.ssh/authorized_keys` |
   | `/boot` | 内核与 initramfs |
   | `/proc`、`/sys` | 宿主机的内核接口，比如写 `/proc/sys/kernel/core_pattern` 就能在宿主机上执行代码 |
   | `/dev` | 宿主机设备 |
   | `/run`、`/var/run` | 运行时的 socket（`docker.sock`、`containerd.sock`，rootless 的 `/run/user/<uid>/docker.sock`）与 systemd |
   | `/var/lib` | 容器运行时（docker、containerd、kubelet）的状态，也就是其他容器的文件系统，以及 agent 的 udocker 状态 |
   | `/usr`、`/bin`、`/sbin`、`/lib`、`/lib32`、`/lib64`、`/libx32` | 宿主机的程序与库，改了就是以 root 执行 |
   | `/opt/gpuworks`（`/opt/gpuworks/models` 及其下面不算） | root 安装的 agent 的状态目录：agent 程序、节点凭据和日志；`models` 是默认的模型目录 |

   - `/` 和带 `..` 的路径与现在一样，无条件拒绝，与设置无关。
   - 这一条只按路径字面判断。节点上有一个指向 `/etc` 的符号链接、agent 装在非标准状态目录、或 `/home/<用户>/.ssh` 这类不在表里的目录，都拦不住，见「取舍」。

4. **放行是平台安全设置里的一个开关，默认关闭。**
   - 安全设置（`store.SecurityPolicy`，`GET`/`PATCH /api/v1/security/settings`，写要 `settings.manage`，即平台管理员）加一个布尔字段 `container_host_access`，默认 `false`。
   - 关闭时，决策 2、3 里的项在创建、编辑、克隆时拒绝，评估作为字段错误报告。打开时全部接受，对每一项给出警告。
   - 开关管所有部署和所有调用方，管理员自己创建也一样。没有按角色豁免：否则同一个部署合不合规，就取决于最后是谁编辑的，成员编辑管理员建的部署会莫名其妙地失败或成功。
   - 只有一个开关，不按类别分。表里每一类单独就足以拿到宿主机，分开开关并不更安全，只会让管理员以为开一类比开全部风险小。
   - 读不到设置时：请求里没有这些项就不读设置；有这些项而设置读取失败，回内部错误（500），不当作「管理员没放行」，也不当作放行。
   - 持久化：这是管理员做出的决定，从现有数据推不出来，所以必须存。它作为一个键加进已有的 `security` 设置值。这个值整体读写，对应唯一的具名类型 `store.SecurityPolicy`，数据库不按其中的字段查询。字段缺失时按零值读，零值就是关闭，所以旧数据不用迁移，加一条旧数据测试。不新增路由。

5. **码与参数（[ADR 0067](0067-runtime-outcomes-as-codes.md)）。**
   - 拒绝：`DOCKER_ARG_HOST_ACCESS_REFUSED`，参数 `arg`（原文那一项）、`option`（选项名）；`MOUNT_HOST_PATH_HOST_ACCESS_REFUSED`，参数 `host_path`、`protected`（命中的受保护目录）。评估把它们分别报在 `container_docker_args` 和 `container_mount_rows` 上，一次列出全部，不只报第一项。创建、编辑和克隆回 400，码与参数同评估。
   - 警告：`DOCKER_ARG_HOST_ACCESS`（`arg`、`option`）和 `MOUNT_HOST_PATH_HOST_ACCESS`（`host_path`、`protected`），给模板层写的项、设置放行后接受的项，以及编辑时沿用的项（决策 6）。
   - `DOCKER_ARG_PRIVILEGED`、`DOCKER_ARG_SHARED_PID` 两个警告由 `DOCKER_ARG_HOST_ACCESS` 取代，不再产生。它们只出现在评估响应里，不落库，读它们的控制台和 server 同版本发布，没有跨版本的读者。
   - 四个码在 `internal/server/messages` 声明，同一改动补 en/zh 文案。文案说明问题和出路：去掉这一项，或请平台管理员在「设置 → 安全」里允许容器取得宿主访问。

6. **已有的部署和升级。**
   - 已存的行不重新校验（[ADR 0114](0114-management-request-body-contract.md) 决策 6）。已经带着这些项的部署照常运行；重启、唤醒、扩缩、节点替换、休眠都按存下的启动配置执行，不再判断。在运行时拒绝，会让升级直接停掉在跑的推理，而操作员什么都没做。拒绝只发生在写入时。
   - 编辑（`PUT /api/v1/deployments/{id}` 及其评估预览）可以保留存量行里已经有的项，比较时按含义（选项名加规范化的值，挂载按清理后的路径），写法换了也算同一项；新加的项按决策 4 判断；删掉总是可以。保留的项在预览里给出警告。反过来要求「编辑时必须先删掉」也挡不住什么：部署本来就带着这些项在跑，这样做只会把和它无关的编辑（换模型参数、改健康检查）挡在门外。
   - 克隆（`POST /api/v1/deployments/{id}/clone`）建的是新部署，原部署的行里有这些项而设置关闭时拒绝。现在克隆直接复制行、不经过创建的校验，所以要在这里单独判断。
   - 「部署导出为模板」本身只是读；要导入成模板仍然需要 `templates.manage`，导入后属于模板层，只警告。
   - 升级说明写明：升级后开关为关闭；已有部署不受影响，但成员不能再新建或克隆这类部署；要继续允许，由平台管理员打开开关。
   - 控制面集群滚动升级期间，还没升级的成员接到的写请求不做这项判断。窗口只有滚动升级那么长，不另做处理。

7. **规则由 server 判断，控制台只负责显示。** 分类器是 `internal/server/deploy` 里的纯函数，创建、评估、编辑、克隆都调用 `internal/server/deployment` 里同一个入口，编辑的 api 处理函数只做调用。宿主访问的分类器与已管选项的校验（`ValidateDockerArgs`）是两个函数：后者仍由部署层和模板层（inferencecatalog）共用，一层拒绝的另一层也拒绝；模板层只用前者产生警告，不拒绝。控制台不保存选项清单：部署表单显示 server 返回的字段错误和警告，安全设置页显示 server 返回的开关值并提交修改（「前端不做业务判断」）。

## 取舍

- **按作者判断 vs 每一层都判断。** 连模板层一起拒绝，内置的 DeepSeek V4.1 Flash 档位在默认设置下就部署不了；何况模板只有平台管理员能写，判断模板层只是让管理员挡住自己。按作者判断也意味着：管理员导入的模板如果带着这些项，任何能部署的成员选它就能用到。这是管理员审核模板时的责任，评估的警告会把每一项列出来。
- **拒绝清单 vs 允许清单。** `docker_args` 本来就是给特殊镜像留的出口，用允许清单会拒掉大量与宿主访问无关、平台却没有逐个认识的选项。拒绝清单的代价是 docker 或 nerdctl 以后新增的危险选项会漏过去，所以有决策 2 最后一条的维护规则。
- **宿主路径按字面判断 vs 在节点上解析。** server 不知道节点上的符号链接，也不知道每个节点 agent 的状态目录；要在节点上解析，就得把放行开关下发给 agent，让 agent 在挂载前再判断一次，涉及 agent 协议和 N-2 兼容（[ADR 0122](0122-compat-code-support-window.md)）。本 ADR 先挡住直接写出来的路径；节点侧解析留作后续，开新单跟踪。`/home` 不在表里，因为模型和缓存目录常常放在那里；家目录里的 `.ssh` 同样留给节点侧解析。
- **全站开关 vs 按部署审批或按租户设置。** 按部署审批（管理员逐个批准）和按租户的开关（[ADR 0099](0099-resource-ownership-classified.md) 之后）都更细，但都要新的状态和流程。v1 先用一个全站开关；需要更细时，在这个开关之下再加，不改变默认拒绝。
- **编辑时沿用存量 vs 要求先删掉。** 见决策 6。沿用不会扩大风险：成员加不了新的项，克隆也受判断。
- **在全站列出带这些项的已有部署。** 没有做：放在部署列表或首页提醒里，就要在每次列表请求时解码所有部署的 `container_overrides`，与 1000 节点 / 3000 实例的规模约束冲突，除非另做按版本缓存的派生索引。v1 只在编辑预览里提示，升级说明告诉管理员这一变化；需要全站视图时另开单。
- **设备选择不在本 ADR 范围。** 部署的环境变量可以写 `NVIDIA_VISIBLE_DEVICES=all` 一类设备选择变量，nvidia 运行时还会读 CDI 注解（`cdi.k8s.io/*`），都可能让容器看到平台没有授予的加速卡。这越过的是平台按设备的授予，不是宿主机 root，由 GWKS-846 跟进。

## 后果

- 默认设置下，成员和管理员都不能再在部署自己的 `docker_args` 或挂载里写决策 2、3 的项。需要的站点由平台管理员打开 `container_host_access`。
- 已有的这类部署照常运行；编辑可以保留，克隆被拒绝，直到管理员打开开关。
- 新增四个码，两个旧警告码不再产生。文档要改的有：[部署启动参数来源](../reference/deployment-launch-sources.md)「docker 参数里不允许的项」、[推理模板规范](../reference/inference-catalog-spec.md)的 `docker_args` 一行、[安全](../reference/security.md)、[API 参考](../reference/api.md)的安全设置一行（随后 `make api-docs`）、[控制台导览](../reference/web-ui-tour.md)的安全卡片，以及各页的英文译本。
